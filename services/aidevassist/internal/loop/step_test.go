package loop

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/egress"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/record/recordtest"
)

func TestExternalStep(t *testing.T) {
	f := newFixture(t, answered, egress.BackendExternal)

	ask := func() (map[string]any, *api.LoopOutput, string) {
		t.Helper()

		var out *api.LoopOutput

		got := recordtest.Run(t, func(ctx context.Context) {
			var err error
			if out, err = f.l.Run(ctx, f.eff(egress.BackendExternal), summarizeReq); err != nil {
				t.Fatal(err)
			}
		})

		steps := got.Kind("external")
		if len(steps) != 1 {
			t.Fatalf("%d external steps, want 1", len(steps))
		}

		return steps[0], out, got.Scanned
	}

	step, out, scanned := ask()
	if step["prompt"] != "Summarize" || step["answer"] != externalAnswer || step["model"] != "real-model" || step["error"] != nil || out.Text != externalAnswer {
		t.Errorf("step = %v, output = %+v", step, out)
	}

	if strings.Contains(scanned, "package a") || strings.Contains(scanned, loopToken) {
		t.Error("the appended file or the token is in the record")
	}

	f.llm.set(func(m *llmMock) { m.status = http.StatusBadRequest })

	step, out, _ = ask()
	if step["error"] == nil || step["answer"] != nil || step["model"] != "m1" || out.Fallback != "llm_failed" {
		t.Errorf("failed request: step = %v, output = %+v", step, out)
	}
}
