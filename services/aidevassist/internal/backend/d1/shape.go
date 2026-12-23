package d1

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"unicode/utf8"
)

const (
	// maxSchemaBytes keeps the schema, which goes into argv, below the 131072 bytes one argument may
	// hold (MAX_ARG_STRLEN); a larger exact schema is replaced by a generic one.
	maxSchemaBytes = 100_000
	// maxStateRunes is the state length a claude child sees; a longer state is cut in the middle.
	maxStateRunes = 150_000
	// noulStretch sharpens a claude yes/no probability on the logit scale.
	noulStretch = 2.5

	maxChoiceOptions = 255
	minScoreLevels   = 2 // the endpoint refuses a single level
	maxScoreLevels   = 10
)

type object = map[string]any

func unitSchema() object { return object{"type": "number", "minimum": 0, "maximum": 1} }

// strictObject requires every property and allows no other.
func strictObject(props object) object {
	return object{
		"type":                 "object",
		"properties":           props,
		"required":             slices.Sorted(maps.Keys(props)),
		"additionalProperties": false,
	}
}

// answerSchema is the JSON schema of the answers to qs. The same questions always give the same
// bytes; above maxSchemaBytes a generic schema is returned (answers are still checked).
func answerSchema(qs map[string]wireQuestion) ([]byte, error) {
	answers := make(object, len(qs))

	for _, id := range slices.Sorted(maps.Keys(qs)) {
		s, err := questionSchema(id, qs[id])
		if err != nil {
			return nil, err
		}

		answers[id] = s
	}

	exact, err := json.Marshal(strictObject(object{"answers": strictObject(answers)}))
	if err != nil {
		return nil, err
	}

	if len(exact) <= maxSchemaBytes {
		return exact, nil
	}

	return json.Marshal(object{
		"type":       "object",
		"properties": object{"answers": object{"type": "object", "additionalProperties": object{"type": "object"}}},
		"required":   []string{"answers"},
	})
}

func questionSchema(id string, q wireQuestion) (object, error) {
	switch q.Type {
	case "noul":
		return strictObject(object{"type": object{"const": "noul"}, "noul": unitSchema()}), nil
	case "choice":
		opts, ok := options(q)
		if !ok {
			return nil, fmt.Errorf("decision model (claude_p): question %s: choice criteria need 1 to %d options", id, maxChoiceOptions)
		}

		probs := make(object, len(opts))
		for _, o := range opts {
			probs[o] = unitSchema()
		}

		return strictObject(object{
			"type":          object{"const": "choice"},
			"choice":        object{"type": "string", "enum": opts},
			"confidence":    unitSchema(),
			"probabilities": strictObject(probs),
		}), nil
	case "score":
		lv, ok := levels(q)
		if !ok {
			return nil, fmt.Errorf("decision model (claude_p): question %s: score criteria need %d to %d levels", id, minScoreLevels, maxScoreLevels)
		}

		probs := make(object, len(lv))
		for i := range lv {
			probs[strconv.Itoa(i)] = unitSchema()
		}

		return strictObject(object{
			"type":          object{"const": "score"},
			"score":         object{"type": "number", "minimum": 0, "maximum": len(lv) - 1},
			"confidence":    unitSchema(),
			"probabilities": strictObject(probs),
		}), nil
	}

	return nil, fmt.Errorf("decision model (claude_p): question %s has unknown type %q", id, q.Type)
}

// options returns the sorted option names of a choice question.
func options(q wireQuestion) ([]string, bool) {
	opts, ok := q.Criteria.(map[string]string)
	if !ok || len(opts) == 0 || len(opts) > maxChoiceOptions {
		return nil, false
	}

	return slices.Sorted(maps.Keys(opts)), true
}

// levels returns the levels of a score question, lowest first.
func levels(q wireQuestion) ([]string, bool) {
	lv, ok := q.Criteria.([]string)
	if !ok || len(lv) < minScoreLevels || len(lv) > maxScoreLevels {
		return nil, false
	}

	return lv, true
}

// checkAnswers checks and calibrates the answer to every question in qs; one invalid, missing or
// unknown answer fails the whole call.
func checkAnswers(qs map[string]wireQuestion, raw json.RawMessage) (map[string]Answer, error) {
	var body struct {
		Answers map[string]json.RawMessage `json:"answers"`
	}

	if err := json.Unmarshal(raw, &body); err != nil || body.Answers == nil {
		return nil, errors.New("decision model (claude_p): the answer holds no answers object")
	}

	for _, id := range slices.Sorted(maps.Keys(body.Answers)) {
		if _, ok := qs[id]; !ok {
			return nil, fmt.Errorf("decision model (claude_p): answer to unknown question %q", id)
		}
	}

	out := make(map[string]Answer, len(qs))

	for _, id := range slices.Sorted(maps.Keys(qs)) {
		q := qs[id]

		a, ok := body.Answers[id]
		if !ok {
			return nil, fmt.Errorf("decision model (claude_p): no valid %s answer for %s", q.Type, id)
		}

		checked, err := checkAnswer(q, a)
		if err != nil {
			return nil, fmt.Errorf("decision model (claude_p): %w for %s", err, id)
		}

		out[id] = checked
	}

	return out, nil
}

type rawAnswer struct {
	Type          string                     `json:"type"`
	Noul          *float64                   `json:"noul"`
	Choice        *string                    `json:"choice"`
	Confidence    *float64                   `json:"confidence"`
	Probabilities map[string]json.RawMessage `json:"probabilities"`
	Score         *float64                   `json:"score"`
}

// checkAnswer checks one answer against the System One shape of q and calibrates it. It never
// makes up an answer: anything off returns "no valid <type> answer".
func checkAnswer(q wireQuestion, raw json.RawMessage) (Answer, error) {
	invalid := fmt.Errorf("no valid %s answer", q.Type)

	var a rawAnswer
	if err := json.Unmarshal(raw, &a); err != nil || a.Type != q.Type {
		return Answer{}, invalid
	}

	switch q.Type {
	case "noul":
		if !inUnit(a.Noul) {
			return Answer{}, invalid
		}

		v := stretch(*a.Noul)

		return Answer{Type: "noul", Noul: &v}, nil
	case "choice":
		return checkChoice(q, a, invalid)
	case "score":
		return checkScore(q, a, invalid)
	}

	return Answer{}, invalid
}

func checkChoice(q wireQuestion, a rawAnswer, invalid error) (Answer, error) {
	opts, ok := options(q)
	if !ok || a.Choice == nil || !slices.Contains(opts, *a.Choice) || !inUnit(a.Confidence) {
		return Answer{}, invalid
	}

	n, ok := normalized(a.Probabilities, opts)
	if !ok {
		return Answer{}, invalid
	}

	probs := make(map[string]float64, len(n))
	for k, v := range n {
		probs[k] = round4(v)
	}

	return Answer{Type: "choice", Choice: a.Choice, Confidence: a.Confidence, Probabilities: probs}, nil
}

func checkScore(q wireQuestion, a rawAnswer, invalid error) (Answer, error) {
	lv, ok := levels(q)
	if !ok || !inUnit(a.Confidence) || a.Score == nil || math.IsNaN(*a.Score) || math.IsInf(*a.Score, 0) ||
		*a.Score < 0 || *a.Score > float64(len(lv)-1) {
		return Answer{}, invalid
	}

	keys := make([]string, len(lv))
	for i := range lv {
		keys[i] = strconv.Itoa(i)
	}

	n, ok := normalized(a.Probabilities, keys)
	if !ok {
		return Answer{}, invalid
	}

	var mean float64

	probs := make(map[string]float64, len(keys))
	legend := make(map[string]string, len(keys))

	for i, k := range keys {
		mean += float64(i) * n[k]
		probs[k] = round4(n[k])
		legend[k] = lv[i]
	}

	score := round4(mean)

	return Answer{Type: "score", Score: &score, Confidence: a.Confidence, Probabilities: probs, Legend: legend}, nil
}

// normalized reads the probability of every key (each in 0..1; other keys are ignored) and divides
// them by their sum, which must be above 0.
func normalized(raw map[string]json.RawMessage, keys []string) (map[string]float64, bool) {
	vals := make(map[string]float64, len(keys))

	var sum float64

	for _, k := range keys {
		r, ok := raw[k]
		if !ok {
			return nil, false
		}

		var v float64
		if err := json.Unmarshal(r, &v); err != nil || v < 0 || v > 1 {
			return nil, false
		}

		vals[k] = v
		sum += v
	}

	if sum <= 0 {
		return nil, false
	}

	for k, v := range vals {
		vals[k] = v / sum
	}

	return vals, true
}

func inUnit(p *float64) bool { return p != nil && *p >= 0 && *p <= 1 }

func round4(v float64) float64 { return math.Round(v*10000) / 10000 }

// stretch calibrates a yes/no probability: clamp to 0.001..0.999, multiply the logit by
// noulStretch, back to a probability, rounded to 4 places.
func stretch(p float64) float64 {
	c := min(max(p, 0.001), 0.999)

	return round4(1 / (1 + math.Exp(-noulStretch*math.Log(c/(1-c)))))
}

// cutState keeps at most keep runes of state: 60 % from the head and the rest from the tail, joined
// by a marker that names the omitted rune count (the marker is not counted).
func cutState(state string, keep int) string {
	n := utf8.RuneCountInString(state)
	if n <= keep {
		return state
	}

	runes := []rune(state)
	head := int(math.Round(float64(keep) * 0.6))
	tail := keep - head

	return string(runes[:head]) + fmt.Sprintf("\n[... %d characters omitted ...]\n", n-keep) + string(runes[n-tail:])
}
