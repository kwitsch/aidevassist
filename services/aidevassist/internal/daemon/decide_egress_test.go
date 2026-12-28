package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/egress"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/loop"
)

// fakeScanner stands in for the secret scanner. It finds AKIA_FAKE_SECRET, counts its calls, fails
// while broken is set and takes the time wait.
type fakeScanner struct {
	calls  atomic.Int32
	broken atomic.Bool
	wait   time.Duration
}

func (f *fakeScanner) scan(ctx context.Context, text string) (bool, error) {
	f.calls.Add(1)

	select {
	case <-time.After(f.wait):
	case <-ctx.Done():
		return false, ctx.Err()
	}

	if f.broken.Load() {
		return false, errors.New("the scanner is broken")
	}

	return strings.Contains(text, testSecret), nil
}

// build is a constructor for Options.newScanner.
func (f *fakeScanner) build() (egress.ScanFunc, error) { return f.scan, nil }

// noScanner is a constructor that fails.
func noScanner() (egress.ScanFunc, error) { return nil, errors.New("no rules") }

func checkedConfig(url string) string {
	return fmt.Sprintf("[decide]\nurl = %q\negress = \"on\"\n[explore.bin]\ngo = \"/nonexistent/go\"\n", url)
}

func (in *instance) auditPath() string {
	return filepath.Join(filepath.Dir(in.logPath), "egress.jsonl")
}

func (in *instance) advisePath() string {
	return filepath.Join(filepath.Dir(in.logPath), "advise.jsonl")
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
	url, calls := typedD1(t)

	in := startScanned(t, checkedConfig(url), (&fakeScanner{}).build)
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
		if want := c.tool + ": egress blocked by secrets: the payload holds a secret"; code != http.StatusBadGateway || e.Code != api.CodeUpstream || e.Message != want {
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
	url, _ := typedD1(t)

	in := startScanned(t, checkedConfig(url), (&fakeScanner{}).build)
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
	url, calls := fakeD1(t)

	scanner := &fakeScanner{}
	in := startScanned(t, checkedConfig(url), scanner.build)
	repo := d1Repo(t)
	req := request(repo, "", textLensOf("n", "needle"))

	scanner.broken.Store(true)

	l := exploreOK(t, in, req).Lenses[0]
	if l.Filtered || l.Status != api.LensResolved || len(l.Evidence) != 2 || !strings.Contains(strings.Join(l.Gaps, "|"), "not filtered: egress blocked by secrets: the secret scan failed") {
		t.Fatalf("lens = %+v, want both hits and the gap", l)
	}

	if calls.Load() != 0 {
		t.Errorf("%d requests to decide.url, want none", calls.Load())
	}

	wantDecisionLines(t, in.auditPath(), repo, "blocked", "explore")

	scanner.broken.Store(false)

	if l := exploreOK(t, in, req).Lenses[0]; !l.Filtered {
		t.Errorf("lens after the repair = %+v, want filtered", l)
	}
}

func TestDecideEgressCoversTheLocalPlanner(t *testing.T) {
	url, calls := fakeD1(t)

	embed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Input []string }

		_ = json.NewDecoder(r.Body).Decode(&body)
		answerEmbeddings(w, body.Input)
	}))
	defer embed.Close()

	scanner := &fakeScanner{}
	in := startScanned(t, checkedConfig(url)+fmt.Sprintf("[embed]\nurl = %q\n[explore.plan]\nmode = \"local\"\n", embed.URL+"/v1"), scanner.build)
	repo := planRepo(t)

	if out := exploreOK(t, in, taskOnly(repo)); out.Plan == nil || out.Plan.Mode != "local" || calls.Load() != 1 {
		t.Fatalf("plan = %+v, %d decisions, want a local plan with one decision", out.Plan, calls.Load())
	}

	wantDecisionLines(t, in.auditPath(), repo, "allowed", "explore")

	// Without the check the similarity ranks alone.
	scanner.broken.Store(true)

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
	url, _ := typedD1(t)

	repo := repoWithCommit(t)

	for host, checked := range map[string]bool{"127.0.0.1": false, "0.0.0.0": true} {
		t.Run(host, func(t *testing.T) {
			scanner := &fakeScanner{}
			in := startScanned(t, fmt.Sprintf("[decide]\nurl = %q\n", strings.Replace(url, "127.0.0.1", host, 1)), scanner.build)

			var out api.GateOutput
			if code := in.post(t, "/v1/delegate/gate", delegateReq(repo, sampleGate), &out); code != http.StatusOK || out.Verdict != api.VerdictAccept {
				t.Fatalf("gate: %d %+v", code, out)
			}

			if !checked {
				if n := scanner.calls.Load(); n != 0 {
					t.Errorf("%d scans for a loopback endpoint", n)
				}

				if _, err := os.Stat(in.auditPath()); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("audit: %v, want no file for a loopback endpoint", err)
				}

				return
			}

			if n := scanner.calls.Load(); n != 1 {
				t.Errorf("%d scans, want 1", n)
			}

			wantDecisionLines(t, in.auditPath(), repo, "allowed", "gate")
		})
	}
}

// egress.scan_secrets is about the payload of a generative loop only: decision requests and records
// are scanned with it off too.
func TestScanSecretsOffClearsOnlyThePayload(t *testing.T) {
	url, decisions := typedD1(t)

	var sent atomic.Value

	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sent.Store(string(body))

		_, _ = w.Write([]byte(`{"model":"real-model","choices":[{"message":{"role":"assistant","content":"` + externalAnswer + `"}}]}`))
	}))
	t.Cleanup(llm.Close)

	in := startScanned(t, checkedConfig(url)+fmt.Sprintf("[loop]\nbackend = \"external\"\n[llm]\nurl = %q\nmodels = [\"m1\"]\n[egress]\nscan_secrets = false\n", llm.URL)+collecting, (&fakeScanner{}).build)
	repo := repoWithCommit(t)
	writeFile(t, filepath.Join(repo, "a.ts"), "// "+testSecret+"\n")

	var out api.LoopOutput
	if code := in.post(t, "/v1/delegate/summarize", loopBody(repo, "Summarize", "a.ts"), &out); code != http.StatusOK || out.Path == "" {
		t.Fatalf("summarize: %d %+v, want an external answer", code, out)
	}

	if body, _ := sent.Load().(string); !strings.Contains(body, testSecret) {
		t.Errorf("llm.url got %q, want the payload with the secret", body)
	}

	// The judge of the loop.
	before := decisions.Load()

	code, e := in.failed(t, "/v1/delegate/gate", delegateReq(repo, gateWith("use "+testSecret)))
	if want := "gate: egress blocked by secrets: the payload holds a secret"; code != http.StatusBadGateway || e.Message != want {
		t.Errorf("gate: %d %+v, want 502 %q", code, e, want)
	}

	if n := decisions.Load(); n != before {
		t.Errorf("%d requests to decide.url after the blocked gate, want %d", n, before)
	}

	got := in.recorded(t)
	if len(got) != 2 || got[1]["tool"] != "gate" || got[1]["withheld"] != "secret" || got[1]["request"] != nil {
		t.Errorf("records = %v, want the gate call withheld", got)
	}
}

// The daemon starts without a scanner, and everything that needs a scan is blocked.
func TestAScannerThatCannotBeBuiltBlocks(t *testing.T) {
	url, calls := typedD1(t)
	logged := captureLog(t)
	in := startScanned(t, checkedConfig(url), noScanner)

	code, e := in.failed(t, "/v1/delegate/gate", delegateReq(repoWithCommit(t), sampleGate))
	if want := "gate: egress blocked by secrets: the secret scan failed"; code != http.StatusBadGateway || e.Message != want {
		t.Errorf("gate: %d %+v, want 502 %q", code, e, want)
	}

	in.stopAndWait(t)

	if text := logged(); strings.Count(text, "no rules") != 1 {
		t.Errorf("log = %q, want one line with the reason", text)
	}

	if calls.Load() != 0 {
		t.Errorf("%d requests to decide.url, want none", calls.Load())
	}
}

// The one test of this package with the real scanner.
func TestTheRealScannerBlocksAToken(t *testing.T) {
	url, calls := typedD1(t)
	in := start(t, checkedConfig(url))
	repo := repoWithCommit(t)

	// Put together at run time, so that no scanner flags this file.
	token := "gh" + "p_" + "aB3dE5fG7hJ9kL1mN2pQ4rS6tU8vW0xY2zA4"

	code, e := in.failed(t, "/v1/delegate/gate", delegateReq(repo, gateWith("is "+token+" fine?")))
	if want := "gate: egress blocked by secrets: the payload holds a secret"; code != http.StatusBadGateway || e.Message != want {
		t.Errorf("gate: %d %+v, want 502 %q", code, e, want)
	}

	if calls.Load() != 0 {
		t.Errorf("%d requests to decide.url, want none", calls.Load())
	}

	wantDecisionLines(t, in.auditPath(), repo, "blocked", "gate")
}

// A reload builds new gates over the scanner of the start.
func TestTheScannerIsBuiltOnce(t *testing.T) {
	var built atomic.Int32

	scanner := &fakeScanner{}

	d, err := New(Options{ConfigPath: filepath.Join(t.TempDir(), "absent.toml"), newScanner: func() (egress.ScanFunc, error) {
		built.Add(1)

		return scanner.scan, nil
	}})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(d.pool.Close)
	d.reload()

	state := d.state.Load()
	for _, gate := range []*egress.Gate{state.loop.Gate, state.advisor.External.(*loop.Loop).Gate} {
		if err := gate.Scan(context.Background(), "clean"); err != nil {
			t.Error(err)
		}
	}

	if built.Load() != 1 || scanner.calls.Load() != 2 {
		t.Errorf("built %d times, %d scans; want 1 and 2", built.Load(), scanner.calls.Load())
	}
}
