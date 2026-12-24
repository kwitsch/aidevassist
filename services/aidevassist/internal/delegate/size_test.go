package delegate

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/d1"
)

// The questions as docs/specs/size.md states them.
var (
	taskQuestion = d1.Question{
		Type:         "choice",
		Instructions: "How large is the work? Pick the smallest option that covers the whole task; when it could be two neighbouring options, pick the larger.",
		Options: map[string]string{
			"S":  "one single edit in one place: a flag, option, label, wording, doc note, config line or tiny fix; no new logic, no new tests",
			"M":  "a feature, option or fix with new or changed logic and tests, inside one package or module, one concern, a few files",
			"L":  "a feature, port or refactor with several distinct parts (new module plus callers, tests and docs), a whole package, or changes across two to four packages",
			"XL": "repository-wide: build, CI, tooling, shared layer, conventions or architecture, affecting most or all packages at once",
		},
	}
	stepQuestion = d1.Question{
		Type:         "choice",
		Instructions: "How complex is the task? When it could be either of two neighbouring options, pick the larger one.",
		Options: map[string]string{
			"trivial":  "one small mechanical edit in one place, e.g. rename a constant, change a message or a flag, fix a typo",
			"standard": "a self-contained change with new or changed logic and its tests, e.g. add an option plus its handling, fix a bug in one module",
			"complex":  "cross-cutting or judgment-heavy, e.g. a new module with its callers, a change to an interface used in several places, tricky logic or subtle invariants",
		},
	}
)

// choiceAnswer picks an option; its confidence differs from every probability used here.
func choiceAnswer(choice string, probs map[string]float64) map[string]d1.Answer {
	return map[string]d1.Answer{"q0": {Type: "choice", Choice: new(choice), Confidence: new(0.99), Probabilities: probs}}
}

func taskProbs() map[string]float64 {
	return map[string]float64{"S": 0.05, "M": 0.81, "L": 0.12, "XL": 0.02}
}

func stepProbs() map[string]float64 {
	return map[string]float64{"trivial": 0.1, "standard": 0.3, "complex": 0.6}
}

func taskFake() *fakeDecider {
	return &fakeDecider{model: "m", answers: choiceAnswer("M", taskProbs())}
}

func TestSizeAsksTheQuestionOfTheScale(t *testing.T) {
	cases := map[string]struct {
		scale   string
		answers map[string]d1.Answer
		q       d1.Question
		want    api.SizeOutput
	}{
		"no scale": {"", choiceAnswer("M", taskProbs()), taskQuestion,
			api.SizeOutput{Size: "M", P: 0.81, Confident: true, Probabilities: taskProbs(), Scale: "task", Model: "m"}},
		"task": {"task", choiceAnswer("M", taskProbs()), taskQuestion,
			api.SizeOutput{Size: "M", P: 0.81, Confident: true, Probabilities: taskProbs(), Scale: "task", Model: "m"}},
		"step": {"step", choiceAnswer("complex", stepProbs()), stepQuestion,
			api.SizeOutput{Size: "complex", P: 0.6, Confident: true, Probabilities: stepProbs(), Scale: "step", Model: "m"}},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := &fakeDecider{model: "m", answers: tc.answers}

			out, err := Size(context.Background(), f, api.SizeInput{Task: "add a flag", Scale: tc.scale})
			if err != nil || !reflect.DeepEqual(*out, tc.want) {
				t.Fatalf("out %+v, err %v; want %+v", out, err, tc.want)
			}

			if f.calls != 1 || !reflect.DeepEqual(f.qs, map[string]d1.Question{"q0": tc.q}) {
				t.Errorf("%d calls, questions %+v; want one call with %+v", f.calls, f.qs, tc.q)
			}
		})
	}
}

func TestSizeState(t *testing.T) {
	for name, tc := range map[string]struct {
		in   api.SizeInput
		want string
	}{
		"task only":       {api.SizeInput{Task: " add a flag\n"}, " add a flag\n"},
		"with subsystems": {api.SizeInput{Task: "add a flag", Subsystems: []string{"cli: flags", "api: types"}}, "add a flag\nSubsystems:\ncli: flags\napi: types"},
	} {
		f := taskFake()

		if _, err := Size(context.Background(), f, tc.in); err != nil || f.state != tc.want {
			t.Errorf("%s: state %q, err %v; want %q", name, f.state, err, tc.want)
		}
	}
}

func TestSizeRejectsInvalidInput(t *testing.T) {
	cases := []struct {
		name string
		in   api.SizeInput
		want string // the message; empty means accepted
	}{
		{"blank task", api.SizeInput{Task: " \n\t"}, "task must not be blank"},
		{"unknown scale", api.SizeInput{Task: "t", Scale: "Task"}, "scale must be task or step"},
		{"eight subsystems", api.SizeInput{Task: "t", Subsystems: slices.Repeat([]string{"a"}, 8)}, ""},
		{"nine subsystems", api.SizeInput{Task: "t", Subsystems: slices.Repeat([]string{"a"}, 9)}, "subsystems must hold at most 8 entries"},
		{"blank subsystem", api.SizeInput{Task: "t", Subsystems: []string{"a", " "}}, "subsystems[1] must not be blank"},
		{"line feed", api.SizeInput{Task: "t", Subsystems: []string{"a\nb"}}, "subsystems[0] must not contain line breaks or control characters"},
		{"carriage return", api.SizeInput{Task: "t", Subsystems: []string{"a\rb"}}, "subsystems[0] must not contain line breaks or control characters"},
		{"paragraph separator", api.SizeInput{Task: "t", Subsystems: []string{"a\u2029b"}}, "subsystems[0] must not contain line breaks or control characters"},
		{"300 bytes", api.SizeInput{Task: "t", Subsystems: []string{strings.Repeat("s", 300)}}, ""},
		{"301 bytes", api.SizeInput{Task: "t", Subsystems: []string{strings.Repeat("s", 301)}}, "subsystems[0] is longer than 300 bytes"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := taskFake()

			_, err := Size(context.Background(), f, tc.in)
			assertInput(t, err, f, tc.want == "")

			if tc.want != "" && (err == nil || err.Error() != tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestSizeCutsALongState(t *testing.T) {
	f := taskFake()
	full := strings.Repeat("a", 8000)

	if out, err := Size(context.Background(), f, api.SizeInput{Task: full}); err != nil || out.Truncated || f.state != full {
		t.Errorf("8000 bytes: out %+v, err %v, state of %d bytes; want it uncut", out, err, len(f.state))
	}

	f = taskFake()
	want := strings.Repeat("a", 4800) + "\n[... 1 bytes cut ...]\n" + strings.Repeat("a", 199) + strings.Repeat("b", 3001)

	if out, err := Size(context.Background(), f, api.SizeInput{Task: strings.Repeat("a", 5000) + strings.Repeat("b", 3001)}); err != nil || !out.Truncated || f.state != want {
		t.Errorf("8001 bytes: out %+v, err %v, state of %d bytes; want head, marker and tail", out, err, len(f.state))
	}
}

func TestSizeKeepsEverySubsystemOfALongState(t *testing.T) {
	f := taskFake()

	subsystems := make([]string, api.MaxSizeSubsystems)
	for i := range subsystems {
		subsystems[i] = strings.Repeat(string(rune('a'+i)), api.MaxSubsystemLength)
	}

	out, err := Size(context.Background(), f, api.SizeInput{Task: strings.Repeat("t", 20_000), Subsystems: subsystems})
	if err != nil || !out.Truncated || !strings.HasSuffix(f.state, "\nSubsystems:\n"+strings.Join(subsystems, "\n")) {
		t.Errorf("out %+v, err %v; want a cut state that ends with every subsystem line", out, err)
	}
}

func TestSizeCutKeepsValidUTF8(t *testing.T) {
	for name, task := range map[string]string{
		"head ends inside a character":   "x" + strings.Repeat("ä", 5000),
		"tail starts inside a character": strings.Repeat("ä", 5000) + "x",
	} {
		f := taskFake()

		if out, err := Size(context.Background(), f, api.SizeInput{Task: task}); err != nil || !out.Truncated || !utf8.ValidString(f.state) {
			t.Errorf("%s: out %+v, err %v, valid UTF-8 %v", name, out, err, utf8.ValidString(f.state))
		}
	}
}

func TestSizeConfidentFromOneHalf(t *testing.T) {
	for p, want := range map[float64]bool{0.5: true, 0.4999: false} {
		f := &fakeDecider{model: "m", answers: choiceAnswer("S", map[string]float64{"S": p, "M": 0.2, "L": 0.2, "XL": 0.1})}

		out, err := Size(context.Background(), f, api.SizeInput{Task: "t"})
		if err != nil || out.Size != "S" || out.P != p || out.Confident != want || f.calls != 1 {
			t.Errorf("p %v: out %+v, err %v, %d calls; want confident %v after one call", p, out, err, f.calls, want)
		}
	}
}

func TestSizeRefusesAnUnusableAnswer(t *testing.T) {
	const (
		noChoice = "size: decision model: no valid choice answer for q0"
		noProbs  = "size: decision model: no probability for every option of q0"
	)

	cases := map[string]struct {
		answers map[string]d1.Answer
		want    string
	}{
		"no answer":               {map[string]d1.Answer{}, noChoice},
		"no choice":               {map[string]d1.Answer{"q0": {Type: "choice", Probabilities: taskProbs()}}, noChoice},
		"option not offered":      {choiceAnswer("trivial", taskProbs()), noChoice},
		"no probabilities":        {choiceAnswer("M", nil), noProbs},
		"one probability missing": {choiceAnswer("M", map[string]float64{"S": 0.1, "M": 0.8, "L": 0.1}), noProbs},
	}

	for name, tc := range cases {
		out, err := Size(context.Background(), &fakeDecider{model: "m", answers: tc.answers}, api.SizeInput{Task: "t"})

		var inErr *InputError
		if out != nil || err == nil || errors.As(err, &inErr) || err.Error() != tc.want {
			t.Errorf("%s: out %+v, err %v; want the decision error %q", name, out, err, tc.want)
		}
	}
}

func TestSizeDropsProbabilitiesOfUnknownOptions(t *testing.T) {
	probs := taskProbs()
	probs["XXL"] = 0.1

	out, err := Size(context.Background(), &fakeDecider{model: "m", answers: choiceAnswer("M", probs)}, api.SizeInput{Task: "t"})
	if err != nil || !reflect.DeepEqual(out.Probabilities, taskProbs()) {
		t.Errorf("out %+v, err %v; want only the options of the scale", out, err)
	}
}

func TestCutMiddle(t *testing.T) {
	got, cut := CutMiddle(strings.Repeat("a", 60)+strings.Repeat("b", 100)+strings.Repeat("c", 40), 100)
	if !cut || !strings.HasPrefix(got, strings.Repeat("a", 60)+"\n[") || !strings.HasSuffix(got, "]\n"+strings.Repeat("c", 40)) || !strings.Contains(got, "100 bytes cut") {
		t.Errorf("cut = %v, %q", cut, got)
	}

	if got, cut := CutMiddle("short", 100); cut || got != "short" {
		t.Errorf("short text: %q, %v", got, cut)
	}
}

// clearingDecider is a decider with an egress check: it records what it was asked to clear.
type clearingDecider struct {
	fakeDecider

	cleared []string
	block   error
}

func (c *clearingDecider) Clear(_ context.Context, text string) error {
	c.cleared = append(c.cleared, text)

	return c.block
}

func TestSizeClearsTheUncutTaskBeforeItIsCut(t *testing.T) {
	long := "Rename one constant. " + strings.Repeat("background ", 1000) + "the end"
	answers := map[string]d1.Answer{"q0": {Type: "choice", Choice: new("S"), Probabilities: map[string]float64{"S": 0.9, "M": 0.05, "L": 0.03, "XL": 0.02}}}

	d := &clearingDecider{fakeDecider: fakeDecider{model: "m", answers: answers}}

	out, err := Size(context.Background(), d, api.SizeInput{Task: long})
	if err != nil || !out.Truncated {
		t.Fatalf("Size = %+v, %v, want a truncated answer", out, err)
	}

	if len(d.cleared) != 1 || !strings.Contains(d.cleared[0], long) {
		t.Errorf("cleared = %d texts, want the uncut task once", len(d.cleared))
	}

	if len(d.state) >= len(long) {
		t.Errorf("asked with %d bytes, want the cut state", len(d.state))
	}

	// A blocked text ends the call before any question.
	blocked := &clearingDecider{fakeDecider: fakeDecider{model: "m", answers: answers}, block: errors.New("egress blocked by secrets")}

	if _, err := Size(context.Background(), blocked, api.SizeInput{Task: long}); err == nil || !strings.Contains(err.Error(), "egress blocked") {
		t.Errorf("blocked: err = %v, want the block", err)
	}

	if blocked.calls != 0 {
		t.Errorf("blocked: %d questions were asked, want none", blocked.calls)
	}

	// A task that is not cut is checked by the decider itself when it asks: no second check.
	short := &clearingDecider{fakeDecider: fakeDecider{model: "m", answers: answers}}

	if _, err := Size(context.Background(), short, api.SizeInput{Task: "Rename one constant."}); err != nil {
		t.Fatal(err)
	}

	if len(short.cleared) != 0 {
		t.Errorf("short task: cleared %d texts, want none", len(short.cleared))
	}
}
