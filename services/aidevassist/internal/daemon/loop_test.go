package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/egress"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/loop"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/trust"
)

const loopProjectFile = "[loop]\nbackend = \"external\"\n"

// externalAnswer is the answer of the llm.url stand-in.
const externalAnswer = "an external draft"

// loopEnv is a daemon (not serving) whose [llm] endpoint answers (or fails with 500 while llmFail
// is set), counts requests and keeps the last body, whose decision endpoint is typedD1 (accepts
// with 0.9), and whose claude and gitleaks are stand-ins, plus a repository (a.ts tracked) whose
// project file asks for external. llmHook may hold a func(*http.Request) that the [llm] stand-in
// runs once it has read the request.
type loopEnv struct {
	d         *Daemon
	repo      string
	claudeLog string
	claudeIn  string
	audit     string
	trustPath string
	hits      *atomic.Int32
	decisions *atomic.Int32
	llmFail   *atomic.Bool
	llmBody   *atomic.Value
	llmHook   *atomic.Value
}

// shQuote single-quotes s for a POSIX shell script.
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func writeExec(t *testing.T, path, script string) {
	t.Helper()

	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

// scriptedClaude writes script as a claude stand-in and returns its path and the path of its log:
// every LOG in the script stands for that path.
func scriptedClaude(t *testing.T, script string) (bin, log string) {
	t.Helper()

	dir := t.TempDir()
	bin, log = filepath.Join(dir, "claude"), filepath.Join(dir, "log")
	writeExec(t, bin, strings.ReplaceAll(script, "LOG", log))

	return bin, log
}

// newLoopEnv builds the environment; with audit false the daemon has no egress audit.
func newLoopEnv(t *testing.T, audit bool) *loopEnv {
	t.Helper()

	dir := t.TempDir()
	e := &loopEnv{repo: repoWithCommit(t), claudeLog: filepath.Join(dir, "claude.log"), claudeIn: filepath.Join(dir, "claude.in"),
		trustPath: filepath.Join(dir, "trust.json"), hits: &atomic.Int32{}, llmFail: &atomic.Bool{}, llmBody: &atomic.Value{}, llmHook: &atomic.Value{}}

	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.hits.Add(1)

		body, _ := io.ReadAll(r.Body)
		e.llmBody.Store(string(body))

		if hook, ok := e.llmHook.Load().(func(*http.Request)); ok {
			hook(r)
		}

		if e.llmFail.Load() {
			w.WriteHeader(http.StatusInternalServerError)

			return
		}

		_, _ = w.Write([]byte(`{"model":"real-model","choices":[{"message":{"role":"assistant","content":"` + externalAnswer + `"}}]}`))
	}))
	t.Cleanup(llm.Close)

	var decideURL string

	decideURL, e.decisions = typedD1(t)

	claude := filepath.Join(dir, "claude")
	writeExec(t, claude, "#!/bin/sh\necho ran >> "+shQuote(e.claudeLog)+"\ncat > "+shQuote(e.claudeIn)+"\necho '{\"type\":\"result\",\"is_error\":false,\"result\":\"a summary\"}'\n")

	gitleaksIn := filepath.Join(dir, "gitleaks.in")
	gitleaks := filepath.Join(dir, "gitleaks")
	writeExec(t, gitleaks, "#!/bin/sh\ncat > "+shQuote(gitleaksIn)+"\ngrep -q AKIA_FAKE_SECRET "+shQuote(gitleaksIn)+" && exit 3\nexit 0\n")

	configPath := filepath.Join(dir, "config.toml")
	writeFile(t, configPath, fmt.Sprintf("[llm]\nurl = %q\nmodels = [\"m1\"]\n\n[decide]\nurl = %q\n\n[explore.bin]\nclaude = %q\ngitleaks = %q\ngit = \"git\"\ncbm = \"/nonexistent/cbm\"\nnpx = \"/nonexistent/npx\"\n\n[loop.claude_p]\nmax_children = 1\n",
		llm.URL, decideURL, claude, gitleaks))

	opts := Options{ConfigPath: configPath, TrustPath: e.trustPath}
	if audit {
		e.audit = filepath.Join(dir, "state", "egress.jsonl")
		opts.AuditPath = e.audit
	}

	d, err := New(opts)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	t.Cleanup(d.pool.Close)
	e.d = d

	writeFile(t, filepath.Join(e.repo, ".aidevassist.toml"), loopProjectFile)

	return e
}

// grant approves the project file in the trust store and returns its hash.
func (e *loopEnv) grant(t *testing.T) string {
	t.Helper()

	sum := sha256.Sum256([]byte(loopProjectFile))
	sha := hex.EncodeToString(sum[:])

	if err := trust.Open(e.trustPath).Grant(filepath.Join(e.repo, ".git"), trust.Entry{SHA256: sha, Time: time.Now(), Keys: []string{"loop.backend"}}); err != nil {
		t.Fatal(err)
	}

	return sha
}

func (e *loopEnv) run(t *testing.T, tool string, scope api.Scope, req loop.Request) (*api.LoopOutput, error) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	return e.d.runLoop(ctx, tool, scope, req)
}

// post sends body (a value or raw bytes) to POST path through the daemon's handler.
func (e *loopEnv) post(t *testing.T, path string, body any) (int, []byte) {
	t.Helper()

	rec := httptest.NewRecorder()
	e.d.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, bytes.NewReader(bodyBytes(t, body))))

	return rec.Code, rec.Body.Bytes()
}

func loopBody(project, instructions string, files ...string) api.DelegateRequest[api.LoopInput] {
	return delegateReq(project, api.LoopInput{Instructions: instructions, Files: files})
}

func decodeOut(t *testing.T, raw []byte) *api.LoopOutput {
	t.Helper()

	var out api.LoopOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("answer %s: %v", raw, err)
	}

	return &out
}

func decodeErr(t *testing.T, raw []byte) api.Error {
	t.Helper()

	var body api.ErrorBody
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("answer %s: %v", raw, err)
	}

	return body.Error
}

func (e *loopEnv) outDir() string { return filepath.Join(e.repo, ".git", "aidevassist", "out") }

// readOut checks the out file of tool at path (place, name, modes) and returns its content.
func (e *loopEnv) readOut(t *testing.T, tool, path string) string {
	t.Helper()

	if filepath.Dir(path) != e.outDir() {
		t.Fatalf("out file %s is not in %s", path, e.outDir())
	}

	if !regexp.MustCompile(`^` + tool + `-\d{8}T\d{6}Z-[0-9a-f]{8}\.md$`).MatchString(filepath.Base(path)) {
		t.Errorf("out file name %s", filepath.Base(path))
	}

	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Errorf("out file mode = %v (%v), want a regular 0600 file", info, err)
	}

	dir, err := os.Stat(e.outDir())
	if err != nil || dir.Mode().Perm() != 0o700 {
		t.Errorf("out directory mode = %v (%v), want 0700", dir, err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	return string(raw)
}

func (e *loopEnv) claudeRan() bool {
	_, err := os.Stat(e.claudeLog)

	return err == nil
}

func (e *loopEnv) claudePrompt(t *testing.T) string {
	t.Helper()

	raw, err := os.ReadFile(e.claudeIn)
	if err != nil {
		t.Fatal(err)
	}

	return string(raw)
}

func (e *loopEnv) noOutDir(t *testing.T) {
	t.Helper()

	if _, err := os.Stat(e.outDir()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s: %v, want no out directory", e.outDir(), err)
	}
}

func TestLoopTimeoutIsFiveMinutes(t *testing.T) {
	if loopTimeout != 5*time.Minute {
		t.Errorf("loopTimeout = %v", loopTimeout)
	}
}

func TestRunLoopUntrustedProjectFileStaysOnClaudeP(t *testing.T) {
	e := newLoopEnv(t, true)

	res, err := e.run(t, "summarize", api.Scope{ProjectDir: e.repo}, loop.Request{Prompt: "Summarize", Files: []string{"a.ts"}})
	if err != nil {
		t.Fatal(err)
	}

	if res.Backend != egress.BackendClaudeP || res.Source != api.SourceProjectUntrusted || res.Path == "" || res.Text != "" || res.Route != "" {
		t.Fatalf("runLoop = %+v, want claude_p from project-untrusted with an out file", res)
	}

	if got := e.readOut(t, "summarize", res.Path); got != "a summary" {
		t.Errorf("out file = %q", got)
	}

	if !e.claudeRan() {
		t.Error("claude did not run")
	}

	if _, err := os.Stat(e.audit); err == nil {
		t.Error("a claude_p call wrote an audit line")
	}

	if n := e.hits.Load(); n != 0 {
		t.Errorf("[llm] got %d requests, want 0", n)
	}
}

func TestRunLoopTrustedProjectFileRunsTheEgressChecks(t *testing.T) {
	e := newLoopEnv(t, true)
	sha := e.grant(t)

	res, err := e.run(t, "summarize", api.Scope{ProjectDir: e.repo}, loop.Request{Prompt: "Summarize", Files: []string{"a.ts"}})
	if err != nil {
		t.Fatal(err)
	}

	if res.Backend != egress.BackendExternal || res.Source != api.SourceProject || res.Path == "" || res.Text != "" || res.Model != "real-model" ||
		res.Route != "" || res.Fallback != "" || res.Bytes != len("Summarize")+len("export const a = 1;\n") || res.Judge == nil || res.Judge.Verdict != api.VerdictAccept {
		t.Fatalf("runLoop = %+v, want the judged external answer in an out file", res)
	}

	if got := e.readOut(t, "summarize", res.Path); got != externalAnswer {
		t.Errorf("out file = %q", got)
	}

	raw, err := os.ReadFile(e.audit)
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{`"verdict":"allowed"`, `"verdict":"sent"`, `"result":"accepted"`, `"model":"real-model"`, `"source":"project"`, `"trustSha256":"` + sha + `"`, `"repo":"` + e.repo + `"`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("audit lacks %s:\n%s", want, raw)
		}
	}

	if strings.Contains(string(raw), externalAnswer) || strings.Contains(string(raw), "export const") {
		t.Errorf("audit leaks payload or answer:\n%s", raw)
	}

	if e.claudeRan() {
		t.Error("claude ran for an accepted external call")
	}

	if n := e.hits.Load(); n != 1 {
		t.Errorf("[llm] got %d requests, want 1", n)
	}

	if n := e.decisions.Load(); n != 1 {
		t.Errorf("decide.url got %d requests, want 1 (the judge)", n)
	}
}

func TestRunLoopTrustedBlocksSecretsAndUntrackedFiles(t *testing.T) {
	e := newLoopEnv(t, true)
	e.grant(t)
	writeFile(t, filepath.Join(e.repo, "notes.txt"), "draft\n")

	for name, c := range map[string]struct {
		req   loop.Request
		check string
	}{
		"secret":    {loop.Request{Prompt: "use AKIA_FAKE_SECRET", Files: []string{"a.ts"}}, "secrets"},
		"untracked": {loop.Request{Prompt: "Summarize", Files: []string{"notes.txt"}}, "origin"},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := e.run(t, "summarize", api.Scope{ProjectDir: e.repo}, c.req)
			if err != nil || res.Backend != egress.BackendExternal || res.Route != loop.RouteClaude || res.Check != c.check || res.Text != "" || res.Path != "" {
				t.Fatalf("runLoop = %+v, %v; want a route to claude blocked by %s", res, err, c.check)
			}
		})
	}

	raw, err := os.ReadFile(e.audit)
	if err != nil || strings.Contains(string(raw), "AKIA_FAKE_SECRET") {
		t.Errorf("audit = %q (%v)", raw, err)
	}

	if n := e.hits.Load(); n != 0 {
		t.Errorf("[llm] got %d requests, want 0", n)
	}

	if e.claudeRan() {
		t.Error("a blocked call fell back to claude")
	}

	e.noOutDir(t)
}

func TestRunLoopRefusesRecursionBeforeAnyChild(t *testing.T) {
	e := newLoopEnv(t, true)

	for name, c := range map[string]struct {
		scope  api.Scope
		status int
	}{
		"decision child":                 {api.Scope{ProjectDir: e.repo, DecideChild: true}, http.StatusForbidden},
		"nested agent":                   {api.Scope{ProjectDir: e.repo, Depth: 1}, http.StatusForbidden},
		"nested agent, relative project": {api.Scope{ProjectDir: "repo", Depth: 2}, http.StatusForbidden},
		"relative project":               {api.Scope{ProjectDir: "repo"}, http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := e.run(t, "draft", c.scope, loop.Request{Prompt: "Summarize"})

			var rerr *requestError
			if res != nil || !errors.As(err, &rerr) || rerr.status != c.status {
				t.Fatalf("runLoop = %+v, %v; want status %d", res, err, c.status)
			}
		})
	}

	if e.claudeRan() {
		t.Error("claude started for a refused request")
	}
}

func TestRunLoopOutsideARepository(t *testing.T) {
	e := newLoopEnv(t, true)

	if _, err := e.run(t, "summarize", api.Scope{ProjectDir: t.TempDir()}, loop.Request{Prompt: "x"}); !errors.Is(err, projcfg.ErrNotRepo) {
		t.Errorf("err = %v, want ErrNotRepo", err)
	}
}

func TestRunLoopWithoutAuditBlocks(t *testing.T) {
	e := newLoopEnv(t, false)
	e.grant(t)

	res, err := e.run(t, "summarize", api.Scope{ProjectDir: e.repo}, loop.Request{Prompt: "Summarize", Files: []string{"a.ts"}})
	if err != nil || res.Route != loop.RouteClaude || res.Check != "audit" {
		t.Fatalf("runLoop = %+v, %v; want a route to claude blocked by audit", res, err)
	}

	if n := e.hits.Load(); n != 0 {
		t.Errorf("[llm] got %d requests, want 0", n)
	}
}

func TestServeSummarizeReturnsOnlyThePath(t *testing.T) {
	e := newLoopEnv(t, true)

	code, raw := e.post(t, "/v1/delegate/summarize", loopBody(e.repo, "the error handling", "a.ts"))
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, raw)
	}

	out := decodeOut(t, raw)
	if out.Backend != egress.BackendClaudeP || out.Source != api.SourceProjectUntrusted || out.Path == "" || out.Text != "" || out.Route != "" {
		t.Fatalf("answer = %+v", out)
	}

	if strings.Contains(string(raw), `"text"`) {
		t.Errorf("answer carries text: %s", raw)
	}

	if got := e.readOut(t, "summarize", out.Path); got != "a summary" {
		t.Errorf("out file = %q", got)
	}

	if got := e.claudePrompt(t); !strings.HasPrefix(got, summarizeLead+"the error handling") {
		t.Errorf("prompt = %q, want the summarize lead and the instructions", got)
	}

	if n := e.hits.Load(); n != 0 {
		t.Errorf("an untrusted project reached [llm] (%d requests)", n)
	}
}

func TestServeDraftUsesItsLead(t *testing.T) {
	e := newLoopEnv(t, true)

	code, raw := e.post(t, "/v1/delegate/draft", loopBody(e.repo, "a release note"))
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, raw)
	}

	if got := e.readOut(t, "draft", decodeOut(t, raw).Path); got != "a summary" {
		t.Errorf("out file = %q", got)
	}

	if got := e.claudePrompt(t); got != draftLead+"a release note" {
		t.Errorf("prompt = %q", got)
	}
}

func TestServeLoopKeepsTheTextWhenTheOutFileFails(t *testing.T) {
	e := newLoopEnv(t, true)

	if err := os.MkdirAll(filepath.Dir(e.outDir()), 0o700); err != nil {
		t.Fatal(err)
	}

	writeFile(t, e.outDir(), "not a directory\n")

	code, raw := e.post(t, "/v1/delegate/summarize", loopBody(e.repo, "the parser"))
	out := decodeOut(t, raw)

	if code != http.StatusOK || out.Path != "" || out.Text != "a summary" {
		t.Fatalf("status %d, answer %+v; want the text inline without a path", code, out)
	}
}

// Spec criteria 3 and 4: an approved project file sends, a file changed by one byte does not.
func TestServeLoopExternalNeedsTheCurrentApproval(t *testing.T) {
	e := newLoopEnv(t, true)
	e.grant(t)

	code, raw := e.post(t, "/v1/delegate/summarize", loopBody(e.repo, "the constant", "a.ts"))
	out := decodeOut(t, raw)

	if code != http.StatusOK || out.Backend != egress.BackendExternal || out.Source != api.SourceProject || out.Path == "" || out.Text != "" {
		t.Fatalf("approved: status %d, answer %+v", code, out)
	}

	if got := e.readOut(t, "summarize", out.Path); got != externalAnswer {
		t.Errorf("out file = %q", got)
	}

	if n := e.hits.Load(); n != 1 {
		t.Fatalf("[llm] got %d requests, want 1", n)
	}

	writeFile(t, filepath.Join(e.repo, ".aidevassist.toml"), loopProjectFile+"\n")

	code, raw = e.post(t, "/v1/delegate/summarize", loopBody(e.repo, "the constant", "a.ts"))
	out = decodeOut(t, raw)

	if code != http.StatusOK || out.Backend != egress.BackendClaudeP || out.Source != api.SourceProjectUntrusted {
		t.Fatalf("changed file: status %d, answer %+v; want claude_p from project-untrusted", code, out)
	}

	if n := e.hits.Load(); n != 1 {
		t.Errorf("[llm] got %d requests after the change, want still 1", n)
	}
}

// Spec criterion 9: an egress block is a 200 route result; nothing is sent, claude is not started
// and no out file is written.
func TestServeLoopEgressBlockIsARouteResult(t *testing.T) {
	e := newLoopEnv(t, true)
	e.grant(t)
	writeFile(t, filepath.Join(e.repo, "notes.txt"), "draft\n")

	cases := []struct {
		instructions string
		files        []string
		check        string
	}{
		{"Summarize", []string{"notes.txt"}, "origin"},
		{"use AKIA_FAKE_SECRET", []string{"a.ts"}, "secrets"},
	}

	for _, c := range cases {
		code, raw := e.post(t, "/v1/delegate/summarize", loopBody(e.repo, c.instructions, c.files...))
		out := decodeOut(t, raw)

		if code != http.StatusOK || out.Backend != egress.BackendExternal || out.Route != loop.RouteClaude || out.Check != c.check || out.Reason == "" || out.Path != "" || out.Text != "" {
			t.Errorf("%s: status %d, answer %+v", c.check, code, out)
		}
	}

	if n := e.hits.Load(); n != 0 {
		t.Errorf("[llm] got %d requests, want 0", n)
	}

	if e.claudeRan() {
		t.Error("claude started after an egress block")
	}

	e.noOutDir(t)
}

func TestServeLoopRejectsBadRequests(t *testing.T) {
	e := newLoopEnv(t, true)

	nested := loopBody("repo", "Summarize")
	nested.Scope.Depth = 1

	child := loopBody(e.repo, "Summarize")
	child.Scope.DecideChild = true

	cases := map[string]struct {
		body   any
		status int
		code   string
	}{
		"blank instructions": {loopBody(e.repo, " \n"), http.StatusBadRequest, api.CodeBadRequest},
		"invalid file path":  {loopBody(e.repo, "Summarize", "../x"), http.StatusBadRequest, api.CodeBadRequest},
		"unknown field":      {[]byte(`{"scope":{"projectDir":"` + e.repo + `"},"input":{"instructions":"x","extra":1}}`), http.StatusBadRequest, api.CodeBadRequest},
		"no repository":      {loopBody(t.TempDir(), "Summarize"), http.StatusBadRequest, api.CodeBadRequest},
		"nested agent":       {nested, http.StatusForbidden, api.CodeScope},
		"decision child":     {child, http.StatusForbidden, api.CodeScope},
	}

	for _, path := range []string{"/v1/delegate/draft", "/v1/delegate/run_task"} {
		for name, c := range cases {
			code, raw := e.post(t, path, c.body)
			if got := decodeErr(t, raw); code != c.status || got.Code != c.code {
				t.Errorf("%s %s: status %d, error %+v; want %d %s", path, name, code, got, c.status, c.code)
			}
		}
	}

	for _, path := range []string{"/v1/delegate/summarize", "/v1/delegate/run_task"} {
		if code, raw := e.post(t, path, loopBody(e.repo, "\t")); code != http.StatusBadRequest || decodeErr(t, raw).Message != "instructions must not be blank" {
			t.Errorf("%s blank instructions: %d %s", path, code, raw)
		}
	}

	if e.claudeRan() {
		t.Error("claude started for a refused request")
	}

	if n := e.hits.Load(); n != 0 {
		t.Errorf("[llm] got %d requests, want 0", n)
	}

	e.noOutDir(t)
}

func TestWriteOutCreatesPrivateFilesInsideTheCommonDir(t *testing.T) {
	common := t.TempDir()

	first, err := writeOut(common, "summarize", "one")
	if err != nil {
		t.Fatal(err)
	}

	second, err := writeOut(common, "summarize", "two")
	if err != nil {
		t.Fatal(err)
	}

	if first == second || filepath.Dir(first) != filepath.Join(common, "aidevassist", "out") {
		t.Errorf("paths %s and %s", first, second)
	}

	for path, want := range map[string]string{first: "one", second: "two"} {
		raw, err := os.ReadFile(path)
		info, serr := os.Stat(path)

		if err != nil || serr != nil || string(raw) != want || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %q (%v), mode %v (%v)", path, raw, err, info, serr)
		}
	}

	// A symlink in the out path that leaves the common dir is refused by os.Root.
	escaped := t.TempDir()
	outside := t.TempDir()

	if err := os.Symlink(outside, filepath.Join(escaped, "aidevassist")); err != nil {
		t.Fatal(err)
	}

	if path, err := writeOut(escaped, "draft", "x"); err == nil {
		t.Fatalf("writeOut followed a symlink out of the common dir: %s", path)
	}

	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("files written outside the common dir: %v", entries)
	}
}

// Spec criterion 2: in claude_p mode run_task hands the task to the controller; no child, no out file.
func TestServeRunTaskRoutesToTheControllerWithoutAChild(t *testing.T) {
	e := newLoopEnv(t, true)

	code, raw := e.post(t, "/v1/delegate/run_task", loopBody(e.repo, "add a test", "a.ts"))
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, raw)
	}

	out := decodeOut(t, raw)
	if want := (api.LoopOutput{Backend: egress.BackendClaudeP, Source: api.SourceProjectUntrusted, Route: loop.RouteClaude, Reason: "subagent", Note: wantNote}); *out != want {
		t.Errorf("answer = %+v, want %+v", *out, want)
	}

	if !strings.Contains(string(raw), `"bytes":0`) {
		t.Errorf("answer lacks bytes 0: %s", raw)
	}

	if e.claudeRan() {
		t.Error("claude started for run_task")
	}

	if n := e.hits.Load(); n != 0 {
		t.Errorf("[llm] got %d requests, want 0", n)
	}

	e.noOutDir(t)
}

// Spec criterion 3: with an approved external project the answer goes to a run_task out file.
func TestServeRunTaskExternalReturnsOnlyThePath(t *testing.T) {
	e := newLoopEnv(t, true)
	e.grant(t)

	code, raw := e.post(t, "/v1/delegate/run_task", loopBody(e.repo, "add a test", "a.ts"))
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, raw)
	}

	out := decodeOut(t, raw)
	if out.Backend != egress.BackendExternal || out.Source != api.SourceProject || out.Path == "" || out.Text != "" || out.Route != "" ||
		out.Judge == nil || out.Judge.Verdict != api.VerdictAccept || out.Bytes != len(runTaskLead+"add a test")+len("export const a = 1;\n") {
		t.Fatalf("answer = %+v", out)
	}

	if strings.Contains(string(raw), `"text"`) {
		t.Errorf("answer carries text: %s", raw)
	}

	if got := e.readOut(t, "run_task", out.Path); got != externalAnswer {
		t.Errorf("out file = %q", got)
	}

	var sent struct {
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}

	body, _ := e.llmBody.Load().(string)
	if err := json.Unmarshal([]byte(body), &sent); err != nil || len(sent.Messages) != 1 || !strings.HasPrefix(sent.Messages[0].Content, runTaskLead+"add a test") {
		t.Errorf("[llm] request %q (%v), want the run_task lead and the instructions", body, err)
	}

	raw, err := os.ReadFile(e.audit)
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{`"verdict":"allowed"`, `"verdict":"sent"`, `"result":"accepted"`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("audit lacks %s:\n%s", want, raw)
		}
	}

	if e.claudeRan() {
		t.Error("claude ran for an accepted external run_task")
	}
}

// Spec criterion 4: a failed external attempt routes to the controller instead of a claude_p child.
func TestServeRunTaskExternalFailureRoutesWithoutAChild(t *testing.T) {
	e := newLoopEnv(t, true)
	e.grant(t)
	e.llmFail.Store(true)

	code, raw := e.post(t, "/v1/delegate/run_task", loopBody(e.repo, "add a test", "a.ts"))
	if code != http.StatusOK {
		t.Fatalf("status %d: %s", code, raw)
	}

	out := decodeOut(t, raw)
	if out.Backend != egress.BackendExternal || out.Route != loop.RouteClaude || out.Reason != "subagent" || out.Fallback != "llm_failed" || out.Path != "" || out.Text != "" {
		t.Fatalf("answer = %+v, want a route to claude with reason subagent and fallback llm_failed", out)
	}

	if e.claudeRan() {
		t.Error("claude started for a failed external run_task")
	}

	raw, err := os.ReadFile(e.audit)
	if err != nil || !strings.Contains(string(raw), `"result":"llm_failed"`) {
		t.Errorf("audit = %q (%v), want a sent line with llm_failed", raw, err)
	}

	e.noOutDir(t)
}

// refusesOversized posts body to path and wants 400 bad_request naming total and limit, without
// anything of the file's content.
func (e *loopEnv) refusesOversized(t *testing.T, path string, body any, total int) {
	t.Helper()

	code, raw := e.post(t, path, body)

	got := decodeErr(t, raw)
	want := fmt.Sprintf("loop: invalid request: prompt and files hold %d bytes, at most 1048576 are allowed", total)

	if code != http.StatusBadRequest || got.Code != api.CodeBadRequest || got.Message != want {
		t.Errorf("%s: status %d, error %+v; want 400 %q", path, code, got, want)
	}

	if strings.Contains(string(raw), "ZZZ") {
		t.Errorf("%s: the answer carries file content", path)
	}
}

// The 1 MiB limit holds on claude_p and external; run_task has none while claude_p hands it over.
func TestServeLoopRefusesAPayloadOverTheLimit(t *testing.T) {
	const size = 1 << 20

	e := newLoopEnv(t, true)
	writeFile(t, filepath.Join(e.repo, "big.txt"), strings.Repeat("Z", size))

	body := loopBody(e.repo, "the constant", "big.txt")

	e.refusesOversized(t, "/v1/delegate/summarize", body, len(summarizeLead+"the constant")+size)
	e.refusesOversized(t, "/v1/delegate/draft", body, len(draftLead+"the constant")+size)

	code, raw := e.post(t, "/v1/delegate/run_task", body)
	if out := decodeOut(t, raw); code != http.StatusOK || out.Route != loop.RouteClaude || out.Reason != "subagent" {
		t.Errorf("run_task on claude_p: status %d, answer %+v; want the subagent route", code, out)
	}

	e.grant(t)
	e.refusesOversized(t, "/v1/delegate/summarize", body, len(summarizeLead+"the constant")+size)

	// The task above was handed back to that session, so the external limit needs another one.
	again := body
	again.Scope.SessionID = "another-session"
	e.refusesOversized(t, "/v1/delegate/run_task", again, len(runTaskLead+"the constant")+size)

	if n := e.hits.Load(); n != 0 {
		t.Errorf("[llm] got %d requests, want 0", n)
	}

	if e.claudeRan() {
		t.Error("claude started for a refused request")
	}

	if _, err := os.Stat(e.audit); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("audit: %v, want no audit file", err)
	}

	e.noOutDir(t)
}

// routeBackend puts loop.backend = route into the daemon configuration and reloads it.
func (e *loopEnv) routeBackend(t *testing.T) {
	t.Helper()

	raw, err := os.ReadFile(e.d.opts.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}

	writeFile(t, e.d.opts.ConfigPath, "[loop]\nbackend = \"route\"\n\n"+string(raw))
	e.d.reload()

	if got := e.d.config().String("loop.backend"); got != egress.BackendRoute {
		t.Fatalf("loop.backend = %q after the reload, want route", got)
	}
}

// With the route backend every generative tool hands the work back: no child, nothing sent, no
// audit line, no out file. The environment's project file asks for external, which is not approved.
func TestServeLoopRouteHandsBackWithoutAChild(t *testing.T) {
	for name, c := range map[string]struct {
		source      string
		projectFile bool
	}{
		"unapproved external project": {api.SourceProjectUntrusted, true},
		"no project file":             {api.SourceDaemon, false},
	} {
		t.Run(name, func(t *testing.T) {
			e := newLoopEnv(t, true)
			e.routeBackend(t)

			if !c.projectFile {
				if err := os.Remove(filepath.Join(e.repo, ".aidevassist.toml")); err != nil {
					t.Fatal(err)
				}
			}

			want := api.LoopOutput{Backend: "route", Source: c.source, Route: loop.RouteClaude, Reason: "policy"}
			body := loopBody(e.repo, "add a test", "a.ts")
			answers := func(path string) {
				t.Helper()

				// The first answer of an untrusted project file also carries its once-per-session note.
				code, raw := e.post(t, path, body)
				out := decodeOut(t, raw)
				out.Note = ""

				if code != http.StatusOK || *out != want {
					t.Errorf("%s: status %d, answer %s; want %+v", path, code, raw, want)
				}
			}

			answers("/v1/delegate/run_task")
			e.refusesRepeat(t, body)

			// summarize and draft are not remembered.
			for range 2 {
				answers("/v1/delegate/summarize")
				answers("/v1/delegate/draft")
			}

			if e.claudeRan() {
				t.Error("claude started with the route backend")
			}

			if n := e.hits.Load(); n != 0 {
				t.Errorf("[llm] got %d requests, want 0", n)
			}

			if n := e.decisions.Load(); n != 0 {
				t.Errorf("decide.url got %d requests, want 0", n)
			}

			if _, err := os.Stat(e.audit); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("audit: %v, want no audit file", err)
			}

			e.noOutDir(t)
		})
	}
}

// Private keys are C3 without any configuration, and a file that goes nowhere is no hand-back.
func TestServeLoopRefusesSecretFiles(t *testing.T) {
	e := newLoopEnv(t, true)

	if err := os.MkdirAll(filepath.Join(e.repo, "keys"), 0o700); err != nil {
		t.Fatal(err)
	}

	writeFile(t, filepath.Join(e.repo, "keys", "a.pem"), "x\n")

	for _, tool := range []string{"summarize", "draft", "run_task", "run_task"} {
		code, raw := e.post(t, "/v1/delegate/"+tool, loopBody(e.repo, "explain it", "keys/a.pem"))

		got := decodeErr(t, raw)
		if want := "loop: invalid request: keys/a.pem is C3 (data_classes.c3 pattern **/*.pem)"; code != http.StatusBadRequest || got.Code != api.CodeBadRequest || got.Message != want {
			t.Errorf("%s: status %d, error %+v; want 400 %q", tool, code, got, want)
		}
	}

	if e.claudeRan() || e.hits.Load() != 0 {
		t.Errorf("claude ran: %v, %d requests to [llm]", e.claudeRan(), e.hits.Load())
	}

	e.noOutDir(t)
}
