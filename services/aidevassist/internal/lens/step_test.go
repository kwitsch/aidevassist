package lens

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/search"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/record/recordtest"
)

func TestFilterStep(t *testing.T) {
	hits := search.Result{Hits: []search.Hit{{Path: "a.go", Line: 1}, {Path: "b.go", Line: 2}}, Total: 2}

	filtered := func(j Judge) (map[string]any, api.LensResult) {
		t.Helper()

		e, p := judged(&fakeSearch{res: hits}, nil)
		e.Judge = j

		var res api.LensResult

		got := recordtest.Run(t, func(ctx context.Context) {
			res, _ = e.Run(ctx, p, api.Lens{ID: "l", Kind: api.KindText, Query: "parse"})
		}).Kind("filter")
		if len(got) != 1 {
			t.Fatalf("%d filter steps, want 1", len(got))
		}

		return got[0], res
	}

	step, res := filtered(&fakeJudge{scores: map[string]float64{"a.go:1": 0.95, "b.go:2": 0.1}})
	if step["query"] != "parse" || len(step["items"].([]any)) != 2 || fmt.Sprint(step["scores"]) != "[0.95 0.1]" || step["reject"] != 0.35 || fmt.Sprint(step["dropped"]) != "[1]" || step["error"] != nil {
		t.Errorf("step = %v", step)
	}

	if len(res.Evidence) != 1 || !res.Filtered {
		t.Errorf("result = %+v", res)
	}

	step, res = filtered(&fakeJudge{err: errors.New("decision model: status 500")})
	if step["error"] != "decision model: status 500" || step["scores"] != nil || fmt.Sprint(step["dropped"]) != "[]" || res.Filtered || len(res.Evidence) != 2 {
		t.Errorf("failed judge: step = %v, result = %+v", step, res)
	}

	step, res = filtered(shortJudge{})
	if step["error"] != "decision model answered 1 scores for 2 items" || fmt.Sprint(step["scores"]) != "[0.1]" || fmt.Sprint(step["dropped"]) != "[]" || res.Filtered || len(res.Evidence) != 2 {
		t.Errorf("score count mismatch: step = %v, result = %+v", step, res)
	}
}

// shortJudge answers one score whatever it is asked.
type shortJudge struct{}

func (shortJudge) Score(context.Context, string, string, []string) ([]float64, int, error) {
	return []float64{0.1}, 0, nil
}
