package claudep

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/child"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/record/recordtest"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/sched"
)

func TestChildStep(t *testing.T) {
	const private = "value-of-the-environment"

	good, _ := fake(t, "echo answer")
	failing, _ := fake(t, "echo partial; echo broken >&2; exit 3")
	hanging, _ := fake(t, "echo partial; exec sleep 30")
	loud, _ := fake(t, fmt.Sprintf("head -c %d /dev/zero | tr '\\0' x", child.MaxOutput+10))

	full := runner(good)
	full.Limit = sched.New(1)

	release, err := full.Limit.Acquire(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	for name, c := range map[string]struct {
		runner *Runner
		stdout any
		failed bool
	}{
		"success":      {runner(good), "answer\n", false},
		"exit error":   {runner(failing), "partial\n", true},
		"failed start": {runner("/nonexistent/claude"), "", true},
		"slot wait":    {full, "", true},
		"killed":       {runner(hanging), "partial\n", true},
		"cut stdout":   {runner(loud), map[string]any{"omittedBytes": float64(child.MaxOutput)}, false},
	} {
		t.Run(name, func(t *testing.T) {
			var (
				out []byte
				err error
			)

			env := []string{"PATH=" + os.Getenv("PATH"), "PRIVATE=" + private}

			got := recordtest.Run(t, func(ctx context.Context) {
				limit := 10 * time.Second
				if name == "killed" {
					limit = time.Second
				}

				ctx, cancel := context.WithTimeout(ctx, limit)
				defer cancel()

				if name == "slot wait" {
					cancel()
				}

				out, err = c.runner.run(ctx, t.TempDir(), env, []string{"-p", "--model", "haiku"}, "the prompt")
			})

			steps := got.Kind("child")
			if len(steps) != 1 {
				t.Fatalf("%d child steps, want 1", len(steps))
			}

			step := steps[0]
			if fmt.Sprint(step["args"]) != "[-p --model haiku]" || step["stdin"] != "the prompt" || fmt.Sprint(step["stdout"]) != fmt.Sprint(c.stdout) {
				t.Errorf("step = %.300v", step)
			}

			if (err != nil) != c.failed || (step["error"] != nil) != c.failed || (c.failed && (step["error"] != err.Error() || out != nil)) {
				t.Errorf("err = %v, output %.50q, step error %v", err, out, step["error"])
			}

			if name == "slot wait" && !errors.Is(err, ErrSlotWait) {
				t.Errorf("err = %v, want ErrSlotWait", err)
			}

			if name == "killed" && !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("err = %v, want the deadline", err)
			}

			if strings.Contains(got.Scanned, private) {
				t.Error("the environment of the child is in the record")
			}
		})
	}
}
