package lens

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/search"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
)

type fakeSearch struct {
	mu    sync.Mutex
	calls []search.Query
	res   search.Result
	err   error
	block bool

	ask      []string          // asked of Query.Exclude while the search runs: later its context is over
	excluded []map[string]bool // the answers, nil for a query without Exclude
	end      func()            // called with every answer, nil for nothing
}

func (f *fakeSearch) Search(ctx context.Context, q search.Query) (search.Result, error) {
	f.mu.Lock()
	f.calls = append(f.calls, q)
	f.excluded = append(f.excluded, asked(q, f.ask))
	f.mu.Unlock()

	if f.block {
		<-ctx.Done()

		return search.Result{}, ctx.Err()
	}

	if f.end != nil {
		f.end()
	}

	return skipped(f.res, q), f.err
}

func asked(q search.Query, names []string) map[string]bool {
	if q.Exclude == nil {
		return nil
	}

	answers := map[string]bool{}
	for _, name := range names {
		answers[name] = q.Exclude(name)
	}

	return answers
}

// skipped applies Query.Skip and then the limit of a query with one, as the text search does.
func skipped(res search.Result, q search.Query) search.Result {
	if q.Skip == nil {
		return res
	}

	hits := res.Hits
	res.Hits = nil

	for _, h := range hits {
		switch {
		case q.Skip(h.Path):
			res.Skipped++
		case len(res.Hits) < q.Limit:
			res.Hits = append(res.Hits, h)
		default:
			res.Truncated = true
		}
	}

	return res
}

// newEnv is an environment with one search slot.
func newEnv(f *fakeSearch) *Env {
	return &Env{Search: f, Slots: make(chan struct{}, 1)}
}

var params = Params{Root: "/repo", EvidenceLimit: 8, Timeout: time.Second}

func TestTextLensWithHits(t *testing.T) {
	f := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "a.go", Line: 3}, {Path: "pkg/b.go", Line: 9}}, Total: 2}}

	got, _ := newEnv(f).Run(context.Background(), params, api.Lens{ID: "l", Kind: api.KindText, Query: "Run", Scope: []string{"*.go"}, At: &api.Pos{Path: "x", Line: 1}})

	if got.Status != api.LensResolved || got.Kind != api.KindText || len(got.Backends) != 1 || got.Backends[0] != "text" {
		t.Errorf("result = %+v", got)
	}

	if len(got.Evidence) != 2 || !reflect.DeepEqual(got.Evidence[0], api.Evidence{Path: "a.go", Line: 3, Role: "match", Via: "text"}) || got.Total != 2 || got.Truncated || len(got.Gaps) != 0 {
		t.Errorf("evidence %+v total %d gaps %v", got.Evidence, got.Total, got.Gaps)
	}

	q := f.calls[0]
	if q.Root != "/repo" || q.Pattern != "Run" || q.Word || q.Limit != 8*spreadFactor || len(q.Globs) != 1 || q.Globs[0] != "*.go" {
		t.Errorf("query = %+v", q)
	}
}

func TestSymbolLensSearchesTheSymbolAsAWord(t *testing.T) {
	f := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "a.go", Line: 1}}, Total: 1}}

	got, _ := newEnv(f).Run(context.Background(), params, api.Lens{ID: "l", Kind: api.KindSymbol, Query: "where is it used", Symbol: "Handle"})

	if q := f.calls[0]; q.Pattern != "Handle" || !q.Word {
		t.Errorf("query = %+v, want the symbol as a word", q)
	}

	if e := got.Evidence[0]; e.Role != "mention" || e.Symbol != "Handle" || e.Via != "text" {
		t.Errorf("evidence = %+v", e)
	}

	f = &fakeSearch{}
	newEnv(f).Run(context.Background(), params, api.Lens{ID: "l", Kind: api.KindSymbol, Query: "Handle"})

	if q := f.calls[0]; q.Pattern != "Handle" || !q.Word {
		t.Errorf("without symbol: query = %+v, want the query as a word", q)
	}
}

func TestAutoBecomesSymbolWithASymbolElseText(t *testing.T) {
	f := &fakeSearch{}
	env := newEnv(f)

	if got, _ := env.Run(context.Background(), params, api.Lens{ID: "a", Kind: api.KindAuto, Query: "q", Symbol: "S"}); got.Kind != api.KindSymbol {
		t.Errorf("auto with symbol resolved to %s", got.Kind)
	}

	if got, _ := env.Run(context.Background(), params, api.Lens{ID: "b", Kind: api.KindAuto, Query: "q"}); got.Kind != api.KindText {
		t.Errorf("auto without symbol resolved to %s", got.Kind)
	}
}

func TestNoHitsIsUnresolved(t *testing.T) {
	got, _ := newEnv(&fakeSearch{}).Run(context.Background(), params, api.Lens{ID: "l", Kind: api.KindText, Query: "zzz"})

	if got.Status != api.LensUnresolved || len(got.Evidence) != 0 || got.Evidence == nil || len(got.Gaps) != 1 || got.Gaps[0] != "no match" {
		t.Errorf("result = %+v", got)
	}
}

func TestTruncatedResultHintsToRefine(t *testing.T) {
	f := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "a", Line: 1}}, Total: 40, Truncated: true}}

	got, _ := newEnv(f).Run(context.Background(), params, api.Lens{ID: "l", Kind: api.KindText, Query: "q"})

	if got.Status != api.LensResolved || !got.Truncated || got.Total != 40 || got.Next != "refine" {
		t.Errorf("result = %+v", got)
	}
}

func TestSearchFailureIsAnErrorWithAClippedGap(t *testing.T) {
	f := &fakeSearch{err: errors.New(strings.Repeat("x", 500))}

	got, _ := newEnv(f).Run(context.Background(), params, api.Lens{ID: "l", Kind: api.KindText, Query: "q"})

	if got.Status != api.LensError || len(got.Gaps) != 1 || len(got.Gaps[0]) > api.MaxGapLength {
		t.Errorf("result = %+v", got)
	}
}

func TestTimeoutIsAnErrorThatSaysSo(t *testing.T) {
	f := &fakeSearch{block: true}
	p := params
	p.Timeout = 20 * time.Millisecond

	got, _ := newEnv(f).Run(context.Background(), p, api.Lens{ID: "l", Kind: api.KindText, Query: "q"})

	if got.Status != api.LensError || len(got.Gaps) != 1 || !strings.Contains(got.Gaps[0], "timeout") {
		t.Errorf("result = %+v", got)
	}
}

func TestKindsWithoutABackendAreUnresolved(t *testing.T) {
	f := &fakeSearch{}
	env := newEnv(f)

	for _, k := range []api.Kind{api.KindDefinition, api.KindReferences, api.KindImplementations, api.KindCallers, api.KindCallees, api.KindImpact, api.KindOutline, api.KindConcept} {
		got, _ := env.Run(context.Background(), params, api.Lens{ID: "l", Kind: k, Query: "q"})

		if got.Status != api.LensUnresolved || got.Kind != k || len(got.Backends) != 0 || len(got.Gaps) != 1 || !strings.Contains(got.Gaps[0], string(k)) {
			t.Errorf("%s: result = %+v", k, got)
		}
	}

	if len(f.calls) != 0 {
		t.Errorf("the search was called %d times for kinds it cannot answer", len(f.calls))
	}
}

func TestHitsOutsideTheRootAreDroppedAndCounted(t *testing.T) {
	f := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "../etc/passwd", Line: 1}, {Path: "/abs", Line: 1}, {Path: "ok.go", Line: 2}}, Total: 3}}

	got, _ := newEnv(f).Run(context.Background(), params, api.Lens{ID: "l", Kind: api.KindText, Query: "q"})

	if len(got.Evidence) != 1 || got.Evidence[0].Path != "ok.go" || got.Total != 1 {
		t.Errorf("evidence %+v total %d", got.Evidence, got.Total)
	}

	if len(got.Gaps) != 1 || !strings.Contains(got.Gaps[0], "2") || !strings.Contains(got.Gaps[0], "outside") {
		t.Errorf("gaps = %v, want a note about 2 dropped hits", got.Gaps)
	}
}

// In a planned call the hits in tests of files outside the focus make room for other hits; without a
// focus nothing is left out.
func TestPlannedCallLeavesOutTestsOutsideTheFocus(t *testing.T) {
	const (
		one = "1 hit in tests of files the plan does not outline is left out"
		two = "2 hits in tests of files the plan does not outline are left out"
	)

	mixed := []string{"a.go", "a_test.go", "b.go", "b_test.go", "docs/x.md"}
	testLike := []string{"config.test.toml", "openapi.spec.json", "openapi.spec.yaml", "test_helpers.go", "test_server.go"}

	cases := []struct {
		name   string
		hits   []string
		focus  []string
		limit  int
		want   []string
		total  int
		status api.LensStatus
		gaps   []string
	}{
		{"sibling test stays", mixed, []string{"a.go"}, 8, []string{"a.go", "a_test.go", "b.go", "docs/x.md"}, 4, api.LensResolved, []string{one}},
		{"no focus", mixed, nil, 8, mixed, 5, api.LensResolved, []string{}},
		{"only other tests", []string{"b_test.go", "c.test.ts"}, []string{"a.go"}, 8, []string{}, 0, api.LensUnresolved, []string{two}},
		{"no hit at all", nil, []string{"a.go"}, 8, []string{}, 0, api.LensUnresolved, []string{"no match"}},
		{"the focus names a test", []string{"b_test.go", "c_test.go"}, []string{"b_test.go"}, 8, []string{"b_test.go"}, 1, api.LensResolved, []string{one}},
		{"rule before limit", []string{"x_test.go", "y.go", "z.go"}, []string{"a.go"}, 2, []string{"y.go", "z.go"}, 2, api.LensResolved, []string{one}},
		{"documents are no tests", []string{"api.spec.md", "test_plan.md"}, []string{"a.go"}, 8, []string{"api.spec.md", "test_plan.md"}, 2, api.LensResolved, []string{}},
		{"source files with a test-like name are no tests", testLike, []string{"a.go"}, 8, testLike, 5, api.LensResolved, []string{}},
	}

	for _, kind := range []api.Kind{api.KindSymbol, api.KindText} {
		for _, c := range cases {
			t.Run(string(kind)+" "+c.name, func(t *testing.T) {
				res := search.Result{Total: len(c.hits)}
				for _, h := range c.hits {
					res.Hits = append(res.Hits, search.Hit{Path: h, Line: 1})
				}

				p := params
				p.Root, p.EvidenceLimit, p.Planned, p.Focus = t.TempDir(), c.limit, true, map[string]bool{}
				touch(t, p.Root, "a.go", "b.go")

				// A companion must not bring back a test that the rule left out.
				if len(c.focus) > 0 {
					touch(t, p.Root, "b_test.go")
				}

				for _, f := range c.focus {
					p.Focus[f] = true
				}

				got, _ := newEnv(&fakeSearch{res: res}).Run(context.Background(), p, api.Lens{ID: "l", Kind: kind, Query: "q"})

				if !reflect.DeepEqual(paths(got.Evidence), c.want) || got.Total != c.total || got.Status != c.status || got.Truncated {
					t.Errorf("evidence %v total %d status %s truncated %v, want %v %d %s", paths(got.Evidence), got.Total, got.Status, got.Truncated, c.want, c.total, c.status)
				}

				if !reflect.DeepEqual(got.Gaps, c.gaps) {
					t.Errorf("gaps = %v, want %v", got.Gaps, c.gaps)
				}
			})
		}
	}
}

func TestWaitingForASlotCountsAgainstTheTimeout(t *testing.T) {
	f := &fakeSearch{}
	env := newEnv(f)
	env.Slots <- struct{}{} // the only slot is taken

	p := params
	p.Timeout = 30 * time.Millisecond

	got, st := env.Run(context.Background(), p, api.Lens{ID: "l", Kind: api.KindText, Query: "q"})

	if got.Status != api.LensError || !strings.Contains(strings.Join(got.Gaps, " "), "waiting") || st.QueueMs < 20 {
		t.Errorf("result %+v, queueMs %d", got, st.QueueMs)
	}

	if len(f.calls) != 0 {
		t.Error("search ran without a slot")
	}
}

func TestSlotIsReleased(t *testing.T) {
	env := newEnv(&fakeSearch{})

	for range 3 {
		env.Run(context.Background(), params, api.Lens{ID: "l", Kind: api.KindText, Query: "q"})
	}

	if len(env.Slots) != 0 {
		t.Errorf("%d slots still held", len(env.Slots))
	}
}

func TestCallerCancellationIsAnError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	got, _ := newEnv(&fakeSearch{block: true}).Run(ctx, params, api.Lens{ID: "l", Kind: api.KindText, Query: "q"})

	if got.Status != api.LensError {
		t.Errorf("result = %+v", got)
	}
}

type panicSearch struct{}

func (panicSearch) Search(context.Context, search.Query) (search.Result, error) { panic("boom") }

func TestAPanicFailsOnlyTheLens(t *testing.T) {
	env := &Env{Search: panicSearch{}, Slots: make(chan struct{}, 1)}

	got, _ := env.Run(context.Background(), params, api.Lens{ID: "l", Kind: api.KindText, Query: "q"})

	if got.ID != "l" || got.Status != api.LensError || len(got.Gaps) != 1 || !strings.Contains(got.Gaps[0], "internal error") {
		t.Errorf("result = %+v", got)
	}

	if len(env.Slots) != 0 {
		t.Error("the slot was not released after the panic")
	}
}

func TestResolveTurnsAutoIntoSymbolOrText(t *testing.T) {
	for _, c := range []struct {
		lens api.Lens
		want api.Kind
	}{
		{api.Lens{Kind: api.KindAuto, Symbol: "Run"}, api.KindSymbol},
		{api.Lens{Kind: api.KindAuto, Query: "run"}, api.KindText},
		{api.Lens{Kind: api.KindOutline, Symbol: "Run"}, api.KindOutline},
		{api.Lens{Kind: api.KindText, Symbol: "Run"}, api.KindText},
	} {
		if got := Resolve(c.lens); got != c.want {
			t.Errorf("Resolve(%+v) = %s, want %s", c.lens, got, c.want)
		}
	}
}

// A cut never splits a character: the output is JSON, which would replace the half by U+FFFD.
func TestACutKeepsWholeCharacters(t *testing.T) {
	for _, c := range []struct {
		in   string
		n    int
		want string
	}{
		{"abc", 5, "abc"},
		{"abcdef", 3, "abc"},
		{"aää", 2, "a"},
		{"aää", 3, "aä"},
		{"a€b", 3, "a"},
	} {
		if got := clipTo(c.in, c.n); got != c.want {
			t.Errorf("clipTo(%q, %d) = %q, want %q", c.in, c.n, got, c.want)
		}
	}

	f := &fakeSearch{err: errors.New("x" + strings.Repeat("ä", 500))}

	got, _ := newEnv(f).Run(context.Background(), params, api.Lens{ID: "l", Kind: api.KindText, Query: "q"})
	if gap := got.Gaps[0]; !utf8.ValidString(gap) || len(gap) != api.MaxGapLength-1 {
		t.Errorf("gap of %d bytes, valid %v: %q", len(gap), utf8.ValidString(gap), gap)
	}
}

// Tests outside the focus take no place of the hit limit, and a scope that names tests keeps them.
func TestPlannedSearchReachesSourceBehindManyTests(t *testing.T) {
	res := search.Result{}
	for i := range 3 * spreadFactor {
		res.Hits = append(res.Hits, search.Hit{Path: "a_test.go", Line: i + 1})
	}

	res.Hits = append(res.Hits, search.Hit{Path: "z.go", Line: 1})
	res.Total = len(res.Hits)

	p := params
	p.Root, p.EvidenceLimit, p.Planned, p.Focus = t.TempDir(), 2, true, map[string]bool{"b.go": true}

	got, _ := newEnv(&fakeSearch{res: res}).Run(context.Background(), p, api.Lens{ID: "l", Kind: api.KindText, Query: "q"})

	if !reflect.DeepEqual(paths(got.Evidence), []string{"z.go"}) || got.Total != 1 {
		t.Errorf("evidence %v total %d gaps %v", paths(got.Evidence), got.Total, got.Gaps)
	}

	f := &fakeSearch{res: res}
	got, _ = newEnv(f).Run(context.Background(), p, api.Lens{ID: "l", Kind: api.KindText, Query: "q", Scope: []string{"**/*_test.go"}})

	if f.calls[0].Skip != nil || len(got.Evidence) == 0 || got.Evidence[0].Path != "a_test.go" {
		t.Errorf("with a test scope: evidence %v gaps %v", paths(got.Evidence), got.Gaps)
	}
}

// The real search asks git first. A git that hangs costs the lens its own time limit and says so.
func TestAHangingGitIsATimeoutOfTheLens(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "git")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec sleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	env := &Env{Search: search.Searcher{Git: projcfg.ExecGit{Bin: bin}}, Slots: make(chan struct{}, 1)}

	p := params
	p.Root, p.Timeout = t.TempDir(), 100*time.Millisecond

	got, _ := env.Run(context.Background(), p, api.Lens{ID: "l", Kind: api.KindText, Query: "q"})
	if got.Status != api.LensError || !reflect.DeepEqual(got.Gaps, []string{"timeout after 100 ms"}) {
		t.Errorf("result = %+v, want the time limit of the lens", got)
	}
}
