package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

// delegateScript is a claude stand-in for delegate decisions. It answers by what the prompt
// (stdin) holds: the size question of the task scale (an option XL), any other choice question, a
// rank state (Items:), any other score question, else yes with 0.95.
const delegateScript = `#!/bin/sh
in=$(cat)
case "$in" in
*'"XL":'*) a='{"q0":{"type":"choice","choice":"M","confidence":0.6,"probabilities":{"S":0,"M":0.6,"L":0.2,"XL":0}}}' ;;
*'"type":"choice"'*) a='{"q0":{"type":"choice","choice":"a","confidence":0.7,"probabilities":{"a":0.6,"b":0.2}}}' ;;
*'Items:'*) a='{"q0":{"type":"score","score":0,"confidence":0.9,"probabilities":{"0":1,"1":0,"2":0,"3":0,"4":0}},"q1":{"type":"score","score":4,"confidence":0.8,"probabilities":{"0":0,"1":0,"2":0,"3":0,"4":1}}}' ;;
*'"type":"score"'*) a='{"q0":{"type":"score","score":1.2,"confidence":0.6,"probabilities":{"0":0.2,"1":0.2,"2":0.6}}}' ;;
*) a='{"q0":{"type":"noul","noul":0.95}}' ;;
esac
printf '{"is_error":false,"result":"","structured_output":{"answers":%s}}' "$a"
`

// delegateDaemon starts a daemon whose decisions go to the claude stand-in and returns its socket.
func delegateDaemon(t *testing.T) string {
	t.Helper()

	bin := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(bin, []byte(delegateScript), 0o755); err != nil {
		t.Fatal(err)
	}

	return startDaemonWith(t, fmt.Sprintf("[decide]\nbackend = \"claude_p\"\ntimeout_ms = 30000\n[explore.bin]\nclaude = %q\n", bin))
}

func TestCLIDelegateTools(t *testing.T) {
	socket := delegateDaemon(t)

	t.Setenv("CLAUDE_PROJECT_DIR", gitRepo(t, ""))
	t.Setenv("AIDEVASSIST_DECIDE_CHILD", "")

	withStdin(t, `{"question":"Is this ok?","text":"GOOD"}`)

	var gate api.GateOutput
	if err := json.Unmarshal([]byte(mustRun(t, "cli", "gate", "--socket", socket)), &gate); err != nil || gate.Verdict != api.VerdictAccept || gate.P != 0.9994 {
		t.Errorf("gate = %+v (%v)", gate, err)
	}

	withStdin(t, `{"criterion":"speed","items":["slow","fast"]}`)

	var rank api.RankOutput
	if err := json.Unmarshal([]byte(mustRun(t, "cli", "rank", "--socket", socket)), &rank); err != nil || rank.Levels != 5 || len(rank.Items) != 2 || rank.Items[0].Index != 1 {
		t.Errorf("rank = %+v (%v)", rank, err)
	}

	input := filepath.Join(t.TempDir(), "judge.json")
	if err := os.WriteFile(input, []byte(`{"text":"a text","criterion":"clarity","rubric":["poor","fair","good"]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	var judge api.JudgeOutput
	if err := json.Unmarshal([]byte(mustRun(t, "cli", "judge", "--socket", socket, "--input", input)), &judge); err != nil || judge.Level != "fair" || judge.Score != 1.4 {
		t.Errorf("judge = %+v (%v)", judge, err)
	}

	withStdin(t, `{"task":"Add a --json flag to the status command"}`)

	var size api.SizeOutput
	if err := json.Unmarshal([]byte(mustRun(t, "cli", "size", "--socket", socket)), &size); err != nil || size.Size != "M" || size.P != 0.75 || !size.Confident ||
		len(size.Probabilities) != 4 || size.Scale != api.ScaleTask || size.Model == "" || size.Truncated {
		t.Errorf("size = %+v (%v)", size, err)
	}

	withStdin(t, `{"state":"a state","type":"choice","instructions":"which?","options":{"a":"first","b":"second"}}`)

	var decide api.DecideOutput
	if err := json.Unmarshal([]byte(mustRun(t, "cli", "decide", "--socket", socket)), &decide); err != nil || decide.Choice == nil || *decide.Choice != "a" {
		t.Errorf("decide = %+v (%v)", decide, err)
	}
}

func TestCLIDelegateRefusesDecisionChild(t *testing.T) {
	socket := delegateDaemon(t)

	t.Setenv("CLAUDE_PROJECT_DIR", gitRepo(t, ""))
	t.Setenv("AIDEVASSIST_DECIDE_CHILD", "1")
	withStdin(t, `{"question":"q","text":"GOOD"}`)

	code, stdout, stderr := exec1(t, "cli", "gate", "--socket", socket)
	if code != exitFailure || stdout != "" || !strings.Contains(stderr, "scope:") || !strings.Contains(stderr, "decision child") {
		t.Errorf("exit %d, stdout %q, stderr %q; want exit 1 with the scope refusal", code, stdout, stderr)
	}
}

func TestCLIDelegateBrokenInput(t *testing.T) {
	socket := delegateDaemon(t)

	t.Setenv("CLAUDE_PROJECT_DIR", gitRepo(t, ""))
	t.Setenv("AIDEVASSIST_DECIDE_CHILD", "")
	withStdin(t, `{"criterion":`)

	if code, _, stderr := exec1(t, "cli", "rank", "--socket", socket); code != exitFailure || !strings.Contains(stderr, "not valid JSON") {
		t.Errorf("exit %d, stderr %q", code, stderr)
	}
}

// loopClaude is a claude stand-in for generative calls: it answers "a summary".
const loopClaude = "#!/bin/sh\ncat >/dev/null\necho '{\"type\":\"result\",\"is_error\":false,\"result\":\"a summary\"}'\n"

func TestCLICommandsIncludeTheLoopToolsAndTriage(t *testing.T) {
	for _, name := range []string{"triage", "summarize", "draft", "run_task"} {
		if !slices.Contains(cliCommands, name) {
			t.Errorf("cliCommands lacks %s: %v", name, cliCommands)
		}
	}
}

// triageCall has one finding for each place, in another order than the places are documented.
const triageCall = `{"base":"base","findings":[
	{"source":"code-review","file":"b.txt","line":1,"title":"unchanged file"},
	{"source":"code-review","file":"a.txt","line":5,"title":"changed line","detail":"more"},
	{"source":"coderabbit","file":"a.txt","title":"no line"},
	{"source":"coderabbit","file":"a.txt","line":8,"title":"three lines below"}
]}`

// triageRepo returns a repository on the branch feature, which changed line 5 of a.txt since the
// branch base.
func triageRepo(t *testing.T) string {
	t.Helper()

	repo := gitRepo(t, "")
	commit := func(fifth string) {
		text := "1\n2\n3\n4\n" + fifth + "\n6\n7\n8\n9\n10\n"

		for name, content := range map[string]string{"a.txt": text, "b.txt": "same\n"} {
			if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}

		gitHere(t, "-C", repo, "add", "-A")
		gitHere(t, "-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "set "+fifth)
	}

	commit("5")
	gitHere(t, "-C", repo, "branch", "base")
	gitHere(t, "-C", repo, "checkout", "-q", "-b", "feature")
	commit("five")

	return repo
}

// wantTriage checks the answer to triageCall in a triageRepo.
func wantTriage(t *testing.T, repo string, raw []byte) {
	t.Helper()

	var out api.TriageOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}

	if want := (api.TriageGit{Clean: true, Branch: "feature", Head: gitHere(t, "-C", repo, "rev-parse", "HEAD")}); out.Git != want {
		t.Errorf("git = %+v, want %+v", out.Git, want)
	}

	want := []api.TriagedFinding{
		{Index: 0, Where: api.WhereOutside}, {Index: 1, Where: api.WhereHunk}, {Index: 2, Where: api.WhereFile}, {Index: 3, Where: api.WhereNear},
	}
	if !slices.Equal(out.Findings, want) {
		t.Errorf("findings = %+v, want %+v", out.Findings, want)
	}
}

func TestCLITriageThroughTheDaemon(t *testing.T) {
	socket, repo := startDaemon(t), triageRepo(t)

	t.Setenv("CLAUDE_PROJECT_DIR", repo)
	t.Setenv("AIDEVASSIST_DECIDE_CHILD", "")
	withStdin(t, triageCall)

	wantTriage(t, repo, []byte(mustRun(t, "cli", "triage", "--socket", socket)))
}

func TestCLIDelegateUnknownToolIsAUsageError(t *testing.T) {
	withStdin(t, "{}")

	_, err := cliDelegate(context.Background(), "nonsense", filepath.Join(t.TempDir(), "none.sock"), t.TempDir(), "-")
	if err == nil || !strings.Contains(err.Error(), "unknown delegate tool nonsense") || !strings.Contains(err.Error(), "usage:") {
		t.Errorf("err = %v, want a usage error", err)
	}
}

func TestCLISummarizeAndDraftPrintThePath(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "claude")
	if err := os.WriteFile(bin, []byte(loopClaude), 0o755); err != nil {
		t.Fatal(err)
	}

	socket := startDaemonWith(t, fmt.Sprintf("[explore.bin]\nclaude = %q\n", bin))

	t.Setenv("CLAUDE_PROJECT_DIR", gitRepo(t, ""))
	t.Setenv("AIDEVASSIST_DECIDE_CHILD", "")
	t.Setenv("EXPLORE_DEPTH", "")

	for _, tool := range []string{"summarize", "draft"} {
		withStdin(t, `{"instructions":"the parser"}`)

		stdout := mustRun(t, "cli", tool, "--socket", socket)

		var out api.LoopOutput
		if err := json.Unmarshal([]byte(stdout), &out); err != nil {
			t.Fatalf("%s: %v (%q)", tool, err, stdout)
		}

		if out.Backend != "claude_p" || out.Path == "" || out.Text != "" || out.Route != "" || !strings.HasPrefix(filepath.Base(out.Path), tool+"-") {
			t.Errorf("%s = %+v", tool, out)
		}

		if strings.Contains(stdout, `"text"`) {
			t.Errorf("%s printed the text: %s", tool, stdout)
		}

		if raw, err := os.ReadFile(out.Path); err != nil || string(raw) != "a summary" {
			t.Errorf("%s out file = %q (%v)", tool, raw, err)
		}
	}
}

// recordingClaude writes a claude stand-in that appends one line to log per run and answers
// "a summary"; it returns the binary and the log path.
func recordingClaude(t *testing.T) (bin, log string) {
	t.Helper()

	dir := t.TempDir()
	bin, log = filepath.Join(dir, "claude"), filepath.Join(dir, "claude.log")

	script := "#!/bin/sh\necho ran >> '" + log + "'\ncat >/dev/null\necho '{\"type\":\"result\",\"is_error\":false,\"result\":\"a summary\"}'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	return bin, log
}

// Spec criterion 2: in claude_p mode run_task prints the route to the controller and starts no child.
func TestCLIRunTaskRoutesToTheController(t *testing.T) {
	bin, log := recordingClaude(t)
	socket := startDaemonWith(t, fmt.Sprintf("[explore.bin]\nclaude = %q\n", bin))
	repo := gitRepo(t, "")

	t.Setenv("CLAUDE_PROJECT_DIR", repo)
	t.Setenv("AIDEVASSIST_DECIDE_CHILD", "")
	t.Setenv("EXPLORE_DEPTH", "")
	withStdin(t, `{"instructions":"add a test"}`)

	stdout := mustRun(t, "cli", "run_task", "--socket", socket)

	var out api.LoopOutput
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("run_task: %v (%q)", err, stdout)
	}

	if out.Backend != "claude_p" || out.Route != "claude" || out.Reason != "subagent" || out.Path != "" || out.Text != "" || out.Bytes != 0 {
		t.Errorf("run_task = %+v", out)
	}

	if _, err := os.Stat(log); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the claude stand-in ran for run_task (%v)", err)
	}

	if _, err := os.Stat(filepath.Join(repo, ".git", "aidevassist", "out")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("run_task wrote an out directory (%v)", err)
	}
}
