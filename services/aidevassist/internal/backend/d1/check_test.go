package d1

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var errBlocked = errors.New("egress blocked by secrets: found")

const noulAnswer = `{"model":"m","answers":{"q0":{"type":"noul","noul":0.5}}}`

func TestCheckSeesEveryCallerString(t *testing.T) {
	var (
		calls atomic.Int32
		text  string
	)

	srv := answering(t, `{"model":"m1","answers":{"n":{"type":"noul","noul":0.9},`+
		`"c":{"type":"choice","choice":"b","confidence":0.7},"s":{"type":"score","score":1.5,"confidence":0.6}}}`, &calls, nil)
	defer srv.Close()

	c := &Client{URL: srv.URL, Timeout: time.Second, Model: "jev-preview", Check: func(_ context.Context, s string) error {
		text = s

		return nil
	}}

	if _, _, err := c.Ask(context.Background(), "the \"state\"\nline 2", map[string]Question{
		"n": {Type: "noul", Instructions: "yes?"},
		"c": choiceQuestion(),
		"s": scoreQuestion(),
	}); err != nil {
		t.Fatal(err)
	}

	if want := "the \"state\"\nline 2\nwhich?\na\na: first\nb\nb: second\nyes?\nhow much?\nlow\nmid\nhigh\n"; text != want {
		t.Errorf("checked text = %q, want %q", text, want)
	}

	if calls.Load() != 1 {
		t.Errorf("%d requests, want 1", calls.Load())
	}
}

func TestCheckSeesOnlyUncachedItems(t *testing.T) {
	var (
		calls atomic.Int32
		texts []string
	)

	srv := server(t, nil, &calls)
	defer srv.Close()

	c := &Client{URL: srv.URL, Timeout: time.Second, Check: func(_ context.Context, s string) error {
		texts = append(texts, s)

		return nil
	}}

	for _, items := range [][]string{{"first", "second"}, {"first", "third"}, {"third", "second"}} {
		if _, _, err := c.Score(context.Background(), "the task", "the query", items); err != nil {
			t.Fatal(err)
		}
	}

	if len(texts) != 2 {
		t.Fatalf("%d checks, want 2: the last call is answered from the cache", len(texts))
	}

	if got := texts[1]; strings.Contains(got, "first") || !strings.Contains(got, "h1: third") || !strings.Contains(got, "the task") || !strings.Contains(got, "the query") {
		t.Errorf("second checked text = %q", got)
	}
}

func TestBlockedRequestSendsNothingAndOpensNoCooldown(t *testing.T) {
	var calls atomic.Int32

	srv := answering(t, noulAnswer, &calls, nil)
	defer srv.Close()

	bin, logf := claudeStandIn(t, "", oneAnswer)
	blocked := true
	c := &Client{URL: srv.URL, Timeout: 5 * time.Second, Cooldown: time.Minute, Fallback: true, Claude: decider(bin), ChildModel: childModel, Check: func(context.Context, string) error {
		if blocked {
			return errBlocked
		}

		return nil
	}}

	if _, _, err := c.Score(context.Background(), "t", "q", []string{"a"}); !errors.Is(err, errBlocked) {
		t.Fatalf("err = %v, want the block", err)
	}

	if st := c.Stats(); calls.Load() != 0 || st.Requests != 0 || st.Failures != 0 || st.Misses != 1 {
		t.Errorf("%d requests, stats %+v: want nothing sent, one miss and no failure", calls.Load(), st)
	}

	blocked = false

	if _, _, err := c.Score(context.Background(), "t", "q", []string{"a"}); err != nil {
		t.Fatalf("after the block: %v, want no cooldown and no cached verdict", err)
	}

	if calls.Load() != 1 || len(starts(t, logf)) != 0 {
		t.Errorf("%d requests, %d children: want 1 and 0", calls.Load(), len(starts(t, logf)))
	}
}

// A blocked text must not reach Claude only because the endpoint is down.
func TestBlockAlsoPrecedesTheCooldownFallback(t *testing.T) {
	var calls atomic.Int32

	bin, logf := claudeStandIn(t, "", oneAnswer)
	blocked := false
	c := &Client{URL: refusing(t, http.StatusInternalServerError, "", &calls).URL, Timeout: 5 * time.Second, Cooldown: time.Minute, Fallback: true, Claude: decider(bin), ChildModel: childModel,
		Check: func(context.Context, string) error {
			if blocked {
				return errBlocked
			}

			return nil
		}}

	steps := []struct {
		blocked  bool
		children int
	}{{false, 1}, {true, 1}, {false, 2}}

	for i, step := range steps {
		blocked = step.blocked

		if _, _, err := c.Ask(context.Background(), "s", yesNo); errors.Is(err, errBlocked) != step.blocked || (err != nil) != step.blocked {
			t.Fatalf("step %d: err = %v", i, err)
		}

		if n := len(starts(t, logf)); n != step.children {
			t.Errorf("step %d: %d children, want %d", i, n, step.children)
		}
	}

	if calls.Load() != 1 {
		t.Errorf("%d requests, want 1", calls.Load())
	}
}

func TestCooldownWithoutFallbackChecksNothing(t *testing.T) {
	var calls, checks atomic.Int32

	c := &Client{URL: refusing(t, http.StatusInternalServerError, "", &calls).URL, Timeout: time.Second, Cooldown: time.Minute, Check: func(context.Context, string) error {
		checks.Add(1)

		return nil
	}}

	if _, _, err := c.Ask(context.Background(), "s", yesNo); err == nil {
		t.Fatal("want an error")
	}

	if _, _, err := c.Ask(context.Background(), "s", yesNo); !errors.Is(err, ErrCoolingDown) {
		t.Fatalf("err = %v, want ErrCoolingDown", err)
	}

	if checks.Load() != 1 {
		t.Errorf("%d checks, want 1", checks.Load())
	}
}

func TestClaudeBackendIsNotChecked(t *testing.T) {
	bin, _ := claudeStandIn(t, "", oneAnswer)
	c := &Client{Timeout: 5 * time.Second, Backend: BackendClaudeP, Claude: decider(bin), ChildModel: childModel, Check: func(context.Context, string) error { return errBlocked }}

	if _, _, err := c.Ask(context.Background(), "s", yesNo); err != nil {
		t.Errorf("err = %v, want claude's answer", err)
	}
}

func TestSlowCheckEndsWithTheTimeout(t *testing.T) {
	var calls atomic.Int32

	srv := answering(t, noulAnswer, &calls, nil)
	defer srv.Close()

	c := &Client{URL: srv.URL, Timeout: 50 * time.Millisecond, Cooldown: time.Minute, Check: func(ctx context.Context, _ string) error {
		<-ctx.Done()

		return errBlocked
	}}

	begin := time.Now()

	if _, _, err := c.Ask(context.Background(), "s", yesNo); !errors.Is(err, errBlocked) || time.Since(begin) > 5*time.Second {
		t.Fatalf("err = %v after %v, want the block in time", err, time.Since(begin))
	}

	// The slow check opened no cooldown.
	c.Check, c.Timeout = nil, time.Second

	if _, _, err := c.Ask(context.Background(), "s", yesNo); err != nil || calls.Load() != 1 {
		t.Errorf("err = %v, %d requests, want an answer to the second call only", err, calls.Load())
	}
}

func TestCanceledCallerGetsItsOwnError(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	c := &Client{URL: "http://127.0.0.1:1", Timeout: time.Second, Check: func(context.Context, string) error {
		cancel()

		return errBlocked
	}}

	if _, _, err := c.Ask(ctx, "s", yesNo); !errors.Is(err, context.Canceled) || errors.Is(err, errBlocked) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

func TestClearChecksATextWithoutARequest(t *testing.T) {
	var calls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer srv.Close()

	var seen []string

	block := errors.New("blocked")
	c := &Client{URL: srv.URL, Timeout: time.Second, Check: func(_ context.Context, s string) error {
		seen = append(seen, s)

		if strings.Contains(s, "secret") {
			return block
		}

		return nil
	}}

	if err := c.Clear(context.Background(), "plain text"); err != nil {
		t.Errorf("Clear = %v, want nil", err)
	}

	if err := c.Clear(context.Background(), "a secret"); !errors.Is(err, block) {
		t.Errorf("Clear = %v, want the block", err)
	}

	if len(seen) != 2 || seen[0] != "plain text" || calls.Load() != 0 {
		t.Errorf("seen = %q, requests = %d, want both texts and no request", seen, calls.Load())
	}

	// Without a check, and with claude_p as backend, nothing leaves for the endpoint: nothing to clear.
	if err := (&Client{URL: srv.URL}).Clear(context.Background(), "a secret"); err != nil {
		t.Errorf("no check: Clear = %v", err)
	}

	local := &Client{Backend: BackendClaudeP, Check: func(context.Context, string) error { return block }}
	if err := local.Clear(context.Background(), "a secret"); err != nil {
		t.Errorf("claude_p: Clear = %v", err)
	}
}
