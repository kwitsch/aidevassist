package lens

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/anchor"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/cbm"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
)

const (
	backendCBM         = "cbm"
	defaultImpactDepth = 3
)

// Graph is the code graph backend.
type Graph interface {
	Trace(ctx context.Context, root string, r cbm.Request) (cbm.Result, error)
}

// wantsGraph says whether the code graph answers the lens. Impact is the graph's alone. Callers and
// callees go to the graph when they are deeper than one hop, or when no language server can help.
func (e *Env) wantsGraph(p Params, l api.Lens, kind api.Kind) bool {
	if e.Graph == nil {
		return false
	}

	switch kind {
	case api.KindImpact:
		return true
	case api.KindCallers, api.KindCallees:
		return l.Depth > 1 || !e.canUseLSP(p, l)
	}

	return false
}

// canUseLSP reports whether a language server may answer l. A lens that names only a symbol may end
// in any language; the language server path then finds out.
func (e *Env) canUseLSP(p Params, l api.Lens) bool {
	if e.LSP == nil {
		return false
	}

	if l.At == nil || l.At.Path == "" {
		return true
	}

	lang, ok := lsp.LanguageOf(l.At.Path)

	return ok && (lang != lsp.TypeScript || hasTSProject(p.Root))
}

// runGraph answers a lens from the code graph. withLSP lets it ask the language server too: for the
// first hop to cross-check, and as the fallback if the graph fails.
func (e *Env) runGraph(ctx context.Context, p Params, l api.Lens, kind api.Kind, res api.LensResult, st *Stats, withLSP bool) api.LensResult {
	name := anchor.Name(l)
	if name == "" {
		res.Gaps = append(res.Gaps, "a graph lens needs a symbol name: set symbol, or a query that is one identifier")

		return res
	}

	req := cbm.Request{Name: name, Dir: cbm.Inbound, Depth: l.Depth, Limit: p.EvidenceLimit}
	role := "impact"

	switch kind {
	case api.KindCallers:
		role = "caller"
	case api.KindCallees:
		req.Dir, role = cbm.Outbound, "callee"
	}

	if req.Depth < 1 {
		req.Depth = 1

		if kind == api.KindImpact {
			req.Depth = defaultImpactDepth
		}
	}

	if l.At != nil {
		req.Path = l.At.Path
	}

	graph, err := e.Graph.Trace(ctx, p.Root, req)
	st.countGraph(graph.Cached)

	if err != nil {
		return e.graphFailed(ctx, p, l, kind, res, st, err, name, withLSP)
	}

	res.Backends = append(res.Backends, backendCBM)

	// The cross-check can use up the time, and what is known by then stays in the answer.
	if secret := secretHits(ctx, p, graph.Hits); secret.err != nil {
		return tooLate(res, p, secret.err)
	}

	res.Gaps = append(res.Gaps, graph.Gaps...)

	found := make([]api.Evidence, 0, len(graph.Hits))

	for _, h := range graph.Hits {
		ev := api.Evidence{Path: h.Path, Line: h.Line, EndLine: h.EndLine, Symbol: h.Name, Role: role, Via: backendCBM, Hop: h.Hop}
		found = append(found, ev)
	}

	if withLSP && kind != api.KindImpact && e.canUseLSP(p, l) {
		found, res = e.crossCheck(ctx, p, l, kind, res, st, found)
	}

	sort.SliceStable(found, func(i, j int) bool { return found[i].Hop < found[j].Hop })

	var secrets []api.Evidence

	p.secrets = &secrets
	res = finishEvidence(ctx, res, p, found, "no result from the code graph", keepOrder)

	// The graph cut and counted before a path was seen, so its total can hold C3 hits.
	switch {
	case len(secrets) == 0:
		res.Total = max(res.Total, graph.Total)
	case graph.Truncated:
		res.Gaps = append(res.Gaps, lowerBoundGap)
	}

	if graph.Truncated {
		res.Truncated, res.Next = true, "refine"
	}

	return res
}

// crossCheck asks the language server for the first hop and marks the graph's hits that it
// confirms; hits only the server found are kept with their own source. Its hits in C3 files are
// kept too, unless the graph has the same place: the caller's finishEvidence drops and counts them.
func (e *Env) crossCheck(ctx context.Context, p Params, l api.Lens, kind api.Kind, res api.LensResult, st *Stats, found []api.Evidence) ([]api.Evidence, api.LensResult) {
	first := l
	first.Depth = 1

	var secrets []api.Evidence

	p.secrets = &secrets
	lspRes := e.runLanguage(ctx, p, first, kind, emptyResult(res.ID, res.Kind), st)

	res.Backends = append(res.Backends, lspRes.Backends...)

	if lspRes.Status == api.LensError {
		res.Gaps = append(res.Gaps, "language server cross-check failed: "+firstGap(lspRes))

		return found, res
	}

	for _, ev := range lspRes.Evidence {
		ev.Path = filepath.Join(p.Root, ev.Path)

		if i := matching(found, ev); i >= 0 {
			found[i].ConfirmedBy = append(found[i].ConfirmedBy, backendLSP)

			continue
		}

		found = append(found, ev)
	}

	// Two places are the same declaration, at any hop, when they share the line or the name. There can be tens of
	// thousands of them, so they are not compared one by one.
	known := map[place]bool{}
	names := func(ev api.Evidence) (line, symbol place) {
		return place{path: ev.Path, line: ev.Line}, place{path: ev.Path, line: -1, symbol: baseName(ev.Symbol)}
	}

	for _, ev := range found {
		line, symbol := names(ev)
		known[line], known[symbol] = true, true
	}

	for _, ev := range secrets {
		line, symbol := names(ev)
		if !known[line] && !known[symbol] {
			known[line], known[symbol] = true, true
			found = append(found, ev)
		}
	}

	return found, res
}

func matching(found []api.Evidence, ev api.Evidence) int {
	for i, f := range found {
		if f.Hop == 1 && f.Path == ev.Path && baseName(f.Symbol) == baseName(ev.Symbol) {
			return i
		}
	}

	return -1
}

func baseName(s string) string { return s[strings.LastIndex(s, ".")+1:] }

func firstGap(r api.LensResult) string {
	if len(r.Gaps) == 0 {
		return "unknown error"
	}

	return r.Gaps[len(r.Gaps)-1]
}

// graphFailed answers a lens whose graph call failed: callers and callees fall back to the
// language server, everything else reports the cause.
func (e *Env) graphFailed(ctx context.Context, p Params, l api.Lens, kind api.Kind, res api.LensResult, st *Stats, cause error, name string, withLSP bool) api.LensResult {
	if withLSP && (kind == api.KindCallers || kind == api.KindCallees) && e.canUseLSP(p, l) {
		out := e.runLanguage(ctx, p, l, kind, res, st)
		out.Gaps = append([]string{clip("code graph unavailable: " + shortCause(cause, p.Timeout))}, out.Gaps...)

		if out.Status == api.LensResolved {
			out.Status = api.LensPartial
		}

		return out
	}

	return graphGap(res, p, cause, name)
}

// graphGap reports why the code graph gave no answer for name. A symbol or project the graph does
// not know leaves the lens unresolved; any other cause is an error.
func graphGap(res api.LensResult, p Params, cause error, name string) api.LensResult {
	switch {
	case errors.Is(cause, cbm.ErrNotFound):
		res.Gaps = append(res.Gaps, fmt.Sprintf("%q not found in the code graph", name))
	case errors.Is(cause, cbm.ErrNotIndexed):
		res.Gaps = append(res.Gaps, "the project is not indexed in the code graph and reindexing is off")
	default:
		res.Status = api.LensError
		res.Gaps = append(res.Gaps, clip("code graph unavailable: "+shortCause(cause, p.Timeout)))
	}

	return res
}

// graphAfterLanguageServer answers a shallow callers or callees lens whose language server failed:
// the graph takes over, and the language server's failure stays in the gaps.
func (e *Env) graphAfterLanguageServer(ctx context.Context, p Params, l api.Lens, kind api.Kind, failed api.LensResult, st *Stats) api.LensResult {
	out := e.runGraph(ctx, p, l, kind, emptyResult(failed.ID, failed.Kind), st, false)
	out.Gaps = append(append([]string{}, failed.Gaps...), out.Gaps...)

	return out
}
