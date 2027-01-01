package lens

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/cbm"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/search"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
)

// classParams are langParams with the C3 patterns secrets and **/*.pem.
func classParams(root string) Params {
	p := langParams(root)
	p.Classes = dataclass.Rules{C3: []string{"secrets", "**/*.pem"}}
	// The concept fakes of these tests are registered under claude_p.
	p.ConceptMode = "claude_p"

	return p
}

func TestEverySearchLeavesOutSecretFiles(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.ts": "export function run() {}\n"})

	// Spare capacity: an append in place would write into the caller's array.
	scope := append(make([]string, 0, 8), "**/*.ts")

	for _, l := range []api.Lens{
		{ID: "text", Kind: api.KindText, Query: "run", Scope: scope},
		{ID: "symbol", Kind: api.KindSymbol, Symbol: "run", Scope: scope},
		{ID: "anchor and fallback", Kind: api.KindDefinition, Symbol: "run", Scope: scope},
	} {
		fake := &fakeSearch{
			res: search.Result{Hits: []search.Hit{{Path: "a.ts", Line: 1}}, Total: 1},
			ask: []string{"secrets", "secrets/s.ts", "a.pem", "a.ts"},
		}
		env := langEnv(fake, &fakeProvider{err: errors.New("no server")})

		env.Run(context.Background(), classParams(root), l)

		if len(fake.calls) == 0 {
			t.Errorf("%s: no search", l.ID)
		}

		for i, q := range fake.calls {
			if !slices.Equal(q.Globs, scope) {
				t.Errorf("%s: globs = %q, want the scope as it is", l.ID, q.Globs)
			}

			wantExcluded(t, fake.excluded[i], map[string]bool{"secrets": true, "secrets/s.ts": true, "a.pem": true, "a.ts": false})
		}

		if env.Search != Searcher(fake) {
			t.Errorf("%s: the shared environment changed", l.ID)
		}
	}

	if full := scope[:cap(scope)]; full[1] != "" {
		t.Errorf("the scope of the caller was written to: %q", full)
	}
}

// countdown is a context that ends itself when it is looked at for the last time of a number.
type countdown struct {
	context.Context

	cancel context.CancelFunc
	looks  atomic.Int64
	last   int64
}

func countdownFrom(looks int64) *countdown {
	ctx, cancel := context.WithCancel(context.Background())

	return &countdown{Context: ctx, cancel: cancel, last: looks}
}

func (c *countdown) Err() error {
	if c.looks.Add(1) == c.last {
		c.cancel()
	}

	return c.Context.Err()
}

// listed is a git that lists these files.
type listed []string

func (l listed) Listing(context.Context, string) (files, repos []string, err error) {
	return l, nil, nil
}

func TestExcludeEndsWithTheContextOfTheSearch(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.ts": "needle\n", "secrets/s.ts": "needle\n"})

	secret := make([]string, 0, 10_001)
	for i := range cap(secret) - 1 {
		secret = append(secret, fmt.Sprintf("other%d", i))
	}

	secret = append(secret, "secrets")

	// While the time lasts, the search answers and leaves the secret file out.
	q := search.Query{Root: root, Pattern: "needle", Limit: 10}
	text := search.Searcher{Git: listed{"a.ts", "secrets/s.ts"}}

	res, err := openSearch{Searcher: text, secret: secret}.Search(context.Background(), q)
	if err != nil || len(res.Hits) != 1 || res.Hits[0].Path != "a.ts" {
		t.Fatalf("result = %+v, %v; want the hit in a.ts", res, err)
	}

	// A search looks at its context far less often than the patterns do.
	ctx := countdownFrom(5_000)
	defer ctx.cancel()

	res, err = openSearch{Searcher: text, secret: secret}.Search(ctx, q)
	if !errors.Is(err, context.Canceled) || len(res.Hits) != 0 {
		t.Errorf("result = %+v, %v; want the error of the context", res, err)
	}

	if n := ctx.looks.Load(); n > 6_000 {
		t.Errorf("the patterns were tried on: %d looks at the context", n)
	}

	// What was not decided in time is excluded, a secret file before all.
	for _, looks := range []int64{1, 5_000} {
		ctx := countdownFrom(looks)
		defer ctx.cancel()

		// A search that has not seen the end itself gives no part of a result either.
		fake := &fakeSearch{ask: []string{"a.ts", "secrets/s.ts"}, res: search.Result{Hits: []search.Hit{{Path: "b.ts", Line: 1}}, Total: 1}}
		if res, err := (openSearch{Searcher: fake, secret: secret}).Search(ctx, q); !errors.Is(err, context.Canceled) || len(res.Hits) != 0 {
			t.Errorf("result = %+v, %v; want the error of the context", res, err)
		}

		wantExcluded(t, fake.excluded[0], map[string]bool{"a.ts": true, "secrets/s.ts": true})
	}
}

// wantExcluded checks which paths a query keeps from being opened.
func wantExcluded(t *testing.T, got, want map[string]bool) {
	t.Helper()

	if !maps.Equal(got, want) {
		t.Errorf("Exclude = %v, want %v", got, want)
	}
}

func TestALensOnASecretFileStartsNoBackend(t *testing.T) {
	root := tsRepo(t, map[string]string{"secrets/s.ts": "export const hiddenName = 1\n"})

	if err := os.Symlink("secrets/s.ts", abs(root, "link.ts")); err != nil {
		t.Fatal(err)
	}

	for _, l := range []api.Lens{
		{ID: "outline", Kind: api.KindOutline, Query: "q", At: &api.Pos{Path: "secrets/s.ts", Line: 1}},
		{ID: "outline by scope", Kind: api.KindOutline, Query: "q", Scope: []string{"secrets/s.ts"}},
		{ID: "outline of a link", Kind: api.KindOutline, Query: "q", At: &api.Pos{Path: "link.ts", Line: 1}},
		{ID: "definition", Kind: api.KindDefinition, Query: "q", At: &api.Pos{Path: "secrets/s.ts", Line: 1}},
		{ID: "references of a link", Kind: api.KindReferences, Query: "q", At: &api.Pos{Path: "link.ts", Line: 1}},
		{ID: "impact", Kind: api.KindImpact, Symbol: "hiddenName", At: &api.Pos{Path: "secrets/s.ts", Line: 1}},
		{ID: "text", Kind: api.KindText, Query: "q", At: &api.Pos{Path: "secrets/s.ts", Line: 1}},
	} {
		search, prov, graph := &fakeSearch{}, &fakeProvider{lang: &fakeLanguage{}}, &fakeGraph{}
		env := langEnv(search, prov)
		env.Graph = graph

		got, st := env.Run(context.Background(), classParams(root), l)

		named := "secrets/s.ts"
		if l.At != nil {
			named = l.At.Path
		}

		if want := named + " is C3 (data_classes.c3 pattern secrets)"; got.ID != l.ID || got.Kind != l.Kind || got.Status != api.LensUnresolved || !slices.Equal(got.Gaps, []string{want}) || got.Evidence == nil || len(got.Evidence) != 0 || got.Backends == nil {
			t.Errorf("%s: result = %+v, want the gap %q", l.ID, got, want)
		}

		if len(search.calls)+len(prov.asked)+len(graph.reqs) != 0 || st.LSP {
			t.Errorf("%s: %d searches, %d servers, %d traces", l.ID, len(search.calls), len(prov.asked), len(graph.reqs))
		}
	}
}

// leaks reports whether any text of the result holds word.
func leaks(t *testing.T, res api.LensResult, word string) bool {
	t.Helper()

	raw, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}

	return strings.Contains(string(raw), word)
}

func TestSecretReferencesTakeNoPlaceOfTheLimit(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.ts": "x\n"})

	for _, c := range []struct {
		open, shown int
		truncated   bool
	}{{10, 8, true}, {3, 3, false}} {
		var locs []lsp.Location

		// secrets/ sorts before src/, so a cut before the filter would leave nothing.
		for i := range 8 {
			locs = append(locs, lsp.Location{Path: abs(root, fmt.Sprintf("secrets/s%d.ts", i)), Line: i})
		}

		for i := range c.open {
			locs = append(locs, lsp.Location{Path: abs(root, fmt.Sprintf("src/f%d.ts", i)), Line: i})
		}

		got, _ := langEnv(&fakeSearch{}, &fakeProvider{lang: &fakeLanguage{locs: locs}}).Run(context.Background(), classParams(root), api.Lens{ID: "l", Kind: api.KindReferences, Query: "q", At: &api.Pos{Path: "a.ts", Line: 1}})

		if got.Status != api.LensResolved || len(got.Evidence) != c.shown || got.Total != c.open || got.Truncated != c.truncated {
			t.Errorf("%d open references: %+v", c.open, got)
		}

		if want := []string{"8 results in C3 files were dropped (pattern secrets)"}; !slices.Equal(got.Gaps, want) || leaks(t, got, "secrets/") {
			t.Errorf("gaps = %q, want %q and no place in secrets/", got.Gaps, want)
		}
	}
}

func TestMoreNamesNoDeclarationOfASecretFile(t *testing.T) {
	var found []api.Evidence

	for i := range 12 {
		found = append(found, api.Evidence{Path: "/r/secrets/s.ts", Line: i + 1, Symbol: fmt.Sprintf("hidden%d", i)}, api.Evidence{Path: "/r/a.ts", Line: i + 1, Symbol: fmt.Sprintf("open%d", i)})
	}

	got := finishEvidence(context.Background(), api.LensResult{Kind: api.KindOutline}, classParams("/r"), found, "none", keepOrder)

	if len(got.Evidence) != 8 || got.Total != 12 || got.More != "open8:9 open9:10 open10:11 open11:12" || leaks(t, got, "hidden") {
		t.Errorf("result = %+v", got)
	}
}

func TestSecretFindingsTakeNoPlaceOfTheLimit(t *testing.T) {
	for _, c := range []struct {
		open, shown int
		truncated   bool
	}{{10, 8, true}, {3, 3, false}} {
		concept := &fakeConcept{}

		for i := range 8 {
			concept.found = append(concept.found, Finding{Path: "secrets/s.go", Line: i + 1, Symbol: "hiddenSymbol", Role: "hiddenRole"})
		}

		for i := range c.open {
			concept.found = append(concept.found, Finding{Path: "src/f.go", Line: i + 1})
		}

		env, _, l := conceptEnv(concept)

		got, _ := env.Run(context.Background(), classParams("/r"), l)
		if got.Status != api.LensResolved || len(got.Evidence) != c.shown || got.Total != c.open || got.Truncated != c.truncated {
			t.Errorf("%d open findings: %+v", c.open, got)
		}

		if !slices.Contains(got.Gaps, "8 results in C3 files were dropped (pattern secrets)") || leaks(t, got, "hidden") {
			t.Errorf("result = %+v, want the gap and no symbol or role", got)
		}
	}
}

func TestOnlySecretResultsAreUnresolvedWithTheReason(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.ts": "x\n"})
	want := []string{"1 results in C3 files were dropped (pattern **/*.pem)"}

	concept, _, question := conceptEnv(&fakeConcept{found: []Finding{{Path: "k/a.pem", Line: 1}}})

	for name, c := range map[string]struct {
		env  *Env
		lens api.Lens
	}{
		"language server": {langEnv(&fakeSearch{}, &fakeProvider{lang: &fakeLanguage{locs: []lsp.Location{{Path: abs(root, "k/a.pem")}}}}),
			api.Lens{ID: "l", Kind: api.KindReferences, Query: "q", At: &api.Pos{Path: "a.ts", Line: 1}}},
		"concept": {concept, question},
		"graph": {graphEnv(&fakeGraph{res: cbm.Result{Total: 1, Hits: []cbm.Hit{graphHit(root, "x", "k/a.pem", 1, 1)}}}, nil),
			api.Lens{ID: "l", Kind: api.KindImpact, Symbol: "run"}},
	} {
		got, _ := c.env.Run(context.Background(), classParams(root), c.lens)
		if got.Status != api.LensUnresolved || got.Total != 0 || len(got.Evidence) != 0 || !slices.Equal(got.Gaps, want) {
			t.Errorf("%s: %+v, want unresolved with %q", name, got, want)
		}
	}
}

func TestGraphTotalsWithSecretHits(t *testing.T) {
	root := t.TempDir()

	hits := func(open, secret int) []cbm.Hit {
		var out []cbm.Hit
		for i := range open {
			out = append(out, graphHit(root, fmt.Sprintf("f%d", i), "src/f.go", i+1, 1))
		}

		for i := range secret {
			out = append(out, graphHit(root, "hiddenSymbol", "secrets/s.go", i+1, 1))
		}

		return out
	}

	dropped := "1 results in C3 files were dropped (pattern secrets)"

	for _, c := range []struct {
		name  string
		res   cbm.Result
		total int
		gaps  []string
	}{
		{"complete", cbm.Result{Total: 3, Hits: hits(2, 1)}, 2, []string{dropped}},
		{"truncated", cbm.Result{Total: 20, Truncated: true, Hits: hits(7, 1)}, 7,
			[]string{dropped, "the total is a lower bound: files of graph results beyond the limit were not checked"}},
		{"truncated without a secret hit", cbm.Result{Total: 20, Truncated: true, Hits: hits(8, 0)}, 20, []string{}},
	} {
		got, _ := graphEnv(&fakeGraph{res: c.res}, nil).Run(context.Background(), classParams(root), api.Lens{ID: "i", Kind: api.KindImpact, Symbol: "run"})

		if got.Total != c.total || got.Truncated != c.res.Truncated || (got.Next == "refine") != c.res.Truncated || !slices.Equal(got.Gaps, c.gaps) || leaks(t, got, "hiddenSymbol") {
			t.Errorf("%s: %+v, want total %d and the gaps %q", c.name, got, c.total, c.gaps)
		}
	}
}

// The cross-check drops what the language server found in C3 files; the lens still counts it, but
// not a place that the graph reported too.
func TestSecretCallersOfTheCrossCheckAreCounted(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.ts": "function run() {}\n"})
	open := graphHit(root, "open", "src/f.ts", 1, 1)
	secret := graphHit(root, "hiddenSymbol", "secrets/s.ts", 4, 1)
	deeper := graphHit(root, "hiddenSymbol", "secrets/s.ts", 4, 2)
	lowerBound := "the total is a lower bound: files of graph results beyond the limit were not checked"

	for _, c := range []struct {
		name   string
		graph  cbm.Result
		status api.LensStatus
		total  int
		gaps   []string
	}{
		{"no graph hit", cbm.Result{}, api.LensUnresolved, 0, []string{"1 results in C3 files were dropped (pattern secrets)"}},
		{"open graph hit", cbm.Result{Total: 1, Hits: []cbm.Hit{open}}, api.LensResolved, 1, []string{"1 results in C3 files were dropped (pattern secrets)"}},
		{"truncated graph", cbm.Result{Total: 20, Truncated: true, Hits: []cbm.Hit{open}}, api.LensResolved, 1, []string{"1 results in C3 files were dropped (pattern secrets)", lowerBound}},
		{"same place", cbm.Result{Total: 2, Hits: []cbm.Hit{open, secret}}, api.LensResolved, 1, []string{"1 results in C3 files were dropped (pattern secrets)"}},
		{"same place, deeper hop", cbm.Result{Total: 2, Hits: []cbm.Hit{open, deeper}}, api.LensResolved, 1, []string{"1 results in C3 files were dropped (pattern secrets)"}},
		{"another place", cbm.Result{Total: 2, Hits: []cbm.Hit{open, graphHit(root, "hiddenOther", "secrets/o.ts", 9, 1)}}, api.LensResolved, 1, []string{"2 results in C3 files were dropped (pattern secrets)"}},
	} {
		lang := &fakeLanguage{calls: []lsp.Call{{Name: "hiddenSymbol", Path: abs(root, "secrets/s.ts"), Line: 3}}}

		got, _ := graphEnv(&fakeGraph{res: c.graph}, &fakeProvider{lang: lang}).Run(context.Background(), classParams(root),
			api.Lens{ID: "c", Kind: api.KindCallers, Query: "q", Symbol: "run", Depth: 2, At: &api.Pos{Path: "a.ts", Line: 1}})

		if !slices.Contains(got.Backends, backendLSP) || got.Status != c.status || got.Total != c.total || len(got.Evidence) != c.total || !slices.Equal(got.Gaps, c.gaps) || leaks(t, got, "hidden") || leaks(t, got, "secrets/") {
			t.Errorf("%s: %+v, want %s, total %d and the gaps %q", c.name, got, c.status, c.total, c.gaps)
		}
	}
}

func TestImpactOfADiffLeavesOutSecretFiles(t *testing.T) {
	before := "package a\n\nfunc %s() {\n}\n"
	after := "package a\n\nfunc %s() {\n\tx()\n}\n"
	root := diffRepo(t,
		map[string]string{"a.go": fmt.Sprintf(before, "One"), "secrets/s.go": fmt.Sprintf(before, "HiddenName")},
		map[string]string{"a.go": fmt.Sprintf(after, "One"), "secrets/s.go": fmt.Sprintf(after, "HiddenName")})

	g := &fakeGraph{res: cbm.Result{Total: 20, Truncated: true, Hits: []cbm.Hit{graphHit(root, "m", "m.go", 1, 1), graphHit(root, "hiddenCaller", "secrets/x.go", 1, 1)}}}
	p := diffParams(root)
	p.Classes = dataclass.Rules{C3: []string{"secrets"}}

	got, _ := diffEnv(g, nil, &fakeSearch{}).Run(context.Background(), p, diffLens)

	if !slices.Equal(traced(g), []string{"One"}) || !slices.Equal(described(got.Evidence), []string{"m.go:1 m impact 1 through One"}) || got.Total != 1 || !got.Truncated {
		t.Errorf("result = %+v, traced %q", got, traced(g))
	}

	for _, want := range []string{
		"1 changed file is C3 and was not read (pattern secrets)",
		"1 results in C3 files were dropped (pattern secrets)",
		"the total is a lower bound: files of graph results beyond the limit were not checked",
		"showing 1 of about 1 result",
	} {
		if !slices.Contains(got.Gaps, want) {
			t.Errorf("gaps = %q, want %q", got.Gaps, want)
		}
	}

	if leaks(t, got, "HiddenName") || leaks(t, got, "hiddenCaller") || leaks(t, got, "secrets/") {
		t.Errorf("the result names something of a C3 file: %+v", got)
	}
}

func TestSearchesLeaveOutThePlainFileOfATrailingGlobstar(t *testing.T) {
	fake := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "private", Line: 1}, {Path: "a.ts", Line: 1}}, Total: 2}, ask: []string{"private", "private/x", "a.ts"}}
	root := tsRepo(t, map[string]string{"a.ts": "run\n", "private": "run\n"})
	p := langParams(root)
	p.Classes = dataclass.Rules{C3: []string{"private/**"}}

	got, _ := langEnv(fake, &fakeProvider{}).Run(context.Background(), p, api.Lens{ID: "l", Kind: api.KindText, Query: "run"})

	if len(fake.calls) != 1 || len(fake.calls[0].Globs) != 0 {
		t.Fatalf("searches = %+v, want one without globs", fake.calls)
	}

	wantExcluded(t, fake.excluded[0], map[string]bool{"private": true, "private/x": true, "a.ts": false})

	// A hit that a search returns nevertheless is dropped.
	if want := []string{"1 results in C3 files were dropped (pattern private/**)"}; got.Total != 1 || len(got.Evidence) == 0 || got.Evidence[0].Path != "a.ts" || !slices.Equal(got.Gaps, want) || leaks(t, got, `"private"`) {
		t.Errorf("result = %+v", got)
	}
}

func TestResultsUnderALinkToASecretFileAreDropped(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.ts": "x\n", "secrets/s.ts": "x\n"})

	if err := os.Symlink("secrets/s.ts", abs(root, "link.ts")); err != nil {
		t.Fatal(err)
	}

	locs := []lsp.Location{{Path: abs(root, "link.ts"), Line: 2}, {Path: abs(root, "a.ts"), Line: 0}}

	got, _ := langEnv(&fakeSearch{}, &fakeProvider{lang: &fakeLanguage{locs: locs}}).Run(context.Background(), classParams(root), api.Lens{ID: "l", Kind: api.KindReferences, Query: "q", At: &api.Pos{Path: "a.ts", Line: 1}})

	if want := []string{"1 results in C3 files were dropped (pattern secrets)"}; got.Total != 1 || len(got.Evidence) != 1 || got.Evidence[0].Path != "a.ts" || !slices.Equal(got.Gaps, want) || leaks(t, got, "link.ts") {
		t.Errorf("result = %+v", got)
	}
}

// Where such a link leads is not looked up, so it counts as C3, with a reason that names no pattern.
func TestAResultBehindTooManyLinksIsDropped(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.ts": "x\n"})

	if err := os.Symlink("loop.ts", abs(root, "loop.ts")); err != nil {
		t.Fatal(err)
	}

	env := langEnv(&fakeSearch{}, &fakeProvider{lang: &fakeLanguage{locs: []lsp.Location{{Path: abs(root, "loop.ts")}, {Path: abs(root, "a.ts")}}}})

	got, _ := env.Run(context.Background(), classParams(root), api.Lens{ID: "l", Kind: api.KindReferences, Query: "q", At: &api.Pos{Path: "a.ts", Line: 1}})
	if want := []string{"1 results in C3 files were dropped (more than 40 links)"}; got.Status != api.LensResolved || len(got.Evidence) != 1 || got.Evidence[0].Path != "a.ts" || !slices.Equal(got.Gaps, want) {
		t.Errorf("result = %+v, want a.ts and %q", got, want)
	}

	got, _ = env.Run(context.Background(), classParams(root), api.Lens{ID: "l", Kind: api.KindReferences, Query: "q", At: &api.Pos{Path: "loop.ts", Line: 1}})
	if want := []string{"loop.ts counts as C3 (more than 40 links)"}; got.Status != api.LensUnresolved || len(got.Evidence) != 0 || !slices.Equal(got.Gaps, want) {
		t.Errorf("result = %+v, want %q", got, want)
	}
}
