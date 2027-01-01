package lens

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/search"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
)

type fakeJudge struct {
	mu     sync.Mutex
	scores map[string]float64 // by item text prefix "path:line"
	hits   int                // reported as answered from the verdict cache
	err    error
	asked  [][]string
	task   string
	query  string
}

func (f *fakeJudge) Score(_ context.Context, task, query string, items []string) ([]float64, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.task, f.query = task, query
	f.asked = append(f.asked, items)

	if f.err != nil {
		return nil, f.hits, f.err
	}

	out := make([]float64, len(items))

	for i, it := range items {
		out[i] = 0.5

		for k, v := range f.scores {
			if strings.HasPrefix(it, k) {
				out[i] = v
			}
		}
	}

	return out, f.hits, nil
}

func judged(f *fakeSearch, j *fakeJudge) (*Env, Params) {
	e := newEnv(f)
	e.Judge = j
	p := params
	p.Task, p.Accept, p.Reject = "fix the parser", 0.85, 0.35

	return e, p
}

func TestFilterKeepsAcceptedDropsRejected(t *testing.T) {
	f := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "a.go", Line: 1}, {Path: "b.go", Line: 2}, {Path: "c.go", Line: 3}}, Total: 3}}
	j := &fakeJudge{scores: map[string]float64{"a.go:1": 0.95, "b.go:2": 0.1}}
	e, p := judged(f, j)

	got, _ := e.Run(context.Background(), p, api.Lens{ID: "l", Kind: api.KindText, Query: "parse"})

	if !got.Filtered {
		t.Error("Filtered must be true when the decision model took part")
	}

	if len(got.Evidence) != 2 || got.Evidence[0].Path != "a.go" || got.Evidence[1].Path != "c.go" {
		t.Fatalf("evidence %+v, want a.go and c.go (b.go rejected)", got.Evidence)
	}

	if got.Evidence[0].P != 0.95 || got.Evidence[1].P != 0.5 {
		t.Errorf("p = %v, %v", got.Evidence[0].P, got.Evidence[1].P)
	}

	if !hasGap(got.Gaps, "1 hit judged irrelevant") {
		t.Errorf("gaps %v", got.Gaps)
	}

	if j.task != "fix the parser" || j.query != "parse" {
		t.Errorf("judge saw task %q query %q", j.task, j.query)
	}
}

func TestFilterSendsNoCode(t *testing.T) {
	f := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "a.go", Line: 1}}, Total: 1}}
	j := &fakeJudge{}
	e, p := judged(f, j)

	e.Run(context.Background(), p, api.Lens{ID: "l", Kind: api.KindSymbol, Symbol: "Handle", Query: "q"})

	item := j.asked[0][0]
	if item != "a.go:1 mention Handle" {
		t.Errorf("item %q: only path, line, role and symbol may leave the daemon", item)
	}
}

func TestFilterAllRejectedIsUnresolved(t *testing.T) {
	f := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "a.go", Line: 1}}, Total: 1}}
	j := &fakeJudge{scores: map[string]float64{"a.go": 0.0}}
	e, p := judged(f, j)

	got, _ := e.Run(context.Background(), p, api.Lens{ID: "l", Kind: api.KindText, Query: "x"})

	if got.Status != api.LensUnresolved || len(got.Evidence) != 0 || !got.Filtered {
		t.Errorf("%+v", got)
	}
}

func TestFilterFailureKeepsEvidenceAndSaysSo(t *testing.T) {
	f := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "a.go", Line: 1}}, Total: 1}}
	j := &fakeJudge{err: errors.New("decision model: status 500")}
	e, p := judged(f, j)

	got, _ := e.Run(context.Background(), p, api.Lens{ID: "l", Kind: api.KindText, Query: "x"})

	if got.Status != api.LensResolved || len(got.Evidence) != 1 || got.Filtered {
		t.Fatalf("%+v", got)
	}

	if !hasGap(got.Gaps, "not filtered: decision model: status 500") {
		t.Errorf("gaps %v", got.Gaps)
	}
}

func TestFilterSkipsStructuralEvidenceAndMissingJudge(t *testing.T) {
	f := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "a.go", Line: 1}}, Total: 1}}

	// No judge: nothing changes, no gap.
	got, _ := newEnv(f).Run(context.Background(), params, api.Lens{ID: "l", Kind: api.KindText, Query: "x"})
	if got.Filtered || len(got.Gaps) != 0 {
		t.Errorf("%+v", got)
	}

	// A judge with no hits is not called.
	empty := &fakeSearch{}
	j := &fakeJudge{}
	e, p := judged(empty, j)
	e.Run(context.Background(), p, api.Lens{ID: "l", Kind: api.KindText, Query: "x"})

	if len(j.asked) != 0 {
		t.Error("judge called without evidence")
	}
}

func TestFilterNeedsATask(t *testing.T) {
	f := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "a.go", Line: 1}}, Total: 1}}
	j := &fakeJudge{}
	e, p := judged(f, j)
	p.Task = ""

	got, _ := e.Run(context.Background(), p, api.Lens{ID: "l", Kind: api.KindText, Query: "x"})

	if got.Filtered || len(j.asked) != 0 {
		t.Error("no task, no filter")
	}
}

func TestFilterSkipsPlannedCalls(t *testing.T) {
	for _, l := range []api.Lens{
		{ID: "l", Kind: api.KindText, Query: "parse"},
		{ID: "l", Kind: api.KindSymbol, Symbol: "Parse", Query: "parse"},
	} {
		for _, planned := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s planned=%t", l.Kind, planned), func(t *testing.T) {
				f := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "a.go", Line: 1}, {Path: "b.go", Line: 2}}, Total: 2}}
				j := &fakeJudge{scores: map[string]float64{"b.go:2": 0.1}}
				e, p := judged(f, j)
				p.Planned = planned

				got, stats := e.Run(context.Background(), p, l)

				if !planned {
					if len(j.asked) != 1 || !got.Filtered || len(got.Evidence) != 1 || got.Evidence[0].P != 0.5 {
						t.Fatalf("asked %v, result %+v, want only a.go with its score", j.asked, got)
					}

					return
				}

				if len(j.asked) != 0 || stats.VerdictMisses != 0 {
					t.Errorf("judge was asked %v, %d verdict misses", j.asked, stats.VerdictMisses)
				}

				if got.Filtered || len(got.Gaps) != 0 || len(got.Evidence) != 2 || got.Evidence[0].P != 0 || got.Evidence[1].P != 0 {
					t.Errorf("%+v, want both hits without score and gap", got)
				}
			})
		}
	}
}

func TestPlannedCallKeepsTheTokenBudget(t *testing.T) {
	hits := make([]search.Hit, 8)
	for i := range hits {
		hits[i] = search.Hit{Path: "some/long/directory/name/file.go", Line: i + 1}
	}

	e, p := judged(&fakeSearch{res: search.Result{Hits: hits, Total: 8}}, &fakeJudge{})
	p.Planned, p.TokensPerLens = true, 60

	got, _ := e.Run(context.Background(), p, api.Lens{ID: "l", Kind: api.KindText, Query: "x"})

	if len(got.Evidence) == 0 || evidenceTokens(got.Evidence) > 60 || !got.Truncated || got.Filtered {
		t.Errorf("%+v, want evidence cut to 60 tokens", got)
	}
}

func TestTokenBudgetTruncates(t *testing.T) {
	hits := make([]search.Hit, 8)
	for i := range hits {
		hits[i] = search.Hit{Path: "some/long/directory/name/file.go", Line: i + 1}
	}

	f := &fakeSearch{res: search.Result{Hits: hits, Total: 8}}
	p := params
	p.TokensPerLens = 60

	got, _ := newEnv(f).Run(context.Background(), p, api.Lens{ID: "l", Kind: api.KindText, Query: "x"})

	if len(got.Evidence) == 0 || len(got.Evidence) >= 8 {
		t.Fatalf("%d evidence items, want some but not all", len(got.Evidence))
	}

	if !got.Truncated || got.Next != "refine" || got.Total != 8 || got.Status != api.LensResolved {
		t.Errorf("%+v", got)
	}

	if tokens := evidenceTokens(got.Evidence); tokens > 60 {
		t.Errorf("%d tokens over the budget of 60", tokens)
	}
}

func TestTokenBudgetKeepsAtLeastOne(t *testing.T) {
	f := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "a.go", Line: 1}, {Path: "b.go", Line: 1}}, Total: 2}}
	p := params
	p.TokensPerLens = 1

	got, _ := newEnv(f).Run(context.Background(), p, api.Lens{ID: "l", Kind: api.KindText, Query: "x"})

	if len(got.Evidence) != 1 || !got.Truncated {
		t.Errorf("%+v", got)
	}
}

func TestTokenBudgetMovesTheNamesOfAnOutlineToMore(t *testing.T) {
	outline := func(kind api.Kind, more string) api.LensResult {
		res := api.LensResult{Kind: kind, More: more}
		for i := range 6 {
			res.Evidence = append(res.Evidence, api.Evidence{Path: "a.go", Line: i + 1, Symbol: fmt.Sprintf("f%d", i+1), Role: "symbol", Via: "lsp"})
		}

		return res
	}

	each := evidenceTokens(outline(api.KindOutline, "").Evidence[:1])
	long := strings.TrimSpace(strings.Repeat("field:10 ", 200))

	for _, c := range []struct {
		name         string
		res          api.LensResult
		budget, kept int
		more         string
	}{
		{"cut names come first", outline(api.KindOutline, "x:9"), 4 * each, 4, "f5:5 f6:6 x:9"},
		{"nothing before", outline(api.KindOutline, ""), 4 * each, 4, "f5:5 f6:6"},
		{"nothing cut", outline(api.KindOutline, "x:9"), 6 * each, 6, "x:9"},
		{"no budget", outline(api.KindOutline, long), 0, 6, long},
		{"another kind", outline(api.KindText, ""), 4 * each, 4, ""},
		// 40 bytes hold four entries of 9 bytes and the mark, not a fifth one.
		{"a long rest", api.LensResult{Kind: api.KindOutline, More: long}, 10, 0, "field:10 field:10 field:10 field:10 …"},
		{"exactly at the bound", api.LensResult{Kind: api.KindOutline, More: "abcdefg:1 hijklm:22"}, 5, 0, "abcdefg:1 hijklm:22"},
		{"a name with a space", api.LensResult{Kind: api.KindOutline, More: "abc:1 it(\"a b c d\") callback:2"}, 5, 0, "abc:1 …"},
	} {
		got := fit(c.res, c.budget, nil)

		if len(got.Evidence) != c.kept || got.More != c.more || got.Truncated != (c.kept < len(c.res.Evidence)) {
			t.Errorf("%s: %d items, more = %q, truncated %v; want %d, %q", c.name, len(got.Evidence), got.More, got.Truncated, c.kept, c.more)
		}

		if c.budget > 0 && len(got.More) > 4*c.budget {
			t.Errorf("%s: more has %d bytes, budget %d tokens", c.name, len(got.More), c.budget)
		}
	}
}

func TestZeroTokenBudgetMeansNoLimit(t *testing.T) {
	f := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "a.go", Line: 1}, {Path: "b.go", Line: 1}}, Total: 2}}

	got, _ := newEnv(f).Run(context.Background(), params, api.Lens{ID: "l", Kind: api.KindText, Query: "x"})

	if len(got.Evidence) != 2 || got.Truncated {
		t.Errorf("%+v", got)
	}
}

func hasGap(gaps []string, want string) bool {
	for _, g := range gaps {
		if strings.Contains(g, want) {
			return true
		}
	}

	return false
}

func TestFilterRefusesDecisionChild(t *testing.T) {
	f := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "a.go", Line: 1}}, Total: 1}}
	j := &fakeJudge{}
	e, p := judged(f, j)
	p.DecideChild = true

	got, _ := e.Run(context.Background(), p, api.Lens{ID: "l", Kind: api.KindText, Query: "x"})

	if len(j.asked) != 0 {
		t.Error("the judge was asked for a decision child")
	}

	if got.Filtered || got.Status != api.LensResolved || len(got.Evidence) != 1 {
		t.Fatalf("%+v, want the evidence unchanged and unfiltered", got)
	}

	if !hasGap(got.Gaps, "not filtered: decision requests from a decision child are refused") {
		t.Errorf("gaps %v", got.Gaps)
	}
}

func TestVerdictLookupsAreCounted(t *testing.T) {
	cases := map[string]struct {
		judge        *fakeJudge
		child        bool
		hits, misses int
	}{
		"answered":       {&fakeJudge{hits: 1}, false, 1, 2},
		"failed":         {&fakeJudge{hits: 1, err: errors.New("decision model: status 500")}, false, 1, 2},
		"decision child": {&fakeJudge{hits: 1}, true, 0, 0},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "a.go", Line: 1}, {Path: "b.go", Line: 2}, {Path: "c.go", Line: 3}}, Total: 3}}
			e, p := judged(f, c.judge)
			p.DecideChild = c.child

			_, st := e.Run(context.Background(), p, api.Lens{ID: "l", Kind: api.KindText, Query: "x"})

			if st.VerdictHits != c.hits || st.VerdictMisses != c.misses || st.GraphHits != 0 || st.GraphMisses != 0 {
				t.Errorf("stats = %+v, want %d verdict hits, %d verdict misses and no graph lookups", st, c.hits, c.misses)
			}
		})
	}
}

func TestARemoteJudgeSeesNoConfidentialHit(t *testing.T) {
	hits := []search.Hit{{Path: "a.go", Line: 1}, {Path: "conf/c.go", Line: 2}, {Path: "b.go", Line: 3}, {Path: "d.go", Line: 4}}
	scores := map[string]float64{"a.go": 0.95, "conf/c.go": 0.9, "b.go": 0.1, "d.go": 0.5}

	const held = "1 hits not filtered: C2 files are not sent to a remote decide.url"

	for _, remote := range []bool{true, false} {
		j := &fakeJudge{scores: scores}
		e, p := judged(&fakeSearch{res: search.Result{Hits: hits, Total: 4}}, j)
		p.Classes, p.RemoteJudge, p.JudgeName = dataclass.Rules{C2: []string{"conf"}}, remote, "a remote decide.url"

		got, _ := e.Run(context.Background(), p, api.Lens{ID: "l", Kind: api.KindText, Query: "x"})

		asked, confidence := []string{"a.go:1 match", "b.go:3 match", "d.go:4 match"}, 0.0
		if !remote {
			asked, confidence = []string{"a.go:1 match", "conf/c.go:2 match", "b.go:3 match", "d.go:4 match"}, 0.9
		}

		if len(j.asked) != 1 || !slices.Equal(j.asked[0], asked) {
			t.Fatalf("remote %v: asked %q, want %q", remote, j.asked, asked)
		}

		// The held hit keeps its place, and every score its own hit.
		ev := got.Evidence
		if !got.Filtered || len(ev) != 3 || ev[0].P != 0.95 || ev[1].Path != "conf/c.go" || ev[1].P != confidence || ev[2].Path != "d.go" || ev[2].P != 0.5 {
			t.Errorf("remote %v: %+v", remote, got)
		}

		if hasGap(got.Gaps, held) != remote || !hasGap(got.Gaps, "1 hit judged irrelevant") {
			t.Errorf("remote %v: gaps %q", remote, got.Gaps)
		}
	}
}

func TestOnlyConfidentialHitsAskNothing(t *testing.T) {
	j := &fakeJudge{}
	e, p := judged(&fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "conf/a.go", Line: 1}, {Path: "conf/b.go", Line: 1}}, Total: 2}}, j)
	p.Classes, p.RemoteJudge, p.JudgeName = dataclass.Rules{C2: []string{"conf"}}, true, "a remote decide.url"

	got, _ := e.Run(context.Background(), p, api.Lens{ID: "l", Kind: api.KindText, Query: "x"})

	if len(j.asked) != 0 || got.Filtered || got.Status != api.LensResolved || len(got.Evidence) != 2 || !hasGap(got.Gaps, "2 hits not filtered: C2 files are not sent to a remote decide.url") {
		t.Errorf("asked %q, result %+v", j.asked, got)
	}
}

// The token budget drops the highest rank first and keeps the order of what it shows.
func TestTokenBudgetCutsByRankAndKeepsTheOrder(t *testing.T) {
	res := api.LensResult{Kind: api.KindOutline}
	for i, name := range []string{"v1", "f1", "v2", "f2"} {
		res.Evidence = append(res.Evidence, api.Evidence{Path: "a.go", Line: i + 1, Symbol: name, Role: "symbol", Via: "lsp"})
	}

	c := newCuts()
	c.rank["v1:1"], c.rank["v2:3"] = rankValue, rankValue

	got := fit(res, 2*evidenceTokens(res.Evidence[:1]), c)

	if names := evidenceNames(got.Evidence); !slices.Equal(names, []string{"f1", "f2"}) || got.More != "v1:1 v2:3" || !got.Truncated {
		t.Errorf("evidence %q more %q truncated %v", names, got.More, got.Truncated)
	}
}

func TestTheGapNamesTheRecipient(t *testing.T) {
	e, p := judged(&fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "conf/a.go", Line: 1}}, Total: 1}}, &fakeJudge{})
	p.Classes, p.RemoteJudge, p.JudgeName = dataclass.Rules{C2: []string{"conf"}}, true, "opencode"

	if got, _ := e.Run(context.Background(), p, api.Lens{ID: "l", Kind: api.KindText, Query: "x"}); !hasGap(got.Gaps, "1 hits not filtered: C2 files are not sent to opencode") {
		t.Errorf("gaps = %q", got.Gaps)
	}
}
