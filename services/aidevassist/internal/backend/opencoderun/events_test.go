package opencoderun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/child"
)

const stepStart = `{"type":"step_start","part":{}}`

func textEvent(s string) string {
	raw, _ := json.Marshal(s)

	return `{"type":"text","part":{"text":` + string(raw) + `}}`
}

func finishEvent(cost string) string { return `{"type":"step_finish","part":{"cost":` + cost + `}}` }

func errorEvent(typ, message string) string {
	return fmt.Sprintf(`{"type":"error","error":{"type":%q,"message":%q}}`, typ, message)
}

// read feeds lines in small pieces and returns the events, the number of stops and the result.
func read(ctx context.Context, budget float64, runErr error, lines ...string) (*events, int, error) {
	stops := 0
	e := &events{budget: budget, stop: func() { stops++ }}

	for rest := strings.Join(lines, "\n"); rest != ""; {
		n := min(len(rest), 4093)
		_, _ = e.Write([]byte(rest[:n]))
		rest = rest[n:]
	}

	return e, stops, e.finish(ctx, runErr)
}

func TestTheAnswerIsTheTextOfTheLastStep(t *testing.T) {
	e, _, err := read(context.Background(), 0, nil,
		stepStart, textEvent("first"), finishEvent("0.1"), "no json", `[1]`, `null`, `{"type":"new"}`,
		stepStart, textEvent("the "), textEvent("answer"), finishEvent("-3"), finishEvent("0.2"), `{"type":"step_finish","part":{}}`)
	if err != nil || string(e.answer) != "the answer" || e.cost < 0.299 || e.cost > 0.301 {
		t.Errorf("answer %q, cost %v, err %v", e.answer, e.cost, err)
	}
}

func TestToolEventsAndLongLinesAreSkipped(t *testing.T) {
	tool := `{"type":"tool_use","part":{"tool":"read","state":"` + strings.Repeat("x", 300_000) + `"}}`
	long := `{"type":"tool_use","part":{"state":"` + strings.Repeat("x", maxLine) + `"}}`

	e, _, err := read(context.Background(), 0, nil, tool, tool, tool, tool, long, stepStart, textEvent("ok"))
	if err != nil || string(e.answer) != "ok" {
		t.Errorf("answer %q, err %v", e.answer, err)
	}
}

func TestAnAnswerOverTheLimitFails(t *testing.T) {
	half := strings.Repeat("x", child.MaxOutput/2)

	if e, _, err := read(context.Background(), 0, nil, stepStart, textEvent(half), textEvent(half)); err != nil || len(e.answer) != 1048576 {
		t.Errorf("at the limit: %d bytes, %v", len(e.answer), err)
	}

	for name, lines := range map[string][]string{
		"answer": {stepStart, textEvent(half), textEvent(half), textEvent("x")},
		"line":   {stepStart, `{"type":"text","part":{"text":"` + strings.Repeat("x", maxLine) + `"}}`, textEvent("rest")},
	} {
		if _, _, err := read(context.Background(), 0, nil, lines...); err == nil || err.Error() != "opencode's answer is too long" {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestAnErrorEventFailsWhateverTheExitCode(t *testing.T) {
	for _, exit := range []error{nil, errors.New("opencode: exit status 1")} {
		_, _, err := read(context.Background(), 0, exit, stepStart, textEvent("x"), errorEvent("provider.no-route", "no  route\nhere"), errorEvent("second", "x"))
		if err == nil || err.Error() != "opencode: provider.no-route: no route here" {
			t.Errorf("exit %v: err = %v", exit, err)
		}
	}
}

func TestTheBudgetStopsTheChild(t *testing.T) {
	for name, c := range map[string]struct {
		budget float64
		want   string
	}{
		"over":   {0.25, "opencode: stopped at the budget of 0.25 USD"},
		"equal":  {0.5, ""},
		"no cap": {0, ""},
	} {
		_, stops, err := read(context.Background(), c.budget, nil, stepStart, textEvent("x"), finishEvent("0.25"), finishEvent("0.25"))
		if got := fmt.Sprint(err); (c.want == "" && err != nil) || (c.want != "" && got != c.want) || (stops == 1) != (c.want != "") {
			t.Errorf("%s: err = %v, %d stops", name, err, stops)
		}
	}
}

type waited struct{ error }

func (waited) Is(target error) bool { return target == child.ErrSlotWait }

func TestPrecedenceOfTheErrors(t *testing.T) {
	ended, cancel := context.WithCancel(context.Background())
	cancel()

	over, failure, run := finishEvent("9"), errorEvent("e", "m"), errors.New("opencode: exit status 1")
	tooLong := textEvent(strings.Repeat("x", child.MaxOutput+1))
	wait := waited{errors.New("waiting for a opencode child: context canceled")}

	for i, c := range []struct {
		ctx   context.Context
		run   error
		lines []string
		want  string
	}{
		{ended, wait, nil, "waiting for a opencode child: context canceled"},
		{ended, run, []string{over, failure, tooLong}, "context canceled"},
		{context.Background(), context.Canceled, []string{over, failure, tooLong}, "opencode: stopped at the budget of 1 USD"},
		{context.Background(), run, []string{failure, tooLong}, "opencode: e: m"},
		{context.Background(), run, []string{tooLong}, "opencode's answer is too long"},
		{context.Background(), run, []string{textEvent("x")}, "opencode: exit status 1"},
		{context.Background(), nil, []string{textEvent(" \n\t")}, "opencode's answer is empty"},
		{context.Background(), nil, nil, "opencode's answer is empty"},
	} {
		if _, _, err := read(c.ctx, 1, c.run, c.lines...); err == nil || err.Error() != c.want {
			t.Errorf("case %d: err = %v, want %q", i, err, c.want)
		}
	}
}
