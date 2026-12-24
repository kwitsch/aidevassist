package daemon

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

// adviseDaemon runs a daemon whose claude answers every consult and records its arguments and stdin.
func adviseDaemon(t *testing.T, toml string) (in *instance, repo, log string) {
	t.Helper()

	dir := t.TempDir()
	log = filepath.Join(dir, "log")
	bin := filepath.Join(dir, "claude")
	body := "#!/bin/sh\n{ echo \"cwd=$(pwd)\"; echo \"$@\"; cat; } >>'" + log + "'\n" +
		`echo '{"is_error":false,"structured_output":{"verdict":"adjust","advice":"look at main.go"},"modelUsage":{"claude-opus-5-6":{"costUSD":0.4}}}'` + "\n"

	if err := os.WriteFile(bin, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}

	return start(t, toml+fmt.Sprintf("\n[explore.bin]\nclaude = %q\n", bin)), repoWithCommit(t), log
}

func consult(t *testing.T, in *instance, scope api.Scope, input api.AdviseInput) (api.AdviseOutput, int) {
	t.Helper()

	var out api.AdviseOutput

	status := in.post(t, "/v1/delegate/advise", api.DelegateRequest[api.AdviseInput]{Scope: scope, Input: input}, &out)

	return out, status
}

func TestAdviseAnswersWritesTheFileAndTheJournal(t *testing.T) {
	in, repo, log := adviseDaemon(t, "[advise]\nmode = \"brief\"\n")
	input := api.AdviseInput{Stage: "verify", Question: "secret question", Context: "ctx", Diff: true, SessionID: "s1", CallerModel: "claude-sonnet-5-6", ToolUseID: "toolu_1"}

	out, status := consult(t, in, api.Scope{ProjectDir: repo}, input)
	if status != http.StatusOK || out.Status != api.AdviseOK || out.Verdict != "adjust" || out.CallsLeft != 3 || out.Model != "claude-opus-5-6" {
		t.Fatalf("status %d, %+v", status, out)
	}

	file, err := os.ReadFile(out.Path)
	if err != nil || !strings.Contains(string(file), "secret question") || !strings.Contains(string(file), "look at main.go") {
		t.Errorf("out file %q: %v\n%s", out.Path, err, file)
	}

	child, _ := os.ReadFile(log)
	if !strings.Contains(string(child), "cwd="+repo+"\n") || !strings.Contains(string(child), "--model opus") || !strings.Contains(string(child), "git diff HEAD (without files of class C3):") {
		t.Errorf("child = %s", child)
	}

	// The same call again, as after a dropped connection, costs nothing.
	if again, _ := consult(t, in, api.Scope{ProjectDir: repo}, input); again.Advice != out.Advice || again.CallsLeft != 3 {
		t.Errorf("again = %+v", again)
	}

	if child, _ := os.ReadFile(log); strings.Count(string(child), "cwd=") != 1 {
		t.Error("the repeated call started a child")
	}

	journal, _ := os.ReadFile(filepath.Join(filepath.Dir(in.logPath), "advise.jsonl"))
	if s := string(journal); strings.Count(s, "\n") != 1 || !strings.Contains(s, `"costUsd":0.4`) || !strings.Contains(s, `"session":"s1"`) || strings.Contains(s, "secret") || strings.Contains(s, "main.go") {
		t.Errorf("journal = %s", s)
	}
}

func TestAdviseIsOffByDefaultAndRefusesNestedAgents(t *testing.T) {
	off, repo, log := adviseDaemon(t, "")
	if out, status := consult(t, off, api.Scope{ProjectDir: repo}, api.AdviseInput{Stage: "plan", Question: "q"}); status != http.StatusOK || out.Reason != api.AdviseOff {
		t.Errorf("default: %d, %+v", status, out)
	}

	on, repo, _ := adviseDaemon(t, "[advise]\nmode = \"brief\"\n")
	for _, scope := range []api.Scope{{ProjectDir: repo, Depth: 1}, {ProjectDir: repo, DecideChild: true}} {
		if out, status := consult(t, on, scope, api.AdviseInput{Stage: "plan", Question: "q"}); status != http.StatusOK || out.Reason != api.AdviseNested {
			t.Errorf("%+v: %d, %+v", scope, status, out)
		}
	}

	if _, err := os.Stat(log); err == nil {
		t.Error("a refused call started a child")
	}
}

// Without the hook the wrapper's session id counts, so that two sessions do not share the limit.
func TestAdviseCountsByTheWrappersSession(t *testing.T) {
	in, repo, _ := adviseDaemon(t, "[advise]\nmode = \"brief\"\nmax_calls = 1\n")
	input := api.AdviseInput{Stage: "plan", Question: "q"}

	for i, want := range []struct{ session, reason string }{{"a", ""}, {"a", api.AdviseLimit}, {"b", ""}} {
		if out, _ := consult(t, in, api.Scope{ProjectDir: repo, SessionID: want.session}, input); out.Reason != want.reason {
			t.Errorf("call %d: %+v, want reason %q", i, out, want.reason)
		}
	}
}

func TestAdviseRejectsBadRequests(t *testing.T) {
	in, repo, _ := adviseDaemon(t, "[advise]\nmode = \"brief\"\n")

	if _, status := consult(t, in, api.Scope{ProjectDir: repo}, api.AdviseInput{Stage: "plan"}); status != http.StatusBadRequest {
		t.Errorf("no question: %d", status)
	}

	if _, status := consult(t, in, api.Scope{ProjectDir: repo}, api.AdviseInput{Stage: "plan", Question: "q", Root: repoWithCommit(t)}); status != http.StatusForbidden {
		t.Errorf("foreign root: %d", status)
	}
}
