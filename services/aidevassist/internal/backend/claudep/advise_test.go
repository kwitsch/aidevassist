package claudep

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const consultAnswer = `echo '{"is_error":false,"result":"text","structured_output":{"verdict":"proceed","advice":"a"},"modelUsage":{"claude-haiku-5-5":{"costUSD":0.2},"claude-opus-5-6":{"costUSD":1.5}}}'`

func TestConsultReadsTheRepository(t *testing.T) {
	bin, dir := generateFake(t, consultAnswer)

	got, err := runner(bin).Consult(context.Background(), Consult{Dir: t.TempDir(), Model: "opus", Effort: "high", MaxTurns: 7, Input: "the question", Schema: []byte("{}")})
	if err != nil {
		t.Fatal(err)
	}

	// The cost is that of the reviewer, not of the conversation it was asked about.
	if string(got.Structured) != `{"verdict":"proceed","advice":"a"}` || got.Text != "text" || got.Model != "claude-opus-5-6" || got.CostUSD != 1.5 {
		t.Errorf("reply = %+v", got)
	}

	want := []string{"-p", "--output-format", "json", "--json-schema", "{}", "--no-session-persistence", "--strict-mcp-config", "--setting-sources=",
		"--disable-slash-commands", "--permission-mode", "dontAsk", "--model", "opus", "--effort", "high", "--tools", "Read,Grep,Glob", "--max-turns", "7", "--max-budget-usd", "0.25"}
	if args := decideArgs(t, dir); !slices.Equal(args, want) {
		t.Errorf("argv = %q\nwant   %q", args, want)
	}

	log, _ := os.ReadFile(filepath.Join(dir, "log"))
	if stdin, _ := os.ReadFile(filepath.Join(dir, "stdin")); string(stdin) != "the question" || !strings.Contains(string(log), "depth=1\nchild=1\nclaudecode=unset\nnoadvisor=1") {
		t.Errorf("stdin %q, log %q", stdin, log)
	}
}

func TestConsultForksASession(t *testing.T) {
	bin, dir := generateFake(t, `echo "config=$CLAUDE_CONFIG_DIR window=$CLAUDE_CODE_AUTO_COMPACT_WINDOW" >`+"'$DIR'/env; "+consultAnswer)
	script, _ := os.ReadFile(bin)
	_ = os.WriteFile(bin, []byte(strings.ReplaceAll(string(script), "$DIR", dir)), 0o755)

	got, err := runner(bin).Consult(context.Background(), Consult{Dir: t.TempDir(), Model: "sonnet", Effort: "low", MaxTurns: 7, Transcript: "/c/projects/p/s.jsonl", ConfigDir: "/c", Schema: []byte("{}")})
	if err != nil {
		t.Fatal(err)
	}

	if got.Model != "" || got.CostUSD != 0 {
		t.Errorf("model = %q: the envelope does not name the requested one", got.Model)
	}

	args := strings.Join(decideArgs(t, dir), " ")
	if !strings.Contains(args, "--resume /c/projects/p/s.jsonl --fork-session --tools= ") || strings.Contains(args, "--max-turns") || strings.Contains(args, "Read,Grep") {
		t.Errorf("argv = %s", args)
	}

	if env, _ := os.ReadFile(filepath.Join(dir, "env")); strings.TrimSpace(string(env)) != "config=/c window=1000000" {
		t.Errorf("env = %s", env)
	}
}

func TestConsultErrors(t *testing.T) {
	for name, body := range map[string]string{
		"exit status": "exit 1", "error answer": `echo '{"is_error":true,"result":"budget"}'`, "no JSON": "echo hello",
	} {
		bin, _ := generateFake(t, body)
		if _, err := runner(bin).Consult(context.Background(), Consult{Dir: t.TempDir(), Model: "opus"}); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestConsultDeniesOnlyWithFileTools(t *testing.T) {
	bin, dir := generateFake(t, consultAnswer)
	brief := Consult{Dir: t.TempDir(), Model: "opus", Effort: "high", MaxTurns: 7, Schema: []byte("{}"), Deny: []string{"secrets", "**/*.pem"}}

	if _, err := runner(bin).Consult(context.Background(), brief); err != nil {
		t.Fatal(err)
	}

	args := decideArgs(t, dir)
	if want := []string{"--max-budget-usd", "0.25", "--disallowedTools", "Read(./secrets)", "Read(./**/*.pem)"}; len(args) < len(want) || !slices.Equal(args[len(args)-len(want):], want) {
		t.Errorf("argv = %q, want it to end in %q", args, want)
	}

	// A forked session has no tools to deny.
	forked := brief
	forked.Transcript = "/c/projects/p/s.jsonl"

	if _, err := runner(bin).Consult(context.Background(), forked); err != nil {
		t.Fatal(err)
	}

	if args := decideArgs(t, dir); slices.Contains(args, "--disallowedTools") {
		t.Errorf("argv of a fork = %q", args)
	}
}
