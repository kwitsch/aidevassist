package lens

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"syscall"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/cbm"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/search"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
)

// changedSymbol is a symbol that a diff touches. Lines are 1-based; Last equals First when the end is unknown.
type changedSymbol struct {
	Path, Name  string
	First, Last int
	// Container is the class or receiver type of a method, "" otherwise.
	Container string
}

func (s changedSymbol) qualified() string {
	if s.Container == "" {
		return s.Name
	}

	return s.Container + "." + s.Name
}

// Symbol kinds of the language server protocol that enclosing tells apart.
const (
	kindModule    = 2
	kindNamespace = 3
	kindPackage   = 4
	kindClass     = 5
	kindMethod    = 6
	kindEnum      = 10
	kindInterface = 11
	kindFunction  = 12
	kindStruct    = 23

	// Kinds of values.
	kindProperty   = 7
	kindField      = 8
	kindVariable   = 13
	kindConstant   = 14
	kindString     = 15
	kindNumber     = 16
	kindBoolean    = 17
	kindArray      = 18
	kindObject     = 19
	kindKey        = 20
	kindNull       = 21
	kindEnumMember = 22
)

func isContainer(kind int) bool {
	switch kind {
	case kindModule, kindNamespace, kindPackage, kindClass, kindEnum, kindInterface, kindStruct:
		return true
	}

	return false
}

// enclosing returns the symbol around the 0-based lines first to last. The first containing symbol
// of depth 0 wins, because a server can list local variables at depth 0 too. From there it
// descends through containers to a container, function or method: a changed field or constructor
// belongs to its type, and a local variable never replaces its function.
func enclosing(syms []lsp.Symbol, first, last int) (lsp.Symbol, bool) {
	at := -1

	for i, s := range syms {
		holds := s.Line <= first && last <= s.EndLine

		if at < 0 {
			if s.Depth == 0 && holds {
				at = i
			}

			continue
		}

		if s.Depth <= syms[at].Depth {
			break
		}

		named := isContainer(s.Kind) || s.Kind == kindFunction || s.Kind == kindMethod
		if holds && named && s.Depth == syms[at].Depth+1 && isContainer(syms[at].Kind) {
			at = i
		}
	}

	if at < 0 {
		return lsp.Symbol{}, false
	}

	return syms[at], true
}

// mapper finds the symbol around the 1-based lines first to last of one file. first and last differ
// only for a removal: they are then the lines before and after it. end is the last line it knows.
type mapper struct {
	end  int
	find func(first, last int) (changedSymbol, bool)
}

// Outline labels that are a symbol name, with the receiver or namespace before it. Other labels,
// such as `describe("a") callback` or `<function>`, can be neither traced nor searched.
var (
	codeLabel  = labelPattern(`#?[\p{L}\p{N}_$]+`)
	shellLabel = labelPattern(`[\p{L}\p{N}_$:-]+`)
)

func labelPattern(name string) *regexp.Regexp {
	owner := name + `(?:\[[^\]]*\])?`

	return regexp.MustCompile(`^(?:(?:` + owner + `|\(\*?` + owner + `\))\.)*` + name + `$`)
}

// symbolName returns the name of an outline label, or "" when it has none.
func symbolName(label, rel string) string {
	pattern := codeLabel
	if shellFile(rel) {
		pattern = shellLabel
	}

	name := baseName(label)
	if !pattern.MatchString(label) || name == "default" {
		return ""
	}

	return name
}

// containerOf names the class or receiver type of a symbol of the outline: from its label, such as
// `(*A).run`, else from the container it is nested in.
func containerOf(syms []lsp.Symbol, s lsp.Symbol) string {
	if i := strings.LastIndex(s.Name, "."); i >= 0 {
		owner, _, _ := strings.Cut(s.Name[:i], "[")

		return baseName(strings.Trim(owner, "(*)"))
	}

	at := slices.Index(syms, s)
	for i := at - 1; i >= 0; i-- {
		if syms[i].Depth < s.Depth {
			if isContainer(syms[i].Kind) {
				return baseName(syms[i].Name)
			}

			break
		}
	}

	return ""
}

// outlineMapper maps lines with the outline of a language server.
func outlineMapper(rel string, syms []lsp.Symbol) mapper {
	end := 0
	for _, s := range syms {
		end = max(end, s.EndLine+1)
	}

	return mapper{end: end, find: func(first, last int) (changedSymbol, bool) {
		s, ok := enclosing(syms, first-1, last-1)

		name := symbolName(s.Name, rel)
		if !ok || name == "" {
			return changedSymbol{}, false
		}

		return changedSymbol{Path: rel, Name: name, First: s.Line + 1, Last: s.EndLine + 1, Container: containerOf(syms, s)}, true
	}}
}

// mapRanges returns the distinct symbols that the changed ranges of one file touch, and the number of
// ranges of which no line lies in a symbol.
func mapRanges(ctx context.Context, ranges []projcfg.LineRange, m mapper) (found []changedSymbol, outside int) {
	seen := map[changedSymbol]bool{}

	for _, r := range ranges {
		hit := false

		look := func(first, last int) {
			s, ok := m.find(first, last)
			if !ok {
				return
			}

			hit = true

			key := changedSymbol{Container: s.Container, Name: s.Name, First: s.First}
			if !seen[key] {
				seen[key] = true
				found = append(found, s)
			}
		}

		if r.First > r.Last {
			look(r.Last, r.First)
		} else {
			for line := r.First; line <= min(r.Last, m.end) && ctx.Err() == nil; line++ {
				look(line, line)
			}
		}

		if !hit && ctx.Err() == nil {
			outside++
		}
	}

	return found, outside
}

// maxScanned is the size of the largest file that is read for its declaration lines, as for the text search.
const maxScanned = 2 << 20

// plural counts things: one is the noun, with its verb where needed, for a count of one.
func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}

	return fmt.Sprintf("%d %s", n, many)
}

// leftOut counts the parts of a diff that yield no traced symbol, for the gaps.
type leftOut struct {
	// more are symbols and files the files behind the symbol limit.
	more, files int
	// unread are the files the time did not suffice for, ended says why.
	unread int
	ended  error
	// plain are files without symbols, example is the first of them.
	plain   int
	example string
	deleted int
	outside int
	// secret are the changed C3 files: they are not read.
	secret hidden
	// cause is the first reason why declaration lines replaced a language server.
	cause error
}

func (o *leftOut) addPlain(rel string) {
	if o.plain == 0 {
		o.example = rel
	}

	o.plain++
}

func (o *leftOut) cut() bool { return o.more+o.files+o.unread > 0 }

// gaps names what was left out. A deadline of the language server is half of the lens timeout.
func (o *leftOut) gaps(p Params) []string {
	var out []string

	add := func(gap string) { out = append(out, clip(gap)) }

	if o.cause != nil {
		why := shortCause(o.cause, p.Timeout)
		if errors.Is(o.cause, context.DeadlineExceeded) {
			why = fmt.Sprintf("no answer within %d ms", (p.Timeout / 2).Milliseconds())
		}

		add("language server unavailable: " + why + "; symbols taken from declaration lines")
	}

	if o.more+o.files > 0 {
		var rest string

		switch {
		case o.files == 0:
			rest = plural(o.more, "more was left out", "more were left out")
		case o.more == 0:
			rest = plural(o.files, "file was left out", "files were left out")
		default:
			rest = fmt.Sprintf("%d more and %s were left out", o.more, plural(o.files, "file", "files"))
		}

		add("only the first " + plural(p.EvidenceLimit, "changed symbol was traced", "changed symbols were traced") + "; " + rest)
	}

	if o.unread > 0 {
		add(plural(o.unread, "changed file was not read: ", "changed files were not read: ") + reason(o.ended, p.Timeout))
	}

	if o.plain > 0 {
		add(plural(o.plain, "changed file", "changed files") + " without symbols to trace, such as " + o.example)
	}

	if o.deleted > 0 {
		add(plural(o.deleted, "deleted file: what used it is not traced", "deleted files: what used them is not traced"))
	}

	if o.secret.n > 0 {
		add(plural(o.secret.n, "changed file is C3 and was not read", "changed files are C3 and were not read") + " (" + o.secret.why() + ")")
	}

	if o.outside > 0 {
		add(plural(o.outside, "changed place outside any symbol", "changed places outside any symbol"))
	}

	return out
}

// hasDeclarations reports whether a file type has symbols that a language server or the declaration
// scan can name.
func hasDeclarations(rel string) bool {
	switch strings.ToLower(filepath.Ext(rel)) {
	case ".py", ".pyi", ".bats":
		return true
	}

	_, ok := lsp.LanguageOf(rel)

	return ok
}

// changedSymbols returns the symbols that a diff touches, at most p.EvidenceLimit, files in the given
// order with tests last: nothing calls a test function. partial is true when declaration lines
// replaced a language server or the time was up. The gaps go to res, and res.Truncated says that
// symbols or files were left out.
func (e *Env) changedSymbols(ctx context.Context, p Params, files []projcfg.ChangedFile, res *api.LensResult, st *Stats) (syms []changedSymbol, partial bool) {
	langs := &languages{prov: e.LSP, root: p.Root, exclude: secretFiles(p.Classes)}

	defer func() {
		st.LSP, st.Cold = st.LSP || langs.used(), st.Cold || langs.cold
		langs.close()

		if langs.used() {
			res.Backends = append(res.Backends, backendLSP)
		}
	}()

	// Half of the time stays for the graph.
	srvCtx, cancel := context.WithTimeout(ctx, p.Timeout/2)
	defer cancel()

	files = slices.Clone(files)
	sort.SliceStable(files, func(i, j int) bool { return !isTest(files[i].Path) && isTest(files[j].Path) })

	var left leftOut

	for i, f := range files {
		// A repository decides how many files there are. The rest is not looked at, whatever it is.
		if err := ctx.Err(); err != nil {
			left.unread, left.ended = left.unread+len(files)-i, err

			break
		}

		switch {
		case left.secret.drop(ctx, p, f.Path):
			if err := left.secret.err; err != nil {
				left.unread, left.ended = left.unread+1, err
			}

			continue
		case f.Deleted:
			left.deleted++

			continue
		case !hasDeclarations(f.Path) || !regularFile(p.Root, f.Path):
			left.addPlain(f.Path)

			continue
		case len(syms) >= p.EvidenceLimit:
			left.files++

			continue
		}

		m, cause, err := e.mapperOf(srvCtx, p, langs, f.Path)

		if ctx.Err() != nil {
			left.unread, left.ended = left.unread+1, ctx.Err()

			continue
		}

		if err != nil {
			left.addPlain(f.Path)

			continue
		}

		if cause != nil {
			partial = true

			if left.cause == nil {
				left.cause = cause
			}
		}

		found, outside := mapRanges(ctx, f.Lines, m)
		room := min(len(found), p.EvidenceLimit-len(syms))
		syms = append(syms, found[:room]...)
		left.more += len(found) - room
		left.outside += outside
	}

	res.Gaps = append(res.Gaps, left.gaps(p)...)
	res.Truncated = left.cut()

	return syms, partial || left.unread > 0
}

// mapperOf prepares the lookup of lines in a file: with the outline of its language server, else
// with its declaration lines, and then cause says why. err means the file cannot be read.
func (e *Env) mapperOf(ctx context.Context, p Params, langs *languages, rel string) (m mapper, cause, err error) {
	path := filepath.Join(p.Root, rel)
	cause = noServer(rel)

	if e.LSP != nil {
		var syms []lsp.Symbol

		if cause = ctx.Err(); cause == nil {
			syms, cause = langs.DocumentSymbols(ctx, path)
		}

		if cause == nil {
			return outlineMapper(rel, syms), nil, nil
		}
	}

	lines, err := readLines(p.Root, rel)
	if err != nil {
		return mapper{}, cause, err
	}

	return declarationMapper(rel, lines), cause, nil
}

// readLines reads a regular file of the repository. A link that replaced it since it was checked is
// followed inside root only. Anything else than a regular file is refused: opening a named pipe
// would wait for a writer forever, so the open does not block and the handle says what it is.
func readLines(root, rel string) ([]string, error) {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }() // only a handle on the directory; nothing was written

	f, err := dir.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	if info, err := f.Stat(); err != nil {
		return nil, err
	} else if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}

	data, err := io.ReadAll(io.LimitReader(f, maxScanned+1))
	if err != nil {
		return nil, err
	}

	if len(data) > maxScanned {
		return nil, errors.New("the file is too large to scan")
	}

	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n"), nil
}

// symbolHits are the places found for one changed symbol, with absolute paths.
type symbolHits struct {
	Name string
	Hits []api.Evidence
}

// diffHits is what the graph and the text search found for the changed symbols.
type diffHits struct {
	graph, mentions []symbolHits
	// unknown are the symbols the graph does not know.
	unknown []changedSymbol
	// total is the largest total of one trace or search: the results of symbols overlap.
	total     int
	truncated bool
	// lowerBound is true when a truncated trace had hits in C3 files, whose total is not used.
	lowerBound bool
	// graphErr stopped the traces with untraced symbols left.
	graphErr error
	untraced int
	// unsearched is true when the text search stopped early.
	unsearched bool
}

// runDiff answers an impact lens with a base: the callers of every symbol changed since the merge
// base with HEAD, in one result with the budgets of one lens.
func (e *Env) runDiff(ctx context.Context, p Params, l api.Lens, res api.LensResult, st *Stats) api.LensResult {
	files, bare, err := e.Git.ChangedLines(ctx, p.Root, l.Base)

	switch {
	case errors.Is(err, projcfg.ErrNoCommit), errors.Is(err, projcfg.ErrNoMergeBase):
		res.Status = api.LensError
		// The reason comes first: clipping may only shorten the base.
		res.Gaps = append(res.Gaps, clip(fmt.Sprintf("%v: %q", err, l.Base)))

		return res
	case err != nil:
		res.Status = api.LensError
		res.Gaps = append(res.Gaps, clip("changed lines: "+reason(err, p.Timeout)))

		return res
	case len(files) == 0 && bare == 0:
		res.Gaps = append(res.Gaps, clip("nothing changed since the merge base with "+l.Base))

		return res
	}

	syms, partial := e.changedSymbols(ctx, p, files, &res, st)

	// Symbols left out are no cut evidence: Truncated is set again at the end.
	symbolsCut := res.Truncated
	res.Truncated = false

	if bare > 0 {
		res.Gaps = append(res.Gaps, clip(plural(bare, "file was moved or changed without changed lines: what used it is not traced", "files were moved or changed without changed lines: what used them is not traced")))
	}

	if len(syms) > 0 {
		var h diffHits

		e.traceSymbols(ctx, p, l, syms, &h, &res, st)
		e.searchSymbols(ctx, p, l, &h, &res)

		res = finishDiff(ctx, p, h, res)
		partial = partial || len(h.unknown) > 0 || h.graphErr != nil
	} else if ctx.Err() != nil {
		res.Status = api.LensError
	}

	if partial && res.Status == api.LensResolved {
		res.Status = api.LensPartial
	}

	if symbolsCut {
		res.Truncated, res.Next = true, "refine"
	}

	return res
}

// traceSymbols asks the graph for the callers of each symbol, one after the other. A symbol the
// graph does not know is remembered; any other error ends the loop, and so does an answer whose classes were not
// known in time.
func (e *Env) traceSymbols(ctx context.Context, p Params, l api.Lens, syms []changedSymbol, h *diffHits, res *api.LensResult, st *Stats) {
	depth := l.Depth
	if depth < 1 {
		depth = defaultImpactDepth
	}

	for i, s := range syms {
		graph, err := cbm.Result{}, ctx.Err()
		if err == nil {
			graph, err = e.Graph.Trace(ctx, p.Root, cbm.Request{Name: s.Name, Container: s.Container, Path: s.Path, StrictFile: true, Dir: cbm.Inbound, Depth: depth, Limit: p.EvidenceLimit})
			st.countGraph(graph.Cached)
		}

		var secret hidden
		if err == nil {
			secret = secretHits(ctx, p, graph.Hits)
			err = secret.err
		}

		if errors.Is(err, cbm.ErrNotFound) {
			h.unknown = append(h.unknown, s)

			continue
		}

		if err != nil {
			if ctx.Err() != nil {
				err = errors.New(reason(ctx.Err(), p.Timeout))
			}

			h.graphErr, h.untraced = err, len(syms)-i

			break
		}

		found := symbolHits{Name: s.qualified()}
		for _, hit := range graph.Hits {
			found.Hits = append(found.Hits, api.Evidence{Path: hit.Path, Line: hit.Line, EndLine: hit.EndLine, Symbol: hit.Name, Role: "impact", Via: backendCBM, Hop: hit.Hop, Note: "through " + s.qualified()})
		}

		h.graph = append(h.graph, found)
		h.truncated = h.truncated || graph.Truncated

		if secret.n == 0 {
			h.total = max(h.total, graph.Total)
		} else if graph.Truncated {
			h.lowerBound = true
		}

		for _, gap := range graph.Gaps {
			if gap = clip(gap); !slices.Contains(res.Gaps, gap) {
				res.Gaps = append(res.Gaps, gap)
			}
		}
	}

	if len(h.graph) > 0 {
		res.Backends = append(res.Backends, backendCBM)
	}
}

// searchSymbols looks for mentions of the symbols the graph does not know.
func (e *Env) searchSymbols(ctx context.Context, p Params, l api.Lens, h *diffHits, res *api.LensResult) {
	helper := &searchSlot{e: e, waited: p.waited}

	for i, s := range h.unknown {
		out, err := search.Result{}, ctx.Err()
		if err == nil {
			out, err = helper.Search(ctx, search.Query{Root: p.Root, Pattern: s.Name, Word: true, Globs: l.Scope, Limit: p.EvidenceLimit * spreadFactor})
		}

		if err == nil {
			err = h.addMentions(ctx, p, s, out)
		}

		if err != nil {
			if ctx.Err() != nil {
				err = ctx.Err()
			}

			h.unsearched = true
			res.Gaps = append(res.Gaps, clip(plural(len(h.unknown)-i, "changed symbol is not in the code graph and was not searched: ", "changed symbols are not in the code graph and were not searched: ")+reason(err, p.Timeout)))

			break
		}
	}

	if n := len(h.mentions); n > 0 {
		res.Backends = append(res.Backends, backendText)
		res.Gaps = append(res.Gaps, clip(plural(n, "changed symbol is not in the code graph; showing text matches", "changed symbols are not in the code graph; showing text matches")))
	}
}

// addMentions keeps the hits outside the symbol itself, spread over the files. The error says that the time was over
// before all of their classes were known; then it keeps none. finishDiff drops and counts those in C3 files.
func (h *diffHits) addMentions(ctx context.Context, p Params, s changedSymbol, out search.Result) error {
	kept := make([]search.Hit, 0, len(out.Hits))

	for _, hit := range out.Hits {
		own := hit.Path == s.Path && hit.Line >= s.First && hit.Line <= s.Last
		if filepath.IsLocal(hit.Path) && !own {
			kept = append(kept, hit)
		}
	}

	selected := spread(kept, p.EvidenceLimit)

	for _, hit := range selected {
		if _, _, err := p.classOf(ctx, hit.Path); err != nil {
			return err
		}
	}

	h.total = max(h.total, out.Total-(len(out.Hits)-len(kept)))
	h.truncated = h.truncated || out.Truncated || len(selected) < len(kept)

	found := symbolHits{Name: s.qualified()}
	for _, hit := range selected {
		found.Hits = append(found.Hits, api.Evidence{Path: filepath.Join(p.Root, hit.Path), Line: hit.Line, Symbol: s.Name, Role: "mention", Via: backendText, Note: "through " + s.qualified()})
	}

	h.mentions = append(h.mentions, found)

	return nil
}

// finishDiff merges the hits, applies the evidence limit and the token budget and names what they
// cut. Env.Run applies the token budget again, which changes nothing then.
func finishDiff(ctx context.Context, p Params, h diffHits, res api.LensResult) api.LensResult {
	found := mergeHits(h.graph, h.mentions)

	// Without any hit a graph failure says more than "no result".
	if len(found) > 0 || h.graphErr == nil {
		res = finishEvidence(ctx, res, p, found, "no result from the code graph", keepOrder)
	}

	res.Total = max(res.Total, h.total)

	if h.lowerBound {
		res.Gaps = append(res.Gaps, lowerBoundGap)
	}

	res = fit(res, p.TokensPerLens, p.cuts)

	if res.Truncated || h.truncated {
		res.Truncated, res.Next = true, "refine"
		res.Gaps = append(res.Gaps, clip(evidenceCut(ctx, p, res.Evidence, res.Total, slices.Concat(h.graph, h.mentions))))
	}

	if h.unsearched && len(res.Evidence) == 0 {
		res.Status = api.LensError
	}

	if h.graphErr != nil {
		if len(res.Evidence) == 0 {
			res = graphGap(res, p, h.graphErr, "")
		} else {
			res.Gaps = append(res.Gaps, clip("code graph unavailable: "+shortCause(h.graphErr, p.Timeout)))
		}

		res.Gaps = append(res.Gaps, clip(plural(h.untraced, "changed symbol was not traced", "changed symbols were not traced")))
	}

	return res
}

// place identifies a finding: two changed symbols can reach the same one.
type place struct {
	path   string
	line   int
	symbol string
}

func placeOf(ev api.Evidence) place { return place{ev.Path, ev.Line, ev.Symbol} }

// mergeHits puts the graph hits in hop order before the mentions. Within a hop the symbols take
// turns, so that a widely used one does not crowd out the others. A place is listed once.
func mergeHits(graph, mentions []symbolHits) []api.Evidence {
	ordered := takeTurns(graph)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Hop < ordered[j].Hop })
	ordered = append(ordered, takeTurns(mentions)...)

	seen := map[place]bool{}

	return slices.DeleteFunc(ordered, func(ev api.Evidence) bool {
		known := seen[placeOf(ev)]
		seen[placeOf(ev)] = true

		return known
	})
}

func takeTurns(found []symbolHits) []api.Evidence {
	var out []api.Evidence

	for i, more := 0, true; more; i++ {
		more = false

		for _, s := range found {
			if i < len(s.Hits) {
				out = append(out, s.Hits[i])
				more = true
			}
		}
	}

	return out
}

// evidenceCut says how much of the evidence is shown and names the changed symbols that lost every
// place inside the root and outside C3 files. The paths of shown are relative to the root, those of
// found absolute. The numbers come first, so that clipping shortens only the names.
func evidenceCut(ctx context.Context, p Params, shown []api.Evidence, total int, found []symbolHits) string {
	visible := map[place]bool{}
	for _, ev := range shown {
		visible[placeOf(ev)] = true
	}

	var lost []string

	for _, s := range found {
		inside, seen := false, false

		for _, ev := range s.Hits {
			rel, err := filepath.Rel(p.Root, ev.Path)
			if err != nil || !filepath.IsLocal(rel) {
				continue
			}

			if class, _, _ := p.classOf(ctx, rel); class == dataclass.C3 {
				continue
			}

			ev.Path = rel
			inside = true
			seen = seen || visible[placeOf(ev)]
		}

		if inside && !seen {
			lost = append(lost, s.Name)
		}
	}

	gap := fmt.Sprintf("showing %d of about %s", len(shown), plural(total, "result", "results"))
	if len(lost) == 0 {
		return gap
	}

	return gap + "; none shown for " + plural(len(lost), "changed symbol", "changed symbols") + ": " + strings.Join(lost, ", ")
}
