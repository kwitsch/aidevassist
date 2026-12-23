package loop

import (
	"context"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/d1"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/delegate"
)

func TestJudgeVerdicts(t *testing.T) {
	cases := []struct {
		name                         string
		follows, refuses, unfinished float64
		want                         string
	}{
		{"good", 0.9, 0.05, 0.05, api.VerdictAccept},
		{"follows is unsure but nothing is wrong", 0.5, 0.05, 0.2, api.VerdictAccept},
		{"just above reject", 0.36, 0.35, 0.35, api.VerdictAccept},
		{"does not follow", 0.35, 0.05, 0.05, api.VerdictReject},
		{"refusal", 0.9, 0.85, 0.05, api.VerdictReject},
		{"placeholder", 0.9, 0.05, 0.97, api.VerdictReject},
		{"maybe a refusal", 0.9, 0.36, 0.05, api.VerdictUncertain},
		{"maybe unfinished", 0.9, 0.05, 0.84, api.VerdictUncertain},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := &Loop{
				Judge:      &fakeDecider{p: tc.follows, refuses: tc.refuses, unfinished: tc.unfinished},
				Thresholds: delegate.Thresholds{Accept: 0.85, Reject: 0.35},
			}

			got, err := l.judge(context.Background(), "do it", "done")
			if err != nil {
				t.Fatal(err)
			}

			want := api.LoopJudge{Verdict: tc.want, Follows: tc.follows, Refuses: tc.refuses, Unfinished: tc.unfinished, Model: "judge-model"}
			if *got != want {
				t.Errorf("judge = %+v, want %+v", *got, want)
			}
		})
	}
}

// partialDecider leaves out one answer.
type partialDecider struct{ missing string }

func (p partialDecider) Ask(_ context.Context, _ string, qs map[string]d1.Question) (string, map[string]d1.Answer, error) {
	one := 1.0
	out := map[string]d1.Answer{}

	for id := range qs {
		if id != p.missing {
			out[id] = d1.Answer{Type: "noul", Noul: &one}
		}
	}

	return "m", out, nil
}

func TestJudgeFailsWithoutEveryAnswer(t *testing.T) {
	for id := range judgeQuestions {
		if out, err := (&Loop{Judge: partialDecider{id}}).judge(context.Background(), "do it", "done"); err == nil {
			t.Errorf("without %s: %+v, want an error", id, out)
		}
	}
}
