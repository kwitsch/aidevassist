package loop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/claudep"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/d1"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/delegate"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/egress"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/obs"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/sched"
)

const answered = `echo '{"type":"result","is_error":false,"result":"a summary"}'`

// externalAnswer is the default answer of the llm.url stand-in.
const externalAnswer = "an external draft"

// loopToken is the bearer token in the fixture's llm.token_file.
const loopToken = "loop-token-value"

// claudePromptOfSummarize is what a claude_p child gets for summarizeReq.
const claudePromptOfSummarize = "Summarize\n\nFiles (relative to the current directory):\n- a.go\n"

var summarizeReq = Request{Prompt: "Summarize", Files: []string{"a.go"}}

// llmMock is an OpenAI-compatible stand-in for llm.url. It counts requests, keeps the last body and
// Authorization header, and answers content as model "real-model", or status when it is not 200;
// with hang it waits for the request's context instead of answering.
type llmMock struct {
	hits    atomic.Int32
	mu      sync.Mutex
	body    map[string]any
	auth    string
	status  int
	content string
	hang    bool
}

func newLLMMock(t *testing.T) (*llmMock, string) {
	t.Helper()

	m := &llmMock{status: http.StatusOK, content: externalAnswer}
	srv := httptest.NewServer(http.HandlerFunc(m.serve))
	t.Cleanup(srv.Close)

	return m, srv.URL
}

func (m *llmMock) serve(w http.ResponseWriter, r *http.Request) {
	m.hits.Add(1)

	var body map[string]any

	_ = json.NewDecoder(r.Body).Decode(&body)

	m.mu.Lock()
	m.body, m.auth = body, r.Header.Get("Authorization")
	status, content, hang := m.status, m.content, m.hang
	m.mu.Unlock()

	if hang {
		<-r.Context().Done()

		return
	}

	if status != http.StatusOK {
		w.WriteHeader(status)

		return
	}

	_ = json.NewEncoder(w).Encode(map[string]any{"model": "real-model", "choices": []any{
		map[string]any{"message": map[string]any{"role": "assistant", "content": content}},
	}})
}

func (m *llmMock) set(f func(m *llmMock)) {
	m.mu.Lock()
	defer m.mu.Unlock()

	f(m)
}

func (m *llmMock) last() (body map[string]any, auth string, hits int32) {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.body, m.auth, m.hits.Load()
}

// fakeDecider answers the judge questions as model "judge-model", or fails with err: p says that the
// answer follows the instructions, refuses and unfinished that it has the defect.
type fakeDecider struct {
	mu         sync.Mutex
	p          float64
	refuses    float64
	unfinished float64
	err        error
	calls      int
	state      string
	questions  map[string]d1.Question
}

func (f *fakeDecider) Ask(_ context.Context, state string, qs map[string]d1.Question) (string, map[string]d1.Answer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.calls++
	f.state, f.questions = state, qs

	if f.err != nil {
		return "", nil, f.err
	}

	p, refuses, unfinished := f.p, f.refuses, f.unfinished

	return "judge-model", map[string]d1.Answer{
		"follows":    {Type: "noul", Noul: &p},
		"refuses":    {Type: "noul", Noul: &refuses},
		"unfinished": {Type: "noul", Noul: &unfinished},
	}, nil
}

func (f *fakeDecider) seen() (state string, qs map[string]d1.Question, calls int) {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.state, f.questions, f.calls
}

// fixture is a repository with the tracked file a.go, a real claudep.Runner over a claude stand-in
// (one log line per run), a real egress.Gate over a gitleaks stand-in (exit 3 on AKIA_FAKE_SECRET),
// an llm.url stand-in and a judge that accepts with 0.9.
type fixture struct {
	home        string
	claudeDir   string
	gitleaksDir string
	audit       string
	llm         *llmMock
	judge       *fakeDecider
	l           *Loop
}

// shQuote single-quotes s for a POSIX shell script.
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func writeTestFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()

	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func newFixture(t *testing.T, claudeBody, daemonBackend string) *fixture {
	t.Helper()

	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	git := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", home, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	git("init", "-q")
	writeTestFile(t, filepath.Join(home, "a.go"), "package a\n", 0o600)
	git("add", "a.go")
	git("commit", "-q", "-m", "init")

	f := &fixture{home: home, claudeDir: t.TempDir(), gitleaksDir: t.TempDir(), audit: filepath.Join(t.TempDir(), "egress.jsonl"), judge: &fakeDecider{p: 0.9}}

	claudeBin := filepath.Join(f.claudeDir, "claude")
	writeTestFile(t, claudeBin, "#!/bin/sh\necho \"cwd=$(pwd)\" >> "+shQuote(filepath.Join(f.claudeDir, "log"))+"\ncat > "+shQuote(filepath.Join(f.claudeDir, "stdin"))+"\n"+claudeBody+"\n", 0o755)

	gitleaksIn := filepath.Join(f.gitleaksDir, "stdin")
	gitleaksBin := filepath.Join(f.gitleaksDir, "gitleaks")
	writeTestFile(t, gitleaksBin, "#!/bin/sh\n[ \"$(tee "+shQuote(gitleaksIn)+" | grep -c AKIA_FAKE_SECRET)\" = 0 ] || exit 3\n", 0o755)

	tokenFile := filepath.Join(t.TempDir(), "llm-token")
	writeTestFile(t, tokenFile, loopToken+"\n", 0o600)

	var url string

	f.llm, url = newLLMMock(t)

	f.l = &Loop{
		Claude: &claudep.Runner{Bin: claudeBin, Model: "haiku", Limit: sched.New(1), Grace: 200 * time.Millisecond},
		Gate: &egress.Gate{
			Git:           projcfg.ExecGit{Bin: "git"},
			Gitleaks:      gitleaksBin,
			TrackedOnly:   true,
			ScanSecrets:   true,
			DaemonBackend: daemonBackend,
			RequireTrust:  true,
			Audit:         obs.Open(f.audit),
			Model:         "m1",
		},
		LLM:        LLM{URL: url, TokenFile: tokenFile, MaxTokens: 512},
		Judge:      f.judge,
		Thresholds: delegate.Thresholds{Accept: 0.85, Reject: 0.35},
	}

	return f
}

// eff is the effective configuration with loop.backend = backend from the daemon.
func (f *fixture) eff(backend string) *api.EffectiveConfig {
	return &api.EffectiveConfig{Home: f.home, CommonDir: filepath.Join(f.home, ".git"),
		Entries: []api.ConfigEntry{{Key: "loop.backend", Value: backend, Source: api.SourceDaemon, Class: "policy"}}}
}

// classified is eff with data classes.
func (f *fixture) classified(backend string, c2, c3 []string) *api.EffectiveConfig {
	eff := f.eff(backend)
	eff.Entries = append(eff.Entries, api.ConfigEntry{Key: "data_classes.c2", Value: c2}, api.ConfigEntry{Key: "data_classes.c3", Value: c3})

	return eff
}

// runExternal runs req with the daemon's external backend and fails on an error.
func (f *fixture) runExternal(t *testing.T, req Request) *api.LoopOutput {
	t.Helper()

	res, err := f.l.Run(context.Background(), f.eff(egress.BackendExternal), req)
	if err != nil {
		t.Fatalf("Run error = %v, want a result", err)
	}

	return res
}

func exists(t *testing.T, path string) bool {
	t.Helper()

	_, err := os.Stat(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}

	return err == nil
}

func (f *fixture) claudeRan(t *testing.T) bool {
	t.Helper()

	return exists(t, filepath.Join(f.claudeDir, "log"))
}

// claudeRuns counts the claude children that started.
func (f *fixture) claudeRuns(t *testing.T) int {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join(f.claudeDir, "log"))
	if errors.Is(err, fs.ErrNotExist) {
		return 0
	}

	if err != nil {
		t.Fatal(err)
	}

	return strings.Count(string(raw), "\n")
}

func (f *fixture) claudeStdin(t *testing.T) string {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join(f.claudeDir, "stdin"))
	if err != nil {
		t.Fatal(err)
	}

	return string(raw)
}

func (f *fixture) gitleaksRan(t *testing.T) bool {
	t.Helper()

	return exists(t, filepath.Join(f.gitleaksDir, "stdin"))
}

// auditLines returns the decoded lines of the egress audit; nil when it does not exist.
func auditLines(t *testing.T, path string) []map[string]any {
	t.Helper()

	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}

	if err != nil {
		t.Fatal(err)
	}

	var out []map[string]any

	for line := range strings.SplitSeq(strings.TrimSuffix(string(raw), "\n"), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("audit line %q: %v", line, err)
		}

		out = append(out, m)
	}

	return out
}

// sentLine asserts an allowed line followed by a sent line with model and result.
func sentLine(t *testing.T, path, model, result string) {
	t.Helper()

	lines := auditLines(t, path)
	if len(lines) != 2 || lines[0]["verdict"] != "allowed" || lines[1]["verdict"] != "sent" ||
		lines[1]["model"] != model || lines[1]["result"] != result {
		t.Errorf("audit lines = %v, want allowed then sent with model %s and result %s", lines, model, result)
	}
}

// sameOutput compares got with want, the judge by value.
func sameOutput(t *testing.T, got *api.LoopOutput, want api.LoopOutput) {
	t.Helper()

	g := *got
	gj, wj := g.Judge, want.Judge
	g.Judge, want.Judge = nil, nil

	if g != want || (gj == nil) != (wj == nil) || (gj != nil && *gj != *wj) {
		t.Errorf("Run = %+v (judge %+v), want %+v (judge %+v)", g, gj, want, wj)
	}
}

func TestLoopConstants(t *testing.T) {
	if llmTimeout != 3*time.Minute {
		t.Errorf("llmTimeout = %v, want 3m", llmTimeout)
	}
}

func TestLoopRunClaudePReturnsTheAnswer(t *testing.T) {
	f := newFixture(t, answered, egress.BackendClaudeP)

	res, err := f.l.Run(context.Background(), f.eff(egress.BackendClaudeP), summarizeReq)
	if err != nil {
		t.Fatal(err)
	}

	if want := (api.LoopOutput{Backend: "claude_p", Source: "daemon", Text: "a summary"}); *res != want {
		t.Errorf("Run = %+v, want %+v", *res, want)
	}

	if got := f.claudeStdin(t); got != claudePromptOfSummarize {
		t.Errorf("prompt = %q", got)
	}

	log, err := os.ReadFile(filepath.Join(f.claudeDir, "log"))
	if err != nil || strings.TrimSpace(string(log)) != "cwd="+f.home {
		t.Errorf("claude log = %q (%v), want cwd = %s", log, err, f.home)
	}

	if exists(t, f.audit) || f.gitleaksRan(t) {
		t.Error("a claude_p call ran egress checks")
	}

	if _, _, hits := f.llm.last(); hits != 0 {
		t.Errorf("llm.url got %d requests", hits)
	}
}

func TestLoopRunClaudePWithoutFilesSendsThePromptAsIs(t *testing.T) {
	f := newFixture(t, answered, egress.BackendClaudeP)

	if _, err := f.l.Run(context.Background(), f.eff(egress.BackendClaudeP), Request{Prompt: "Draft a note"}); err != nil {
		t.Fatal(err)
	}

	if got := f.claudeStdin(t); got != "Draft a note" {
		t.Errorf("prompt = %q", got)
	}
}

func TestLoopRunClaudePFailureRoutesToClaude(t *testing.T) {
	background := func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) }

	cases := []struct {
		name, body, reason string
		ctx                func() (context.Context, context.CancelFunc)
	}{
		{"exit status", "exit 1", "failed", background},
		{"is_error", `echo '{"is_error":true,"result":"no"}'`, "failed", background},
		{"empty result", `echo '{"is_error":false,"result":""}'`, "failed", background},
		{"timeout", "exec sleep 30", "timeout", func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), 300*time.Millisecond)
		}},
		{"canceled", "exec sleep 30", "canceled", func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()

			return ctx, cancel
		}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t, c.body, egress.BackendClaudeP)

			ctx, cancel := c.ctx()
			defer cancel()

			res, err := f.l.Run(ctx, f.eff(egress.BackendClaudeP), summarizeReq)
			if err != nil {
				t.Fatalf("Run error = %v, want a route result", err)
			}

			if want := (api.LoopOutput{Backend: "claude_p", Source: "daemon", Route: RouteClaude, Reason: c.reason}); *res != want {
				t.Errorf("Run = %+v, want %+v", *res, want)
			}

			if exists(t, f.audit) || f.gitleaksRan(t) {
				t.Error("a claude_p failure switched to the egress checks")
			}

			if _, _, hits := f.llm.last(); hits != 0 {
				t.Errorf("a claude_p failure reached llm.url (%d requests)", hits)
			}
		})
	}
}

func TestLoopRunExternalSendsTheClearedBytes(t *testing.T) {
	f := newFixture(t, answered, egress.BackendExternal)

	res := f.runExternal(t, summarizeReq)
	sameOutput(t, res, api.LoopOutput{Backend: "external", Source: "daemon", Text: externalAnswer, Model: "real-model", Bytes: 19,
		Judge: &api.LoopJudge{Verdict: api.VerdictAccept, Follows: 0.9, Model: "judge-model"}})

	body, auth, hits := f.llm.last()
	if hits != 1 || auth != "Bearer "+loopToken {
		t.Errorf("llm.url: %d requests, authorization %q", hits, auth)
	}

	content := ""
	if msgs, _ := body["messages"].([]any); len(msgs) == 1 {
		m, _ := msgs[0].(map[string]any)
		content, _ = m["content"].(string)
	}

	if want := "Summarize\n\n--- file: a.go ---\npackage a\n\n--- end of file ---"; content != want {
		t.Errorf("sent content = %q, want %q", content, want)
	}

	if body["model"] != "m1" || body["max_tokens"] != float64(512) || body["reasoning_effort"] != "low" {
		t.Errorf("request body = %v", body)
	}

	state, qs, calls := f.judge.seen()
	if calls != 1 || state != "Instructions:\nSummarize\n\nAnswer:\n"+externalAnswer || !reflect.DeepEqual(qs, judgeQuestions) {
		t.Errorf("judge: %d calls, state %q, questions %+v", calls, state, qs)
	}

	sentLine(t, f.audit, "real-model", "accepted")

	if lines := auditLines(t, f.audit); len(lines) == 2 && (lines[0]["model"] != "m1" || lines[1]["bytes"] != float64(19)) {
		t.Errorf("audit lines = %v", lines)
	}

	raw, err := os.ReadFile(f.audit)
	if err != nil {
		t.Fatal(err)
	}

	for _, leak := range []string{"package a", externalAnswer, loopToken} {
		if strings.Contains(string(raw), leak) {
			t.Errorf("audit leaks %q: %s", leak, raw)
		}
	}

	if f.claudeRan(t) {
		t.Error("an accepted external call started claude")
	}
}

func TestLoopRunExternalBlockedByEgress(t *testing.T) {
	f := newFixture(t, answered, egress.BackendExternal)
	writeTestFile(t, filepath.Join(f.home, "notes.txt"), "draft\n", 0o600)

	cases := []struct {
		name          string
		req           Request
		check, reason string
	}{
		{"untracked file", Request{Prompt: "Summarize", Files: []string{"notes.txt"}}, "origin", "not tracked by git: notes.txt"},
		{"secret", Request{Prompt: "use AKIA_FAKE_SECRET", Files: []string{"a.go"}}, "secrets", "gitleaks found a secret in the payload"},
		{"allow marker", Request{Prompt: "use it // gitleaks:allow", Files: []string{"a.go"}}, "secrets", "the text contains the gitleaks:allow marker"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res := f.runExternal(t, c.req)
			sameOutput(t, res, api.LoopOutput{Backend: "external", Source: "daemon", Route: RouteClaude, Reason: c.reason, Check: c.check})
		})
	}

	if _, _, hits := f.llm.last(); hits != 0 {
		t.Errorf("a blocked call reached llm.url (%d requests)", hits)
	}

	if _, _, calls := f.judge.seen(); calls != 0 {
		t.Errorf("a blocked call asked the judge %d times", calls)
	}

	if f.claudeRan(t) {
		t.Error("a blocked external call fell back to claude_p")
	}

	for i, l := range auditLines(t, f.audit) {
		if l["verdict"] != "blocked" {
			t.Errorf("audit line %d = %v, want blocked", i, l)
		}
	}
}

func TestLoopRunExternalWithoutModelRoutesToClaude(t *testing.T) {
	f := newFixture(t, answered, egress.BackendExternal)
	f.l.Gate.Model = ""

	res := f.runExternal(t, summarizeReq)
	sameOutput(t, res, api.LoopOutput{Backend: "external", Source: "daemon", Route: RouteClaude, Reason: "no_model"})

	if exists(t, f.audit) || f.gitleaksRan(t) {
		t.Error("a call without a model ran the egress checks")
	}

	if _, _, hits := f.llm.last(); hits != 0 || f.claudeRan(t) {
		t.Errorf("a call without a model reached llm.url (%d) or claude", hits)
	}
}

func TestLoopRunExternalJudgeRejectFallsBackOnce(t *testing.T) {
	cases := []struct {
		name       string
		p          float64
		unfinished float64
		verdict    string
	}{
		{"reject", 0.1, 0, api.VerdictReject},
		{"uncertain", 0.9, 0.5, api.VerdictUncertain},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t, answered, egress.BackendExternal)
			f.judge.p, f.judge.unfinished = c.p, c.unfinished

			res := f.runExternal(t, summarizeReq)
			sameOutput(t, res, api.LoopOutput{Backend: "claude_p", Source: "daemon", Text: "a summary", Fallback: "judge_rejected", Model: "real-model", Bytes: 19,
				Judge: &api.LoopJudge{Verdict: c.verdict, Follows: c.p, Unfinished: c.unfinished, Model: "judge-model"}})

			if n := f.claudeRuns(t); n != 1 {
				t.Errorf("claude ran %d times, want exactly once", n)
			}

			if got := f.claudeStdin(t); got != claudePromptOfSummarize {
				t.Errorf("fallback prompt = %q, want the original request", got)
			}

			sentLine(t, f.audit, "real-model", "rejected")
		})
	}
}

func TestLoopRunExternalJudgeErrorFallsBack(t *testing.T) {
	f := newFixture(t, answered, egress.BackendExternal)
	f.judge.err = errors.New("decision model unavailable (cooling down after an error)")

	res := f.runExternal(t, summarizeReq)
	sameOutput(t, res, api.LoopOutput{Backend: "claude_p", Source: "daemon", Text: "a summary", Fallback: "judge_failed", Model: "real-model", Bytes: 19})

	if n := f.claudeRuns(t); n != 1 {
		t.Errorf("claude ran %d times, want once", n)
	}

	sentLine(t, f.audit, "real-model", "judge_failed")
}

// A block of the judge's own egress check tries no other backend. The task did go to llm.url, so the
// bytes and the sent line stay; the unjudged answer is not returned.
func TestLoopRunExternalBlockedJudgeRoutesToClaude(t *testing.T) {
	for name, req := range map[string]Request{"summarize": summarizeReq, "run_task": taskReq} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, answered, egress.BackendExternal)
			f.judge.err = fmt.Errorf("judge: %w", &egress.Blocked{Check: "secrets", Reason: "gitleaks found a secret in the payload"})

			res := f.runExternal(t, req)
			sameOutput(t, res, api.LoopOutput{Backend: "external", Source: "daemon", Route: RouteClaude, Reason: "gitleaks found a secret in the payload",
				Check: "secrets", Fallback: "judge_failed", Model: "real-model", Bytes: 19})

			if n := f.claudeRuns(t); n != 0 {
				t.Errorf("claude ran %d times, want 0", n)
			}

			sentLine(t, f.audit, "real-model", "judge_failed")
		})
	}
}

func TestLoopRunExternalLLMErrorFallsBack(t *testing.T) {
	cases := []struct {
		name  string
		setup func(f *fixture)
		hits  int32
	}{
		{"status 500", func(f *fixture) { f.llm.set(func(m *llmMock) { m.status = http.StatusInternalServerError }) }, 1},
		{"unreadable token file", func(f *fixture) { f.l.LLM.TokenFile = filepath.Join(f.home, "no-token") }, 0},
		{"invalid url", func(f *fixture) { f.l.LLM.URL = "ftp://x" }, 0},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t, answered, egress.BackendExternal)
			c.setup(f)

			res := f.runExternal(t, summarizeReq)
			sameOutput(t, res, api.LoopOutput{Backend: "claude_p", Source: "daemon", Text: "a summary", Fallback: "llm_failed", Bytes: 19})

			if _, _, hits := f.llm.last(); hits != c.hits {
				t.Errorf("llm.url got %d requests, want %d", hits, c.hits)
			}

			if _, _, calls := f.judge.seen(); calls != 0 {
				t.Errorf("the judge ran %d times without an answer", calls)
			}

			if n := f.claudeRuns(t); n != 1 {
				t.Errorf("claude ran %d times, want once", n)
			}

			sentLine(t, f.audit, "m1", "llm_failed")
		})
	}
}

func TestLoopRunExternalFallbackFailureRoutesToClaude(t *testing.T) {
	f := newFixture(t, "exit 1", egress.BackendExternal)
	f.judge.p = 0.1

	res := f.runExternal(t, summarizeReq)
	sameOutput(t, res, api.LoopOutput{Backend: "claude_p", Source: "daemon", Route: RouteClaude, Reason: "failed", Fallback: "judge_rejected", Model: "real-model", Bytes: 19,
		Judge: &api.LoopJudge{Verdict: api.VerdictReject, Follows: 0.1, Model: "judge-model"}})

	if n := f.claudeRuns(t); n != 1 {
		t.Errorf("claude ran %d times, want exactly one attempt", n)
	}
}

func TestLoopRunExternalSkipsTheFallbackAfterTheDeadline(t *testing.T) {
	f := newFixture(t, answered, egress.BackendExternal)
	f.llm.set(func(m *llmMock) { m.hang = true })

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	res, err := f.l.Run(ctx, f.eff(egress.BackendExternal), summarizeReq)
	if err != nil {
		t.Fatalf("Run error = %v, want a route result", err)
	}

	sameOutput(t, res, api.LoopOutput{Backend: "external", Source: "daemon", Route: RouteClaude, Reason: "timeout", Fallback: "llm_failed", Bytes: 19})

	if f.claudeRan(t) {
		t.Error("claude started after the deadline")
	}

	sentLine(t, f.audit, "m1", "llm_failed")
}

func TestLoopRunExternalOversizeAnswerIsAJudgeFailure(t *testing.T) {
	prefix := len("Instructions:\nSummarize\n\nAnswer:\n")

	cases := []struct {
		name     string
		extra    int
		fallback string
		calls    int
	}{
		{"at the bound", 0, "", 1},
		{"one byte over", 1, "judge_failed", 0},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t, answered, egress.BackendExternal)
			f.llm.set(func(m *llmMock) { m.content = strings.Repeat("x", api.MaxRankState-prefix+c.extra) })

			res := f.runExternal(t, summarizeReq)
			if res.Fallback != c.fallback {
				t.Errorf("fallback = %q, want %q", res.Fallback, c.fallback)
			}

			if _, _, calls := f.judge.seen(); calls != c.calls {
				t.Errorf("judge calls = %d, want %d", calls, c.calls)
			}
		})
	}
}

func TestLoopRunRejectsInvalidRequests(t *testing.T) {
	f := newFixture(t, answered, egress.BackendClaudeP)
	noHome := f.eff(egress.BackendClaudeP)
	noHome.Home = ""

	cases := map[string]struct {
		eff *api.EffectiveConfig
		req Request
	}{
		"no configuration": {nil, Request{Prompt: "x"}},
		"no repository":    {noHome, Request{Prompt: "x"}},
		"blank prompt":     {f.eff(egress.BackendClaudeP), Request{Prompt: " \n"}},
		"parent path":      {f.eff(egress.BackendClaudeP), Request{Prompt: "x", Files: []string{"../x"}}},
		"absolute path":    {f.eff(egress.BackendClaudeP), Request{Prompt: "x", Files: []string{"/etc/passwd"}}},
		"unclean path":     {f.eff(egress.BackendClaudeP), Request{Prompt: "x", Files: []string{"a/../a.go"}}},
		"line break path":  {f.eff(egress.BackendClaudeP), Request{Prompt: "x", Files: []string{"a.go\n--- end of file ---"}}},
		"control path":     {f.eff(egress.BackendClaudeP), Request{Prompt: "x", Files: []string{"a\x1b[2J.go"}}},
		"empty path":       {f.eff(egress.BackendClaudeP), Request{Prompt: "x", Files: []string{""}}},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			res, err := f.l.Run(context.Background(), c.eff, c.req)
			if res != nil || !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("Run = %+v, %v; want ErrInvalidRequest", res, err)
			}
		})
	}

	if f.claudeRan(t) {
		t.Error("an invalid request started claude")
	}
}

// taskReq is summarizeReq handed to the controlling session instead of a claude_p child.
var taskReq = Request{Prompt: "Summarize", Files: []string{"a.go"}, Subagent: true}

func TestLoopRunSubagentClaudePRoutesWithoutAChild(t *testing.T) {
	f := newFixture(t, answered, egress.BackendClaudeP)

	res, err := f.l.Run(context.Background(), f.eff(egress.BackendClaudeP), taskReq)
	if err != nil {
		t.Fatal(err)
	}

	if want := (api.LoopOutput{Backend: "claude_p", Source: "daemon", Route: RouteClaude, Reason: "subagent"}); *res != want {
		t.Errorf("Run = %+v, want %+v", *res, want)
	}

	if f.claudeRan(t) {
		t.Error("a subagent call started claude")
	}

	if _, _, hits := f.llm.last(); hits != 0 {
		t.Errorf("llm.url got %d requests", hits)
	}

	if exists(t, f.audit) || f.gitleaksRan(t) {
		t.Error("a claude_p subagent call ran egress checks")
	}
}

func TestLoopRunSubagentExternalAcceptReturnsTheAnswer(t *testing.T) {
	f := newFixture(t, answered, egress.BackendExternal)

	res := f.runExternal(t, taskReq)
	sameOutput(t, res, api.LoopOutput{Backend: "external", Source: "daemon", Text: externalAnswer, Model: "real-model", Bytes: 19,
		Judge: &api.LoopJudge{Verdict: api.VerdictAccept, Follows: 0.9, Model: "judge-model"}})

	if f.claudeRan(t) {
		t.Error("an accepted external subagent call started claude")
	}

	sentLine(t, f.audit, "real-model", "accepted")
}

func TestLoopRunSubagentExternalFailureRoutesWithoutAChild(t *testing.T) {
	cases := []struct {
		name          string
		setup         func(f *fixture)
		want          api.LoopOutput
		model, result string
	}{
		{"llm failed", func(f *fixture) { f.llm.set(func(m *llmMock) { m.status = http.StatusInternalServerError }) },
			api.LoopOutput{Backend: "external", Source: "daemon", Route: RouteClaude, Reason: "subagent", Fallback: "llm_failed", Bytes: 19},
			"m1", "llm_failed"},
		{"judge rejected", func(f *fixture) { f.judge.p = 0.1 },
			api.LoopOutput{Backend: "external", Source: "daemon", Route: RouteClaude, Reason: "subagent", Fallback: "judge_rejected", Model: "real-model", Bytes: 19,
				Judge: &api.LoopJudge{Verdict: api.VerdictReject, Follows: 0.1, Model: "judge-model"}},
			"real-model", "rejected"},
		{"judge uncertain", func(f *fixture) { f.judge.unfinished = 0.5 },
			api.LoopOutput{Backend: "external", Source: "daemon", Route: RouteClaude, Reason: "subagent", Fallback: "judge_rejected", Model: "real-model", Bytes: 19,
				Judge: &api.LoopJudge{Verdict: api.VerdictUncertain, Follows: 0.9, Unfinished: 0.5, Model: "judge-model"}},
			"real-model", "rejected"},
		{"judge failed", func(f *fixture) { f.judge.err = errors.New("decision model unavailable") },
			api.LoopOutput{Backend: "external", Source: "daemon", Route: RouteClaude, Reason: "subagent", Fallback: "judge_failed", Model: "real-model", Bytes: 19},
			"real-model", "judge_failed"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t, answered, egress.BackendExternal)
			c.setup(f)

			res := f.runExternal(t, taskReq)
			sameOutput(t, res, c.want)

			if n := f.claudeRuns(t); n != 0 {
				t.Errorf("claude ran %d times, want 0", n)
			}

			sentLine(t, f.audit, c.model, c.result)
		})
	}
}

func TestLoopRunSubagentAfterTheDeadlineKeepsTheTimeoutReason(t *testing.T) {
	f := newFixture(t, answered, egress.BackendExternal)
	f.llm.set(func(m *llmMock) { m.hang = true })

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	res, err := f.l.Run(ctx, f.eff(egress.BackendExternal), taskReq)
	if err != nil {
		t.Fatalf("Run error = %v, want a route result", err)
	}

	sameOutput(t, res, api.LoopOutput{Backend: "external", Source: "daemon", Route: RouteClaude, Reason: "timeout", Fallback: "llm_failed", Bytes: 19})

	if f.claudeRan(t) {
		t.Error("claude started after the deadline")
	}

	sentLine(t, f.audit, "m1", "llm_failed")
}

func TestLoopRunSubagentStillRejectsInvalidPaths(t *testing.T) {
	f := newFixture(t, answered, egress.BackendClaudeP)

	res, err := f.l.Run(context.Background(), f.eff(egress.BackendClaudeP), Request{Prompt: "x", Files: []string{"../x"}, Subagent: true})
	if res != nil || !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("Run = %+v, %v; want ErrInvalidRequest", res, err)
	}

	if f.claudeRan(t) {
		t.Error("an invalid subagent request started claude")
	}
}

// payloadLimit is the 1 MiB limit of prompt plus named files.
const payloadLimit = 1 << 20

// putPayloadFiles adds big.txt (payloadLimit bytes), fit.txt (one byte less) and link.go, a symlink
// to a.go.
func putPayloadFiles(t *testing.T, home string) {
	t.Helper()

	writeTestFile(t, filepath.Join(home, "big.txt"), strings.Repeat("x", payloadLimit), 0o600)
	writeTestFile(t, filepath.Join(home, "fit.txt"), strings.Repeat("x", payloadLimit-1), 0o600)

	if err := os.Symlink("a.go", filepath.Join(home, "link.go")); err != nil {
		t.Fatal(err)
	}
}

// untouched fails when a child started, anything was sent or an egress check ran.
func (f *fixture) untouched(t *testing.T) {
	t.Helper()

	if f.claudeRan(t) {
		t.Error("claude started")
	}

	if _, _, hits := f.llm.last(); hits != 0 {
		t.Errorf("llm.url got %d requests", hits)
	}

	if _, _, calls := f.judge.seen(); calls != 0 {
		t.Errorf("the judge was asked %d times", calls)
	}

	if f.gitleaksRan(t) || exists(t, f.audit) {
		t.Error("an egress check ran")
	}
}

// Both backends refuse an oversized or unreadable request before anything runs or is sent.
func TestLoopRunRefusesAPayloadOverTheLimit(t *testing.T) {
	const tooLarge = "prompt and files hold 1048577 bytes, at most 1048576 are allowed"

	cases := []struct {
		name string
		req  Request
		want string
	}{
		{"prompt alone", Request{Prompt: strings.Repeat("p", payloadLimit+1)}, tooLarge},
		{"prompt plus file", Request{Prompt: "x", Files: []string{"big.txt"}}, tooLarge},
		{"missing file", Request{Prompt: "x", Files: []string{"gone.go"}}, "cannot read gone.go as a regular file inside the repository"},
		{"symlinked file", Request{Prompt: "x", Files: []string{"link.go"}}, "cannot read link.go as a regular file inside the repository"},
	}

	for _, backend := range []string{egress.BackendClaudeP, egress.BackendExternal} {
		for _, c := range cases {
			t.Run(backend+"/"+c.name, func(t *testing.T) {
				f := newFixture(t, answered, backend)
				putPayloadFiles(t, f.home)

				res, err := f.l.Run(context.Background(), f.eff(backend), c.req)
				if res != nil || !errors.Is(err, ErrInvalidRequest) {
					t.Fatalf("Run = %+v, %v; want ErrInvalidRequest", res, err)
				}

				if want := "loop: invalid request: " + c.want; err.Error() != want {
					t.Errorf("error = %q, want %q", err, want)
				}

				f.untouched(t)
			})
		}
	}
}

func TestLoopRunClaudePStartsTheChildForAnExactPayload(t *testing.T) {
	f := newFixture(t, answered, egress.BackendClaudeP)
	putPayloadFiles(t, f.home)

	res, err := f.l.Run(context.Background(), f.eff(egress.BackendClaudeP), Request{Prompt: "x", Files: []string{"fit.txt"}})
	if err != nil {
		t.Fatal(err)
	}

	if res.Text != "a summary" || f.claudeRuns(t) != 1 {
		t.Errorf("Run = %+v, claude ran %d times; want one answer", *res, f.claudeRuns(t))
	}
}

// The size check comes before the no_model route.
func TestLoopRunExternalWithoutModelStillChecksThePayload(t *testing.T) {
	f := newFixture(t, answered, egress.BackendExternal)
	f.l.Gate.Model = ""

	res, err := f.l.Run(context.Background(), f.eff(egress.BackendExternal), Request{Prompt: "x", Files: []string{"gone.go"}})
	if res != nil || !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("Run = %+v, %v; want ErrInvalidRequest", res, err)
	}

	f.untouched(t)
}

// run_task on claude_p starts no child and sends nothing, so it has no limit; on external it has.
func TestLoopRunSubagentPayloadLimit(t *testing.T) {
	for name, req := range map[string]Request{
		"oversized": {Prompt: "x", Files: []string{"big.txt"}, Subagent: true},
		"missing":   {Prompt: "x", Files: []string{"gone.go"}, Subagent: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, answered, egress.BackendClaudeP)
			putPayloadFiles(t, f.home)

			res, err := f.l.Run(context.Background(), f.eff(egress.BackendClaudeP), req)
			if err != nil {
				t.Fatal(err)
			}

			if want := (api.LoopOutput{Backend: "claude_p", Source: "daemon", Route: RouteClaude, Reason: "subagent"}); *res != want {
				t.Errorf("claude_p: Run = %+v, want %+v", *res, want)
			}

			f.untouched(t)

			ext := newFixture(t, answered, egress.BackendExternal)
			putPayloadFiles(t, ext.home)

			res, err = ext.l.Run(context.Background(), ext.eff(egress.BackendExternal), req)
			if res != nil || !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("external: Run = %+v, %v; want ErrInvalidRequest", res, err)
			}

			ext.untouched(t)
		})
	}
}

// judgeRoom is the longest state of the judge without its fixed framing: a prompt of this many bytes
// leaves no room for an answer.
const judgeRoom = api.MaxRankState - len("Instructions:\n\n\nAnswer:\n")

// clearedOnly asserts one allowed audit line: the call passed the gate and nothing was sent.
func clearedOnly(t *testing.T, path string) {
	t.Helper()

	if lines := auditLines(t, path); len(lines) != 1 || lines[0]["verdict"] != "allowed" {
		t.Errorf("audit lines = %v, want one allowed line and no sent line", lines)
	}
}

// Instructions too long for the judge never switch the backend of a call the egress gate blocks.
func TestLoopRunExternalBlockedWithoutRoomForAnAnswerTriesNoOtherBackend(t *testing.T) {
	long := strings.Repeat("p", judgeRoom)

	cases := []struct {
		name          string
		req           Request
		check, reason string
	}{
		{"untracked file", Request{Prompt: long, Files: []string{"notes.txt"}}, "origin", "not tracked by git: notes.txt"},
		{"secret", Request{Prompt: long + " AKIA_FAKE_SECRET", Files: []string{"a.go"}}, "secrets", "gitleaks found a secret in the payload"},
		{"subagent", Request{Prompt: long + " AKIA_FAKE_SECRET", Subagent: true}, "secrets", "gitleaks found a secret in the payload"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t, answered, egress.BackendExternal)
			writeTestFile(t, filepath.Join(f.home, "notes.txt"), "draft\n", 0o600)

			res := f.runExternal(t, c.req)
			sameOutput(t, res, api.LoopOutput{Backend: "external", Source: "daemon", Route: RouteClaude, Reason: c.reason, Check: c.check})

			if _, _, hits := f.llm.last(); hits != 0 || f.claudeRan(t) {
				t.Errorf("a blocked call reached llm.url (%d) or claude", hits)
			}

			if lines := auditLines(t, f.audit); len(lines) != 1 || lines[0]["verdict"] != "blocked" || lines[0]["check"] != c.check {
				t.Errorf("audit lines = %v, want one blocked line of %s", lines, c.check)
			}
		})
	}
}

// The judge could only fail, so a cleared call is not sent and claude_p runs once.
func TestLoopRunExternalWithoutRoomForAnAnswerSendsNothing(t *testing.T) {
	cases := []struct {
		name, body string
		want       api.LoopOutput
	}{
		{"claude answers", answered, api.LoopOutput{Backend: "claude_p", Source: "daemon", Text: "a summary", Fallback: "instructions_too_long"}},
		{"claude fails", "exit 1", api.LoopOutput{Backend: "claude_p", Source: "daemon", Route: RouteClaude, Reason: "failed", Fallback: "instructions_too_long"}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t, c.body, egress.BackendExternal)

			res := f.runExternal(t, Request{Prompt: strings.Repeat("p", judgeRoom), Files: []string{"a.go"}})
			sameOutput(t, res, c.want)

			if _, _, hits := f.llm.last(); hits != 0 {
				t.Errorf("llm.url got %d requests, want none", hits)
			}

			if _, _, calls := f.judge.seen(); calls != 0 {
				t.Errorf("the judge was asked %d times, want never", calls)
			}

			clearedOnly(t, f.audit)

			if n := f.claudeRuns(t); n != 1 {
				t.Errorf("claude ran %d times, want exactly once", n)
			}
		})
	}
}

func TestLoopRunExternalWithRoomForOneByteIsSentAndJudged(t *testing.T) {
	f := newFixture(t, answered, egress.BackendExternal)
	f.llm.set(func(m *llmMock) { m.content = "x" })

	res := f.runExternal(t, Request{Prompt: strings.Repeat("p", judgeRoom-1)})
	sameOutput(t, res, api.LoopOutput{Backend: "external", Source: "daemon", Text: "x", Model: "real-model", Bytes: judgeRoom - 1,
		Judge: &api.LoopJudge{Verdict: api.VerdictAccept, Follows: 0.9, Model: "judge-model"}})

	if _, _, hits := f.llm.last(); hits != 1 {
		t.Errorf("llm.url got %d requests, want 1", hits)
	}

	if state, _, calls := f.judge.seen(); calls != 1 || len(state) != api.MaxRankState {
		t.Errorf("judge: %d calls, state of %d bytes; want one call with %d bytes", calls, len(state), api.MaxRankState)
	}

	if f.claudeRan(t) {
		t.Error("an accepted external call started claude")
	}
}

func TestLoopRunSubagentWithoutRoomForAnAnswerRoutesWithoutAChild(t *testing.T) {
	f := newFixture(t, answered, egress.BackendExternal)

	res := f.runExternal(t, Request{Prompt: strings.Repeat("p", judgeRoom), Subagent: true})
	sameOutput(t, res, api.LoopOutput{Backend: "external", Source: "daemon", Route: RouteClaude, Reason: "subagent", Fallback: "instructions_too_long"})

	if _, _, hits := f.llm.last(); hits != 0 || f.claudeRan(t) {
		t.Errorf("a subagent call that is never sent reached llm.url (%d) or claude", hits)
	}

	clearedOnly(t, f.audit)
}

// A canceled call cannot clear the gate: it ends as blocked, whatever the length of the instructions.
func TestLoopRunCanceledWithoutRoomForAnAnswerRoutesToClaude(t *testing.T) {
	f := newFixture(t, answered, egress.BackendExternal)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	res, err := f.l.Run(ctx, f.eff(egress.BackendExternal), Request{Prompt: strings.Repeat("p", judgeRoom)})
	if err != nil {
		t.Fatalf("Run error = %v, want a route result", err)
	}

	if res.Route != RouteClaude || res.Check == "" || res.Fallback != "" {
		t.Errorf("Run = %+v, want a blocked route to claude", *res)
	}

	if _, _, hits := f.llm.last(); hits != 0 || f.claudeRan(t) {
		t.Errorf("a canceled call reached llm.url (%d) or claude", hits)
	}
}

// The route backend hands every call back: no child, nothing read or sent, no size or file check.
func TestLoopRunRouteHandsBack(t *testing.T) {
	for name, req := range map[string]Request{
		"summarize":        summarizeReq,
		"run_task":         taskReq,
		"missing file":     {Prompt: "x", Files: []string{"gone.go"}},
		"oversized file":   {Prompt: "x", Files: []string{"big.txt"}},
		"oversized prompt": {Prompt: strings.Repeat("p", payloadLimit+1)},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, answered, egress.BackendRoute)
			putPayloadFiles(t, f.home)

			res, err := f.l.Run(context.Background(), f.eff(egress.BackendRoute), req)
			if err != nil {
				t.Fatalf("Run error = %v, want a route result", err)
			}

			if want := (api.LoopOutput{Backend: "route", Source: "daemon", Route: RouteClaude, Reason: "policy"}); *res != want {
				t.Errorf("Run = %+v, want %+v", *res, want)
			}

			f.untouched(t)
		})
	}
}

func TestLoopRunRouteStillRejectsInvalidPaths(t *testing.T) {
	f := newFixture(t, answered, egress.BackendRoute)

	res, err := f.l.Run(context.Background(), f.eff(egress.BackendRoute), Request{Prompt: "x", Files: []string{"../x"}})
	if res != nil || !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("Run = %+v, %v; want ErrInvalidRequest", res, err)
	}

	f.untouched(t)
}

func TestLoopRunKeepsTheChildAwayFromSecretFiles(t *testing.T) {
	argv := filepath.Join(t.TempDir(), "argv")
	f := newFixture(t, "printf '%s\\n' \"$@\" > "+shQuote(argv)+"\n"+answered, egress.BackendClaudeP)

	res, err := f.l.Run(context.Background(), f.classified(egress.BackendClaudeP, []string{"docs"}, []string{"secrets", "**/*.pem"}), summarizeReq)
	if err != nil || res.Text != "a summary" {
		t.Fatalf("Run = %+v, %v", res, err)
	}

	raw, err := os.ReadFile(argv)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.HasSuffix(string(raw), "\n--disallowedTools\nRead(./secrets)\nRead(./**/*.pem)\n") || strings.Contains(string(raw), "docs") {
		t.Errorf("argv = %s", raw)
	}
}

func TestLoopRunRefusesSecretFiles(t *testing.T) {
	for _, backend := range []string{egress.BackendClaudeP, egress.BackendExternal, egress.BackendRoute} {
		for _, subagent := range []bool{false, true} {
			f := newFixture(t, answered, backend)

			if err := os.Mkdir(filepath.Join(f.home, "secrets"), 0o700); err != nil {
				t.Fatal(err)
			}

			writeTestFile(t, filepath.Join(f.home, "secrets", "b.txt"), "x\n", 0o600)

			if err := os.Symlink("secrets/b.txt", filepath.Join(f.home, "link.txt")); err != nil {
				t.Fatal(err)
			}

			for _, name := range []string{"secrets/b.txt", "link.txt"} {
				res, err := f.l.Run(context.Background(), f.classified(backend, nil, []string{"secrets"}), Request{Prompt: "x", Files: []string{"a.go", name}, Subagent: subagent})

				want := "loop: invalid request: " + name + " is C3 (data_classes.c3 pattern secrets)"
				if res != nil || !errors.Is(err, ErrInvalidRequest) || err.Error() != want {
					t.Errorf("%s, subagent %v: Run = %+v, %v; want %q", backend, subagent, res, err, want)
				}
			}

			f.untouched(t)
		}
	}
}

func TestLoopRunHandsConfidentialFilesBackWithExternal(t *testing.T) {
	f := newFixture(t, answered, egress.BackendExternal)

	res, err := f.l.Run(context.Background(), f.classified(egress.BackendExternal, []string{"*.go"}, nil), summarizeReq)
	if err != nil {
		t.Fatal(err)
	}

	sameOutput(t, res, api.LoopOutput{Backend: "external", Source: "daemon", Route: RouteClaude, Reason: "a.go is C2 (data_classes.c2 pattern *.go)", Check: "class"})

	if _, _, hits := f.llm.last(); hits != 0 || f.claudeRan(t) {
		t.Errorf("%d requests to llm.url, claude ran: %v", hits, f.claudeRan(t))
	}

	if lines := auditLines(t, f.audit); len(lines) != 1 || lines[0]["verdict"] != "blocked" || lines[0]["check"] != "class" {
		t.Errorf("audit = %v, want one line blocked by class", lines)
	}
}

func TestLoopRunGivesConfidentialFilesToClaude(t *testing.T) {
	f := newFixture(t, answered, egress.BackendClaudeP)

	if res, err := f.l.Run(context.Background(), f.classified(egress.BackendClaudeP, []string{"*.go"}, nil), summarizeReq); err != nil || res.Text != "a summary" {
		t.Errorf("Run = %+v, %v; want the answer of claude", res, err)
	}
}
