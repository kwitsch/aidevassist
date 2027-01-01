package d1

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// systemPrompt is the system prompt of a decision child, verbatim the HAIKU_SYSTEM of jev-api.
const systemPrompt = `You stand in for a text classifier. Answer every question about the given text and reply with JSON only (no prose, no code fence): {"answers":{"<id>":<answer>}} with one answer per question id.
An answer is, by question type:
- noul: {"type":"noul","noul":<probability 0..1 that the answer is yes>}
- choice: {"type":"choice","choice":"<exactly one option name>","confidence":<0..1>,"probabilities":{"<option>":<0..1>,...}} with every option listed
- score: {"type":"score","score":<number from 0 to levels-1, fractional between levels>,"confidence":<0..1>,"probabilities":{"0":<0..1>,"1":<0..1>,...}} with every level index listed
Calibration: be a calibrated estimator, not a cautious one. For noul use the whole range: 0.97 to 0.99 when the answer is clearly yes, 0.01 to 0.03 when it is clearly no, values in between only when the case is genuinely open. For choice and score spread the probabilities honestly over neighbouring options; a score is the probability-weighted mean of the level indexes, so it is rarely a whole number. For a score over ordered levels pick the lowest level that fully handles the case: most everyday cases sit in the lower half of the scale and the top two levels are rare, so when two neighbouring levels fit, give the lower one more weight.`

// ask answers body through a child before deadline. Every answer is checked against the
// System One shape of its question and calibrated; one invalid answer fails the call.
func (c *Client) ask(ctx context.Context, body wireRequest, deadline time.Time) (*wireResponse, error) {
	name := c.childName()

	if c.Claude == nil {
		runner := "claude"
		if name == BackendOpencode {
			runner = "opencode"
		}

		return nil, fmt.Errorf("decision model (%s): no %s runner configured", name, runner)
	}

	if c.Timeout > 0 {
		var cancel context.CancelFunc

		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}

	schema, err := answerSchema(name, body.Questions)
	if err != nil {
		return nil, err
	}

	questions, err := json.Marshal(body.Questions)
	if err != nil {
		return nil, fmt.Errorf("decision model (%s): %w", name, err)
	}

	user := "Text:\n" + body.State + "\n\nQuestions (JSON):\n" + string(questions)

	raw, err := c.Claude.Structured(ctx, systemPrompt, user, schema)
	if err != nil {
		return nil, fmt.Errorf("decision model (%s): %w", name, err)
	}

	answers, err := checkAnswers(name, body.Questions, raw)
	if err != nil {
		return nil, err
	}

	return &wireResponse{Model: c.ChildModel, Answers: answers}, nil
}
