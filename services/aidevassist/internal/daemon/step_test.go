package daemon

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/record/recordtest"
)

// stepsOf sends one request to the handler of d with a call in its context.
func stepsOf(t *testing.T, d *Daemon, path string, body any) recordtest.Result {
	t.Helper()

	return recordtest.Run(t, func(ctx context.Context) {
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(bodyBytes(t, body))).WithContext(ctx)
		d.Handler().ServeHTTP(httptest.NewRecorder(), req)
	})
}

func TestJournalStepOfExplore(t *testing.T) {
	e := newLoopEnv(t, true)

	got := stepsOf(t, e.d, "/v1/explore", api.ExploreRequest{Scope: api.Scope{ProjectDir: "relative", PID: 9}, Input: api.ExploreInput{Task: "four"}}).Kind("journal")
	if len(got) != 1 || got[0]["error"] != api.CodeBadRequest || got[0]["taskBytes"] != 4.0 || got[0]["pid"] != 9.0 {
		t.Errorf("journal steps = %v", got)
	}
}

func TestAnswerStepOfALoop(t *testing.T) {
	e := newLoopEnv(t, true)

	got := stepsOf(t, e.d, "/v1/delegate/summarize", loopBody(e.repo, "the parser", "a.ts")).Kind("answer")
	if len(got) != 1 || got[0]["text"] != "a summary" || got[0]["ms"] != 0.0 {
		t.Errorf("answer steps = %v", got)
	}

	// A route result has no text of its own.
	if got := stepsOf(t, e.d, "/v1/delegate/run_task", loopBody(e.repo, "the parser")).Kind("answer"); len(got) != 0 {
		t.Errorf("answer steps of a route = %v", got)
	}
}

func TestStepsOfAdvise(t *testing.T) {
	dir := t.TempDir()
	bin, _ := scriptedClaude(t, "#!/bin/sh\ncat >/dev/null\n"+`echo '{"is_error":false,"structured_output":{"verdict":"adjust","advice":"look at main.go"}}'`+"\n")
	writeFile(t, filepath.Join(dir, "config.toml"), withoutRealBinaries(fmt.Sprintf("[advise]\nmode = \"brief\"\n[explore.bin]\nclaude = %q\n", bin)))

	journal := filepath.Join(dir, "advise.jsonl")

	d, err := New(Options{ConfigPath: filepath.Join(dir, "config.toml"), TrustPath: filepath.Join(dir, "trust.json"), AdvisePath: journal})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(d.pool.Close)

	got := stepsOf(t, d, "/v1/delegate/advise", api.DelegateRequest[api.AdviseInput]{Scope: api.Scope{ProjectDir: repoWithCommit(t)}, Input: api.AdviseInput{Stage: "plan", Question: "why?"}})

	if a := got.Kind("answer"); len(a) != 1 || a[0]["text"] != "look at main.go" {
		t.Errorf("answer steps = %v", a)
	}

	if j := got.Kind("journal"); len(j) != 1 || j[0]["stage"] != "plan" || j[0]["verdict"] != "adjust" || j[0]["questionBytes"] != 4.0 {
		t.Errorf("journal steps = %v", j)
	}

	if raw, err := os.ReadFile(journal); err != nil || bytes.Contains(raw, []byte("look at")) || bytes.Contains(raw, []byte("kind")) {
		t.Errorf("journal = %s, %v; want it as before", raw, err)
	}
}
