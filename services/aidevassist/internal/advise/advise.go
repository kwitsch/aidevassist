// Package advise asks a stronger model for a second opinion at a decision point of a session. It
// decides whether a consult may run (once at a time, a few per session, only for the main session, and
// a Claude reviewer only with a model above the caller's), collects the context and turns the answer
// into a verdict with advice. A refused or failed consult is an answer too: the caller goes on without
// advice.
package advise

import (
	"context"
	"errors"
	"log"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/child"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/delegate"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/egress"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/loop"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/record"
)

// Backends of a consult (advise.backend, advise.fallback).
const (
	backendClaudeP  = "claude_p"
	backendExternal = "external"
	backendOpencode = "opencode_run"
)

// minRetry is the time a second attempt needs to be worth starting.
const minRetry = 20 * time.Second

// Reviewer runs one consult; *claudep.Runner and *opencoderun.Runner implement it.
type Reviewer interface {
	Consult(ctx context.Context, c child.Consult) (*child.Reply, error)
}

// External sends a consult through the egress checks to the external model; *loop.Loop implements it.
type External interface {
	Run(ctx context.Context, eff *api.EffectiveConfig, req loop.Request) (*api.LoopOutput, error)
}

// Changes reads git status and the diff against HEAD without the files that match exclude;
// projcfg.ExecGit implements it.
type Changes interface {
	Changes(ctx context.Context, dir string, exclude []string) (status, diff string, err error)
}

// Advisor holds the settings of one loaded configuration (advise.*).
type Advisor struct {
	Mode      string
	Backend   string
	MaxCalls  int
	Subagents bool
	Timeout   time.Duration
	MaxAdvice int
	DiffBytes int
	Model     string
	Effort    string
	MaxTurns  int
	ConfigDir string
	Settle    time.Duration

	// Reviewer answers a brief or forks the session. ReviewerBackend says what it is: claude_p (also
	// when empty) or opencode_run. It also steps in for a failed external model.
	Reviewer        Reviewer
	ReviewerBackend string
	// Fallback is advise.fallback.
	Fallback string
	// Check scans the uncut diff before an opencode reviewer gets the cut one; nil for claude_p.
	Check func(ctx context.Context, text string) error

	External External
	Git      Changes
}

func (a *Advisor) opencode() bool { return a.ReviewerBackend == backendOpencode }

func (a *Advisor) reviewerBackend() string {
	if a.opencode() {
		return backendOpencode
	}

	return backendClaudeP
}

// Call is one advise call after the scope checks.
type Call struct {
	// Session is the key the calls are counted by.
	Session any
	// Nested is true for a call from an agent the daemon started itself.
	Nested bool
	Eff    *api.EffectiveConfig
	Root   string
	In     api.AdviseInput
}

// Result is the answer with what only the journal needs. Full is the uncut advice.
type Result struct {
	Out api.AdviseOutput
	// Repeated is true for the stored answer of a call that was sent again.
	Repeated bool
	Full     string
	CostUSD  float64
}

// Check validates an input. Its error is a *delegate.InputError.
func Check(in api.AdviseInput) error {
	switch in.Stage {
	case api.StagePlan, api.StageStuck, api.StageVerify:
	default:
		return delegate.Invalid("stage must be plan, stuck or verify")
	}

	switch {
	case strings.TrimSpace(in.Question) == "":
		return delegate.Invalid("question must not be blank")
	case len(in.Question) > api.MaxAdviseQuestion:
		return delegate.Invalid("question is longer than %d bytes", api.MaxAdviseQuestion)
	case len(in.Context) > api.MaxAdviseContext:
		return delegate.Invalid("context is longer than %d bytes", api.MaxAdviseContext)
	case len(in.Files) > api.MaxAdviseFiles:
		return delegate.Invalid("files must hold at most %d entries", api.MaxAdviseFiles)
	}

	for _, p := range in.Files {
		if !filepath.IsLocal(p) || p != filepath.Clean(p) || strings.ContainsFunc(p, unicode.IsControl) {
			return delegate.Invalid("invalid file path %q: files are relative to the root", p)
		}
	}

	return nil
}

// Run answers one checked call.
func (a *Advisor) Run(ctx context.Context, s *Sessions, c Call) *Result {
	begin := time.Now()

	if out, ok := s.stored(c.In.ToolUseID); ok {
		return &Result{Out: out, Repeated: true}
	}

	model, notes, reason := a.admit(c)
	if reason != "" {
		res := refused(reason)
		res.Out.CallsLeft = s.left(c.Session, a.MaxCalls)

		return res
	}

	left, busy, ok := s.begin(c.Session, a.MaxCalls)
	if !ok {
		reason = api.AdviseLimit
		if busy {
			reason = api.AdviseBusy
		}

		res := refused(reason)
		res.Out.CallsLeft = left

		return res
	}

	defer s.end(c.Session)

	ctx, cancel := context.WithTimeout(ctx, a.Timeout)
	defer cancel()

	res := a.consult(ctx, c, model)
	res.Out.Notes = append(notes, res.Out.Notes...)
	res.Out.CallsLeft = s.left(c.Session, a.MaxCalls)
	res.Out.Ms = time.Since(begin).Milliseconds()

	if res.Out.Status == api.AdviseOK {
		res.Full = res.Out.Advice
		if len(res.Full) > a.MaxAdvice {
			res.Out.Advice = strings.ToValidUTF8(res.Full[:a.MaxAdvice], "")
			res.Out.Notes = append(res.Out.Notes, "the advice is cut, the file at path has all of it")
		}
	}

	return res
}

// admit applies the rules that need no counter. It returns the reviewer model and notes, or the
// reason of a refusal.
func (a *Advisor) admit(c Call) (model string, notes []string, reason string) {
	switch {
	case a.Mode == "off":
		return "", nil, api.AdviseOff
	case c.Nested:
		return "", nil, api.AdviseNested
	case c.In.AgentID != "" && !a.Subagents:
		return "", nil, api.AdviseSubagent
	}

	if a.opencode() {
		// Models of other providers have no order either.
		return a.Model, nil, ""
	}

	model, note, ok := reviewer(a.Model, c.In.CallerModel)
	if a.Backend == backendExternal {
		// Models of other families have no order; the choice is the user's.
		return model, nil, ""
	}

	if !ok {
		return "", nil, api.AdviseNotStronger
	}

	if note != "" {
		notes = append(notes, note)
	}

	return model, notes, ""
}

func (a *Advisor) consult(ctx context.Context, c Call, model string) *Result {
	var notes []string

	switch {
	case a.Backend == backendExternal:
		res, note := a.external(ctx, c)
		if res != nil {
			return res
		}

		if model == "" && !a.opencode() {
			res = &Result{Out: api.AdviseOutput{Level: api.LevelBrief, Backend: backendExternal, Notes: []string{"the external model failed and no Claude model is stronger than yours"}}}

			return unavailable(res, api.AdviseUpstream)
		}

		notes = append(notes, note)
	case a.Mode == api.LevelFull && a.opencode():
		notes = append(notes, "level brief: opencode cannot fork a session")
	case a.Mode == api.LevelFull:
		res, note := a.full(ctx, c, model)
		if res != nil {
			return res
		}

		notes = append(notes, note)
	}

	res := a.brief(ctx, c, model)
	res.Out.Notes = append(notes, res.Out.Notes...)

	return res
}

// full forks the calling session. It returns no result, and a note, when the consult should go on
// with level brief.
func (a *Advisor) full(ctx context.Context, c Call, model string) (*Result, string) {
	if c.In.AgentID != "" {
		return nil, "level brief: a subagent has no session of its own to fork"
	}

	transcript, err := checkTranscript(a.ConfigDir, c.In.TranscriptPath)
	if err != nil {
		log.Printf("advise: %v", err)

		return nil, "level brief: no session reference (is the aidevassist plugin installed?)"
	}

	settle(ctx, transcript, a.Settle)

	reply, err := a.Reviewer.Consult(ctx, child.Consult{
		Dir: c.Eff.Home, Model: model, Effort: a.Effort, Transcript: transcript, ConfigDir: a.ConfigDir,
		Input: prompt(c.In, api.LevelFull, ""), Schema: schema,
	})
	if err != nil {
		if deadline, ok := ctx.Deadline(); ctx.Err() == nil && ok && time.Until(deadline) > minRetry {
			log.Printf("advise: forking the session failed: %s", loop.FailureClass(err))

			return nil, "level brief: the session could not be forked"
		}

		return a.failed(err, api.LevelFull, model), ""
	}

	return a.answered(reply, api.LevelFull, model), ""
}

func (a *Advisor) brief(ctx context.Context, c Call, model string) *Result {
	rules := projcfg.Rules(c.Eff)
	deny, floor, source := rules.C3, dataclass.C3, api.LevelBrief

	if a.opencode() {
		if reason := rules.RefuseNamed(c.Root, dataclass.C2, c.In.Files...); reason != "" {
			return a.failed(&egress.Blocked{Check: "class", Reason: reason}, api.LevelBrief, model)
		}

		deny, floor, source = rules.Restricted(dataclass.C2), dataclass.C2, sourceOpencode
	}

	changes, uncut, notes := a.changes(ctx, c, floor)

	var (
		reply *child.Reply
		err   error
	)

	if uncut != "" && a.opencode() {
		err = a.scan(ctx, uncut)
	}

	if err == nil {
		reply, err = a.Reviewer.Consult(ctx, child.Consult{
			Dir: c.Root, Model: model, Effort: a.Effort, MaxTurns: a.MaxTurns, ConfigDir: a.ConfigDir,
			Input: prompt(c.In, source, changes), Schema: schema, Deny: deny,
		})
	}

	var res *Result
	if err != nil {
		res = a.failed(err, api.LevelBrief, model)
	} else {
		res = a.answered(reply, api.LevelBrief, model)
	}

	res.Out.Notes = append(notes, res.Out.Notes...)

	return res
}

// scan clears a diff that is cut for an opencode reviewer: the scan of the runner sees only what is left.
func (a *Advisor) scan(ctx context.Context, diff string) error {
	if a.Check == nil {
		return errors.New("advise: no secret scan is set")
	}

	err := a.Check(ctx, diff)
	if ctx.Err() != nil {
		return ctx.Err()
	}

	return err
}

// external asks the external model. It returns no result, and a note, when the reviewer should
// answer instead: the endpoint failed or its answer was rejected.
func (a *Advisor) external(ctx context.Context, c Call) (*Result, string) {
	changes, _, notes := a.changes(ctx, c, dataclass.C2)

	// The reviewer that steps in needs time too.
	first, cancel := context.WithTimeout(ctx, a.Timeout*6/10)
	defer cancel()

	// The loop and the egress gate read the files below the home of their configuration. The consult
	// is about the working tree of the call, like the diff, so that tree stands in for it.
	eff := *c.Eff
	eff.Home = c.Root

	// Subagent: the loop must not start a child of its own in place of the external model.
	out, err := a.External.Run(first, &eff, loop.Request{Prompt: prompt(c.In, backendExternal, changes), Files: c.In.Files, Subagent: true})

	res := &Result{Out: api.AdviseOutput{Level: api.LevelBrief, Backend: backendExternal, Notes: notes}}

	switch {
	case errors.Is(err, loop.ErrInvalidRequest):
		res.Out.Notes = append(res.Out.Notes, "refused before anything was sent: "+err.Error())

		return unavailable(res, api.AdviseEgress), ""
	case err != nil:
		log.Printf("advise: external: %s", loop.FailureClass(err))

		return unavailable(res, api.AdviseUpstream), ""
	case out.Check != "":
		res.Out.Notes = append(res.Out.Notes, "blocked by the egress check "+out.Check+": "+out.Reason)

		return unavailable(res, api.AdviseEgress), ""
	case out.Text == "" && out.Fallback == "":
		res.Out.Notes = append(res.Out.Notes, "no external model is configured (advise.external.model or llm.models)")

		return unavailable(res, api.AdviseUpstream), ""
	case out.Text == "":
		name := "Claude"
		if a.Fallback == backendOpencode {
			name = "opencode"
		}

		return nil, "answered by " + name + ": the external model failed (" + out.Fallback + ")"
	}

	res.Out.Status, res.Out.Model = api.AdviseOK, out.Model
	res.Out.Verdict, res.Out.Advice = splitVerdict(out.Text)

	return res, ""
}

// changes returns the text about uncommitted work for the prompt, empty when it was not asked for.
// uncut is the whole diff when the text holds a cut one, else empty.
// Files of class floor and stricter are left out of the status and the diff, and the headings say so.
func (a *Advisor) changes(ctx context.Context, c Call, floor dataclass.Class) (text, uncut string, notes []string) {
	if !c.In.Diff {
		return "", "", nil
	}

	rules := projcfg.Rules(c.Eff)
	exclude := rules.Restricted(floor)

	status, diff, err := a.Git.Changes(ctx, c.Root, exclude)
	if err != nil {
		log.Printf("advise: %v", err)

		return "", "", []string{"git status and diff could not be read"}
	}

	// The record of the call holds the cut diff: a secret across the cut must still be found.
	record.Guard(ctx, diff)

	cut, was := delegate.CutMiddle(diff, a.DiffBytes)
	if was {
		uncut = diff
		notes = append(notes, "the diff was cut in the middle for the reviewer")
	}

	without := ""

	if len(exclude) > 0 {
		left := "C3"
		if floor < dataclass.C3 {
			left = "C2 and C3"
		}

		without = " (without files of class " + left + ")"
		status = visibleStatus(status, rules, c.Root, floor)
	}

	return "git status --porcelain" + without + ":\n" + status + "\n\n" + "git diff HEAD" + without + ":\n" + cut, uncut, notes
}

// visibleStatus returns the lines of a porcelain status whose paths are all below class floor: the
// status holds the names of the changed files. A line that cannot be read is left out.
func visibleStatus(status string, rules dataclass.Rules, root string, floor dataclass.Class) string {
	var kept []string

	for line := range strings.SplitSeq(status, "\n") {
		paths, ok := statusPaths(line)
		if !ok {
			continue
		}

		if !slices.ContainsFunc(paths, func(p string) bool {
			class, _ := rules.OfResolved(root, p)

			return class >= floor
		}) {
			kept = append(kept, line)
		}
	}

	return strings.Join(kept, "\n")
}

// statusPaths returns the paths of one line of git status --porcelain: "XY path" or, for a rename
// or copy, "XY from -> to". Git quotes a path with a space or a special character like a C string.
func statusPaths(line string) (paths []string, ok bool) {
	if len(line) < 4 || line[2] != ' ' {
		return nil, false
	}

	for rest := line[3:]; ; {
		var (
			name string
			more bool
		)

		if strings.HasPrefix(rest, `"`) {
			quoted, err := strconv.QuotedPrefix(rest)
			if err != nil {
				return nil, false
			}

			if name, err = strconv.Unquote(quoted); err != nil {
				return nil, false
			}

			if rest = rest[len(quoted):]; rest != "" {
				if rest, more = strings.CutPrefix(rest, " -> "); !more {
					return nil, false
				}
			}
		} else {
			name, rest, more = strings.Cut(rest, " -> ")
		}

		paths = append(paths, name)

		if !more {
			return paths, true
		}
	}
}

func (a *Advisor) answered(r *child.Reply, level, requested string) *Result {
	res := &Result{CostUSD: r.CostUSD, Out: api.AdviseOutput{Status: api.AdviseOK, Level: level, Backend: a.reviewerBackend(), Model: r.Model}}

	if res.Out.Model == "" {
		res.Out.Model = requested
		res.Out.Notes = append(res.Out.Notes, "the answer does not confirm the requested model")
	}

	var ok bool
	if res.Out.Verdict, res.Out.Advice, ok = structured(r.Structured); !ok {
		res.Out.Verdict, res.Out.Advice = splitVerdict(r.Text)
		res.Out.Notes = append(res.Out.Notes, "the reviewer did not follow the answer format")
	}

	if strings.TrimSpace(res.Out.Advice) == "" {
		return unavailable(res, api.AdviseEmpty)
	}

	return res
}

func (a *Advisor) failed(err error, level, model string) *Result {
	res := &Result{Out: api.AdviseOutput{Level: level, Backend: a.reviewerBackend(), Model: model}}

	if blocked, ok := errors.AsType[*egress.Blocked](err); ok {
		log.Printf("advise: %s: blocked (%s)", level, blocked.Check)

		res.Out.Notes = append(res.Out.Notes, "blocked by the egress check "+blocked.Check+": "+blocked.Reason)

		return unavailable(res, api.AdviseEgress)
	}

	// The class only: the error text can quote the conversation.
	log.Printf("advise: %s: %s", level, loop.FailureClass(err))

	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return unavailable(res, api.AdviseTimeout)
	}

	return unavailable(res, api.AdviseChild)
}

func unavailable(res *Result, reason string) *Result {
	res.Out.Status, res.Out.Reason, res.Out.Verdict, res.Out.Advice = api.AdviseUnavailable, reason, "", ""
	res.Out.Message = "No advice this time. Go on without it and do not ask the same question again."

	return res
}

var refusals = map[string]string{
	api.AdviseOff:         "The advisor is switched off (advise.mode).",
	api.AdviseLimit:       "This session has used all its consults (advise.max_calls).",
	api.AdviseSubagent:    "Only the main session may ask for advice (advise.subagents).",
	api.AdviseNotStronger: "There is no stronger model than yours to ask (advise.claude_p.model).",
	api.AdviseBusy:        "Another consult of this session is still running.",
	api.AdviseNested:      "An agent started by the daemon may not ask for advice.",
}

func refused(reason string) *Result {
	return &Result{Out: api.AdviseOutput{Status: api.AdviseRefused, Reason: reason,
		Message: refusals[reason] + " Go on without advice and do not ask again."}}
}
