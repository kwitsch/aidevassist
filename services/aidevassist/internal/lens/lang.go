package lens

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/anchor"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/rg"
)

const backendLSP = "lsp"

// Server is a running language server for one root.
type Server interface {
	anchor.Language
	Definition(ctx context.Context, pos lsp.Position) ([]lsp.Location, error)
	References(ctx context.Context, pos lsp.Position) ([]lsp.Location, error)
	Implementation(ctx context.Context, pos lsp.Position) ([]lsp.Location, error)
	Incoming(ctx context.Context, pos lsp.Position) ([]lsp.Call, error)
	Outgoing(ctx context.Context, pos lsp.Position) ([]lsp.Call, error)
}

// Provider hands out the language server of a language and root. release must be called when the lens is done;
// warm is false if the server had to be started for this request.
type Provider interface {
	Acquire(ctx context.Context, lang lsp.Language, root string) (srv Server, release func(), warm bool, err error)
}

// PoolProvider serves language servers from a pool.
type PoolProvider struct{ Pool *lsp.Pool }

// Acquire implements Provider.
func (p PoolProvider) Acquire(ctx context.Context, lang lsp.Language, root string) (Server, func(), bool, error) {
	l, warm, err := p.Pool.Acquire(ctx, lang, root)
	if err != nil {
		return nil, nil, false, err
	}

	return l.Client, l.Release, warm, nil
}

func languageKind(k api.Kind) bool {
	switch k {
	case api.KindDefinition, api.KindReferences, api.KindImplementations, api.KindOutline, api.KindCallers, api.KindCallees:
		return true
	}

	return false
}

// tsMarkers say that a root holds a TypeScript or JavaScript project.
var tsMarkers = []string{"tsconfig.json", "jsconfig.json", "package.json"}

func hasTSProject(root string) bool {
	for _, m := range tsMarkers {
		if _, err := os.Stat(filepath.Join(root, m)); err == nil {
			return true
		}
	}

	return false
}

// searchSlot runs a text search under a slot, for backends that need one as a helper.
type searchSlot struct {
	e    *Env
	used bool
}

func (s *searchSlot) Search(ctx context.Context, q rg.Query) (rg.Result, error) {
	select {
	case s.e.Slots <- struct{}{}:
		defer func() { <-s.e.Slots }()
	case <-ctx.Done():
		return rg.Result{}, ctx.Err()
	}

	s.used = true

	return s.e.Search.Search(ctx, q)
}

// runLanguage answers a lens that needs a language server. The server follows from the file the lens
// names or its symbol is found in. Without a usable server a text search answers.
func (e *Env) runLanguage(ctx context.Context, p Params, l api.Lens, kind api.Kind, res api.LensResult, st *Stats) (out api.LensResult) {
	langs := &languages{prov: e.LSP, root: p.Root}
	helper := &searchSlot{e: e}

	defer func() {
		st.LSP, st.Cold = st.LSP || langs.used(), st.Cold || langs.cold
		langs.close()

		if helper.used && !slices.Contains(out.Backends, backendRG) {
			out.Backends = append(out.Backends, backendRG)
		}
	}()

	// The server works under a shorter deadline, so that ctx still has time for the text search.
	srvCtx, cancel := context.WithTimeout(ctx, serverTime(p.Timeout))
	defer cancel()

	if kind == api.KindOutline {
		return e.outline(ctx, srvCtx, p, l, langs, res)
	}

	a, gaps, err := (&anchor.Resolver{Lang: langs, Search: helper}).Resolve(srvCtx, p.Root, l)

	switch {
	case ctx.Err() != nil:
		res.Status = api.LensError
		res.Gaps = append(res.Gaps, clip(reason(ctx.Err(), p.Timeout)))

		return res
	case srvCtx.Err() != nil:
		return e.fallback(ctx, p, l, kind, res, srvCtx.Err())
	case err != nil:
		res.Gaps = append(res.Gaps, clip(err.Error()))

		return res
	}

	if err := unsupported(a.Path, kind); err != nil {
		return e.fallback(ctx, p, l, kind, res, err)
	}

	lang, err := langs.server(srvCtx, a.Path)
	if err != nil {
		return e.fallback(ctx, p, l, kind, res, err)
	}

	res.Backends = append(res.Backends, backendLSP)
	res.Gaps = append(res.Gaps, gaps...)
	pos := lsp.Position{Path: a.Path, Line: a.Line, Char: a.Char}

	var (
		locs  []lsp.Location
		calls []lsp.Call
		role  string
	)

	switch kind {
	case api.KindDefinition:
		locs, err = lang.Definition(srvCtx, pos)
		role = "definition"
	case api.KindReferences:
		locs, err = lang.References(srvCtx, pos)
		role = "reference"
	case api.KindImplementations:
		locs, err = lang.Implementation(srvCtx, pos)
		role = "implementation"
	case api.KindCallers:
		calls, err = lang.Incoming(srvCtx, pos)
		role = "caller"
	case api.KindCallees:
		calls, err = lang.Outgoing(srvCtx, pos)
		role = "callee"
	}

	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return e.fallback(ctx, p, l, kind, fresh(res), err)
		}

		res.Status = api.LensError
		res.Gaps = append(res.Gaps, clip(reason(err, p.Timeout)))

		return res
	}

	var found []api.Evidence

	for _, loc := range locs {
		found = append(found, api.Evidence{Path: loc.Path, Line: loc.Line + 1, EndLine: endLine(loc), Role: role, Via: backendLSP})
	}

	for _, c := range calls {
		found = append(found, api.Evidence{Path: c.Path, Line: c.Line + 1, Symbol: c.Name, Role: role, Via: backendLSP, Hop: 1})
	}

	if (kind == api.KindCallers || kind == api.KindCallees) && l.Depth > 1 {
		res.Gaps = append(res.Gaps, fmt.Sprintf("depth %d needs the code graph backend; depth 1 is shown", l.Depth))
	}

	return finishEvidence(res, p, found, "no result from the language server")
}

func endLine(loc lsp.Location) int {
	if loc.EndLine > loc.Line {
		return loc.EndLine + 1
	}

	return 0
}

// fresh drops what a language server that gave no answer left in the result.
func fresh(res api.LensResult) api.LensResult {
	res.Backends, res.Gaps = []string{}, []string{}

	return res
}

// outline lists the declarations of a file. srvCtx bounds the language server, ctx the lens.
func (e *Env) outline(ctx, srvCtx context.Context, p Params, l api.Lens, langs *languages, res api.LensResult) api.LensResult {
	rel, ok := anchor.OutlineFile(l)
	if !ok {
		res.Gaps = append(res.Gaps, "an outline lens needs at.path or a file name in scope")

		return res
	}

	lang, err := langs.server(srvCtx, rel)
	if err != nil {
		return e.fallback(ctx, p, l, api.KindOutline, res, err)
	}

	res.Backends = append(res.Backends, backendLSP)

	syms, err := lang.DocumentSymbols(srvCtx, filepath.Join(p.Root, rel))
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return e.fallback(ctx, p, l, api.KindOutline, fresh(res), err)
		}

		res.Status = api.LensError
		res.Gaps = append(res.Gaps, clip(reason(err, p.Timeout)))

		return res
	}

	var found []api.Evidence

	ranks := map[string]int{}
	lines := scriptLines(p, l, rel)

	for _, s := range syms {
		ev := api.Evidence{Path: filepath.Join(p.Root, rel), Line: s.Line + 1, EndLine: endLine(lsp.Location{Line: s.Line, EndLine: s.EndLine}), Symbol: s.Name, Role: "symbol", Via: backendLSP}
		found = append(found, ev)

		if _, known := ranks[entry(ev)]; !known {
			ranks[entry(ev)] = symbolRank(s, lines)
		}
	}

	if p.cuts != nil {
		maps.Copy(p.cuts.rank, ranks)
	}

	return finishEvidence(res, p, found, "no symbols in "+rel, func(ev api.Evidence) int { return ranks[entry(ev)] })
}

// Ranks of the symbols of an outline: when not all of them fit, a lower rank is shown first.
const (
	rankDeclaration = iota // a function or type at the top level
	rankValue              // a variable or constant at the top level
	rankMember             // whatever lies inside of another symbol
)

// symbolRank ranks a symbol. lines are the lines of a TypeScript or JavaScript file, nil otherwise.
func symbolRank(s lsp.Symbol, lines []string) int {
	if s.Depth > 0 {
		return rankMember
	}

	// The language server calls a function that is assigned to a name a variable or a constant.
	if (s.Kind == kindVariable || s.Kind == kindConstant) && s.Line >= 0 && s.Line < len(lines) && assignedFunction.MatchString(lines[s.Line]) {
		return rankDeclaration
	}

	switch s.Kind {
	case kindProperty, kindField, kindVariable, kindConstant, kindString, kindNumber, kindBoolean,
		kindArray, kindObject, kindKey, kindNull, kindEnumMember:
		return rankValue
	}

	return rankDeclaration
}

// assignedFunction matches a declaration line that assigns a function: an arrow function, also one
// whose parameters go on in the next lines, or a function expression.
var assignedFunction = regexp.MustCompile(`=\s*(?:async\s+)?(?:function\b|(?:<.*>\s*)?\((?:.*=>|\s*\{?\s*$)|[\p{L}\p{N}_$]+\s*=>)`)

// scriptLines reads the lines of a TypeScript or JavaScript file, nil for another file or when it
// cannot be read.
func scriptLines(p Params, l api.Lens, rel string) []string {
	switch strings.ToLower(filepath.Ext(rel)) {
	case ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs":
	default:
		return nil
	}

	// The file may have become a link to a C3 file since the lens was accepted.
	if namedSecret(p, l) != "" {
		return nil
	}

	lines, err := readLines(p.Root, rel)
	if err != nil {
		log.Printf("lens %s: ranks of the outline: %v", l.ID, err)

		return nil
	}

	return lines
}

// entry is a declaration in LensResult.More.
func entry(ev api.Evidence) string { return fmt.Sprintf("%s:%d", ev.Symbol, ev.Line) }

// entries lists the declarations for LensResult.More; one without a name is left out.
func entries(evs []api.Evidence) string {
	var out []string

	for _, ev := range evs {
		if ev.Symbol != "" {
			out = append(out, entry(ev))
		}
	}

	return strings.Join(out, " ")
}

// ranking keeps evidence in the order it was found. When not all of it fits, a lower rank goes first.
type ranking func(api.Evidence) int

// keepOrder is the ranking of evidence whose order says what goes first.
func keepOrder(api.Evidence) int { return 0 }

// cutByRank picks the first limit items by rank and returns them in the order of evs, and the others
// by rank.
func cutByRank(evs []api.Evidence, limit int, rank ranking) (shown, rest []api.Evidence) {
	order := make([]int, len(evs))
	for i := range order {
		order[i] = i
	}

	slices.SortStableFunc(order, func(a, b int) int { return rank(evs[a]) - rank(evs[b]) })
	slices.Sort(order[:limit])

	for i, at := range order {
		if i < limit {
			shown = append(shown, evs[at])
		} else {
			rest = append(rest, evs[at])
		}
	}

	return shown, rest
}

// finishEvidence makes paths relative, drops what lies outside the root or in a C3 file, orders,
// removes duplicates, applies the evidence limit and sets the status. C3 results are dropped before
// anything is counted or cut. Without a ranking the evidence is ordered by path and line. An outline
// names in More what the limit leaves out.
func finishEvidence(res api.LensResult, p Params, found []api.Evidence, emptyGap string, ranks ...ranking) api.LensResult {
	var (
		kept    []api.Evidence
		dropped int
		secret  hidden
	)

	for _, ev := range found {
		rel, err := filepath.Rel(p.Root, ev.Path)
		if err != nil || !filepath.IsLocal(rel) {
			dropped++

			continue
		}

		if secret.drop(p, rel) {
			if p.secrets != nil {
				*p.secrets = append(*p.secrets, ev)
			}

			continue
		}

		ev.Path = rel
		kept = append(kept, ev)
	}

	rank := ranking(keepOrder)
	if len(ranks) > 0 {
		rank = ranks[0]
	} else {
		sort.SliceStable(kept, func(i, j int) bool {
			if kept[i].Path != kept[j].Path {
				return kept[i].Path < kept[j].Path
			}

			return kept[i].Line < kept[j].Line
		})
	}

	uniq := kept[:0]

	for i, ev := range kept {
		if i > 0 && ev.Path == kept[i-1].Path && ev.Line == kept[i-1].Line && ev.Symbol == kept[i-1].Symbol {
			continue
		}

		uniq = append(uniq, ev)
	}

	res.Total = len(uniq)

	if len(uniq) > p.EvidenceLimit {
		var rest []api.Evidence

		uniq, rest = cutByRank(uniq, p.EvidenceLimit, rank)
		res.Truncated, res.Next = true, "refine"

		if res.Kind == api.KindOutline {
			res.More = entries(rest)
		}
	}

	res.Evidence = append(res.Evidence[:0], uniq...)

	if dropped > 0 {
		res.Gaps = append(res.Gaps, fmt.Sprintf("%d results outside the root were dropped", dropped))
	}

	if gap := secret.gap(); gap != "" {
		res.Gaps = append(res.Gaps, clip(gap))
	}

	switch {
	case len(res.Evidence) > 0:
		res.Status = api.LensResolved
	case dropped == 0 && secret.n == 0:
		res.Gaps = append(res.Gaps, emptyGap)
	}

	return res
}

// fallback answers definition and references lenses with a text search when no language server can
// be had. The answer is partial: it finds mentions, not the exact relation.
func (e *Env) fallback(ctx context.Context, p Params, l api.Lens, kind api.Kind, res api.LensResult, cause error) api.LensResult {
	why := "language server unavailable: " + shortCause(cause, p.Timeout)
	name := anchor.Name(l)

	if kind == api.KindOutline {
		return e.scanDeclarations(ctx, p, l, res, why)
	}

	if (kind != api.KindDefinition && kind != api.KindReferences) || name == "" {
		res.Status = api.LensError
		res.Gaps = append(res.Gaps, clip(why))

		return res
	}

	helper := &searchSlot{e: e}

	out, err := helper.Search(ctx, rg.Query{Root: p.Root, Pattern: name, Word: true, Globs: l.Scope, Limit: p.EvidenceLimit})
	if err != nil {
		res.Status = api.LensError
		res.Gaps = append(res.Gaps, clip(why), clip(reason(err, p.Timeout)))

		return res
	}

	res.Backends = append(res.Backends, backendRG)
	res.Gaps = append(res.Gaps, clip(why+"; showing text matches"))

	for _, h := range out.Hits {
		if filepath.IsLocal(h.Path) {
			res.Evidence = append(res.Evidence, api.Evidence{Path: h.Path, Line: h.Line, Symbol: name, Role: "mention", Via: backendRG})
		}
	}

	res.Total, res.Truncated = out.Total, out.Truncated

	if res.Truncated {
		res.Next = "refine"
	}

	if len(res.Evidence) > 0 {
		res.Status = api.LensPartial
	}

	return res
}

// declarationPattern matches the lines that declare a top-level or member name in TypeScript,
// JavaScript, Go and Python, close enough for an outline without a language server.
const declarationPattern = `^\s*(export\s+)?(default\s+)?(declare\s+)?(async\s+)?(abstract\s+)?(function\*?|class|interface|type|enum|const|let|var|func|def)\s+\(?\w`

// headingPattern matches Markdown headings, the outline of a document.
const headingPattern = `^#{1,6}\s+\S`

// Patterns of the other file types: functions of a shell script (and bats tests), the first two
// levels of a YAML file, the tables of a TOML file.
const (
	shellPattern = `^\s*(function\s+[\w:-]+|[\w:-]+\s*\(\))|^@test\s`
	yamlPattern  = `^(  )?[\w"'.-]+:`
	tomlPattern  = `^\s*\[`
)

// outlinePattern is the pattern that lists the declarations of a file by its extension.
func outlinePattern(rel string) string {
	switch strings.ToLower(filepath.Ext(rel)) {
	case ".md", ".markdown":
		return headingPattern
	case ".sh", ".bash", ".bats":
		return shellPattern
	case ".yml", ".yaml":
		return yamlPattern
	case ".toml":
		return tomlPattern
	}

	return declarationPattern
}

// outlineScan is how many declaration lines an outline without a language server reads.
const outlineScan = 5000

// scanDeclarations answers an outline lens with the declaration lines (headings of a Markdown file) of the file. The
// evidence holds locations without names, More names the declarations after the evidence limit and those the token
// budget cuts; the answer is partial.
func (e *Env) scanDeclarations(ctx context.Context, p Params, l api.Lens, res api.LensResult, why string) api.LensResult {
	rel, ok := anchor.OutlineFile(l)
	if !ok || !filepath.IsLocal(rel) {
		res.Status = api.LensError
		res.Gaps = append(res.Gaps, clip(why), "an outline lens needs at.path or a file name in scope")

		return res
	}

	helper := &searchSlot{e: e}

	out, err := helper.Search(ctx, rg.Query{Root: p.Root, Pattern: outlinePattern(rel), Regex: true, Globs: []string{rel}, Limit: outlineScan})
	if err != nil {
		res.Status = api.LensError
		res.Gaps = append(res.Gaps, clip(why), clip(reason(err, p.Timeout)))

		return res
	}

	res.Backends = append(res.Backends, backendRG)
	res.Gaps = append(res.Gaps, clip(why+"; showing declaration lines"))
	res.Total, res.Truncated = out.Total, out.Truncated

	shown := min(len(out.Hits), p.EvidenceLimit)

	// The token budget may cut what the evidence shows, so it needs the names of those lines too.
	if p.cuts != nil {
		for _, d := range scannedNames(p, l, rel, out.Hits[:shown]) {
			p.cuts.name[linePlace{d.Path, d.Line}] = d.Symbol
		}
	}

	if len(out.Hits) > shown {
		res.More = entries(scannedNames(p, l, rel, out.Hits[shown:]))
		out.Hits, res.Truncated = out.Hits[:shown], true
	}

	for _, h := range out.Hits {
		if filepath.IsLocal(h.Path) {
			res.Evidence = append(res.Evidence, api.Evidence{Path: h.Path, Line: h.Line, Role: "declaration", Via: backendRG})
		}
	}

	if res.Truncated {
		res.Next = "refine"
	}

	if len(res.Evidence) > 0 {
		res.Status = api.LensPartial
	}

	return res
}

// scannedNames reads the names of declaration lines from the file. Lines of other files and lines
// that declare no name, such as headings and keys, are left out.
func scannedNames(p Params, l api.Lens, rel string, hits []rg.Hit) []api.Evidence {
	switch strings.ToLower(filepath.Ext(rel)) {
	case ".md", ".markdown", ".yml", ".yaml", ".toml":
		return nil
	}

	// The file may have become a link to a C3 file since the lens was accepted.
	if namedSecret(p, l) != "" {
		return nil
	}

	lines, err := readLines(p.Root, rel)
	if err != nil {
		log.Printf("lens %s: names of the outline: %v", l.ID, err)

		return nil
	}

	var out []api.Evidence

	patterns := patternsOf(rel)

	for _, h := range hits {
		if h.Path != filepath.Clean(rel) || h.Line > len(lines) {
			continue
		}

		if d, ok := declaration(lines[h.Line-1], patterns); ok {
			out = append(out, api.Evidence{Path: h.Path, Line: h.Line, Symbol: d.name})
		}
	}

	return out
}

func shortCause(err error, timeout time.Duration) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Sprintf("still starting or loading after %d ms", serverTime(timeout).Milliseconds())
	case errors.Is(err, lsp.ErrBusy):
		return "all instances are in use"
	}

	return strings.TrimSpace(err.Error())
}
