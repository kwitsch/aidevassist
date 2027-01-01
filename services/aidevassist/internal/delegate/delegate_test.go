package delegate

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/d1"
)

// fakeDecider records the last question set and answers with fixed answers or err.
type fakeDecider struct {
	model   string
	answers map[string]d1.Answer
	err     error

	calls int
	state string
	qs    map[string]d1.Question
}

func (f *fakeDecider) Ask(_ context.Context, state string, qs map[string]d1.Question) (string, map[string]d1.Answer, error) {
	f.calls++
	f.state, f.qs = state, qs

	if f.err != nil {
		return "", nil, f.err
	}

	return f.model, f.answers, nil
}

// tenLevels is the longest list of levels a score question takes.
var tenLevels = []string{"0", "1", "2", "3", "4", "5", "6", "7", "8", "9"}

func noulAnswer(p float64) map[string]d1.Answer {
	return map[string]d1.Answer{"q0": {Type: "noul", Noul: new(p)}}
}

func scoreAnswer(s, conf float64) d1.Answer {
	return d1.Answer{Type: "score", Score: new(s), Confidence: new(conf)}
}

// assertInput checks that the input was accepted (one decider call) or rejected with an
// InputError before any call.
func assertInput(t *testing.T, err error, f *fakeDecider, ok bool) {
	t.Helper()

	if ok {
		if err != nil || f.calls != 1 {
			t.Errorf("err %v, %d calls; want the input accepted", err, f.calls)
		}

		return
	}

	var inErr *InputError
	if !errors.As(err, &inErr) || f.calls != 0 {
		t.Errorf("err %v, %d calls; want an InputError without a call", err, f.calls)
	}
}

func TestGateVerdicts(t *testing.T) {
	usual := Thresholds{Accept: 0.85, Reject: 0.35}

	cases := []struct {
		name string
		th   Thresholds
		p    float64
		want string
	}{
		{"at accept", usual, 0.85, api.VerdictAccept},
		{"below accept", usual, 0.8499, api.VerdictUncertain},
		{"at reject", usual, 0.35, api.VerdictReject},
		{"above reject", usual, 0.3501, api.VerdictUncertain},
		{"inverted thresholds", Thresholds{Accept: 0.3, Reject: 0.6}, 0.5, api.VerdictAccept},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeDecider{model: "m", answers: noulAnswer(tc.p)}

			out, err := Gate(context.Background(), f, tc.th, api.GateInput{Question: "ok?", Text: "body"})
			if err != nil || out.Verdict != tc.want || out.P != tc.p || out.Model != "m" {
				t.Errorf("out %+v, err %v; want %s with p %v", out, err, tc.want, tc.p)
			}
		})
	}
}

func TestGatePassesQuestionAndText(t *testing.T) {
	f := &fakeDecider{model: "m", answers: noulAnswer(0.9)}

	if _, err := Gate(context.Background(), f, Thresholds{Accept: 0.85, Reject: 0.35}, api.GateInput{Question: "ok?", Text: "body"}); err != nil {
		t.Fatal(err)
	}

	want := map[string]d1.Question{"q0": {Type: "noul", Instructions: "ok?"}}
	if f.state != "body" || !reflect.DeepEqual(f.qs, want) {
		t.Errorf("state %q, questions %+v", f.state, f.qs)
	}
}

func TestGateRejectsInvalidInput(t *testing.T) {
	cases := []struct {
		name string
		in   api.GateInput
		ok   bool
	}{
		{"blank question", api.GateInput{Question: " ", Text: "t"}, false},
		{"question over the limit", api.GateInput{Question: strings.Repeat("q", api.MaxInstructionLength+1), Text: "t"}, false},
		{"question at the limit", api.GateInput{Question: strings.Repeat("q", api.MaxInstructionLength), Text: "t"}, true},
		{"blank text", api.GateInput{Question: "q", Text: "\n\t"}, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeDecider{model: "m", answers: noulAnswer(0.5)}

			_, err := Gate(context.Background(), f, Thresholds{Accept: 0.85, Reject: 0.35}, tc.in)
			assertInput(t, err, f, tc.ok)
		})
	}
}

func TestGateWrapsDeciderErrors(t *testing.T) {
	f := &fakeDecider{err: d1.ErrCoolingDown}

	_, err := Gate(context.Background(), f, Thresholds{Accept: 0.85, Reject: 0.35}, api.GateInput{Question: "q", Text: "t"})

	var inErr *InputError
	if !errors.Is(err, d1.ErrCoolingDown) || errors.As(err, &inErr) || err.Error() != "gate: decision model unavailable (cooling down after an error)" {
		t.Errorf("err = %v", err)
	}

	f = &fakeDecider{model: "m", answers: map[string]d1.Answer{}}
	if _, err := Gate(context.Background(), f, Thresholds{Accept: 0.85, Reject: 0.35}, api.GateInput{Question: "q", Text: "t"}); err == nil || errors.As(err, &inErr) {
		t.Errorf("missing answer: err = %v, want a decision error", err)
	}
}

func TestJudgeLevelFromRoundedScore(t *testing.T) {
	rubric := []string{"poor", "fair", "good"}

	for score, want := range map[float64]string{0: "poor", 0.49: "poor", 0.5: "fair", 1.4: "fair", 2: "good"} {
		f := &fakeDecider{model: "m", answers: map[string]d1.Answer{"q0": scoreAnswer(score, 0.6)}}

		out, err := Judge(context.Background(), f, api.JudgeInput{Text: "body", Criterion: "clarity", Rubric: rubric})
		if err != nil || out.Level != want || out.Score != score || out.Confidence != 0.6 || out.Model != "m" {
			t.Errorf("score %v: out %+v, err %v; want level %s", score, out, err, want)
		}

		wantQs := map[string]d1.Question{"q0": {Type: "score", Instructions: "clarity", Levels: rubric}}
		if f.state != "body" || !reflect.DeepEqual(f.qs, wantQs) {
			t.Errorf("state %q, questions %+v", f.state, f.qs)
		}
	}
}

func TestJudgeRejectsInvalidInput(t *testing.T) {
	cases := []struct {
		name string
		in   api.JudgeInput
		ok   bool
	}{
		{"blank text", api.JudgeInput{Text: " ", Criterion: "c", Rubric: []string{"a", "b"}}, false},
		{"blank criterion", api.JudgeInput{Text: "t", Criterion: "", Rubric: []string{"a", "b"}}, false},
		{"criterion over the limit", api.JudgeInput{Text: "t", Criterion: strings.Repeat("c", api.MaxInstructionLength+1), Rubric: []string{"a", "b"}}, false},
		{"criterion at the limit", api.JudgeInput{Text: "t", Criterion: strings.Repeat("c", api.MaxInstructionLength), Rubric: []string{"a", "b"}}, true},
		{"no rubric", api.JudgeInput{Text: "t", Criterion: "c"}, false},
		{"one level", api.JudgeInput{Text: "t", Criterion: "c", Rubric: []string{"a"}}, false},
		{"ten levels", api.JudgeInput{Text: "t", Criterion: "c", Rubric: tenLevels}, true},
		{"eleven levels", api.JudgeInput{Text: "t", Criterion: "c", Rubric: append(slices.Clone(tenLevels), "10")}, false},
		{"blank level", api.JudgeInput{Text: "t", Criterion: "c", Rubric: []string{"a", " "}}, false},
		{"level at the limit", api.JudgeInput{Text: "t", Criterion: "c", Rubric: []string{"a", strings.Repeat("l", api.MaxInstructionLength)}}, true},
		{"level over the limit", api.JudgeInput{Text: "t", Criterion: "c", Rubric: []string{"a", strings.Repeat("l", api.MaxInstructionLength+1)}}, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeDecider{model: "m", answers: map[string]d1.Answer{"q0": scoreAnswer(0, 0.5)}}

			_, err := Judge(context.Background(), f, tc.in)
			assertInput(t, err, f, tc.ok)
		})
	}
}

func TestJudgeWrapsDeciderErrors(t *testing.T) {
	f := &fakeDecider{err: errors.New("decision model: status 500")}

	_, err := Judge(context.Background(), f, api.JudgeInput{Text: "t", Criterion: "c", Rubric: []string{"a", "b"}})
	if err == nil || err.Error() != "judge: decision model: status 500" {
		t.Errorf("err = %v", err)
	}
}

func TestATextTooLongForTheBackendIsAnInputError(t *testing.T) {
	cases := map[string]struct {
		field string
		ask   func(d Decider) error
	}{
		"gate": {"text", func(d Decider) error {
			_, err := Gate(context.Background(), d, Thresholds{Accept: 0.85, Reject: 0.35}, api.GateInput{Question: "q", Text: "t"})

			return err
		}},
		"judge": {"text", func(d Decider) error {
			_, err := Judge(context.Background(), d, api.JudgeInput{Text: "t", Criterion: "c", Rubric: []string{"a", "b"}})

			return err
		}},
		"size": {"task", func(d Decider) error {
			_, err := Size(context.Background(), d, api.SizeInput{Task: "t"})

			return err
		}},
		"decide": {"state", func(d Decider) error {
			_, err := Decide(context.Background(), d, api.DecideInput{State: "s", Type: "noul", Instructions: "i"})

			return err
		}},
	}

	for _, backend := range []string{"claude_p", "opencode_run"} {
		for tool, tc := range cases {
			t.Run(tool+"/"+backend, func(t *testing.T) {
				var inErr *InputError

				err := tc.ask(&fakeDecider{err: &d1.StateTooLongError{Backend: backend}})
				if want := tc.field + " is longer than 150000 characters, the most the decision backend " + backend + " takes"; !errors.As(err, &inErr) || inErr.Msg != want {
					t.Errorf("err = %v, want the InputError %q", err, want)
				}

				err = tc.ask(&fakeDecider{err: d1.ErrCoolingDown})
				if want := tool + ": decision model unavailable (cooling down after an error)"; !errors.Is(err, d1.ErrCoolingDown) || errors.As(err, &inErr) || err.Error() != want {
					t.Errorf("cooldown: err = %v, want %q", err, want)
				}
			})
		}
	}
}

func TestCheckLine(t *testing.T) {
	cases := map[string]struct {
		s    string
		want string // the message; empty means accepted
	}{
		"at the limit":              {"12345", ""},
		"over the limit":            {"123456", "f[0] is longer than 5 bytes"},
		"blank":                     {" \t", "f[0] must not be blank"},
		"line feed":                 {"a\nb", "f[0] must not contain line breaks or control characters"},
		"carriage return":           {"a\rb", "f[0] must not contain line breaks or control characters"},
		"line break over the limit": {"a\n3456", "f[0] must not contain line breaks or control characters"},
		"vertical tab":              {"a\vb", "f[0] must not contain line breaks or control characters"},
		"form feed":                 {"a\fb", "f[0] must not contain line breaks or control characters"},
		"next line":                 {"a\u0085b", "f[0] must not contain line breaks or control characters"},
		"line separator":            {"a\u2028b", "f[0] must not contain line breaks or control characters"},
		"paragraph separator":       {"a\u2029b", "f[0] must not contain line breaks or control characters"},
		"escape":                    {"a\x1bb", "f[0] must not contain line breaks or control characters"},
		"tab":                       {"a\tb", ""},
	}

	for name, tc := range cases {
		err := checkLine("f[0]", tc.s, 5)

		var inErr *InputError
		if tc.want == "" && err != nil || tc.want != "" && (!errors.As(err, &inErr) || inErr.Msg != tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}
