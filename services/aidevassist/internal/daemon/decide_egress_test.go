package daemon

import (
	"encoding/json"
	"errors"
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

// decideScanner writes a gitleaks stand-in that logs its runs, exits 1 while the file broken exists
// in dir and 3 when its stdin holds AKIA_FAKE_SECRET.
func decideScanner(t *testing.T) (bin, dir string) {
	t.Helper()

	dir = t.TempDir()
	bin = filepath.Join(dir, "gitleaks")
	writeExec(t, bin, "#!/bin/sh\necho run >> "+shQuote(filepath.Join(dir, "runs"))+"\ncat > "+shQuote(dir)+"/in.$$\n[ -e "+shQuote(filepath.Join(dir, "broken"))+
		" ] && exit 1\ngrep -q AKIA_FAKE_SECRET "+shQuote(dir)+"/in.$$ && exit 3\nexit 0\n")

	return bin, dir
}

func scannerRuns(t *testing.T, dir string) int {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join(dir, "runs"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}

	return strings.Count(string(raw), "\n")
}

func checkedConfig(url, gitleaks string) string {
	return fmt.Sprintf("[decide]\nurl = %q\negress = \"on\"\n[explore.bin]\ngo = \"/nonexistent/go\"\ngitleaks = %q\n", url, gitleaks)
}

func (in *instance) auditPath() string {
	return filepath.Join(filepath.Dir(in.logPath), "egress.jsonl")
}

// decisionLines are the audit lines of decision requests: only they name a tool.
func decisionLines(t *testing.T, path string) []map[string]any {
	t.Helper()

	var out []map[string]any

	for _, l := range logLines(t, path) {
		if _, ok := l["tool"]; ok {
			out = append(out, l)
		}
	}

	return out
}

// wantDecisionLines checks that the audit holds one decision line per tool, in order.
func wantDecisionLines(t *testing.T, path, repo, verdict string, tools ...string) {
	t.Helper()

	lines := decisionLines(t, path)
	if len(lines) != len(tools) {
		t.Fatalf("decision lines = %v, want one for each of %v", lines, tools)
	}

	for i, l := range lines {
		if l["tool"] != tools[i] || l["verdict"] != verdict || l["repo"] != repo || l["source"] != "daemon" || l["model"] != "jev-latest" || l["files"] != float64(0) {
			t.Errorf("line %d = %v, want tool %s, verdict %s", i, l, tools[i], verdict)
		}
	}
}

func TestDecideEgressBlocksTheDelegateTools(t *testing.T) {
	var calls atomic.Int32

	srv := typedD1(t, &calls)
	defer srv.Close()

	bin, _ := decideScanner(t)
	in := start(t, checkedConfig(srv.URL, bin))
	repo := repoWithCommit(t)

	const leak = "use AKIA_FAKE_SECRET"

	rank, judge, choice := sampleRank, sampleJudge, sampleChoice
	rank.Items, judge.Text, choice.State = []string{"slow", leak}, leak, leak

	for _, c := range []struct {
		tool, path string
		body       any
	}{
		{"gate", "/v1/delegate/gate", delegateReq(repo, gateWith(leak))},
		{"rank", "/v1/delegate/rank", delegateReq(repo, rank)},
		{"judge", "/v1/delegate/judge", delegateReq(repo, judge)},
		{"size", "/v1/delegate/size", delegateReq(repo, api.SizeInput{Task: leak})},
		{"decide", "/v1/decide", delegateReq(repo, choice)},
	} {
		code, e := in.failed(t, c.path, c.body)
		if want := c.tool + ": egress blocked by secrets: gitleaks found a secret in the payload"; code != http.StatusBadGateway || e.Code != api.CodeUpstream || e.Message != want {
			t.Errorf("%s: %d %+v, want 502 %q", c.tool, code, e, want)
		}
	}

	if calls.Load() != 0 {
		t.Errorf("%d requests to decide.url, want none", calls.Load())
	}

	wantDecisionLines(t, in.auditPath(), repo, "blocked", "gate", "rank", "judge", "size", "decide")

	if raw, err := os.ReadFile(in.auditPath()); err != nil || strings.Contains(string(raw), "AKIA") {
		t.Errorf("audit = %q (%v), want no payload text", raw, err)
	}

	// No block opened a cooldown.
	var out api.GateOutput
	if code := in.post(t, "/v1/delegate/gate", delegateReq(repo, sampleGate), &out); code != http.StatusOK || calls.Load() != 1 {
		t.Errorf("clean gate after the blocks: %d %+v, %d requests", code, out, calls.Load())
	}
}

func TestDecideEgressNamesTheDelegateTools(t *testing.T) {
	var calls atomic.Int32

	srv := typedD1(t, &calls)
	defer srv.Close()

	bin, _ := decideScanner(t)
	in := start(t, checkedConfig(srv.URL, bin))
	repo := repoWithCommit(t)

	for _, c := range []struct {
		path string
		body any
	}{
		{"/v1/delegate/gate", delegateReq(repo, sampleGate)},
		{"/v1/delegate/rank", delegateReq(repo, sampleRank)},
		{"/v1/delegate/judge", delegateReq(repo, sampleJudge)},
		{"/v1/delegate/size", delegateReq(repo, sampleSize)},
		{"/v1/decide", delegateReq(repo, sampleChoice)},
	} {
		var out json.RawMessage
		if code := in.post(t, c.path, c.body, &out); code != http.StatusOK {
			t.Errorf("%s: %d %s", c.path, code, out)
		}
	}

	wantDecisionLines(t, in.auditPath(), repo, "allowed", "gate", "rank", "judge", "size", "decide")
}

// A failing scanner leaves explore usable and opens no cooldown.
func TestDecideEgressDegradesTheExploreFilter(t *testing.T) {
	var calls atomic.Int32

	srv := fakeD1(t, &calls)
	defer srv.Close()

	bin, dir := decideScanner(t)
	in := start(t, checkedConfig(srv.URL, bin))
	repo := d1Repo(t)
	req := request(repo, "", api.Lens{ID: "n", Kind: api.KindText, Query: "needle"})

	writeFile(t, filepath.Join(dir, "broken"), "")

	l := exploreOK(t, in, req).Lenses[0]
	if l.Filtered || l.Status != api.LensResolved || len(l.Evidence) != 2 || !strings.Contains(strings.Join(l.Gaps, "|"), "not filtered: egress blocked by secrets: gitleaks failed") {
		t.Fatalf("lens = %+v, want both hits and the gap", l)
	}

	if calls.Load() != 0 {
		t.Errorf("%d requests to decide.url, want none", calls.Load())
	}

	wantDecisionLines(t, in.auditPath(), repo, "blocked", "explore")

	if err := os.Remove(filepath.Join(dir, "broken")); err != nil {
		t.Fatal(err)
	}

	if l := exploreOK(t, in, req).Lenses[0]; !l.Filtered {
		t.Errorf("lens after the repair = %+v, want filtered", l)
	}
}

func TestDecideEgressCoversTheLocalPlanner(t *testing.T) {
	var calls atomic.Int32

	srv := fakeD1(t, &calls)
	defer srv.Close()

	embed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Input []string }

		_ = json.NewDecoder(r.Body).Decode(&body)

		data := []any{}
		for i := range body.Input {
			data = append(data, map[string]any{"index": i, "embedding": []float64{1}})
		}

		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer embed.Close()

	bin, dir := decideScanner(t)
	in := start(t, checkedConfig(srv.URL, bin)+fmt.Sprintf("[embed]\nurl = %q\n[explore.plan]\nmode = \"local\"\n", embed.URL+"/v1"))
	repo := planRepo(t)

	if out := exploreOK(t, in, taskOnly(repo)); out.Plan == nil || out.Plan.Mode != "local" || calls.Load() != 1 {
		t.Fatalf("plan = %+v, %d decisions, want a local plan with one decision", out.Plan, calls.Load())
	}

	wantDecisionLines(t, in.auditPath(), repo, "allowed", "explore")

	// Without the check the similarity ranks alone.
	writeFile(t, filepath.Join(dir, "broken"), "")

	if out := exploreOK(t, in, taskOnly(repo)); out.Plan == nil || len(out.Plan.Lenses) == 0 || calls.Load() != 1 {
		t.Errorf("plan = %+v, %d decisions, want a plan without a further decision", out.Plan, calls.Load())
	}
}

// checkDecisions turns the check on in the configuration of e, appends extra and loads it.
func (e *loopEnv) checkDecisions(t *testing.T, extra string) {
	t.Helper()

	path := e.d.opts.ConfigPath

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	writeFile(t, path, strings.Replace(string(raw), "[decide]\n", "[decide]\negress = \"on\"\n", 1)+extra)
	e.d.reload()

	if !e.d.config().DecideEgress() {
		t.Fatal("the check is not active")
	}
}

func TestDecideEgressNamesTheGenerativeTools(t *testing.T) {
	e := newLoopEnv(t, true)
	e.grant(t)
	e.checkDecisions(t, "")

	tools := []string{"summarize", "draft", "run_task"}
	for _, tool := range tools {
		code, raw := e.post(t, "/v1/delegate/"+tool, loopBody(e.repo, "the constant", "a.ts"))
		if out := decodeOut(t, raw); code != http.StatusOK || out.Path == "" {
			t.Fatalf("%s: %d %s", tool, code, raw)
		}
	}

	wantDecisionLines(t, e.audit, e.repo, "allowed", tools...)
}

func TestDecideEgressNamesAdvise(t *testing.T) {
	e := newLoopEnv(t, true)
	e.checkDecisions(t, "\n[advise]\nmode = \"brief\"\nbackend = \"external\"\n")

	body := api.DelegateRequest[api.AdviseInput]{Scope: api.Scope{ProjectDir: e.repo}, Input: api.AdviseInput{Stage: "plan", Question: "Is this fine?", SessionID: "s"}}
	code, raw := e.post(t, "/v1/delegate/advise", body)

	var out api.AdviseOutput
	if err := json.Unmarshal(raw, &out); err != nil || code != http.StatusOK || out.Status != api.AdviseOK {
		t.Fatalf("advise: %d %s (%v)", code, raw, err)
	}

	wantDecisionLines(t, e.audit, e.repo, "allowed", "advise")
}

// In auto the host decides: 0.0.0.0 reaches the local server on Linux but is no loopback address.
func TestDecideEgressAuto(t *testing.T) {
	var calls atomic.Int32

	srv := typedD1(t, &calls)
	defer srv.Close()

	repo := repoWithCommit(t)

	for host, checked := range map[string]bool{"127.0.0.1": false, "0.0.0.0": true} {
		t.Run(host, func(t *testing.T) {
			bin, dir := decideScanner(t)
			in := start(t, fmt.Sprintf("[decide]\nurl = %q\n[explore.bin]\ngitleaks = %q\n", strings.Replace(srv.URL, "127.0.0.1", host, 1), bin))

			var out api.GateOutput
			if code := in.post(t, "/v1/delegate/gate", delegateReq(repo, sampleGate), &out); code != http.StatusOK || out.Verdict != api.VerdictAccept {
				t.Fatalf("gate: %d %+v", code, out)
			}

			if !checked {
				if n := scannerRuns(t, dir); n != 0 {
					t.Errorf("%d gitleaks runs for a loopback endpoint", n)
				}

				if _, err := os.Stat(in.auditPath()); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("audit: %v, want no file for a loopback endpoint", err)
				}

				return
			}

			if n := scannerRuns(t, dir); n != 1 {
				t.Errorf("%d gitleaks runs, want 1", n)
			}

			wantDecisionLines(t, in.auditPath(), repo, "allowed", "gate")
		})
	}
}
