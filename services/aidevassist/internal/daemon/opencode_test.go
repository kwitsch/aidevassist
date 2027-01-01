package daemon

import (
	"context"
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
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gittest"
)

// scriptedOpencode is a stand-in for opencode that logs its configuration file and its stdin and
// answers with one text.
func scriptedOpencode(t *testing.T, answer string) (bin, logf string) {
	t.Helper()

	dir := t.TempDir()
	bin, logf = filepath.Join(dir, "opencode"), filepath.Join(dir, "log")

	text, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}

	writeFile(t, filepath.Join(dir, "events"), `{"type":"step_start","part":{}}`+"\n"+`{"type":"text","part":{"text":`+string(text)+`}}`+"\n"+`{"type":"step_finish","part":{"cost":0.1}}`+"\n")
	writeExec(t, bin, "#!/bin/sh\n{ printf '%s\\n' \"$*\" \"$(cat \"$OPENCODE_CONFIG\")\"; cat; echo; } >>"+shQuote(logf)+"\ncat "+shQuote(filepath.Join(dir, "events"))+"\n")

	return bin, logf
}

// opencodeTOML is a configuration with the models and the binary, and with head in front.
func opencodeTOML(bin, head string) string {
	return head + fmt.Sprintf("\n[decide.opencode_run]\nmodel = \"acme/decide\"\n[loop.opencode_run]\nmodel = \"acme/loop\"\n[advise.opencode_run]\nmodel = \"acme/advise\"\nmax_turns = 9\n[explore.bin]\nopencode = %q\ngo = \"/nonexistent/go\"\n", bin)
}

func logged(t *testing.T, path string) string {
	t.Helper()

	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return ""
	}

	if err != nil {
		t.Fatal(err)
	}

	return string(raw)
}

// denies fails unless the permissions of the child deny the C2 patterns of the tests and the default C3 ones.
func denies(t *testing.T, log string) {
	t.Helper()

	for _, resource := range []string{"conf", "conf/**", "**/.env*", ".env*"} {
		if !strings.Contains(log, `{"action":"read","resource":"`+resource+`","effect":"deny"}`) {
			t.Errorf("the child may read %s: %s", resource, log)
		}
	}
}

// confidential adds conf/c.go and marks conf as C2.
func confidential(t *testing.T, repo string) {
	t.Helper()
	put(t, repo, "conf/c.go", "// Package conf hides plums near a needle.\npackage conf\n\nfunc Plum() {}\n")
	put(t, repo, ".aidevassist.toml", "[data_classes]\nc2 = [\"conf\"]\n")
	gittest.Run(t, repo, "commit", "-q", "-m", "conf")
}

func TestOpencodeAnswersAConceptLens(t *testing.T) {
	bin, logf := scriptedOpencode(t, `{"findings":[{"path":"keep.txt","line":1}]}`)
	in := start(t, opencodeTOML(bin, "[explore.concept]\nmode = \"opencode_run\"\n"))
	repo := d1Repo(t)
	confidential(t, repo)

	l := exploreOK(t, in, request(repo, "", conceptLens())).Lenses[0]
	if l.Status != api.LensResolved || len(l.Evidence) != 1 || l.Evidence[0].Via != "opencode_run" {
		t.Errorf("lens = %+v", l)
	}

	log := logged(t, logf)
	denies(t, log)

	if !strings.Contains(log, "-m acme/loop\n") {
		t.Errorf("log = %s", log)
	}

	if lines := decisionLines(t, in.auditPath()); len(lines) != 1 || lines[0]["model"] != "acme/loop" || lines[0]["tool"] != "explore" || lines[0]["verdict"] != "allowed" {
		t.Errorf("audit = %v", lines)
	}
}

func TestOpencodePlans(t *testing.T) {
	bin, logf := scriptedOpencode(t, `{"lenses":[{"kind":"outline","target":"keep.go"}]}`)
	in := startScanned(t, opencodeTOML(bin, "[explore.plan]\nmode = \"opencode_run\"\n"), (&fakeScanner{}).build)
	repo := planRepo(t)
	confidential(t, repo)

	if out := exploreOK(t, in, taskOnly(repo)); out.Plan == nil || out.Plan.Mode != "opencode_run" || len(out.Plan.Lenses) != 1 {
		t.Fatalf("plan = %+v", out.Plan)
	}

	if log := logged(t, logf); !strings.Contains(log, "conf/c.go\n") || strings.Contains(log, "plums") || strings.Contains(log, "Plum") || strings.Contains(log, `"allow"`) {
		t.Errorf("log = %s", log)
	}

	leak := taskOnly(repo)
	leak.Input.Task = "use " + testSecret

	code, e := in.failed(t, "/v1/explore", leak)
	if want := "planning the lenses (opencode_run) failed: egress blocked by secrets: the payload holds a secret; name lenses yourself or try again"; code != http.StatusBadGateway || e.Message != want {
		t.Errorf("%d %q, want %q", code, e.Message, want)
	}
}

func TestOpencodeRunsTheGenerativeTools(t *testing.T) {
	bin, logf := scriptedOpencode(t, "an opencode answer")
	in := startScanned(t, opencodeTOML(bin, "[loop]\nbackend = \"opencode_run\"\n"), (&fakeScanner{}).build)
	repo := repoWithCommit(t)
	confidential(t, repo)

	summarize := func(text string, files ...string) api.LoopOutput {
		var out api.LoopOutput
		if code := in.post(t, "/v1/delegate/summarize", loopBody(repo, text, files...), &out); code != http.StatusOK {
			t.Fatalf("status %d", code)
		}

		return out
	}

	if out := summarize("use "+testSecret, "a.ts"); out.Route != "claude" || out.Check != "secrets" || out.Backend != "opencode_run" || logged(t, logf) != "" {
		t.Errorf("secret: %+v", out)
	}

	if out := summarize("x", "conf/c.go"); out.Route != "claude" || out.Check != "class" || logged(t, logf) != "" {
		t.Errorf("C2 file: %+v", out)
	}

	if out := summarize("x", "a.ts"); out.Backend != "opencode_run" || out.Source != "daemon" || out.Path == "" {
		t.Errorf("answer: %+v", out)
	}

	denies(t, logged(t, logf))
}

// decideTOML selects opencode as the backend or as the fallback of a loopback endpoint.
func decideTOML(bin, url, role string) string {
	if role == "backend" {
		return opencodeTOML(bin, "[decide]\nbackend = \"opencode_run\"\ntimeout_ms = 30000\n")
	}

	return opencodeTOML(bin, fmt.Sprintf("[decide]\nurl = %q\nfallback = \"opencode_run\"\ntimeout_ms = 30000\n", url))
}

func TestOpencodeDecides(t *testing.T) {
	bin, logf := scriptedOpencode(t, `{"answers":{"q0":{"type":"noul","noul":0.95}}}`)

	in := startScanned(t, decideTOML(bin, "", "backend"), (&fakeScanner{}).build)
	repo := repoWithCommit(t)

	code, e := in.failed(t, "/v1/delegate/gate", delegateReq(repo, gateWith("use "+testSecret)))
	if code != http.StatusBadGateway || e.Message != "gate: egress blocked by secrets: the payload holds a secret" || logged(t, logf) != "" {
		t.Errorf("secret: %d %+v", code, e)
	}

	var out api.GateOutput
	if code := in.post(t, "/v1/delegate/gate", delegateReq(repo, sampleGate), &out); code != http.StatusOK || out.Model != "acme/decide" || out.Verdict != api.VerdictAccept {
		t.Errorf("gate right after the block: %d %+v", code, out)
	}

	if log := logged(t, logf); strings.Contains(log, `"allow"`) || !strings.Contains(log, `"steps":1`) {
		t.Errorf("log = %s", log)
	}

	lines := decisionLines(t, in.auditPath())
	if len(lines) != 2 || lines[0]["verdict"] != "blocked" || lines[1]["verdict"] != "allowed" || lines[1]["model"] != "acme/decide" {
		t.Errorf("audit = %v", lines)
	}
}

// C2 stays here when opencode answers, and also when it may only step in for a local endpoint.
func TestOpencodeDecisionsHoldConfidentialHitsBack(t *testing.T) {
	url, _ := fakeD1(t)
	bin, _ := scriptedOpencode(t, `{"answers":{"q0":{"type":"noul","noul":0.95}}}`)

	for _, role := range []string{"backend", "fallback"} {
		in := start(t, decideTOML(bin, url, role))
		repo := repoWithCommit(t)
		put(t, repo, "keep.txt", "needle\n")
		confidential(t, repo)

		l := exploreOK(t, in, request(repo, "", textLensOf("n", "needle"))).Lenses[0]
		if !l.Filtered || len(l.Evidence) != 2 || !strings.Contains(strings.Join(l.Gaps, "|"), "1 hits not filtered: C2 files are not sent to opencode") {
			t.Errorf("%s: lens = %+v", role, l)
		}

		if d := in.configValue(t, "decide."+role); d != "opencode_run" {
			t.Errorf("decide.%s = %v", role, d)
		}
	}
}

func TestOpencodeAdvises(t *testing.T) {
	bin, logf := scriptedOpencode(t, `{"verdict":"adjust","advice":"look at a.ts"}`)
	in := start(t, opencodeTOML(bin, "[advise]\nmode = \"brief\"\nbackend = \"opencode_run\"\n"))
	repo := repoWithCommit(t)
	confidential(t, repo)
	writeFile(t, filepath.Join(repo, "conf", "c.go"), "package conf // changed plums\n")
	writeFile(t, filepath.Join(repo, "a.ts"), "export const a = 2;\n")

	scope := api.Scope{ProjectDir: repo}

	out, _ := consult(t, in, scope, api.AdviseInput{Stage: "plan", Question: "q", Files: []string{"conf/c.go"}})
	if out.Status != api.AdviseUnavailable || out.Reason != api.AdviseEgress || logged(t, logf) != "" {
		t.Errorf("C2 file: %+v", out)
	}

	out, _ = consult(t, in, scope, api.AdviseInput{Stage: "verify", Question: "q", Diff: true, CallerModel: "claude-fable-5-2"})
	if out.Status != api.AdviseOK || out.Backend != "opencode_run" || out.Model != "acme/advise" || out.Advice != "look at a.ts" {
		t.Errorf("out = %+v", out)
	}

	log := logged(t, logf)
	denies(t, log)

	if !strings.Contains(log, `"steps":9`) || !strings.Contains(log, "const a = 2") || strings.Contains(log, "plums") || strings.Contains(log, "conf/c.go") {
		t.Errorf("log = %s", log)
	}
}

func TestOpencodeChildrenHaveSlotsOfTheirOwn(t *testing.T) {
	bin, _ := scriptedOpencode(t, "an opencode answer")
	e := newLoopEnv(t, true)
	writeFile(t, e.d.opts.ConfigPath, strings.Replace(opencodeTOML(bin, "[loop]\nbackend = \"opencode_run\"\n"), "[explore.bin]\n", "[explore.bin]\nclaude = \"/nonexistent/claude\"\n", 1))
	e.d.reload()

	if err := os.Remove(filepath.Join(e.repo, ".aidevassist.toml")); err != nil {
		t.Fatal(err)
	}

	// The fixture gives claude one slot.
	release, err := e.d.children.Acquire(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	code, raw := e.post(t, "/v1/delegate/summarize", loopBody(e.repo, "x", "a.ts"))
	if out := decodeOut(t, raw); code != http.StatusOK || out.Backend != "opencode_run" || out.Path == "" {
		t.Errorf("%d %s", code, raw)
	}
}

// failingExternal is an environment whose [llm] endpoint fails, with opencode and its models in the
// configuration and extra behind it.
func failingExternal(t *testing.T, bin, extra string) *loopEnv {
	t.Helper()

	e := newLoopEnv(t, true)
	e.llmFail.Store(true)

	raw, err := os.ReadFile(e.d.opts.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}

	writeFile(t, e.d.opts.ConfigPath, strings.Replace(string(raw), "[explore.bin]\n", fmt.Sprintf("[explore.bin]\nopencode = %q\n", bin), 1)+
		"\n[loop.opencode_run]\nmodel = \"acme/loop\"\n[advise.opencode_run]\nmodel = \"acme/advise\"\n"+extra)
	e.d.reload()

	return e
}

func TestOpencodeStepsInForAFailedLoopCall(t *testing.T) {
	bin, logf := scriptedOpencode(t, "an opencode answer")
	e := failingExternal(t, bin, "[loop]\nbackend = \"external\"\nfallback = \"opencode_run\"\n")

	code, raw := e.post(t, "/v1/delegate/summarize", loopBody(e.repo, "x", "a.ts"))
	if out := decodeOut(t, raw); code != http.StatusOK || out.Backend != "opencode_run" || out.Fallback != "llm_failed" || out.Path == "" {
		t.Errorf("%d %s", code, raw)
	}

	if e.hits.Load() != 1 || e.claudeRan() || !strings.Contains(logged(t, logf), "-m acme/loop\n") {
		t.Errorf("%d requests to [llm], claude ran: %v, log = %s", e.hits.Load(), e.claudeRan(), logged(t, logf))
	}
}

func TestOpencodeStepsInForAFailedExternalReviewer(t *testing.T) {
	bin, logf := scriptedOpencode(t, `{"verdict":"adjust","advice":"look at a.ts"}`)
	e := failingExternal(t, bin, "[advise]\nmode = \"brief\"\nbackend = \"external\"\nfallback = \"opencode_run\"\n")

	code, raw := e.post(t, "/v1/delegate/advise", api.DelegateRequest[api.AdviseInput]{Scope: api.Scope{ProjectDir: e.repo}, Input: api.AdviseInput{Stage: "plan", Question: "q"}})

	var out api.AdviseOutput
	if err := json.Unmarshal(raw, &out); err != nil || code != http.StatusOK || out.Status != api.AdviseOK || out.Backend != "opencode_run" || out.Model != "acme/advise" ||
		!strings.Contains(strings.Join(out.Notes, "|"), "answered by opencode: the external model failed (llm_failed)") {
		t.Errorf("%d %s (%v)", code, raw, err)
	}

	if e.hits.Load() != 1 || e.claudeRan() || !strings.Contains(logged(t, logf), "-m acme/advise\n") {
		t.Errorf("%d requests to [llm], claude ran: %v, log = %s", e.hits.Load(), e.claudeRan(), logged(t, logf))
	}
}

// The local plan shows the decision model the files by what they say: opencode gets only the path of a C2 file.
func TestOpencodeDecidesALocalPlanWithoutConfidentialContent(t *testing.T) {
	url, _ := remoteEndpoint(t)
	bin, logf := scriptedOpencode(t, `{"answers":{"q0":{"type":"noul","noul":0.95}}}`)
	in := startScanned(t, decideTOML(bin, "", "backend")+fmt.Sprintf("[embed]\nurl = %q\n[explore.plan]\nmode = \"local\"\n", url+"/v1"), (&fakeScanner{}).build)
	repo := planRepo(t)
	confidential(t, repo)

	// The stand-in answers one question only, so the plan may rank without it: what counts is what it was sent.
	exploreOK(t, in, taskOnly(repo))

	if log := logged(t, logf); !strings.Contains(log, "conf/c.go") || !strings.Contains(log, "keep.go | Package keep") || strings.Contains(log, "plums") || strings.Contains(log, "Plum") {
		t.Errorf("log = %s", log)
	}
}

// Every case has a daemon of its own, so that the endpoint is asked and fails before opencode may step in.
func TestOpencodeStepsInForAFailedDecision(t *testing.T) {
	for _, secret := range []bool{false, true} {
		var calls atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		}))
		t.Cleanup(srv.Close)

		bin, logf := scriptedOpencode(t, `{"answers":{"q0":{"type":"noul","noul":0.95}}}`)
		in := startScanned(t, decideTOML(bin, srv.URL, "fallback"), (&fakeScanner{}).build)
		repo := repoWithCommit(t)

		if secret {
			code, e := in.failed(t, "/v1/delegate/gate", delegateReq(repo, gateWith("use "+testSecret)))
			if code != http.StatusBadGateway || e.Message != "gate: egress blocked by secrets: the payload holds a secret" || logged(t, logf) != "" {
				t.Errorf("secret: %d %+v, log = %s", code, e, logged(t, logf))
			}
		} else {
			var out api.GateOutput
			if code := in.post(t, "/v1/delegate/gate", delegateReq(repo, sampleGate), &out); code != http.StatusOK || out.Model != "acme/decide" || out.Verdict != api.VerdictAccept {
				t.Errorf("gate: %d %+v", code, out)
			}

			if log := logged(t, logf); !strings.Contains(log, "-m acme/decide\n") {
				t.Errorf("log = %s", log)
			}
		}

		if calls.Load() != 1 {
			t.Errorf("secret %v: %d requests to decide.url, want 1", secret, calls.Load())
		}
	}
}

// The child gets a diff without its middle, the scan the whole one.
func TestOpencodeAdvisesOnACutDiff(t *testing.T) {
	for _, secret := range []bool{false, true} {
		bin, logf := scriptedOpencode(t, `{"verdict":"adjust","advice":"look at a.ts"}`)
		in := startScanned(t, opencodeTOML(bin, "[advise]\nmode = \"brief\"\nbackend = \"opencode_run\"\n[advise.brief]\ndiff_bytes = 1000\n"), (&fakeScanner{}).build)
		repo := repoWithCommit(t)

		middle := "the middle"
		if secret {
			middle += " " + testSecret
		}

		filler := strings.Repeat("// filler\n", 200)

		writeFile(t, filepath.Join(repo, "a.ts"), "// the head\n"+filler+"// "+middle+"\n"+filler+"// the tail\n")

		out, _ := consult(t, in, api.Scope{ProjectDir: repo}, api.AdviseInput{Stage: "verify", Question: "q", Diff: true})
		log := logged(t, logf)

		switch {
		case secret && (out.Status != api.AdviseUnavailable || out.Reason != api.AdviseEgress || log != ""):
			t.Errorf("secret: %+v, log = %s", out, log)
		case !secret && (out.Status != api.AdviseOK || out.Backend != "opencode_run" || !strings.Contains(log, "the tail") || strings.Contains(log, "the middle")):
			t.Errorf("out = %+v, log = %s", out, log)
		}
	}
}
