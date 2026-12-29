package lens

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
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
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/search"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/shell"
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
// warm is false if the server had to be started for this request. exclude names the files that must not be
// opened, nil for none: the shell index keeps to it, a server process reads the project itself.
type Provider interface {
	Acquire(ctx context.Context, lang lsp.Language, root string, exclude shell.Exclude) (srv Server, release func(), warm bool, err error)
}

// Servers hands out the shell index for shell files and a server of the pool for the others.
type Servers struct {
	Pool  *lsp.Pool
	Shell *shell.Index
	Git   shell.Git
}

// Acquire implements Provider.
func (s Servers) Acquire(ctx context.Context, lang lsp.Language, root string, exclude shell.Exclude) (Server, func(), bool, error) {
	if lang == lsp.Shell {
		return s.Shell.Open(s.Git, root, exclude), func() {}, true, nil
	}

	l, warm, err := s.Pool.Acquire(ctx, lang, root)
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

// searchSlot runs a text search under a slot, for backends that need one as a helper. The wait for
// the slot is added to waited, the queue time of the lens; nil counts nothing.
type searchSlot struct {
	e      *Env
	waited *time.Duration
	used   bool
}

func (s *searchSlot) Search(ctx context.Context, q search.Query) (search.Result, error) {
	queued := time.Now()

	select {
	case s.e.Slots <- struct{}{}:
		defer func() { <-s.e.Slots }()
	case <-ctx.Done():
	}

	if s.waited != nil {
		*s.waited += time.Since(queued)
	}

	if err := ctx.Err(); err != nil {
		return search.Result{}, err
	}

	s.used = true

	return s.e.Search.Search(ctx, q)
}

// runLanguage answers a lens that needs a language server. The server follows from the file the lens
// names or its symbol is found in. Without a usable server a text search answers.
func (e *Env) runLanguage(ctx context.Context, p Params, l api.Lens, kind api.Kind, res api.LensResult, st *Stats) (out api.LensResult) {
	langs := &languages{prov: e.LSP, root: p.Root, exclude: secretFiles(p.Classes)}
	helper := &searchSlot{e: e, waited: p.waited}

	defer func() {
		st.LSP, st.Cold = st.LSP || langs.used(), st.Cold || langs.cold
		langs.close()

		if helper.used && !slices.Contains(out.Backends, backendText) {
			out.Backends = append(out.Backends, backendText)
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
		if toFallback(ctx, err) {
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

	return finishEvidence(ctx, res, p, found, "no result from the language server")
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

// toFallback reports whether something else answers after an error of a server: its time was up and the lens
// still has some, or it is the shell index, which says so when it has no answer.
func toFallback(ctx context.Context, err error) bool {
	if _, ok := errors.AsType[*shell.Error](err); ok {
		return true
	}

	return errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil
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
		if toFallback(ctx, err) {
			return e.fallback(ctx, p, l, api.KindOutline, fresh(res), err)
		}

		res.Status = api.LensError
		res.Gaps = append(res.Gaps, clip(reason(err, p.Timeout)))

		return res
	}

	var found []api.Evidence

	ranks := map[string]int{}
	lines := scriptLines(ctx, p, l, rel)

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

	return finishEvidence(ctx, res, p, found, "no symbols in "+rel, func(ev api.Evidence) int { return ranks[entry(ev)] })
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
func scriptLines(ctx context.Context, p Params, l api.Lens, rel string) []string {
	switch strings.ToLower(filepath.Ext(rel)) {
	case ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs":
	default:
		return nil
	}

	// The file may have become a link to a C3 file since the lens was accepted.
	if refused, err := namedSecret(ctx, p, l); refused != "" || err != nil {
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
// anything is counted or cut; when the context ends before the class of every result is known, there is no
// answer. Without a ranking the evidence is ordered by path and line. An outline names in More what the limit
// leaves out.
func finishEvidence(ctx context.Context, res api.LensResult, p Params, found []api.Evidence, emptyGap string, ranks ...ranking) api.LensResult {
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

		if secret.drop(ctx, p, rel) {
			if secret.err != nil {
				return tooLate(res, p, secret.err)
			}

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
		return scanDeclarations(ctx, p, l, res, why)
	}

	if (kind != api.KindDefinition && kind != api.KindReferences) || name == "" {
		res.Status = api.LensError
		res.Gaps = append(res.Gaps, clip(why))

		return res
	}

	q := search.Query{Root: p.Root, Pattern: name, Word: true, Globs: l.Scope, Limit: p.EvidenceLimit}

	return e.textAnswer(ctx, p, res, q, why, "text matches", "mention", name)
}

// textAnswer answers a lens with the hits of a text search, because no language server could:
// why says so. showing names what the hits are, role and symbol go into their evidence. The answer
// is partial at best.
func (e *Env) textAnswer(ctx context.Context, p Params, res api.LensResult, q search.Query, why, showing, role, symbol string) api.LensResult {
	helper := &searchSlot{e: e, waited: p.waited}

	out, err := helper.Search(ctx, q)
	if err != nil {
		res.Status = api.LensError
		res.Gaps = append(res.Gaps, clip(why), clip(reason(err, p.Timeout)))

		return res
	}

	res.Backends = append(res.Backends, backendText)
	res.Gaps = append(res.Gaps, clip(why+"; showing "+showing))

	for _, h := range out.Hits {
		if filepath.IsLocal(h.Path) {
			res.Evidence = append(res.Evidence, api.Evidence{Path: h.Path, Line: h.Line, Symbol: symbol, Role: role, Via: backendText})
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

// The patterns of an outline without a language server.
var (
	// declarationLines declare a top-level or member name in TypeScript, JavaScript, Go, Python and
	// Rust, close enough for an outline.
	declarationLines = regexp.MustCompile(`^\s*(pub(\([^)]*\))?\s+)?(export\s+)?(default\s+)?(declare\s+)?(async\s+)?(abstract\s+)?(unsafe\s+)?` +
		`((function\*?|class|interface|type|enum|const|let|var|func|def|fn|struct|trait|mod)\s+\(?\w|impl[\s<])`)
	// headingLines are Markdown headings, the outline of a document.
	headingLines = regexp.MustCompile(`^#{1,6}\s+\S`)
	// The other file types: functions of a shell script (and bats tests), the first two levels of a
	// YAML file, the tables of a TOML file.
	shellLines = regexp.MustCompile(`^\s*(function\s+[\w:-]+|[\w:-]+\s*\(\))|^@test\s`)
	yamlLines  = regexp.MustCompile(`^(  )?[\w"'.-]+:`)
	tomlLines  = regexp.MustCompile(`^\s*\[`)
)

// outlinePattern is the pattern that lists the declarations of a file by its extension.
func outlinePattern(rel string) *regexp.Regexp {
	if shellFile(rel) {
		return shellLines
	}

	switch strings.ToLower(filepath.Ext(rel)) {
	case ".md", ".markdown":
		return headingLines
	case ".yml", ".yaml":
		return yamlLines
	case ".toml":
		return tomlLines
	}

	return declarationLines
}

// outlineScan is how many declaration lines an outline without a language server reads; further
// ones are only counted.
const outlineScan = 5000

// scanDeclarations answers an outline lens with the declaration lines (headings of a Markdown file)
// of the file, which it reads itself: a search would take the name for a pattern. The evidence holds
// locations without names, More names the declarations after the evidence limit and those the token
// budget cuts; the answer is partial.
func scanDeclarations(ctx context.Context, p Params, l api.Lens, res api.LensResult, why string) api.LensResult {
	rel, ok := anchor.OutlineFile(l)
	if !ok || !filepath.IsLocal(rel) {
		res.Status = api.LensError
		res.Gaps = append(res.Gaps, clip(why), "an outline lens needs at.path or a file name in scope")

		return res
	}

	if err := ctx.Err(); err != nil {
		res.Status = api.LensError
		res.Gaps = append(res.Gaps, clip(why), clip(reason(err, p.Timeout)))

		return res
	}

	rel = filepath.Clean(rel)

	lines, err := readLines(p.Root, rel)
	if err != nil {
		if inner, ok := errors.AsType[*fs.PathError](err); ok {
			err = inner.Err
		}

		res.Status = api.LensError
		res.Gaps = append(res.Gaps, clip(why), clip("cannot read "+rel+": "+err.Error()))

		return res
	}

	var found []api.Evidence

	pattern, names, total := outlinePattern(rel), namePatterns(rel), 0

	for i, line := range lines {
		if !pattern.MatchString(line) {
			continue
		}

		if total++; total > outlineScan {
			continue
		}

		ev := api.Evidence{Path: filepath.Join(p.Root, rel), Line: i + 1, Role: "declaration", Via: backendFS}

		// The name is for More and for the token budget; the evidence loses it below.
		if d, ok := declaration(line, names); ok {
			ev.Symbol = d.name
		}

		found = append(found, ev)
	}

	if len(found) > 0 {
		why += "; showing declaration lines"
	}

	res.Backends = append(res.Backends, backendFS)
	res.Gaps = append(res.Gaps, clip(why))

	res = finishEvidence(ctx, res, p, found, "no declaration lines in "+rel, keepOrder)
	if res.Status == api.LensResolved {
		res.Status = api.LensPartial
	}

	// Lines after the scan limit are counted, unless every line was dropped as C3 or outside the root.
	if total > outlineScan && res.Total > 0 {
		res.Total += total - outlineScan
		res.Truncated, res.Next = true, "refine"
	}

	for i, ev := range res.Evidence {
		if ev.Symbol == "" {
			continue
		}

		// The token budget may cut what the evidence shows, so it needs the names of those lines too.
		if p.cuts != nil {
			p.cuts.name[linePlace{ev.Path, ev.Line}] = ev.Symbol
		}

		res.Evidence[i].Symbol = ""
	}

	return res
}

// namePatterns are the patterns that read the name of a declaration line of an outline without a
// language server. Headings and keys declare no name: nil.
func namePatterns(rel string) []*regexp.Regexp {
	switch strings.ToLower(filepath.Ext(rel)) {
	case ".md", ".markdown", ".yml", ".yaml", ".toml":
		return nil
	}

	return patternsOf(rel)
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
