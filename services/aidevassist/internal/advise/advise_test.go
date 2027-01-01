package advise

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/claudep"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/delegate"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/loop"
)

// fakeReviewer answers the consults in order and records them.
type fakeReviewer struct {
	got     []claudep.Consult
	answers []func(ctx context.Context) (*claudep.Reply, error)
}

func (f *fakeReviewer) Consult(ctx context.Context, c claudep.Consult) (*claudep.Reply, error) {
	f.got = append(f.got, c)

	if n := len(f.got) - 1; n < len(f.answers) {
		return f.answers[n](ctx)
	}

	return good(ctx)
}

func good(context.Context) (*claudep.Reply, error) {
	return &claudep.Reply{Structured: json.RawMessage(`{"verdict":"adjust","advice":"check a.go:3"}`), Model: "claude-opus-5-6", CostUSD: 0.5}, nil
}

func fails(context.Context) (*claudep.Reply, error) {
	return nil, errors.New("exit status 1: secret text")
}

// fakeGit answers with a fixed status and diff and records what was to be left out.
type fakeGit struct {
	status, diff string
	excluded     [][]string
}

func (g *fakeGit) Changes(_ context.Context, _ string, exclude []string) (string, string, error) {
	g.excluded = append(g.excluded, exclude)

	return g.status, g.diff, nil
}

type fakeExternal struct {
	got  loop.Request
	home string
	out  api.LoopOutput
	err  error
}

func (f *fakeExternal) Run(_ context.Context, eff *api.EffectiveConfig, req loop.Request) (*api.LoopOutput, error) {
	f.got, f.home = req, eff.Home
	if f.err != nil {
		return nil, f.err
	}

	out := f.out

	return &out, nil
}

func advisor(r *fakeReviewer) *Advisor {
	return &Advisor{Mode: api.LevelBrief, Backend: backendClaudeP, MaxCalls: 2, Timeout: time.Minute, MaxAdvice: 1000, DiffBytes: 100,
		Model: "auto", Effort: "medium", MaxTurns: 12, Reviewer: r, Git: &fakeGit{status: " M a.go", diff: "-old\n+new"}}
}

func call(mutate func(*Call)) Call {
	c := Call{Session: "s1", Eff: &api.EffectiveConfig{Home: "/home"}, Root: "/root", In: api.AdviseInput{Stage: api.StagePlan, Question: "Is the plan sound?", CallerModel: "claude-sonnet-5-6"}}
	if mutate != nil {
		mutate(&c)
	}

	return c
}

func TestCheck(t *testing.T) {
	ok := api.AdviseInput{Stage: "verify", Question: "q", Files: []string{"a/b.go"}}
	if err := Check(ok); err != nil {
		t.Errorf("valid input: %v", err)
	}

	for name, mutate := range map[string]func(*api.AdviseInput){
		"no stage":         func(in *api.AdviseInput) { in.Stage = "" },
		"unknown stage":    func(in *api.AdviseInput) { in.Stage = "later" },
		"blank question":   func(in *api.AdviseInput) { in.Question = " \n" },
		"long question":    func(in *api.AdviseInput) { in.Question = strings.Repeat("q", api.MaxAdviseQuestion+1) },
		"long context":     func(in *api.AdviseInput) { in.Context = strings.Repeat("c", api.MaxAdviseContext+1) },
		"too many files":   func(in *api.AdviseInput) { in.Files = slices.Repeat([]string{"a"}, api.MaxAdviseFiles+1) },
		"file outside":     func(in *api.AdviseInput) { in.Files = []string{"../x"} },
		"absolute file":    func(in *api.AdviseInput) { in.Files = []string{"/etc/passwd"} },
		"file with a line": func(in *api.AdviseInput) { in.Files = []string{"a\nb"} },
	} {
		in := ok
		mutate(&in)

		var bad *delegate.InputError
		if err := Check(in); !errors.As(err, &bad) {
			t.Errorf("%s: %v, want an InputError", name, err)
		}
	}
}

func TestReviewerRanksAboveTheCaller(t *testing.T) {
	for _, c := range []struct{ configured, caller, want string }{
		{"auto", "claude-haiku-5-5", "opus"},
		{"auto", "claude-sonnet-5-6", "opus"},
		{"auto", "claude-opus-5-6", "fable"},
		{"auto", "claude-fable-5-2", ""},
		{"auto", "", "opus"},
		{"opus", "claude-sonnet-5-6", "opus"},
		{"opus", "claude-opus-5-6[1m]", ""},
		{"sonnet", "claude-opus-5-6", ""},
		{"claude-fable-5-2", "claude-opus-5-6", "claude-fable-5-2"},
		{"some-new-model", "claude-opus-5-6", "some-new-model"},
	} {
		got, note, ok := reviewer(c.configured, c.caller)
		if got != c.want || ok != (c.want != "") || (note != "") != (c.caller == "") {
			t.Errorf("reviewer(%q, %q) = %q, %q, %v; want %q", c.configured, c.caller, got, note, ok, c.want)
		}
	}
}

func TestRefusalsStartNoChild(t *testing.T) {
	for name, c := range map[string]struct {
		reason  string
		advisor func(*Advisor)
		call    func(*Call)
	}{
		"off":          {api.AdviseOff, func(a *Advisor) { a.Mode = "off" }, nil},
		"nested":       {api.AdviseNested, nil, func(c *Call) { c.Nested = true }},
		"subagent":     {api.AdviseSubagent, nil, func(c *Call) { c.In.AgentID = "a1" }},
		"not stronger": {api.AdviseNotStronger, nil, func(c *Call) { c.In.CallerModel = "claude-fable-5-2" }},
	} {
		r := &fakeReviewer{}
		a := advisor(r)

		if c.advisor != nil {
			c.advisor(a)
		}

		out := a.Run(context.Background(), NewSessions(), call(c.call)).Out
		if out.Status != api.AdviseRefused || out.Reason != c.reason || out.Message == "" || out.CallsLeft != 2 || len(r.got) != 0 {
			t.Errorf("%s: %+v, %d consults", name, out, len(r.got))
		}
	}
}

func TestBriefConsult(t *testing.T) {
	r := &fakeReviewer{}
	s := NewSessions()

	res := advisor(r).Run(context.Background(), s, call(func(c *Call) {
		c.In.Context, c.In.Files, c.In.Diff = "the user wants X", []string{"a.go"}, true
	}))

	if out := res.Out; out.Status != api.AdviseOK || out.Verdict != "adjust" || out.Advice != "check a.go:3" || out.Model != "claude-opus-5-6" ||
		out.Level != api.LevelBrief || out.CallsLeft != 1 || len(out.Notes) != 0 || res.CostUSD != 0.5 {
		t.Errorf("result = %+v", res)
	}

	c := r.got[0]
	if c.Dir != "/root" || c.Model != "opus" || c.Effort != "medium" || c.MaxTurns != 12 || c.Transcript != "" {
		t.Errorf("consult = %+v", c)
	}

	for _, want := range []string{"Is the plan sound?", "the user wants X", "a.go", " M a.go", "+new", "git diff HEAD:\n", "commit to an approach"} {
		if !strings.Contains(c.Input, want) {
			t.Errorf("the prompt lacks %q:\n%s", want, c.Input)
		}
	}
}

func TestALongDiffIsCutInTheMiddle(t *testing.T) {
	r := &fakeReviewer{}
	a := advisor(r)
	head, tail := strings.Repeat("h", 60), strings.Repeat("t", 40)
	a.Git = &fakeGit{status: " M a.go", diff: head + strings.Repeat("m", 50) + tail}

	out := a.Run(context.Background(), NewSessions(), call(func(c *Call) { c.In.Diff = true })).Out

	if out.Status != api.AdviseOK || !slices.Equal(out.Notes, []string{"the diff was cut in the middle for the reviewer"}) {
		t.Errorf("result = %+v", out)
	}

	if want := head + "\n[... 50 bytes cut ...]\n" + tail; !strings.Contains(r.got[0].Input, want) {
		t.Errorf("the prompt lacks %q:\n%s", want, r.got[0].Input)
	}
}

func TestCallsPerSessionAreLimited(t *testing.T) {
	r := &fakeReviewer{answers: []func(context.Context) (*claudep.Reply, error){good, fails}}
	a, s := advisor(r), NewSessions()

	var got []string
	for range 3 {
		got = append(got, a.Run(context.Background(), s, call(nil)).Out.Reason)
	}

	// A failed consult cost money too, so it counts.
	if !slices.Equal(got, []string{"", api.AdviseChild, api.AdviseLimit}) {
		t.Errorf("reasons = %v", got)
	}

	if out := a.Run(context.Background(), s, call(func(c *Call) { c.Session = "s2" })).Out; out.Status != api.AdviseOK {
		t.Errorf("another session: %+v", out)
	}

	s.now = func() time.Time { return time.Now().Add(keep + time.Hour) }

	if out := a.Run(context.Background(), s, call(nil)).Out; out.Status != api.AdviseOK {
		t.Errorf("a day later: %+v", out)
	}
}

func TestOneConsultPerSessionAtATime(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	r := &fakeReviewer{answers: []func(context.Context) (*claudep.Reply, error){func(ctx context.Context) (*claudep.Reply, error) {
		close(started)
		<-release

		return good(ctx)
	}}}
	a, s := advisor(r), NewSessions()
	done := make(chan struct{})

	go func() { a.Run(context.Background(), s, call(nil)); close(done) }()

	<-started

	if out := a.Run(context.Background(), s, call(nil)).Out; out.Reason != api.AdviseBusy || out.CallsLeft != 1 {
		t.Errorf("second call = %+v", out)
	}

	close(release)
	<-done

	if out := a.Run(context.Background(), s, call(nil)).Out; out.Status != api.AdviseOK {
		t.Errorf("after the first ended: %+v", out)
	}
}

func TestARepeatedCallGetsTheStoredAnswer(t *testing.T) {
	r := &fakeReviewer{}
	a, s := advisor(r), NewSessions()
	c := call(func(c *Call) { c.In.ToolUseID = "toolu_1" })

	first := a.Run(context.Background(), s, c)
	s.Store("toolu_1", first.Out)

	if again := a.Run(context.Background(), s, c); !again.Repeated || again.Out.Advice != first.Out.Advice || len(r.got) != 1 {
		t.Errorf("again = %+v, %d consults", again, len(r.got))
	}
}

func TestAnswersThatNeedCare(t *testing.T) {
	long := strings.Repeat("ä", 600)

	for name, c := range map[string]struct {
		reply  claudep.Reply
		status string
		check  func(api.AdviseOutput) bool
	}{
		"prose with a verdict": {claudep.Reply{Text: "**VERDICT: stop**\n\nno", Model: "m"}, api.AdviseOK, func(o api.AdviseOutput) bool { return o.Verdict == "stop" && o.Advice == "no" && len(o.Notes) == 1 }},
		"prose without":        {claudep.Reply{Text: "just text", Model: "m"}, api.AdviseOK, func(o api.AdviseOutput) bool { return o.Verdict == "" && o.Advice == "just text" }},
		"empty":                {claudep.Reply{Structured: json.RawMessage(`{"verdict":"proceed","advice":" "}`), Model: "m"}, api.AdviseUnavailable, func(o api.AdviseOutput) bool { return o.Reason == api.AdviseEmpty && o.Verdict == "" }},
		"another model":        {claudep.Reply{Text: "x"}, api.AdviseOK, func(o api.AdviseOutput) bool { return o.Model == "opus" && strings.Contains(o.Notes[0], "confirm") }},
		"long":                 {claudep.Reply{Structured: json.RawMessage(`{"verdict":"proceed","advice":"` + long + `"}`), Model: "m"}, api.AdviseOK, func(o api.AdviseOutput) bool { return len(o.Advice) == 1000 && strings.Contains(o.Notes[0], "cut") }},
	} {
		r := &fakeReviewer{answers: []func(context.Context) (*claudep.Reply, error){func(context.Context) (*claudep.Reply, error) { return &c.reply, nil }}}

		res := advisor(r).Run(context.Background(), NewSessions(), call(nil))
		if res.Out.Status != c.status || !c.check(res.Out) {
			t.Errorf("%s: %+v", name, res.Out)
		}

		if name == "long" && res.Full != long {
			t.Error("Full is cut")
		}
	}
}

func TestATimeoutIsNamed(t *testing.T) {
	r := &fakeReviewer{answers: []func(context.Context) (*claudep.Reply, error){func(ctx context.Context) (*claudep.Reply, error) {
		<-ctx.Done()

		return nil, ctx.Err()
	}}}
	a := advisor(r)
	a.Timeout = 20 * time.Millisecond

	if out := a.Run(context.Background(), NewSessions(), call(nil)).Out; out.Status != api.AdviseUnavailable || out.Reason != api.AdviseTimeout {
		t.Errorf("out = %+v", out)
	}
}

// configDir returns a Claude configuration directory with the transcript of a session.
func configDir(t *testing.T) (dir, transcript string) {
	t.Helper()

	dir = t.TempDir()
	transcript = filepath.Join(dir, "projects", "-p", "s.jsonl")

	for _, p := range []string{transcript, filepath.Join(dir, "projects", "-p", "s", "subagents", "agent-1.jsonl"), filepath.Join(dir, "projects", "x.txt"), filepath.Join(dir, "outside.jsonl")} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	return dir, transcript
}

func TestFullForksTheSession(t *testing.T) {
	dir, transcript := configDir(t)
	r := &fakeReviewer{}
	a := advisor(r)
	a.Mode, a.ConfigDir = api.LevelFull, dir

	out := a.Run(context.Background(), NewSessions(), call(func(c *Call) { c.In.TranscriptPath, c.In.Diff = transcript, true })).Out
	if out.Status != api.AdviseOK || out.Level != api.LevelFull || len(out.Notes) != 0 {
		t.Errorf("out = %+v", out)
	}

	if c := r.got[0]; c.Transcript != transcript || c.Dir != "/home" || c.ConfigDir != dir || !strings.Contains(c.Input, "not its author") || strings.Contains(c.Input, "git diff") {
		t.Errorf("consult = %+v", c)
	}
}

func TestFullFallsBackToBrief(t *testing.T) {
	dir, transcript := configDir(t)

	for name, c := range map[string]struct {
		path  string
		agent string
		fail  bool
		note  string
	}{
		"no path":        {"", "", false, "session reference"},
		"outside":        {filepath.Join(dir, "outside.jsonl"), "", false, "session reference"},
		"up and out":     {filepath.Join(dir, "projects", "..", "outside.jsonl"), "", false, "session reference"},
		"not a jsonl":    {filepath.Join(dir, "projects", "x.txt"), "", false, "session reference"},
		"of a subagent":  {filepath.Join(dir, "projects", "-p", "s", "subagents", "agent-1.jsonl"), "", false, "session reference"},
		"missing":        {filepath.Join(dir, "projects", "gone.jsonl"), "", false, "session reference"},
		"from a agent":   {transcript, "a1", false, "subagent"},
		"the fork fails": {transcript, "", true, "could not be forked"},
	} {
		r := &fakeReviewer{}
		if c.fail {
			r.answers = append(r.answers, fails)
		}

		a := advisor(r)
		a.Mode, a.ConfigDir, a.Subagents = api.LevelFull, dir, true

		out := a.Run(context.Background(), NewSessions(), call(func(k *Call) { k.In.TranscriptPath, k.In.AgentID = c.path, c.agent })).Out
		if out.Status != api.AdviseOK || out.Level != api.LevelBrief || len(out.Notes) != 1 || !strings.Contains(out.Notes[0], c.note) || out.CallsLeft != 1 {
			t.Errorf("%s: %+v", name, out)
		}

		if last := r.got[len(r.got)-1]; last.Transcript != "" {
			t.Errorf("%s: the second consult forks again", name)
		}
	}
}

func TestExternalConsultRefusedBeforeSending(t *testing.T) {
	refusal := fmt.Errorf("%w: prompt and files hold 2000000 bytes, at most 1048576 are allowed", loop.ErrInvalidRequest)

	r := &fakeReviewer{}
	a := advisor(r)
	a.Backend, a.External = backendExternal, &fakeExternal{err: refusal}

	out := a.Run(context.Background(), NewSessions(), call(func(c *Call) { c.In.Files = []string{"big.txt"} })).Out
	if out.Status != api.AdviseUnavailable || out.Reason != api.AdviseEgress {
		t.Errorf("out = %+v, want unavailable with egress", out)
	}

	if want := "refused before anything was sent: " + refusal.Error(); !slices.Equal(out.Notes, []string{want}) {
		t.Errorf("notes = %q, want %q", out.Notes, want)
	}

	if len(r.got) != 0 {
		t.Errorf("a Claude reviewer stepped in %d times", len(r.got))
	}
}

func TestExternalConsult(t *testing.T) {
	for name, c := range map[string]struct {
		out    api.LoopOutput
		caller string
		status string
		check  func(api.AdviseOutput) bool
	}{
		"answered": {api.LoopOutput{Text: "VERDICT: proceed\nfine", Model: "big"}, "claude-fable-5-2", api.AdviseOK, func(o api.AdviseOutput) bool {
			return o.Backend == "external" && o.Model == "big" && o.Verdict == "proceed"
		}},
		"blocked": {api.LoopOutput{Check: "secrets", Reason: "found one"}, "claude-sonnet-5-6", api.AdviseUnavailable, func(o api.AdviseOutput) bool {
			return o.Reason == api.AdviseEgress && strings.Contains(o.Notes[0], "secrets")
		}},
		"no model": {api.LoopOutput{Reason: "no_model"}, "claude-sonnet-5-6", api.AdviseUnavailable, func(o api.AdviseOutput) bool { return o.Reason == api.AdviseUpstream }},
		"failed": {api.LoopOutput{Fallback: "llm_failed"}, "claude-sonnet-5-6", api.AdviseOK, func(o api.AdviseOutput) bool {
			return o.Backend == "claude_p" && strings.Contains(o.Notes[0], "llm_failed")
		}},
		"failed, no one": {api.LoopOutput{Fallback: "llm_failed"}, "claude-fable-5-2", api.AdviseUnavailable, func(o api.AdviseOutput) bool { return o.Reason == api.AdviseUpstream }},
	} {
		e := &fakeExternal{out: c.out}
		a := advisor(&fakeReviewer{})
		a.Mode, a.Backend, a.External = api.LevelFull, backendExternal, e

		out := a.Run(context.Background(), NewSessions(), call(func(k *Call) {
			k.In.CallerModel, k.In.Files, k.In.TranscriptPath = c.caller, []string{"a.go"}, "/some/transcript.jsonl"
		})).Out
		if out.Status != c.status || !c.check(out) {
			t.Errorf("%s: %+v", name, out)
		}

		if !e.got.Subagent || !slices.Equal(e.got.Files, []string{"a.go"}) || strings.Contains(e.got.Prompt, "transcript") {
			t.Errorf("%s: request = %+v", name, e.got)
		}
	}
}

func TestSettleWaitsForAGrowingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t")
	_ = os.WriteFile(path, nil, 0o600)

	go func() {
		for i := range 4 {
			time.Sleep(100 * time.Millisecond)

			_ = os.WriteFile(path, make([]byte, i+1), 0o600)
		}
	}()

	begin := time.Now()
	settle(context.Background(), path, 5*time.Second)

	if took := time.Since(begin); took < 600*time.Millisecond || took > 3*time.Second {
		t.Errorf("settled after %s", took)
	}
}

// Every recipient reads the diff under its own rule, also when Claude steps in for the external model.
func TestTheDiffLeavesOutWhatTheReviewerMayNotSee(t *testing.T) {
	r, e := &fakeReviewer{}, &fakeExternal{out: api.LoopOutput{Fallback: "llm_failed"}}
	a := advisor(r)
	a.Backend, a.External = backendExternal, e

	res := a.Run(context.Background(), NewSessions(), call(func(c *Call) {
		c.In.Diff = true
		c.Eff.Entries = []api.ConfigEntry{{Key: "data_classes.c2", Value: []string{"docs"}}, {Key: "data_classes.c3", Value: []string{"secrets"}}}
	}))
	if res.Out.Status != api.AdviseOK || len(r.got) != 1 {
		t.Fatalf("result = %+v, %d consults", res.Out, len(r.got))
	}

	excluded := a.Git.(*fakeGit).excluded
	if len(excluded) != 2 || !slices.Equal(excluded[0], []string{"docs", "secrets"}) || !slices.Equal(excluded[1], []string{"secrets"}) {
		t.Errorf("excluded = %q, want C2 and C3 for external, C3 for Claude", excluded)
	}

	if !strings.Contains(e.got.Prompt, "git diff HEAD (without files of class C2 and C3):\n") {
		t.Errorf("external prompt = %s", e.got.Prompt)
	}

	if !strings.Contains(r.got[0].Input, "git diff HEAD (without files of class C3):\n") || !slices.Equal(r.got[0].Deny, []string{"secrets"}) {
		t.Errorf("consult = %+v", r.got[0])
	}
}

// The loop and the egress gate read the named files below the home of the configuration they get,
// so an external consult on another working tree must hand them that tree.
func TestExternalConsultReadsTheFilesOfTheRoot(t *testing.T) {
	e := &fakeExternal{out: api.LoopOutput{Text: "VERDICT: proceed\nfine", Model: "big"}}
	a := advisor(&fakeReviewer{})
	a.Backend, a.External = backendExternal, e

	c := call(func(c *Call) {
		c.In.Files = []string{"a.go"}
		c.Eff.CommonDir, c.Eff.FileSHA256 = "/home/.git", "abc"
		c.Eff.Entries = []api.ConfigEntry{{Key: "data_classes.c3", Value: []string{"secrets"}}}
	})

	if out := a.Run(context.Background(), NewSessions(), c).Out; out.Status != api.AdviseOK {
		t.Fatalf("out = %+v", out)
	}

	if e.home != "/root" {
		t.Errorf("the external consult reads files below %q, want the root /root", e.home)
	}

	if c.Eff.Home != "/home" {
		t.Errorf("the session's configuration was changed: home = %q", c.Eff.Home)
	}
}

// The status holds file names. A name the recipient may not see is left out like its diff.
func TestTheStatusLeavesOutWhatTheReviewerMayNotSee(t *testing.T) {
	r, e := &fakeReviewer{}, &fakeExternal{out: api.LoopOutput{Fallback: "llm_failed"}}
	a := advisor(r)
	a.Backend, a.External = backendExternal, e
	a.Git = &fakeGit{diff: "+new", status: strings.Join([]string{
		" M a.go",
		" M docs/plan.md",
		"?? secrets/",
		"R  old.go -> secrets/moved.go",
		"R  docs/was.md -> now.md",
		`A  "docs/with space.md"`,
		`?? "secrets/\303\244.txt"`,
		"?? b.go",
	}, "\n")}

	res := a.Run(context.Background(), NewSessions(), call(func(c *Call) {
		c.In.Diff = true
		c.Eff.Entries = []api.ConfigEntry{{Key: "data_classes.c2", Value: []string{"docs"}}, {Key: "data_classes.c3", Value: []string{"secrets"}}}
	}))
	if res.Out.Status != api.AdviseOK || len(r.got) != 1 {
		t.Fatalf("result = %+v, %d consults", res.Out, len(r.got))
	}

	for _, leaked := range []string{"docs", "secrets", "old.go", "now.md"} {
		if strings.Contains(e.got.Prompt, leaked) {
			t.Errorf("the external prompt names %q:\n%s", leaked, e.got.Prompt)
		}
	}

	if want := "git status --porcelain (without files of class C2 and C3):\n M a.go\n?? b.go\n\n"; !strings.Contains(e.got.Prompt, want) {
		t.Errorf("the external prompt lacks %q:\n%s", want, e.got.Prompt)
	}

	claude := r.got[0].Input
	if strings.Contains(claude, "secrets") || strings.Contains(claude, "old.go") {
		t.Errorf("the prompt of the Claude reviewer names a C3 file:\n%s", claude)
	}

	want := "git status --porcelain (without files of class C3):\n M a.go\n M docs/plan.md\nR  docs/was.md -> now.md\nA  \"docs/with space.md\"\n?? b.go\n\n"
	if !strings.Contains(claude, want) {
		t.Errorf("the prompt of the Claude reviewer lacks %q:\n%s", want, claude)
	}
}
