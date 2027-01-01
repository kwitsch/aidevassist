package d1

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/egress"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/obs"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/record/recordtest"
)

// fakeChild answers every decision with oneAnswer and keeps what it got.
type fakeChild struct {
	calls atomic.Int32
	user  string
	left  time.Duration
}

func (f *fakeChild) Structured(ctx context.Context, _, user string, _ []byte) (json.RawMessage, error) {
	f.calls.Add(1)
	f.user = user

	if d, ok := ctx.Deadline(); ok {
		f.left = time.Until(d)
	}

	return json.RawMessage(`{"answers":` + oneAnswer + `}`), nil
}

type textCheck = func(context.Context, string) error

// opencodeClients are a client whose backend is opencode, and one whose loopback endpoint fails so
// that opencode steps in.
func opencodeClients(t *testing.T, child Child, check textCheck) map[string]*Client {
	t.Helper()

	var calls atomic.Int32

	return map[string]*Client{
		"backend": {Timeout: 5 * time.Second, Cooldown: time.Minute, Backend: BackendOpencode, Claude: child, ChildModel: "acme/d", ChildBackend: BackendOpencode, ChildCheck: check},
		"fallback": {URL: refusing(t, http.StatusInternalServerError, "", &calls).URL, Timeout: 5 * time.Second, Cooldown: time.Minute, Fallback: true,
			Claude: child, ChildModel: "acme/d", ChildBackend: BackendOpencode, ChildCheck: check},
	}
}

func pass(context.Context, string) error { return nil }

func TestOpencodeAnswersADecision(t *testing.T) {
	for name, c := range opencodeClients(t, &fakeChild{}, pass) {
		var (
			model string
			err   error
		)

		steps := recordtest.Run(t, func(ctx context.Context) { model, _, err = c.Ask(ctx, "s", yesNo) }).Kind("decision")

		want := map[string]string{"backend": "opencode_run", "fallback": "fallback"}[name]
		if err != nil || model != "acme/d" || len(steps) != 1 || steps[0]["backend"] != want {
			t.Errorf("%s: model %q, err %v, steps %v", name, model, err, steps)
		}
	}
}

func TestTheCheckSeesTheRawTextAndTheIds(t *testing.T) {
	for name := range opencodeClients(t, nil, nil) {
		var seen string

		c := opencodeClients(t, &fakeChild{}, func(_ context.Context, text string) error { seen = text; return nil })[name]

		if _, _, err := c.Ask(context.Background(), "the \"state\"", map[string]Question{"q0": {Type: "noul", Instructions: "one\ntwo"}}); err != nil {
			t.Fatal(err)
		}

		if want := "the \"state\"\none\ntwo\nq0\n"; seen != want {
			t.Errorf("%s: checked %q, want %q", name, seen, want)
		}
	}
}

func TestABlockedDecisionOpensNoCooldown(t *testing.T) {
	for _, name := range []string{"backend", "fallback"} {
		blocked, child := true, &fakeChild{}
		c := opencodeClients(t, child, func(context.Context, string) error {
			if blocked {
				return &egress.Blocked{Check: "secrets", Reason: "found"}
			}

			return nil
		})[name]

		var err error

		steps := recordtest.Run(t, func(ctx context.Context) { _, _, err = c.Ask(ctx, "s", yesNo) }).Kind("decision")

		var block *egress.Blocked
		if !errors.As(err, &block) || child.calls.Load() != 0 {
			t.Fatalf("%s: err = %v, %d children", name, err, child.calls.Load())
		}

		// The step names who was asked before, and a blocked backend counts no request.
		if name == "backend" && (steps[0]["backend"] != nil || c.Stats() != (Stats{})) {
			t.Errorf("backend: step %v, stats %+v", steps[0], c.Stats())
		}

		if name == "fallback" && (steps[0]["backend"] != "endpoint" || c.Stats().Failures != 1) {
			t.Errorf("fallback: step %v, stats %+v", steps[0], c.Stats())
		}

		blocked = false

		if _, _, err := c.Ask(context.Background(), "s", yesNo); err != nil || child.calls.Load() != 1 {
			t.Errorf("%s: after the block: %v, %d children", name, err, child.calls.Load())
		}
	}
}

// scannedToken has the shape of an npm token. It is put together at run time, so that no scanner
// flags this file.
var scannedToken = "np" + "m_" + "aB3dE5fG7hJ9kL1mN2pQ4rS6tU8vW0xY2zA4"

// realGate is a gate over the real secret scanner.
func realGate(t *testing.T) *egress.Gate {
	t.Helper()

	scanner, err := egress.SecretScanner()
	if err != nil {
		t.Fatal(err)
	}

	return &egress.Gate{Scanner: scanner, Audit: obs.Open(filepath.Join(t.TempDir(), "audit.jsonl")), Model: "acme/d"}
}

// The questions reach the child as JSON, where \n in front of a token hides it from a \b rule.
func TestTheRealScannerFindsATokenOnTheSecondLineOfAQuestion(t *testing.T) {
	gate := realGate(t)
	child := &fakeChild{}

	for name, c := range opencodeClients(t, child, gate.CheckText) {
		_, _, err := c.Ask(context.Background(), "s", map[string]Question{"q0": {Type: "noul", Instructions: "Is this fine?\n" + scannedToken}})

		var block *egress.Blocked
		if !errors.As(err, &block) || block.Check != "secrets" || child.calls.Load() != 0 {
			t.Errorf("%s: err = %v, %d children", name, err, child.calls.Load())
		}
	}
}

// The token rules need a space, a quote, a semicolon or the end of the line after a token, so
// nothing may be appended to an option name or a question id in the checked text.
func TestTheRealScannerFindsATokenUsedAsANameOrAnID(t *testing.T) {
	gate := realGate(t)
	option := map[string]Question{"q0": {Type: "choice", Instructions: "which?", Options: map[string]string{scannedToken: "first option", "b": "second"}}}
	id := map[string]Question{scannedToken: {Type: "noul", Instructions: "yes?"}}
	child := &fakeChild{}

	var calls atomic.Int32

	srv := answering(t, noulAnswer, &calls, nil)
	defer srv.Close()

	opencode := opencodeClients(t, child, gate.CheckText)
	endpoint := &Client{URL: srv.URL, Timeout: 5 * time.Second, Check: gate.CheckText}

	for name, c := range map[string]struct {
		client    *Client
		questions map[string]Question
	}{
		"backend, option name":  {opencode["backend"], option},
		"fallback, option name": {opencode["fallback"], option},
		"endpoint, option name": {endpoint, option},
		"backend, id":           {opencode["backend"], id},
	} {
		_, _, err := c.client.Ask(context.Background(), "s", c.questions)

		var block *egress.Blocked
		if !errors.As(err, &block) || block.Check != "secrets" || child.calls.Load() != 0 || calls.Load() != 0 {
			t.Errorf("%s: err = %v, %d children, %d requests", name, err, child.calls.Load(), calls.Load())
		}
	}
}

// The generic rules need the keyword and the value joined, as the name and the description of an
// option are for the reader of the question.
func TestTheRealScannerFindsAValueDescribingItsName(t *testing.T) {
	gate := realGate(t)
	// Put together at run time, like scannedToken, and kept apart from its name in this source.
	name := "password"
	value := "q7Rm" + "Z2vT9LpX" + "c4WnB8sD" + "f3Hj"
	questions := map[string]Question{"q0": {Type: "choice", Instructions: "which?", Options: map[string]string{name: value, "b": "second"}}}
	child := &fakeChild{}

	var calls atomic.Int32

	srv := answering(t, noulAnswer, &calls, nil)
	defer srv.Close()

	clients := opencodeClients(t, child, gate.CheckText)
	clients["endpoint"] = &Client{URL: srv.URL, Timeout: 5 * time.Second, Check: gate.CheckText}

	for name, c := range clients {
		children, requests := child.calls.Load(), calls.Load()
		_, _, err := c.Ask(context.Background(), "s", questions)

		var block *egress.Blocked
		if !errors.As(err, &block) || block.Check != "secrets" || child.calls.Load() != children || calls.Load() != requests {
			t.Errorf("%s: err = %v, %d children, %d requests", name, err, child.calls.Load()-children, calls.Load()-requests)
		}
	}
}

func TestTheScanTakesNoTimeFromTheChild(t *testing.T) {
	for _, name := range []string{"backend", "fallback"} {
		child := &fakeChild{}
		c := opencodeClients(t, child, func(context.Context, string) error { time.Sleep(700 * time.Millisecond); return nil })[name]
		c.Timeout = time.Second

		if _, _, err := c.Ask(context.Background(), "s", yesNo); err != nil || child.left < 700*time.Millisecond {
			t.Errorf("%s: err = %v, %v left for the child", name, err, child.left)
		}
	}
}

func TestAScanOverTheTimeoutIsABlock(t *testing.T) {
	for _, name := range []string{"backend", "fallback"} {
		child, slow := &fakeChild{}, true
		c := opencodeClients(t, child, func(ctx context.Context, _ string) error {
			if !slow {
				return nil
			}

			<-ctx.Done()

			return &egress.Blocked{Check: "secrets", Reason: "the secret scan failed"}
		})[name]
		c.Timeout = 200 * time.Millisecond

		var block *egress.Blocked
		if _, _, err := c.Ask(context.Background(), "s", yesNo); !errors.As(err, &block) {
			t.Fatalf("%s: err = %v, want the block", name, err)
		}

		slow = false

		if _, _, err := c.Ask(context.Background(), "s", yesNo); err != nil || child.calls.Load() != 1 {
			t.Errorf("%s: after the slow scan: %v", name, err)
		}
	}
}

func TestOpencodeNeedsAScan(t *testing.T) {
	child := &fakeChild{}

	for name, c := range opencodeClients(t, child, nil) {
		if _, _, err := c.Ask(context.Background(), "s", yesNo); err == nil || !strings.Contains(err.Error(), "no secret scan is set") || child.calls.Load() != 0 {
			t.Errorf("%s: Ask = %v, %d children", name, err, child.calls.Load())
		}

		if err := c.Clear(context.Background(), "s"); err == nil {
			t.Errorf("%s: Clear passed without a scan", name)
		}
	}
}

func TestClaudeRunsNoChildCheck(t *testing.T) {
	for name, c := range opencodeClients(t, &fakeChild{}, func(context.Context, string) error { return errBlocked }) {
		c.ChildBackend = BackendClaudeP
		if name == "backend" {
			c.Backend = BackendClaudeP
		}

		if _, _, err := c.Ask(context.Background(), "s", yesNo); err != nil {
			t.Errorf("%s: err = %v", name, err)
		}

		if err := c.Clear(context.Background(), "s"); err != nil {
			t.Errorf("%s: Clear = %v", name, err)
		}
	}
}

func TestClearRunsBothChecks(t *testing.T) {
	both := opencodeClients(t, &fakeChild{}, func(_ context.Context, text string) error {
		if strings.Contains(text, "child") {
			return errors.New("blocked for the child")
		}

		return nil
	})["fallback"]
	both.Check = func(_ context.Context, text string) error {
		if strings.Contains(text, "endpoint") {
			return errors.New("blocked for the endpoint")
		}

		return nil
	}

	for text, want := range map[string]string{"endpoint child": "blocked for the endpoint", "child": "blocked for the child", "plain": ""} {
		if err := both.Clear(context.Background(), text); (err == nil) != (want == "") || (err != nil && err.Error() != want) {
			t.Errorf("%s: Clear = %v, want %q", text, err, want)
		}
	}
}

func TestOpencodeTextsNameTheBackend(t *testing.T) {
	c := opencodeClients(t, &fakeChild{}, pass)["backend"]

	_, _, err := c.Ask(context.Background(), longState(MaxStateRunes+1), yesNo)

	var long *StateTooLongError
	if !errors.As(err, &long) || long.Backend != "opencode_run" || err.Error() != "decision model (opencode_run): the text is longer than 150000 characters" {
		t.Errorf("long state: %v", err)
	}

	if _, _, err := c.Ask(context.Background(), "s", map[string]Question{"q0": {Type: "other"}}); err == nil || !strings.HasPrefix(err.Error(), "decision model (opencode_run): question q0") {
		t.Errorf("question: %v", err)
	}

	c.Claude = nil
	if _, _, err := c.Ask(context.Background(), "s", yesNo); err == nil || err.Error() != "decision model (opencode_run): no opencode runner configured" {
		t.Errorf("no runner: %v", err)
	}
}
