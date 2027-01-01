package d1

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/record/recordtest"
)

func TestDecisionStep(t *testing.T) {
	var calls atomic.Int32

	good, down := server(t, nil, &calls), refusing(t, http.StatusInternalServerError, "", &calls)
	t.Cleanup(good.Close)

	bin, _ := claudeStandIn(t, "", oneAnswer)

	for name, c := range map[string]struct {
		client  *Client
		state   string
		before  int // calls before the recorded one
		backend any
		model   string
		failed  bool
	}{
		"endpoint":           {&Client{URL: good.URL, Timeout: 5 * time.Second, Model: "asked"}, "state", 0, "endpoint", "", false},
		"claude_p":           {&Client{Timeout: 5 * time.Second, Backend: BackendClaudeP, Claude: decider(bin), ChildModel: childModel}, "state", 0, "claude_p", "claude-haiku-5-5", false},
		"fallback":           {&Client{URL: down.URL, Timeout: 5 * time.Second, Fallback: true, Claude: decider(bin), ChildModel: childModel}, "state", 0, "fallback", "claude-haiku-5-5", false},
		"in status cooldown": {&Client{URL: down.URL, Timeout: 5 * time.Second, Cooldown: time.Minute, Fallback: true, Claude: decider(bin), ChildModel: childModel}, "state", 1, "fallback", "claude-haiku-5-5", false},
		"failed endpoint":    {&Client{URL: down.URL, Timeout: 5 * time.Second, Model: "asked"}, "state", 0, "endpoint", "asked", true},
		"cooldown":           {&Client{URL: down.URL, Timeout: 5 * time.Second, Cooldown: time.Minute, Model: "asked"}, "state", 1, nil, "asked", true},
		"blocked":            {&Client{URL: good.URL, Timeout: 5 * time.Second, Model: "asked", Check: func(context.Context, string) error { return errBlocked }}, "state", 0, nil, "asked", true},
		"too long":           {&Client{Timeout: 5 * time.Second, Model: "asked", Backend: BackendClaudeP, Claude: decider(bin), ChildModel: childModel}, strings.Repeat("x", MaxStateRunes+1), 0, nil, "asked", true},
	} {
		t.Run(name, func(t *testing.T) {
			for range c.before {
				_, _, _ = c.client.Ask(context.Background(), "earlier", yesNo)
			}

			var (
				model   string
				answers map[string]Answer
				err     error
			)

			got := recordtest.Run(t, func(ctx context.Context) { model, answers, err = c.client.Ask(ctx, c.state, yesNo) }).Kind("decision")
			if len(got) != 1 {
				t.Fatalf("%d decision steps, want 1", len(got))
			}

			step := got[0]
			if (err != nil) != c.failed || step["backend"] != c.backend || (c.model != "" && step["model"] != c.model) {
				t.Errorf("err = %v, step = %.300v", err, step)
			}

			questions, _ := step["questions"].(map[string]any)
			if step["state"] == "" || questions["q0"] == nil {
				t.Errorf("step = %.300v, want state and questions", step)
			}

			if c.failed {
				if step["error"] != err.Error() || step["answers"] != nil {
					t.Errorf("error = %v, want %v and no answers", step["error"], err)
				}

				return
			}

			answer, _ := step["answers"].(map[string]any)["q0"].(map[string]any)
			if step["error"] != nil || step["model"] != model || answer["noul"] != *answers["q0"].Noul {
				t.Errorf("step = %v, want the answer %v of %s", step, answers, model)
			}
		})
	}
}
