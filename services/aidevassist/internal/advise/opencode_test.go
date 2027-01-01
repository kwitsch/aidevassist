package advise

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/child"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/egress"
)

func opencodeAdvisor(r *fakeReviewer) *Advisor {
	a := advisor(r)
	a.Backend, a.ReviewerBackend, a.Model = backendOpencode, backendOpencode, "acme/big"
	a.Check = func(context.Context, string) error { return nil }

	return a
}

// asFallback makes the reviewer step in for an external model that failed.
func asFallback(a *Advisor) *Advisor {
	a.Backend, a.Fallback, a.External = backendExternal, backendOpencode, &fakeExternal{out: api.LoopOutput{Fallback: "llm_failed"}}

	return a
}

func classified(c *Call) {
	c.Eff.Entries = []api.ConfigEntry{{Key: "data_classes.c2", Value: []string{"docs"}}, {Key: "data_classes.c3", Value: []string{"secrets"}}}
}

func TestOpencodeReviews(t *testing.T) {
	for name, asked := range map[string]bool{"backend": false, "fallback": true} {
		r := &fakeReviewer{}
		a := opencodeAdvisor(r)

		var notes []string
		if asked {
			a, notes = asFallback(a), []string{"answered by opencode: the external model failed (llm_failed)"}
		}

		// The strongest caller is not refused: models of other families have no order.
		out := a.Run(context.Background(), NewSessions(), call(func(c *Call) {
			classified(c)
			c.In.CallerModel, c.In.Files, c.In.Diff = "claude-fable-5-2", []string{"a.go"}, true
		})).Out

		if out.Status != api.AdviseOK || out.Backend != "opencode_run" || out.Level != api.LevelBrief || !slices.Equal(out.Notes, notes) {
			t.Errorf("%s: out = %+v", name, out)
		}

		c := r.got[0]
		if c.Model != "acme/big" || c.Transcript != "" || !slices.Equal(c.Deny, []string{"docs", "secrets"}) {
			t.Errorf("%s: consult = %+v", name, c)
		}

		if !strings.Contains(c.Input, "can read it (Read, Glob).") || strings.Contains(c.Input, "Grep") || !strings.Contains(c.Input, "git diff HEAD (without files of class C2 and C3):\n") {
			t.Errorf("%s: prompt = %s", name, c.Input)
		}

		if excluded := a.Git.(*fakeGit).excluded; !slices.Equal(excluded[len(excluded)-1], []string{"docs", "secrets"}) {
			t.Errorf("%s: excluded = %q", name, excluded)
		}
	}
}

func TestOpencodeCannotForkASession(t *testing.T) {
	dir, transcript := configDir(t)
	r := &fakeReviewer{}
	a := opencodeAdvisor(r)
	a.Mode, a.ConfigDir = api.LevelFull, dir

	out := a.Run(context.Background(), NewSessions(), call(func(c *Call) { c.In.TranscriptPath = transcript })).Out
	if out.Status != api.AdviseOK || out.Level != api.LevelBrief || !slices.Equal(out.Notes, []string{"level brief: opencode cannot fork a session"}) || len(r.got) != 1 || r.got[0].Transcript != "" {
		t.Errorf("out = %+v, consults %+v", out, r.got)
	}
}

func TestOpencodeGetsNoNamedConfidentialFile(t *testing.T) {
	for name, a := range map[string]*Advisor{"backend": opencodeAdvisor(&fakeReviewer{}), "fallback": asFallback(opencodeAdvisor(&fakeReviewer{}))} {
		out := a.Run(context.Background(), NewSessions(), call(func(c *Call) {
			classified(c)
			c.In.Files, c.In.Diff = []string{"docs/plan.md"}, true
		})).Out

		if out.Status != api.AdviseUnavailable || out.Reason != api.AdviseEgress || out.Backend != "opencode_run" ||
			!slices.Contains(out.Notes, "blocked by the egress check class: docs/plan.md is C2 (data_classes.c2 pattern docs)") {
			t.Errorf("%s: out = %+v", name, out)
		}

		if r := a.Reviewer.(*fakeReviewer); len(r.got) != 0 {
			t.Errorf("%s: %d consults", name, len(r.got))
		}

		if n := len(a.Git.(*fakeGit).excluded); name == "backend" && n != 0 {
			t.Errorf("git was asked %d times before the refusal", n)
		}
	}
}

func TestABlockedConsultSaysSo(t *testing.T) {
	block := &egress.Blocked{Check: "secrets", Reason: "the payload holds a secret"}
	r := &fakeReviewer{answers: []func(context.Context) (*child.Reply, error){func(context.Context) (*child.Reply, error) { return nil, block }}}

	out := opencodeAdvisor(r).Run(context.Background(), NewSessions(), call(nil)).Out
	if out.Status != api.AdviseUnavailable || out.Reason != api.AdviseEgress || !slices.Equal(out.Notes, []string{"blocked by the egress check secrets: the payload holds a secret"}) {
		t.Errorf("out = %+v", out)
	}
}

// The reviewer gets the cut diff, so a key across the cut is found in the uncut one.
func TestTheUncutDiffIsScanned(t *testing.T) {
	diff := strings.Repeat("h", 55) + "-----BEGIN KEY" + strings.Repeat("m", 100) + "END KEY-----" + strings.Repeat("t", 60)

	for name, c := range map[string]struct {
		diff  string
		scans int
		ok    bool
	}{"cut": {diff, 1, false}, "whole": {"+short", 0, true}} {
		r, scans := &fakeReviewer{}, 0
		a := opencodeAdvisor(r)
		a.Git = &fakeGit{status: " M a.go", diff: c.diff}
		a.Check = func(_ context.Context, text string) error {
			scans++

			if text == diff {
				return &egress.Blocked{Check: "secrets", Reason: "the payload holds a secret"}
			}

			return nil
		}

		out := a.Run(context.Background(), NewSessions(), call(func(c *Call) { c.In.Diff = true })).Out
		if (out.Status == api.AdviseOK) != c.ok || scans != c.scans || (len(r.got) == 1) != c.ok || (!c.ok && out.Reason != api.AdviseEgress) {
			t.Errorf("%s: out = %+v, %d scans, %d consults", name, out, scans, len(r.got))
		}
	}
}

func TestAContextThatEndsDuringTheScanIsATimeout(t *testing.T) {
	r := &fakeReviewer{}
	a := opencodeAdvisor(r)
	a.Git = &fakeGit{status: " M a.go", diff: strings.Repeat("x", 500)}

	ctx, cancel := context.WithCancel(context.Background())
	a.Check = func(context.Context, string) error { cancel(); return errors.New("blocked") }

	if out := a.Run(ctx, NewSessions(), call(func(c *Call) { c.In.Diff = true })).Out; out.Reason != api.AdviseTimeout || len(r.got) != 0 {
		t.Errorf("out = %+v, %d consults", out, len(r.got))
	}

	a.Check = nil
	if out := a.Run(context.Background(), NewSessions(), call(func(c *Call) { c.In.Diff = true })).Out; out.Reason != api.AdviseChild || len(r.got) != 0 {
		t.Errorf("without a scan: out = %+v, %d consults", out, len(r.got))
	}
}
