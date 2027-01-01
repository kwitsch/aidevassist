package opencoderun

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/child"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/record/recordtest"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/sched"
)

// fake is a stand-in for opencode: it writes its arguments, environment, working directory and stdin
// into dir, then runs body, where $D is dir and $D/events holds the lines.
type fake struct{ bin, dir string }

func newFake(t *testing.T, body string, lines ...string) fake {
	t.Helper()

	dir := t.TempDir()
	f := fake{bin: filepath.Join(dir, "opencode"), dir: dir}

	if err := os.WriteFile(filepath.Join(dir, "events"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	script := "#!/bin/sh\nD='" + dir + "'\necho $$ >\"$D/pid\"\nprintf '%s\\n' \"$@\" >\"$D/args\"\nenv >\"$D/env\"\npwd >\"$D/cwd\"\nls -A \"$OPENCODE_CONFIG_DIR\" >\"$D/configdir\"\ncat >\"$D/stdin\"\ncat \"$OPENCODE_CONFIG\" >\"$D/config\"\nls -l \"$OPENCODE_CONFIG\" | cut -c1-10 >\"$D/configmode\"\n" + body + "\n"
	if err := os.WriteFile(f.bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	return f
}

func answering(t *testing.T, answer string) fake {
	t.Helper()

	return newFake(t, `cat "$D/events"`, stepStart, textEvent(answer), finishEvent("0.1"))
}

func (f fake) file(t *testing.T, name string) string {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join(f.dir, name))
	if err != nil {
		t.Fatal(err)
	}

	return string(raw)
}

func (f fake) ran() bool {
	_, err := os.Stat(filepath.Join(f.dir, "args"))

	return err == nil
}

// vars returns the values of a variable of the child.
func (f fake) vars(t *testing.T, name string) []string {
	t.Helper()

	var out []string

	for line := range strings.SplitSeq(f.file(t, "env"), "\n") {
		if v, ok := strings.CutPrefix(line, name+"="); ok {
			out = append(out, v)
		}
	}

	return out
}

func (f fake) agent(t *testing.T) agentConfig {
	t.Helper()

	var cfg fileConfig
	if err := json.Unmarshal([]byte(f.file(t, "config")), &cfg); err != nil {
		t.Fatal(err)
	}

	if cfg.Share != "disabled" || cfg.Snapshots || len(cfg.Agents) != 1 || cfg.Agents["aidevassist"].Mode != "primary" {
		t.Errorf("config = %+v", cfg)
	}

	return cfg.Agents["aidevassist"]
}

func clean(context.Context, string) error { return nil }

func runner(f fake) *Runner {
	return &Runner{Bin: f.bin, Model: "acme/fast#low", ModelKey: "loop.opencode_run.model", Limit: sched.New(1), Grace: 200 * time.Millisecond, Check: clean}
}

// readOnly are the rules of every child that reads, ahead of those of the tree and of the patterns.
var readOnly = []permission{
	{"*", "*", "deny"}, {"read", "*", "allow"}, {"glob", "*", "allow"},
	{"read", "*:*", "deny"}, {"read", "./*", "deny"},
	{"read", ".git", "deny"}, {"read", ".git/**", "deny"}, {"read", "**/.git", "deny"}, {"read", "**/.git/**", "deny"},
}

func TestAsk(t *testing.T) {
	f := answering(t, `{"findings":[{"path":"a.go","line":2}]}`)
	root := t.TempDir()

	got, err := runner(f).Ask(context.Background(), root, "the task", "the question", []string{"docs"})
	if err != nil || len(got) != 1 || got[0].Path != "a.go" {
		t.Fatalf("findings = %+v, %v", got, err)
	}

	if want := "run\n--standalone\n--archived\n--format\njson\n--agent\naidevassist\n-m\nacme/fast#low\n"; f.file(t, "args") != want {
		t.Errorf("args = %q", f.file(t, "args"))
	}

	if resolved, _ := filepath.EvalSymlinks(root); strings.TrimSpace(f.file(t, "cwd")) != resolved {
		t.Errorf("cwd = %q", f.file(t, "cwd"))
	}

	if in := f.file(t, "stdin"); in != child.ConceptPrompt("Read and Glob", "the task", "the question") {
		t.Errorf("stdin = %q", in)
	}

	a := f.agent(t)
	if want := append(slices.Clone(readOnly), permission{"read", "docs", "deny"}, permission{"read", "docs/**", "deny"}); !slices.Equal(a.Permissions, want) || a.Steps != 30 {
		t.Errorf("agent = %+v, want %+v", a, want)
	}

	if a.System != "You work in the current directory. Your only tools are read and glob. You change nothing. Do what the message asks." {
		t.Errorf("system = %q", a.System)
	}
}

func TestEnvironment(t *testing.T) {
	t.Setenv("CLAUDECODE", "1")
	t.Setenv("OPENCODE_CONFIG", "/evil.json")
	t.Setenv("OPENCODE_CONFIG_CONTENT", `{"evil":true}`)
	t.Setenv("OPENCODE_CONFIG_DIR", "/inherited")
	t.Setenv("EXPLORE_DEPTH", "7")
	t.Setenv("KEPT", "yes")

	given := t.TempDir()

	for _, dir := range []string{"", given} {
		f := answering(t, "text")
		r := runner(f)
		r.ConfigDir = dir

		if _, err := r.Generate(context.Background(), t.TempDir(), "x", nil); err != nil {
			t.Fatal(err)
		}

		for name, want := range map[string][]string{
			"CLAUDECODE": nil, "OPENCODE_CONFIG_CONTENT": nil, "KEPT": {"yes"}, "EXPLORE_DEPTH": {"1"}, "AIDEVASSIST_DECIDE_CHILD": {"1"},
			"OPENCODE_CONFIG_PROJECT_DISABLE": {"1"}, "OPENCODE_DISABLE_CLAUDE_CODE": {"1"},
		} {
			if got := f.vars(t, name); !slices.Equal(got, want) {
				t.Errorf("%s = %q, want %q", name, got, want)
			}
		}

		config := f.vars(t, "OPENCODE_CONFIG")
		if len(config) != 1 || config[0] == "/evil.json" || strings.TrimSpace(f.file(t, "configmode")) != "-rw-------" {
			t.Fatalf("config file = %q, mode %q", config, f.file(t, "configmode"))
		}

		if _, err := os.Stat(filepath.Dir(config[0])); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("config file %q after the call: %v", config[0], err)
		}

		got := f.vars(t, "OPENCODE_CONFIG_DIR")
		if len(got) != 1 || got[0] == "/inherited" || (dir != "" && got[0] != dir) || strings.TrimSpace(f.file(t, "configdir")) != "" {
			t.Errorf("config dir = %q for %q", got, dir)
		}

		if _, err := os.Stat(got[0]); (err == nil) != (dir != "") {
			t.Errorf("config dir %q after the call: %v", got[0], err)
		}
	}
}

func TestGenerateAllowsReadAndGlobOnly(t *testing.T) {
	f := answering(t, "the answer")

	if got, err := runner(f).Generate(context.Background(), t.TempDir(), "the input", nil); err != nil || got != "the answer" || f.file(t, "stdin") != "the input" {
		t.Errorf("answer = %q, %v", got, err)
	}

	if a := f.agent(t); !slices.Equal(a.Permissions, readOnly) || a.Steps != 30 {
		t.Errorf("agent = %+v", a)
	}
}

func TestStructuredHasNoToolsAndAnEmptyDirectory(t *testing.T) {
	f := answering(t, "Sure:\n{\"a\":{\"b\":1}}\nDone")

	got, err := runner(f).Structured(context.Background(), "the system", "the user", []byte(`{"type":"object"}`))
	if err != nil || string(got) != `{"a":{"b":1}}` {
		t.Fatalf("object = %s, %v", got, err)
	}

	if want := "the user\n\nReply with one JSON object that follows this JSON schema, and with nothing else:\n{\"type\":\"object\"}"; f.file(t, "stdin") != want {
		t.Errorf("stdin = %q", f.file(t, "stdin"))
	}

	if a := f.agent(t); !slices.Equal(a.Permissions, readOnly[:1]) || a.Steps != 1 || a.System != "the system" {
		t.Errorf("agent = %+v", a)
	}

	cwd := strings.TrimSpace(f.file(t, "cwd"))
	if _, err := os.Stat(cwd); !errors.Is(err, os.ErrNotExist) || !strings.Contains(cwd, "aidevassist-") {
		t.Errorf("working directory %q after the call: %v", cwd, err)
	}

	for _, answer := range []string{"no object", "{broken", "} {"} {
		if _, err := runner(answering(t, answer)).Structured(context.Background(), "s", "u", []byte("{}")); err == nil || err.Error() != "opencode's answer holds no JSON object" {
			t.Errorf("%q: err = %v", answer, err)
		}
	}
}

// One variable holds at most 131072 bytes with pages of 4 KiB, and quotes double when they are escaped.
func TestALongSchemaGoesThroughStdin(t *testing.T) {
	f := answering(t, "{}")
	schema := `{"x":"` + strings.Repeat(`\"`, 50_000) + `"}`

	if _, err := runner(f).Structured(context.Background(), "s", "u", []byte(schema)); err != nil {
		t.Fatal(err)
	}

	if content := f.file(t, "config"); !strings.HasSuffix(f.file(t, "stdin"), schema) || len(content) > 1000 || strings.Contains(f.file(t, "env"), "nothing else:") {
		t.Error("the schema is not on stdin only")
	}
}

func TestConsult(t *testing.T) {
	for answer, structured := range map[string]string{`{"verdict":"stop"}`: `{"verdict":"stop"}`, "just prose": ""} {
		f := newFake(t, `cat "$D/events"`, stepStart, textEvent("reading"), finishEvent("0.25"), stepStart, textEvent(answer), finishEvent("0.5"))

		dir := t.TempDir()

		got, err := runner(f).Consult(context.Background(), child.Consult{Dir: dir, Model: "opus", Effort: "high", MaxTurns: 7, Transcript: "/t", ConfigDir: "/c", Input: "in", Schema: []byte("{}"), Deny: []string{"x"}})
		if err != nil {
			t.Fatal(err)
		}

		if string(got.Structured) != structured || got.Text != answer || got.Model != "acme/fast#low" || got.CostUSD != 0.75 {
			t.Errorf("reply = %+v", got)
		}

		a := f.agent(t)
		if want := append(slices.Clone(readOnly), permission{"read", "x", "deny"}, permission{"read", "x/**", "deny"}); a.Steps != 7 || !slices.Equal(a.Permissions, want) {
			t.Errorf("agent = %+v", a)
		}

		if resolved, _ := filepath.EvalSymlinks(dir); strings.TrimSpace(f.file(t, "cwd")) != resolved || !strings.HasPrefix(f.file(t, "stdin"), "in\n\nReply with one JSON object") {
			t.Errorf("cwd %q, stdin %q", f.file(t, "cwd"), f.file(t, "stdin"))
		}
	}
}

func TestNoChildStarts(t *testing.T) {
	block := errors.New("blocked")

	for name, c := range map[string]struct {
		change func(r *Runner, cancel func())
		want   string
	}{
		"no model": {func(r *Runner, _ func()) { r.Model = "" }, "opencode: loop.opencode_run.model is not set"},
		"no check": {func(r *Runner, _ func()) { r.Check = nil }, "opencode: no secret scan is set"},
		"blocked":  {func(r *Runner, _ func()) { r.Check = func(context.Context, string) error { return block } }, "blocked"},
		"ended": {func(r *Runner, cancel func()) {
			r.Check = func(context.Context, string) error { cancel(); return block }
		}, "context canceled"},
	} {
		f := answering(t, "x")
		r := runner(f)

		var err error

		steps := recordtest.Run(t, func(ctx context.Context) {
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()

			c.change(r, cancel)

			_, err = r.Generate(ctx, t.TempDir(), "x", nil)
		}).Kind("child")

		if err == nil || err.Error() != c.want || f.ran() || len(steps) != 0 || (name == "blocked" && !errors.Is(err, block)) {
			t.Errorf("%s: err = %v, ran %v, %d steps", name, err, f.ran(), len(steps))
		}
	}
}

func TestTheWholeInputIsCheckedOnce(t *testing.T) {
	var seen []string

	r := runner(answering(t, "{}"))
	r.Check = func(_ context.Context, text string) error { seen = append(seen, text); return nil }

	if _, err := r.Structured(context.Background(), "sys", "user \"quoted\"\nline", []byte("{}")); err != nil {
		t.Fatal(err)
	}

	if want := "sys\nuser \"quoted\"\nline\n\nReply with one JSON object that follows this JSON schema, and with nothing else:\n{}"; len(seen) != 1 || seen[0] != want {
		t.Errorf("checked = %q", seen)
	}

	r.Checked, r.Check = true, nil
	if _, err := r.Structured(context.Background(), "sys", "u", []byte("{}")); err != nil {
		t.Errorf("Checked: %v", err)
	}
}

func TestTheRecordHoldsNoEnvironment(t *testing.T) {
	t.Setenv("PRIVATE", "value-of-the-environment")

	good := runner(answering(t, "the answer"))
	missing := runner(fake{bin: "/nonexistent/opencode"})

	for name, r := range map[string]*Runner{"good": good, "missing": missing} {
		got := recordtest.Run(t, func(ctx context.Context) {
			_, _ = r.Generate(ctx, t.TempDir(), "the prompt", []string{"hidden-pattern"})
		})

		steps := got.Kind("child")
		if len(steps) != 1 || steps[0]["stdin"] != "the prompt" || (steps[0]["error"] != nil) != (name == "missing") || (name == "good" && steps[0]["stdout"] != "the answer") {
			t.Fatalf("%s: steps = %v", name, steps)
		}

		if strings.Contains(got.Scanned, "value-of-the-environment") || strings.Contains(got.Scanned, "hidden-pattern") {
			t.Errorf("%s: the record holds the environment", name)
		}
	}
}

func TestStartErrors(t *testing.T) {
	if _, err := runner(fake{bin: "/nonexistent/opencode"}).Generate(context.Background(), t.TempDir(), "x", nil); err == nil || !strings.HasPrefix(err.Error(), "starting opencode: ") {
		t.Errorf("missing binary: %v", err)
	}
}

// The rules are in a file: a list that did not fit into one variable (32 pages) starts.
func TestALongDenyListStarts(t *testing.T) {
	deny := make([]string, 1300)
	for i := range deny {
		deny[i] = strconv.Itoa(i) + strings.Repeat("d", 900)
	}

	f := answering(t, "x")
	if _, err := runner(f).Generate(context.Background(), t.TempDir(), "x", deny); err != nil {
		t.Fatal(err)
	}

	if a := f.agent(t); len(a.Permissions) != len(readOnly)+2*len(deny) {
		t.Errorf("%d permissions", len(a.Permissions))
	}
}

// gone fails when the process of the fake is still there.
func (f fake) gone(t *testing.T) {
	t.Helper()

	pid, err := strconv.Atoi(strings.TrimSpace(f.file(t, "pid")))
	if err != nil {
		t.Fatal(err)
	}

	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("child %d still runs (%v)", pid, err)
	}
}

func TestBudgetAndCancelStopTheProcessGroup(t *testing.T) {
	f := newFake(t, "cat \"$D/events\"\nsleep 30", stepStart, finishEvent("0.3"))
	r := runner(f)
	r.BudgetUSD = 0.25

	start := time.Now()

	if _, err := r.Generate(context.Background(), t.TempDir(), "x", nil); err == nil || err.Error() != "opencode: stopped at the budget of 0.25 USD" || time.Since(start) > 10*time.Second {
		t.Errorf("budget: err = %v after %v", err, time.Since(start))
	}

	f.gone(t)

	last := newFake(t, `cat "$D/events"`, stepStart, textEvent("x"), finishEvent("0.3"))
	r.Bin = last.bin

	if _, err := r.Generate(context.Background(), t.TempDir(), "x", nil); err == nil || !strings.Contains(err.Error(), "budget") {
		t.Errorf("last step: err = %v", err)
	}

	f = newFake(t, "sleep 30")
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)

	defer cancel()

	if _, err := runner(f).Generate(ctx, t.TempDir(), "x", nil); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, child.ErrSlotWait) {
		t.Errorf("cancel: err = %v", err)
	}

	f.gone(t)
}

func TestAnEndedWaitForASlotIsToldApart(t *testing.T) {
	f := answering(t, "x")
	r := runner(f)

	release, err := r.Limit.Acquire(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	if _, err := r.Generate(ctx, t.TempDir(), "x", nil); !errors.Is(err, child.ErrSlotWait) || f.ran() {
		t.Errorf("err = %v, ran %v", err, f.ran())
	}
}
