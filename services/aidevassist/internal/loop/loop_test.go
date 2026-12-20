package loop

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/claudep"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/egress"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/obs"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/sched"
)

const answered = `echo '{"type":"result","is_error":false,"result":"a summary"}'`

// fixture is a repository with the tracked file a.go, a real claudep.Runner over a claude stand-in
// and a real egress.Gate over a gitleaks stand-in (exit 3 on AKIA_FAKE_SECRET).
type fixture struct {
	home        string
	claudeDir   string
	gitleaksDir string
	audit       string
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

	f := &fixture{home: home, claudeDir: t.TempDir(), gitleaksDir: t.TempDir(), audit: filepath.Join(t.TempDir(), "egress.jsonl")}

	claudeBin := filepath.Join(f.claudeDir, "claude")
	writeTestFile(t, claudeBin, "#!/bin/sh\necho \"cwd=$(pwd)\" > "+shQuote(filepath.Join(f.claudeDir, "log"))+"\ncat > "+shQuote(filepath.Join(f.claudeDir, "stdin"))+"\n"+claudeBody+"\n", 0o755)

	gitleaksIn := filepath.Join(f.gitleaksDir, "stdin")
	gitleaksBin := filepath.Join(f.gitleaksDir, "gitleaks")
	writeTestFile(t, gitleaksBin, "#!/bin/sh\ncat > "+shQuote(gitleaksIn)+"\ngrep -q AKIA_FAKE_SECRET "+shQuote(gitleaksIn)+" && exit 3\nexit 0\n", 0o755)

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
	}

	return f
}

// eff is the effective configuration with loop.backend = backend from the daemon.
func (f *fixture) eff(backend string) *api.EffectiveConfig {
	return &api.EffectiveConfig{Home: f.home, CommonDir: filepath.Join(f.home, ".git"),
		Entries: []api.ConfigEntry{{Key: "loop.backend", Value: backend, Source: api.SourceDaemon, Class: "policy"}}}
}

func exists(t *testing.T, path string) bool {
	t.Helper()

	_, err := os.Stat(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}

	return err == nil
}

func (f *fixture) claudeRan(t *testing.T) bool { return exists(t, filepath.Join(f.claudeDir, "log")) }

func (f *fixture) gitleaksRan(t *testing.T) bool {
	return exists(t, filepath.Join(f.gitleaksDir, "stdin"))
}

func TestLoopRunClaudePReturnsTheAnswer(t *testing.T) {
	f := newFixture(t, answered, egress.BackendClaudeP)

	res, err := f.l.Run(context.Background(), f.eff(egress.BackendClaudeP), Request{Prompt: "Summarize", Files: []string{"a.go"}})
	if err != nil {
		t.Fatal(err)
	}

	if want := (Result{Backend: "claude_p", Source: "daemon", Text: "a summary"}); *res != want {
		t.Errorf("Run = %+v, want %+v", *res, want)
	}

	stdin, err := os.ReadFile(filepath.Join(f.claudeDir, "stdin"))
	if err != nil || string(stdin) != "Summarize\n\nFiles (relative to the current directory):\n- a.go\n" {
		t.Errorf("prompt = %q (%v)", stdin, err)
	}

	log, err := os.ReadFile(filepath.Join(f.claudeDir, "log"))
	if err != nil || strings.TrimSpace(string(log)) != "cwd="+f.home {
		t.Errorf("claude log = %q (%v), want cwd = %s", log, err, f.home)
	}

	if exists(t, f.audit) || f.gitleaksRan(t) {
		t.Error("a claude_p call ran egress checks")
	}
}

func TestLoopRunClaudePWithoutFilesSendsThePromptAsIs(t *testing.T) {
	f := newFixture(t, answered, egress.BackendClaudeP)

	if _, err := f.l.Run(context.Background(), f.eff(egress.BackendClaudeP), Request{Prompt: "Draft a note"}); err != nil {
		t.Fatal(err)
	}

	stdin, err := os.ReadFile(filepath.Join(f.claudeDir, "stdin"))
	if err != nil || string(stdin) != "Draft a note" {
		t.Errorf("prompt = %q (%v)", stdin, err)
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

			res, err := f.l.Run(ctx, f.eff(egress.BackendClaudeP), Request{Prompt: "Summarize", Files: []string{"a.go"}})
			if err != nil {
				t.Fatalf("Run error = %v, want a route result", err)
			}

			if want := (Result{Backend: "claude_p", Source: "daemon", Route: RouteClaude, Reason: c.reason}); *res != want {
				t.Errorf("Run = %+v, want %+v", *res, want)
			}

			if exists(t, f.audit) || f.gitleaksRan(t) {
				t.Error("a claude_p failure switched to the egress checks")
			}
		})
	}
}

func TestLoopRunExternalBlockedByEgress(t *testing.T) {
	f := newFixture(t, answered, egress.BackendExternal)
	writeTestFile(t, filepath.Join(f.home, "notes.txt"), "draft\n", 0o600)

	for name, c := range map[string]struct {
		req   Request
		check string
	}{
		"untracked file": {Request{Prompt: "Summarize", Files: []string{"notes.txt"}}, "origin"},
		"secret":         {Request{Prompt: "use AKIA_FAKE_SECRET", Files: []string{"a.go"}}, "secrets"},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := f.l.Run(context.Background(), f.eff(egress.BackendExternal), c.req)

			var b *egress.Blocked
			if res != nil || !errors.As(err, &b) || b.Check != c.check || errors.Is(err, ErrExternalNotImplemented) {
				t.Fatalf("Run = %+v, %v; want blocked by %s", res, err, c.check)
			}
		})
	}

	if f.claudeRan(t) {
		t.Error("a blocked external call fell back to claude_p")
	}
}

func TestLoopRunExternalStopsAfterTheChecks(t *testing.T) {
	f := newFixture(t, answered, egress.BackendExternal)

	res, err := f.l.Run(context.Background(), f.eff(egress.BackendExternal), Request{Prompt: "Summarize", Files: []string{"a.go"}})
	if res != nil || !errors.Is(err, ErrExternalNotImplemented) {
		t.Fatalf("Run = %+v, %v; want ErrExternalNotImplemented", res, err)
	}

	raw, err := os.ReadFile(f.audit)
	if err != nil || !strings.Contains(string(raw), `"verdict":"allowed"`) {
		t.Errorf("audit = %q (%v), want an allowed line", raw, err)
	}

	if !f.gitleaksRan(t) {
		t.Error("the external call skipped gitleaks")
	}

	if f.claudeRan(t) {
		t.Error("the external call started claude")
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
