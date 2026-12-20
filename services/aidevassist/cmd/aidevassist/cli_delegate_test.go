package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

// delegateScript is a claude stand-in for delegate decisions. It answers by what the prompt
// (stdin) holds: a choice question, a rank state (Items:), any other score question, else yes
// with 0.95.
const delegateScript = `#!/bin/sh
in=$(cat)
case "$in" in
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
