package d1

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/claudep"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/sched"
)

// claudeStandIn writes a claude stand-in that logs pid=<pid> per start, reads its stdin, runs
// delay (a shell command, may be empty) and prints an envelope whose structured_output holds
// answers.
func claudeStandIn(t *testing.T, delay, answers string) (bin, logf string) {
	t.Helper()

	dir := t.TempDir()
	bin, logf = filepath.Join(dir, "claude"), filepath.Join(dir, "log")
	script := "#!/bin/sh\necho \"pid=$$\" >> " + logf + "\ncat > /dev/null\n" + delay + "\n" +
		"printf '%s' '{\"is_error\":false,\"result\":\"\",\"structured_output\":{\"answers\":" + answers + "}}'\n"

	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	return bin, logf
}

// starts returns the pids of the children the stand-in logged.
func starts(t *testing.T, logf string) []int {
	t.Helper()

	raw, err := os.ReadFile(logf)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		t.Fatal(err)
	}

	var pids []int

	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		if v, ok := strings.CutPrefix(line, "pid="); ok {
			pid, _ := strconv.Atoi(v)
			pids = append(pids, pid)
		}
	}

	return pids
}

func gone(t *testing.T, pid int) {
	t.Helper()

	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("child %d still runs (%v)", pid, err)
	}
}

const childModel = "claude-haiku-5-5"

func decider(bin string) *claudep.Runner {
	return &claudep.Runner{Bin: bin, Model: childModel, Limit: sched.New(2), Grace: 200 * time.Millisecond}
}

const (
	twoAnswers = `{"q0":{"type":"noul","noul":0.95},"q1":{"type":"noul","noul":0.2}}`
	oneAnswer  = `{"q0":{"type":"noul","noul":0.95}}`
)

func TestStatusErrorKeepsTheOldMessage(t *testing.T) {
	if got := (&StatusError{Code: 503}).Error(); got != "decision model: status 503" {
		t.Fatalf("message = %q", got)
	}
}

func TestClaudeBackendScoresWithoutTheEndpoint(t *testing.T) {
	var calls atomic.Int32

	srv := server(t, nil, &calls)
	defer srv.Close()

	bin, logf := claudeStandIn(t, "", twoAnswers)
	c := &Client{URL: srv.URL, Timeout: 5 * time.Second, Backend: BackendClaudeP, Claude: decider(bin), ChildModel: childModel}

	got, _, err := c.Score(context.Background(), "task", "query", []string{"a", "b"})
	if err != nil || len(got) != 2 || got[0] != 0.9994 || got[1] != 0.0303 {
		t.Fatalf("scores %v, err %v: want the calibrated 0.9994 and 0.0303", got, err)
	}

	if calls.Load() != 0 {
		t.Errorf("%d HTTP requests, want none", calls.Load())
	}

	if n := len(starts(t, logf)); n != 1 {
		t.Errorf("%d children, want 1", n)
	}

	if st := c.Stats(); st.Requests != 1 || st.Failures != 0 {
		t.Errorf("stats = %+v", st)
	}
}

func TestClaudeBackendRejectsInvalidAnswersAndCoolsDown(t *testing.T) {
	bin, logf := claudeStandIn(t, "", `{"q0":{"type":"noul","noul":1.5}}`)
	c := &Client{Timeout: 5 * time.Second, Cooldown: time.Minute, Backend: BackendClaudeP, Claude: decider(bin), ChildModel: childModel}

	_, _, err := c.Score(context.Background(), "t", "q", []string{"a"})
	if err == nil || !strings.Contains(err.Error(), "decision model (claude_p): no valid noul answer for q0") {
		t.Fatalf("err = %v", err)
	}

	if st := c.Stats(); st.Failures != 1 {
		t.Errorf("stats = %+v, want one failure", st)
	}

	if _, _, err := c.Score(context.Background(), "t", "q", []string{"b"}); !errors.Is(err, ErrCoolingDown) {
		t.Errorf("second call: err = %v, want ErrCoolingDown", err)
	}

	if n := len(starts(t, logf)); n != 1 {
		t.Errorf("%d children, want 1 (cooldown)", n)
	}
}

func TestClaudeBackendCachesByTheClaudeModel(t *testing.T) {
	bin, logf := claudeStandIn(t, "", oneAnswer)
	c := &Client{Timeout: 5 * time.Second, Model: "jev-latest", Backend: BackendClaudeP, Claude: decider(bin), ChildModel: childModel}

	for range 2 {
		got, _, err := c.Score(context.Background(), "t", "q", []string{"a"})
		if err != nil || got[0] != 0.9994 {
			t.Fatalf("scores %v, err %v", got, err)
		}
	}

	if n := len(starts(t, logf)); n != 1 {
		t.Errorf("%d children, want 1: the second call must come from the cache", n)
	}

	if st := c.Stats(); st.Hits != 1 || st.Requests != 1 {
		t.Errorf("stats = %+v", st)
	}

	c.mu.Lock()
	model := c.model
	c.mu.Unlock()

	if model != childModel {
		t.Errorf("answering model = %q, want decide.claude_p.model", model)
	}
}

func TestClaudeBackendIsBoundByTimeout(t *testing.T) {
	bin, logf := claudeStandIn(t, "sleep 30", oneAnswer)
	c := &Client{Timeout: 300 * time.Millisecond, Backend: BackendClaudeP, Claude: decider(bin), ChildModel: childModel}

	start := time.Now()

	_, _, err := c.Score(context.Background(), "t", "q", []string{"a"})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 3*time.Second {
		t.Fatalf("err = %v after %v, want a deadline error", err, time.Since(start))
	}

	for _, pid := range starts(t, logf) {
		gone(t, pid)
	}
}

func TestFallbackAnswersStatusErrors(t *testing.T) {
	for _, code := range []int{http.StatusInternalServerError, http.StatusNotFound} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			var calls atomic.Int32

			srv := refusing(t, code, "", &calls)

			bin, logf := claudeStandIn(t, "", oneAnswer)
			c := &Client{URL: srv.URL, Timeout: 5 * time.Second, Fallback: true, Claude: decider(bin), ChildModel: childModel}

			got, _, err := c.Score(context.Background(), "t", "q", []string{"a"})
			if err != nil || got[0] != 0.9994 {
				t.Fatalf("scores %v, err %v: want Claude's answer", got, err)
			}

			if calls.Load() != 1 || len(starts(t, logf)) != 1 {
				t.Errorf("HTTP %d, children %d: want 1 and 1", calls.Load(), len(starts(t, logf)))
			}

			if st := c.Stats(); st.Requests != 1 || st.Failures != 1 {
				t.Errorf("stats = %+v, want one request and the endpoint's failure", st)
			}
		})
	}
}

func TestFallbackAnswersDuringAStatusCooldown(t *testing.T) {
	var calls atomic.Int32

	srv := refusing(t, http.StatusInternalServerError, "", &calls)

	bin, logf := claudeStandIn(t, "", oneAnswer)
	c := &Client{URL: srv.URL, Timeout: 5 * time.Second, Cooldown: time.Minute, Fallback: true, Claude: decider(bin), ChildModel: childModel}

	for _, item := range []string{"a", "b"} {
		got, _, err := c.Score(context.Background(), "t", "q", []string{item})
		if err != nil || got[0] != 0.9994 {
			t.Fatalf("item %s: scores %v, err %v", item, got, err)
		}
	}

	if calls.Load() != 1 {
		t.Errorf("%d HTTP requests, want 1: the cooldown keeps the endpoint closed", calls.Load())
	}

	if n := len(starts(t, logf)); n != 2 {
		t.Errorf("%d children, want 2", n)
	}

	if st := c.Stats(); st.Requests != 2 {
		t.Errorf("stats = %+v, want 2 requests (the cooldown fallback counts)", st)
	}
}

func TestFallbackLeavesOtherFailuresAlone(t *testing.T) {
	hang := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	defer hang.Close()

	malformed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("nope")) }))
	defer malformed.Close()

	cases := map[string]struct {
		url     string
		timeout time.Duration
	}{
		"timeout":       {hang.URL, 100 * time.Millisecond},
		"refused":       {"http://127.0.0.1:1", time.Second},
		"malformed 2xx": {malformed.URL, time.Second},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			bin, logf := claudeStandIn(t, "", oneAnswer)
			c := &Client{URL: tc.url, Timeout: tc.timeout, Cooldown: time.Minute, Fallback: true, Claude: decider(bin), ChildModel: childModel}

			if _, _, err := c.Score(context.Background(), "t", "q", []string{"a"}); err == nil {
				t.Fatal("want an error")
			}

			if _, _, err := c.Score(context.Background(), "t", "q", []string{"b"}); !errors.Is(err, ErrCoolingDown) {
				t.Errorf("second call: err = %v, want ErrCoolingDown", err)
			}

			if n := len(starts(t, logf)); n != 0 {
				t.Errorf("%d children, want none", n)
			}
		})
	}
}

func TestWithoutFallbackTheStatusErrorStays(t *testing.T) {
	var calls atomic.Int32

	srv := refusing(t, http.StatusInternalServerError, "", &calls)

	bin, logf := claudeStandIn(t, "", oneAnswer)
	c := &Client{URL: srv.URL, Timeout: time.Second, Claude: decider(bin), ChildModel: childModel}

	_, _, err := c.Score(context.Background(), "t", "q", []string{"a"})
	if err == nil || err.Error() != "decision model: status 500" {
		t.Fatalf("err = %v, want the old message", err)
	}

	var se *StatusError
	if !errors.As(err, &se) || se.Code != http.StatusInternalServerError {
		t.Errorf("err %v is no *StatusError with code 500", err)
	}

	if n := len(starts(t, logf)); n != 0 {
		t.Errorf("%d children, want none", n)
	}
}

func TestFallbackGetsOnlyTheTimeLeft(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)

		time.Sleep(250 * time.Millisecond)
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	bin, logf := claudeStandIn(t, "sleep 0.3", oneAnswer)
	c := &Client{URL: srv.URL, Timeout: 400 * time.Millisecond, Fallback: true, Claude: decider(bin), ChildModel: childModel}

	start := time.Now()

	_, _, err := c.Score(context.Background(), "t", "q", []string{"a"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want a deadline error: the endpoint used 250 of 400 ms", err)
	}

	if time.Since(start) > 2*time.Second {
		t.Errorf("took %v", time.Since(start))
	}

	for _, pid := range starts(t, logf) {
		gone(t, pid)
	}
}

func TestFallbackFailureOpensItsOwnCooldown(t *testing.T) {
	var calls atomic.Int32

	srv := refusing(t, http.StatusInternalServerError, "", &calls)

	dir := t.TempDir()
	bin, logf := filepath.Join(dir, "claude"), filepath.Join(dir, "log")
	script := "#!/bin/sh\necho \"pid=$$\" >> " + logf + "\ncat > /dev/null\nexit 1\n"

	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	c := &Client{URL: srv.URL, Timeout: 5 * time.Second, Cooldown: time.Minute, Fallback: true, Claude: decider(bin), ChildModel: childModel}

	for _, item := range []string{"a", "b", "c"} {
		if _, _, err := c.Score(context.Background(), "t", "q", []string{item}); err == nil {
			t.Fatalf("item %s: want an error", item)
		}
	}

	if n := len(starts(t, logf)); n != 1 {
		t.Errorf("%d children, want 1: the failed fallback keeps claude closed for the cooldown", n)
	}

	if calls.Load() != 1 {
		t.Errorf("%d HTTP requests, want 1", calls.Load())
	}
}

func TestAskClaudeBackend(t *testing.T) {
	bin, logf := claudeStandIn(t, "", `{"q0":{"type":"score","score":1.2,"confidence":0.6,"probabilities":{"0":0.2,"1":0.2,"2":0.6}}}`)
	c := &Client{Timeout: 5 * time.Second, Backend: BackendClaudeP, Claude: decider(bin), ChildModel: childModel}

	model, answers, err := c.Ask(context.Background(), "a text", map[string]Question{
		"q0": {Type: "score", Instructions: "how much?", Levels: []string{"low", "mid", "high"}},
	})
	if err != nil || model != childModel {
		t.Fatalf("model %q, err %v", model, err)
	}

	a := answers["q0"]
	if a.Type != "score" || a.Score == nil || *a.Score != 1.4 || a.Confidence == nil || *a.Confidence != 0.6 {
		t.Errorf("answer = %+v, want the normalized score 1.4", a)
	}

	if len(a.Legend) != 3 || a.Legend["0"] != "low" || a.Legend["2"] != "high" {
		t.Errorf("legend = %v", a.Legend)
	}

	if n := len(starts(t, logf)); n != 1 {
		t.Errorf("%d children, want 1", n)
	}

	if st := c.Stats(); st.Requests != 1 || st.Hits != 0 || st.Misses != 0 {
		t.Errorf("stats = %+v", st)
	}
}

// tooLong reports whether err is the refusal of a long state by claude_p.
func tooLong(err error) bool {
	var e *StateTooLongError

	return errors.As(err, &e) && e.Backend == BackendClaudeP
}

// longState has n two-byte characters, so that a limit counted in bytes would show.
func longState(n int) string { return strings.Repeat("ä", n) }

func TestClaudeBackendRefusesAStateOverTheLimit(t *testing.T) {
	bin, logf := claudeStandIn(t, "", oneAnswer)
	c := &Client{Timeout: 10 * time.Second, Cooldown: time.Minute, Backend: BackendClaudeP, Claude: decider(bin), ChildModel: childModel}

	_, _, err := c.Ask(context.Background(), longState(MaxStateRunes+1), yesNo)
	if !tooLong(err) || !strings.Contains(err.Error(), "150000") {
		t.Fatalf("err = %v, want a StateTooLongError of claude_p naming 150000", err)
	}

	if n := len(starts(t, logf)); n != 0 || c.Stats() != (Stats{}) {
		t.Errorf("%d children, stats %+v: want nothing asked and nothing counted", n, c.Stats())
	}

	for name, state := range map[string]string{"short": "s", "at the limit": longState(MaxStateRunes)} {
		if _, _, err := c.Ask(context.Background(), state, yesNo); err != nil {
			t.Errorf("%s: err = %v, want an answer: the refusal opens no cooldown", name, err)
		}
	}

	if n := len(starts(t, logf)); n != 2 {
		t.Errorf("%d children, want one per answered state", n)
	}
}

// The answer to the same input does not depend on the state of the backend.
func TestClaudeBackendRefusesALongStateDuringTheCooldown(t *testing.T) {
	bin, logf := claudeStandIn(t, "", `{"q0":{"type":"noul","noul":1.5}}`)
	c := &Client{Timeout: 10 * time.Second, Cooldown: time.Minute, Backend: BackendClaudeP, Claude: decider(bin), ChildModel: childModel}

	if _, _, err := c.Ask(context.Background(), "s", yesNo); err == nil {
		t.Fatal("want an error for the invalid answer")
	}

	if _, _, err := c.Ask(context.Background(), "s", yesNo); !errors.Is(err, ErrCoolingDown) {
		t.Fatalf("short state: err = %v, want ErrCoolingDown", err)
	}

	if _, _, err := c.Ask(context.Background(), longState(MaxStateRunes+1), yesNo); !tooLong(err) {
		t.Errorf("long state: err = %v, want a StateTooLongError of claude_p", err)
	}

	if n := len(starts(t, logf)); n != 1 {
		t.Errorf("%d children, want 1", n)
	}
}

func TestFallbackDoesNotStepInForALongState(t *testing.T) {
	var calls, checks atomic.Int32

	srv := refusing(t, http.StatusInternalServerError, "", &calls)

	bin, logf := claudeStandIn(t, "", oneAnswer)
	c := &Client{URL: srv.URL, Timeout: 10 * time.Second, Cooldown: time.Minute, Fallback: true, Claude: decider(bin), ChildModel: childModel, Check: func(context.Context, string) error {
		checks.Add(1)

		return nil
	}}

	counts := func(step string, wantCalls, wantChecks int32, wantChildren int) {
		t.Helper()

		if n := len(starts(t, logf)); calls.Load() != wantCalls || checks.Load() != wantChecks || n != wantChildren {
			t.Errorf("%s: %d requests, %d checks, %d children; want %d, %d, %d", step, calls.Load(), checks.Load(), n, wantCalls, wantChecks, wantChildren)
		}
	}

	_, _, err := c.Ask(context.Background(), longState(MaxStateRunes+1), yesNo)

	var se *StatusError
	if !errors.As(err, &se) || se.Code != http.StatusInternalServerError {
		t.Fatalf("err = %v, want the endpoint's status 500", err)
	}

	counts("endpoint error", 1, 1, 0)

	if _, _, err := c.Ask(context.Background(), longState(MaxStateRunes+1), yesNo); !errors.Is(err, ErrCoolingDown) {
		t.Fatalf("during the cooldown: err = %v, want ErrCoolingDown", err)
	}

	counts("cooldown", 1, 1, 0)

	// The fallback has no cooldown of its own: a short state is still answered by Claude.
	if _, _, err := c.Ask(context.Background(), "s", yesNo); err != nil {
		t.Fatalf("short state: err = %v, want Claude's answer", err)
	}

	counts("short state", 1, 2, 1)

	if st := c.Stats(); st.Requests != 2 || st.Failures != 1 {
		t.Errorf("stats = %+v, want 2 requests and the endpoint's failure", st)
	}
}

// The endpoint has its own size rule, so a long state reaches it in full.
func TestEndpointGetsALongStateInFull(t *testing.T) {
	for name, fallback := range map[string]bool{"without fallback": false, "with fallback": true} {
		t.Run(name, func(t *testing.T) {
			var (
				calls atomic.Int32
				raw   []byte
			)

			srv := answering(t, noulAnswer, &calls, &raw)
			defer srv.Close()

			bin, logf := claudeStandIn(t, "", oneAnswer)
			c := &Client{URL: srv.URL, Timeout: 10 * time.Second, Fallback: fallback, Claude: decider(bin), ChildModel: childModel}
			state := longState(MaxStateRunes + 1)

			if _, _, err := c.Ask(context.Background(), state, yesNo); err != nil {
				t.Fatal(err)
			}

			var sent struct{ State string }
			if err := json.Unmarshal(raw, &sent); err != nil {
				t.Fatal(err)
			}

			if sent.State != state {
				t.Errorf("the endpoint got %d bytes, want %d", len(sent.State), len(state))
			}

			if n := len(starts(t, logf)); calls.Load() != 1 || n != 0 {
				t.Errorf("%d requests, %d children, want 1 and 0", calls.Load(), n)
			}
		})
	}
}

func TestClaudeChildGetsTheWholeState(t *testing.T) {
	dir := t.TempDir()
	bin, stdin := filepath.Join(dir, "claude"), filepath.Join(dir, "stdin")
	script := "#!/bin/sh\ncat > " + stdin + "\nprintf '%s' '{\"is_error\":false,\"result\":\"\",\"structured_output\":{\"answers\":" + oneAnswer + "}}'\n"

	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	c := &Client{Timeout: 10 * time.Second, Backend: BackendClaudeP, Claude: decider(bin), ChildModel: childModel}
	state := longState(MaxStateRunes)

	if _, _, err := c.Ask(context.Background(), state, yesNo); err != nil {
		t.Fatal(err)
	}

	got, err := os.ReadFile(stdin)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.HasPrefix(string(got), "Text:\n"+state+"\n\nQuestions (JSON):\n") || strings.Contains(string(got), "characters omitted") {
		t.Errorf("the child got %d bytes without the whole state of %d bytes", len(got), len(state))
	}
}

// A decision that got no child slot in time says nothing about claude: no cooldown, no failure.
func TestSlotWaitTimeoutDoesNotCoolTheClaudeBackendDown(t *testing.T) {
	bin, logf := claudeStandIn(t, "", oneAnswer)
	r := decider(bin)
	r.Limit = sched.New(1)
	c := &Client{Timeout: 100 * time.Millisecond, Cooldown: time.Minute, Backend: BackendClaudeP, Claude: r, ChildModel: childModel}

	release, err := r.Limit.Acquire(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := c.Score(context.Background(), "t", "q", []string{"a"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("no free slot: err = %v, want the deadline", err)
	}

	release()

	c.Timeout = 5 * time.Second

	got, _, err := c.Score(context.Background(), "t", "q", []string{"a"})
	if err != nil || got[0] != 0.9994 {
		t.Fatalf("after the slot is free: scores %v, err %v; want an answer, not a cooldown", got, err)
	}

	if st := c.Stats(); st.Failures != 0 || len(starts(t, logf)) != 1 {
		t.Errorf("stats = %+v, children %d: want no failure and one child", st, len(starts(t, logf)))
	}
}

// The same for Claude stepping in for the endpoint: the fallback stays open.
func TestSlotWaitTimeoutDoesNotCloseTheFallback(t *testing.T) {
	var calls atomic.Int32

	srv := refusing(t, http.StatusInternalServerError, "", &calls)

	bin, logf := claudeStandIn(t, "", oneAnswer)
	r := decider(bin)
	r.Limit = sched.New(1)
	c := &Client{URL: srv.URL, Timeout: 200 * time.Millisecond, Cooldown: time.Minute, Fallback: true, Claude: r, ChildModel: childModel}

	release, err := r.Limit.Acquire(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := c.Score(context.Background(), "t", "q", []string{"a"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("no free slot: err = %v, want the deadline", err)
	}

	release()

	c.Timeout = 5 * time.Second

	got, _, err := c.Score(context.Background(), "t", "q", []string{"a"})
	if err != nil || got[0] != 0.9994 {
		t.Fatalf("after the slot is free: scores %v, err %v; want Claude's answer, not a cooldown", got, err)
	}

	if st := c.Stats(); st.Failures != 1 || len(starts(t, logf)) != 1 {
		t.Errorf("stats = %+v, children %d: want the endpoint's failure only and one child", st, len(starts(t, logf)))
	}
}
