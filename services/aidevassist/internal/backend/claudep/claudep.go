// Package claudep starts `claude -p` children: concept questions answered in the working tree with
// read-only tools (Ask), and schema-constrained decision answers without tools (Structured).
package claudep

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/child"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/record"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/sched"
)

// noAdvisor keeps Claude Code from adding its own advisor, a second model without a cap, to a child.
const noAdvisor = "CLAUDE_CODE_DISABLE_ADVISOR_TOOL=1"

// Names of the shared child code that callers of this package use.
type (
	// Finding is one location the agent named.
	Finding = child.Finding
	// Consult is one question to a reviewer model.
	Consult = child.Consult
	// Reply is the answer of a consult.
	Reply = child.Reply
)

// ErrSlotWait is child.ErrSlotWait: no child ran, so the error says nothing about claude.
var ErrSlotWait = child.ErrSlotWait

// Runner starts claude children, at most Limit at a time over everything that shares the limit.
type Runner struct {
	// Bin is the absolute path of claude, or a name found on PATH.
	Bin   string
	Model string
	// BudgetUSD caps the spend of one child; 0 sets no cap.
	BudgetUSD float64
	// Limit is shared with every other user of claude children.
	Limit *sched.Sched
	// Grace is the time between SIGTERM and SIGKILL when a child must stop.
	Grace time.Duration
}

// Ask runs one question with cwd = root and returns the findings. deny are patterns relative to root
// that the child must not read, see denyArgs. The wait for a child slot and the run share ctx.
func (r *Runner) Ask(ctx context.Context, root, task, query string, deny []string) ([]Finding, error) {
	out, err := r.run(ctx, root, append(os.Environ(), api.EnvDepth+"=1"), append(r.readOnlyArgs(), denyArgs(deny)...), child.ConceptPrompt("Read, Grep and Glob", task, query))
	if err != nil {
		return nil, err
	}

	return parse(out)
}

// readOnlyArgs is the argv of a child that works in a working tree with read-only tools. It loads
// no settings: `-p` asks for no trust, so the hooks in a repository's .claude/settings.json would run.
func (r *Runner) readOnlyArgs() []string {
	args := []string{"-p", "--output-format", "json", "--no-session-persistence", "--strict-mcp-config", "--setting-sources=",
		"--permission-mode", "dontAsk", "--tools", "Read,Grep,Glob"}
	if r.Model != "" {
		args = append(args, "--model", r.Model)
	}

	return append(args, r.budgetArgs()...)
}

// budgetArgs caps the spend of a child, if the runner has a budget.
func (r *Runner) budgetArgs() []string {
	if r.BudgetUSD <= 0 {
		return nil
	}

	return []string{"--max-budget-usd", strconv.FormatFloat(r.BudgetUSD, 'f', -1, 64)}
}

// denyArgs are the rules that keep a child's file tools away from patterns relative to its working
// directory. The flag takes any number of values, so it goes last. A Read rule covers Grep and Glob
// on a best-effort basis only.
func denyArgs(patterns []string) []string {
	if len(patterns) == 0 {
		return nil
	}

	args := []string{"--disallowedTools"}
	for _, pattern := range dataclass.Expand(patterns) {
		args = append(args, "Read(./"+pattern+")")
	}

	return args
}

// Generate runs one generative prompt with cwd = root and read-only tools and returns the
// envelope's result text. deny is as for Ask. The child carries EXPLORE_DEPTH=1 and
// AIDEVASSIST_DECIDE_CHILD=1 and no CLAUDECODE. Errors of the slot wait and the run keep ctx's
// error, so callers can classify them.
func (r *Runner) Generate(ctx context.Context, root, input string, deny []string) (string, error) {
	out, err := r.run(ctx, root, append(decideEnv(os.Environ()), api.EnvDepth+"=1"), append(r.readOnlyArgs(), denyArgs(deny)...), input)
	if err != nil {
		return "", err
	}

	return generated(out)
}

// generated reads the result text of a claude JSON envelope.
func generated(raw []byte) (string, error) {
	env, err := open(raw)
	if err != nil {
		return "", err
	}

	if strings.TrimSpace(env.Result) == "" {
		return "", errors.New("claude's answer is empty")
	}

	return env.Result, nil
}

// run runs one child in dir with env, args and stdin, returns its stdout and adds the step to the
// debug record of the call. See child.Run for the errors.
func (r *Runner) run(ctx context.Context, dir string, env, args []string, stdin string) ([]byte, error) {
	var out child.Limited

	start := time.Now()
	err := child.Run(ctx, child.Process{
		Name: "claude", Bin: r.Bin, Dir: dir, Args: args, Env: slices.Concat(env, []string{noAdvisor}),
		Stdin: stdin, Stdout: &out, Limit: r.Limit, Grace: r.Grace,
	})

	var stdout any = out.String()
	if out.Len() >= child.MaxOutput {
		stdout = record.Omitted{Bytes: child.MaxOutput}
	}

	child.Step(ctx, args, stdin, stdout, time.Since(start), err)

	if err != nil {
		return nil, err
	}

	return out.Bytes(), nil
}

// envelope is the answer of `claude -p --output-format json`.
type envelope struct {
	IsError    bool            `json:"is_error"`
	Result     string          `json:"result"`
	Structured json.RawMessage `json:"structured_output"`
	ModelUsage map[string]struct {
		CostUSD float64 `json:"costUSD"`
	} `json:"modelUsage"`
}

// open reads the envelope a child printed. One that reports an error is an error.
func open(raw []byte) (envelope, error) {
	var env envelope
	if err := json.Unmarshal(bytes.TrimSpace(raw), &env); err != nil {
		return env, errors.New("claude answered something other than JSON")
	}

	if env.IsError {
		return env, errors.New("claude reported an error" + child.Tail(env.Result))
	}

	return env, nil
}

// structured is the structured_output of the envelope, nil when it holds none.
func (e envelope) structured() json.RawMessage {
	if len(e.Structured) == 0 || string(e.Structured) == "null" {
		return nil
	}

	return e.Structured
}

func parse(raw []byte) ([]Finding, error) {
	env, err := open(raw)
	if err != nil {
		return nil, err
	}

	return child.Findings("claude", env.Result)
}
