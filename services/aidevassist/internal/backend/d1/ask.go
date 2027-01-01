package d1

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
)

// Ask asks qs (keyed by the caller's ids) about state through the configured backend and returns
// the model that answered and one checked answer per id. It is not cached.
func (c *Client) Ask(ctx context.Context, state string, qs map[string]Question) (string, map[string]Answer, error) {
	c.init()

	wq, err := wireQuestions(c.childName(), qs)
	if err != nil {
		return "", nil, err
	}

	resp, err := c.request(ctx, wireRequest{Model: c.Model, State: state, Questions: wq})
	if err != nil {
		return "", nil, err
	}

	return resp.Model, resp.Answers, nil
}

// wireQuestions converts qs to the wire format and checks each one, so that a malformed question
// fails before any request: it neither counts as a failure nor opens the cooldown. A noul question
// carries no criteria, so its wire bytes match those of Score.
func wireQuestions(backend string, qs map[string]Question) (map[string]wireQuestion, error) {
	if len(qs) == 0 {
		return nil, errors.New("decision model: no questions")
	}

	wq := make(map[string]wireQuestion, len(qs))

	for _, id := range slices.Sorted(maps.Keys(qs)) {
		q := qs[id]
		w := wireQuestion{Type: q.Type, Instructions: q.Instructions}

		switch q.Type {
		case "choice":
			w.Criteria = q.Options
		case "score":
			w.Criteria = q.Levels
		}

		if _, err := questionSchema(backend, id, w); err != nil {
			return nil, err
		}

		wq[id] = w
	}

	return wq, nil
}

// checkTypesafe checks one answer of the typesafe endpoint against its question. It requires what
// the API reference guarantees and does not calibrate: probabilities are only range-checked where
// present and returned as they came. The endpoint's score is the most likely level; when the answer
// holds a probability for every level, it is replaced by the expected level, as for a child, so
// that items sharing the most likely level still differ. A score answer without a legend gets one
// from the levels.
func checkTypesafe(id string, q wireQuestion, a Answer) (Answer, error) {
	if a.Type != q.Type {
		return a, fmt.Errorf("decision model: answer %q has type %q, want %q", id, a.Type, q.Type)
	}

	switch q.Type {
	case "noul":
		if a.Noul == nil {
			return a, fmt.Errorf("decision model: answer %q is not a yes/no probability", id)
		}

		if *a.Noul < 0 || *a.Noul > 1 {
			return a, errors.New("decision model: probability outside 0..1")
		}
	case "choice":
		opts, _ := options(q)
		if a.Choice == nil || !slices.Contains(opts, *a.Choice) || !inUnit(a.Confidence) || !unitValues(a.Probabilities) {
			return a, fmt.Errorf("decision model: no valid choice answer for %s", id)
		}
	case "score":
		lv, _ := levels(q)
		if !finiteIn(a.Score, float64(len(lv)-1)) || !inUnit(a.Confidence) || !unitValues(a.Probabilities) {
			return a, fmt.Errorf("decision model: no valid score answer for %s", id)
		}

		if mean, ok := expectedLevel(a.Probabilities, len(lv)); ok {
			a.Score = &mean
		}

		if a.Legend == nil {
			a.Legend = make(map[string]string, len(lv))
			for i, l := range lv {
				a.Legend[strconv.Itoa(i)] = l
			}
		}
	default:
		return a, fmt.Errorf("decision model: question %s has unknown type %q", id, q.Type)
	}

	return a, nil
}

// expectedLevel is the mean level index of a distribution over n levels keyed "0".."n-1", divided
// by its sum. ok is false when a level is missing or the sum is 0.
func expectedLevel(probs map[string]float64, n int) (mean float64, ok bool) {
	var sum float64

	for i := range n {
		p, found := probs[strconv.Itoa(i)]
		if !found {
			return 0, false
		}

		sum += p
		mean += float64(i) * p
	}

	if sum <= 0 {
		return 0, false
	}

	return round4(mean / sum), true
}

// finiteIn reports whether v is set, finite and within 0..top.
func finiteIn(v *float64, top float64) bool {
	return v != nil && !math.IsNaN(*v) && !math.IsInf(*v, 0) && *v >= 0 && *v <= top
}

// unitValues reports whether every value lies in 0..1.
func unitValues(m map[string]float64) bool {
	for _, v := range m {
		if v < 0 || v > 1 {
			return false
		}
	}

	return true
}
