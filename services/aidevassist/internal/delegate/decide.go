package delegate

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/d1"
)

const typeChoice = "choice"

// Decide asks one question of the caller's type about in.State and returns the answer as the
// decision backend gave it, with the model.
func Decide(ctx context.Context, d Decider, in api.DecideInput) (*api.DecideOutput, error) {
	if err := checkDecide(in); err != nil {
		return nil, err
	}

	q := d1.Question{Type: in.Type, Instructions: in.Instructions, Options: in.Options, Levels: in.Levels}

	model, answers, err := d.Ask(ctx, in.State, map[string]d1.Question{"q0": q})
	if err != nil {
		return nil, fmt.Errorf("decide: %w", err)
	}

	a, ok := answers["q0"]
	if !ok {
		return nil, errors.New("decide: decision model: no answer for q0")
	}

	return &api.DecideOutput{
		Model:         model,
		Type:          a.Type,
		Noul:          a.Noul,
		Choice:        a.Choice,
		Confidence:    a.Confidence,
		Probabilities: a.Probabilities,
		Score:         a.Score,
		Legend:        a.Legend,
	}, nil
}

// checkDecide validates a /v1/decide input: a choice needs options and no levels, a score needs
// levels and no options, a noul takes neither.
func checkDecide(in api.DecideInput) error {
	if err := checkText("state", in.State); err != nil {
		return err
	}

	if err := checkInstruction("instructions", in.Instructions); err != nil {
		return err
	}

	switch in.Type {
	case typeNoul:
		if len(in.Options) > 0 || len(in.Levels) > 0 {
			return invalid("a noul question takes neither options nor levels")
		}
	case typeChoice:
		if len(in.Levels) > 0 {
			return invalid("a choice question takes no levels")
		}

		return checkOptions(in.Options)
	case typeScore:
		if len(in.Options) > 0 {
			return invalid("a score question takes no options")
		}

		return checkLevels("levels", in.Levels)
	default:
		return invalid("type must be noul, choice or score")
	}

	return nil
}

// checkOptions requires 1 to api.MaxChoiceOptions options with non-blank names and descriptions of
// at most api.MaxInstructionLength bytes; an empty description is allowed.
func checkOptions(opts map[string]string) error {
	if len(opts) == 0 || len(opts) > api.MaxChoiceOptions {
		return invalid("options must hold 1 to %d entries", api.MaxChoiceOptions)
	}

	for _, name := range slices.Sorted(maps.Keys(opts)) {
		if strings.TrimSpace(name) == "" {
			return invalid("option names must not be blank")
		}

		if len(opts[name]) > api.MaxInstructionLength {
			return invalid("the description of option %q is longer than %d bytes", name, api.MaxInstructionLength)
		}
	}

	return nil
}
