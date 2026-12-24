package daemon

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

// adviseDaemon runs a daemon whose claude answers every consult and records its arguments and stdin.
func adviseDaemon(t *testing.T, toml string) (in *instance, repo, log string) {
	t.Helper()

	bin, log := scriptedClaude(t, "#!/bin/sh\n{ echo \"cwd=$(pwd)\"; echo \"$@\"; cat; } >>'LOG'\n"+
		`echo '{"is_error":false,"structured_output":{"verdict":"adjust","advice":"look at main.go"},"modelUsage":{"claude-opus-5-6":{"costUSD":0.4}}}'`+"\n")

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

	journal, _ := os.ReadFile(in.advisePath())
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

// Claude Code sends a call again after its connection dropped. The consult of the dropped call was
// cut off, and a call that met a running consult was only told to wait: neither is an answer to
// repeat, so the call that comes again gets its consult.
func TestAdviseStoresOnlyFinishedConsults(t *testing.T) {
	slow := filepath.Join(t.TempDir(), "slow")
	bin, log := scriptedClaude(t, "#!/bin/sh\necho started >>'LOG'\n[ -e "+shQuote(slow)+" ] && exec sleep 30\n"+
		`echo '{"is_error":false,"structured_output":{"verdict":"adjust","advice":"look at main.go"}}'`+"\n")
	in := start(t, fmt.Sprintf("[advise]\nmode = \"brief\"\n\n[explore.bin]\nclaude = %q\n", bin))
	scope := api.Scope{ProjectDir: repoWithCommit(t), SessionID: "s1"}
	input := func(id string) api.AdviseInput {
		return api.AdviseInput{Stage: "plan", Question: "q", CallerModel: "claude-sonnet-5-6", ToolUseID: id}
	}

	writeFile(t, slow, "")

	ctx, cancel := context.WithCancel(context.Background())
	dropped := make(chan struct{})

	go func() {
		defer close(dropped)

		body := bodyBytes(t, api.DelegateRequest[api.AdviseInput]{Scope: scope, Input: input("toolu_1")})

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://daemon/v1/delegate/advise", bytes.NewReader(body))
		if err != nil {
			t.Error(err)

			return
		}

		if resp, err := in.client.Do(req); err == nil {
			resp.Body.Close()
			t.Error("the dropped call was answered")
		}
	}()

	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(log); err == nil {
			break
		}

		if time.Now().After(deadline) {
			t.Fatal("the reviewer did not start")
		}
	}

	if out, _ := consult(t, in, scope, input("toolu_2")); out.Reason != api.AdviseBusy {
		t.Fatalf("second call while the first runs = %+v, want the reason busy", out)
	}

	cancel()
	<-dropped

	if err := os.Remove(slow); err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{"toolu_2", "toolu_1"} {
		var out api.AdviseOutput

		// The dropped consult needs a moment to end; until then the session is busy.
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			if out, _ = consult(t, in, scope, input(id)); out.Reason != api.AdviseBusy || time.Now().After(deadline) {
				break
			}
		}

		if out.Status != api.AdviseOK || out.Advice != "look at main.go" {
			t.Errorf("%s sent again = %+v, want the advice of a new consult", id, out)
		}
	}
}

// Advice that was cut for the answer is whole in the out file. When that file cannot be written,
// the answer carries all of it and does not point to a file.
func TestAdviseKeepsTheWholeAdviceWhenTheOutFileFails(t *testing.T) {
	const cutNote = "the advice is cut, the file at path has all of it"

	advice := strings.Repeat("advice ", 100)
	bin, _ := scriptedClaude(t, "#!/bin/sh\n"+`echo '{"is_error":false,"structured_output":{"verdict":"adjust","advice":"`+advice+`"}}'`+"\n")
	in := start(t, fmt.Sprintf("[advise]\nmode = \"brief\"\nmax_advice_bytes = 500\n\n[explore.bin]\nclaude = %q\n", bin))
	repo := repoWithCommit(t)
	input := api.AdviseInput{Stage: "plan", Question: "q", CallerModel: "claude-sonnet-5-6"}

	out, _ := consult(t, in, api.Scope{ProjectDir: repo, SessionID: "s1"}, input)
	if out.Status != api.AdviseOK || len(out.Advice) != 500 || out.Path == "" || !slices.Contains(out.Notes, cutNote) {
		t.Fatalf("with an out file: %+v, want the advice cut to 500 bytes, a path and the note", out)
	}

	if err := os.RemoveAll(filepath.Join(repo, ".git", outDir)); err != nil {
		t.Fatal(err)
	}

	writeFile(t, filepath.Join(repo, ".git", outDir), "not a directory\n")

	out, _ = consult(t, in, api.Scope{ProjectDir: repo, SessionID: "s1"}, input)
	if out.Status != api.AdviseOK || out.Advice != strings.TrimSpace(advice) || out.Path != "" || slices.Contains(out.Notes, cutNote) {
		t.Errorf("without an out file: %+v, want the whole advice, no path and no note about a file", out)
	}
}
