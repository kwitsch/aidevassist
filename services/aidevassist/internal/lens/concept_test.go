package lens

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/egress"
)

type fakeConcept struct {
	found []Finding
	err   error
	calls int
	task  string
	query string
	deny  []string
	end   func() // called with every answer, nil for nothing
}

func (f *fakeConcept) Ask(_ context.Context, _, task, query string, deny []string) ([]Finding, error) {
	f.calls++
	f.task, f.query, f.deny = task, query, deny

	if f.end != nil {
		f.end()
	}

	return f.found, f.err
}

func conceptEnv(c Concept) (*Env, Params, api.Lens) {
	env := &Env{Search: &fakeSearch{}, Slots: make(chan struct{}, 2), Concepts: map[string]Concept{"claude_p": c}}
	p := Params{Root: "/r", EvidenceLimit: 10, Timeout: time.Second, Task: "the task", ConceptMode: "claude_p"}

	return env, p, api.Lens{ID: "c", Kind: api.KindConcept, Query: "how is login handled"}
}

func TestConceptResolves(t *testing.T) {
	c := &fakeConcept{found: []Finding{{Path: "a/b.go", Line: 4, Role: "entry", Symbol: "Login"}, {Path: "c.go", Line: 9}}}
	env, p, l := conceptEnv(c)

	res, _ := env.Run(context.Background(), p, l)

	if res.Status != api.LensResolved || len(res.Evidence) != 2 || res.Backends[0] != "claude_p" {
		t.Fatalf("res = %+v", res)
	}

	if ev := res.Evidence[1]; ev.Via != "claude_p" || ev.Role != "related" || ev.Path != "c.go" {
		t.Fatalf("evidence = %+v", ev)
	}

	if c.task != "the task" || c.query != "how is login handled" {
		t.Fatalf("asked %q %q", c.task, c.query)
	}
}

func TestConceptWithoutAnEntryForTheModeIsOff(t *testing.T) {
	c := &fakeConcept{}

	for _, mode := range []string{"off", "", "opencode_run"} {
		env, p, l := conceptEnv(c)
		p.ConceptMode = mode

		res, _ := env.Run(context.Background(), p, l)
		if res.Status != api.LensUnresolved || !slices.Equal(res.Gaps, []string{`concept lenses are off: set explore.concept.mode = "claude_p" or "opencode_run"`}) || c.calls != 0 {
			t.Errorf("%q: res = %+v, %d calls", mode, res, c.calls)
		}
	}
}

func TestAnOpencodeConceptIsNamedAndKeptFromConfidentialFiles(t *testing.T) {
	claude, opencode := &fakeConcept{}, &fakeConcept{found: []Finding{{Path: "a.go", Line: 1}}}
	env, p, l := conceptEnv(claude)
	env.Concepts["opencode_run"] = opencode
	p.ConceptMode, p.Classes = "opencode_run", dataclass.Rules{C2: []string{"docs"}, C3: []string{"secrets"}}

	res, _ := env.Run(context.Background(), p, l)

	if claude.calls != 0 || len(res.Evidence) != 1 || res.Evidence[0].Via != "opencode_run" || !slices.Equal(res.Backends, []string{"opencode_run"}) {
		t.Errorf("res = %+v, claude called %d times", res, claude.calls)
	}

	if !slices.Equal(opencode.deny, []string{"docs", "secrets"}) {
		t.Errorf("deny = %q, want the C2 and the C3 patterns", opencode.deny)
	}
}

func TestABlockedConceptIsAnErrorWithTheBlock(t *testing.T) {
	env, p, l := conceptEnv(&fakeConcept{err: &egress.Blocked{Check: "secrets", Reason: "the payload holds a secret"}})

	res, _ := env.Run(context.Background(), p, l)
	if res.Status != api.LensError || !slices.Equal(res.Gaps, []string{"egress blocked by secrets: the payload holds a secret"}) {
		t.Errorf("res = %+v", res)
	}
}

func TestConceptNotInsideChildAgent(t *testing.T) {
	c := &fakeConcept{found: []Finding{{Path: "a.go", Line: 1}}}
	env, p, l := conceptEnv(c)
	p.Depth = 1

	res, _ := env.Run(context.Background(), p, l)

	if c.calls != 0 || res.Status != api.LensUnresolved || !strings.Contains(strings.Join(res.Gaps, " "), "nested") {
		t.Fatalf("calls = %d, res = %+v", c.calls, res)
	}
}

func TestConceptFailureBecomesGap(t *testing.T) {
	env, p, l := conceptEnv(&fakeConcept{err: errors.New("claude exited with status 1")})

	res, _ := env.Run(context.Background(), p, l)

	if res.Status != api.LensError || !strings.Contains(strings.Join(res.Gaps, " "), "claude exited") {
		t.Fatalf("res = %+v", res)
	}
}

func TestConceptDropsUnsafeFindings(t *testing.T) {
	c := &fakeConcept{found: []Finding{{Path: "../etc/passwd", Line: 1}, {Path: "/abs.go", Line: 1}, {Path: "ok.go", Line: 0}, {Path: "ok.go", Line: 2}}}
	env, p, l := conceptEnv(c)

	res, _ := env.Run(context.Background(), p, l)

	if len(res.Evidence) != 1 || res.Evidence[0].Line != 2 || !strings.Contains(strings.Join(res.Gaps, " "), "3 findings dropped") {
		t.Fatalf("res = %+v", res)
	}
}

func TestConceptHonorsEvidenceLimit(t *testing.T) {
	c := &fakeConcept{}
	for i := 1; i <= 5; i++ {
		c.found = append(c.found, Finding{Path: "f.go", Line: i})
	}

	env, p, l := conceptEnv(c)
	p.EvidenceLimit = 3

	res, _ := env.Run(context.Background(), p, l)

	if len(res.Evidence) != 3 || !res.Truncated || res.Total != 5 {
		t.Fatalf("res = %+v", res)
	}
}

func TestConceptEmptyAnswerIsUnresolved(t *testing.T) {
	env, p, l := conceptEnv(&fakeConcept{})

	res, _ := env.Run(context.Background(), p, l)

	if res.Status != api.LensUnresolved || !strings.Contains(strings.Join(res.Gaps, " "), "no finding") {
		t.Fatalf("res = %+v", res)
	}
}

type slowConcept struct{ deadline time.Duration }

func (s *slowConcept) Ask(ctx context.Context, _, _, _ string, _ []string) ([]Finding, error) {
	d, _ := ctx.Deadline()
	s.deadline = time.Until(d)

	return []Finding{{Path: "a.go", Line: 1}}, nil
}

func TestConceptUsesItsOwnTimeout(t *testing.T) {
	c := &slowConcept{}
	env, p, l := conceptEnv(c)
	p.Timeout, p.ConceptTimeout = time.Second, time.Minute

	env.Run(context.Background(), p, l)

	if c.deadline < 30*time.Second {
		t.Fatalf("deadline in %v, want about a minute", c.deadline)
	}
}

func TestConceptPassesTheDenyPatterns(t *testing.T) {
	c := &fakeConcept{}
	env, p, l := conceptEnv(c)
	p.Classes = dataclass.Rules{C2: []string{"docs"}, C3: []string{"secrets"}}

	env.Run(context.Background(), p, l)

	if !slices.Equal(c.deny, []string{"secrets"}) {
		t.Errorf("deny = %q, want the C3 patterns only", c.deny)
	}
}
