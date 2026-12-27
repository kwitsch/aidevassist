// Package claudep starts `claude -p` children: concept questions answered in the working tree with
// read-only tools (Ask), and schema-constrained decision answers without tools (Structured).
package claudep

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/proc"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/record"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/sched"
)

const maxOutput = 1 << 20

// noAdvisor keeps Claude Code from adding its own advisor, a second model without a cap, to a child.
const noAdvisor = "CLAUDE_CODE_DISABLE_ADVISOR_TOOL=1"

// ErrSlotWait marks a call that ended while it waited for a child slot: no child ran, so the error
// says nothing about claude. It wraps the error of the context.
var ErrSlotWait = errors.New("waiting for a claude child")

// Finding is one location the agent named.
type Finding struct {
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Role   string `json:"role,omitempty"`
	Symbol string `json:"symbol,omitempty"`
}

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
	out, err := r.run(ctx, root, append(os.Environ(), api.EnvDepth+"=1"), append(r.readOnlyArgs(), denyArgs(deny)...), prompt(task, query))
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

// childStep is what a debug record holds of one child. It never holds the environment.
type childStep struct {
	Args  []string `json:"args"`
	Stdin string   `json:"stdin"`
	// Stdout is the text, or record.Omitted when it reached maxOutput and is therefore cut.
	Stdout any    `json:"stdout"`
	Error  string `json:"error,omitempty"`
	Ms     int64  `json:"ms"`
}

// run runs one child, see child, and adds the step to the debug record of the call.
func (r *Runner) run(ctx context.Context, dir string, env, args []string, stdin string) ([]byte, error) {
	start := time.Now()
	out, err := r.child(ctx, dir, env, args, stdin)

	step := childStep{Args: append([]string{}, args...), Stdin: stdin, Stdout: string(out), Ms: time.Since(start).Milliseconds()}
	if len(out) >= maxOutput {
		step.Stdout = record.Omitted{Bytes: maxOutput}
	}

	if err != nil {
		step.Error = err.Error()
	}

	record.Step(ctx, "child", step)

	if err != nil {
		return nil, err
	}

	return out, nil
}

// child acquires a child slot, starts bin with args in dir with env and stdin, and returns stdout.
// A call that ends while it waits for the slot returns ErrSlotWait around the error of ctx.
// On ctx.Done it kills the process group (SIGTERM, SIGKILL after r.Grace) and returns ctx.Err().
// A non-zero exit returns "claude: <err>: <tail of stderr>". With an error after the start, what
// the child printed is returned too; a failed slot wait or start returns no output.
func (r *Runner) child(ctx context.Context, dir string, env, args []string, stdin string) ([]byte, error) {
	release, err := r.Limit.Acquire(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSlotWait, err)
	}

	defer release()

	var out, errb limited

	cmd := proc.Command(ctx, r.Bin, args...)
	cmd.Dir = dir
	cmd.Env = slices.Concat(env, []string{noAdvisor})
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Stdout, cmd.Stderr = &out, &errb
	// A descendant that keeps the pipes open must not hold Wait back once the child has exited.
	cmd.WaitDelay = time.Second

	if err := proc.Start(cmd); err != nil {
		return nil, fmt.Errorf("starting claude: %w", err)
	}

	// exec.ErrWaitDelay means just that: the child exited cleanly and its answer is complete.
	if err := proc.Wait(ctx, cmd, r.Grace); err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		if cause := ctx.Err(); cause != nil && errors.Is(err, cause) {
			return out.Bytes(), cause
		}

		return out.Bytes(), fmt.Errorf("claude: %w%s", err, tail(errb.String()))
	}

	return out.Bytes(), nil
}

func prompt(task, query string) string {
	return "You explore the code in the current directory. Answer the question with locations only.\n" +
		"Use Read, Grep and Glob. Never quote source or write prose: reply with one JSON object\n" +
		`{"findings":[{"path":"relative/path","line":1,"role":"entry|definition|caller|related","symbol":"Name"}]}` + "\n" +
		"and nothing else. Paths are relative to the current directory; lines are 1-based; at most 12 findings.\n\n" +
		"task: " + task + "\nquestion: " + query + "\n"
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
		return env, errors.New("claude reported an error" + tail(env.Result))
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

	start, end := strings.Index(env.Result, "{"), strings.LastIndex(env.Result, "}")
	if start < 0 || end < start {
		return nil, errors.New("claude's answer holds no findings object")
	}

	var body struct {
		Findings *[]Finding `json:"findings"`
	}

	if err := json.Unmarshal([]byte(env.Result[start:end+1]), &body); err != nil || body.Findings == nil {
		return nil, errors.New("claude's answer holds no findings object")
	}

	return *body.Findings, nil
}

// tail returns a short, single-line excerpt for an error message.
func tail(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 120 {
		s = s[:120]
	}

	if s == "" {
		return ""
	}

	return ": " + s
}

// limited keeps at most maxOutput bytes and drops the rest.
type limited struct{ bytes.Buffer }

func (l *limited) Write(p []byte) (int, error) {
	if room := maxOutput - l.Len(); room > 0 {
		l.Buffer.Write(p[:min(room, len(p))])
	}

	return len(p), nil
}
