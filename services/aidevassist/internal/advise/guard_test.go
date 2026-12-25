package advise

import (
	"context"
	"strings"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/record/recordtest"
)

// The reviewer gets a cut diff; the scan of the debug record gets all of it.
func TestTheUncutDiffIsGuarded(t *testing.T) {
	r := &fakeReviewer{}
	a := advisor(r)
	a.Git = &fakeGit{status: " M a.go", diff: strings.Repeat("h", 60) + "CUTAWAY" + strings.Repeat("t", 60)}

	got := recordtest.Run(t, func(ctx context.Context) {
		a.Run(ctx, NewSessions(), call(func(c *Call) { c.In.Diff = true }))
	})

	if !strings.Contains(got.Scanned, "CUTAWAY") {
		t.Error("the scan did not get the uncut diff")
	}

	if len(r.got) != 1 || strings.Contains(r.got[0].Input, "CUTAWAY") {
		t.Error("the prompt holds the part that was cut away")
	}
}
