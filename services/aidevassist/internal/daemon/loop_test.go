package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/trust"
)

const loopProjectFile = "[loop]\nbackend = \"external\"\n"

// externalAnswer is the answer of the llm.url stand-in.
const externalAnswer = "an external draft"

// loopEnv is a daemon (not serving) whose [llm] endpoint answers and counts requests, whose
// decision endpoint is typedD1 (accepts with 0.9), and whose claude and gitleaks are stand-ins,
// plus a repository (a.ts tracked) whose project file asks for external.
type loopEnv struct {
	d         *Daemon
	repo      string
	claudeLog string
	claudeIn  string
	audit     string
	trustPath string
	hits      *atomic.Int32
	decisions *atomic.Int32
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

// newLoopEnv builds the environment; with audit false the daemon has no egress audit.
func newLoopEnv(t *testing.T, audit bool) *loopEnv {
	t.Helper()

	dir := t.TempDir()
	e := &loopEnv{repo: repoWithCommit(t), claudeLog: filepath.Join(dir, "claude.log"), claudeIn: filepath.Join(dir, "claude.in"),
		trustPath: filepath.Join(dir, "trust.json"), hits: &atomic.Int32{}, decisions: &atomic.Int32{}}

	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.hits.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = w.Write([]byte(`{"model":"real-model","choices":[{"message":{"role":"assistant","content":"` + externalAnswer + `"}}]}`))
	}))
	t.Cleanup(llm.Close)

	decide := typedD1(t, e.decisions)
	t.Cleanup(decide.Close)

	claude := filepath.Join(dir, "claude")
	writeExec(t, claude, "#!/bin/sh\necho ran >> "+shQuote(e.claudeLog)+"\ncat > "+shQuote(e.claudeIn)+"\necho '{\"type\":\"result\",\"is_error\":false,\"result\":\"a summary\"}'\n")

	gitleaksIn := filepath.Join(dir, "gitleaks.in")
	gitleaks := filepath.Join(dir, "gitleaks")
	writeExec(t, gitleaks, "#!/bin/sh\ncat > "+shQuote(gitleaksIn)+"\ngrep -q AKIA_FAKE_SECRET "+shQuote(gitleaksIn)+" && exit 3\nexit 0\n")

	configPath := filepath.Join(dir, "config.toml")
	writeFile(t, configPath, fmt.Sprintf("[llm]\nurl = %q\nmodels = [\"m1\"]\n\n[decide]\nurl = %q\n\n[explore.bin]\nclaude = %q\ngitleaks = %q\ngit = \"git\"\ncbm = \"/nonexistent/cbm\"\nnpx = \"/nonexistent/npx\"\n\n[loop.claude_p]\nmax_children = 1\n",
		llm.URL, decide.URL, claude, gitleaks))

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

func (e *loopEnv) run(t *testing.T, scope api.Scope, req loop.Request) (*api.LoopOutput, error) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	return e.d.runLoop(ctx, scope, req)
}

func (e *loopEnv) claudeRan() bool {
	_, err := os.Stat(e.claudeLog)

	return err == nil
}

func TestRunLoopUntrustedProjectFileStaysOnClaudeP(t *testing.T) {
	e := newLoopEnv(t, true)

	res, err := e.run(t, api.Scope{ProjectDir: e.repo}, loop.Request{Prompt: "Summarize", Files: []string{"a.ts"}})
	if err != nil {
		t.Fatal(err)
	}

	if res.Backend != egress.BackendClaudeP || res.Source != api.SourceProjectUntrusted || res.Text != "a summary" || res.Route != "" {
		t.Errorf("runLoop = %+v, want claude_p from project-untrusted", res)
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

	res, err := e.run(t, api.Scope{ProjectDir: e.repo}, loop.Request{Prompt: "Summarize", Files: []string{"a.ts"}})
	if err != nil {
		t.Fatal(err)
	}

	if res.Backend != egress.BackendExternal || res.Source != api.SourceProject || res.Text != externalAnswer || res.Model != "real-model" ||
		res.Route != "" || res.Fallback != "" || res.Bytes != len("Summarize")+len("export const a = 1;\n") || res.Judge == nil || res.Judge.Verdict != api.VerdictAccept {
		t.Fatalf("runLoop = %+v, want the judged external answer", res)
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
			res, err := e.run(t, api.Scope{ProjectDir: e.repo}, c.req)
			if err != nil || res.Backend != egress.BackendExternal || res.Route != loop.RouteClaude || res.Check != c.check || res.Text != "" {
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
}

func TestRunLoopRefusesRecursionBeforeAnyChild(t *testing.T) {
	e := newLoopEnv(t, true)

	for name, c := range map[string]struct {
		scope  api.Scope
		status int
	}{
		"decision child":   {api.Scope{ProjectDir: e.repo, DecideChild: true}, http.StatusForbidden},
		"nested agent":     {api.Scope{ProjectDir: e.repo, Depth: 1}, http.StatusForbidden},
		"relative project": {api.Scope{ProjectDir: "repo"}, http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := e.run(t, c.scope, loop.Request{Prompt: "Summarize"})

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

	if _, err := e.run(t, api.Scope{ProjectDir: t.TempDir()}, loop.Request{Prompt: "x"}); !errors.Is(err, projcfg.ErrNotRepo) {
		t.Errorf("err = %v, want ErrNotRepo", err)
	}
}

func TestRunLoopWithoutAuditBlocks(t *testing.T) {
	e := newLoopEnv(t, false)
	e.grant(t)

	res, err := e.run(t, api.Scope{ProjectDir: e.repo}, loop.Request{Prompt: "Summarize", Files: []string{"a.ts"}})
	if err != nil || res.Route != loop.RouteClaude || res.Check != "audit" {
		t.Fatalf("runLoop = %+v, %v; want a route to claude blocked by audit", res, err)
	}

	if n := e.hits.Load(); n != 0 {
		t.Errorf("[llm] got %d requests, want 0", n)
	}
}
