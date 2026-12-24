package delegate

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/d1"
)

// The decision client clears a text on request, see Size.
var _ Clearer = (*d1.Client)(nil)

// confidentFrom is the probability from which size calls its answer confident.
const confidentFrom = 0.5

// sizeScale is the fixed question of one scale.
type sizeScale struct {
	instructions string
	options      map[string]string
}

// sizeScales holds the wording of docs/specs/size.md. It is part of the tool: a caller cannot
// change it, and nothing writes to it after initialization.
var sizeScales = map[string]sizeScale{
	api.ScaleTask: {
		instructions: "How large is the work? Pick the smallest option that covers the whole task; when it could be two neighbouring options, pick the larger.",
		options: map[string]string{
			"S":  "one single edit in one place: a flag, option, label, wording, doc note, config line or tiny fix; no new logic, no new tests",
			"M":  "a feature, option or fix with new or changed logic and tests, inside one package or module, one concern, a few files",
			"L":  "a feature, port or refactor with several distinct parts (new module plus callers, tests and docs), a whole package, or changes across two to four packages",
			"XL": "repository-wide: build, CI, tooling, shared layer, conventions or architecture, affecting most or all packages at once",
		},
	},
	api.ScaleStep: {
		instructions: "How complex is the task? When it could be either of two neighbouring options, pick the larger one.",
		options: map[string]string{
			"trivial":  "one small mechanical edit in one place, e.g. rename a constant, change a message or a flag, fix a typo",
			"standard": "a self-contained change with new or changed logic and its tests, e.g. add an option plus its handling, fix a bug in one module",
			"complex":  "cross-cutting or judgment-heavy, e.g. a new module with its callers, a change to an interface used in several places, tricky logic or subtle invariants",
		},
	},
}

// Size asks how large in.Task is on in.Scale (task when empty). An answer that names no option of
// the scale, or not every probability, is an error: no size is made up.
func Size(ctx context.Context, d Decider, in api.SizeInput) (*api.SizeOutput, error) {
	if in.Scale == "" {
		in.Scale = api.ScaleTask
	}

	if err := checkSize(in); err != nil {
		return nil, err
	}

	scale := sizeScales[in.Scale]
	whole := sizeState(in.Task, in.Subsystems)
	state, truncated := CutMiddle(whole, api.MaxSizeState)

	// The egress check of the question sees only the cut state. A secret that reaches across a cut
	// could pass it in part, so the whole text is cleared before anything is sent.
	if c, ok := d.(Clearer); ok && truncated {
		if err := c.Clear(ctx, whole); err != nil {
			return nil, askError("size", "task", err)
		}
	}

	model, answers, err := d.Ask(ctx, state, map[string]d1.Question{"q0": {Type: typeChoice, Instructions: scale.instructions, Options: scale.options}})
	if err != nil {
		return nil, askError("size", "task", err)
	}

	a := answers["q0"]
	// Every option has a description, so an empty one means the choice was not offered.
	if a.Choice == nil || scale.options[*a.Choice] == "" {
		return nil, errors.New("size: decision model: no valid choice answer for q0")
	}

	probs := make(map[string]float64, len(scale.options))

	for name := range scale.options {
		p, ok := a.Probabilities[name]
		if !ok {
			return nil, errors.New("size: decision model: no probability for every option of q0")
		}

		probs[name] = p
	}

	p := probs[*a.Choice]

	return &api.SizeOutput{
		Size:          *a.Choice,
		P:             p,
		Confident:     p >= confidentFrom,
		Probabilities: probs,
		Scale:         in.Scale,
		Model:         model,
		Truncated:     truncated,
	}, nil
}

// checkSize validates a size input whose scale is already set.
func checkSize(in api.SizeInput) error {
	if err := checkText("task", in.Task); err != nil {
		return err
	}

	if _, ok := sizeScales[in.Scale]; !ok {
		return Invalid("scale must be %s or %s", api.ScaleTask, api.ScaleStep)
	}

	if len(in.Subsystems) > api.MaxSizeSubsystems {
		return Invalid("subsystems must hold at most %d entries", api.MaxSizeSubsystems)
	}

	for k, s := range in.Subsystems {
		field := fmt.Sprintf("subsystems[%d]", k)

		if err := checkText(field, s); err != nil {
			return err
		}

		if err := checkOneLine(field, s); err != nil {
			return err
		}

		if len(s) > api.MaxSubsystemLength {
			return Invalid("%s is longer than %d bytes", field, api.MaxSubsystemLength)
		}
	}

	return nil
}

// sizeState is the task as passed, followed by the subsystem lines when there are any. They stand
// at the end and fit into the tail CutMiddle keeps, so a cut only takes text of the task.
func sizeState(task string, subsystems []string) string {
	if len(subsystems) == 0 {
		return task
	}

	return task + "\nSubsystems:\n" + strings.Join(subsystems, "\n")
}

// CutMiddle keeps 60 % of limit from the start and 40 % from the end of s, with a marker line in
// between that says how much was cut. The marker comes on top of limit.
func CutMiddle(s string, limit int) (string, bool) {
	if len(s) <= limit {
		return s, false
	}

	head, tail := limit*6/10, limit*4/10

	return strings.ToValidUTF8(s[:head], "") + fmt.Sprintf("\n[... %d bytes cut ...]\n", len(s)-head-tail) + strings.ToValidUTF8(s[len(s)-tail:], ""), true
}
