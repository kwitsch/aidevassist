// Package loop runs the generative loops of the daemon's tools. The backend of each call follows the
// egress policy. claude_p runs a `claude -p` child and opencode_run an `opencode run` child in the
// repository; when one fails the controlling session is told to do the work itself
// ({route:"claude"}). external sends exactly the bytes the egress gate cleared to llm.url, has the
// decision backend judge the answer, audits the outcome, and runs the child of loop.fallback once
// when the request or the judge fails. Instructions that leave the judge no room for an answer pass
// the egress checks but are not sent: the call continues as after a judge failure. An egress block
// sends nothing and routes to claude without trying the child of loop.fallback: no backend is
// switched silently. The same holds when the check of a remote decision endpoint blocks the judge:
// the task was sent then, but its answer stays unjudged and is not returned. With Request.Subagent,
// claude_p and opencode_run never run a child and route the call to claude with the reason subagent.
// route runs no model at all: every call routes to claude with the reason policy, and it has no size
// or file check. Before claude_p, opencode_run or external is used, a prompt and files over 1 MiB,
// or a file that cannot be read as a regular file, is refused with ErrInvalidRequest; only a
// claude_p or opencode_run call with Request.Subagent has no such limit. A named file of the data
// class C3 is refused with ErrInvalidRequest for every backend: its content may go nowhere, so
// nobody is told to read it.
package loop

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/d1"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/delegate"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/egress"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/llm"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/record"
)

// ErrInvalidRequest is a request the loop refuses before any child or egress check runs. It covers
// a payload over the limit, a file that cannot be read, see egress.CheckPayload, and a file of class C3.
var ErrInvalidRequest = errors.New("loop: invalid request")

// RouteClaude tells the caller that the controlling session does the work.
const RouteClaude = "claude"

const (
	// llmTimeout bounds one request to llm.url, so that the judge and the fallback keep time within
	// the caller's deadline.
	llmTimeout = 3 * time.Minute
	// reasonNoModel routes an external call to claude when llm.models is empty.
	reasonNoModel = "no_model"
	// reasonSubagent routes a Request.Subagent call to claude wherever a child would run.
	reasonSubagent = "subagent"
	// reasonPolicy is the reason of the route backend: loop.backend hands every call to claude.
	reasonPolicy = "policy"
)

// Judge questions about an external answer, asked together in one request.
const (
	askFollows    = "follows"
	askRefuses    = "refuses"
	askUnfinished = "unfinished"
)

// judgeQuestions ask for one property each. The judge sees no file content, so it cannot tell
// whether an answer is correct; a single question that also asks for that stays below gates.accept
// for most good answers.
var judgeQuestions = map[string]d1.Question{
	askFollows:    {Type: "noul", Instructions: "Does the answer carry out the instructions?"},
	askRefuses:    {Type: "noul", Instructions: "Does the answer refuse, or only announce or promise the work instead of doing it?"},
	askUnfinished: {Type: "noul", Instructions: "Does the answer break off in the middle or leave parts as placeholders?"},
}

// Outcomes of a cleared external call: the result of its "sent" audit line, and the fallback
// labels (llm_failed, judge_rejected, judge_failed, instructions_too_long). instructions_too_long is
// a label only: such a call is cleared but never sent, so it has no "sent" line.
const (
	resultAccepted        = "accepted"
	resultRejected        = "rejected"
	resultJudgeFailed     = "judge_failed"
	resultLLMFailed       = "llm_failed"
	fallbackJudgeRejected = "judge_rejected"
	fallbackTooLong       = "instructions_too_long"
)

// Request is one generative call.
type Request struct {
	// Prompt is required.
	Prompt string
	// Files are paths relative to the repository root.
	Files []string
	// Subagent hands the call to the controlling session wherever claude_p or opencode_run would run
	// a child: in their modes and as the fallback after external. No child is started.
	Subagent bool
}

// LLM holds the settings of the external endpoint as plain values; the client is built per call.
type LLM struct {
	URL       string // llm.url
	TokenFile string // llm.token_file
	MaxTokens int    // llm.max_tokens
	Effort    string // reasoning_effort, "" for the client's default
}

// Child runs one generative prompt with read-only tools in root; *claudep.Runner and
// *opencoderun.Runner implement it. deny are patterns relative to root that it must not read.
type Child interface {
	Generate(ctx context.Context, root, input string, deny []string) (string, error)
}

// Loop runs generative calls. Claude is shared with the concept lenses; Gate is the egress gate of
// the same configuration (Gate.Model is llm.models[0], empty when unset); Judge is the
// configuration's decision client and Thresholds are gates.accept and gates.reject.
type Loop struct {
	// Claude and Opencode run the children of claude_p and opencode_run.
	Claude, Opencode Child
	// Fallback is loop.fallback: the child that runs after a failed external call; empty means claude_p.
	Fallback   string
	Gate       *egress.Gate
	LLM        LLM
	Judge      delegate.Decider
	Thresholds delegate.Thresholds
}

// Run validates the request, picks the backend through the egress policy and runs it. The answer
// is in Text. It adds no deadline of its own: ctx must carry one.
func (l *Loop) Run(ctx context.Context, eff *api.EffectiveConfig, req Request) (*api.LoopOutput, error) {
	if err := validate(eff, req); err != nil {
		return nil, err
	}

	d := l.Gate.Policy(eff)

	// The route backend starts no child and reads and sends nothing, so it has no limit.
	if d.Backend == egress.BackendRoute {
		return &api.LoopOutput{Backend: d.Backend, Source: d.Source, Route: RouteClaude, Reason: reasonPolicy}, nil
	}

	external := d.Backend == egress.BackendExternal

	// A subagent call of claude_p or opencode_run starts no child and sends nothing, so it has no limit.
	if external || !req.Subagent {
		if err := egress.CheckPayload(eff.Home, req.Prompt, req.Files); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalidRequest, err)
		}
	}

	if !external {
		return l.runChild(ctx, eff, req, d.Backend, &api.LoopOutput{Source: d.Source}), nil
	}

	return l.external(ctx, eff, req, d.Source)
}

// runChild runs one child of backend (claude_p or opencode_run) and fills out with its answer, or
// with the route to claude. opencode can send what it reads to any provider: it gets no named C2 file
// and must not read one. With req.Subagent no child starts: the call routes to claude with the reason
// subagent, and a backend already set (external, before a fallback) is kept.
func (l *Loop) runChild(ctx context.Context, eff *api.EffectiveConfig, req Request, backend string, out *api.LoopOutput) *api.LoopOutput {
	if req.Subagent {
		if out.Backend == "" {
			out.Backend = backend
		}

		out.Route, out.Reason = RouteClaude, reasonSubagent

		return out
	}

	out.Backend = backend

	rules := projcfg.Rules(eff)
	child, deny := l.Claude, rules.C3

	if backend == egress.BackendOpencode {
		if reason := rules.RefuseNamed(eff.Home, dataclass.C2, req.Files...); reason != "" {
			out.Route, out.Reason, out.Check = RouteClaude, reason, "class"

			return out
		}

		child, deny = l.Opencode, rules.Restricted(dataclass.C2)
	}

	text, err := child.Generate(ctx, eff.Home, claudePrompt(req), deny)

	var blocked *egress.Blocked

	switch {
	case errors.As(err, &blocked):
		// A block says nothing about the backend, and no other one is tried.
		out.Route, out.Reason, out.Check = RouteClaude, blocked.Reason, blocked.Check
		log.Printf("loop: %s blocked (%s)", backend, blocked.Check)
	case err != nil:
		out.Route, out.Reason = RouteClaude, FailureClass(err)
		// The error text is never logged: the child's output can echo the payload.
		log.Printf("loop: %s failed (%s)", backend, out.Reason)
	default:
		out.Text = text
	}

	return out
}

// external sends the cleared bytes to llm.url, judges the answer and falls back once to the child of
// loop.fallback when the request or the judge fails. Cleared instructions that leave the judge no room for an
// answer take that fallback without being sent. A judge whose own egress check blocks ends the call without
// the fallback. Only an error of the gate that is not a block is returned.
func (l *Loop) external(ctx context.Context, eff *api.EffectiveConfig, req Request, source string) (*api.LoopOutput, error) {
	out := &api.LoopOutput{Backend: egress.BackendExternal, Source: source}

	if l.Gate.Model == "" {
		log.Print("loop: external: llm.models is empty")

		out.Route, out.Reason = RouteClaude, reasonNoModel

		return out, nil
	}

	cleared, err := l.Gate.Check(ctx, eff, egress.Payload{Text: req.Prompt, Files: req.Files})
	if err != nil {
		var blocked *egress.Blocked
		if !errors.As(err, &blocked) {
			return nil, err
		}

		// A block sends nothing and tries no other backend.
		out.Route, out.Reason, out.Check = RouteClaude, blocked.Reason, blocked.Check

		return out, nil
	}

	// An answer has at least one byte. Without room for it the judge would have to fail, so nothing is
	// sent. This comes after the gate: a blocked call must not reach a child.
	if len(judgeState(req.Prompt, "")) >= api.MaxRankState {
		log.Print("loop: external: not sent, the instructions leave the judge no room for an answer")

		out.Fallback = fallbackTooLong

		return l.fallback(ctx, eff, req, out), nil
	}

	out.Bytes = cleared.Bytes

	reply, err := l.ask(ctx, cleared)
	if err != nil {
		// Never the error text: it can echo the endpoint's message.
		class := llm.Class(err)
		if class == "" {
			class = FailureClass(err)
		}

		log.Printf("loop: external: llm failed (%s)", class)
		l.sent(cleared, l.Gate.Model, resultLLMFailed)

		out.Fallback = resultLLMFailed

		return l.fallback(ctx, eff, req, out), nil
	}

	out.Model = reply.Model
	if out.Model == "" {
		out.Model = l.Gate.Model
	}

	verdict, err := l.judge(ctx, req.Prompt, reply.Content)

	var blocked *egress.Blocked

	switch {
	case errors.As(err, &blocked):
		// As for a block of the call itself, no other backend is tried. The task did go to llm.url.
		log.Printf("loop: external: judge blocked (%s)", blocked.Check)
		l.sent(cleared, out.Model, resultJudgeFailed)

		out.Fallback, out.Route, out.Reason, out.Check = resultJudgeFailed, RouteClaude, blocked.Reason, blocked.Check

		return out, nil
	case err != nil:
		log.Printf("loop: external: judge failed (%s)", FailureClass(err))
		l.sent(cleared, out.Model, resultJudgeFailed)

		out.Fallback = resultJudgeFailed
	case verdict.Verdict != api.VerdictAccept:
		l.sent(cleared, out.Model, resultRejected)

		out.Judge, out.Fallback = verdict, fallbackJudgeRejected
	default:
		l.sent(cleared, out.Model, resultAccepted)

		out.Judge, out.Text = verdict, reply.Content

		return out, nil
	}

	return l.fallback(ctx, eff, req, out), nil
}

// externalStep is what a debug record holds of one request to llm.url: not the files appended to it.
type externalStep struct {
	Prompt string `json:"prompt"`
	Answer string `json:"answer,omitempty"`
	Model  string `json:"model,omitempty"`
	Error  string `json:"error,omitempty"`
	Ms     int64  `json:"ms"`
}

// ask sends the cleared bytes, see chat, and adds the step to the debug record of the call.
func (l *Loop) ask(ctx context.Context, cleared *egress.Cleared) (*llm.Reply, error) {
	start := time.Now()
	reply, err := l.chat(ctx, cleared)

	step := externalStep{Prompt: cleared.Text, Model: l.Gate.Model, Ms: time.Since(start).Milliseconds()}
	if err != nil {
		step.Error = err.Error()
	} else {
		step.Answer = reply.Content
		if reply.Model != "" {
			step.Model = reply.Model
		}
	}

	record.Step(ctx, "external", step)

	return reply, err
}

// chat sends the cleared bytes with their fixed framing to llm.url as one user message.
func (l *Loop) chat(ctx context.Context, cleared *egress.Cleared) (*llm.Reply, error) {
	client, err := llm.New(l.LLM.URL, l.LLM.TokenFile)
	if err != nil {
		return nil, err
	}

	client.MaxTokens, client.Timeout = l.LLM.MaxTokens, llmTimeout

	return client.Chat(ctx, llm.Request{Model: l.Gate.Model, ReasoningEffort: l.LLM.Effort, Messages: []llm.Message{{Role: "user", Content: externalPrompt(cleared)}}})
}

// judgeState is the text the judge sees.
func judgeState(instructions, answer string) string {
	return "Instructions:\n" + instructions + "\n\nAnswer:\n" + answer
}

// judge asks the decision backend whether answer carries out the instructions. The state holds the
// instructions and the answer only, never file content, and at most api.MaxRankState bytes. The
// answer is rejected when it does not follow the instructions (at or below the reject threshold) or
// surely has a defect (at or above accept), accepted when both defects are ruled out (at or below
// reject), and uncertain otherwise.
func (l *Loop) judge(ctx context.Context, instructions, answer string) (*api.LoopJudge, error) {
	state := judgeState(instructions, answer)
	if len(state) > api.MaxRankState {
		return nil, fmt.Errorf("loop: the judge state takes %d bytes, at most %d are allowed", len(state), api.MaxRankState)
	}

	if l.Judge == nil {
		return nil, errors.New("loop: no decision backend")
	}

	model, answers, err := l.Judge.Ask(ctx, state, judgeQuestions)
	if err != nil {
		return nil, err
	}

	for id := range judgeQuestions {
		if answers[id].Noul == nil {
			return nil, fmt.Errorf("loop: the judge gave no answer for %q", id)
		}
	}

	out := &api.LoopJudge{
		Verdict:    api.VerdictUncertain,
		Follows:    *answers[askFollows].Noul,
		Refuses:    *answers[askRefuses].Noul,
		Unfinished: *answers[askUnfinished].Noul,
		Model:      model,
	}

	defect := max(out.Refuses, out.Unfinished)

	switch {
	case out.Follows <= l.Thresholds.Reject || defect >= l.Thresholds.Accept:
		out.Verdict = api.VerdictReject
	case defect <= l.Thresholds.Reject:
		out.Verdict = api.VerdictAccept
	}

	return out, nil
}

// fallback runs the child of loop.fallback exactly once after a failed or unsent external call (with
// req.Subagent it routes to claude with the reason subagent instead), unless ctx is already done; then
// the call routes to claude with the reason of ctx.
func (l *Loop) fallback(ctx context.Context, eff *api.EffectiveConfig, req Request, out *api.LoopOutput) *api.LoopOutput {
	backend := l.Fallback
	if backend == "" {
		backend = egress.BackendClaudeP
	}

	if err := ctx.Err(); err != nil {
		out.Route, out.Reason = RouteClaude, FailureClass(err)
		log.Printf("loop: external: no time left for the %s fallback (%s)", backend, out.Reason)

		return out
	}

	return l.runChild(ctx, eff, req, backend, out)
}

// sent writes the outcome line of a cleared call. A write error is logged and changes nothing: the
// data may already have left, and withholding the answer would not undo that.
func (l *Loop) sent(cleared *egress.Cleared, model, result string) {
	if err := l.Gate.Sent(cleared, model, result); err != nil {
		log.Printf("loop: egress audit of a sent call: %v", err)
	}
}

// externalPrompt is the cleared text, then each cleared file framed by its relative path.
func externalPrompt(c *egress.Cleared) string {
	var b strings.Builder

	b.WriteString(c.Text)

	for _, f := range c.Files {
		b.WriteString("\n\n--- file: " + f.Path + " ---\n")
		b.Write(f.Data)
		b.WriteString("\n--- end of file ---")
	}

	return b.String()
}

func validate(eff *api.EffectiveConfig, req Request) error {
	switch {
	case eff == nil:
		return fmt.Errorf("%w: no effective configuration", ErrInvalidRequest)
	case eff.Home == "":
		return fmt.Errorf("%w: no repository", ErrInvalidRequest)
	case strings.TrimSpace(req.Prompt) == "":
		return fmt.Errorf("%w: empty prompt", ErrInvalidRequest)
	}

	for _, p := range req.Files {
		// The prompts name every file on a line of its own, so a control character could forge lines.
		if !filepath.IsLocal(p) || p != filepath.Clean(p) || strings.ContainsFunc(p, unicode.IsControl) {
			return fmt.Errorf("%w: invalid file path %q", ErrInvalidRequest, p)
		}
	}

	if reason := projcfg.Rules(eff).RefuseNamed(eff.Home, dataclass.C3, req.Files...); reason != "" {
		return fmt.Errorf("%w: %s", ErrInvalidRequest, reason)
	}

	return nil
}

// FailureClass is the reason of a failed child or request: timeout, canceled or failed. It never
// holds text of the error.
func FailureClass(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	default:
		return "failed"
	}
}

// claudePrompt is the prompt plus the list of files the child reads with its own tools.
func claudePrompt(req Request) string {
	if len(req.Files) == 0 {
		return req.Prompt
	}

	var b strings.Builder

	b.WriteString(req.Prompt)
	b.WriteString("\n\nFiles (relative to the current directory):\n")

	for _, p := range req.Files {
		b.WriteString("- " + p + "\n")
	}

	return b.String()
}
