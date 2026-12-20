package delegate

import (
	"context"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/d1"
)

func TestDecideMapsEachType(t *testing.T) {
	cases := []struct {
		name   string
		in     api.DecideInput
		answer d1.Answer
		wantQ  d1.Question
		want   api.DecideOutput
	}{
		{
			"noul",
			api.DecideInput{State: "s", Type: "noul", Instructions: "yes?"},
			d1.Answer{Type: "noul", Noul: ptr(0.7)},
			d1.Question{Type: "noul", Instructions: "yes?"},
			api.DecideOutput{Model: "m", Type: "noul", Noul: ptr(0.7)},
		},
		{
			"choice",
			api.DecideInput{State: "s", Type: "choice", Instructions: "which?", Options: map[string]string{"a": "first", "b": ""}},
			d1.Answer{Type: "choice", Choice: ptr("a"), Confidence: ptr(0.6), Probabilities: map[string]float64{"a": 0.6, "b": 0.4}},
			d1.Question{Type: "choice", Instructions: "which?", Options: map[string]string{"a": "first", "b": ""}},
			api.DecideOutput{Model: "m", Type: "choice", Choice: ptr("a"), Confidence: ptr(0.6), Probabilities: map[string]float64{"a": 0.6, "b": 0.4}},
		},
		{
			"score",
			api.DecideInput{State: "s", Type: "score", Instructions: "how?", Levels: []string{"lo", "hi"}},
			d1.Answer{Type: "score", Score: ptr(1.0), Confidence: ptr(0.8), Probabilities: map[string]float64{"1": 1}, Legend: map[string]string{"0": "lo", "1": "hi"}},
			d1.Question{Type: "score", Instructions: "how?", Levels: []string{"lo", "hi"}},
			api.DecideOutput{Model: "m", Type: "score", Score: ptr(1.0), Confidence: ptr(0.8), Probabilities: map[string]float64{"1": 1}, Legend: map[string]string{"0": "lo", "1": "hi"}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeDecider{model: "m", answers: map[string]d1.Answer{"q0": tc.answer}}

			out, err := Decide(context.Background(), f, tc.in)
			if err != nil {
				t.Fatal(err)
			}

			if f.state != "s" || !reflect.DeepEqual(f.qs, map[string]d1.Question{"q0": tc.wantQ}) {
				t.Errorf("state %q, questions %+v", f.state, f.qs)
			}

			if !reflect.DeepEqual(*out, tc.want) {
				t.Errorf("out = %+v, want %+v", *out, tc.want)
			}
		})
	}
}

func TestDecideRejectsInvalidInput(t *testing.T) {
	options := func(n int) map[string]string {
		out := make(map[string]string, n)
		for i := range n {
			out["o"+strconv.Itoa(i)] = "x"
		}

		return out
	}

	ten := []string{"0", "1", "2", "3", "4", "5", "6", "7", "8", "9"}
	long := strings.Repeat("d", api.MaxInstructionLength)

	cases := []struct {
		name string
		in   api.DecideInput
		ok   bool
	}{
		{"blank state", api.DecideInput{State: " ", Type: "noul", Instructions: "i"}, false},
		{"blank instructions", api.DecideInput{State: "s", Type: "noul", Instructions: ""}, false},
		{"instructions at the limit", api.DecideInput{State: "s", Type: "noul", Instructions: long}, true},
		{"instructions over the limit", api.DecideInput{State: "s", Type: "noul", Instructions: long + "x"}, false},
		{"unknown type", api.DecideInput{State: "s", Type: "rank", Instructions: "i"}, false},
		{"noul with options", api.DecideInput{State: "s", Type: "noul", Instructions: "i", Options: options(1)}, false},
		{"noul with levels", api.DecideInput{State: "s", Type: "noul", Instructions: "i", Levels: []string{"a"}}, false},
		{"choice without options", api.DecideInput{State: "s", Type: "choice", Instructions: "i"}, false},
		{"choice with 255 options", api.DecideInput{State: "s", Type: "choice", Instructions: "i", Options: options(api.MaxChoiceOptions)}, true},
		{"choice with 256 options", api.DecideInput{State: "s", Type: "choice", Instructions: "i", Options: options(api.MaxChoiceOptions + 1)}, false},
		{"choice with a blank name", api.DecideInput{State: "s", Type: "choice", Instructions: "i", Options: map[string]string{" ": "x"}}, false},
		{"choice with an empty description", api.DecideInput{State: "s", Type: "choice", Instructions: "i", Options: map[string]string{"a": ""}}, true},
		{"choice description at the limit", api.DecideInput{State: "s", Type: "choice", Instructions: "i", Options: map[string]string{"a": long}}, true},
		{"choice description over the limit", api.DecideInput{State: "s", Type: "choice", Instructions: "i", Options: map[string]string{"a": long + "x"}}, false},
		{"choice with levels", api.DecideInput{State: "s", Type: "choice", Instructions: "i", Options: options(1), Levels: []string{"a"}}, false},
		{"score without levels", api.DecideInput{State: "s", Type: "score", Instructions: "i"}, false},
		{"score with ten levels", api.DecideInput{State: "s", Type: "score", Instructions: "i", Levels: ten}, true},
		{"score with eleven levels", api.DecideInput{State: "s", Type: "score", Instructions: "i", Levels: append(append([]string{}, ten...), "10")}, false},
		{"score with options", api.DecideInput{State: "s", Type: "score", Instructions: "i", Levels: []string{"a"}, Options: options(1)}, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeDecider{model: "m", answers: map[string]d1.Answer{"q0": {Type: tc.in.Type}}}

			_, err := Decide(context.Background(), f, tc.in)
			assertInput(t, err, f, tc.ok)
		})
	}
}

func TestDecideErrors(t *testing.T) {
	f := &fakeDecider{err: d1.ErrCoolingDown}

	_, err := Decide(context.Background(), f, api.DecideInput{State: "s", Type: "noul", Instructions: "i"})
	if !errors.Is(err, d1.ErrCoolingDown) || err.Error() != "decide: decision model unavailable (cooling down after an error)" {
		t.Errorf("err = %v", err)
	}

	f = &fakeDecider{model: "m", answers: map[string]d1.Answer{}}
	if _, err := Decide(context.Background(), f, api.DecideInput{State: "s", Type: "noul", Instructions: "i"}); err == nil {
		t.Error("missing answer: want an error")
	}
}
