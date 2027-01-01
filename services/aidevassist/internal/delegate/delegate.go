// Package delegate maps the decision-driven delegate tools (gate, rank, judge, size) and the single
// question of /v1/decide to System One questions, and their answers back to small verdicts. Every
// input is validated before a question is asked, so a malformed call never reaches the decision
// backend and never opens its cooldown.
package delegate

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/d1"
)

// Question types of System One used here.
const (
	typeNoul  = "noul"
	typeScore = "score"
)

// Decider asks System One questions; *d1.Client implements it.
type Decider interface {
	Ask(ctx context.Context, state string, qs map[string]d1.Question) (string, map[string]d1.Answer, error)
}

// Clearer is a decider with an egress check. A tool that cuts a text before it asks has the whole
// text cleared first: the check of the question sees only what is left.
type Clearer interface {
	Clear(ctx context.Context, text string) error
}

// InputError is an invalid tool input; the daemon answers it with 400 bad_request.
type InputError struct{ Msg string }

func (e *InputError) Error() string { return e.Msg }

// Invalid returns an *InputError with the formatted message.
func Invalid(format string, args ...any) error {
	return &InputError{Msg: fmt.Sprintf(format, args...)}
}

// Thresholds are gates.accept and gates.reject.
type Thresholds struct{ Accept, Reject float64 }

// Gate asks in.Question about in.Text as one yes/no question and turns the probability p of yes
// into a verdict, in this order: p >= t.Accept accepts, p <= t.Reject rejects, anything else is
// uncertain. With inverted thresholds accept wins, so the verdict stays deterministic.
func Gate(ctx context.Context, d Decider, t Thresholds, in api.GateInput) (*api.GateOutput, error) {
	if err := checkInstruction("question", in.Question); err != nil {
		return nil, err
	}

	if err := checkText("text", in.Text); err != nil {
		return nil, err
	}

	model, answers, err := d.Ask(ctx, in.Text, map[string]d1.Question{"q0": {Type: typeNoul, Instructions: in.Question}})
	if err != nil {
		return nil, askError("gate", "text", err)
	}

	a := answers["q0"]
	if a.Noul == nil {
		return nil, errors.New("gate: decision model: no noul answer for q0")
	}

	p := *a.Noul
	verdict := api.VerdictUncertain

	switch {
	case p >= t.Accept:
		verdict = api.VerdictAccept
	case p <= t.Reject:
		verdict = api.VerdictReject
	}

	return &api.GateOutput{Verdict: verdict, P: p, Model: model}, nil
}

// Judge scores in.Text against in.Criterion on the levels of in.Rubric and names the level the
// rounded score falls on.
func Judge(ctx context.Context, d Decider, in api.JudgeInput) (*api.JudgeOutput, error) {
	if err := checkText("text", in.Text); err != nil {
		return nil, err
	}

	if err := checkInstruction("criterion", in.Criterion); err != nil {
		return nil, err
	}

	if err := checkLevels("rubric", in.Rubric); err != nil {
		return nil, err
	}

	model, answers, err := d.Ask(ctx, in.Text, map[string]d1.Question{"q0": {Type: typeScore, Instructions: in.Criterion, Levels: in.Rubric}})
	if err != nil {
		return nil, askError("judge", "text", err)
	}

	a := answers["q0"]
	if a.Score == nil || a.Confidence == nil {
		return nil, errors.New("judge: decision model: no score answer for q0")
	}

	level := min(max(int(math.Round(*a.Score)), 0), len(in.Rubric)-1)

	return &api.JudgeOutput{Score: *a.Score, Confidence: *a.Confidence, Level: in.Rubric[level], Model: model}, nil
}

// askError names the tool of a failed decision. A text too long for the backend is the caller's to fix.
func askError(tool, field string, err error) error {
	if long, ok := errors.AsType[*d1.StateTooLongError](err); ok {
		return Invalid("%s is longer than %d characters, the most the decision backend %s takes", field, d1.MaxStateRunes, long.Backend)
	}

	return fmt.Errorf("%s: %w", tool, err)
}

// checkText requires a text that is not blank. Its length is bounded by the request body, and by
// d1.MaxStateRunes when the decision backend is claude_p or opencode_run, which refuse a longer one
// (askError).
func checkText(field, s string) error {
	if strings.TrimSpace(s) == "" {
		return Invalid("%s must not be blank", field)
	}

	return nil
}

// checkInstruction requires a non-blank instruction of at most api.MaxInstructionLength bytes.
func checkInstruction(field, s string) error {
	if err := checkText(field, s); err != nil {
		return err
	}

	if len(s) > api.MaxInstructionLength {
		return Invalid("%s is longer than %d bytes", field, api.MaxInstructionLength)
	}

	return nil
}

// checkLevels requires api.MinScoreLevels to api.MaxScoreLevels levels, each a valid instruction.
func checkLevels(field string, levels []string) error {
	if len(levels) < api.MinScoreLevels || len(levels) > api.MaxScoreLevels {
		return Invalid("%s must hold %d to %d levels", field, api.MinScoreLevels, api.MaxScoreLevels)
	}

	for i, l := range levels {
		if err := checkInstruction(fmt.Sprintf("%s[%d]", field, i), l); err != nil {
			return err
		}
	}

	return nil
}
