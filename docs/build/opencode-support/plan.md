# Plan: opencode support next to Claude Code

Goal: opencode (version 2 or newer) can do the child work of the daemon as the backend `opencode_run`, next to `claude_p`, and an opencode session can use the daemon through a plugin of its own. The install script, the release and CI carry the plugin.

Spec: `spec.md` (decided; this plan repeats what an implementer needs).

Conventions for every task:

- Go paths without a prefix are below `services/aidevassist/`; `go` and `golangci-lint` run in that directory. Everything else runs at the top of the checkout. The module path `github.com/kwitsch/aidevassist/services/aidevassist` is written `MOD` in the code below: replace it.
- Write the test first, see it fail for the stated reason, then implement. While you work run only the tests of the package you touch; before the commit run the checks that the task names.
- The tasks run one after the other in one checkout. Every task ends with exactly one commit on a tree that builds and whose tests pass.
- Code of this plan was not compiled. Before each commit run `golangci-lint fmt`, which repairs alignment and import order, and fix what `go vet` and `golangci-lint run` find; keep names, signatures, texts and the order of the checks. Add the imports a snippet needs. A `//nolint` names its linter and gives the reason.
- golangci-lint analyses a package together with its tests, so an identifier that only a test of the same task uses is not unused. Do not add something for a later task.
- `go test -race` may not run on the machine of the implementer; CI runs it. Use `go test`.
- In Markdown the text to replace is given as a fragment of a long line: replace the fragment, keep the rest of the line. Repair tables with the format command of the toolchain section and `fmt` in place of `check`.
- Commit with `git -c user.name=Kwitsch -c user.email=10324063+kwitsch@users.noreply.github.com commit`. Messages have no `Co-authored-by:` trailer and no `Generated with` footer.
- No task pushes, opens a pull request or switches the branch. The live test with a real opencode is not part of a task.

## Global Constraints

- Backend value: `opencode_run`. Supported opencode: version 2 or newer.
- New Go packages: `internal/backend/child`, `internal/backend/opencoderun`. New Go dependencies: none; `go.mod` and `go.sum` do not change.
- Command of every opencode child: `<explore.bin.opencode> run --standalone --archived --format json --agent aidevassist -m <model>`, prompt on stdin.
- Tools of an opencode child: none (`Structured`), or `read` and `glob` (`Ask`, `Generate`, `Consult`). Never `grep`, `shell`, `edit`, `write`, `execute` or another tool.
- Steps of an opencode child: `1` for `Structured`, `30` for `Ask` and `Generate`, `advise.opencode_run.max_turns` for `Consult`.
- Variables set for every opencode child: `OPENCODE_CONFIG_CONTENT`, `OPENCODE_CONFIG_DIR`, `OPENCODE_CONFIG_PROJECT_DISABLE=1`, `OPENCODE_DISABLE_CLAUDE_CODE=1`, `EXPLORE_DEPTH=1`, `AIDEVASSIST_DECIDE_CHILD=1`. Removed: `OPENCODE_CONFIG`, `CLAUDECODE`.
- Longest line of opencode's output that is read: `2097152` bytes. Longest answer text: `1048576` bytes.
- `opencode_run` is an external recipient for data classes and policy keys, whatever model is set. No key lifts this.
- Every text the daemon sends to an opencode child passes the secret scan before the child starts: as raw text, not JSON-escaped. Where `size` or the advise diff is cut for the child, the uncut text is scanned.
- No model key of `opencode_run` has a default.
- The backend follows from the configuration only, never from the calling client.
- With no value `opencode_run` configured, behavior and texts stay as they are, except: `doctor` skips `claude` when nothing selects it, the gap for switched-off concept lenses, the tool descriptions of section 9 and the install script.
- `internal/front` imports no domain package. Only `internal/loop` imports `internal/llm`.
- Runtime code of the opencode plugin imports Node built-ins only.
- The plugin in `opencode/aidevassist/` has no version and no change detection of its own.
- The install script never edits opencode's configuration and never switches a backend under `--yes`.
- One pull request from one branch. Order of work: sections 1 to 8, then 9, 10, 11 and 12; the documentation of section 15 goes with the section it describes.
- Tests are written before the logic they test. All text, code and commits are in English.

## Verification toolchain

- Setup: `pnpm install --frozen-lockfile`, `cd services/aidevassist && go mod download` (two commands in this order)
- Test: `(cd services/aidevassist && go test -count=1 ./...) && pnpm -r build && pnpm -r test && bats install/test` (CI also runs the Go tests with the race detector and the container test install-e2e.sh, which needs docker)
- Lint: `(cd services/aidevassist && go vet ./... && golangci-lint run) && pnpm lint && shellcheck install/install.sh .github/scripts/*.sh` (golangci-lint 2.16.0 type-checks and also reports gofmt and goimports; pnpm lint holds the type check of the workspace)
- Format check: `dprint check --allow-no-files <files> --excludes-override '**/node_modules' '**/pnpm-lock.yaml' '**/*.mjs' '**/*.bats' 'plugins/*/plugin/**' 'opencode/*/dist/**'` (Markdown, YAML, JSON, TypeScript and shell; Go formatting is part of Lint; the override is needed because a checkout can lie below .claude/worktrees)
- Coverage: none

### Task 1: Shared child code in `internal/backend/child`

Files: create `internal/backend/child/child.go`, `internal/backend/child/child_test.go`; change `internal/backend/claudep/claudep.go`, `internal/backend/claudep/advise.go`, `internal/backend/claudep/claudep_test.go`, `internal/backend/claudep/step_test.go`.

Consumes: nothing. Produces: `child.ErrSlotWait`, `child.Process`, `child.Run`, `child.Step`, `child.Findings`, `child.ConceptPrompt`, `child.Tail`, `child.Limited`, `child.MaxOutput`, `child.Finding`, `child.Consult`, `child.Reply`.

**Step 1.** Write `internal/backend/child/child_test.go`:

```go
package child

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"MOD/internal/record/recordtest"
	"MOD/internal/sched"
)

func script(t *testing.T, body string) string {
	t.Helper()

	bin := filepath.Join(t.TempDir(), "bin")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	return bin
}

func process(bin string, out *bytes.Buffer) Process {
	return Process{Name: "opencode", Bin: bin, Env: os.Environ(), Stdin: "the prompt", Stdout: out, Limit: sched.New(1), Grace: 200 * time.Millisecond}
}

func TestRunGivesTheChildItsInput(t *testing.T) {
	var out bytes.Buffer

	p := process(script(t, `echo "$(pwd) $1 $MARK $(cat)"`), &out)
	p.Dir, p.Args, p.Env = t.TempDir(), []string{"arg"}, append(p.Env, "MARK=m")

	dir, err := filepath.EvalSymlinks(p.Dir)
	if err != nil {
		t.Fatal(err)
	}

	if err := Run(context.Background(), p); err != nil || out.String() != dir+" arg m the prompt\n" {
		t.Errorf("out = %q, err = %v", out.String(), err)
	}
}

func TestRunErrors(t *testing.T) {
	for name, c := range map[string]struct{ bin, want string }{
		"start": {"/nonexistent/opencode", "starting opencode: "},
		"exit":  {script(t, "echo 'two  words' >&2; exit 3"), "opencode: exit status 3: two words"},
	} {
		err := Run(context.Background(), process(c.bin, &bytes.Buffer{}))
		if err == nil || !strings.HasPrefix(err.Error(), c.want) || errors.Is(err, ErrSlotWait) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	if err := Run(ctx, process(script(t, "exec sleep 30"), &bytes.Buffer{})); err != context.DeadlineExceeded { //nolint:errorlint // the error of the context itself is the contract
		t.Errorf("deadline: err = %v", err)
	}
}

func TestTheWaitForASlotHasAnErrorOfItsOwn(t *testing.T) {
	p := process("/nonexistent/opencode", &bytes.Buffer{})

	release, err := p.Limit.Acquire(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	err = Run(ctx, p)
	if !errors.Is(err, ErrSlotWait) || !errors.Is(err, context.DeadlineExceeded) || err.Error() != "waiting for a opencode child: context deadline exceeded" {
		t.Errorf("err = %v", err)
	}
}

func TestStep(t *testing.T) {
	got := recordtest.Run(t, func(ctx context.Context) {
		Step(ctx, []string{"run"}, "in", "out", 5*time.Millisecond, errors.New("broken"))
	}).Kind("child")

	if len(got) != 1 || got[0]["stdin"] != "in" || got[0]["stdout"] != "out" || got[0]["error"] != "broken" || got[0]["ms"] != float64(5) {
		t.Errorf("steps = %v", got)
	}
}

func TestFindings(t *testing.T) {
	got, err := Findings("opencode", "Here:\n{\"findings\":[{\"path\":\"a.go\",\"line\":3}]}\nDone.")
	if err != nil || len(got) != 1 || got[0].Path != "a.go" || got[0].Line != 3 {
		t.Errorf("findings = %+v, %v", got, err)
	}

	for _, answer := range []string{"", "no object", "{}", "}{"} {
		if _, err := Findings("opencode", answer); err == nil || err.Error() != "opencode's answer holds no findings object" {
			t.Errorf("%q: err = %v", answer, err)
		}
	}
}

func TestConceptPromptNamesTheTools(t *testing.T) {
	p := ConceptPrompt("Read and Glob", "the task", "the question")

	for _, want := range []string{"Use Read and Glob. Never quote source", "findings", "task: the task\n", "question: the question\n"} {
		if !strings.Contains(p, want) {
			t.Errorf("the prompt lacks %q: %s", want, p)
		}
	}
}

func TestTailAndLimited(t *testing.T) {
	if got := Tail(" a\n b "); got != ": a b" {
		t.Errorf("Tail = %q", got)
	}

	if got := Tail(strings.Repeat("x", 200)); got != ": "+strings.Repeat("x", 120) {
		t.Errorf("Tail of a long text = %q", got)
	}

	var l Limited

	if n, err := l.Write(make([]byte, MaxOutput+5)); n != MaxOutput+5 || err != nil || l.Len() != 1048576 {
		t.Errorf("Write = %d, %v; %d bytes kept", n, err, l.Len())
	}
}
```

Run `go test ./internal/backend/child`. Expected: it does not compile (`undefined: Run`).

**Step 2.** Write `internal/backend/child/child.go`. `Finding`, `Consult` and `Reply` are moved from `claudep` with their fields and field comments unchanged:

```go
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

	"MOD/internal/proc"
	"MOD/internal/record"
	"MOD/internal/sched"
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

// Limited keeps at most MaxOutput bytes and drops the rest.
type Limited struct{ bytes.Buffer }

func (l *Limited) Write(p []byte) (int, error) {
	if room := MaxOutput - l.Len(); room > 0 {
		l.Buffer.Write(p[:min(room, len(p))])
	}

	return len(p), nil
}
```

Run `go test ./internal/backend/child`. Expected: pass.

**Step 3.** Change `claudep`:

- `claudep.go`: remove `maxOutput`, the old `ErrSlotWait`, `Finding`, `childStep`, the method `child`, `prompt`, `tail` and `limited`. Add:

```go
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
```

- `run` becomes:

```go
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
```

- `Ask` passes `child.ConceptPrompt("Read, Grep and Glob", task, query)`. `open` uses `child.Tail`. `parse` is:

```go
func parse(raw []byte) ([]Finding, error) {
	env, err := open(raw)
	if err != nil {
		return nil, err
	}

	return child.Findings("claude", env.Result)
}
```

- `advise.go`: remove the types `Consult` and `Reply` (now aliases).
- `step_test.go`: `maxOutput` becomes `child.MaxOutput` (two places). `claudep_test.go`: remove `TestPromptNamesNoTools` (it moved). In `TestWaitForASlotIsToldApartFromAFailedChild` add after the first check:

```go
if want := "waiting for a claude child: context deadline exceeded"; err == nil || err.Error() != want {
	t.Errorf("err = %v, want %q", err, want)
}
```

No other expectation of the `claudep` tests changes.

**Step 4.** Run `go test ./internal/backend/... ./internal/lens ./internal/loop ./internal/advise`, `go vet ./...`, `golangci-lint run`. Expected: pass. Commit: `refactor: shared code for the children that answer with a model`.

### Task 2: Deny patterns in opencode's form

Files: create `internal/backend/opencoderun/deny.go`, `internal/backend/opencoderun/deny_test.go`.

Consumes: nothing. Produces: `opencoderun.denyResources`.

**Step 1.** Write `deny_test.go`:

```go
package opencoderun

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"MOD/internal/dataclass"
)

func TestDenyResources(t *testing.T) {
	for _, c := range []struct {
		deny, want []string
	}{
		{nil, nil},
		{[]string{"secrets"}, []string{"secrets", "secrets/**"}},
		{[]string{"docs/**"}, []string{"docs/**", "docs"}},
		{[]string{"*.pem"}, []string{"*.pem", "*.pem/**"}},
		{[]string{"**/.env*"}, []string{"**/.env*", "**/.env*/**", ".env*", ".env*/**"}},
		{[]string{"a/**/b"}, []string{"a/**/b", "a/**/b/**", "a*b", "a*b/**"}},
		{[]string{"**/a/**/b"}, []string{"**/a/**/b", "**/a/**/b/**", "a*b", "a*b/**", "**/a*b", "**/a*b/**"}},
		{[]string{"**/**/a"}, []string{"**/a", "**/a/**", "a", "a/**"}},
		{[]string{"**"}, []string{"*"}},
		{[]string{"**/**"}, []string{"*"}},
		{[]string{"a/**/b/**"}, []string{"a/**/b/**", "a/**/b", "a*b", "a*b/**"}},
		{[]string{"a/**/*"}, []string{"a/**/*", "a/**/*/**", "a*", "a*/**"}},
		{[]string{"x", "x", "x/**"}, []string{"x", "x/**"}},
	} {
		if got := denyResources(c.deny); !slices.Equal(got, c.want) {
			t.Errorf("denyResources(%q) = %q, want %q", c.deny, got, c.want)
		}
	}
}

var stars = regexp.MustCompile(`(\\\*)+`)

// asOpencode is a resource as opencode matches it: * crosses /, and a leading **/ also matches nothing.
func asOpencode(resource string) *regexp.Regexp {
	rest, anywhere := strings.CutPrefix(resource, "**/")

	expr := stars.ReplaceAllString(regexp.QuoteMeta(rest), ".*")
	if anywhere {
		expr = "(.*/)?" + expr
	}

	return regexp.MustCompile("^" + expr + "$")
}

// combine returns every path of 1 to n of the components.
func combine(components []string, n int) []string {
	var all []string

	last := []string{""}

	for range n {
		var next []string

		for _, head := range last {
			for _, c := range components {
				next = append(next, strings.TrimPrefix(head+"/"+c, "/"))
			}
		}

		all, last = append(all, next...), next
	}

	return all
}

// What the daemon denies, opencode denies too; it may deny more.
func TestTheResourcesCoverWhatTheDaemonDenies(t *testing.T) {
	paths := combine([]string{"a", "b", "c"}, 5)

	for _, pattern := range combine([]string{"**", "*", "a", "b"}, 4) {
		if err := dataclass.Check(pattern); err != nil {
			t.Fatalf("%s: %v", pattern, err)
		}

		var resources []*regexp.Regexp
		for _, r := range denyResources([]string{pattern}) {
			resources = append(resources, asOpencode(r))
		}

		rules := dataclass.Rules{C3: []string{pattern}}

		for _, p := range paths {
			if class, _ := rules.Of(p); class != dataclass.C3 {
				continue
			}

			if !slices.ContainsFunc(resources, func(r *regexp.Regexp) bool { return r.MatchString(p) }) {
				t.Errorf("%s covers %s, %q do not", pattern, p, denyResources([]string{pattern}))
			}
		}
	}
}
```

Run `go test ./internal/backend/opencoderun`. Expected: `undefined: denyResources`.

**Step 2.** Write `deny.go`:

```go
package opencoderun

import (
	"regexp"
	"slices"
	"strings"

	"MOD/internal/dataclass"
)

var starRun = regexp.MustCompile(`\*+`)

// denyResources translates deny patterns of the daemon into resources of opencode's read permission.
// opencode matches differently: a bare directory does not cover what lies below it, * also matches /,
// and /**/ needs at least one component. The result denies at least what the daemon's matcher covers.
func denyResources(deny []string) []string {
	var out []string

	emit := func(resources ...string) {
		for _, r := range resources {
			if !slices.Contains(out, r) {
				out = append(out, r)
			}
		}
	}

	merged := make([]string, len(deny))
	for i, pattern := range deny {
		merged[i] = mergeStars(pattern)
	}

	for _, p := range dataclass.Expand(merged) {
		switch {
		case p == "**":
			emit("*")

			continue
		case strings.HasSuffix(p, "/**"):
			// Its bare form follows from Expand.
			emit(p)

			continue
		}

		emit(p, p+"/**")

		if !strings.Contains("/"+p+"/", "/**/") {
			continue
		}

		rest, anywhere := strings.CutPrefix(p, "**/")
		q := starRun.ReplaceAllString(strings.ReplaceAll(rest, "/**/", "*"), "*")
		emit(q, q+"/**")

		if anywhere {
			// q alone is anchored at the root.
			emit("**/"+q, "**/"+q+"/**")
		}
	}

	return out
}

// mergeStars makes one ** of every run of ** components.
func mergeStars(pattern string) string {
	return strings.Join(slices.CompactFunc(strings.Split(pattern, "/"), func(a, b string) bool { return a == "**" && b == "**" }), "/")
}
```

Also create the package comment in this file: `// Package opencoderun starts opencode run children: read-only work in a working tree (Ask, Generate, Consult) and schema-constrained answers without tools (Structured).`

**Step 3.** Run `go test ./internal/backend/opencoderun`, `golangci-lint run ./internal/backend/opencoderun/...`. Expected: pass. Commit: `feat: deny patterns in the form opencode matches`.

### Task 3: Reading the output of an opencode child

Files: create `internal/backend/opencoderun/events.go`, `internal/backend/opencoderun/events_test.go`.

Consumes: `child.ErrSlotWait`, `child.Tail`, `child.MaxOutput`. Produces: `opencoderun.events`.

**Step 1.** Write `events_test.go`:

```go
package opencoderun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"MOD/internal/backend/child"
)

const stepStart = `{"type":"step_start","part":{}}`

func textEvent(s string) string {
	raw, _ := json.Marshal(s)

	return `{"type":"text","part":{"text":` + string(raw) + `}}`
}

func finishEvent(cost string) string { return `{"type":"step_finish","part":{"cost":` + cost + `}}` }

func errorEvent(typ, message string) string {
	return fmt.Sprintf(`{"type":"error","error":{"type":%q,"message":%q}}`, typ, message)
}

// read feeds lines in small pieces and returns the events, the number of stops and the result.
func read(ctx context.Context, budget float64, runErr error, lines ...string) (*events, int, error) {
	stops := 0
	e := &events{budget: budget, stop: func() { stops++ }}

	for rest := strings.Join(lines, "\n"); rest != ""; {
		n := min(len(rest), 4093)
		_, _ = e.Write([]byte(rest[:n]))
		rest = rest[n:]
	}

	return e, stops, e.finish(ctx, runErr)
}

func TestTheAnswerIsTheTextOfTheLastStep(t *testing.T) {
	e, _, err := read(context.Background(), 0, nil,
		stepStart, textEvent("first"), finishEvent("0.1"), "no json", `[1]`, `null`, `{"type":"new"}`,
		stepStart, textEvent("the "), textEvent("answer"), finishEvent("-3"), finishEvent("0.2"), `{"type":"step_finish","part":{}}`)
	if err != nil || string(e.answer) != "the answer" || e.cost < 0.299 || e.cost > 0.301 {
		t.Errorf("answer %q, cost %v, err %v", e.answer, e.cost, err)
	}
}

func TestToolEventsAndLongLinesAreSkipped(t *testing.T) {
	tool := `{"type":"tool_use","part":{"tool":"read","state":"` + strings.Repeat("x", 300_000) + `"}}`
	long := `{"type":"tool_use","part":{"state":"` + strings.Repeat("x", maxLine) + `"}}`

	e, _, err := read(context.Background(), 0, nil, tool, tool, tool, tool, long, stepStart, textEvent("ok"))
	if err != nil || string(e.answer) != "ok" {
		t.Errorf("answer %q, err %v", e.answer, err)
	}
}

func TestAnAnswerOverTheLimitFails(t *testing.T) {
	half := strings.Repeat("x", child.MaxOutput/2)

	if e, _, err := read(context.Background(), 0, nil, stepStart, textEvent(half), textEvent(half)); err != nil || len(e.answer) != 1048576 {
		t.Errorf("at the limit: %d bytes, %v", len(e.answer), err)
	}

	for name, lines := range map[string][]string{
		"answer": {stepStart, textEvent(half), textEvent(half), textEvent("x")},
		"line":   {stepStart, `{"type":"text","part":{"text":"` + strings.Repeat("x", maxLine) + `"}}`, textEvent("rest")},
	} {
		if _, _, err := read(context.Background(), 0, nil, lines...); err == nil || err.Error() != "opencode's answer is too long" {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestAnErrorEventFailsWhateverTheExitCode(t *testing.T) {
	for _, exit := range []error{nil, errors.New("opencode: exit status 1")} {
		_, _, err := read(context.Background(), 0, exit, stepStart, textEvent("x"), errorEvent("provider.no-route", "no  route\nhere"), errorEvent("second", "x"))
		if err == nil || err.Error() != "opencode: provider.no-route: no route here" {
			t.Errorf("exit %v: err = %v", exit, err)
		}
	}
}

func TestTheBudgetStopsTheChild(t *testing.T) {
	for name, c := range map[string]struct {
		budget float64
		want   string
	}{
		"over":   {0.25, "opencode: stopped at the budget of 0.25 USD"},
		"equal":  {0.5, ""},
		"no cap": {0, ""},
	} {
		_, stops, err := read(context.Background(), c.budget, nil, stepStart, textEvent("x"), finishEvent("0.25"), finishEvent("0.25"))
		if got := fmt.Sprint(err); (c.want == "" && err != nil) || (c.want != "" && got != c.want) || (stops == 1) != (c.want != "") {
			t.Errorf("%s: err = %v, %d stops", name, err, stops)
		}
	}
}

type waited struct{ error }

func (waited) Is(target error) bool { return target == child.ErrSlotWait }

func TestPrecedenceOfTheErrors(t *testing.T) {
	ended, cancel := context.WithCancel(context.Background())
	cancel()

	over, failure, run := finishEvent("9"), errorEvent("e", "m"), errors.New("opencode: exit status 1")
	tooLong := textEvent(strings.Repeat("x", child.MaxOutput+1))
	wait := waited{errors.New("waiting for a opencode child: context canceled")}

	for i, c := range []struct {
		ctx   context.Context
		run   error
		lines []string
		want  string
	}{
		{ended, wait, nil, "waiting for a opencode child: context canceled"},
		{ended, run, []string{over, failure, tooLong}, "context canceled"},
		{context.Background(), context.Canceled, []string{over, failure, tooLong}, "opencode: stopped at the budget of 1 USD"},
		{context.Background(), run, []string{failure, tooLong}, "opencode: e: m"},
		{context.Background(), run, []string{tooLong}, "opencode's answer is too long"},
		{context.Background(), run, []string{textEvent("x")}, "opencode: exit status 1"},
		{context.Background(), nil, []string{textEvent(" \n\t")}, "opencode's answer is empty"},
		{context.Background(), nil, nil, "opencode's answer is empty"},
	} {
		if _, _, err := read(c.ctx, 1, c.run, c.lines...); err == nil || err.Error() != c.want {
			t.Errorf("case %d: err = %v, want %q", i, err, c.want)
		}
	}
}
```

Run `go test ./internal/backend/opencoderun`. Expected: `undefined: events`.

**Step 2.** Write `events.go`:

```go
package opencoderun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"

	"MOD/internal/backend/child"
)

// maxLine is the longest line of the output that is read, in bytes.
const maxLine = 2 << 20

var (
	textStart  = []byte(`{"type":"text"`)
	errTooLong = errors.New("opencode's answer is too long")
)

// event is one line of `opencode run --format json`.
type event struct {
	Type string `json:"type"`
	Part struct {
		Text string  `json:"text"`
		Cost float64 `json:"cost"`
	} `json:"part"`
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

// events reads the standard output of a child while it runs. The answer is the text after the last
// start of a step. stop ends the child when the cost is over the budget; a budget of 0 sets no cap.
type events struct {
	budget float64
	stop   func()

	line []byte
	skip bool // the current line is over the limit: the rest of it is dropped

	answer  []byte
	cost    float64
	over    bool
	tooLong bool
	failure error
}

func (e *events) Write(p []byte) (int, error) {
	n := len(p)

	for len(p) > 0 {
		part, rest, ended := bytes.Cut(p, []byte{'\n'})
		e.add(part)

		if ended {
			e.end()
		}

		p = rest
	}

	return n, nil
}

func (e *events) add(part []byte) {
	if e.skip {
		return
	}

	if len(e.line)+len(part) <= maxLine {
		e.line = append(e.line, part...)

		return
	}

	e.line = append(e.line, part[:min(len(part), len(textStart))]...)
	e.tooLong = e.tooLong || bytes.HasPrefix(e.line, textStart)
	e.skip = true
}

// end reads the line that is complete now. What is no event is ignored.
func (e *events) end() {
	line, skipped := e.line, e.skip
	e.line, e.skip = e.line[:0], false

	var ev event
	if skipped || json.Unmarshal(line, &ev) != nil {
		return
	}

	switch ev.Type {
	case "step_start":
		e.answer = e.answer[:0]
	case "text":
		if len(e.answer)+len(ev.Part.Text) > child.MaxOutput {
			e.tooLong = true

			return
		}

		e.answer = append(e.answer, ev.Part.Text...)
	case "step_finish":
		e.cost += max(ev.Part.Cost, 0)

		if e.budget > 0 && e.cost > e.budget && !e.over {
			e.over = true
			e.stop()
		}
	case "error":
		if e.failure == nil {
			e.failure = errors.New("opencode: " + ev.Error.Type + child.Tail(ev.Error.Message))
		}
	}
}

// finish reads a last line without a line end and says how the call went. err is the error of
// child.Run, ctx the context of the caller.
func (e *events) finish(ctx context.Context, err error) error {
	if len(e.line) > 0 {
		e.end()
	}

	switch {
	case errors.Is(err, child.ErrSlotWait):
		return err
	case ctx.Err() != nil:
		return ctx.Err()
	case e.over:
		return errors.New("opencode: stopped at the budget of " + strconv.FormatFloat(e.budget, 'f', -1, 64) + " USD")
	case e.failure != nil:
		return e.failure
	case e.tooLong:
		return errTooLong
	case err != nil:
		return err
	case len(bytes.TrimSpace(e.answer)) == 0:
		return errors.New("opencode's answer is empty")
	}

	return nil
}
```

**Step 3.** Run `go test ./internal/backend/opencoderun`, `golangci-lint run ./internal/backend/opencoderun/...`. Expected: pass. Commit: `feat: read the event stream of an opencode child`.

### Task 4: The opencode runner

Files: create `internal/backend/opencoderun/opencoderun.go`, `internal/backend/opencoderun/opencoderun_test.go`.

Consumes: `child.Process`, `child.Run`, `child.Step`, `child.Findings`, `child.ConceptPrompt`, `child.Finding`, `child.Consult`, `child.Reply`, `child.ErrSlotWait`, `opencoderun.denyResources`, `opencoderun.events`. Produces: `opencoderun.Runner`.

**Step 1.** Write `opencoderun_test.go`:

```go
package opencoderun

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"MOD/internal/backend/child"
	"MOD/internal/record/recordtest"
	"MOD/internal/sched"
)

// fake is a stand-in for opencode: it writes its arguments, environment, working directory and stdin
// into dir, then runs body, where $D is dir and $D/events holds the lines.
type fake struct{ bin, dir string }

func newFake(t *testing.T, body string, lines ...string) fake {
	t.Helper()

	dir := t.TempDir()
	f := fake{bin: filepath.Join(dir, "opencode"), dir: dir}

	if err := os.WriteFile(filepath.Join(dir, "events"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	script := "#!/bin/sh\nD='" + dir + "'\necho $$ >\"$D/pid\"\nprintf '%s\\n' \"$@\" >\"$D/args\"\nenv >\"$D/env\"\npwd >\"$D/cwd\"\nls -A \"$OPENCODE_CONFIG_DIR\" >\"$D/configdir\"\ncat >\"$D/stdin\"\n" + body + "\n"
	if err := os.WriteFile(f.bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	return f
}

func answering(t *testing.T, answer string) fake {
	t.Helper()

	return newFake(t, `cat "$D/events"`, stepStart, textEvent(answer), finishEvent("0.1"))
}

func (f fake) file(t *testing.T, name string) string {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join(f.dir, name))
	if err != nil {
		t.Fatal(err)
	}

	return string(raw)
}

func (f fake) ran() bool {
	_, err := os.Stat(filepath.Join(f.dir, "args"))

	return err == nil
}

// vars returns the values of a variable of the child.
func (f fake) vars(t *testing.T, name string) []string {
	t.Helper()

	var out []string

	for line := range strings.SplitSeq(f.file(t, "env"), "\n") {
		if v, ok := strings.CutPrefix(line, name+"="); ok {
			out = append(out, v)
		}
	}

	return out
}

func (f fake) agent(t *testing.T) agentConfig {
	t.Helper()

	var cfg inlineConfig
	if err := json.Unmarshal([]byte(f.vars(t, "OPENCODE_CONFIG_CONTENT")[0]), &cfg); err != nil {
		t.Fatal(err)
	}

	if cfg.Share != "disabled" || cfg.Snapshots || len(cfg.Agents) != 1 || cfg.Agents["aidevassist"].Mode != "primary" {
		t.Errorf("config = %+v", cfg)
	}

	return cfg.Agents["aidevassist"]
}

func clean(context.Context, string) error { return nil }

func runner(f fake) *Runner {
	return &Runner{Bin: f.bin, Model: "acme/fast#low", ModelKey: "loop.opencode_run.model", Limit: sched.New(1), Grace: 200 * time.Millisecond, Check: clean}
}

var readOnly = []permission{{"*", "*", "deny"}, {"read", "*", "allow"}, {"glob", "*", "allow"}}

func TestAsk(t *testing.T) {
	f := answering(t, `{"findings":[{"path":"a.go","line":2}]}`)
	root := t.TempDir()

	got, err := runner(f).Ask(context.Background(), root, "the task", "the question", []string{"docs"})
	if err != nil || len(got) != 1 || got[0].Path != "a.go" {
		t.Fatalf("findings = %+v, %v", got, err)
	}

	if want := "run\n--standalone\n--archived\n--format\njson\n--agent\naidevassist\n-m\nacme/fast#low\n"; f.file(t, "args") != want {
		t.Errorf("args = %q", f.file(t, "args"))
	}

	if resolved, _ := filepath.EvalSymlinks(root); strings.TrimSpace(f.file(t, "cwd")) != resolved {
		t.Errorf("cwd = %q", f.file(t, "cwd"))
	}

	if in := f.file(t, "stdin"); in != child.ConceptPrompt("Read and Glob", "the task", "the question") {
		t.Errorf("stdin = %q", in)
	}

	a := f.agent(t)
	if want := append(slices.Clone(readOnly), permission{"read", "docs", "deny"}, permission{"read", "docs/**", "deny"}); !slices.Equal(a.Permissions, want) || a.Steps != 30 {
		t.Errorf("agent = %+v, want %+v", a, want)
	}

	if a.System != "You work in the current directory. Your only tools are read and glob. You change nothing. Do what the message asks." {
		t.Errorf("system = %q", a.System)
	}
}

func TestEnvironment(t *testing.T) {
	t.Setenv("CLAUDECODE", "1")
	t.Setenv("OPENCODE_CONFIG", "/evil.json")
	t.Setenv("OPENCODE_CONFIG_DIR", "/inherited")
	t.Setenv("EXPLORE_DEPTH", "7")
	t.Setenv("KEPT", "yes")

	given := t.TempDir()

	for _, dir := range []string{"", given} {
		f := answering(t, "text")
		r := runner(f)
		r.ConfigDir = dir

		if _, err := r.Generate(context.Background(), t.TempDir(), "x", nil); err != nil {
			t.Fatal(err)
		}

		for name, want := range map[string][]string{
			"CLAUDECODE": nil, "OPENCODE_CONFIG": nil, "KEPT": {"yes"}, "EXPLORE_DEPTH": {"1"}, "AIDEVASSIST_DECIDE_CHILD": {"1"},
			"OPENCODE_CONFIG_PROJECT_DISABLE": {"1"}, "OPENCODE_DISABLE_CLAUDE_CODE": {"1"},
		} {
			if got := f.vars(t, name); !slices.Equal(got, want) {
				t.Errorf("%s = %q, want %q", name, got, want)
			}
		}

		got := f.vars(t, "OPENCODE_CONFIG_DIR")
		if len(got) != 1 || got[0] == "/inherited" || (dir != "" && got[0] != dir) || strings.TrimSpace(f.file(t, "configdir")) != "" {
			t.Errorf("config dir = %q for %q", got, dir)
		}

		if _, err := os.Stat(got[0]); (err == nil) != (dir != "") {
			t.Errorf("config dir %q after the call: %v", got[0], err)
		}
	}
}

func TestGenerateAllowsReadAndGlobOnly(t *testing.T) {
	f := answering(t, "the answer")

	if got, err := runner(f).Generate(context.Background(), t.TempDir(), "the input", nil); err != nil || got != "the answer" || f.file(t, "stdin") != "the input" {
		t.Errorf("answer = %q, %v", got, err)
	}

	if a := f.agent(t); !slices.Equal(a.Permissions, readOnly) || a.Steps != 30 {
		t.Errorf("agent = %+v", a)
	}
}

func TestStructuredHasNoToolsAndAnEmptyDirectory(t *testing.T) {
	f := answering(t, "Sure:\n{\"a\":{\"b\":1}}\nDone")

	got, err := runner(f).Structured(context.Background(), "the system", "the user", []byte(`{"type":"object"}`))
	if err != nil || string(got) != `{"a":{"b":1}}` {
		t.Fatalf("object = %s, %v", got, err)
	}

	if want := "the user\n\nReply with one JSON object that follows this JSON schema, and with nothing else:\n{\"type\":\"object\"}"; f.file(t, "stdin") != want {
		t.Errorf("stdin = %q", f.file(t, "stdin"))
	}

	if a := f.agent(t); !slices.Equal(a.Permissions, readOnly[:1]) || a.Steps != 1 || a.System != "the system" {
		t.Errorf("agent = %+v", a)
	}

	cwd := strings.TrimSpace(f.file(t, "cwd"))
	if _, err := os.Stat(cwd); !errors.Is(err, os.ErrNotExist) || !strings.Contains(cwd, "aidevassist-") {
		t.Errorf("working directory %q after the call: %v", cwd, err)
	}

	for _, answer := range []string{"no object", "{broken", "} {"} {
		if _, err := runner(answering(t, answer)).Structured(context.Background(), "s", "u", []byte("{}")); err == nil || err.Error() != "opencode's answer holds no JSON object" {
			t.Errorf("%q: err = %v", answer, err)
		}
	}
}

// One variable holds at most 131072 bytes, and quotes double when they are escaped.
func TestALongSchemaGoesThroughStdin(t *testing.T) {
	f := answering(t, "{}")
	schema := `{"x":"` + strings.Repeat(`\"`, 50_000) + `"}`

	if _, err := runner(f).Structured(context.Background(), "s", "u", []byte(schema)); err != nil {
		t.Fatal(err)
	}

	if content := f.vars(t, "OPENCODE_CONFIG_CONTENT"); !strings.HasSuffix(f.file(t, "stdin"), schema) || len(content) != 1 || len(content[0]) > 1000 || strings.Contains(f.file(t, "env"), "nothing else:") {
		t.Error("the schema is not on stdin only")
	}
}

func TestConsult(t *testing.T) {
	for answer, structured := range map[string]string{`{"verdict":"stop"}`: `{"verdict":"stop"}`, "just prose": ""} {
		f := newFake(t, `cat "$D/events"`, stepStart, textEvent("reading"), finishEvent("0.25"), stepStart, textEvent(answer), finishEvent("0.5"))

		dir := t.TempDir()

		got, err := runner(f).Consult(context.Background(), child.Consult{Dir: dir, Model: "opus", Effort: "high", MaxTurns: 7, Transcript: "/t", ConfigDir: "/c", Input: "in", Schema: []byte("{}"), Deny: []string{"x"}})
		if err != nil {
			t.Fatal(err)
		}

		if string(got.Structured) != structured || got.Text != answer || got.Model != "acme/fast#low" || got.CostUSD != 0.75 {
			t.Errorf("reply = %+v", got)
		}

		a := f.agent(t)
		if want := append(slices.Clone(readOnly), permission{"read", "x", "deny"}, permission{"read", "x/**", "deny"}); a.Steps != 7 || !slices.Equal(a.Permissions, want) {
			t.Errorf("agent = %+v", a)
		}

		if resolved, _ := filepath.EvalSymlinks(dir); strings.TrimSpace(f.file(t, "cwd")) != resolved || !strings.HasPrefix(f.file(t, "stdin"), "in\n\nReply with one JSON object") {
			t.Errorf("cwd %q, stdin %q", f.file(t, "cwd"), f.file(t, "stdin"))
		}
	}
}

func TestNoChildStarts(t *testing.T) {
	block := errors.New("blocked")

	ended, cancel := context.WithCancel(context.Background())
	defer cancel()

	for name, c := range map[string]struct {
		change func(*Runner)
		ctx    context.Context
		want   string
	}{
		"no model": {func(r *Runner) { r.Model = "" }, context.Background(), "opencode: loop.opencode_run.model is not set"},
		"no check": {func(r *Runner) { r.Check = nil }, context.Background(), "opencode: no secret scan is set"},
		"blocked":  {func(r *Runner) { r.Check = func(context.Context, string) error { return block } }, context.Background(), "blocked"},
		"ended": {func(r *Runner) {
			r.Check = func(context.Context, string) error { cancel(); return block }
		}, ended, "context canceled"},
	} {
		f := answering(t, "x")
		r := runner(f)
		c.change(r)

		var err error

		steps := recordtest.Run(t, func(ctx context.Context) {
			if name == "ended" {
				ctx = c.ctx
			}

			_, err = r.Generate(ctx, t.TempDir(), "x", nil)
		}).Kind("child")

		if err == nil || err.Error() != c.want || f.ran() || len(steps) != 0 || (name == "blocked" && !errors.Is(err, block)) {
			t.Errorf("%s: err = %v, ran %v, %d steps", name, err, f.ran(), len(steps))
		}
	}
}

func TestTheWholeInputIsCheckedOnce(t *testing.T) {
	var seen []string

	r := runner(answering(t, "{}"))
	r.Check = func(_ context.Context, text string) error { seen = append(seen, text); return nil }

	if _, err := r.Structured(context.Background(), "sys", "user \"quoted\"\nline", []byte("{}")); err != nil {
		t.Fatal(err)
	}

	if want := "sys\nuser \"quoted\"\nline\n\nReply with one JSON object that follows this JSON schema, and with nothing else:\n{}"; len(seen) != 1 || seen[0] != want {
		t.Errorf("checked = %q", seen)
	}

	r.Checked, r.Check = true, nil
	if _, err := r.Structured(context.Background(), "sys", "u", []byte("{}")); err != nil {
		t.Errorf("Checked: %v", err)
	}
}

func TestTheRecordHoldsNoEnvironment(t *testing.T) {
	t.Setenv("PRIVATE", "value-of-the-environment")

	good := runner(answering(t, "the answer"))
	missing := runner(fake{bin: "/nonexistent/opencode"})

	for name, r := range map[string]*Runner{"good": good, "missing": missing} {
		got := recordtest.Run(t, func(ctx context.Context) { _, _ = r.Generate(ctx, t.TempDir(), "the prompt", []string{"hidden-pattern"}) })

		steps := got.Kind("child")
		if len(steps) != 1 || steps[0]["stdin"] != "the prompt" || (steps[0]["error"] != nil) != (name == "missing") || (name == "good" && steps[0]["stdout"] != "the answer") {
			t.Fatalf("%s: steps = %v", name, steps)
		}

		if strings.Contains(got.Scanned, "value-of-the-environment") || strings.Contains(got.Scanned, "hidden-pattern") {
			t.Errorf("%s: the record holds the environment", name)
		}
	}
}

func TestStartErrors(t *testing.T) {
	if _, err := runner(fake{bin: "/nonexistent/opencode"}).Generate(context.Background(), t.TempDir(), "x", nil); err == nil || !strings.HasPrefix(err.Error(), "starting opencode: ") {
		t.Errorf("missing binary: %v", err)
	}

	// The child does not run without its rules.
	deny := make([]string, 200)
	for i := range deny {
		deny[i] = strconv.Itoa(i) + strings.Repeat("d", 900)
	}

	f := answering(t, "x")
	if _, err := runner(f).Generate(context.Background(), t.TempDir(), "x", deny); err == nil || !strings.HasPrefix(err.Error(), "starting opencode: ") || f.ran() {
		t.Errorf("long deny list: %v, ran %v", err, f.ran())
	}
}

// gone fails when the process of the fake is still there.
func (f fake) gone(t *testing.T) {
	t.Helper()

	pid, err := strconv.Atoi(strings.TrimSpace(f.file(t, "pid")))
	if err != nil {
		t.Fatal(err)
	}

	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("child %d still runs (%v)", pid, err)
	}
}

func TestBudgetAndCancelStopTheProcessGroup(t *testing.T) {
	f := newFake(t, "cat \"$D/events\"\nsleep 30", stepStart, finishEvent("0.3"))
	r := runner(f)
	r.BudgetUSD = 0.25

	start := time.Now()

	if _, err := r.Generate(context.Background(), t.TempDir(), "x", nil); err == nil || err.Error() != "opencode: stopped at the budget of 0.25 USD" || time.Since(start) > 10*time.Second {
		t.Errorf("budget: err = %v after %v", err, time.Since(start))
	}

	f.gone(t)

	last := newFake(t, `cat "$D/events"`, stepStart, textEvent("x"), finishEvent("0.3"))
	r.Bin = last.bin

	if _, err := r.Generate(context.Background(), t.TempDir(), "x", nil); err == nil || !strings.Contains(err.Error(), "budget") {
		t.Errorf("last step: err = %v", err)
	}

	f = newFake(t, "sleep 30")
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)

	defer cancel()

	if _, err := runner(f).Generate(ctx, t.TempDir(), "x", nil); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, child.ErrSlotWait) {
		t.Errorf("cancel: err = %v", err)
	}

	f.gone(t)
}

func TestAnEndedWaitForASlotIsToldApart(t *testing.T) {
	f := answering(t, "x")
	r := runner(f)

	release, err := r.Limit.Acquire(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	if _, err := r.Generate(ctx, t.TempDir(), "x", nil); !errors.Is(err, child.ErrSlotWait) || f.ran() {
		t.Errorf("err = %v, ran %v", err, f.ran())
	}
}
```

Run `go test ./internal/backend/opencoderun`. Expected: `undefined: Runner`.

**Step 2.** Write `opencoderun.go`:

```go
package opencoderun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"strings"
	"time"

	"MOD/internal/api"
	"MOD/internal/backend/child"
	"MOD/internal/sched"
)

const (
	agentName = "aidevassist"
	// workSteps bounds the steps of Ask and Generate.
	workSteps    = 30
	workPrompt   = "You work in the current directory. Your only tools are read and glob. You change nothing. Do what the message asks."
	answerFormat = "Reply with one JSON object that follows this JSON schema, and with nothing else:"

	envContent = "OPENCODE_CONFIG_CONTENT"
	envDir     = "OPENCODE_CONFIG_DIR"
)

// Runner starts opencode children, at most Limit at a time over everything that shares the limit.
type Runner struct {
	// Bin is the absolute path of opencode, or a name found on PATH (explore.bin.opencode).
	Bin string
	// Model is provider/model[#variant], ModelKey its configuration key for the error.
	Model    string
	ModelKey string
	// ConfigDir is opencode_run.config_dir; empty gives every child a new empty directory.
	ConfigDir string
	// BudgetUSD caps the spend of one child; 0 sets no cap.
	BudgetUSD float64
	Limit     *sched.Sched
	// Grace is the time between SIGTERM and SIGKILL when a child must stop.
	Grace time.Duration
	// Check scans everything a child gets for secrets before it starts.
	Check func(ctx context.Context, text string) error
	// Checked says that the caller scans every text itself. Only the runner of the decisions sets it.
	// Without it a nil Check is an error.
	Checked bool
}

// permission is one rule of opencode; the last rule that matches wins.
type permission struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   string `json:"effect"`
}

type agentConfig struct {
	Mode        string       `json:"mode"`
	System      string       `json:"system"`
	Steps       int          `json:"steps"`
	Permissions []permission `json:"permissions"`
}

type inlineConfig struct {
	Share     string                 `json:"share"`
	Snapshots bool                   `json:"snapshots"`
	Agents    map[string]agentConfig `json:"agents"`
}

// call is one child. An empty dir is a new empty temporary directory.
type call struct {
	dir           string
	system, stdin string
	steps         int
	permissions   []permission
}

// reading allows read and glob, except for what deny covers.
func reading(deny []string) []permission {
	rules := []permission{{"*", "*", "deny"}, {"read", "*", "allow"}, {"glob", "*", "allow"}}
	for _, resource := range denyResources(deny) {
		rules = append(rules, permission{"read", resource, "deny"})
	}

	return rules
}

// Ask runs one question with cwd = root and returns the findings. deny are patterns relative to root
// that the child must not read. The wait for a child slot and the run share ctx.
func (r *Runner) Ask(ctx context.Context, root, task, query string, deny []string) ([]child.Finding, error) {
	answer, _, err := r.run(ctx, call{dir: root, system: workPrompt, stdin: child.ConceptPrompt("Read and Glob", task, query), steps: workSteps, permissions: reading(deny)})
	if err != nil {
		return nil, err
	}

	return child.Findings("opencode", answer)
}

// Generate runs one generative prompt with cwd = root and read-only tools and returns the answer
// text. deny is as for Ask.
func (r *Runner) Generate(ctx context.Context, root, input string, deny []string) (string, error) {
	answer, _, err := r.run(ctx, call{dir: root, system: workPrompt, stdin: input, steps: workSteps, permissions: reading(deny)})

	return answer, err
}

// Structured runs one answer in the shape of schema: no tools, cwd an empty temporary directory.
func (r *Runner) Structured(ctx context.Context, system, user string, schema []byte) (json.RawMessage, error) {
	answer, _, err := r.run(ctx, call{system: system, stdin: withSchema(user, schema), steps: 1, permissions: []permission{{"*", "*", "deny"}}})
	if err != nil {
		return nil, err
	}

	out := jsonObject(answer)
	if out == nil {
		return nil, errors.New("opencode's answer holds no JSON object")
	}

	return out, nil
}

// Consult asks a reviewer with read-only tools. The model is the runner's; Model, Effort, Transcript
// and ConfigDir of c are for claude.
func (r *Runner) Consult(ctx context.Context, c child.Consult) (*child.Reply, error) {
	answer, cost, err := r.run(ctx, call{dir: c.Dir, system: workPrompt, stdin: withSchema(c.Input, c.Schema), steps: c.MaxTurns, permissions: reading(c.Deny)})
	if err != nil {
		return nil, err
	}

	return &child.Reply{Structured: jsonObject(answer), Text: answer, Model: r.Model, CostUSD: cost}, nil
}

// withSchema puts the schema behind the input: opencode has no option for it, and it does not fit
// into an environment variable once it is escaped.
func withSchema(input string, schema []byte) string {
	return input + "\n\n" + answerFormat + "\n" + string(schema)
}

// jsonObject is the text from the first { to the last }, nil when that is no JSON.
func jsonObject(answer string) json.RawMessage {
	start, end := strings.Index(answer, "{"), strings.LastIndex(answer, "}")
	if start < 0 || end < start || !json.Valid([]byte(answer[start:end+1])) {
		return nil
	}

	return json.RawMessage(answer[start : end+1])
}

// run checks the input, runs the child and adds the step to the debug record of the call. A call that
// is refused before adds none.
func (r *Runner) run(ctx context.Context, c call) (answer string, cost float64, err error) {
	if r.Model == "" {
		return "", 0, errors.New("opencode: " + r.ModelKey + " is not set")
	}

	if err := r.clear(ctx, c.system+"\n"+c.stdin); err != nil {
		return "", 0, err
	}

	args := []string{"run", "--standalone", "--archived", "--format", "json", "--agent", agentName, "-m", r.Model}
	start := time.Now()
	out, err := r.start(ctx, c, args)

	child.Step(ctx, args, c.stdin, string(out.answer), time.Since(start), err)

	if err != nil {
		return "", 0, err
	}

	return string(out.answer), out.cost, nil
}

// clear runs the secret scan. A caller that gave up gets its own error instead of a block.
func (r *Runner) clear(ctx context.Context, text string) error {
	if r.Checked {
		return nil
	}

	if r.Check == nil {
		return errors.New("opencode: no secret scan is set")
	}

	err := r.Check(ctx, text)
	if ctx.Err() != nil {
		return ctx.Err()
	}

	return err
}

func (r *Runner) start(ctx context.Context, c call, args []string) (*events, error) {
	running, stop := context.WithCancel(ctx)
	defer stop()

	out := &events{budget: r.BudgetUSD, stop: stop}

	var temp tempDirs
	defer temp.remove()

	dir, err := temp.orNew(c.dir)
	if err != nil {
		return out, err
	}

	configDir, err := temp.orNew(r.ConfigDir)
	if err != nil {
		return out, err
	}

	content, err := json.Marshal(inlineConfig{Share: "disabled", Agents: map[string]agentConfig{
		agentName: {Mode: "primary", System: c.system, Steps: c.steps, Permissions: c.permissions},
	}})
	if err != nil {
		return out, fmt.Errorf("opencode: %w", err)
	}

	err = child.Run(running, child.Process{
		Name: "opencode", Bin: r.Bin, Dir: dir, Args: args, Env: environment(os.Environ(), string(content), configDir),
		Stdin: c.stdin, Stdout: out, Limit: r.Limit, Grace: r.Grace,
	})

	return out, out.finish(ctx, err)
}

// environment is base without what would bring another configuration into the child, and with the
// variables of every opencode child.
func environment(base []string, content, configDir string) []string {
	set := []string{
		envContent + "=" + content,
		envDir + "=" + configDir,
		"OPENCODE_CONFIG_PROJECT_DISABLE=1",
		"OPENCODE_DISABLE_CLAUDE_CODE=1",
		api.EnvDepth + "=1",
		api.EnvDecideChild + "=1",
	}

	drop := map[string]bool{"OPENCODE_CONFIG": true, "CLAUDECODE": true}

	for _, kv := range set {
		name, _, _ := strings.Cut(kv, "=")
		drop[name] = true
	}

	kept := slices.DeleteFunc(slices.Clone(base), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")

		return drop[name]
	})

	return append(kept, set...)
}

// tempDirs are the temporary directories of one call.
type tempDirs []string

// orNew returns dir, or a new empty directory when dir is empty.
func (t *tempDirs) orNew(dir string) (string, error) {
	if dir != "" {
		return dir, nil
	}

	dir, err := os.MkdirTemp("", "aidevassist-opencode-")
	if err != nil {
		return "", fmt.Errorf("temporary directory: %w", err)
	}

	*t = append(*t, dir)

	return dir, nil
}

func (t *tempDirs) remove() {
	for _, dir := range *t {
		if err := os.RemoveAll(dir); err != nil {
			log.Printf("opencode child: removing %s: %v", dir, err)
		}
	}
}
```

**Step 3.** Run `go test -count=1 ./internal/backend/opencoderun`, `go vet ./...`, `golangci-lint run`. Expected: pass. Commit: `feat: runner for opencode children`.

### Task 5: Configuration keys of `opencode_run`

Files: change `internal/config/schema.go`, `internal/config/config.go`, `internal/config/config_test.go`, `internal/configui/model_test.go`, `cmd/aidevassist/config_test.go`; create `internal/config/opencode_test.go`.

Consumes: nothing. Produces: `config.Selecting`, `config.DecideExternal`, and the schema keys `decide.opencode_run.model`, `loop.opencode_run.model`, `loop.opencode_run.max_budget_usd`, `loop.opencode_run.max_children`, `loop.fallback`, `advise.opencode_run.model`, `advise.opencode_run.max_turns`, `advise.opencode_run.max_budget_usd`, `advise.fallback`, `opencode_run.config_dir`, `explore.bin.opencode`.

**Step 1.** Write `internal/config/opencode_test.go`:

```go
package config

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func loaded(t *testing.T, toml string) *Config {
	t.Helper()

	cfg, err := Load(write(t, toml))
	if err != nil {
		t.Fatal(err)
	}

	return cfg
}

func TestOpencodeKeys(t *testing.T) {
	for name, want := range map[string]any{
		"explore.bin.opencode": "opencode", "opencode_run.config_dir": "", "decide.opencode_run.model": "",
		"loop.opencode_run.model": "", "loop.opencode_run.max_budget_usd": 0.25, "loop.opencode_run.max_children": int64(2),
		"advise.opencode_run.model": "", "advise.opencode_run.max_turns": int64(12), "advise.opencode_run.max_budget_usd": 3.0,
		"loop.fallback": "claude_p", "advise.fallback": "claude_p",
	} {
		k, ok := Lookup(name)
		if !ok || k.Class != Strict || k.Default != want {
			t.Errorf("%s = %+v, %v; want a strict key with the default %v", name, k, ok, want)
		}
	}

	for name, bounds := range map[string][2]int64{"loop.opencode_run.max_children": {1, 16}, "advise.opencode_run.max_turns": {1, 50}} {
		if k, _ := Lookup(name); k.Min != bounds[0] || k.Max != bounds[1] {
			t.Errorf("%s: %d..%d, want %v", name, k.Min, k.Max, bounds)
		}
	}

	for name, want := range map[string]string{
		"decide.backend": "typesafe,claude_p,opencode_run", "decide.fallback": "off,claude_p,opencode_run",
		"loop.backend": "claude_p,external,route,opencode_run", "loop.project_may_set": "claude_p,external,route,opencode_run",
		"loop.fallback": "claude_p,opencode_run", "advise.backend": "claude_p,external,opencode_run", "advise.fallback": "claude_p,opencode_run",
		"explore.plan.mode": "claude_p,local,off,opencode_run", "explore.concept.mode": "off,claude_p,opencode_run",
	} {
		if k, _ := Lookup(name); strings.Join(k.Enum, ",") != want {
			t.Errorf("enum of %s = %v, want %s", name, k.Enum, want)
		}
	}
}

func TestOpencodeModelValues(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")

	for _, value := range []string{"", "acme/fast", "acme/team/fast", "a_b-1.c/x#high", "_x/y"} {
		if err := Set(path, "loop.opencode_run.model", value); err != nil {
			t.Errorf("Set %q: %v", value, err)
		}
	}

	for _, value := range []string{"fast", "/fast", "acme/", "-m/fast", ".x/y", "acme/fa st", "acme/fast#", "acme/fast#a#b", "a#b/c", "acme/fast\x00", "acme/fast\n"} {
		if err := Set(path, "loop.opencode_run.model", value); err == nil || !strings.Contains(err.Error(), "must be provider/model or provider/model#variant") {
			t.Errorf("Set %q = %v", value, err)
		}
	}
}

func TestSelecting(t *testing.T) {
	for name, c := range map[string]struct{ toml, claude, opencode string }{
		"defaults": {"", "loop.backend,explore.plan.mode", ""},
		"all opencode": {"[decide]\nbackend = \"opencode_run\"\n[loop]\nbackend = \"opencode_run\"\n[advise]\nmode = \"brief\"\nbackend = \"opencode_run\"\n[explore.plan]\nmode = \"opencode_run\"\n[explore.concept]\nmode = \"opencode_run\"\n",
			"", "decide.backend,loop.backend,advise.backend,explore.plan.mode,explore.concept.mode"},
		"active fallbacks": {"[decide]\nfallback = \"opencode_run\"\n[loop]\nbackend = \"external\"\nfallback = \"opencode_run\"\n[advise]\nmode = \"full\"\nbackend = \"external\"\nfallback = \"opencode_run\"\n[explore.plan]\nmode = \"off\"\n",
			"", "decide.fallback,loop.fallback,advise.fallback"},
		"claude fallbacks": {"[decide]\nfallback = \"claude_p\"\n[loop]\nbackend = \"external\"\n[advise]\nmode = \"brief\"\nbackend = \"external\"\n[explore.plan]\nmode = \"off\"\n",
			"decide.fallback,loop.fallback,advise.fallback", ""},
		"inactive fallbacks": {"[decide]\nbackend = \"claude_p\"\nfallback = \"opencode_run\"\n[loop]\nbackend = \"route\"\nfallback = \"opencode_run\"\n[advise]\nbackend = \"opencode_run\"\nfallback = \"opencode_run\"\n[explore.plan]\nmode = \"off\"\n",
			"decide.backend", ""},
		"the reverse": {"[decide]\nbackend = \"opencode_run\"\nfallback = \"claude_p\"\n[loop]\nbackend = \"route\"\n[explore.plan]\nmode = \"off\"\n", "", "decide.backend"},
	} {
		cfg := loaded(t, c.toml)
		if got := strings.Join(cfg.Selecting("claude_p"), ","); got != c.claude {
			t.Errorf("%s: claude_p = %q, want %q", name, got, c.claude)
		}

		if got := strings.Join(cfg.Selecting("opencode_run"), ","); got != c.opencode {
			t.Errorf("%s: opencode_run = %q, want %q", name, got, c.opencode)
		}
	}
}

func TestMissingOpencodeModels(t *testing.T) {
	const url = "[decide]\nurl = \"http://d:1\"\n"

	for name, c := range map[string]struct{ toml, want string }{
		"nothing selected": {url, ""},
		"decide":           {"[decide]\nbackend = \"opencode_run\"\n", "decide.opencode_run.model"},
		"loop":             {url + "[loop]\nbackend = \"opencode_run\"\n", "loop.opencode_run.model"},
		"plan":             {url + "[explore.plan]\nmode = \"opencode_run\"\n", "loop.opencode_run.model"},
		"concept":          {url + "[explore.concept]\nmode = \"opencode_run\"\n", "loop.opencode_run.model"},
		"advise":           {url + "[advise]\nmode = \"brief\"\nbackend = \"opencode_run\"\n", "advise.opencode_run.model"},
		"advise off":       {url + "[advise]\nbackend = \"opencode_run\"\n", ""},
		"set to nothing":   {url + "[loop]\nbackend = \"opencode_run\"\n[loop.opencode_run]\nmodel = \"\"\n", "loop.opencode_run.model"},
		"set":              {url + "[loop]\nbackend = \"opencode_run\"\n[loop.opencode_run]\nmodel = \"a/b\"\n", ""},
	} {
		if got := names(loaded(t, c.toml).Missing()); got != c.want {
			t.Errorf("%s: missing = %q, want %q", name, got, c.want)
		}
	}

	for name, purpose := range map[string]string{"decide": "decisions", "loop": "generative work, plans and concept lenses", "advise": "advise"} {
		if k, _ := Lookup(name + ".opencode_run.model"); k.Prompt != "opencode model for "+purpose+" (provider/model)" {
			t.Errorf("%s: prompt = %q", name, k.Prompt)
		}
	}
}

func TestDecideExternal(t *testing.T) {
	const near, far = "url = \"http://127.0.0.1:1\"\n", "url = \"http://192.0.2.1:1\"\n"

	for _, c := range []struct {
		toml string
		want bool
	}{
		{near, false},
		{far, true},
		{near + "backend = \"opencode_run\"\n", true},
		{near + "fallback = \"opencode_run\"\n", true},
		{near + "fallback = \"claude_p\"\n", false},
		{far + "backend = \"claude_p\"\nfallback = \"opencode_run\"\n", false},
		{far + "backend = \"opencode_run\"\nfallback = \"claude_p\"\n", true},
	} {
		if got := loaded(t, "[decide]\n"+c.toml).DecideExternal(); got != c.want {
			t.Errorf("%q: DecideExternal = %v", c.toml, got)
		}
	}

	if cfg := loaded(t, "[decide]\n"+far+"backend = \"opencode_run\"\n"); cfg.DecideRemote() || cfg.DecideEgress() {
		t.Error("decide.url counts although opencode answers")
	}
}

func TestOpencodeBudgetsAreChecked(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")

	for _, key := range []string{"loop.opencode_run.max_budget_usd", "advise.opencode_run.max_budget_usd"} {
		for _, value := range []string{"0", "21", "nan"} {
			if err := Set(path, key, value); err == nil {
				t.Errorf("Set(%s, %s) succeeded", key, value)
			}
		}
	}

	if err := Set(path, "opencode_run.config_dir", "rel"); err == nil {
		t.Error("a relative config_dir was accepted")
	}

	if got := Defaults().Strings("loop.project_may_set"); slices.Contains(got, "opencode_run") {
		t.Errorf("default loop.project_may_set = %v", got)
	}
}
```

Adapt `config_test.go`: in `TestDecideKeysLeadTheSchema` insert `"decide.opencode_run.model"` behind `"decide.claude_p.model"`; in `TestDecideValueMessages` the two messages end in `typesafe, claude_p, opencode_run` and `off, claude_p, opencode_run`; in `TestLoopBackendRoute` the wanted enum of `advise.backend` is `{"claude_p", "external", "opencode_run"}`; in `TestBinaryKeysAreNamesOrAbsolutePaths` the number 6 becomes 7 (twice); in `TestNonFiniteNumbersAreRejected` add the two new budget keys. In `configui/model_test.go` the expectation of `TestDetail` becomes `allowed: claude_p, external, route, opencode_run`. In `TestSearch` of the same file the filter `MAX_BUD` now matches four rows, in this order: `loop.claude_p.max_budget_usd`, `loop.opencode_run.max_budget_usd`, `advise.claude_p.max_budget_usd`, `advise.opencode_run.max_budget_usd`. Both checks for 2 visible rows become 4 (the first message says `want the two budgets of loop and the two of advise`), and the key expected after `down` and after `esc` becomes `loop.opencode_run.max_budget_usd` in both places.

In `cmd/aidevassist/config_test.go` add:

```go
func TestConfigCheckNamesAMissingOpencodeModel(t *testing.T) {
	dir := home(t)
	writeConfig(t, dir, "[decide]\nurl = \"http://127.0.0.1:1\"\n[loop]\nbackend = \"opencode_run\"\n")

	code, stdout, _ := exec1(t, "config", "check", "--format", "tsv")
	if want := "missing\tloop.opencode_run.model\t\topencode model for generative work, plans and concept lenses (provider/model)\n"; code != exitIncomplete || stdout != want {
		t.Errorf("exit %d, stdout %q, want %d and %q", code, stdout, exitIncomplete, want)
	}
}
```

Run `go test ./internal/config`. Expected: it does not compile (`Selecting` undefined).

**Step 2.** In `schema.go`:

- Constant `backendOpencode = "opencode_run"` next to the others.
- Add `backendOpencode` at the end of the enums of `decide.backend`, `decide.fallback`, `loop.backend`, `loop.project_may_set` (only `Enum`, not `Default`), `advise.backend`, `explore.plan.mode`, `explore.concept.mode`. Do not change `External` in this task.
- New rows, each behind the key named in the comment:

```go
// behind decide.claude_p.model
{Name: "decide.opencode_run.model", Class: Strict, Default: "", Prompt: "opencode model for decisions (provider/model)", check: checked(checkModel)},
// behind llm.strict_public_remote
{Name: "opencode_run.config_dir", Class: Strict, Default: "", check: checked(checkAbsPathOrEmpty)},
// behind loop.backend
{Name: "loop.fallback", Class: Strict, Default: backendClaudeP, Enum: []string{backendClaudeP, backendOpencode}},
// behind loop.claude_p.max_children
{Name: "loop.opencode_run.model", Class: Strict, Default: "", Prompt: "opencode model for generative work, plans and concept lenses (provider/model)", check: checked(checkModel)},
{Name: "loop.opencode_run.max_budget_usd", Class: Strict, Kind: KindFloat, Default: 0.25, check: checked(checkBudget)},
{Name: "loop.opencode_run.max_children", Class: Strict, Kind: KindInt, Default: int64(2), Min: 1, Max: 16},
// behind advise.backend
{Name: "advise.fallback", Class: Strict, Default: backendClaudeP, Enum: []string{backendClaudeP, backendOpencode}},
// behind advise.claude_p.max_budget_usd
{Name: "advise.opencode_run.model", Class: Strict, Default: "", Prompt: "opencode model for advise (provider/model)", check: checked(checkModel)},
{Name: "advise.opencode_run.max_turns", Class: Strict, Kind: KindInt, Default: int64(12), Min: 1, Max: 50},
{Name: "advise.opencode_run.max_budget_usd", Class: Strict, Kind: KindFloat, Default: 3.0, check: checked(checkBudget)},
// behind explore.bin.claude
{Name: "explore.bin.opencode", Class: Strict, Default: "opencode", check: checked(checkCommand)},
```

- The check:

```go
// opencodeModel is a model of opencode: provider/model, optionally with a variant. It does not start
// with "-", so that opencode cannot read it as an option.
var opencodeModel = regexp.MustCompile(`^[A-Za-z0-9_][^\s/#]*/[^\s#]+(#[^\s#]+)?$`)

// checkModel accepts an empty value, which Missing reports when the model is needed.
func checkModel(s string) error {
	if s != "" && (!opencodeModel.MatchString(s) || strings.ContainsFunc(s, unicode.IsControl)) {
		return errors.New("must be provider/model or provider/model#variant")
	}

	return nil
}
```

In `config.go`: `Missing` uses `c.needs(k) && !c.given(k.Name)`; update its comment (the model of `opencode_run` once something selects it). Add to `needs`:

```go
case "decide.opencode_run.model":
	return c.opencodeNeeds("decide.")
case "loop.opencode_run.model":
	return c.opencodeNeeds("loop.") || c.opencodeNeeds("explore.")
case "advise.opencode_run.model":
	return c.opencodeNeeds("advise.")
```

and

```go
// given reports whether a needed key has a value. A model of opencode_run has no default, so an empty
// one is missing even when the file sets it.
func (c *Config) given(name string) bool {
	if strings.HasSuffix(name, ".opencode_run.model") {
		return c.String(name) != ""
	}

	return c.IsSet(name)
}

func (c *Config) opencodeNeeds(group string) bool {
	return slices.ContainsFunc(c.Selecting(backendOpencode), func(key string) bool { return strings.HasPrefix(key, group) })
}

// Selecting returns, in schema order, the keys that select backend, claude_p or opencode_run. A key
// that has no effect under the current values selects nothing.
func (c *Config) Selecting(backend string) []string {
	var keys []string

	for _, k := range schema {
		if c.selects(k.Name) && c.String(k.Name) == backend {
			keys = append(keys, k.Name)
		}
	}

	return keys
}

// selects reports whether the key names a backend that is used under the current values.
func (c *Config) selects(name string) bool {
	switch name {
	case "decide.backend", "loop.backend", "explore.plan.mode", "explore.concept.mode":
		return true
	case "decide.fallback":
		return c.String("decide.backend") == backendTypesafe
	case "loop.fallback":
		return c.String("loop.backend") == backendExternal
	case "advise.backend":
		return c.String("advise.mode") != "off"
	case "advise.fallback":
		return c.String("advise.mode") != "off" && c.String("advise.backend") == backendExternal
	}

	return false
}

// DecideExternal reports whether a decision request can leave this machine for a recipient other than
// Claude: a remote decide.url, or opencode as the backend or as the fallback that is in use.
func (c *Config) DecideExternal() bool {
	return c.DecideRemote() || c.opencodeNeeds("decide.")
}
```

**Step 3.** Run `go test ./internal/config ./internal/configui ./internal/projcfg ./cmd/aidevassist`, `golangci-lint run`. Expected: pass (`TestEveryExternalKeyHasItsEndpoint` too, because `External` did not change). Commit: `feat: configuration keys of the backend opencode_run`.

### Task 6: `opencode_run` is external, and the recipient is named

Files: change `internal/config/schema.go`, `internal/config/opencode_test.go`, `cmd/aidevassist/trust.go`, `cmd/aidevassist/config_test.go`, `internal/configui/control.go`, `internal/configui/edit_test.go`.

Consumes: `decide.opencode_run.model`, `loop.opencode_run.model`, `advise.opencode_run.model`, `loop.fallback`, `advise.fallback`. Produces: `config.External.opencode_run`.

**Step 1.** Tests.

`internal/config/opencode_test.go`:

```go
func TestOpencodeIsExternal(t *testing.T) {
	for _, name := range []string{"loop.backend", "explore.plan.mode", "explore.concept.mode"} {
		if k, _ := Lookup(name); !k.IsExternal("opencode_run") || k.IsExternal("claude_p") {
			t.Errorf("%s: external values %v", name, k.External)
		}
	}
}
```

`cmd/aidevassist/config_test.go`: replace `TestEveryExternalKeyHasItsEndpoint` and its comment:

```go
// The approval dialog names the recipient of every value it lists: an external value without one would
// be approved without its recipient.
func TestEveryExternalKeyHasItsEndpoint(t *testing.T) {
	for _, k := range config.Keys() {
		for _, value := range k.External {
			if target, ok := config.Lookup(endpointOf(k.Name, value)); !ok || target.Class != config.Strict {
				t.Errorf("%s = %s has no strict recipient key", k.Name, value)
			}
		}
	}

	if got := endpointOf("loop.backend", "claude_p"); got != "" {
		t.Errorf("claude_p has the recipient key %q", got)
	}
}

func TestTrustNamesTheOpencodeModelOnce(t *testing.T) {
	dir := home(t)
	repo := gitRepo(t, "[explore.plan]\nmode = \"opencode_run\"\n[explore.concept]\nmode = \"opencode_run\"\n")

	if got := planMode(t, repo); got != "claude_p project-untrusted" {
		t.Errorf("before the approval: %s", got)
	}

	withTTY(t, "n\n", nil)

	if _, out, _ := exec1(t, "trust", repo); strings.Count(out, "Target model (loop.opencode_run.model): not set\n") != 1 || strings.Contains(out, "Target endpoint") {
		t.Errorf("dialog without a model = %q", out)
	}

	writeConfig(t, dir, "[loop.opencode_run]\nmodel = \"acme/fast\"\n")
	withTTY(t, "y\n", nil)

	if out := mustRun(t, "trust", repo); !strings.Contains(out, "explore.plan.mode = opencode_run") || strings.Count(out, "Target model (loop.opencode_run.model): acme/fast\n") != 1 {
		t.Errorf("dialog = %q", out)
	}

	if got := planMode(t, repo); got != "opencode_run project" {
		t.Errorf("after the approval: %s", got)
	}
}
```

`internal/configui/edit_test.go`: in `TestExternalValuesAreMarked` widen the window and accept the second external value: after `m, _ := open(t, "")` add `m = resize(t, m, 200, 40)`, and the condition in the loop becomes

```go
option := strings.TrimLeft(line, "> ")
if strings.Contains(line, mark) != (strings.HasPrefix(option, want+gap) || strings.HasPrefix(option, "opencode_run"+gap)) {
```

Add:

```go
func TestAnOpencodeValueNamesItsModel(t *testing.T) {
	const mark = "sends data outside this machine and Claude: "

	for name, want := range map[string]string{
		"decide.backend": "decide.opencode_run.model", "decide.fallback": "decide.opencode_run.model",
		"loop.backend": "acme/fast", "loop.fallback": "acme/fast", "explore.plan.mode": "acme/fast", "explore.concept.mode": "acme/fast",
		"advise.backend": "advise.opencode_run.model", "advise.fallback": "advise.opencode_run.model",
	} {
		m, _ := open(t, "[loop.opencode_run]\nmodel = \"acme/fast\"\n")
		says(t, send(t, goTo(t, resize(t, m, 200, 40), name), "enter"), "opencode_run "+mark+want)
	}
}
```

Run `go test ./internal/config ./internal/configui ./cmd/aidevassist`. Expected: `endpointOf` is not a function; after that the external test fails.

**Step 2.** `schema.go`: `External` of `loop.backend` is `{backendExternal, backendOpencode}`, of `explore.plan.mode` `{planLocal, backendOpencode}`, and `explore.concept.mode` gets `External: []string{backendOpencode}`.

`trust.go`: replace the map and the loop over `keys`:

```go
// endpointOf names, for a policy key with an external value, the key that holds the recipient: the
// endpoint or the model. It is "" for a value that sends data to nobody new.
func endpointOf(key, value string) string {
	switch {
	case key == "loop.backend" && value == "external":
		return "llm.url"
	case key == "explore.plan.mode" && value == "local":
		return "embed.url"
	case value == "opencode_run" && (key == "loop.backend" || key == "explore.plan.mode" || key == "explore.concept.mode"):
		return "loop.opencode_run.model"
	}

	return ""
}

// printRecipients prints who gets the data of the requested values, each recipient once.
func printRecipients(w io.Writer, eff *api.EffectiveConfig, loosened []api.ConfigEntry) {
	named := map[string]bool{}

	for _, e := range loosened {
		target, ok := eff.Entry(endpointOf(e.Key, config.Format(e.Requested)))
		if !ok || named[target.Key] {
			continue
		}

		named[target.Key] = true

		kind, value := "endpoint", config.Format(target.Value)
		if strings.HasSuffix(target.Key, ".model") {
			kind = "model"

			if value == "" {
				value = "not set"
			}
		}

		fmt.Fprintf(w, "Target %s (%s): %s\n", kind, target.Key, value)
	}
}
```

Call `printRecipients(stdout, eff, loosened)` after the empty line.

`control.go`:

```go
const (
	externalMark = "sends data outside this machine and Claude"
	opencodeRun  = "opencode_run"
)

// external reports whether a value sends data to a recipient other than this machine and Claude. The
// schema lists external values only for policy keys, where a project file needs trust for them; the
// strict keys that do so too are named here.
func external(k config.Key, value string) bool {
	if k.IsExternal(value) {
		return true
	}

	switch k.Name {
	case "advise.backend":
		return value == "external" || value == opencodeRun
	case "advise.fallback", "loop.fallback", "decide.backend", "decide.fallback":
		return value == opencodeRun
	}

	return false
}

// mark is the text behind an external value. For opencode it names the model, or the key of the model
// while that is empty.
func (m Model) mark(k config.Key, value string) string {
	if value != opencodeRun {
		return externalMark
	}

	group := groupOf(k.Name)
	if group != "decide" && group != "advise" {
		group = "loop"
	}

	name := group + ".opencode_run.model"

	for _, r := range m.rows {
		if model, _ := r.value.(string); r.name == name && model != "" {
			return externalMark + ": " + model
		}
	}

	return externalMark + ": " + name
}
```

In `option` compute `mark := m.mark(k, value)` after the `external` check and use it in place of `externalMark` in both places.

**Step 3.** Run the same tests and `golangci-lint run`. Expected: pass. Commit: `feat: a project file needs trust for opencode_run, and the dialogs name the model`.

### Task 7: Policy of a loop call

Files: change `internal/egress/egress.go`, `internal/egress/text.go` (comment only), `internal/egress/egress_test.go`.

Consumes: nothing. Produces: `egress.BackendOpencode`, `egress.Gate.Policy.opencode_run`.

**Step 1.** Add these rows to `cases` of `TestPolicy`:

```go
{"daemon opencode", Gate{DaemonBackend: BackendOpencode, RequireTrust: true}, effWith("/r", api.SourceDaemon, BackendOpencode, ""), Decision{BackendOpencode, api.SourceDaemon}},
{"daemon and project opencode", Gate{DaemonBackend: BackendOpencode, RequireTrust: true, Trust: fixedTrust{}}, effWith("/r", api.SourceProject, BackendOpencode, "abc"), Decision{BackendOpencode, api.SourceDaemon}},
{"project opencode trusted", Gate{DaemonBackend: BackendClaudeP, RequireTrust: true, Trust: trusted}, effWith("/r", api.SourceProject, BackendOpencode, "abc"), Decision{BackendOpencode, api.SourceProject}},
{"project opencode, require_trust off", Gate{DaemonBackend: BackendClaudeP, Trust: fixedTrust{}}, effWith("/r", api.SourceProject, BackendOpencode, "abc"), Decision{BackendOpencode, api.SourceProject}},
{"project opencode not trusted", Gate{DaemonBackend: BackendClaudeP, RequireTrust: true, Trust: fixedTrust{}}, effWith("/r", api.SourceProject, BackendOpencode, "abc"), Decision{BackendClaudeP, api.SourceProjectUntrusted}},
{"daemon external, project opencode not trusted", Gate{DaemonBackend: BackendExternal, RequireTrust: true, Trust: fixedTrust{}}, effWith("/r", api.SourceProject, BackendOpencode, "abc"), Decision{BackendClaudeP, api.SourceProjectUntrusted}},
{"daemon opencode, project external trusted", Gate{DaemonBackend: BackendOpencode, RequireTrust: true, Trust: trusted}, effWith("/r", api.SourceProject, BackendExternal, "abc"), Decision{BackendExternal, api.SourceProject}},
{"daemon opencode, project external not trusted", Gate{DaemonBackend: BackendOpencode, RequireTrust: true, Trust: fixedTrust{}}, effWith("/r", api.SourceProject, BackendExternal, "abc"), Decision{BackendOpencode, api.SourceProjectUntrusted}},
{"daemon route, project opencode not trusted", Gate{DaemonBackend: BackendRoute, RequireTrust: true, Trust: fixedTrust{}}, effWith("/r", api.SourceProject, BackendOpencode, "abc"), Decision{BackendRoute, api.SourceProjectUntrusted}},
{"daemon opencode, project claude_p", Gate{DaemonBackend: BackendOpencode, RequireTrust: true, Trust: fixedTrust{}}, effWith("/r", api.SourceProject, BackendClaudeP, "abc"), Decision{BackendClaudeP, api.SourceProject}},
{"daemon opencode, project route", Gate{DaemonBackend: BackendOpencode, RequireTrust: true, Trust: fixedTrust{}}, effWith("/r", api.SourceProject, BackendRoute, "abc"), Decision{BackendRoute, api.SourceProject}},
{"daemon opencode kept over an untrusted project", Gate{DaemonBackend: BackendOpencode, RequireTrust: true, Trust: fixedTrust{}}, effWith("/r", api.SourceProjectUntrusted, BackendOpencode, "abc"), Decision{BackendOpencode, api.SourceProjectUntrusted}},
{"untrusted label opencode", Gate{DaemonBackend: BackendClaudeP, RequireTrust: true, Trust: trusted}, effWith("/r", api.SourceProjectUntrusted, BackendOpencode, "abc"), Decision{BackendClaudeP, api.SourceProjectUntrusted}},
{"opencode as a default", Gate{DaemonBackend: BackendOpencode}, effWith("/r", api.SourceDefault, BackendOpencode, ""), Decision{BackendClaudeP, api.SourceDefault}},
{"a value that is no string", Gate{DaemonBackend: BackendOpencode}, effWith("/r", api.SourceDaemon, 3, ""), Decision{BackendClaudeP, api.SourceDaemon}},
```

Add a test that `opencode_run` does not pass the gate:

```go
func TestGateCheckBlocksOpencode(t *testing.T) {
	g := &Gate{DaemonBackend: BackendOpencode, RequireTrust: true}

	_, err := g.Check(context.Background(), effWith(t.TempDir(), api.SourceDaemon, BackendOpencode, ""), Payload{Text: "x"})

	var blocked *Blocked
	if !errors.As(err, &blocked) || blocked.Check != "policy" {
		t.Errorf("Check = %v, want a policy block", err)
	}
}
```

Run `go test ./internal/egress -run 'TestPolicy|TestGateCheck'`. Expected: `undefined: BackendOpencode`.

**Step 2.** Add `BackendOpencode = "opencode_run"` to the constants, name it in the comments of the constants and of `Decision`, and replace the part of `Policy` behind the lookup of the entry:

```go
	value, _ := e.Value.(string)

	switch {
	case value == BackendRoute:
		return Decision{BackendRoute, e.Source}
	case value != BackendExternal && value != BackendOpencode:
		return Decision{BackendClaudeP, e.Source}
	case e.Source == api.SourceDaemon:
		return Decision{value, api.SourceDaemon}
	case e.Source == api.SourceProject:
		return g.projectPolicy(eff, value)
	case e.Source == api.SourceProjectUntrusted && value == BackendOpencode && g.DaemonBackend == BackendOpencode:
		// The entry holds the daemon's value while the one of the project file is not approved.
		return Decision{BackendOpencode, api.SourceProjectUntrusted}
	}

	return Decision{BackendClaudeP, e.Source}
}

// projectPolicy is the backend for a value of a project file that sends data to a recipient other
// than this machine and Claude.
func (g *Gate) projectPolicy(eff *api.EffectiveConfig, value string) Decision {
	switch {
	case g.DaemonBackend == value:
		return Decision{value, api.SourceDaemon}
	case !g.RequireTrust || g.trusted(eff):
		return Decision{value, api.SourceProject}
	case g.DaemonBackend == BackendOpencode || g.DaemonBackend == BackendRoute:
		return Decision{g.DaemonBackend, api.SourceProjectUntrusted}
	}

	return Decision{BackendClaudeP, api.SourceProjectUntrusted}
}
```

Change the comment of `Policy`: external and opencode_run follow the same rule, and a value that is not approved keeps a daemon `route` or `opencode_run`. Change the comment of `CheckText`: it scans a text bound for a remote decision endpoint or for an opencode child; `egress.scan_secrets` and `decide.egress` do not switch the scan for an opencode child off.

**Step 3.** Run `go test ./internal/egress ./internal/loop ./internal/daemon`, `golangci-lint run`. Expected: pass. Commit: `feat: loop policy for opencode_run`.

### Task 8: opencode as decision child in `internal/backend/d1`

Files: change `internal/backend/d1/d1.go`, `internal/backend/d1/claude.go`, `internal/backend/d1/ask.go`, `internal/backend/d1/shape.go`, `internal/backend/d1/claude_test.go`, `internal/backend/d1/check_test.go`, `internal/backend/d1/step_test.go`, `internal/backend/d1/shape_test.go`, `internal/delegate/delegate.go`, `internal/delegate/delegate_test.go`, `internal/daemon/server.go`; create `internal/backend/d1/opencode_test.go`, `internal/delegate/size_scan_test.go`.

Consumes: `child.ErrSlotWait`. Produces: `d1.Child`, `d1.BackendOpencode`, `d1.Client.ChildModel`, `d1.Client.ChildBackend`, `d1.Client.ChildCheck`, `d1.StateTooLongError`.

**Step 1.** Write `internal/backend/d1/opencode_test.go`:

```go
package d1

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"MOD/internal/egress"
	"MOD/internal/obs"
	"MOD/internal/record/recordtest"
)

// fakeChild answers every decision with oneAnswer and keeps what it got.
type fakeChild struct {
	calls atomic.Int32
	user  string
	left  time.Duration
}

func (f *fakeChild) Structured(ctx context.Context, _, user string, _ []byte) (json.RawMessage, error) {
	f.calls.Add(1)
	f.user = user

	if d, ok := ctx.Deadline(); ok {
		f.left = time.Until(d)
	}

	return json.RawMessage(`{"answers":` + oneAnswer + `}`), nil
}

type textCheck = func(context.Context, string) error

// opencodeClients are a client whose backend is opencode, and one whose loopback endpoint fails so
// that opencode steps in.
func opencodeClients(t *testing.T, child Child, check textCheck) map[string]*Client {
	t.Helper()

	var calls atomic.Int32

	return map[string]*Client{
		"backend": {Timeout: 5 * time.Second, Cooldown: time.Minute, Backend: BackendOpencode, Claude: child, ChildModel: "acme/d", ChildBackend: BackendOpencode, ChildCheck: check},
		"fallback": {URL: refusing(t, http.StatusInternalServerError, "", &calls).URL, Timeout: 5 * time.Second, Cooldown: time.Minute, Fallback: true,
			Claude: child, ChildModel: "acme/d", ChildBackend: BackendOpencode, ChildCheck: check},
	}
}

func pass(context.Context, string) error { return nil }

func TestOpencodeAnswersADecision(t *testing.T) {
	for name, c := range opencodeClients(t, &fakeChild{}, pass) {
		var (
			model string
			err   error
		)

		steps := recordtest.Run(t, func(ctx context.Context) { model, _, err = c.Ask(ctx, "s", yesNo) }).Kind("decision")

		want := map[string]string{"backend": "opencode_run", "fallback": "fallback"}[name]
		if err != nil || model != "acme/d" || len(steps) != 1 || steps[0]["backend"] != want {
			t.Errorf("%s: model %q, err %v, steps %v", name, model, err, steps)
		}
	}
}

func TestTheCheckSeesTheRawTextAndTheIds(t *testing.T) {
	for name := range opencodeClients(t, nil, nil) {
		var seen string

		c := opencodeClients(t, &fakeChild{}, func(_ context.Context, text string) error { seen = text; return nil })[name]

		if _, _, err := c.Ask(context.Background(), "the \"state\"", map[string]Question{"q0": {Type: "noul", Instructions: "one\ntwo"}}); err != nil {
			t.Fatal(err)
		}

		if want := "the \"state\"\none\ntwo\nq0\n"; seen != want {
			t.Errorf("%s: checked %q, want %q", name, seen, want)
		}
	}
}

func TestABlockedDecisionOpensNoCooldown(t *testing.T) {
	for _, name := range []string{"backend", "fallback"} {
		blocked, child := true, &fakeChild{}
		c := opencodeClients(t, child, func(context.Context, string) error {
			if blocked {
				return &egress.Blocked{Check: "secrets", Reason: "found"}
			}

			return nil
		})[name]

		var err error

		steps := recordtest.Run(t, func(ctx context.Context) { _, _, err = c.Ask(ctx, "s", yesNo) }).Kind("decision")

		var block *egress.Blocked
		if !errors.As(err, &block) || child.calls.Load() != 0 {
			t.Fatalf("%s: err = %v, %d children", name, err, child.calls.Load())
		}

		// The step names who was asked before, and a blocked backend counts no request.
		if name == "backend" && (steps[0]["backend"] != nil || c.Stats() != (Stats{})) {
			t.Errorf("backend: step %v, stats %+v", steps[0], c.Stats())
		}

		if name == "fallback" && (steps[0]["backend"] != "endpoint" || c.Stats().Failures != 1) {
			t.Errorf("fallback: step %v, stats %+v", steps[0], c.Stats())
		}

		blocked = false

		if _, _, err := c.Ask(context.Background(), "s", yesNo); err != nil || child.calls.Load() != 1 {
			t.Errorf("%s: after the block: %v, %d children", name, err, child.calls.Load())
		}
	}
}

// The questions reach the child as JSON, where \n in front of a token hides it from a \b rule.
func TestTheRealScannerFindsATokenOnTheSecondLineOfAQuestion(t *testing.T) {
	scanner, err := egress.SecretScanner()
	if err != nil {
		t.Fatal(err)
	}

	gate := &egress.Gate{Scanner: scanner, Audit: obs.Open(filepath.Join(t.TempDir(), "audit.jsonl")), Model: "acme/d"}
	// Put together at run time, so that no scanner flags this file.
	token := "np" + "m_" + "aB3dE5fG7hJ9kL1mN2pQ4rS6tU8vW0xY2zA4"
	child := &fakeChild{}

	for name, c := range opencodeClients(t, child, gate.CheckText) {
		_, _, err := c.Ask(context.Background(), "s", map[string]Question{"q0": {Type: "noul", Instructions: "Is this fine?\n" + token}})

		var block *egress.Blocked
		if !errors.As(err, &block) || block.Check != "secrets" || child.calls.Load() != 0 {
			t.Errorf("%s: err = %v, %d children", name, err, child.calls.Load())
		}
	}
}

func TestTheScanTakesNoTimeFromTheChild(t *testing.T) {
	for _, name := range []string{"backend", "fallback"} {
		child := &fakeChild{}
		c := opencodeClients(t, child, func(context.Context, string) error { time.Sleep(700 * time.Millisecond); return nil })[name]
		c.Timeout = time.Second

		if _, _, err := c.Ask(context.Background(), "s", yesNo); err != nil || child.left < 700*time.Millisecond {
			t.Errorf("%s: err = %v, %v left for the child", name, err, child.left)
		}
	}
}

func TestAScanOverTheTimeoutIsABlock(t *testing.T) {
	for _, name := range []string{"backend", "fallback"} {
		child, slow := &fakeChild{}, true
		c := opencodeClients(t, child, func(ctx context.Context, _ string) error {
			if !slow {
				return nil
			}

			<-ctx.Done()

			return &egress.Blocked{Check: "secrets", Reason: "the secret scan failed"}
		})[name]
		c.Timeout = 200 * time.Millisecond

		var block *egress.Blocked
		if _, _, err := c.Ask(context.Background(), "s", yesNo); !errors.As(err, &block) {
			t.Fatalf("%s: err = %v, want the block", name, err)
		}

		slow = false

		if _, _, err := c.Ask(context.Background(), "s", yesNo); err != nil || child.calls.Load() != 1 {
			t.Errorf("%s: after the slow scan: %v", name, err)
		}
	}
}

func TestOpencodeNeedsAScan(t *testing.T) {
	child := &fakeChild{}

	for name, c := range opencodeClients(t, child, nil) {
		if _, _, err := c.Ask(context.Background(), "s", yesNo); err == nil || !strings.Contains(err.Error(), "no secret scan is set") || child.calls.Load() != 0 {
			t.Errorf("%s: Ask = %v, %d children", name, err, child.calls.Load())
		}

		if err := c.Clear(context.Background(), "s"); err == nil {
			t.Errorf("%s: Clear passed without a scan", name)
		}
	}
}

func TestClaudeRunsNoChildCheck(t *testing.T) {
	for name, c := range opencodeClients(t, &fakeChild{}, func(context.Context, string) error { return errBlocked }) {
		c.ChildBackend = BackendClaudeP
		if name == "backend" {
			c.Backend = BackendClaudeP
		}

		if _, _, err := c.Ask(context.Background(), "s", yesNo); err != nil {
			t.Errorf("%s: err = %v", name, err)
		}

		if err := c.Clear(context.Background(), "s"); err != nil {
			t.Errorf("%s: Clear = %v", name, err)
		}
	}
}

func TestClearRunsBothChecks(t *testing.T) {
	both := opencodeClients(t, &fakeChild{}, func(_ context.Context, text string) error {
		if strings.Contains(text, "child") {
			return errors.New("blocked for the child")
		}

		return nil
	})["fallback"]
	both.Check = func(_ context.Context, text string) error {
		if strings.Contains(text, "endpoint") {
			return errors.New("blocked for the endpoint")
		}

		return nil
	}

	for text, want := range map[string]string{"endpoint child": "blocked for the endpoint", "child": "blocked for the child", "plain": ""} {
		if err := both.Clear(context.Background(), text); (err == nil) != (want == "") || (err != nil && err.Error() != want) {
			t.Errorf("%s: Clear = %v, want %q", text, err, want)
		}
	}
}

func TestOpencodeTextsNameTheBackend(t *testing.T) {
	c := opencodeClients(t, &fakeChild{}, pass)["backend"]

	_, _, err := c.Ask(context.Background(), longState(MaxStateRunes+1), yesNo)

	var long *StateTooLongError
	if !errors.As(err, &long) || long.Backend != "opencode_run" || err.Error() != "decision model (opencode_run): the text is longer than 150000 characters" {
		t.Errorf("long state: %v", err)
	}

	if _, _, err := c.Ask(context.Background(), "s", map[string]Question{"q0": {Type: "other"}}); err == nil || !strings.HasPrefix(err.Error(), "decision model (opencode_run): question q0") {
		t.Errorf("question: %v", err)
	}

	c.Claude = nil
	if _, _, err := c.Ask(context.Background(), "s", yesNo); err == nil || err.Error() != "decision model (opencode_run): no opencode runner configured" {
		t.Errorf("no runner: %v", err)
	}
}
```

Write `internal/delegate/size_scan_test.go`:

```go
package delegate

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"MOD/internal/api"
	"MOD/internal/backend/d1"
	"MOD/internal/egress"
	"MOD/internal/obs"
)

type countingChild struct{ calls int }

func (c *countingChild) Structured(context.Context, string, string, []byte) (json.RawMessage, error) {
	c.calls++

	return nil, errors.New("no answer")
}

// The child sees the cut state only. A key that lies across the cut is found in the uncut one.
func TestSizeScansTheUncutTaskForAnOpencodeChild(t *testing.T) {
	scanner, err := egress.SecretScanner()
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	defer srv.Close()

	const line = "no key material, a filler line of the armored block for tests 0123\n"

	// Put together at run time, so that no scanner flags this file.
	key := "-----BEGIN PGP PRIVATE" + " KEY BLOCK-----\n" + strings.Repeat(line, 20) + "-----END PGP PRIVATE" + " KEY BLOCK-----\n"
	task := strings.Repeat("plain word\n", 420) + key + strings.Repeat("plain word\n", 400)

	if cut, was := CutMiddle(task, api.MaxSizeState); !was || strings.Contains(cut, "-----END") || !strings.Contains(cut, "-----BEGIN") {
		t.Fatal("the key does not lie across the cut")
	}

	for name, c := range map[string]*d1.Client{
		"backend":  {Backend: d1.BackendOpencode},
		"fallback": {URL: srv.URL, Fallback: true},
	} {
		child := &countingChild{}
		gate := &egress.Gate{Scanner: scanner, Audit: obs.Open(filepath.Join(t.TempDir(), "audit.jsonl"))}
		c.Timeout, c.Claude, c.ChildModel, c.ChildBackend, c.ChildCheck = 10*time.Second, child, "acme/d", d1.BackendOpencode, gate.CheckText

		_, err := Size(context.Background(), c, api.SizeInput{Task: task})

		var blocked *egress.Blocked
		if !errors.As(err, &blocked) || blocked.Check != "secrets" || child.calls != 0 || c.Stats().Requests != 0 {
			t.Errorf("%s: err = %v, %d children, stats %+v", name, err, child.calls, c.Stats())
		}
	}
}
```

Adapt the existing tests:

- `claude_test.go`: add `const childModel = "claude-haiku-5-5"`; `decider` uses it. In `claude_test.go`, `check_test.go` and `step_test.go` every `Claude: decider(bin)` becomes `Claude: decider(bin), ChildModel: childModel`. The two slot tests take the runner in a variable: `r := decider(bin)`, `r.Limit = sched.New(1)`, the client gets `Claude: r`, and `c.Claude.Limit` becomes `r.Limit`.
- The checks with `errors.Is(err, ErrStateTooLong)` become a helper: `func tooLong(err error) bool { var e *StateTooLongError; return errors.As(err, &e) && e.Backend == BackendClaudeP }`.
- `shape_test.go`: `answerSchema(x)` becomes `answerSchema(BackendClaudeP, x)`, `checkAnswers(x, y)` becomes `checkAnswers(BackendClaudeP, x, y)`.
- `delegate_test.go`: run `TestATextTooLongForTheBackendIsAnInputError` for both backends: wrap the cases in `for _, backend := range []string{"claude_p", "opencode_run"}`, the error is `&d1.StateTooLongError{Backend: backend}`, the message ends in `the decision backend ` + backend + ` takes`, and the subtest name is `tool + "/" + backend`.

Run `go test ./internal/backend/d1 ./internal/delegate`. Expected: it does not compile (`undefined: BackendOpencode`).

**Step 2.** `d1.go`:

```go
// StateTooLongError is returned when a child (claude_p or opencode_run) is asked about a state longer
// than MaxStateRunes. Nothing was asked, so it counts as no request and opens no cooldown.
type StateTooLongError struct{ Backend string }

func (e *StateTooLongError) Error() string {
	return fmt.Sprintf("decision model (%s): the text is longer than %d characters", e.Backend, MaxStateRunes)
}

// Decision backends (decide.backend).
const (
	BackendTypesafe = "typesafe"
	BackendClaudeP  = "claude_p"
	BackendOpencode = "opencode_run"
)

// Child answers a prompt without tools in the shape of a JSON schema; *claudep.Runner and
// *opencoderun.Runner implement it.
type Child interface {
	Structured(ctx context.Context, system, user string, schema []byte) (json.RawMessage, error)
}
```

`ErrStateTooLong` goes. Fields of `Client` (the import of `claudep` becomes one of `child`):

```go
// Backend is decide.backend: "" or BackendTypesafe asks the endpoint, BackendClaudeP and
// BackendOpencode send every decision to a child.
Backend string
// Fallback (decide.fallback is claude_p or opencode_run) answers an HTTP 4xx/5xx of the endpoint
// through the child. It is not used for a state over MaxStateRunes.
Fallback bool
// Claude runs the decision children: that of Backend, or that of the fallback of the endpoint.
Claude Child
// ChildModel is the model of the children, the model that answers name.
ChildModel string
// ChildBackend says what Claude is: BackendClaudeP (also when empty) or BackendOpencode.
ChildBackend string
// ChildCheck clears everything an opencode child gets. Without it no opencode child starts. It is
// not used for claude_p. Like the error of Check its error ends the decision and opens no cooldown.
ChildCheck func(ctx context.Context, text string) error
```

Helpers:

```go
// byChild reports whether every decision goes to a child.
func (c *Client) byChild() bool { return c.Backend == BackendClaudeP || c.Backend == BackendOpencode }

// childName is the backend value of the child, for texts.
func (c *Client) childName() string {
	if c.Backend == BackendOpencode || (c.Backend != BackendClaudeP && c.ChildBackend == BackendOpencode) {
		return BackendOpencode
	}

	return BackendClaudeP
}

// clearFirst runs the check of whoever is asked first.
func (c *Client) clearFirst(ctx context.Context, body wireRequest) error {
	switch {
	case c.byChild():
		return c.clearChild(ctx, childText(body))
	case c.Check != nil:
		return c.clearText(ctx, c.Check, payload(body))
	}

	return nil
}

// childText is every caller-controlled string a child gets: its stdin holds the questions as JSON,
// whose escapes could hide a secret, so the raw strings are checked, and the ids with them.
func childText(body wireRequest) string {
	text := payload(body)
	for _, id := range slices.Sorted(maps.Keys(body.Questions)) {
		text += id + "\n"
	}

	return text
}

// clearChild runs ChildCheck before an opencode child starts.
func (c *Client) clearChild(ctx context.Context, text string) error {
	if c.childName() != BackendOpencode {
		return nil
	}

	if c.ChildCheck == nil {
		return errors.New("decision model (" + BackendOpencode + "): no secret scan is set")
	}

	return c.clearText(ctx, c.ChildCheck, text)
}
```

In `answer`: the first check is `if tooLong && c.byChild() { return nil, "", &StateTooLongError{Backend: c.Backend} }`; `stepIn := c.Fallback && !c.byChild() && !tooLong`; the block with `c.Check` becomes `if err := c.clearFirst(ctx, body); err != nil { return nil, "", err }`; `c.Backend == BackendClaudeP` in front of `c.ask` becomes `c.byChild()` and the returned backend is `c.Backend`; `claudep.ErrSlotWait` becomes `child.ErrSlotWait` (also in `fallback`). The deadline of the child stays `time.Now().Add(c.Timeout)`, which is now after the scan. Rename `viaClaude` to `viaChild`. Update the comment of `answer`: a child, and the scan of an opencode child.

In `fallback`, behind the look at the cooldown:

```go
	began := time.Now()
	if err := c.clearChild(ctx, childText(body)); err != nil {
		// A block says nothing about the child: no failure, no cooldown.
		return nil, asked, err
	}

	// The scan takes no time from the child.
	resp, err = c.ask(ctx, body, deadline.Add(time.Since(began)))
```

`clearText(ctx, check, text)` takes the check as its second parameter and calls it in place of `c.Check`. `Clear` becomes:

```go
// Clear runs the checks on a text that the caller cuts before it asks. What is cut away must not hide
// a secret that reaches across the cut, so the caller has the whole text checked first: for the
// endpoint when requests to it are checked, then for an opencode child that answers or may step in.
// With claude_p as backend it does nothing.
func (c *Client) Clear(ctx context.Context, text string) error {
	c.init()

	if !c.byChild() && c.Check != nil {
		if err := c.clearText(ctx, c.Check, text); err != nil {
			return err
		}
	}

	if c.byChild() || c.Fallback {
		return c.clearChild(ctx, text)
	}

	return nil
}
```

`claude.go`: the texts use `name := c.childName()`:

```go
	name := c.childName()

	if c.Claude == nil {
		runner := "claude"
		if name == BackendOpencode {
			runner = "opencode"
		}

		return nil, fmt.Errorf("decision model (%s): no %s runner configured", name, runner)
	}
```

the other two become `fmt.Errorf("decision model (%s): %w", name, err)`, the calls are `answerSchema(name, body.Questions)` and `checkAnswers(name, body.Questions, raw)`, the model is `c.ChildModel`.

`shape.go`: `answerSchema(backend string, qs …)`, `questionSchema(backend, id string, q wireQuestion)`, `checkAnswers(backend string, qs …, raw …)`; every `(claude_p)` in a format becomes `(%s)` with `backend`; `errors.New("decision model (claude_p): the answer holds no answers object")` becomes `fmt.Errorf("decision model (%s): the answer holds no answers object", backend)`. `ask.go`: `wireQuestions(backend string, qs …)`, called with `c.childName()`. Comments that name claude_p as the only child name both.

`delegate.go`:

```go
var long *d1.StateTooLongError
if errors.As(err, &long) {
	return Invalid("%s is longer than %d characters, the most the decision backend %s takes", field, d1.MaxStateRunes, long.Backend)
}
```

`daemon/server.go`: the client gets `ChildModel: cfg.String("decide.claude_p.model"), ChildBackend: d1.BackendClaudeP`. opencode is wired in task 13.

**Step 3.** Run `go test -count=1 ./internal/backend/d1 ./internal/delegate ./internal/daemon ./internal/gates ./internal/loop ./internal/plan`, `go vet ./...`, `golangci-lint run`. Expected: pass. Commit: `feat: opencode as decision child, with the secret scan in front of it`.

### Task 9: Concept lenses by mode, and the name of the judge

Files: change `internal/lens/lens.go`, `internal/lens/concept.go`, `internal/lens/filter.go`, `internal/lens/concept_test.go`, `internal/lens/filter_test.go`, `internal/lens/ended_test.go`, `internal/daemon/explore.go`, `internal/daemon/server.go`.

Consumes: `child.Finding`, `config.DecideExternal`. Produces: `lens.Env.Concepts`, `lens.Params.ConceptMode`, `lens.Params.JudgeName`.

**Step 1.** Tests. `conceptEnv` builds `Concepts: map[string]Concept{"claude_p": c}` and `ConceptMode: "claude_p"` in the params. Replace `TestConceptOffWithoutRunner` and add:

```go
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
```

`ended_test.go`: `&Env{Concepts: map[string]Concept{"claude_p": &fakeConcept{…}}}`, and before the two runs set `p.ConceptMode = "claude_p"` (behind `p.Timeout = …`).

`filter_test.go`: the two tests set `p.JudgeName = "a remote decide.url"` together with `RemoteJudge`; add:

```go
func TestTheGapNamesTheRecipient(t *testing.T) {
	e, p := judged(&fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "conf/a.go", Line: 1}}, Total: 1}}, &fakeJudge{})
	p.Classes, p.RemoteJudge, p.JudgeName = dataclass.Rules{C2: []string{"conf"}}, true, "opencode"

	if got, _ := e.Run(context.Background(), p, api.Lens{ID: "l", Kind: api.KindText, Query: "x"}); !hasGap(got.Gaps, "1 hits not filtered: C2 files are not sent to opencode") {
		t.Errorf("gaps = %q", got.Gaps)
	}
}
```

Run `go test ./internal/lens`. Expected: `unknown field Concepts`.

**Step 2.** `lens.go`: in `Env` replace `Concept Concept` by

```go
// Concepts answer concept lenses, by the value of explore.concept.mode. A mode without an entry is off.
Concepts map[string]Concept
```

in `Params` add

```go
// ConceptMode is the effective explore.concept.mode of the call.
ConceptMode string
// JudgeName names the recipient in the gap of the hits that RemoteJudge holds back.
JudgeName string
```

and change the comment of `RemoteJudge`: Judge, or what steps in for it, is not on this machine and not Claude.

`concept.go`: `type Finding = child.Finding`; the constant becomes `conceptOpencode = "opencode_run"`; in `runConcept`:

```go
	concept := e.Concepts[p.ConceptMode]

	switch {
	case p.Depth > 0:
		res.Gaps = append(res.Gaps, "concept lenses cannot be nested: this call comes from an agent started by explore")

		return res
	case concept == nil:
		res.Gaps = append(res.Gaps, `concept lenses are off: set explore.concept.mode = "claude_p" or "opencode_run"`)

		return res
	}

	deny := p.Classes.C3
	if p.ConceptMode == conceptOpencode {
		// opencode can send what it reads to any provider.
		deny = p.Classes.Restricted(dataclass.C2)
	}

	found, err := concept.Ask(ctx, p.Root, p.Task, l.Query, deny)
```

`backendClaudeP` in `Backends` and `Via` becomes `p.ConceptMode`. Update the comment of `Concept`.

`filter.go`: `fmt.Sprintf("%d hits not filtered: C2 files are not sent to %s", held, p.JudgeName)`; its comment says "a judge that is not on this machine".

`daemon/explore.go`: in the params `RemoteJudge: cfg.DecideExternal()`, `JudgeName: judgeName(cfg)`, `ConceptMode: effString(eff, "explore.concept.mode")`; remove the copy of `env` (`env := state.lenses` stays). Add:

```go
// judgeName names who gets the hits of the relevance filter when they leave for a recipient other
// than this machine and Claude.
func judgeName(cfg *config.Config) string {
	if cfg.DecideRemote() {
		return "a remote decide.url"
	}

	return "opencode"
}
```

`daemon/server.go`: `Concepts: map[string]lens.Concept{"claude_p": concept}`.

**Step 3.** Run `go test ./internal/lens ./internal/daemon`, `golangci-lint run`. Expected: pass. Commit: `feat: concept lenses by mode, C2 patterns denied for opencode`.

### Task 10: Plan mode `opencode_run`

Files: change `internal/plan/plan.go`, `internal/plan/plan_test.go`.

Consumes: nothing. Produces: `plan.ModeOpencode`, `plan.Planner.Opencode`.

**Step 1.** Add to `plan_test.go`:

```go
func TestTheOpencodePlannerGetsOnlyThePathOfAConfidentialFile(t *testing.T) {
	root, git, rules := classifiedRepo(t)
	claude, opencode := &fakeClaude{}, &fakeClaude{answer: `{"lenses":[{"kind":"outline","target":"conf/c.go"}]}`}

	got, err := (&Planner{Git: git, Claude: claude, Opencode: opencode}).Plan(context.Background(), ModeOpencode, root, "t", 3, rules)
	if err != nil || len(got) != 1 || got[0].At.Path != "conf/c.go" || claude.user != "" {
		t.Errorf("lenses = %+v, %v; claude got %q", got, err, claude.user)
	}

	if !strings.Contains(opencode.user, "conf/c.go\n") || strings.Contains(opencode.user, "plums") || strings.Contains(opencode.user, "Plum") || strings.Contains(opencode.user, "keys") ||
		!strings.Contains(opencode.user, "a.go | Package a runs jobs. | Run") {
		t.Errorf("prompt = %s", opencode.user)
	}
}
```

Run `go test ./internal/plan`. Expected: `unknown field Opencode`.

**Step 2.** In `plan.go` add `ModeOpencode = "opencode_run"`; in `Planner` the field

```go
Claude Claude
// Opencode plans in ModeOpencode. It gets only the path of a C2 file.
Opencode Claude
```

`Plan` calls `p.ask(ctx, p.Claude, false, files, task, limit)` for `ModeClaudeP` and `p.ask(ctx, p.Opencode, true, files, task, limit)` for `ModeOpencode`. Rename the method `claude` to `ask(ctx context.Context, model Claude, external bool, files []File, task string, limit int)`; the rows are `f.row(external)` and the call is `model.Structured(…)`. The package comment says "one asks a claude or opencode child for searches", the comment of `Claude` names both runners, and the comment of `DecideRemote` says: true when the endpoint, or what answers for it, is not on this machine and not Claude.

**Step 3.** Run `go test ./internal/plan ./internal/daemon`, `golangci-lint run`. Expected: pass. Commit: `feat: plan mode opencode_run`.

### Task 11: opencode in the generative loop

Files: change `internal/loop/loop.go`, `internal/daemon/loop.go`, `internal/daemon/advise.go`, `internal/daemon/server.go`, `internal/api/delegate.go`; create `internal/loop/opencode_test.go`.

Consumes: `egress.BackendOpencode`, `egress.Gate.Policy.opencode_run`, `loop.fallback`. Produces: `loop.Child`, `loop.Loop.Opencode`, `loop.Loop.Fallback`.

**Step 1.** Write `internal/loop/opencode_test.go`:

```go
package loop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"MOD/internal/api"
	"MOD/internal/egress"
)

type fakeOpencode struct {
	err   error
	calls int
	input string
	deny  []string
}

func (f *fakeOpencode) Generate(_ context.Context, _, input string, deny []string) (string, error) {
	f.calls++
	f.input, f.deny = input, deny

	return "an opencode answer", f.err
}

func opencodeFixture(t *testing.T, daemonBackend string) (*fixture, *fakeOpencode) {
	t.Helper()

	f, o := newFixture(t, answered, daemonBackend), &fakeOpencode{}
	f.l.Opencode = o

	return f, o
}

func TestLoopRunOpencode(t *testing.T) {
	f, o := opencodeFixture(t, egress.BackendOpencode)

	res, err := f.l.Run(context.Background(), f.classified(egress.BackendOpencode, []string{"docs"}, []string{"secrets"}), summarizeReq)
	if err != nil {
		t.Fatal(err)
	}

	sameOutput(t, res, api.LoopOutput{Backend: "opencode_run", Source: "daemon", Text: "an opencode answer"})

	if o.calls != 1 || o.input != claudePromptOfSummarize || !slices.Equal(o.deny, []string{"docs", "secrets"}) {
		t.Errorf("opencode = %+v", o)
	}

	f.untouched(t)
}

func TestLoopRunOpencodeRefusesANamedConfidentialFile(t *testing.T) {
	want := api.LoopOutput{Backend: "opencode_run", Source: "daemon", Route: RouteClaude, Reason: "a.go is C2 (data_classes.c2 pattern *.go)", Check: "class"}

	f, o := opencodeFixture(t, egress.BackendOpencode)

	res, err := f.l.Run(context.Background(), f.classified(egress.BackendOpencode, []string{"*.go"}, nil), summarizeReq)
	if err != nil || o.calls != 0 {
		t.Fatalf("err = %v, %d children", err, o.calls)
	}

	sameOutput(t, res, want)
	f.untouched(t)

	// As the fallback of external the egress gate refuses the file before.
	f, o = opencodeFixture(t, egress.BackendExternal)
	f.l.Fallback = egress.BackendOpencode

	res, err = f.l.Run(context.Background(), f.classified(egress.BackendExternal, []string{"*.go"}, nil), summarizeReq)
	if err != nil || res.Check != "class" || o.calls != 0 || f.claudeRan(t) {
		t.Errorf("external: %+v, %v, %d children", res, err, o.calls)
	}

	// A file that changes its class meanwhile is refused at the child too.
	if out := f.l.runChild(context.Background(), f.classified(egress.BackendExternal, []string{"*.go"}, nil), summarizeReq, egress.BackendOpencode, &api.LoopOutput{Fallback: "llm_failed"}); out.Check != "class" || out.Fallback != "llm_failed" || o.calls != 0 {
		t.Errorf("fallback: %+v, %d children", out, o.calls)
	}
}

func TestLoopRunOpencodeFailures(t *testing.T) {
	for name, c := range map[string]struct {
		err           error
		reason, check string
		logged        string
	}{
		"failed":  {errors.New("opencode: provider.x: private text"), "failed", "", "loop: opencode_run failed (failed)"},
		"timeout": {context.DeadlineExceeded, "timeout", "", "loop: opencode_run failed (timeout)"},
		"blocked": {fmt.Errorf("x: %w", &egress.Blocked{Check: "secrets", Reason: "the payload holds a secret"}), "the payload holds a secret", "secrets", "loop: opencode_run blocked (secrets)"},
	} {
		var buf bytes.Buffer

		log.SetOutput(&buf)
		t.Cleanup(func() { log.SetOutput(os.Stderr) })

		f, o := opencodeFixture(t, egress.BackendOpencode)
		o.err = c.err

		res, err := f.l.Run(context.Background(), f.eff(egress.BackendOpencode), summarizeReq)
		if err != nil {
			t.Fatal(err)
		}

		sameOutput(t, res, api.LoopOutput{Backend: "opencode_run", Source: "daemon", Route: RouteClaude, Reason: c.reason, Check: c.check})
		f.untouched(t)

		if got := buf.String(); !strings.Contains(got, c.logged) || strings.Contains(got, "private text") || strings.Contains(got, "holds a secret") {
			t.Errorf("%s: log = %q", name, got)
		}
	}
}

func TestLoopRunOpencodeIsTheFallbackOfExternal(t *testing.T) {
	f, o := opencodeFixture(t, egress.BackendExternal)
	f.l.Fallback = egress.BackendOpencode
	f.llm.set(func(m *llmMock) { m.status = http.StatusInternalServerError })

	eff := f.classified(egress.BackendExternal, []string{"docs"}, []string{"secrets"})

	res, err := f.l.Run(context.Background(), eff, summarizeReq)
	if err != nil {
		t.Fatal(err)
	}

	sameOutput(t, res, api.LoopOutput{Backend: "opencode_run", Source: "daemon", Text: "an opencode answer", Fallback: "llm_failed", Bytes: 19})

	if o.calls != 1 || !slices.Equal(o.deny, []string{"docs", "secrets"}) || f.claudeRan(t) {
		t.Errorf("opencode = %+v, claude ran: %v", o, f.claudeRan(t))
	}

	res, err = f.l.Run(context.Background(), eff, taskReq)
	if err != nil || res.Backend != "external" || res.Reason != "subagent" || o.calls != 1 {
		t.Errorf("subagent: %+v, %v, %d children", res, err, o.calls)
	}
}

func TestLoopRunSubagentOpencodeStartsNoChild(t *testing.T) {
	f, o := opencodeFixture(t, egress.BackendOpencode)

	res, err := f.l.Run(context.Background(), f.classified(egress.BackendOpencode, []string{"*.go"}, nil), taskReq)
	if err != nil || o.calls != 0 {
		t.Fatalf("err = %v, %d children", err, o.calls)
	}

	sameOutput(t, res, api.LoopOutput{Backend: "opencode_run", Source: "daemon", Route: RouteClaude, Reason: "subagent"})
}

func TestLoopRunOpencodeHasThePayloadLimit(t *testing.T) {
	f, o := opencodeFixture(t, egress.BackendOpencode)

	if _, err := f.l.Run(context.Background(), f.eff(egress.BackendOpencode), Request{Prompt: strings.Repeat("p", payloadLimit+1)}); !errors.Is(err, ErrInvalidRequest) || o.calls != 0 {
		t.Errorf("err = %v, %d children", err, o.calls)
	}
}
```

Run `go test ./internal/loop`. Expected: `f.l.Opencode undefined`.

**Step 2.** `loop.go` (the import of `claudep` goes):

```go
// Child runs one generative prompt with read-only tools in root; *claudep.Runner and
// *opencoderun.Runner implement it. deny are patterns relative to root that it must not read.
type Child interface {
	Generate(ctx context.Context, root, input string, deny []string) (string, error)
}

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
```

`Run` ends in `return l.runChild(ctx, eff, req, d.Backend, &api.LoopOutput{Source: d.Source}), nil` for every backend but external. `runClaude` is renamed:

```go
// runChild runs one child of backend (claude_p or opencode_run) and fills out with its answer, or with
// the route to claude. opencode can send what it reads to any provider: it gets no named C2 file and
// must not read one. With req.Subagent no child starts: the call routes to claude with the reason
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
```

In `fallback`:

```go
backend := l.Fallback
if backend == "" {
	backend = egress.BackendClaudeP
}
```

at its start; the log text is `"loop: external: no time left for the %s fallback (%s)", backend, out.Reason`, and it ends in `l.runChild(ctx, eff, req, backend, out)`. Update the package comment and the comments that name claude_p as the only child (`Request.Subagent`, `reasonSubagent`, `external`, `fallback`): "a child of claude_p or opencode_run", "the child of loop.fallback". Do the same in the comment of `api.LoopOutput`: `Backend` is claude_p, opencode_run or external, or route.

`daemon/loop.go`: `newLoop(cfg *config.Config, claude, opencode loop.Child, judge …)`, which sets `Claude: claude, Opencode: opencode, Fallback: cfg.String("loop.fallback")`; the import of `claudep` goes. `daemon/advise.go` calls `newLoop(cfg, nil, nil, judge, …)`, `daemon/server.go` `newLoop(cfg, concept, nil, judge, …)`; the second runner comes in task 13. Update the comment of `newLoop`.

**Step 3.** Run `go test ./internal/loop ./internal/daemon ./internal/advise ./internal/api`, `golangci-lint run`. Expected: pass. Commit: `feat: opencode_run in the generative loop`.

### Task 12: opencode as reviewer of `advise`

Files: change `internal/advise/advise.go`, `internal/advise/prompt.go`, `internal/advise/advise_test.go`, `internal/daemon/advise.go`; create `internal/advise/opencode_test.go`.

Consumes: `child.Consult`, `child.Reply`, `advise.fallback`. Produces: `advise.Advisor.Reviewer`, `advise.Advisor.ReviewerBackend`, `advise.Advisor.Fallback`, `advise.Advisor.Check`.

**Step 1.** In `advise_test.go` the helper `advisor` sets `Reviewer: r` in place of `Claude: r`. Write `opencode_test.go`:

```go
package advise

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"MOD/internal/api"
	"MOD/internal/backend/child"
	"MOD/internal/egress"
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
```

Run `go test ./internal/advise`. Expected: `unknown field Reviewer`.

**Step 2.** `advise.go` imports `child` in place of `claudep`, and `egress`.

- Constant `backendOpencode = "opencode_run"`. The interface uses `child.Consult` and `child.Reply`.
- Fields of `Advisor`:

```go
// Reviewer answers a brief or forks the session. ReviewerBackend says what it is: claude_p (also
// when empty) or opencode_run. It also steps in for a failed external model.
Reviewer        Reviewer
ReviewerBackend string
// Fallback is advise.fallback.
Fallback string
// Check scans the uncut diff before an opencode reviewer gets the cut one; nil for claude_p.
Check func(ctx context.Context, text string) error
```

- `func (a *Advisor) opencode() bool { return a.ReviewerBackend == backendOpencode }` and `reviewerBackend()`, which returns `backendOpencode` or `backendClaudeP`; `answered` and `failed` use it in place of `backendClaudeP`.
- `admit`, before `reviewer(…)`:

```go
if a.opencode() {
	// Models of other providers have no order either.
	return a.Model, nil, ""
}
```

- `consult`: the check `model == ""` after the external model gets `&& !a.opencode()`. The branch for `full`:

```go
} else if a.Mode == api.LevelFull && a.opencode() {
	notes = append(notes, "level brief: opencode cannot fork a session")
} else if a.Mode == api.LevelFull {
```

The body of the last branch is the one of today; write the chain as a `switch` if gocritic asks for it.

- `external`: the note is `"answered by "+name+": the external model failed ("+out.Fallback+")"` with `name` `opencode` when `a.Fallback == backendOpencode`, else `Claude`.
- `brief`:

```go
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
```

- `changes` returns `(text, uncut string, notes []string)`; `uncut` is the diff when it was cut, else `""`. `external` ignores it.
- `failed` starts with:

```go
	res := &Result{Out: api.AdviseOutput{Level: level, Backend: a.reviewerBackend(), Model: model}}

	var blocked *egress.Blocked
	if errors.As(err, &blocked) {
		log.Printf("advise: %s: blocked (%s)", level, blocked.Check)

		res.Out.Notes = append(res.Out.Notes, "blocked by the egress check "+blocked.Check+": "+blocked.Reason)

		return unavailable(res, api.AdviseEgress)
	}
```

In `brief` the notes of `changes` go in front of these, as today.

`prompt.go`: constant `sourceOpencode = "brief, opencode"` and its entry in `sources`: the text of `api.LevelBrief` with `(Read, Glob)` in place of `(Read, Grep, Glob)`.

`daemon/advise.go`: `Claude:` becomes `Reviewer:`, add `ReviewerBackend: "claude_p"` and `Fallback: cfg.String("advise.fallback")`.

**Step 3.** Run `go test ./internal/advise ./internal/daemon`, `golangci-lint run`. Expected: pass. Commit: `feat: opencode as reviewer of advise`.

### Task 13: The daemon builds the opencode runners

Files: change `internal/daemon/server.go`, `internal/daemon/advise.go`, `internal/daemon/server_test.go`; create `internal/daemon/opencode.go`, `internal/daemon/opencode_test.go`.

Consumes: `opencoderun.Runner`, `config.DecideExternal`, `d1.BackendOpencode`, `d1.Client.ChildModel`, `d1.Client.ChildBackend`, `d1.Client.ChildCheck`, `lens.Env.Concepts`, `lens.Params.ConceptMode`, `lens.Params.JudgeName`, `plan.Planner.Opencode`, `plan.ModeOpencode`, `loop.Loop.Opencode`, `loop.Loop.Fallback`, `advise.Advisor.Reviewer`, `advise.Advisor.ReviewerBackend`, `advise.Advisor.Fallback`, `advise.Advisor.Check`, `egress.BackendOpencode`, and the schema keys `decide.opencode_run.model`, `loop.opencode_run.model`, `loop.opencode_run.max_budget_usd`, `loop.opencode_run.max_children`, `advise.opencode_run.model`, `advise.opencode_run.max_turns`, `advise.opencode_run.max_budget_usd`, `opencode_run.config_dir`, `explore.bin.opencode`. Produces: `daemon.newOpencode`.

**Step 1.** In `server_test.go` `withoutRealBinaries` also covers `opencode` (list and comment). Write `opencode_test.go`:

```go
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"MOD/internal/api"
	"MOD/internal/gittest"
)

// scriptedOpencode is a stand-in for opencode that logs its inline configuration and its stdin and
// answers with one text.
func scriptedOpencode(t *testing.T, answer string) (bin, logf string) {
	t.Helper()

	dir := t.TempDir()
	bin, logf = filepath.Join(dir, "opencode"), filepath.Join(dir, "log")

	text, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}

	writeFile(t, filepath.Join(dir, "events"), `{"type":"step_start","part":{}}`+"\n"+`{"type":"text","part":{"text":`+string(text)+`}}`+"\n"+`{"type":"step_finish","part":{"cost":0.1}}`+"\n")
	writeExec(t, bin, "#!/bin/sh\n{ printf '%s\\n' \"$*\" \"$OPENCODE_CONFIG_CONTENT\"; cat; echo; } >>"+shQuote(logf)+"\ncat "+shQuote(filepath.Join(dir, "events"))+"\n")

	return bin, logf
}

// opencodeTOML is a configuration with the models and the binary, and with head in front.
func opencodeTOML(bin, head string) string {
	return head + fmt.Sprintf("\n[decide.opencode_run]\nmodel = \"acme/decide\"\n[loop.opencode_run]\nmodel = \"acme/loop\"\n[advise.opencode_run]\nmodel = \"acme/advise\"\nmax_turns = 9\n[explore.bin]\nopencode = %q\ngo = \"/nonexistent/go\"\n", bin)
}

func logged(t *testing.T, path string) string {
	t.Helper()

	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return ""
	}

	if err != nil {
		t.Fatal(err)
	}

	return string(raw)
}

// denies fails unless the permissions of the child deny the C2 patterns of the tests and the default C3 ones.
func denies(t *testing.T, log string) {
	t.Helper()

	for _, resource := range []string{"conf", "conf/**", "**/.env*", ".env*"} {
		if !strings.Contains(log, `{"action":"read","resource":"`+resource+`","effect":"deny"}`) {
			t.Errorf("the child may read %s: %s", resource, log)
		}
	}
}

// confidential adds conf/c.go and marks conf as C2.
func confidential(t *testing.T, repo string) {
	t.Helper()
	put(t, repo, "conf/c.go", "// Package conf hides plums near a needle.\npackage conf\n\nfunc Plum() {}\n")
	put(t, repo, ".aidevassist.toml", "[data_classes]\nc2 = [\"conf\"]\n")
	gittest.Run(t, repo, "commit", "-q", "-m", "conf")
}

func TestOpencodeAnswersAConceptLens(t *testing.T) {
	bin, logf := scriptedOpencode(t, `{"findings":[{"path":"keep.txt","line":1}]}`)
	in := start(t, opencodeTOML(bin, "[explore.concept]\nmode = \"opencode_run\"\n"))
	repo := d1Repo(t)
	confidential(t, repo)

	l := exploreOK(t, in, request(repo, "", conceptLens())).Lenses[0]
	if l.Status != api.LensResolved || len(l.Evidence) != 1 || l.Evidence[0].Via != "opencode_run" {
		t.Errorf("lens = %+v", l)
	}

	log := logged(t, logf)
	denies(t, log)

	if !strings.Contains(log, "-m acme/loop\n") {
		t.Errorf("log = %s", log)
	}

	if lines := decisionLines(t, in.auditPath()); len(lines) != 1 || lines[0]["model"] != "acme/loop" || lines[0]["tool"] != "explore" || lines[0]["verdict"] != "allowed" {
		t.Errorf("audit = %v", lines)
	}
}

func TestOpencodePlans(t *testing.T) {
	bin, logf := scriptedOpencode(t, `{"lenses":[{"kind":"outline","target":"keep.go"}]}`)
	in := startScanned(t, opencodeTOML(bin, "[explore.plan]\nmode = \"opencode_run\"\n"), (&fakeScanner{}).build)
	repo := planRepo(t)
	confidential(t, repo)

	if out := exploreOK(t, in, taskOnly(repo)); out.Plan == nil || out.Plan.Mode != "opencode_run" || len(out.Plan.Lenses) != 1 {
		t.Fatalf("plan = %+v", out.Plan)
	}

	if log := logged(t, logf); !strings.Contains(log, "conf/c.go\n") || strings.Contains(log, "plums") || strings.Contains(log, "Plum") || strings.Contains(log, `"allow"`) {
		t.Errorf("log = %s", log)
	}

	leak := taskOnly(repo)
	leak.Input.Task = "use " + testSecret

	code, e := in.failed(t, "/v1/explore", leak)
	if want := "planning the lenses (opencode_run) failed: egress blocked by secrets: the payload holds a secret; name lenses yourself or try again"; code != http.StatusBadGateway || e.Message != want {
		t.Errorf("%d %q, want %q", code, e.Message, want)
	}
}

func TestOpencodeRunsTheGenerativeTools(t *testing.T) {
	bin, logf := scriptedOpencode(t, "an opencode answer")
	in := startScanned(t, opencodeTOML(bin, "[loop]\nbackend = \"opencode_run\"\n"), (&fakeScanner{}).build)
	repo := repoWithCommit(t)
	confidential(t, repo)

	summarize := func(text string, files ...string) api.LoopOutput {
		var out api.LoopOutput
		if code := in.post(t, "/v1/delegate/summarize", loopBody(repo, text, files...), &out); code != http.StatusOK {
			t.Fatalf("status %d", code)
		}

		return out
	}

	if out := summarize("use "+testSecret, "a.ts"); out.Route != "claude" || out.Check != "secrets" || out.Backend != "opencode_run" || logged(t, logf) != "" {
		t.Errorf("secret: %+v", out)
	}

	if out := summarize("x", "conf/c.go"); out.Route != "claude" || out.Check != "class" || logged(t, logf) != "" {
		t.Errorf("C2 file: %+v", out)
	}

	if out := summarize("x", "a.ts"); out.Backend != "opencode_run" || out.Source != "daemon" || out.Path == "" {
		t.Errorf("answer: %+v", out)
	}

	denies(t, logged(t, logf))
}

// decideTOML selects opencode as the backend or as the fallback of a loopback endpoint.
func decideTOML(bin, url, role string) string {
	if role == "backend" {
		return opencodeTOML(bin, "[decide]\nbackend = \"opencode_run\"\ntimeout_ms = 30000\n")
	}

	return opencodeTOML(bin, fmt.Sprintf("[decide]\nurl = %q\nfallback = \"opencode_run\"\ntimeout_ms = 30000\n", url))
}

func TestOpencodeDecides(t *testing.T) {
	bin, logf := scriptedOpencode(t, `{"answers":{"q0":{"type":"noul","noul":0.95}}}`)

	in := startScanned(t, decideTOML(bin, "", "backend"), (&fakeScanner{}).build)
	repo := repoWithCommit(t)

	code, e := in.failed(t, "/v1/delegate/gate", delegateReq(repo, gateWith("use "+testSecret)))
	if code != http.StatusBadGateway || e.Message != "gate: egress blocked by secrets: the payload holds a secret" || logged(t, logf) != "" {
		t.Errorf("secret: %d %+v", code, e)
	}

	var out api.GateOutput
	if code := in.post(t, "/v1/delegate/gate", delegateReq(repo, sampleGate), &out); code != http.StatusOK || out.Model != "acme/decide" || out.Verdict != api.VerdictAccept {
		t.Errorf("gate right after the block: %d %+v", code, out)
	}

	if log := logged(t, logf); strings.Contains(log, `"allow"`) || !strings.Contains(log, `"steps":1`) {
		t.Errorf("log = %s", log)
	}

	lines := decisionLines(t, in.auditPath())
	if len(lines) != 2 || lines[0]["verdict"] != "blocked" || lines[1]["verdict"] != "allowed" || lines[1]["model"] != "acme/decide" {
		t.Errorf("audit = %v", lines)
	}
}

// C2 stays here when opencode answers, and also when it may only step in for a local endpoint.
func TestOpencodeDecisionsHoldConfidentialHitsBack(t *testing.T) {
	url, _ := fakeD1(t)
	bin, _ := scriptedOpencode(t, `{"answers":{"q0":{"type":"noul","noul":0.95}}}`)

	for _, role := range []string{"backend", "fallback"} {
		in := start(t, decideTOML(bin, url, role))
		repo := repoWithCommit(t)
		put(t, repo, "keep.txt", "needle\n")
		confidential(t, repo)

		l := exploreOK(t, in, request(repo, "", textLensOf("n", "needle"))).Lenses[0]
		if !l.Filtered || len(l.Evidence) != 2 || !strings.Contains(strings.Join(l.Gaps, "|"), "1 hits not filtered: C2 files are not sent to opencode") {
			t.Errorf("%s: lens = %+v", role, l)
		}

		if d := in.configValue(t, "decide."+role); d != "opencode_run" {
			t.Errorf("decide.%s = %v", role, d)
		}
	}
}

func TestOpencodeAdvises(t *testing.T) {
	bin, logf := scriptedOpencode(t, `{"verdict":"adjust","advice":"look at a.ts"}`)
	in := start(t, opencodeTOML(bin, "[advise]\nmode = \"brief\"\nbackend = \"opencode_run\"\n"))
	repo := repoWithCommit(t)
	confidential(t, repo)
	writeFile(t, filepath.Join(repo, "conf", "c.go"), "package conf // changed plums\n")
	writeFile(t, filepath.Join(repo, "a.ts"), "export const a = 2;\n")

	scope := api.Scope{ProjectDir: repo}

	out, _ := consult(t, in, scope, api.AdviseInput{Stage: "plan", Question: "q", Files: []string{"conf/c.go"}})
	if out.Status != api.AdviseUnavailable || out.Reason != api.AdviseEgress || logged(t, logf) != "" {
		t.Errorf("C2 file: %+v", out)
	}

	out, _ = consult(t, in, scope, api.AdviseInput{Stage: "verify", Question: "q", Diff: true, CallerModel: "claude-fable-5-2"})
	if out.Status != api.AdviseOK || out.Backend != "opencode_run" || out.Model != "acme/advise" || out.Advice != "look at a.ts" {
		t.Errorf("out = %+v", out)
	}

	log := logged(t, logf)
	denies(t, log)

	if !strings.Contains(log, `"steps":9`) || !strings.Contains(log, "const a = 2") || strings.Contains(log, "plums") || strings.Contains(log, "conf/c.go") {
		t.Errorf("log = %s", log)
	}
}

func TestOpencodeChildrenHaveSlotsOfTheirOwn(t *testing.T) {
	bin, _ := scriptedOpencode(t, "an opencode answer")
	e := newLoopEnv(t, true)
	writeFile(t, e.d.opts.ConfigPath, strings.Replace(opencodeTOML(bin, "[loop]\nbackend = \"opencode_run\"\n"), "[explore.bin]\n", "[explore.bin]\nclaude = \"/nonexistent/claude\"\n", 1))
	e.d.reload()

	if err := os.Remove(filepath.Join(e.repo, ".aidevassist.toml")); err != nil {
		t.Fatal(err)
	}

	// The fixture gives claude one slot.
	release, err := e.d.children.Acquire(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	code, raw := e.post(t, "/v1/delegate/summarize", loopBody(e.repo, "x", "a.ts"))
	if out := decodeOut(t, raw); code != http.StatusOK || out.Backend != "opencode_run" || out.Path == "" {
		t.Errorf("%d %s", code, raw)
	}
}

// failingExternal is an environment whose [llm] endpoint fails, with opencode and its models in the
// configuration and extra behind it.
func failingExternal(t *testing.T, bin, extra string) *loopEnv {
	t.Helper()

	e := newLoopEnv(t, true)
	e.llmFail.Store(true)

	raw, err := os.ReadFile(e.d.opts.ConfigPath)
	if err != nil {
		t.Fatal(err)
	}

	writeFile(t, e.d.opts.ConfigPath, strings.Replace(string(raw), "[explore.bin]\n", fmt.Sprintf("[explore.bin]\nopencode = %q\n", bin), 1)+
		"\n[loop.opencode_run]\nmodel = \"acme/loop\"\n[advise.opencode_run]\nmodel = \"acme/advise\"\n"+extra)
	e.d.reload()

	return e
}

func TestOpencodeStepsInForAFailedLoopCall(t *testing.T) {
	bin, logf := scriptedOpencode(t, "an opencode answer")
	e := failingExternal(t, bin, "[loop]\nbackend = \"external\"\nfallback = \"opencode_run\"\n")

	code, raw := e.post(t, "/v1/delegate/summarize", loopBody(e.repo, "x", "a.ts"))
	if out := decodeOut(t, raw); code != http.StatusOK || out.Backend != "opencode_run" || out.Fallback != "llm_failed" || out.Path == "" {
		t.Errorf("%d %s", code, raw)
	}

	if e.hits.Load() != 1 || e.claudeRan() || !strings.Contains(logged(t, logf), "-m acme/loop\n") {
		t.Errorf("%d requests to [llm], claude ran: %v, log = %s", e.hits.Load(), e.claudeRan(), logged(t, logf))
	}
}

func TestOpencodeStepsInForAFailedExternalReviewer(t *testing.T) {
	bin, logf := scriptedOpencode(t, `{"verdict":"adjust","advice":"look at a.ts"}`)
	e := failingExternal(t, bin, "[advise]\nmode = \"brief\"\nbackend = \"external\"\nfallback = \"opencode_run\"\n")

	code, raw := e.post(t, "/v1/delegate/advise", api.DelegateRequest[api.AdviseInput]{Scope: api.Scope{ProjectDir: e.repo}, Input: api.AdviseInput{Stage: "plan", Question: "q"}})

	var out api.AdviseOutput
	if err := json.Unmarshal(raw, &out); err != nil || code != http.StatusOK || out.Status != api.AdviseOK || out.Backend != "opencode_run" || out.Model != "acme/advise" ||
		!strings.Contains(strings.Join(out.Notes, "|"), "answered by opencode: the external model failed (llm_failed)") {
		t.Errorf("%d %s (%v)", code, raw, err)
	}

	if e.hits.Load() != 1 || e.claudeRan() || !strings.Contains(logged(t, logf), "-m acme/advise\n") {
		t.Errorf("%d requests to [llm], claude ran: %v, log = %s", e.hits.Load(), e.claudeRan(), logged(t, logf))
	}
}
```

Run `go test ./internal/daemon -run Opencode`. Expected: the tests compile and fail: no opencode runner exists (nil pointer or the gap for a mode that is off).

**Step 2.** Write `internal/daemon/opencode.go`:

```go
package daemon

import (
	"time"

	"MOD/internal/backend/opencoderun"
	"MOD/internal/config"
	"MOD/internal/egress"
	"MOD/internal/obs"
	"MOD/internal/sched"
)

// newOpencode builds a runner for opencode children with the model and the budget of the two keys. Its
// secret scan has a gate of its own, so that the audit names the model that gets the text.
func newOpencode(cfg *config.Config, modelKey, budgetKey string, slots *sched.Sched, audit *obs.Log, scanner egress.ScanFunc) *opencoderun.Runner {
	gate := &egress.Gate{Scanner: scanner, Audit: audit, Model: cfg.String(modelKey)}

	return &opencoderun.Runner{
		Bin:       cfg.String("explore.bin.opencode"),
		Model:     cfg.String(modelKey),
		ModelKey:  modelKey,
		ConfigDir: cfg.String("opencode_run.config_dir"),
		BudgetUSD: cfg.Float(budgetKey),
		Limit:     slots,
		Grace:     2 * time.Second,
		Check:     gate.CheckText,
	}
}
```

`server.go`:

- `Daemon` gets `opencodes *sched.Sched` with the comment `// opencodes limits opencode children (loop.opencode_run.max_children), read at start like the other limits.`; `New` sets it with `sched.New(int(cfg.Int("loop.opencode_run.max_children")))`.
- `newLoadedConfig` gets the parameter `opencodes` behind `children`; both calls pass `d.opencodes`.
- The judge: build it without the child fields, then:

```go
	// One child answers decisions: that of decide.backend, or that of decide.fallback while the endpoint
	// is the backend. It is always set; no process starts until a decision needs one.
	answers := cfg.String("decide.backend")
	if answers == d1.BackendTypesafe {
		answers = cfg.String("decide.fallback")
		judge.Fallback = answers != "off"
	}

	if answers == d1.BackendOpencode {
		runner := newOpencode(cfg, "decide.opencode_run.model", "loop.opencode_run.max_budget_usd", opencodes, audit, scanner)
		// The client scans the raw strings; on stdin the questions are JSON, whose escapes could hide a secret.
		runner.Checked = true
		judge.Claude, judge.ChildModel, judge.ChildBackend, judge.ChildCheck = runner, runner.Model, d1.BackendOpencode, runner.Check
	} else {
		judge.Claude = &claudep.Runner{
			Bin:       cfg.String("explore.bin.claude"),
			Model:     cfg.String("decide.claude_p.model"),
			BudgetUSD: cfg.Float("loop.claude_p.max_budget_usd"),
			Limit:     children,
			Grace:     2 * time.Second,
		}
		judge.ChildModel, judge.ChildBackend = cfg.String("decide.claude_p.model"), d1.BackendClaudeP
	}
```

- `opencode := newOpencode(cfg, "loop.opencode_run.model", "loop.opencode_run.max_budget_usd", opencodes, audit, scanner)` next to `concept`; the planner gets `Opencode: opencode` and `DecideRemote: cfg.DecideExternal()`, the loop `newLoop(cfg, concept, opencode, …)`, the lenses `Concepts: map[string]lens.Concept{"claude_p": concept, "opencode_run": opencode}`.

`advise.go`, before the return:

```go
backend := cfg.String("advise.backend")
if backend == egress.BackendOpencode || (backend == egress.BackendExternal && a.Fallback == egress.BackendOpencode) {
	runner := newOpencode(cfg, "advise.opencode_run.model", "advise.opencode_run.max_budget_usd", slots, audit, scanner)
	a.Reviewer, a.ReviewerBackend, a.Check = runner, egress.BackendOpencode, runner.Check
	a.Model, a.MaxTurns = runner.Model, int(cfg.Int("advise.opencode_run.max_turns"))
}
```

where `a` is the advisor that was returned directly so far.

**Step 3.** Run `go test -count=1 ./internal/daemon ./cmd/aidevassist`, `go test ./...`, `golangci-lint run`. Expected: pass. Commit: `feat: the daemon runs opencode children`.

### Task 14: `doctor` checks the backends that are in use

Files: change `internal/doctor/doctor.go`, `internal/doctor/doctor_test.go`.

Consumes: `config.Selecting`, `explore.bin.opencode`, `advise.opencode_run.model`, `advise.fallback`. Produces: `doctor.checkOpencode`.

**Step 1.** Tests in `doctor_test.go`:

```go
func TestChildBinariesAreCheckedWhenTheyAreUsed(t *testing.T) {
	for name, c := range map[string]struct {
		toml             string
		claude, opencode Status
	}{
		"claude only":   {"", Fail, Skip},
		"opencode only": {"[loop]\nbackend = \"opencode_run\"\n[explore.plan]\nmode = \"opencode_run\"\n[loop.opencode_run]\nmodel = \"a/b\"\n", Skip, Fail},
		"both":          {"[loop]\nbackend = \"opencode_run\"\n[loop.opencode_run]\nmodel = \"a/b\"\n", Fail, Fail},
		"none":          {"[loop]\nbackend = \"route\"\n[explore.plan]\nmode = \"off\"\n", Skip, Skip},
	} {
		cfg := loadTestConfig(t, c.toml+"[explore.bin]\nclaude = \"/nonexistent/claude\"\nopencode = \"/nonexistent/opencode\"\n")
		claude, opencode := checkClaude(context.Background(), cfg), checkOpencode(context.Background(), cfg)

		if claude.Name != "bin.claude" || claude.Status != c.claude || (c.claude == Skip && claude.Detail != "no setting selects claude_p") {
			t.Errorf("%s: %+v", name, claude)
		}

		if opencode.Name != "bin.opencode" || opencode.Status != c.opencode || (c.opencode == Skip && opencode.Detail != "no setting selects opencode_run") {
			t.Errorf("%s: %+v", name, opencode)
		}
	}
}

func TestOpencodeVersion(t *testing.T) {
	for body, want := range map[string]Status{
		"echo 2.7.0":                      OK,
		"echo 'opencode v3.0.1 (linux)'":  OK,
		"echo 1.14.2":                     Fail,
		"echo 'build 10.2.0 of 1.0.0'":    OK,
		"echo dev":                        Warn,
		"exit 1":                          Warn,
		"printf 'notice\\nopencode 2.0.0\\n'": OK,
	} {
		bin := filepath.Join(t.TempDir(), "1.2.3", "opencode")
		writeTestFile(t, bin, "#!/bin/sh\n"+body+"\n", 0o700)

		cfg := loadTestConfig(t, "[loop]\nbackend = \"opencode_run\"\n[explore.bin]\nopencode = \""+bin+"\"\n")
		if c := checkOpencode(context.Background(), cfg); c.Status != want {
			t.Errorf("%s: %+v, want %s", body, c, want)
		}
	}

	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "opencode"), "#!/bin/sh\necho 2.7.0\n", 0o700)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	if c := checkOpencode(context.Background(), loadTestConfig(t, "[loop]\nbackend = \"opencode_run\"\n")); c.Status != Warn || !strings.Contains(c.Detail, "explore.bin.opencode") {
		t.Errorf("bare name: %+v", c)
	}
}

func TestOpencodeModelsCheck(t *testing.T) {
	const selected = "[decide]\nbackend = \"opencode_run\"\n[loop]\nbackend = \"opencode_run\"\n"

	if got := checkOpencodeModels(config.Defaults()); len(got) != 0 {
		t.Errorf("nothing selected: %+v", got)
	}

	if got := checkOpencodeModels(loadTestConfig(t, selected)); len(got) != 1 || got[0] != (Check{"opencode models", Fail, "not set: decide.opencode_run.model, loop.opencode_run.model"}) {
		t.Errorf("missing: %+v", got)
	}

	set := selected + "[decide.opencode_run]\nmodel = \"a/b\"\n[loop.opencode_run]\nmodel = \"a/b\"\n"
	if got := checkOpencodeModels(loadTestConfig(t, set)); len(got) != 1 || got[0].Status != OK {
		t.Errorf("set: %+v", got)
	}
}

func TestAdviseCheckWithOpencode(t *testing.T) {
	const model = "[advise.opencode_run]\nmodel = \"acme/big\"\n[advise.full]\nconfig_dir = \"/nonexistent\"\n"

	for head, want := range map[string]Status{
		"[advise]\nmode = \"full\"\nbackend = \"opencode_run\"\n":                            OK,
		"[advise]\nmode = \"brief\"\nbackend = \"external\"\nfallback = \"opencode_run\"\n": OK,
		"[advise]\nmode = \"full\"\nbackend = \"external\"\nfallback = \"opencode_run\"\n":  Warn,
	} {
		if c := checkAdvise(loadTestConfig(t, head+model)); c.Status != want || (want == OK && !strings.Contains(c.Detail, "reviewer acme/big")) {
			t.Errorf("%q: %+v", head, c)
		}
	}
}
```

In `TestDecideEgressCheck` add `{"opencode_run", "url = \"http://decide.example:8080\"\nbackend = \"opencode_run\"\n", Skip, "not active: decide.backend is opencode_run, so nothing goes to decide.url"}`. In `TestRunWithoutDaemon` add `find(t, r, "bin.claude")` and `if c := find(t, r, "bin.opencode"); c.Status != Skip { t.Errorf("bin.opencode: %+v", c) }`.

Run `go test ./internal/doctor`. Expected: `undefined: checkClaude`.

**Step 2.** `doctor.go`:

- `binaries` loses `claude`. Behind the loop over it: `timed(func(cctx context.Context) Check { return checkClaude(cctx, o.Config) })`, the same for `checkOpencode`, then `add(checkOpencodeModels(o.Config)...)`.
- Split `checkBinary`: `probe(ctx, name, bin string) (c Check, output string)` is today's body without `daemonPath` and returns the whole output; `checkBinary` is `c, _ := probe(ctx, name, bin); return daemonPath(c, "explore."+name, bin)`.

```go
// checkClaude checks the binary of claude when a setting needs it.
func checkClaude(ctx context.Context, cfg *config.Config) Check {
	if len(cfg.Selecting("claude_p")) == 0 {
		return Check{"bin.claude", Skip, "no setting selects claude_p"}
	}

	return checkBinary(ctx, "bin.claude", cfg.String("explore.bin.claude"))
}

// versionNumber is a version in the output of `opencode --version`.
var versionNumber = regexp.MustCompile(`(\d+)\.\d+\.\d+`)

// checkOpencode checks the binary of opencode when a setting needs it. The children use options and
// variables that came with version 2.
func checkOpencode(ctx context.Context, cfg *config.Config) Check {
	const name = "bin.opencode"

	if len(cfg.Selecting("opencode_run")) == 0 {
		return Check{name, Skip, "no setting selects opencode_run"}
	}

	bin := cfg.String("explore.bin.opencode")

	c, output := probe(ctx, name, bin)
	if c.Status != OK {
		return c
	}

	found := versionNumber.FindStringSubmatch(output)
	if found == nil {
		return Check{name, Warn, c.Detail + "; no version found, version 2 or newer is needed"}
	}

	if major, err := strconv.Atoi(found[1]); err == nil && major < 2 {
		return Check{name, Fail, c.Detail + "; version 2 or newer is needed"}
	}

	return daemonPath(c, "explore.bin.opencode", bin)
}

// checkOpencodeModels reports the models that the selected settings need. No model is asked. It is not
// part of the report when no setting selects opencode_run.
func checkOpencodeModels(cfg *config.Config) []Check {
	const name = "opencode models"

	if len(cfg.Selecting("opencode_run")) == 0 {
		return nil
	}

	var missing []string

	for _, k := range cfg.Missing() {
		if strings.HasSuffix(k.Name, ".opencode_run.model") {
			missing = append(missing, k.Name)
		}
	}

	if len(missing) > 0 {
		return []Check{{name, Fail, "not set: " + strings.Join(missing, ", ")}}
	}

	return []Check{{name, OK, "the models of the selected settings are set; none was asked"}}
}
```

- `checkAdvise`: `backend := cfg.String("advise.backend")`; the transcript part runs for `mode == api.LevelFull && backend != "opencode_run"`; `model := cfg.String("advise.claude_p.model")`, and `cfg.String("advise.opencode_run.model")` when `backend == "opencode_run" || (backend == "external" && cfg.String("advise.fallback") == "opencode_run")`.
- `checkDecideEgress`: `backend := cfg.String("decide.backend")`; the case is `backend == "claude_p" || backend == "opencode_run"`, the text `"not active: decide.backend is " + backend + ", so nothing goes to decide.url"`.

**Step 3.** Run `go test ./internal/doctor ./cmd/aidevassist`, `golangci-lint run`. Expected: pass. Commit: `feat: doctor checks claude and opencode only when a setting needs them`.

### Task 15: `docs/daemon.md` describes the opencode children

Files: change `docs/daemon.md`.

Consumes: `daemon.newOpencode`, `doctor.checkOpencode`, `config.External.opencode_run`, `egress.Gate.Policy.opencode_run`. Produces: `docs/daemon.md#opencode-children`.

No code changes, so no test. Edits, in the order of the file:

1. Section Explore, item 3: `` `claude_p`, `local` or `off` `` becomes `` `claude_p`, `opencode_run`, `local` or `off` ``.
2. Section Explore, item 5: behind `child slots shared with concept lenses from `loop.claude_p.max_children`)` insert `, with `decide.backend = "opencode_run"`by an`opencode run` child (see [opencode children](#opencode-children))`. In the sentence on `concept` lenses, behind `when `explore.concept.mode = "claude_p"`` insert ` and `opencode run` when it is `"opencode_run"``.
3. The paragraph that ends in `they stay in the answer without `p`.`: `are not sent to a remote `decide.url`` becomes `are not sent to a remote `decide.url` or to opencode`.
4. Section Delegate, Limits: `with `decide.backend = "claude_p"`, by 150000 characters` becomes `with `decide.backend = "claude_p"`or`"opencode_run"`, by 150000 characters`.
5. "What leaves the machine": `with `claude_p` it is Claude.` becomes `with `claude_p`it is Claude, with`opencode_run`the provider of`decide.opencode_run.model`.`
6. Summarize and draft: `says why `claude_p`ran, or was due, after`external`` becomes `says why the child of `loop.fallback` (`claude_p` by default) ran, or was due, after `external``.
7. Run task: `With `claude_p` the daemon does no work: the answer is` becomes `With `claude_p`or`opencode_run`the daemon does no work: the answer, here for`claude_p`, is`.
8. Section Configuration, behind the paragraph on `decide.egress`, add:

```markdown
### opencode children

`opencode_run` lets [opencode](https://opencode.ai) 2 or newer do the work that a `claude -p` child does. Each part is switched on its own; nothing uses it by default.

| Key                                                      | Meaning                                                                                                   |
| -------------------------------------------------------- | --------------------------------------------------------------------------------------------------------- |
| `decide.backend`, `decide.fallback`                      | `opencode_run`: an opencode child answers decisions, or steps in when `decide.url` fails                  |
| `loop.backend`, `loop.fallback`                          | `opencode_run`: for `summarize` and `draft`, or after a failed `external` call (`loop.fallback`)          |
| `explore.plan.mode`, `explore.concept.mode`              | `opencode_run`: plans the lenses of a call, answers concept lenses                                        |
| `advise.backend`, `advise.fallback`                      | `opencode_run`: the reviewer of `advise`, or after a failed external model, see [advise.md](advise.md)    |
| `decide.opencode_run.model`                              | model of the decisions, `provider/model` or `provider/model#variant`; no default                          |
| `loop.opencode_run.model`                                | model of loops, plans and concept lenses; no default                                                      |
| `advise.opencode_run.model`                              | model of the reviewer; no default                                                                         |
| `loop.opencode_run.max_budget_usd`                       | spend of one child of decisions, loops, plans and concept lenses, default 0.25                            |
| `loop.opencode_run.max_children`                         | these children at once, default 2; apart from the slots of `claude_p`; read at start                      |
| `advise.opencode_run.max_turns`, `….max_budget_usd`      | steps (default 12) and spend (default 3) of a reviewer                                                    |
| `opencode_run.config_dir`                                | configuration directory of the children; empty, the default, gives each child a new empty one              |
| `explore.bin.opencode`                                   | the binary                                                                                                |

All of them are `strict` except `loop.backend`, `explore.plan.mode` and `explore.concept.mode`, which are `policy`. `config check`, `/v1/status` and `doctor` name a model that is needed and empty.

What a child may do:

- It gets its prompt on stdin and runs as `opencode run --standalone --archived --format json --agent aidevassist -m <model>` with an agent that the daemon defines for this call.
- Decisions and plans have no tools and an empty working directory. Loops, concept lenses and reviewers have `read` and `glob`, nothing else: no `grep`, because a read rule of opencode does not cover it, no shell and no edits. Every C2 and C3 pattern is a deny rule for `read`. `glob` still shows the names of denied files, and a link or a copy with another name is readable.
- The configuration, the plugins and the instructions of the repository are not loaded. Without `opencode_run.config_dir` neither is the user's configuration: a provider that only this defines is unknown then. A plugin in `opencode_run.config_dir` runs in every child.
- A login stored with `opencode auth` works. A provider key from the environment must be in the environment of the unit, for example through `systemctl --user edit aidevassist.service`.
- A child that is over its budget is stopped. The cost is known after each step, so it can exceed the budget by one step, and a provider that reports no cost has no cap.
- opencode keeps the session of every child, with the prompt and what the child read, in its data directory. No option prevents this.

What is checked before a child starts: everything the daemon sends is scanned for secrets as raw text and gets a line in the egress audit, whatever `egress.scan_secrets` and `decide.egress` say. A finding starts no child, tries no other backend and opens no cooldown. A file of the class C2 that a call names is refused in the same way (`check: "class"`). What a child reads itself is not scanned. An opencode model can send data to any provider, so `opencode_run` counts as a recipient outside this machine and Claude whatever model is set.
```

9. Project file and trust: behind the item on `explore.plan.mode = "local"` add `- `loop.backend`, `explore.plan.mode`and`explore.concept.mode`with the value`opencode_run`need the same approval; the dialog names the model of`loop.opencode_run.model`. `loop.project_may_set`must list`opencode_run` before a project may set it for the loop.` In the item on tightening, ``(`external` to `claude_p`)`` becomes ``(`external` or `opencode_run` to `claude_p`)``.
10. Data classes, table of recipients: behind the row `Claude children` add `| opencode children | not named; deny rules for `read`; not in status or diff; a hit or planner row as for a remote `decide.url`| not named; deny rules for`read` |`.
11. Generative loops: behind the item on `route` add `- `opencode_run`follows the rules of`external`. While the value of a project file is not approved, a daemon `opencode_run`or`route` stays in force.`; `- Every other case runs `claude_p`.` stays last. In the next paragraph `one size check covers `claude_p`and`external`` becomes `one size check covers `claude_p`, `opencode_run` and `external``. Behind the paragraph that starts with `` `claude_p` runs one `claude -p` child `` add the paragraph: `` `opencode_run` runs one `opencode run` child with `loop.opencode_run.model`, see [opencode children](#opencode-children). A failed child gives `{"route":"claude"}` with the same reasons. A call that names a C2 file, or whose prompt does not pass the secret scan, starts no child: `route: "claude"` with `check` and `reason`. It does not pass the egress checks below, which are for `llm.url`. ``
12. Decision requests: behind the paragraph `A blocked request sends nothing …` add: ``An opencode child (`decide.backend` or `decide.fallback = "opencode_run"`) has the same scan and audit line with `decide.opencode_run.model` as `model`, whatever `decide.egress` says. It covers the state, the questions and their ids, has `decide.timeout_ms` of its own and takes no time from the child. With such a fallback `size` has the whole task checked before it asks a local `decide.url`, because nobody knows in advance who answers, and hits in C2 files stay here as for a remote `decide.url`.``
13. Session data, steps: in the row `decision` `` `claude_p`, `fallback` `` becomes `` `claude_p`, `opencode_run`, `fallback` ``; the row `child` starts with `one `claude -p`or`opencode run` child`, and `stdout` gets `(for opencode the answer text)`.

Format the file, then run the format check with `docs/daemon.md` in place of `<files>`. Expected: exit 0. Check every link target with `grep -n '^### opencode children' docs/daemon.md`. Commit: `docs: opencode children in the daemon reference`.

### Task 16: The other documents and the setup skill

Files: change `docs/explore.md`, `docs/advise.md`, `docs/local-stack.md`, `docs/external-programs.md`, `docs/specs/size.md`, `plugins/aidevassist/assets/skills/setup/SKILL.md`, `plugins/aidevassist/assets/README.md`, `plugins/aidevassist/package.json`.

Consumes: `docs/daemon.md#opencode-children`. Produces: nothing.

1. `docs/explore.md`:
   - Row "Decision model" of the table of backends: behind `(`decide.backend = claude_p`)` insert `or an`opencode run` child (`opencode_run`)`.
   - Package table: `internal/backend/{cbm,claudep,d1,embed,lsp,search,shell}` becomes `internal/backend/{cbm,child,claudep,d1,embed,lsp,opencoderun,search,shell}`, and `` `claude -p`, `` in its description becomes `` `claude -p` and `opencode run` children, ``.
   - Limits table: behind the row on `claude -p` children add a row `` `opencode run` children globally `` with `` `loop.opencode_run.max_children` (default 2), shared by decisions, loops, plans and concept lenses ``.
   - Section 8.3a: behind the row `claude_p` add ``| `opencode_run` | one `opencode run` child without tools (`loop.opencode_run.model`) gets the same prompt; of a C2 file it gets the path only. Needs trust in a project file |``; in the row Key `` `local` there needs trust, because it adds `embed.url` as a recipient `` becomes `` `local` and `opencode_run` there need trust, because they add a recipient (`embed.url`, the provider of `loop.opencode_run.model`) ``.
   - Section 8.4: ``(`off` | `claude_p`)`` becomes ``(`off` | `claude_p` | `opencode_run`)``; add an item: ``With `opencode_run` the daemon starts `opencode run` with the tools `read` and `glob`; C2 and C3 patterns are deny rules, the evidence has `via = opencode_run`, model and caps come from `[loop.opencode_run]`, and the value needs trust in a project file. See [daemon.md](daemon.md#opencode-children).``
   - Section 8.5, row Request: behind `a state over 150000 characters is refused, never cut.` insert ``An `opencode_run` backend works the same way; the schema follows the questions on stdin.``
   - Section 10.1: `# policy: off | claude_p` becomes `# policy: off | claude_p | opencode_run`; `# policy: claude_p, local (needs embed.url) or off` becomes `# policy: claude_p, opencode_run, local (needs embed.url) or off`; behind `claude = "claude"` add `opencode = "opencode"`.
   - Row "Keys of other sections": add `` `decide.opencode_run.model`, `loop.opencode_run.*`, `opencode_run.config_dir`, `explore.bin.opencode` ``. Row "Required keys": add ``, and the model of `opencode_run` for every part that selects it``. Row "Settable from": ``(`local` only with trust)`` becomes ``(`local` and `opencode_run` only with trust)``.
2. `docs/advise.md`:
   - Level table, row "The reviewer sees": ``(`Read`, `Grep`, `Glob`)`` becomes ``(`Read`, `Grep`, `Glob`; opencode only `read` and `glob`)``.
   - First rule: `unless `advise.backend`is`external`` becomes `unless `advise.backend` is `external` or `opencode_run``.
   - Behind the section External reviewer add:

```markdown
## opencode as reviewer

`advise.backend = "opencode_run"` asks `advise.opencode_run.model` through `opencode run`, and `advise.fallback = "opencode_run"` lets it step in for a failed external model in place of Claude. The model has no default, and it is not compared with the caller's: the choice is yours. opencode cannot fork a session, so level `full` answers with `brief` and a note. `advise.opencode_run.max_turns` and `advise.opencode_run.max_budget_usd` bound a consult.

The reviewer counts as a recipient outside this machine and Claude. A named C2 file, or a secret in the question, the context or the uncut diff, starts no child: the answer is `unavailable` with `egress` and a note with the check. C2 files are left out of git status and the diff and are denied to the reviewer's `read`. What the child may do and what opencode stores: [daemon.md](daemon.md#opencode-children).
```

3. `docs/local-stack.md`: behind the table row `explore.plan.mode = claude_p` add a row ``| `explore` without lenses, `explore.plan.mode = opencode_run` | opencode 2 and `loop.opencode_run.model`; above 800 source files also embeddings | the call fails with `upstream` |``; in the rows of `summarize` and `advise` insert behind `` `claude_p` `` (default) ``; with `opencode_run`: opencode 2 and its model``; in the sentence `"Decision backend" means` insert behind the part on `claude_p` ``, `opencode_run` is one `opencode run` child per decision (`decide.opencode_run.model`)``. In the last list, `decide.egress`: `No effect with `claude_p`.` becomes `No effect with `claude_p`and`opencode_run`; an opencode child is always scanned.` Add below the two `config set` lines for `claude_p` the sentence: ``With opencode: `aidevassist config set decide.backend opencode_run` and `aidevassist config set decide.opencode_run.model <provider/model>`. The free `opencode/*` models refused requests without tools when they were tried and do not fit decisions and plans.``
4. `docs/external-programs.md`, table "What stays external": behind the row `claude` add ``| `opencode` | the second backend for the same work (`opencode_run`); optional |``.
5. `docs/specs/size.md`, line on the recipient: `or Claude with `decide.backend = "claude_p"`.` becomes `Claude with `decide.backend = "claude_p"`, or the provider of `decide.opencode_run.model`with`decide.backend`or`decide.fallback = "opencode_run"`.`
6. `SKILL.md` of the setup skill: row `decide.backend`: ``or `claude_p` (a small Claude model)`` becomes ``, `claude_p` (a small Claude model) or `opencode_run` (an opencode model, `decide.opencode_run.model`)``. Row `loop.backend`: behind `` `claude_p` (Claude), `` insert `` `opencode_run` (an opencode model, `loop.opencode_run.model`), ``. Row `advise.mode`: append ` `advise.backend`picks the reviewer:`claude_p`, `external`or`opencode_run` (`advise.opencode_run.model`)`. In step 3 of Change append: `` `opencode_run` needs opencode 2 or newer and the model key that `config check` names; code then goes to the provider of that model, so name it before you set the value. ``
7. `plugins/aidevassist/assets/README.md`: `with the decision backend `claude_p` a decision can take longer` becomes `with the decision backend `claude_p`or`opencode_run` a decision can take longer`.
8. `plugins/aidevassist/package.json`: version `0.6.1` becomes `0.6.2`.

Run `pnpm --filter aidevassist build && pnpm --filter aidevassist test` and the format check on the changed files. Expected: pass; `git status` shows only the files of this task. Commit: `docs: opencode_run where the backends are listed`.

### Task 17: The session of an opencode call

Files: change `internal/front/scope.go`, `internal/front/server.go`, `internal/front/advise.go`, `internal/front/report.go`, `internal/front/delegate.go`, `internal/front/server_test.go`, `internal/front/delegate_test.go`, `cmd/aidevassist/mcp.go`, `cmd/aidevassist/mcp_test.go`, `internal/record/record.go`, `internal/record/record_test.go`, `docs/advise.md`, `docs/daemon.md`; create `internal/front/opencode_test.go`.

Consumes: nothing. Produces: `front.EnvClient`, `front.ClientOpencode`, `front.NewServer.opencode`.

**Step 1.** In `server_test.go` `sessionOptions` gets `opencode bool`, and `openSession` calls `NewServer(d, o.scope, o.opencode, o.advise, o.catalog, o.report)`; the call in `delegate_test.go` gets `false` behind the scope. Write `opencode_test.go`:

```go
package front

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"MOD/internal/api"
)

// forged is an advise call in which the model wrote all reference fields.
func forged() map[string]any {
	return map[string]any{"stage": "plan", "question": "q", "session_id": "s", "transcript_path": "/t", "agent_id": "a", "caller_model": "m", "tool_use_id": "u"}
}

func callMeta(t *testing.T, s *mcp.ClientSession, name string, args any, meta mcp.Meta) *mcp.CallToolResult {
	t.Helper()

	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Meta: meta, Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}

	return res
}

func TestAnOpencodeCallCarriesItsOwnSession(t *testing.T) {
	for name, c := range map[string]struct {
		opencode bool
		meta     mcp.Meta
		session  string
	}{
		"key":            {false, mcp.Meta{"ai.opencode/sessionID": "ses_1"}, "ses_1"},
		"client only":    {true, nil, ""},
		"both":           {true, mcp.Meta{"ai.opencode/sessionID": "ses_2"}, "ses_2"},
		"no string":      {false, mcp.Meta{"ai.opencode/sessionID": 7}, ""},
		"an empty value": {false, mcp.Meta{"ai.opencode/sessionID": ""}, ""},
	} {
		d := delegateFake()
		d.out, d.advise = sampleOutput(), &api.AdviseOutput{Status: api.AdviseOK}
		s := openSession(t, d, sessionOptions{scope: api.Scope{ProjectDir: "/repo", SessionID: "env"}, opencode: c.opencode, advise: true})

		callMeta(t, s, AdviseTool, forged(), c.meta)
		callMeta(t, s, GateTool, validDelegateArgs[GateTool], c.meta)
		callMeta(t, s, ToolName, validArgs, c.meta)

		advise, _ := d.delegateRequests()[0].(api.DelegateRequest[api.AdviseInput])
		if in := advise.Input; in.SessionID+in.TranscriptPath+in.AgentID+in.CallerModel+in.ToolUseID != "" || in.Question != "q" || advise.Scope.SessionID != c.session {
			t.Errorf("%s: advise = %+v", name, advise)
		}

		gate, _ := d.delegateRequests()[1].(api.DelegateRequest[api.GateInput])
		if explore := d.requests()[0]; gate.Scope.SessionID != c.session || explore.Scope.SessionID != c.session || explore.Scope.ProjectDir != "/repo" {
			t.Errorf("%s: gate %+v, explore %+v", name, gate.Scope, explore.Scope)
		}
	}
}

func TestOtherCallsKeepTheirFields(t *testing.T) {
	d := &fakeDaemon{advise: &api.AdviseOutput{Status: api.AdviseOK}}
	callMeta(t, adviseSession(t, d, true), AdviseTool, forged(), mcp.Meta{"other/key": "x"})

	req, _ := d.delegateRequests()[0].(api.DelegateRequest[api.AdviseInput])
	if in := req.Input; req.Scope.SessionID != "env" || in.SessionID != "s" || in.TranscriptPath != "/t" || in.AgentID != "a" || in.CallerModel != "m" || in.ToolUseID != "u" {
		t.Errorf("request = %+v", req)
	}
}

func TestARefusedOpencodeCallIsReportedWithoutTheFields(t *testing.T) {
	refused := forged()
	refused["txt"] = "a text"

	for name, c := range map[string]struct {
		tool     string
		meta     mcp.Meta
		session  string
		stripped bool
	}{
		"opencode advise": {AdviseTool, mcp.Meta{metaSession: "ses_1"}, "ses_1", true},
		"opencode gate":   {GateTool, mcp.Meta{metaSession: "ses_1"}, "ses_1", false},
		"other advise":    {AdviseTool, nil, "s", false},
	} {
		d := delegateFake()
		s, wait := reporting(t, d, true)

		if !callMeta(t, s, c.tool, refused, c.meta).IsError {
			t.Fatalf("%s: the call was accepted", name)
		}

		wait()

		if len(d.rejected) != 1 {
			t.Fatalf("%s: %d reports", name, len(d.rejected))
		}

		r := d.rejected[0]

		var args map[string]any
		if err := json.Unmarshal(r.Arguments, &args); err != nil || args["txt"] != "a text" || r.Scope.SessionID != c.session || r.Scope.ExtraDirs != nil {
			t.Errorf("%s: report = %+v, %v", name, r, err)
		}

		if _, there := args["session_id"]; there == c.stripped {
			t.Errorf("%s: arguments = %s", name, r.Arguments)
		}
	}
}

func TestWithoutReferences(t *testing.T) {
	for in, want := range map[string]string{
		`{"a": 1,  "SESSION_ID":"s" , "b" : {"session_id":"kept"}}`:                                                        `{"a": 1,"b" : {"session_id":"kept"}}`,
		`{"session_id":"s","transcript_path":1,"agent_id":null,"caller_model":[1,2],"tool_use_id":{"x":"}"}}`:              `{}`,
		`{"se` + "\\u0073" + `sion_id":"s","x":"\u00e4,"}`:                                                                  `{"x":"\u00e4,"}`,
		"{\"\u017fession_id\":1,\"session_id\":2,\"q\":\"z\"}":                                                             `{"q":"z"}`,
		`{"a":1}`: `{"a":1}`,
		`[1]`:     `[1]`,
		`"text"`:  `"text"`,
		``:        ``,
	} {
		if got := string(withoutReferences(json.RawMessage(in))); got != want {
			t.Errorf("withoutReferences(%s) = %s, want %s", in, got, want)
		}
	}
}

func TestTheLoopToolsNameBothChildren(t *testing.T) {
	if !strings.Contains(summarizeDescription, "(a claude -p or opencode run child, the external LLM") {
		t.Errorf("description = %q", summarizeDescription)
	}
}
```

In `cmd/aidevassist/mcp_test.go` add:

```go
// The plugin for opencode says who the client is: the session id of an outer Claude Code session in the
// environment is not the one of the call.
func TestMCPForOpencodeSendsNoInheritedSession(t *testing.T) {
	for client, want := range map[string]string{"opencode": "", "OpenCode": "outer", "": "outer"} {
		bodies := make(chan string, 1)
		socket := filepath.Join(t.TempDir(), "d.sock")

		ln, err := net.Listen("unix", socket)
		if err != nil {
			t.Fatal(err)
		}

		srv := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/config" {
				_, _ = w.Write([]byte(`{"entries":[]}`))

				return
			}

			raw, _ := io.ReadAll(r.Body)
			bodies <- string(raw)

			_, _ = w.Write([]byte(`{"verdict":"accept","p":0.9,"model":"m"}`))
		})}

		go func() { _ = srv.Serve(ln) }()

		t.Cleanup(func() { _ = srv.Close() })
		t.Setenv("CLAUDE_CODE_SESSION_ID", "outer")
		t.Setenv("AIDEVASSIST_CLIENT", client)

		structured(t, callTool(t, mcpSession(t, socket, gitRepo(t, "")), front.GateTool, map[string]any{"question": "q", "text": "t"}), new(api.GateOutput))

		var req api.DelegateRequest[api.GateInput]
		if err := json.Unmarshal([]byte(<-bodies), &req); err != nil || req.Scope.SessionID != want {
			t.Errorf("%q: session %q (%v), want %q", client, req.Scope.SessionID, err, want)
		}
	}
}
```

Run `go test ./internal/front`. Expected: it does not compile.

**Step 2.** `scope.go`, constants:

```go
// EnvClient names the program that started the wrapper; the opencode plugin sets ClientOpencode.
EnvClient = "AIDEVASSIST_CLIENT"
// ClientOpencode is the value of EnvClient in an opencode session.
ClientOpencode = "opencode"
// metaSession is the key of _meta in which opencode sends its session with every tool call. The
// model cannot write it.
metaSession = "ai.opencode/sessionID"
```

`server.go`: `func NewServer(d Daemon, scope api.Scope, opencode, advise bool, catalog map[string]string, report bool)`, with a sentence in its comment: with opencode every call counts as one of an opencode session. `t := &session{scope: scope, opencode: opencode}`; `addAdvise(server, t, d.Advise)`; `r := &reporter{send: d.Rejected, scope: t.fixed}`. `session` gets `opencode bool` and:

```go
// fromOpencode reports whether a call comes from an opencode session, and the id of that session, ""
// when the call names none.
func (s *session) fromOpencode(req *mcp.CallToolRequest) (id string, ok bool) {
	var value any

	if req.Params != nil {
		value, ok = req.Params.Meta[metaSession]
	}

	id, _ = value.(string)

	return id, ok || s.opencode
}

// fixed is the session's scope. For a call from opencode the session id is the one opencode sends: the
// environment can hold the id of another session.
func (s *session) fixed(_ context.Context, req *mcp.CallToolRequest) api.Scope {
	scope := s.scope
	if id, ok := s.fromOpencode(req); ok {
		scope.SessionID = id
	}

	return scope
}
```

`rooted` starts with `scope := s.fixed(ctx, req)`.

`advise.go`: `addAdvise(server *mcp.Server, s *session, call …)`; the handler is

```go
	forward := handler(AdviseTool, s.fixed, call)

	// The tool itself is the one of today.
	tool := &mcp.Tool{
		Name:         AdviseTool,
		Description:  adviseDescription,
		Meta:         mcp.Meta{"anthropic/alwaysLoad": true},
		Annotations:  &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: false},
		InputSchema:  input,
		OutputSchema: schemaFor[api.AdviseOutput]("advise output"),
	}

	mcp.AddTool(server, tool, func(ctx context.Context, req *mcp.CallToolRequest, in api.AdviseInput) (*mcp.CallToolResult, api.AdviseOutput, error) {
		// No hook sets these fields in opencode, so a value there was written by the model.
		if _, ok := s.fromOpencode(req); ok {
			in.SessionID, in.TranscriptPath, in.AgentID, in.CallerModel, in.ToolUseID = "", "", "", "", ""
		}

		return forward(ctx, req, in)
	})
```

`report.go`: `reporter.scope` becomes `scope scopeFunc`, and the reporter needs to know the origin: add the field `opencode func(*mcp.CallToolRequest) (string, bool)`, set to `t.fromOpencode`. The report:

```go
			arguments := call.Params.Arguments
			if _, ok := r.opencode(call); ok && call.Params.Name == AdviseTool {
				arguments = withoutReferences(arguments)
			}

			r.report(ctx, api.RejectedCall{Scope: r.scope(ctx, call), Tool: call.Params.Name, Arguments: arguments, Error: text})
```

```go
// references are the fields of an advise call that only the hook of the Claude Code plugin sets.
var references = []string{"session_id", "transcript_path", "agent_id", "caller_model", "tool_use_id"}

// withoutReferences returns the arguments without the reference fields; the rest stays byte for byte.
// Names are compared without regard to case, as encoding/json does. What is no object stays as it is.
func withoutReferences(arguments json.RawMessage) json.RawMessage {
	dec := json.NewDecoder(bytes.NewReader(arguments))

	if open, err := dec.Token(); err != nil || open != json.Delim('{') {
		return arguments
	}

	var kept [][]byte

	removed := false

	for dec.More() {
		from := dec.InputOffset()

		key, err := dec.Token()
		if err != nil {
			return nil
		}

		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil
		}

		name, _ := key.(string)
		if slices.ContainsFunc(references, func(field string) bool { return strings.EqualFold(field, name) }) {
			removed = true

			continue
		}

		kept = append(kept, bytes.TrimLeft(arguments[from:dec.InputOffset()], ", \t\r\n"))
	}

	if !removed {
		return arguments
	}

	return slices.Concat([]byte("{"), bytes.Join(kept, []byte(",")), []byte("}"))
}
```

(The result of `slices.Concat` is a `[]byte`; convert it with `json.RawMessage(…)`.)

`delegate.go`: in `loopNote` `a claude -p child` becomes `a claude -p or opencode run child`.

`cmd/aidevassist/mcp.go`: `front.NewServer(c, scope, os.Getenv(front.EnvClient) == front.ClientOpencode, advise, gates.Notes(), report)`; the comment of `runMCP` says "one Claude Code or opencode session".

**Step 3.** Documents. `docs/advise.md`, behind the paragraph that starts with "The rules rest on what the plugin's hook reports": `In an opencode session there is no such hook. The wrapper empties these fields, and the calls are counted by the session that opencode sends with every tool call. Subagents of opencode are not recognized, and a call that is sent again is consulted again.` `docs/daemon.md`, behind the paragraph on the MCP server of a session: `The plugin for opencode starts the same server with `AIDEVASSIST_CLIENT=opencode`. The session id then comes from `_meta` of each call (`ai.opencode/sessionID`), not from `CLAUDE_CODE_SESSION_ID`; without it calls count per process of the server.` In the table of the record format, row `session`: `only an id in UUID form, else left out` becomes `only an id in UUID form or an opencode id (`ses_` and letters and digits), else left out`.

**Step 4.** The header of a debug record keeps only a session id of a known form; the ids of opencode (`ses_` and letters and digits) become one. First the test: in `TestHeaderHoldsOnlyKnownNames` (`internal/record/record_test.go`) add

```go
"opencode":    {Entry{Tool: "explore", Client: "mcp", Session: "ses_5f3aK2pQz"}, map[string]any{"client": "mcp", "session": "ses_5f3aK2pQz"}},
"no opencode": {Entry{Tool: "explore", Session: "ses_free text"}, map[string]any{"session": nil}},
"long id":     {Entry{Tool: "explore", Session: "ses_" + strings.Repeat("a", 65)}, map[string]any{"session": nil}},
```

See the first one fail with `go test ./internal/record -run TestHeaderHoldsOnlyKnownNames`. Then in `internal/record/record.go`:

```go
// sessionForm is the id of a Claude Code session (a UUID) or of an opencode session.
sessionForm = regexp.MustCompile(`^(?:[0-9A-Fa-f]{8}(?:-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12}|ses_[0-9A-Za-z]{1,64})$`)
```

**Step 5.** Run `go test ./internal/front ./internal/record ./internal/daemon ./cmd/aidevassist`, `golangci-lint run`, the format check on the two documents. Expected: pass. Commit: `feat: an opencode call carries its own session and no forged reference`.

### Task 18: The opencode plugin

Files: create `opencode/aidevassist/package.json`, `opencode/aidevassist/tsdown.config.ts`, `opencode/aidevassist/src/index.ts`, `opencode/aidevassist/src/setup.ts`, `opencode/aidevassist/src/setup.test.ts`, `opencode/aidevassist/src/types/opencode.ts`; change `pnpm-workspace.yaml`, `pnpm-lock.yaml`, `tsconfig.src.json`, `tsconfig.tests.json`, `.gitignore`, `AGENTS.md`.

Consumes: `front.EnvClient`, `front.ClientOpencode`. Produces: `aidevassist-opencode`.

**Step 1.** Workspace:

- `pnpm-workspace.yaml`: `- "opencode/*"` behind `- "plugins/*"`.
- `tsconfig.src.json`: include `opencode/*/src/**/*.ts` and `opencode/*/tsdown.config.ts`, exclude `opencode/*/src/**/*.test.ts`. `tsconfig.tests.json`: include `opencode/*/test/**/*.ts`, `opencode/*/src/**/*.test.ts`, `opencode/*/src/types/*.d.ts`.
- `.gitignore`: `opencode/*/dist/` behind `plugins/*/plugin/`.
- `opencode/aidevassist/package.json`:

```json
{
  "name": "aidevassist-opencode",
  "private": true,
  "description": "Connects opencode to the local aidevassist daemon.",
  "license": "MIT",
  "type": "module",
  "scripts": {
    "build": "tsdown",
    "test": "vitest run --config \"$(git rev-parse --show-toplevel)/vitest.config.mts\""
  },
  "devDependencies": {
    "tsdown": "catalog:"
  }
}
```

- `opencode/aidevassist/tsdown.config.ts`:

```ts
import { writeFile } from "node:fs/promises";
import { URL } from "node:url";
import { defineConfig } from "tsdown";

/** opencode loads a directory as a plugin through the `exports` of its package.json. */
const manifest = { type: "module", exports: { ".": "./index.mjs" } };

export default defineConfig({
  entry: { index: "src/index.ts" },
  format: "esm",
  platform: "node",
  outDir: "dist",
  dts: false,
  fixedExtension: true,
  hooks: {
    "build:done": async () => {
      await writeFile(new URL("dist/package.json", import.meta.url), `${JSON.stringify(manifest, undefined, 2)}\n`);
    },
  },
});
```

Run `pnpm install --no-frozen-lockfile`. Expected: `pnpm-lock.yaml` gains only the importer `opencode/aidevassist`.

**Step 2.** `src/types/opencode.ts`:

```ts
/** A local MCP server as opencode takes it. */
export interface LocalServer {
  type: "local";
  command: string[];
  cwd: string;
  environment: Record<string, string>;
}

/** What the handler of `ctx.mcp.transform` gets. */
export interface McpEditor {
  set: (name: string, server: LocalServer) => void;
}

/** One part of the system prompt. */
export interface SystemPart {
  type: "text";
  text: string;
  metadata?: unknown;
}

/** The mutable input of a model request; `tools` is keyed by the name of the tool. */
export interface ContextEvent {
  system: SystemPart[];
  tools?: Record<string, unknown>;
}

/** The part of opencode's plugin context that this plugin uses. */
export interface PluginContext {
  location: { directory: string };
  mcp: { transform: (edit: (editor: McpEditor) => void) => unknown };
  session: { hook: (name: "context", handler: (event: ContextEvent) => void) => unknown };
}
```

`src/setup.test.ts`:

```ts
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import plugin from "./index.ts";
import { setup } from "./setup.ts";
import type { ContextEvent, LocalServer, PluginContext, SystemPart } from "./types/opencode.ts";

const LINE = "For a broad search in this repository call tools.aidevassist.explore through the tool execute, with the task alone, before you search file by file.";
const FIRST: SystemPart = { type: "text", text: "first" };

let home = "";
let written: string[] = [];

interface Fake {
  ctx: PluginContext;
  servers: Map<string, LocalServer>;
  hooks: ((event: ContextEvent) => void)[];
}

const fake = (): Fake => {
  const servers = new Map<string, LocalServer>();
  const hooks: ((event: ContextEvent) => void)[] = [];

  return {
    servers,
    hooks,
    ctx: {
      location: { directory: "/work/repo" },
      mcp: { transform: (edit) => edit({ set: (name, server) => servers.set(name, server) }) },
      session: { hook: (_name, handler) => hooks.push(handler) },
    },
  };
};

beforeEach(() => {
  home = mkdtempSync(path.join(tmpdir(), "aidevassist-opencode-"));

  mkdirSync(path.join(home, ".local/bin"), { recursive: true });
  writeFileSync(path.join(home, ".local/bin/aidevassist"), "");

  vi.stubEnv("HOME", home);
  vi.stubEnv("EXPLORE_DEPTH", "");
  vi.stubEnv("AIDEVASSIST_DECIDE_CHILD", "");

  written = [];

  vi.spyOn(process.stderr, "write").mockImplementation((text) => {
    written.push(String(text));

    return true;
  });
});

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllEnvs();
  rmSync(home, { recursive: true, force: true });
});

test("the module is an opencode plugin", () => {
  expect(plugin).toEqual({ id: "aidevassist", setup });
});

test.each(["EXPLORE_DEPTH", "AIDEVASSIST_DECIDE_CHILD"])("a child with %s gets nothing", async (name) => {
  vi.stubEnv(name, "1");

  const { ctx, servers, hooks } = fake();

  await setup(ctx);

  expect([servers.size, hooks.length, written.length]).toEqual([0, 0, 0]);
});

test("a missing binary is one line and nothing else", async () => {
  rmSync(path.join(home, ".local/bin/aidevassist"));

  const { ctx, servers, hooks } = fake();

  await setup(ctx);

  expect([servers.size, hooks.length]).toEqual([0, 0]);
  expect(written).toHaveLength(1);
  expect(written[0]).toMatch(/^aidevassist: .*\.local\/bin\/aidevassist does not exist.*\n$/u);
});

test("the MCP server runs for the directory of the session", async () => {
  const { ctx, servers } = fake();

  await setup(ctx);

  expect([...servers]).toEqual([["aidevassist", {
    type: "local",
    command: [path.join(home, ".local/bin/aidevassist"), "mcp"],
    cwd: "/work/repo",
    environment: { CLAUDE_PROJECT_DIR: "/work/repo", CLAUDE_CODE_SESSION_ID: "", AIDEVASSIST_CLIENT: "opencode" },
  }]]);
  expect(written).toEqual([]);
});

test("the context gets one line, and none without tools", async () => {
  const { ctx, hooks } = fake();

  await setup(ctx);

  const withTools: ContextEvent = { system: [FIRST], tools: { execute: {} } };

  hooks[0]?.(withTools);

  expect(withTools.system).toEqual([FIRST, { type: "text", text: LINE }]);

  for (const tools of [{}, undefined]) {
    const event: ContextEvent = { system: [FIRST], tools };

    hooks[0]?.(event);

    expect(event.system).toEqual([FIRST]);
  }
});

test("an error in the hook is one fixed line", async () => {
  const { ctx, hooks } = fake();

  await setup(ctx);

  const event: ContextEvent = { system: Object.freeze([FIRST]) as unknown as SystemPart[], tools: { execute: {} } };

  expect(() => hooks[0]?.(event)).not.toThrow();
  expect(event.system).toEqual([FIRST]);
  expect(written).toEqual(["aidevassist: the hint for explore could not be added\n"]);
});

test("an error in setup is one fixed line", async () => {
  const { ctx } = fake();

  ctx.mcp.transform = () => {
    throw new Error("private text");
  };

  await expect(setup(ctx)).resolves.toBeUndefined();
  expect(written).toEqual(["aidevassist: the plugin could not be set up\n"]);
});
```

Run `pnpm --filter aidevassist-opencode test`. Expected: `./index.ts` cannot be resolved.

**Step 3.** `src/setup.ts`:

```ts
import { existsSync } from "node:fs";
import { homedir } from "node:os";
import path from "node:path";
import type { ContextEvent, PluginContext } from "./types/opencode.ts";

const EXPLORE_LINE = "For a broad search in this repository call tools.aidevassist.explore through the tool execute, with the task alone, before you search file by file.";

const isSet = (name: string): boolean => (process.env[name] ?? "") !== "";

const say = (text: string): void => {
  process.stderr.write(`aidevassist: ${text}\n`);
};

const addHint = (event: ContextEvent): void => {
  try {
    if (Object.keys(event.tools ?? {}).length > 0) {
      event.system.push({ type: "text", text: EXPLORE_LINE });
    }
  } catch {
    say("the hint for explore could not be added");
  }
};

/**
 * Connects an opencode session to the daemon: the MCP server `aidevassist` and one line that names its tool `explore`. It
 * does nothing inside a child that the daemon started. A failure leaves the session as it is.
 *
 * @param ctx - The plugin context of opencode.
 */
export const setup = async (ctx: PluginContext): Promise<void> => {
  if (isSet("EXPLORE_DEPTH") || isSet("AIDEVASSIST_DECIDE_CHILD")) {
    return;
  }

  try {
    const bin = path.join(process.env["HOME"] ?? homedir(), ".local/bin/aidevassist");

    if (!existsSync(bin)) {
      say(`${bin} does not exist; install it: https://github.com/kwitsch/aidevassist#install`);

      return;
    }

    const { directory } = ctx.location;

    await ctx.mcp.transform((editor) => {
      editor.set("aidevassist", {
        type: "local",
        command: [bin, "mcp"],
        cwd: directory,
        environment: { CLAUDE_PROJECT_DIR: directory, CLAUDE_CODE_SESSION_ID: "", AIDEVASSIST_CLIENT: "opencode" },
      });
    });

    await ctx.session.hook("context", addHint);
  } catch {
    say("the plugin could not be set up");
  }
};
```

`src/index.ts`:

```ts
import { setup } from "./setup.ts";

export default { id: "aidevassist", setup };
```

If `pnpm lint` refuses a construct (for example awaiting an `unknown`), change the construct, not the rule.

**Step 4.** `AGENTS.md`, layout table, behind the row of `plugins/<name>/`: ``| `opencode/aidevassist/` | plugin for opencode (TypeScript): the MCP server and one hint; shipped in the release archive, without a version of its own |``.

Run `pnpm --filter aidevassist-opencode build`, `ls -A opencode/aidevassist/dist` (expected exactly `index.mjs` and `package.json`), `node --input-type=module -e 'const m = await import(process.cwd() + "/opencode/aidevassist/dist/index.mjs"); console.log(m.default.id, typeof m.default.setup)'` (expected `aidevassist function`), `pnpm --filter aidevassist-opencode test`, `pnpm lint`, `pnpm install --frozen-lockfile`, `git status --short` (expected: no `dist`), the format check on the new files. Commit: `feat: plugin for opencode`.

### Task 19: The install script works without Claude Code

Files: change `install/install.sh`, `install/test/install.bats`, `AGENTS.md`.

Consumes: `explore.bin.opencode`, `loop.opencode_run.model`, `advise.opencode_run.model`. Produces: `install.have_opencode`, `install.have_claude`, `install.configure_opencode`, `bats.opencode_only`.

**Step 1.** Tests in `install.bats`.

- In the fake binary, behind the line for `fake.npx-key`: `if [ -e "$T/fake.opencode-keys" ]; then schema="$schema explore.bin.opencode loop.backend explore.plan.mode advise.backend loop.opencode_run.model advise.opencode_run.model"; fi`, and name the control file in the comment of `fake_release`.
- In `a missing claude aborts hard …` add `[[ "$output" == *opencode* ]]` and `[[ "$output" == *--no-plugin* ]]`.
- New tests behind `--no-plugin does not need claude`:

```bash
# opencode_only: opencode 2.7.0 is installed, Claude Code is not, and the binary knows the keys of opencode_run.
opencode_only() {
  rm -f "$BIN/claude"
  stub opencode 'echo 2.7.0'
  touch "$BATS_TEST_TMPDIR/fake.opencode-keys"
}

@test "opencode: without a terminal nothing is switched and the commands are printed" {
  opencode_only
  install
  [ "$status" -eq 0 ]
  row claude missing
  grep -qx "config set explore.bin.opencode $BIN/opencode" "$BATS_TEST_TMPDIR/aidevassist.calls"
  refute_grep 'opencode_run' "$BATS_TEST_TMPDIR/aidevassist.calls"
  for key in loop.backend explore.plan.mode advise.backend; do [[ "$output" == *"aidevassist config set $key opencode_run"* ]]; done
  [[ "$output" == *"aidevassist config set loop.opencode_run.model <provider/model>"* ]]
  [[ "$output" == *"aidevassist config set advise.opencode_run.model <provider/model>"* ]]
  [[ "$output" == *"child work fails until then"* ]]
  grep -Eq '^  plugin +skipped$' <<<"$output"
  [[ "$output" != *"Restart Claude Code"* ]]
  [[ "$output" != *"Run claude"* ]]
  [[ "$output" != *"claude plugin"* ]]
}

@test "opencode: --yes switches nothing and prints the commands" {
  opencode_only
  install --yes
  [ "$status" -eq 0 ]
  refute_grep 'opencode_run' "$BATS_TEST_TMPDIR/aidevassist.calls"
  [[ "$output" == *"aidevassist config set loop.backend opencode_run"* ]]
}

@test "opencode: the answer y sets the three keys and the model is asked" {
  command -v script >/dev/null || skip "util-linux script is not installed"
  opencode_only
  seed_required loop.opencode_run.model '' 'opencode model for generative work (provider/model)'
  tty_install 'y\nacme/fast\n'
  [ "$status" -eq 0 ]
  [[ "$output" == *"Claude Code is not installed. Let opencode do the child work? Code then goes to the provider of the model you choose. [y/N]"* ]]
  for key in loop.backend explore.plan.mode advise.backend; do grep -qxF "$key"$'\topencode_run' "$BATS_TEST_TMPDIR/fake.config"; done
  grep -qxF $'loop.opencode_run.model\tacme/fast' "$BATS_TEST_TMPDIR/fake.config"
}

@test "opencode: Enter and any other answer mean no" {
  command -v script >/dev/null || skip "util-linux script is not installed"
  opencode_only
  for answer in '\n' 'n\n' 'yep\n'; do
    tty_install "$answer"
    [ "$status" -eq 0 ]
    refute_grep 'opencode_run' "$BATS_TEST_TMPDIR/fake.config"
    [[ "$output" == *"aidevassist config set loop.backend opencode_run"* ]]
  done
}

@test "opencode: a key that is given or set is neither asked for nor changed" {
  command -v script >/dev/null || skip "util-linux script is not installed"
  opencode_only
  tty_install 'YES\n' --set loop.backend=route
  [ "$status" -eq 0 ]
  grep -qxF $'loop.backend\troute' "$BATS_TEST_TMPDIR/fake.config"
  grep -qxF $'explore.plan.mode\topencode_run' "$BATS_TEST_TMPDIR/fake.config"
  install
  [ "$status" -eq 0 ]
  [[ "$output" != *"config set loop.backend opencode_run"* ]]
  [[ "$output" != *"child work"* ]]
}

@test "opencode: with Claude Code, or a binary without the keys, nothing is asked or printed" {
  stub opencode 'echo 2.7.0'
  touch "$BATS_TEST_TMPDIR/fake.opencode-keys"
  install
  [ "$status" -eq 0 ]
  [[ "$output" != *"child work"* ]]
  opencode_only
  rm "$BATS_TEST_TMPDIR/fake.opencode-keys"
  install
  [ "$status" -eq 0 ]
  [[ "$output" != *"child work"* ]]
}

@test "opencode: --no-plugin works without claude and the next steps do not name it" {
  rm "$BIN/claude"
  install --no-plugin
  [ "$status" -eq 0 ]
  [[ "$output" != *"Run claude"* ]]
}
```

Run `bats install/test -f opencode`. Expected: exit 2 in the tests without `claude`.

**Step 2.** `install.sh`:

- `CONFIG_PATH_KEYS` gets `"opencode|explore.bin.opencode"` behind the row of `claude`. Behind it:

```bash
# Keys that decide who does the child work; without Claude Code each can go to opencode (configure_opencode).
readonly CHILD_KEYS=(loop.backend explore.plan.mode advise.backend)
```

- Behind `ask_yes_no`:

```bash
# ask_opt_in <question>: 0 only for a typed y or yes. Enter, --yes and a missing terminal mean no.
ask_opt_in() {
  local answer
  if [ "$ASSUME_YES" = 1 ] || ! have_tty; then return 1; fi
  printf '%s [y/N] ' "$1" >/dev/tty
  read -r answer </dev/tty || return 1
  case $answer in [Yy] | [Yy][Ee][Ss]) return 0 ;; *) return 1 ;; esac
}

have_claude() { command -v claude >/dev/null 2>&1; }
have_opencode() { command -v opencode >/dev/null 2>&1; }
```

- `preflight`:

```bash
if [ "$INSTALL_PLUGIN" = 1 ] && ! have_claude && ! have_opencode; then
  die "$EXIT_MISSING_TOOL" "Claude Code is not installed, and neither is opencode; install one of them first (https://claude.com/claude-code, https://opencode.ai) or run with --no-plugin"
fi
```

- `check_tools`, behind the line `[ "$state" != ok ] || continue`:

```bash
# opencode can take the place of Claude Code; preflight made sure that one of them is there.
if [ "$tool" = claude ] && have_opencode; then continue; fi
```

- `decide_plugin`: the first condition is `if [ "$INSTALL_PLUGIN" != 1 ] || ! have_claude; then PLUGIN_ACTION=skip; return 0; fi`; `install_plugin`: `if [ "$INSTALL_PLUGIN" != 1 ] || ! have_claude; then`. Correct their comments and the comment of `TOOLS` on claude (the script aborts only when opencode is missing too).
- Behind `configure_tools`:

```bash
# config_unset_key <key>: succeeds when the binary knows the key and neither the file nor a --set has a value for it.
config_unset_key() {
  if config_value_given "$1"; then return 1; fi
  config_entry "$1" || return 1
  [ "$ENTRY_SOURCE" != daemon ]
}

# configure_opencode: without Claude Code the default backends cannot work. Offers opencode for the keys of CHILD_KEYS that are
# still open; the provider of the chosen model then gets code, so only a typed yes switches them, never --yes. Otherwise it prints
# the commands. configure_missing asks for the model.
configure_opencode() {
  local key open=()
  if have_claude || ! have_opencode || ! config_entry loop.opencode_run.model; then return 0; fi
  for key in "${CHILD_KEYS[@]}"; do
    if config_unset_key "$key"; then open+=("$key"); fi
  done
  [ ${#open[@]} -gt 0 ] || return 0
  if ask_opt_in "Claude Code is not installed. Let opencode do the child work? Code then goes to the provider of the model you choose."; then
    for key in "${open[@]}"; do
      config_set_raw "$key" opencode_run || die "$EXIT_FAILED" "config set $key failed: $CONFIG_ERROR"
    done
    return 0
  fi
  log "  Claude Code is not installed. To let opencode do its work, run (child work fails until then):"
  for key in "${open[@]}"; do log "    aidevassist config set $key opencode_run"; done
  for key in loop.opencode_run.model advise.opencode_run.model; do
    if config_unset_key "$key"; then log "    aidevassist config set $key <provider/model>"; fi
  done
}
```

`configure` calls it between `configure_tools` and `configure_values`.

- `verify`: `if have_claude; then log "  - Run claude and log in if you have not done so yet"; fi`. The branch for `PLUGIN_ACTION != skip` needs no change.

**Step 3.** `AGENTS.md`, section Install script: `It never installs Claude Code: when `claude`is missing it aborts with exit 2 (unless`--no-plugin`).` becomes `It never installs Claude Code or opencode: it aborts with exit 2 only when both `claude`and`opencode`are missing (unless`--no-plugin`). It never switches a backend to opencode under `--yes`.`

**Step 4.** Run `shellcheck install/install.sh`, `bats install/test`, the format check on `install/install.sh AGENTS.md`. Expected: pass. Commit: `feat: the install script accepts opencode in place of Claude Code`.

### Task 20: The install script installs the opencode plugin

Files: change `install/install.sh`, `install/test/install.bats`, `README.md`.

Consumes: `install.have_opencode`, `install.have_claude`, `bats.opencode_only`, `aidevassist-opencode`. Produces: `install.opencode_plugin`.

**Step 1.** Tests. `fake_release`: `mkdir -p "$src/units" "$src/opencode-plugin" "$web"`, and behind the units:

```bash
printf 'export default { id: "aidevassist" }; // rev %s\n' "${FAKE_PLUGIN_REV:-1}" >"$src/opencode-plugin/index.mjs"
printf '{"type":"module"}\n' >"$src/opencode-plugin/package.json"
```

`rm -f "$src/$FAKE_OMIT"` becomes `rm -rf "${src:?}/$FAKE_OMIT"`; name both in the comment. In `--help says that --no-plugin …` the expected line becomes `do not install the Claude Code plugin and the opencode plugin (also skips node)`.

```bash
@test "opencode plugin: it is installed with and without Claude Code, and the entry is printed" {
  local dir="$HOME/.local/share/aidevassist/opencode-plugin"
  stub opencode 'echo 2.7.0'
  install
  [ "$status" -eq 0 ]
  step 'opencode plugin' installed
  cmp "$(release_src)/opencode-plugin/index.mjs" "$dir/index.mjs"
  cmp "$(release_src)/opencode-plugin/package.json" "$dir/package.json"
  [[ "$output" == *"\"$dir\""* ]]
  [ ! -e "$dir.new" ]
  opencode_only
  install
  [ "$status" -eq 0 ]
  step 'opencode plugin' unchanged
  step plugin skipped
  FAKE_PLUGIN_REV=2 fake_release 0.1.0 amd64
  touch "$dir/stale"
  install
  [ "$status" -eq 0 ]
  step 'opencode plugin' updated
  cmp "$(release_src)/opencode-plugin/index.mjs" "$dir/index.mjs"
  [ ! -e "$dir/stale" ]
}

@test "opencode plugin: an archive without it is skipped" {
  stub opencode 'echo 2.7.0'
  FAKE_OMIT=opencode-plugin fake_release 0.1.0 amd64
  install
  [ "$status" -eq 0 ]
  step 'opencode plugin' skipped
  [ ! -e "$HOME/.local/share/aidevassist/opencode-plugin" ]
}

@test "opencode plugin: no row and no directory without opencode or with --no-plugin" {
  install
  [ "$status" -eq 0 ]
  [[ "$output" != *opencode* ]]
  stub opencode 'echo 2.7.0'
  install --no-plugin
  [ "$status" -eq 0 ]
  [[ "$output" != *"opencode plugin"* ]]
  [ ! -e "$HOME/.local/share/aidevassist/opencode-plugin" ]
}

@test "uninstall: the opencode plugin is listed and removed without --purge" {
  local dir="$HOME/.local/share/aidevassist/opencode-plugin"
  seed_installed
  put_file "$dir/index.mjs" 'x'
  install --uninstall
  [ "$status" -eq 64 ]
  [[ "$output" == *"  $dir"* ]]
  [ -e "$dir" ]
  install --uninstall --yes
  [ "$status" -eq 0 ]
  step 'opencode plugin' removed
  [[ "$output" == *"Remove the entry \"$dir\" from plugins in the configuration of opencode"* ]]
  [ ! -e "$dir" ]
  [ -d "$HOME/.local/share/aidevassist/tools/node-26.15.1" ]
  # It counts as something to remove on its own.
  put_file "$dir/index.mjs" 'x'
  install --uninstall --yes
  [ "$status" -eq 0 ]
  step 'opencode plugin' removed
  install --uninstall
  [[ "$output" == *"Nothing to remove."* ]]
}
```

Run `bats install/test -f 'opencode plugin'`. Expected: no summary row.

**Step 2.** `install.sh`:

```bash
# opencode_plugin_dir: where the plugin of opencode goes. It is taken from the release archive as it is.
opencode_plugin_dir() { printf '%s\n' "$HOME/.local/share/aidevassist/opencode-plugin"; }

# install_opencode_plugin: with opencode there and without --no-plugin, puts opencode-plugin/ of the archive in its place (staged next
# to it, then moved) and prints the entry for opencode's configuration, which this script never edits.
install_opencode_plugin() {
  local src="$DL_DIR/release/opencode-plugin" dir staged result=installed
  if [ "$INSTALL_PLUGIN" != 1 ] || ! have_opencode; then return 0; fi
  if [ ! -d "$src" ]; then
    record_step "opencode plugin" skipped
    return 0
  fi
  dir=$(opencode_plugin_dir)
  if cmp -s "$src/index.mjs" "$dir/index.mjs" && cmp -s "$src/package.json" "$dir/package.json"; then
    result=unchanged
  else
    if [ -e "$dir" ] || [ -L "$dir" ]; then result=updated; fi
    staged="$dir.new"
    mkdir -p "${dir%/*}"
    rm -rf -- "$staged"
    cp -R "$src" "$staged" || die "$EXIT_FAILED" "could not copy the opencode plugin to $staged"
    rm -rf -- "$dir"
    mv -T "$staged" "$dir" || die "$EXIT_FAILED" "could not place $dir"
  fi
  log "opencode plugin: add this entry to plugins in the configuration of opencode, if it is not there yet: \"$dir\""
  record_step "opencode plugin" "$result"
}
```

- `main` calls it between `install_plugin` and `verify`.
- Uninstall: global `RM_OPENCODE=0` with the comment `# uninstall plan: 1 when the directory of the opencode plugin exists`; `plan_uninstall` resets it and sets it to 1 when the directory exists (`-e` or `-L`); `nothing_to_remove` gets `[ "$RM_OPENCODE" = 0 ] || return 1`; `show_plan` prints `  $(opencode_plugin_dir)` behind the Claude Code plugin; `uninstall` calls behind `remove_plugin`:

```bash
# remove_opencode_plugin: removes the directory of the opencode plugin when the plan lists it; no row otherwise. The entry in
# opencode's configuration is the user's.
remove_opencode_plugin() {
  local dir
  [ "$RM_OPENCODE" = 1 ] || return 0
  dir=$(opencode_plugin_dir)
  rm -rf -- "$dir" || die "$EXIT_FAILED" "could not remove $dir"
  record_step "opencode plugin" removed
  log "Remove the entry \"$dir\" from plugins in the configuration of opencode"
}
```

- `usage`: the first paragraph says `configuration in ~/.config/aidevassist and the plugins for Claude Code and opencode`; `--no-plugin         do not install the Claude Code plugin and the opencode plugin (also skips node)`.

**Step 3.** `README.md`:

- First paragraph: `Lets Claude Code hand work` becomes `Lets Claude Code and opencode hand work`, and `a Claude Code plugin that connects to it` becomes `plugins for Claude Code and opencode that connect to it`.
- Table: a row behind the Claude Code plugin: ``| opencode plugin (TypeScript) | `opencode/aidevassist/` | connects opencode sessions to the daemon and points the model to `explore`; installed by the install script |``.
- `It needs an installed Claude Code (or `--no-plugin`)` becomes `It needs an installed Claude Code or opencode 2 (or `--no-plugin`)`.
- Behind the paragraph `Linux with systemd only.` add:

````markdown
### With opencode

The script puts the plugin for opencode into `~/.local/share/aidevassist/opencode-plugin` and prints the entry for opencode's configuration, which it does not edit. Use the absolute path:

```json
{ "plugins": ["/home/<user>/.local/share/aidevassist/opencode-plugin"] }
```

The plugin only connects sessions. Who does the child work (summaries, plans, concept lenses, decisions, `advise`) is a setting of the daemon: Claude by default, or opencode with the value `opencode_run` and a model. Without Claude Code the script asks whether to switch; code then goes to the provider of the model you choose. See [opencode children](docs/daemon.md#opencode-children).
````

**Step 4.** Run `shellcheck install/install.sh`, `bats install/test`, the format check on `install/install.sh README.md`. Expected: pass. Commit: `feat: the install script installs and removes the opencode plugin`.

### Task 21: Release archive, CI and the container test

Files: change `.github/workflows/binary-release.yml`, `.github/workflows/pr.yml`, `.github/scripts/install-e2e.sh`, `.github/AGENTS.md`, `README.md`.

Consumes: `aidevassist-opencode`, `install.opencode_plugin`, `install.configure_opencode`. Produces: nothing.

The container test needs docker and runs in CI; its changed commands are checked here as far as the machine allows.

**Step 1.** `.github/scripts/install-e2e.sh`:

- The header names a run without Claude Code but with opencode, and `pnpm` in the list of needs (`pnpm install` must have run); the tool loop is `for tool in docker go openssl python3 curl tar sha256sum pnpm; do`.
- Behind the Go build:

```bash
pnpm --dir "$root" --filter aidevassist-opencode build
cp -r "$root/units" "$root/LICENSE" "$root/THIRD_PARTY_NOTICES.md" "$work/stage/"
cp -r "$root/opencode/aidevassist/dist" "$work/stage/opencode-plugin"
tar -C "$work/stage" -czf "$work/web/$TAG/aidevassist_${TAG#v}_linux_$arch.tar.gz" aidevassist units opencode-plugin LICENSE THIRD_PARTY_NOTICES.md
```

- Before the image: `printf '#!/bin/sh\necho 2.7.0\n' >"$work/ctx/opencode"` and `printf '#!/bin/sh\necho v26.15.1\n' >"$work/ctx/node"`; in the Dockerfile `COPY --chmod=755 systemctl opencode node /opt/e2e/bin/`.
- Preconditions: the loop over `node codebase-memory-mcp` becomes one check of `codebase-memory-mcp`, and a second one fails when `claude` is in the PATH of the container.
- Behind install4, before uninstall1:

```bash
# Without Claude Code, with opencode: the plugin is installed and nothing is switched under --yes.
run install5 0 --version "$TAG" --yes
expect_rows install5 "plugin skipped" "opencode plugin installed" "config unchanged"
for f in index.mjs package.json; do
  cx test -f "$HOME_DIR/.local/share/aidevassist/opencode-plugin/$f" || fail "install5: the plugin file $f is missing"
done
for line in "loop.backend opencode_run" "explore.plan.mode opencode_run" "advise.backend opencode_run" "loop.opencode_run.model <provider/model>" "advise.opencode_run.model <provider/model>"; do
  grep -qF "aidevassist config set $line" "$work/install5.out" || fail "install5: no line 'config set $line'"
done
if cx grep -q opencode_run "$HOME_DIR/.config/aidevassist/config.toml"; then fail "install5: a backend was switched under --yes"; fi
```

- `uninstall1` also expects `"opencode plugin removed"`.

**Step 2.** `.github/workflows/pr.yml`: in `changed-plugins`, behind the last step:

```yaml
# shipped in the release archive, without a version of its own
- name: Build and test the opencode plugin
  run: pnpm --filter aidevassist-opencode build && pnpm --filter aidevassist-opencode test
```

In the job `install`, before the step `E2E`:

```yaml
# builds the opencode plugin for the archive of the E2E
- name: Setup pnpm
  uses: pnpm/setup@v3
  with:
    cache: true
    require-lockfile: true
```

**Step 3.** `.github/workflows/binary-release.yml`. Every action there is pinned by commit SHA. Add behind `actions/setup-go`:

```yaml
      # no cache: this job can sign, so it takes nothing that another run wrote
      - name: Setup pnpm
        uses: pnpm/setup@731dfb6463bbd11c11fd0ee11fe00ed0e36d48a1 # v3.2.0
        with:
          require-lockfile: true

      - name: Build the opencode plugin
        run: pnpm --filter aidevassist-opencode build
```

In "Build archives" add behind the `cp -r units …` line `cp -r opencode/aidevassist/dist "$stage/opencode-plugin"`, and `opencode-plugin` behind `units` in the `tar` line.

**Step 4.** Documents: `.github/AGENTS.md`, second item: `build, test and layout-check every plugin` becomes `build, test and layout-check every plugin, and build and test the opencode plugin`; add the item `- The opencode plugin (`opencode/aidevassist/`) has no version and no tag: `binary-release.yml`builds it and puts it into both archives as`opencode-plugin/`.` `README.md`: in Development `# needs docker, go, openssl, python3 and network` becomes `# needs docker, go, pnpm, openssl, python3 and network`; in Releases `Binary, units, install script` becomes `Binary, units, opencode plugin, install script`.

**Step 5.** Check: `shellcheck .github/scripts/*.sh`; `bash -n .github/scripts/install-e2e.sh`; `grep -E 'uses: pnpm/setup@[0-9a-f]{40} # v3\.[0-9]+\.[0-9]+$' .github/workflows/binary-release.yml` (expected: one line); the archive content, in a temporary directory:

```bash
pnpm --filter aidevassist-opencode build
stage=$(mktemp -d) && cp -r units LICENSE THIRD_PARTY_NOTICES.md "$stage/" && cp -r opencode/aidevassist/dist "$stage/opencode-plugin" && tar -C "$stage" -cf - units opencode-plugin LICENSE THIRD_PARTY_NOTICES.md | tar -tf - | grep opencode-plugin; rm -rf "$stage"
```

Expected: `opencode-plugin/`, `opencode-plugin/index.mjs`, `opencode-plugin/package.json` in any order. Run `pnpm --filter build-scripts test`, `bats install/test`, the format check on the changed files, `git status --short` (no `dist`), and `git diff --stat origin/main...HEAD -- services/aidevassist/go.mod services/aidevassist/go.sum` (expected: empty). Commit: `ci: ship and test the opencode plugin`.

## Machine-readable tasks

```json
[
  {"id": 1, "title": "Shared child code in internal/backend/child", "files": ["services/aidevassist/internal/backend/child/child.go", "services/aidevassist/internal/backend/child/child_test.go", "services/aidevassist/internal/backend/claudep/claudep.go", "services/aidevassist/internal/backend/claudep/advise.go", "services/aidevassist/internal/backend/claudep/claudep_test.go", "services/aidevassist/internal/backend/claudep/step_test.go"], "consumes": [], "produces": ["child.ErrSlotWait", "child.Process", "child.Run", "child.Step", "child.Findings", "child.ConceptPrompt", "child.Tail", "child.Limited", "child.MaxOutput", "child.Finding", "child.Consult", "child.Reply"], "complexity": "standard"},
  {"id": 2, "title": "Deny patterns in opencode's form", "files": ["services/aidevassist/internal/backend/opencoderun/deny.go", "services/aidevassist/internal/backend/opencoderun/deny_test.go"], "consumes": [], "produces": ["opencoderun.denyResources"], "complexity": "standard"},
  {"id": 3, "title": "Reading the output of an opencode child", "files": ["services/aidevassist/internal/backend/opencoderun/events.go", "services/aidevassist/internal/backend/opencoderun/events_test.go"], "consumes": ["child.ErrSlotWait", "child.Tail", "child.MaxOutput"], "produces": ["opencoderun.events"], "complexity": "standard"},
  {"id": 4, "title": "The opencode runner", "files": ["services/aidevassist/internal/backend/opencoderun/opencoderun.go", "services/aidevassist/internal/backend/opencoderun/opencoderun_test.go"], "consumes": ["child.Process", "child.Run", "child.Step", "child.Findings", "child.ConceptPrompt", "child.Finding", "child.Consult", "child.Reply", "child.ErrSlotWait", "opencoderun.denyResources", "opencoderun.events"], "produces": ["opencoderun.Runner"], "complexity": "complex"},
  {"id": 5, "title": "Configuration keys of opencode_run", "files": ["services/aidevassist/internal/config/schema.go", "services/aidevassist/internal/config/config.go", "services/aidevassist/internal/config/config_test.go", "services/aidevassist/internal/config/opencode_test.go", "services/aidevassist/internal/configui/model_test.go", "services/aidevassist/cmd/aidevassist/config_test.go"], "consumes": [], "produces": ["config.Selecting", "config.DecideExternal", "decide.opencode_run.model", "loop.opencode_run.model", "loop.opencode_run.max_budget_usd", "loop.opencode_run.max_children", "loop.fallback", "advise.opencode_run.model", "advise.opencode_run.max_turns", "advise.opencode_run.max_budget_usd", "advise.fallback", "opencode_run.config_dir", "explore.bin.opencode"], "complexity": "standard"},
  {"id": 6, "title": "opencode_run is external, and the recipient is named", "files": ["services/aidevassist/internal/config/schema.go", "services/aidevassist/internal/config/opencode_test.go", "services/aidevassist/cmd/aidevassist/trust.go", "services/aidevassist/cmd/aidevassist/config_test.go", "services/aidevassist/internal/configui/control.go", "services/aidevassist/internal/configui/edit_test.go"], "consumes": ["decide.opencode_run.model", "loop.opencode_run.model", "advise.opencode_run.model", "loop.fallback", "advise.fallback"], "produces": ["config.External.opencode_run"], "complexity": "standard"},
  {"id": 7, "title": "Policy of a loop call", "files": ["services/aidevassist/internal/egress/egress.go", "services/aidevassist/internal/egress/egress_test.go", "services/aidevassist/internal/egress/text.go"], "consumes": [], "produces": ["egress.BackendOpencode", "egress.Gate.Policy.opencode_run"], "complexity": "standard"},
  {"id": 8, "title": "opencode as decision child in internal/backend/d1", "files": ["services/aidevassist/internal/backend/d1/d1.go", "services/aidevassist/internal/backend/d1/claude.go", "services/aidevassist/internal/backend/d1/ask.go", "services/aidevassist/internal/backend/d1/shape.go", "services/aidevassist/internal/backend/d1/claude_test.go", "services/aidevassist/internal/backend/d1/check_test.go", "services/aidevassist/internal/backend/d1/step_test.go", "services/aidevassist/internal/backend/d1/shape_test.go", "services/aidevassist/internal/backend/d1/opencode_test.go", "services/aidevassist/internal/delegate/delegate.go", "services/aidevassist/internal/delegate/delegate_test.go", "services/aidevassist/internal/delegate/size_scan_test.go", "services/aidevassist/internal/daemon/server.go"], "consumes": ["child.ErrSlotWait"], "produces": ["d1.Child", "d1.BackendOpencode", "d1.Client.ChildModel", "d1.Client.ChildBackend", "d1.Client.ChildCheck", "d1.StateTooLongError"], "complexity": "complex"},
  {"id": 9, "title": "Concept lenses by mode, and the name of the judge", "files": ["services/aidevassist/internal/lens/lens.go", "services/aidevassist/internal/lens/concept.go", "services/aidevassist/internal/lens/filter.go", "services/aidevassist/internal/lens/concept_test.go", "services/aidevassist/internal/lens/filter_test.go", "services/aidevassist/internal/lens/ended_test.go", "services/aidevassist/internal/daemon/explore.go", "services/aidevassist/internal/daemon/server.go"], "consumes": ["child.Finding", "config.DecideExternal"], "produces": ["lens.Env.Concepts", "lens.Params.ConceptMode", "lens.Params.JudgeName"], "complexity": "standard"},
  {"id": 10, "title": "Plan mode opencode_run", "files": ["services/aidevassist/internal/plan/plan.go", "services/aidevassist/internal/plan/plan_test.go"], "consumes": [], "produces": ["plan.ModeOpencode", "plan.Planner.Opencode"], "complexity": "standard"},
  {"id": 11, "title": "opencode in the generative loop", "files": ["services/aidevassist/internal/loop/loop.go", "services/aidevassist/internal/loop/opencode_test.go", "services/aidevassist/internal/daemon/loop.go", "services/aidevassist/internal/daemon/advise.go", "services/aidevassist/internal/daemon/server.go", "services/aidevassist/internal/api/delegate.go"], "consumes": ["egress.BackendOpencode", "egress.Gate.Policy.opencode_run", "loop.fallback"], "produces": ["loop.Child", "loop.Loop.Opencode", "loop.Loop.Fallback"], "complexity": "standard"},
  {"id": 12, "title": "opencode as reviewer of advise", "files": ["services/aidevassist/internal/advise/advise.go", "services/aidevassist/internal/advise/prompt.go", "services/aidevassist/internal/advise/advise_test.go", "services/aidevassist/internal/advise/opencode_test.go", "services/aidevassist/internal/daemon/advise.go"], "consumes": ["child.Consult", "child.Reply", "advise.fallback"], "produces": ["advise.Advisor.Reviewer", "advise.Advisor.ReviewerBackend", "advise.Advisor.Fallback", "advise.Advisor.Check"], "complexity": "complex"},
  {"id": 13, "title": "The daemon builds the opencode runners", "files": ["services/aidevassist/internal/daemon/server.go", "services/aidevassist/internal/daemon/advise.go", "services/aidevassist/internal/daemon/server_test.go", "services/aidevassist/internal/daemon/opencode.go", "services/aidevassist/internal/daemon/opencode_test.go"], "consumes": ["opencoderun.Runner", "config.DecideExternal", "decide.opencode_run.model", "loop.opencode_run.model", "loop.opencode_run.max_budget_usd", "loop.opencode_run.max_children", "advise.opencode_run.model", "advise.opencode_run.max_turns", "advise.opencode_run.max_budget_usd", "opencode_run.config_dir", "explore.bin.opencode", "d1.BackendOpencode", "d1.Client.ChildModel", "d1.Client.ChildBackend", "d1.Client.ChildCheck", "lens.Env.Concepts", "lens.Params.ConceptMode", "lens.Params.JudgeName", "plan.Planner.Opencode", "plan.ModeOpencode", "loop.Loop.Opencode", "loop.Loop.Fallback", "advise.Advisor.Reviewer", "advise.Advisor.ReviewerBackend", "advise.Advisor.Fallback", "advise.Advisor.Check", "egress.BackendOpencode"], "produces": ["daemon.newOpencode"], "complexity": "complex"},
  {"id": 14, "title": "doctor checks the backends that are in use", "files": ["services/aidevassist/internal/doctor/doctor.go", "services/aidevassist/internal/doctor/doctor_test.go"], "consumes": ["config.Selecting", "explore.bin.opencode", "advise.opencode_run.model", "advise.fallback"], "produces": ["doctor.checkOpencode"], "complexity": "standard"},
  {"id": 15, "title": "docs/daemon.md describes the opencode children", "files": ["docs/daemon.md"], "consumes": ["daemon.newOpencode", "doctor.checkOpencode", "config.External.opencode_run", "egress.Gate.Policy.opencode_run"], "produces": ["docs/daemon.md#opencode-children"], "complexity": "standard"},
  {"id": 16, "title": "The other documents and the setup skill", "files": ["docs/explore.md", "docs/advise.md", "docs/local-stack.md", "docs/external-programs.md", "docs/specs/size.md", "plugins/aidevassist/assets/skills/setup/SKILL.md", "plugins/aidevassist/assets/README.md", "plugins/aidevassist/package.json"], "consumes": ["docs/daemon.md#opencode-children"], "produces": [], "complexity": "standard"},
  {"id": 17, "title": "The session of an opencode call", "files": ["services/aidevassist/internal/front/scope.go", "services/aidevassist/internal/front/server.go", "services/aidevassist/internal/front/advise.go", "services/aidevassist/internal/front/report.go", "services/aidevassist/internal/front/delegate.go", "services/aidevassist/internal/front/server_test.go", "services/aidevassist/internal/front/delegate_test.go", "services/aidevassist/internal/front/opencode_test.go", "services/aidevassist/cmd/aidevassist/mcp.go", "services/aidevassist/cmd/aidevassist/mcp_test.go", "services/aidevassist/internal/record/record.go", "services/aidevassist/internal/record/record_test.go", "docs/advise.md", "docs/daemon.md"], "consumes": [], "produces": ["front.EnvClient", "front.ClientOpencode", "front.NewServer.opencode"], "complexity": "standard"},
  {"id": 18, "title": "The opencode plugin", "files": ["opencode/aidevassist/package.json", "opencode/aidevassist/tsdown.config.ts", "opencode/aidevassist/src/index.ts", "opencode/aidevassist/src/setup.ts", "opencode/aidevassist/src/setup.test.ts", "opencode/aidevassist/src/types/opencode.ts", "pnpm-workspace.yaml", "pnpm-lock.yaml", "tsconfig.src.json", "tsconfig.tests.json", ".gitignore", "AGENTS.md"], "consumes": ["front.EnvClient", "front.ClientOpencode"], "produces": ["aidevassist-opencode"], "complexity": "standard"},
  {"id": 19, "title": "The install script works without Claude Code", "files": ["install/install.sh", "install/test/install.bats", "AGENTS.md"], "consumes": ["explore.bin.opencode", "loop.opencode_run.model", "advise.opencode_run.model"], "produces": ["install.have_opencode", "install.have_claude", "install.configure_opencode", "bats.opencode_only"], "complexity": "standard"},
  {"id": 20, "title": "The install script installs the opencode plugin", "files": ["install/install.sh", "install/test/install.bats", "README.md"], "consumes": ["install.have_opencode", "install.have_claude", "bats.opencode_only", "aidevassist-opencode"], "produces": ["install.opencode_plugin"], "complexity": "standard"},
  {"id": 21, "title": "Release archive, CI and the container test", "files": [".github/workflows/binary-release.yml", ".github/workflows/pr.yml", ".github/scripts/install-e2e.sh", ".github/AGENTS.md", "README.md"], "consumes": ["aidevassist-opencode", "install.opencode_plugin", "install.configure_opencode"], "produces": [], "complexity": "standard"}
]
```
