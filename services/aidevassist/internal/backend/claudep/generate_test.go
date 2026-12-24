package claudep

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// shQuote single-quotes s for a POSIX shell script.
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// generateFake writes a claude stand-in into its own directory, for every call but Ask: it records
// every argument on its own line (file args), its working directory, the number of entries there,
// EXPLORE_DEPTH, the decision marker, CLAUDECODE and the advisor switch (file log) and its stdin
// (file stdin), then runs body.
func generateFake(t *testing.T, body string) (bin, dir string) {
	t.Helper()

	dir = t.TempDir()
	bin = filepath.Join(dir, "claude")
	script := "#!/bin/sh\n" +
		"for a in \"$@\"; do printf 'arg=%s\\n' \"$a\"; done > " + shQuote(filepath.Join(dir, "args")) + "\n" +
		"{ echo \"cwd=$(pwd)\"; echo \"entries=$(ls -A | wc -l | tr -d ' ')\"; echo \"depth=$EXPLORE_DEPTH\"; echo \"child=$AIDEVASSIST_DECIDE_CHILD\"; echo \"claudecode=${CLAUDECODE-unset}\"; echo \"noadvisor=$CLAUDE_CODE_DISABLE_ADVISOR_TOOL\"; } > " + shQuote(filepath.Join(dir, "log")) + "\n" +
		"cat > " + shQuote(filepath.Join(dir, "stdin")) + "\n" +
		body + "\n"

	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	return bin, dir
}

var readOnlyWant = []string{"-p", "--output-format", "json", "--no-session-persistence", "--strict-mcp-config", "--setting-sources=",
	"--permission-mode", "dontAsk", "--tools", "Read,Grep,Glob", "--model", "haiku", "--max-budget-usd", "0.25"}

func TestGenerateRunsAReadOnlyChildInTheRoot(t *testing.T) {
	t.Setenv("CLAUDECODE", "1")

	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	bin, dir := generateFake(t, `echo '{"type":"result","is_error":false,"result":"the summary"}'`)

	got, err := runner(bin).Generate(context.Background(), root, "Summarize a.go", nil)
	if err != nil {
		t.Fatal(err)
	}

	if got != "the summary" {
		t.Errorf("Generate = %q, want the result text", got)
	}

	if args := decideArgs(t, dir); !slices.Equal(args, readOnlyWant) {
		t.Errorf("argv = %q\nwant   %q", args, readOnlyWant)
	}

	for key, want := range map[string]string{"cwd": root, "depth": "1", "child": "1", "claudecode": "unset"} {
		if v := logValue(t, dir, key); v != want {
			t.Errorf("%s = %q, want %q", key, v, want)
		}
	}

	stdin, err := os.ReadFile(filepath.Join(dir, "stdin"))
	if err != nil || string(stdin) != "Summarize a.go" {
		t.Errorf("stdin = %q (%v), want the prompt", stdin, err)
	}
}

func TestGenerateSharesReadOnlyArgsWithAsk(t *testing.T) {
	r := runner("claude")

	if args := r.readOnlyArgs(); !slices.Equal(args, readOnlyWant) {
		t.Errorf("readOnlyArgs = %q", args)
	}

	r.Model, r.BudgetUSD = "", 0

	if args := r.readOnlyArgs(); !slices.Equal(args, readOnlyWant[:10]) {
		t.Errorf("readOnlyArgs without model and budget = %q", args)
	}
}

func TestGenerateErrors(t *testing.T) {
	cases := map[string]struct{ body, want string }{
		"not json":     {`echo nonsense`, "claude answered something other than JSON"},
		"is_error":     {`echo '{"is_error":true,"result":"rate limited"}'`, "claude reported an error: rate limited"},
		"empty result": {`echo '{"is_error":false,"result":"  "}'`, "claude's answer is empty"},
		"exit status":  {`echo '{"result":"done"}'; exit 3`, "claude: exit status 3"},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			bin, _ := generateFake(t, c.body)

			_, err := runner(bin).Generate(context.Background(), t.TempDir(), "p", nil)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}

func TestGenerateStopsAtTheDeadline(t *testing.T) {
	bin, _ := generateFake(t, "exec sleep 30")

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	start := time.Now()

	_, err := runner(bin).Generate(ctx, t.TempDir(), "p", nil)
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 3*time.Second {
		t.Fatalf("err = %v after %v, want a deadline error", err, time.Since(start))
	}
}

// The advisor of Claude Code would add a second, uncapped model to every child.
func TestChildrenRunWithoutTheAdvisor(t *testing.T) {
	bin, dir := generateFake(t, `echo '{"is_error":false,"result":"x"}'`)

	if _, err := runner(bin).Generate(context.Background(), t.TempDir(), "x", nil); err != nil {
		t.Fatal(err)
	}

	if log, err := os.ReadFile(filepath.Join(dir, "log")); err != nil || !strings.Contains(string(log), "noadvisor=1\n") {
		t.Errorf("log = %q, %v", log, err)
	}
}

// The flag takes any number of values, so the rules are the end of the command line.
func TestChildrenWithFileToolsGetTheDenyRules(t *testing.T) {
	deny := []string{"**/.env*", "secrets/**"}
	rules := []string{"--disallowedTools", "Read(./**/.env*)", "Read(./secrets/**)", "Read(./secrets)"}
	want := slices.Concat(readOnlyWant, rules)

	bin, dir := generateFake(t, `echo '{"is_error":false,"result":"{\"findings\":[]}"}'`)

	if _, err := runner(bin).Generate(context.Background(), t.TempDir(), "p", deny); err != nil {
		t.Fatal(err)
	}

	if args := decideArgs(t, dir); !slices.Equal(args, want) {
		t.Errorf("Generate argv = %q\nwant %q", args, want)
	}

	if _, err := runner(bin).Ask(context.Background(), t.TempDir(), "t", "q", deny); err != nil {
		t.Fatal(err)
	}

	if args := decideArgs(t, dir); !slices.Equal(args, want) {
		t.Errorf("Ask argv = %q\nwant %q", args, want)
	}

	if _, err := runner(bin).Ask(context.Background(), t.TempDir(), "t", "q", nil); err != nil {
		t.Fatal(err)
	}

	if args := decideArgs(t, dir); !slices.Equal(args, readOnlyWant) {
		t.Errorf("Ask argv without patterns = %q", args)
	}
}
