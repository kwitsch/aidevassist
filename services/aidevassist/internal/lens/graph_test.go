package lens

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/cbm"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/search"
)

type fakeGraph struct {
	res cbm.Result
	err error
	// byName replaces res and err for the symbols it names.
	byName map[string]graphAnswer
	reqs   []cbm.Request
	end    func() // called with every answer, nil for nothing
}

type graphAnswer struct {
	res cbm.Result
	err error
}

func (f *fakeGraph) Trace(_ context.Context, _ string, r cbm.Request) (cbm.Result, error) {
	f.reqs = append(f.reqs, r)

	if f.end != nil {
		f.end()
	}

	if a, ok := f.byName[r.Name]; ok {
		return a.res, a.err
	}

	return f.res, f.err
}

func graphEnv(g Graph, prov Provider) *Env {
	search := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "a.ts", Line: 1}}, Total: 1}}

	return &Env{Search: search, LSP: prov, Graph: g, Slots: make(chan struct{}, 2)}
}

func hits(root string) cbm.Result {
	return cbm.Result{Total: 3, Hits: []cbm.Hit{
		{Name: "main", Path: root + "/m.ts", Line: 7, EndLine: 12, Hop: 1},
		{Name: "boot", Path: root + "/b.ts", Line: 3, Hop: 2},
	}}
}

func TestImpactIsAnsweredByTheGraph(t *testing.T) {
	root := t.TempDir()
	g := &fakeGraph{res: hits(root)}

	got, st := graphEnv(g, nil).Run(context.Background(), langParams(root), api.Lens{ID: "i", Kind: api.KindImpact, Query: "run", Symbol: "run"})

	if got.Status != api.LensResolved || len(got.Evidence) != 2 || strings.Join(got.Backends, ",") != "cbm" || st.LSP {
		t.Fatalf("result = %+v", got)
	}

	e := got.Evidence[0]
	if e.Path != "m.ts" || e.Line != 7 || e.EndLine != 12 || e.Symbol != "main" || e.Hop != 1 || e.Role != "impact" || e.Via != "cbm" {
		t.Fatalf("evidence[0] = %+v", e)
	}

	if got.Evidence[1].Hop != 2 {
		t.Fatalf("hop order lost: %+v", got.Evidence)
	}

	if len(g.reqs) != 1 || g.reqs[0].Name != "run" || g.reqs[0].Dir != cbm.Inbound || g.reqs[0].Depth != 3 || g.reqs[0].Limit != 8 {
		t.Fatalf("request = %+v, want inbound depth 3 limit 8", g.reqs)
	}
}

func TestImpactWithoutGraphStaysUnresolved(t *testing.T) {
	got, _ := graphEnv(nil, nil).Run(context.Background(), langParams(t.TempDir()), api.Lens{ID: "i", Kind: api.KindImpact, Symbol: "run"})

	if got.Status != api.LensUnresolved || len(got.Gaps) != 1 {
		t.Fatalf("result = %+v", got)
	}
}

func TestImpactNeedsASymbolName(t *testing.T) {
	g := &fakeGraph{}

	got, _ := graphEnv(g, nil).Run(context.Background(), langParams(t.TempDir()), api.Lens{ID: "i", Kind: api.KindImpact, Query: "what breaks if I change the cache?"})

	if got.Status != api.LensUnresolved || len(g.reqs) != 0 || !strings.Contains(strings.Join(got.Gaps, " "), "symbol") {
		t.Fatalf("result = %+v, graph calls %d", got, len(g.reqs))
	}
}

func TestDirectionAndDepthFollowTheLens(t *testing.T) {
	root := t.TempDir()
	g := &fakeGraph{res: hits(root)}
	env := graphEnv(g, nil)

	env.Run(context.Background(), langParams(root), api.Lens{ID: "c", Kind: api.KindCallees, Symbol: "run", Depth: 2})
	env.Run(context.Background(), langParams(root), api.Lens{ID: "c", Kind: api.KindImpact, Symbol: "run", Depth: 1, At: &api.Pos{Path: "a/b.go"}})

	if g.reqs[0].Dir != cbm.Outbound || g.reqs[0].Depth != 2 {
		t.Errorf("callees request = %+v", g.reqs[0])
	}

	if g.reqs[1].Dir != cbm.Inbound || g.reqs[1].Depth != 1 || g.reqs[1].Path != "a/b.go" {
		t.Errorf("impact request = %+v, want the anchor path passed on", g.reqs[1])
	}
}

func TestShallowCallersStayWithTheLanguageServer(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.ts": "x\n"})
	g := &fakeGraph{res: hits(root)}
	lang := &fakeLanguage{calls: []lsp.Call{{Name: "main", Path: abs(root, "m.ts"), Line: 6}}}

	got, _ := graphEnv(g, &fakeProvider{lang: lang}).Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindCallers, Query: "q", At: &api.Pos{Path: "a.ts", Line: 1}})

	if len(g.reqs) != 0 || got.Evidence[0].Via != "lsp" {
		t.Fatalf("graph calls %d, result %+v; depth 1 with a language server needs no graph", len(g.reqs), got)
	}
}

func TestDeepCallersMergeGraphAndLanguageServerAndConfirm(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.ts": "x\n"})
	g := &fakeGraph{res: hits(root)}
	lang := &fakeLanguage{calls: []lsp.Call{
		{Name: "main", Path: abs(root, "m.ts"), Line: 6},
		{Name: "extra", Path: abs(root, "x.ts"), Line: 1},
	}}

	got, st := graphEnv(g, &fakeProvider{lang: lang}).Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindCallers, Query: "q", Symbol: "run", Depth: 2, At: &api.Pos{Path: "a.ts", Line: 1}})

	if got.Status != api.LensResolved || len(got.Evidence) != 3 || !st.LSP {
		t.Fatalf("result = %+v, stats %+v", got, st)
	}

	byName := map[string]api.Evidence{}
	for _, e := range got.Evidence {
		byName[e.Symbol] = e
	}

	if m := byName["main"]; m.Via != "cbm" || len(m.ConfirmedBy) != 1 || m.ConfirmedBy[0] != "lsp" {
		t.Errorf("main = %+v, want cbm confirmed by lsp", m)
	}

	if b := byName["boot"]; b.Hop != 2 || len(b.ConfirmedBy) != 0 {
		t.Errorf("boot = %+v", b)
	}

	if x := byName["extra"]; x.Via != "lsp" || x.Hop != 1 {
		t.Errorf("extra = %+v, want the language server's own hit kept", x)
	}

	if got.Evidence[len(got.Evidence)-1].Hop != 2 {
		t.Errorf("evidence must be ordered by hop: %+v", got.Evidence)
	}

	if !strings.Contains(strings.Join(got.Backends, ","), "cbm") || !strings.Contains(strings.Join(got.Backends, ","), "lsp") {
		t.Errorf("backends = %v", got.Backends)
	}

	for _, gap := range got.Gaps {
		if strings.Contains(gap, "needs the code graph") {
			t.Errorf("the depth gap does not apply when the graph answered: %v", got.Gaps)
		}
	}
}

func TestCallersWithoutATypeScriptProjectUseOnlyTheGraph(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.ts"), []byte("run()\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	g := &fakeGraph{res: hits(root)}
	prov := &fakeProvider{lang: &fakeLanguage{}}

	got, st := graphEnv(g, prov).Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindCallers, Symbol: "run"})

	if got.Status != api.LensResolved || st.LSP || prov.lang.released != 0 || len(prov.asked) != 0 || got.Evidence[0].Via != "cbm" {
		t.Fatalf("result = %+v stats %+v", got, st)
	}
}

func TestGraphFailureFallsBackToTheLanguageServerWithAGap(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.ts": "x\n"})
	g := &fakeGraph{err: errors.New("cbm down")}
	lang := &fakeLanguage{calls: []lsp.Call{{Name: "main", Path: abs(root, "m.ts"), Line: 6}}}

	got, _ := graphEnv(g, &fakeProvider{lang: lang}).Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindCallers, Query: "q", Symbol: "run", Depth: 2, At: &api.Pos{Path: "a.ts", Line: 1}})

	if len(got.Evidence) != 1 || got.Evidence[0].Via != "lsp" || got.Status != api.LensPartial {
		t.Fatalf("result = %+v, want a partial lsp answer", got)
	}

	if !strings.Contains(strings.Join(got.Gaps, " "), "code graph unavailable: cbm down") {
		t.Fatalf("gaps = %v", got.Gaps)
	}
}

func TestGraphErrorsWithoutFallback(t *testing.T) {
	root := t.TempDir()

	cases := []struct {
		err    error
		status api.LensStatus
		gap    string
	}{
		{cbm.ErrNotFound, api.LensUnresolved, "not found in the code graph"},
		{cbm.ErrNotIndexed, api.LensUnresolved, "not indexed"},
		{errors.New("boom"), api.LensError, "boom"},
	}

	for _, c := range cases {
		got, _ := graphEnv(&fakeGraph{err: c.err}, nil).Run(context.Background(), langParams(root), api.Lens{ID: "i", Kind: api.KindImpact, Symbol: "run"})

		if got.Status != c.status || !strings.Contains(strings.Join(got.Gaps, " "), c.gap) {
			t.Errorf("%v: result = %+v", c.err, got)
		}
	}
}

func TestGraphTruncationAndGapsArePassedOn(t *testing.T) {
	root := t.TempDir()
	res := hits(root)
	res.Truncated, res.Gaps = true, []string{"code graph index is stale: the working tree changed after it was built"}

	got, _ := graphEnv(&fakeGraph{res: res}, nil).Run(context.Background(), langParams(root), api.Lens{ID: "i", Kind: api.KindImpact, Symbol: "run"})

	if !got.Truncated || got.Next != "refine" || got.Total != 3 || len(got.Gaps) != 1 || !strings.Contains(got.Gaps[0], "stale") {
		t.Fatalf("result = %+v", got)
	}
}

func TestGraphHitsOutsideTheRootAreDropped(t *testing.T) {
	root := t.TempDir()
	res := cbm.Result{Total: 2, Hits: []cbm.Hit{{Name: "a", Path: root + "/a.go", Line: 1, Hop: 1}, {Name: "b", Path: "/elsewhere/b.go", Line: 1, Hop: 1}}}

	got, _ := graphEnv(&fakeGraph{res: res}, nil).Run(context.Background(), langParams(root), api.Lens{ID: "i", Kind: api.KindImpact, Symbol: "run"})

	if len(got.Evidence) != 1 || got.Evidence[0].Path != "a.go" || !strings.Contains(strings.Join(got.Gaps, " "), "outside the root") {
		t.Fatalf("result = %+v", got)
	}
}

func TestEmptyGraphAnswerIsUnresolved(t *testing.T) {
	got, _ := graphEnv(&fakeGraph{}, nil).Run(context.Background(), langParams(t.TempDir()), api.Lens{ID: "i", Kind: api.KindImpact, Symbol: "run"})

	if got.Status != api.LensUnresolved || len(got.Gaps) == 0 {
		t.Fatalf("result = %+v", got)
	}
}

func TestShallowCallersUseTheGraphWhenTheLanguageServerIsUnavailable(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.ts": "run()\n"})
	g := &fakeGraph{res: hits(root)}

	got, st := graphEnv(g, &fakeProvider{err: errors.New("initialize failed")}).Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindCallers, Query: "q", Symbol: "run"})

	if got.Status != api.LensResolved || len(got.Evidence) != 2 || got.Evidence[0].Via != "cbm" || len(g.reqs) != 1 || st.LSP {
		t.Fatalf("result = %+v, graph calls %d", got, len(g.reqs))
	}

	if !strings.Contains(strings.Join(got.Gaps, " "), "language server unavailable") {
		t.Errorf("gaps = %v, want the language server's failure named", got.Gaps)
	}
}

func TestShallowCallersKeepTheLanguageServerErrorWhenTheGraphFailsToo(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.ts": "run()\n"})

	got, _ := graphEnv(&fakeGraph{err: errors.New("cbm down")}, &fakeProvider{err: errors.New("initialize failed")}).Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindCallers, Query: "q", Symbol: "run"})

	gaps := strings.Join(got.Gaps, " ")
	if got.Status != api.LensError || !strings.Contains(gaps, "language server unavailable") || !strings.Contains(gaps, "code graph unavailable") {
		t.Fatalf("result = %+v", got)
	}
}

func TestGraphLookupsAreCounted(t *testing.T) {
	root := t.TempDir()
	cached := hits(root)
	cached.Cached = true

	named := api.Lens{ID: "i", Kind: api.KindImpact, Query: "who calls run", Symbol: "run"}
	nameless := api.Lens{ID: "i", Kind: api.KindImpact, Query: "what breaks if I change the cache?"}

	cases := map[string]struct {
		graph        *fakeGraph
		lens         api.Lens
		hits, misses int
	}{
		"hit":              {&fakeGraph{res: cached}, named, 1, 0},
		"miss":             {&fakeGraph{res: hits(root)}, named, 0, 1},
		"error":            {&fakeGraph{err: errors.New("cbm down")}, named, 0, 1},
		"no symbol to ask": {&fakeGraph{res: hits(root)}, nameless, 0, 0},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, st := graphEnv(c.graph, nil).Run(context.Background(), langParams(root), c.lens)

			if st.GraphHits != c.hits || st.GraphMisses != c.misses || st.VerdictHits != 0 || st.VerdictMisses != 0 {
				t.Errorf("stats = %+v, want %d graph hits, %d graph misses and no verdicts", st, c.hits, c.misses)
			}
		})
	}
}
