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

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

// planningClaude is a claude stand-in that logs a run and answers a plan for keep.go.
func planningClaude(t *testing.T, exit int) (bin, logf string) {
	t.Helper()

	return claudeWithPlan(t, exit, `{"kind":"outline","target":"keep.go"},{"kind":"text","target":"needle"}`)
}

// claudeWithPlan is a claude stand-in that logs a run and answers a plan with the lenses.
func claudeWithPlan(t *testing.T, exit int, lenses string) (bin, logf string) {
	t.Helper()

	dir := t.TempDir()
	bin, logf = filepath.Join(dir, "claude"), filepath.Join(dir, "log")
	answer := `{"is_error":false,"result":"","structured_output":{"lenses":[` + lenses + `]}}`
	script := fmt.Sprintf("#!/bin/sh\ncat >> %s\nprintf '%%s' '%s'\nexit %d\n", logf, answer, exit)

	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	return bin, logf
}

func planRepo(t *testing.T) string {
	t.Helper()

	repo := repoWithCommit(t)
	writeFile(t, filepath.Join(repo, "keep.go"), "// Package keep holds the needle.\npackage keep\n\nfunc Keep() {}\n")
	git(t, repo, "add", ".")

	return repo
}

func taskOnly(repo string) api.ExploreRequest {
	return api.ExploreRequest{Scope: api.Scope{ProjectDir: repo, Client: api.ClientCLI}, Input: api.ExploreInput{Task: "find the needle"}}
}

func TestExplorePlansFromTheTask(t *testing.T) {
	bin, logf := planningClaude(t, 0)
	in := start(t, fmt.Sprintf("[explore.bin]\nclaude = %q\ngo = \"/nonexistent/go\"\n", bin))

	out := exploreOK(t, in, taskOnly(planRepo(t)))

	if out.Plan == nil || out.Plan.Mode != "claude_p" || len(out.Plan.Lenses) != 2 || len(out.Lenses) != 2 || out.Lenses[0].ID != out.Plan.Lenses[0].ID {
		t.Fatalf("plan %+v, lenses %+v", out.Plan, out.Lenses)
	}

	if out.Lenses[0].Evidence[0].Path != "keep.go" || out.Lenses[1].Evidence[0].Path != "keep.go" {
		t.Errorf("lenses = %+v", out.Lenses)
	}

	asked, _ := os.ReadFile(logf)
	if !strings.Contains(string(asked), "keep.go | Package keep holds the needle. | Keep") {
		t.Errorf("prompt = %s", asked)
	}

	journal, _ := os.ReadFile(in.logPath)
	if !strings.Contains(string(journal), `"plan":"claude_p"`) || strings.Contains(string(journal), "find the needle") {
		t.Errorf("journal = %s", journal)
	}
}

func TestExploreWithLensesPlansNothing(t *testing.T) {
	bin, logf := planningClaude(t, 0)
	in := start(t, fmt.Sprintf("[explore.bin]\nclaude = %q\n", bin))

	if out := exploreOK(t, in, request(planRepo(t), "", api.Lens{ID: "t", Kind: api.KindText, Query: "needle"})); out.Plan != nil {
		t.Errorf("plan = %+v", out.Plan)
	}

	if _, err := os.Stat(logf); err == nil {
		t.Error("claude was started for a call with lenses")
	}
}

func TestExploreFiltersOnlyLensesOfTheCaller(t *testing.T) {
	var calls atomic.Int32

	srv := fakeD1(t, &calls)
	defer srv.Close()

	bin, _ := planningClaude(t, 0)
	in := start(t, fmt.Sprintf("[decide]\nurl = %q\n[explore.bin]\nclaude = %q\ngo = \"/nonexistent/go\"\n", srv.URL, bin))

	repo := planRepo(t)
	writeFile(t, filepath.Join(repo, "noise.txt"), "needle\n")
	git(t, repo, "add", ".")

	out := exploreOK(t, in, taskOnly(repo))
	planned := out.Lenses[1]

	if planned.Kind != api.KindText || planned.Filtered || len(planned.Evidence) != 2 || len(planned.Gaps) != 0 || calls.Load() != 0 {
		t.Fatalf("planned lens = %+v, %d decision requests, want both hits and no request", planned, calls.Load())
	}

	named := taskOnly(repo)
	named.Input.Lenses = out.Plan.Lenses

	l := exploreOK(t, in, named).Lenses[1]
	if !l.Filtered || len(l.Evidence) != 1 || l.Evidence[0].Path != "keep.go" || calls.Load() != 1 {
		t.Errorf("named lens = %+v, %d decision requests, want only keep.go after one request", l, calls.Load())
	}
}

func TestExploreLeavesOutTestsOutsideThePlan(t *testing.T) {
	bin, _ := claudeWithPlan(t, 0, `{"kind":"outline","target":"keep.go"},{"kind":"symbol","target":"needle"}`)
	// No decision model answers, so the filter keeps every hit of the lenses the caller names.
	in := start(t, fmt.Sprintf("[decide]\nurl = \"http://127.0.0.1:1\"\n[explore.bin]\nclaude = %q\ngo = \"/nonexistent/go\"\n", bin))

	repo := planRepo(t)
	writeFile(t, filepath.Join(repo, "keep_test.go"), "package keep\n\n// needle\n")
	writeFile(t, filepath.Join(repo, "other_test.go"), "package keep\n\n// needle\n")
	git(t, repo, "add", ".")

	files := func(l api.LensResult) string {
		var out []string
		for _, ev := range l.Evidence {
			out = append(out, ev.Path)
		}

		return strings.Join(out, " ")
	}

	out := exploreOK(t, in, taskOnly(repo))

	l := out.Lenses[1]
	if files(l) != "keep.go keep_test.go" || l.Total != 2 || len(l.Gaps) != 1 || l.Gaps[0] != "1 hit in tests of files the plan does not outline is left out" {
		t.Errorf("planned lens = %+v, want no hit in other_test.go and a gap", l)
	}

	l = exploreOK(t, in, request(repo, "", out.Plan.Lenses...)).Lenses[1]
	if files(l) != "keep.go keep_test.go other_test.go" || l.Total != 3 || strings.Contains(strings.Join(l.Gaps, " "), "does not outline") {
		t.Errorf("named lens = %+v, want all three hits and no gap about the plan", l)
	}
}

func TestExplorePlansLocally(t *testing.T) {
	var decisions atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input     []string
			Questions map[string]json.RawMessage
		}

		_ = json.NewDecoder(r.Body).Decode(&body)

		if r.URL.Path == "/v1/embeddings" {
			data := []any{}
			for i := range body.Input {
				data = append(data, map[string]any{"index": i, "embedding": []float64{1}})
			}

			_ = json.NewEncoder(w).Encode(map[string]any{"data": data})

			return
		}

		decisions.Add(1)

		answers := map[string]any{}
		for id := range body.Questions {
			answers[id] = map[string]any{"type": "noul", "noul": 0.9}
		}

		_ = json.NewEncoder(w).Encode(map[string]any{"model": "m", "answers": answers})
	}))
	defer srv.Close()

	bin, logf := planningClaude(t, 0)
	in := start(t, fmt.Sprintf("[decide]\nurl = %q\n[embed]\nurl = %q\n[explore.plan]\nmode = \"local\"\n[explore.bin]\nclaude = %q\ngo = \"/nonexistent/go\"\n", srv.URL, srv.URL+"/v1", bin))

	out := exploreOK(t, in, taskOnly(planRepo(t)))
	if out.Plan == nil || out.Plan.Mode != "local" || len(out.Plan.Lenses) == 0 || decisions.Load() == 0 {
		t.Errorf("plan = %+v, %d decisions", out.Plan, decisions.Load())
	}

	if _, err := os.Stat(logf); err == nil {
		t.Error("the local mode started claude")
	}
}

func TestExplorePlanRefusals(t *testing.T) {
	good, _ := planningClaude(t, 0)
	bad, _ := planningClaude(t, 1)
	repo := planRepo(t)

	nested, child := taskOnly(repo), taskOnly(repo)
	nested.Scope.Depth, child.Scope.DecideChild = 1, true

	cases := []struct {
		name, config string
		req          api.ExploreRequest
		status       int
		code         string
	}{
		{"off", "[explore.plan]\nmode = \"off\"\n", taskOnly(repo), http.StatusBadRequest, api.CodeBadRequest},
		{"nested agent", fmt.Sprintf("[explore.bin]\nclaude = %q\n", good), nested, http.StatusBadRequest, api.CodeBadRequest},
		{"decision child", fmt.Sprintf("[explore.bin]\nclaude = %q\n", good), child, http.StatusBadRequest, api.CodeBadRequest},
		{"claude fails", fmt.Sprintf("[explore.bin]\nclaude = %q\n", bad), taskOnly(repo), http.StatusBadGateway, api.CodeUpstream},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if code, e := start(t, c.config).failed(t, "/v1/explore", c.req); code != c.status || e.Code != c.code {
				t.Errorf("%d %+v, want %d %s", code, e, c.status, c.code)
			}
		})
	}
}
