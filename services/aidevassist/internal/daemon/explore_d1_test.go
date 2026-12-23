package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

// fakeD1 speaks the System One wire format and scores a hit 0.05 when its text names a path that contains "noise", else 0.9.
func fakeD1(t *testing.T, calls *atomic.Int32) *httptest.Server {
	t.Helper()

	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)

		var req struct {
			State     string
			Questions map[string]json.RawMessage
		}

		_ = json.NewDecoder(r.Body).Decode(&req)

		hits := map[string]string{}

		for line := range strings.SplitSeq(req.State, "\n") {
			if id, text, ok := strings.Cut(line, ": "); ok && strings.HasPrefix(id, "h") {
				hits["q"+strings.TrimPrefix(id, "h")] = text
			}
		}

		answers := map[string]any{}

		for id := range req.Questions {
			s := 0.9
			if strings.Contains(hits[id], "noise") {
				s = 0.05
			}

			answers[id] = map[string]any{"type": "noul", "noul": s}
		}

		_ = json.NewEncoder(w).Encode(map[string]any{"model": "fake", "answers": answers})
	}))
}

func d1Repo(t *testing.T) string {
	t.Helper()

	repo := repoWithCommit(t)
	writeFile(t, filepath.Join(repo, "keep.txt"), "needle\n")
	writeFile(t, filepath.Join(repo, "noise.txt"), "needle\n")
	git(t, repo, "add", ".")

	return repo
}

func TestExploreFiltersTextHitsThroughD1(t *testing.T) {
	var calls atomic.Int32

	srv := fakeD1(t, &calls)
	defer srv.Close()

	in := start(t, fmt.Sprintf("[decide]\nurl = %q\n", srv.URL))
	repo := d1Repo(t)

	l := exploreOK(t, in, request(repo, "", api.Lens{ID: "n", Kind: api.KindText, Query: "needle"})).Lenses[0]

	if !l.Filtered {
		t.Fatalf("lens = %+v, want filtered", l)
	}

	for _, ev := range l.Evidence {
		if strings.Contains(ev.Path, "noise") {
			t.Errorf("noise.txt survived the filter: %+v", l.Evidence)
		}

		if ev.P == 0 {
			t.Errorf("evidence without a score: %+v", ev)
		}
	}

	if len(l.Evidence) == 0 {
		t.Fatalf("everything was dropped: %+v", l)
	}

	// The second call is answered from the verdict cache.
	before := calls.Load()
	exploreOK(t, in, request(repo, "", api.Lens{ID: "n", Kind: api.KindText, Query: "needle"}))

	if calls.Load() != before {
		t.Errorf("%d new d1 requests, want none (verdict cache)", calls.Load()-before)
	}

	var st api.Status
	if code := in.get(t, "/v1/status", nil, &st); code != http.StatusOK || st.D1.Requests != 1 || st.D1.Hits == 0 {
		t.Errorf("status d1 = %+v (%d)", st.D1, code)
	}
}

func TestVerdictCacheLookupsReachTheJournalAndSurviveAReload(t *testing.T) {
	var calls atomic.Int32

	srv := fakeD1(t, &calls)
	defer srv.Close()

	conf := func(model string) string { return fmt.Sprintf("[decide]\nurl = %q\nmodel = %q\n", srv.URL, model) }

	in := start(t, conf("model-one"))
	req := request(d1Repo(t), "", api.Lens{ID: "n", Kind: api.KindText, Query: "needle"})

	wantD1 := func(when string, want api.D1Stats) {
		t.Helper()

		var st api.Status
		if in.get(t, "/v1/status", nil, &st); st.D1 != want {
			t.Errorf("%s: status d1 = %+v, want %+v", when, st.D1, want)
		}
	}

	exploreOK(t, in, req)
	exploreOK(t, in, req)

	entries := logLines(t, in.logPath)
	if len(entries) != 2 {
		t.Fatalf("%d journal lines, want 2", len(entries))
	}

	if e := entries[0]; e["verdictMisses"] != float64(2) || e["verdictHits"] != nil {
		t.Errorf("first line = %v, want verdictMisses 2 and no verdictHits", e)
	}

	if e := entries[1]; e["verdictHits"] != float64(2) || e["verdictMisses"] != nil {
		t.Errorf("second line = %v, want verdictHits 2 and no verdictMisses", e)
	}

	wantD1("before the reload", api.D1Stats{Requests: 1, Hits: 2, Misses: 2})

	writeFile(t, in.configPath, withoutRealBinaries(conf("model-two")))
	in.reload <- struct{}{}

	model := func() any {
		var eff api.EffectiveConfig

		in.get(t, "/v1/config", nil, &eff)
		e, _ := eff.Entry("decide.model")

		return e.Value
	}

	for deadline := time.Now().Add(3 * time.Second); model() != "model-two"; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("decide.model = %v, want model-two after the reload", model())
		}
	}

	wantD1("after the reload", api.D1Stats{Requests: 1, Hits: 2, Misses: 2})

	// The verdict cache itself starts empty, so the same call misses again.
	exploreOK(t, in, req)
	wantD1("after another call", api.D1Stats{Requests: 2, Hits: 2, Misses: 4})
}

func TestExploreWorksWithoutD1(t *testing.T) {
	in := start(t, "[decide]\nurl = \"http://127.0.0.1:1\"\ntimeout_ms = 200\n")
	repo := d1Repo(t)

	l := exploreOK(t, in, request(repo, "", api.Lens{ID: "n", Kind: api.KindText, Query: "needle"})).Lenses[0]

	if l.Status != api.LensResolved || len(l.Evidence) != 2 || l.Filtered {
		t.Fatalf("lens = %+v, want both hits unfiltered", l)
	}

	if !strings.Contains(strings.Join(l.Gaps, "|"), "not filtered") {
		t.Errorf("gaps %v, want the reason", l.Gaps)
	}
}

func TestExploreTokenBudgetFromTheCall(t *testing.T) {
	in := start(t, "")
	repo := repoWithCommit(t)
	writeFile(t, filepath.Join(repo, "many.txt"), strings.Repeat("needle\n", 20))
	git(t, repo, "add", ".")

	req := request(repo, "", api.Lens{ID: "n", Kind: api.KindText, Query: "needle"})
	req.Input.Budget = &api.Budget{TokensPerLens: 60}

	l := exploreOK(t, in, req).Lenses[0]
	if len(l.Evidence) >= 8 || !l.Truncated || l.Next != "refine" {
		t.Errorf("budget 60: evidence %d truncated %v next %q", len(l.Evidence), l.Truncated, l.Next)
	}

	// A budget below the key's minimum is clamped, not rejected.
	req.Input.Budget = &api.Budget{TokensPerLens: 1}
	if l := exploreOK(t, in, req).Lenses[0]; len(l.Evidence) < 1 {
		t.Errorf("clamped budget left %d evidence items", len(l.Evidence))
	}
}

func TestExploreRespectsLensesPerCall(t *testing.T) {
	in := start(t, "[explore.limits]\nlenses_per_call = 1\nlenses_global = 1\n")
	repo := d1Repo(t)

	out := exploreOK(t, in, request(repo, "",
		api.Lens{ID: "a", Kind: api.KindText, Query: "needle"},
		api.Lens{ID: "b", Kind: api.KindText, Query: "needle"},
		api.Lens{ID: "c", Kind: api.KindText, Query: "needle"},
	))

	for _, l := range out.Lenses {
		if l.Status != api.LensResolved {
			t.Errorf("lens %s = %+v", l.ID, l)
		}
	}
}

func TestJournalRecordsFilteredWithoutText(t *testing.T) {
	var calls atomic.Int32

	srv := fakeD1(t, &calls)
	defer srv.Close()

	in := start(t, fmt.Sprintf("[decide]\nurl = %q\n", srv.URL))
	repo := d1Repo(t)
	req := request(repo, "", api.Lens{ID: "n", Kind: api.KindText, Query: "needle"})
	req.Input.Task = "confidential-task-words"
	exploreOK(t, in, req)

	raw, err := os.ReadFile(in.logPath)
	if err != nil || strings.Contains(string(raw), "confidential") {
		t.Fatalf("journal must not hold the task text (err %v)", err)
	}

	entries := logLines(t, in.logPath)
	if len(entries) == 0 {
		t.Fatal("no journal entry")
	}

	lens := entries[0]["lenses"].([]any)[0].(map[string]any)
	if lens["filtered"] != true {
		t.Errorf("journal lens %v, want filtered true", lens)
	}
}

// The model of the decide section reaches the wire.
func TestExploreSendsTheConfiguredDecideModel(t *testing.T) {
	var model atomic.Value

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model     string
			Questions map[string]json.RawMessage
		}

		_ = json.NewDecoder(r.Body).Decode(&req)
		model.Store(req.Model)

		answers := map[string]any{}
		for id := range req.Questions {
			answers[id] = map[string]any{"type": "noul", "noul": 0.9}
		}

		_ = json.NewEncoder(w).Encode(map[string]any{"model": "fake", "answers": answers})
	}))
	defer srv.Close()

	in := start(t, fmt.Sprintf("[decide]\nurl = %q\nmodel = \"jev-preview\"\n", srv.URL))
	repo := d1Repo(t)

	l := exploreOK(t, in, request(repo, "", api.Lens{ID: "n", Kind: api.KindText, Query: "needle"})).Lenses[0]
	if !l.Filtered {
		t.Fatalf("lens = %+v, want filtered", l)
	}

	if got, _ := model.Load().(string); got != "jev-preview" {
		t.Errorf("model on the wire = %q, want jev-preview", got)
	}
}

func TestExploreRefusesDecisionsOfADecisionChild(t *testing.T) {
	var calls atomic.Int32

	srv := fakeD1(t, &calls)
	defer srv.Close()

	in := start(t, fmt.Sprintf("[decide]\nurl = %q\n", srv.URL))
	req := request(d1Repo(t), "", api.Lens{ID: "n", Kind: api.KindText, Query: "needle"})
	req.Scope.DecideChild = true

	l := exploreOK(t, in, req).Lenses[0]

	if l.Filtered || l.Status != api.LensResolved || len(l.Evidence) != 2 {
		t.Fatalf("lens = %+v, want both hits unfiltered", l)
	}

	if !strings.Contains(strings.Join(l.Gaps, "|"), "not filtered: decision requests from a decision child are refused") {
		t.Errorf("gaps %v", l.Gaps)
	}

	if calls.Load() != 0 {
		t.Errorf("%d decision requests, want none", calls.Load())
	}
}
