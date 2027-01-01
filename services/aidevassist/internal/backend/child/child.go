// Package child runs the children that answer with a model: one process per answer, at most Limit at
// a time, in a process group of its own. It holds what claudep and opencoderun share.
package child

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/proc"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/record"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/sched"
)

// MaxOutput is how much of an output or an answer is kept, in bytes.
const MaxOutput = 1 << 20

// ErrSlotWait marks a call that ended while it waited for a child slot: no child ran. It is only
// compared with errors.Is; the error that Run returns has a text of its own.
var ErrSlotWait = errors.New("waiting for a child")

type slotWait struct {
	name  string
	cause error
}

func (e *slotWait) Error() string        { return "waiting for a " + e.name + " child: " + e.cause.Error() }
func (e *slotWait) Is(target error) bool { return target == ErrSlotWait }
func (e *slotWait) Unwrap() error        { return e.cause }

// Finding is one location the agent named.
type Finding struct {
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Role   string `json:"role,omitempty"`
	Symbol string `json:"symbol,omitempty"`
}

// Consult is one question to a reviewer model.
type Consult struct {
	// Dir is the working directory: the repository.
	Dir string
	// Model and Effort select the reviewer; they replace the runner's model.
	Model, Effort string
	MaxTurns      int
	// Transcript forks the session of this file: the reviewer sees its conversation and has no tools.
	// Empty starts a new conversation with read-only tools.
	Transcript string
	// ConfigDir is CLAUDE_CONFIG_DIR of the child, "" for Claude Code's default.
	ConfigDir string
	Input     string
	Schema    []byte
	// Deny are patterns relative to Dir that the reviewer must not read; a fork has no tools and ignores them.
	Deny []string
}

// Reply is the answer of a consult.
type Reply struct {
	// Structured follows the schema; empty when the child answered in prose, which is in Text.
	Structured json.RawMessage
	Text       string
	// Model is the model that answered, "" when the answer does not name the requested one.
	Model string
	// CostUSD is what that model cost.
	CostUSD float64
}

// Process is one child. Name ("claude" or "opencode") stands in the errors.
type Process struct {
	Name, Bin, Dir string
	Args, Env      []string
	Stdin          string
	Stdout         io.Writer
	// Limit is shared with every other user of these children.
	Limit *sched.Sched
	// Grace is the time between SIGTERM and SIGKILL when a child must stop.
	Grace time.Duration
	// Prepare, when set, runs once the slot is held, before the start. Its error is the result of Run
	// and no child starts.
	Prepare func(ctx context.Context) error
}

// Run takes a slot, runs the child in its own process group and waits for it. A call that ends while
// it waits for the slot returns an error that matches ErrSlotWait and the error of ctx. When ctx ends
// later, the process group is stopped and the result is ctx.Err(). A non-zero exit returns
// "<name>: <err>: <end of stderr>".
func Run(ctx context.Context, p Process) error {
	release, err := p.Limit.Acquire(ctx, nil)
	if err != nil {
		return &slotWait{name: p.Name, cause: err}
	}

	defer release()

	if p.Prepare != nil {
		if err := p.Prepare(ctx); err != nil {
			return err
		}
	}

	var errb Limited

	cmd := proc.Command(ctx, p.Bin, p.Args...)
	cmd.Dir, cmd.Env = p.Dir, p.Env
	cmd.Stdin = strings.NewReader(p.Stdin)
	cmd.Stdout, cmd.Stderr = p.Stdout, &errb
	// A descendant that keeps the pipes open must not hold Wait back once the child has exited.
	cmd.WaitDelay = time.Second

	if err := proc.Start(cmd); err != nil {
		return fmt.Errorf("starting %s: %w", p.Name, err)
	}

	// exec.ErrWaitDelay means just that: the child exited cleanly and its answer is complete.
	if err := proc.Wait(ctx, cmd, p.Grace); err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		if cause := ctx.Err(); cause != nil && errors.Is(err, cause) {
			return cause
		}

		return fmt.Errorf("%s: %w%s", p.Name, err, Tail(errb.String()))
	}

	return nil
}

// step is what a debug record holds of one child. It never holds the environment.
type step struct {
	Args  []string `json:"args"`
	Stdin string   `json:"stdin"`
	// Stdout is the text, or record.Omitted when it was cut.
	Stdout any    `json:"stdout"`
	Error  string `json:"error,omitempty"`
	Ms     int64  `json:"ms"`
}

// Step adds the step "child" to the debug record of the call.
func Step(ctx context.Context, args []string, stdin string, stdout any, took time.Duration, err error) {
	s := step{Args: append([]string{}, args...), Stdin: stdin, Stdout: stdout, Ms: took.Milliseconds()}
	if err != nil {
		s.Error = err.Error()
	}

	record.Step(ctx, "child", s)
}

// Findings reads the findings object in the answer of the child name.
func Findings(name, answer string) ([]Finding, error) {
	none := errors.New(name + "'s answer holds no findings object")

	start, end := strings.Index(answer, "{"), strings.LastIndex(answer, "}")
	if start < 0 || end < start {
		return nil, none
	}

	var body struct {
		Findings *[]Finding `json:"findings"`
	}

	if err := json.Unmarshal([]byte(answer[start:end+1]), &body); err != nil || body.Findings == nil {
		return nil, none
	}

	return *body.Findings, nil
}

// ConceptPrompt asks a concept question of an agent with the named tools.
func ConceptPrompt(tools, task, query string) string {
	return "You explore the code in the current directory. Answer the question with locations only.\n" +
		"Use " + tools + ". Never quote source or write prose: reply with one JSON object\n" +
		`{"findings":[{"path":"relative/path","line":1,"role":"entry|definition|caller|related","symbol":"Name"}]}` + "\n" +
		"and nothing else. Paths are relative to the current directory; lines are 1-based; at most 12 findings.\n\n" +
		"task: " + task + "\nquestion: " + query + "\n"
}

// Tail returns a short, single-line excerpt for an error message.
func Tail(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 120 {
		s = s[:120]
	}

	if s == "" {
		return ""
	}

	return ": " + s
}

// Limited keeps at most MaxOutput bytes and drops the rest. The buffer is not embedded: its ReadFrom
// would let io.Copy, and so os/exec, go around the limit.
type Limited struct{ buf bytes.Buffer }

func (l *Limited) Write(p []byte) (int, error) {
	if room := MaxOutput - l.buf.Len(); room > 0 {
		l.buf.Write(p[:min(room, len(p))])
	}

	return len(p), nil
}

// Len is the number of bytes kept.
func (l *Limited) Len() int { return l.buf.Len() }

// Bytes returns what was kept; it is valid until the next Write.
func (l *Limited) Bytes() []byte { return l.buf.Bytes() }

func (l *Limited) String() string { return l.buf.String() }
