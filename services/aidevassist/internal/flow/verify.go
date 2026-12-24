package flow

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
)

const (
	defaultTimeoutMs  = 1_800_000
	maxTimeoutMs      = 10_800_000
	defaultMinPercent = 80
)

var labelPattern = regexp.MustCompile(`\A[A-Za-z0-9._-]{1,32}\z`)

// VerifyInput is the input of verify.
type VerifyInput struct {
	Plan      string     `json:"plan"`
	Toolchain *Toolchain `json:"toolchain"`
	Branch    string     `json:"branch"`
	Label     string     `json:"label"`
	// Base is a pointer: an empty base is a final run with a bad base, not a baseline run.
	Base           *string `json:"base"`
	Out            string  `json:"out"`
	TimeoutMs      *int64  `json:"timeout_ms"`
	CoverageReport string  `json:"coverage_report"`
	MinPercent     *int    `json:"min_percent"`
	DryRun         bool    `json:"dry_run"`
}

// VerifyResult is the output of verify. Its arrays are never null.
type VerifyResult struct {
	Status   string          `json:"status"` // green, red, blocked, dry_run
	Mode     string          `json:"mode"`   // baseline, final
	Head     string          `json:"head"`
	Base     string          `json:"base"`
	Root     string          `json:"root"`
	Result   string          `json:"result"`
	Evidence string          `json:"evidence"`
	Checks   []CheckResult   `json:"checks"`
	Failures []Failure       `json:"failures"`
	Changed  []string        `json:"changed"`
	Coverage *CoverageResult `json:"coverage"` // null when nothing ran and in a baseline run
	Restored []string        `json:"restored"`
	Stray    []string        `json:"stray"`
	Detail   string          `json:"detail"`
}

// CheckResult is the outcome of one command, or of a check that did not run.
type CheckResult struct {
	Name     string `json:"name"`    // setup, test, lint, format, coverage
	Command  string `json:"command"` // format: as written, with <files>
	Exit     *int   `json:"exit"`    // null: not run, timed out or not started
	Result   string `json:"result"`  // pass, fail, skipped; planned in a dry run
	Ms       int64  `json:"ms"`
	TimedOut bool   `json:"timedOut,omitempty"`
}

// Failure is one reason why a check failed.
type Failure struct {
	Check  string `json:"check"`
	File   string `json:"file"`
	Detail string `json:"detail"`
	Tail   string `json:"tail"`
}

// CoverageResult compares the coverage report with the changed lines.
type CoverageResult struct {
	Report     string         `json:"report"` // lcov, go, none
	Note       string         `json:"note,omitempty"`
	Files      []FileCoverage `json:"files"`
	Unreported []string       `json:"unreported"`
}

// FileCoverage counts the changed lines of a file that are code and those of them that ran.
type FileCoverage struct {
	File    string `json:"file"`
	Lines   int    `json:"lines"`
	Covered int    `json:"covered"`
	Percent int    `json:"percent"`
}

// Check reports input a caller has to correct; nothing has run.
func (in VerifyInput) Check() error {
	switch {
	case (in.Plan == "") == (in.Toolchain == nil):
		return errors.New("exactly one of plan and toolchain is required")
	case in.Plan != "" && !filepath.IsAbs(in.Plan):
		return fmt.Errorf("plan must be an absolute path, got %q", in.Plan)
	case in.Branch == "":
		return errors.New("branch is required")
	case !labelPattern.MatchString(in.Label):
		return fmt.Errorf("label must be 1 to 32 characters of A-Za-z0-9._-, got %q", in.Label)
	case in.Out != "" && !filepath.IsAbs(in.Out):
		return fmt.Errorf("out must be an absolute path, got %q", in.Out)
	case in.TimeoutMs != nil && (*in.TimeoutMs < 1 || *in.TimeoutMs > maxTimeoutMs):
		return fmt.Errorf("timeout_ms must be from 1 to %d, got %d", maxTimeoutMs, *in.TimeoutMs)
	case in.MinPercent != nil && (*in.MinPercent < 0 || *in.MinPercent > 100):
		return fmt.Errorf("min_percent must be from 0 to 100, got %d", *in.MinPercent)
	case in.CoverageReport != "" && !filepath.IsLocal(in.CoverageReport):
		return fmt.Errorf("coverage_report must be a path inside the checkout, relative to its root, got %q", in.CoverageReport)
	}

	return nil
}

// EncodeJSON encodes v on one line and keeps <, > and & as they are: the reader is often a model.
func EncodeJSON(v any) ([]byte, error) {
	var buf bytes.Buffer

	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)

	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("encode the output: %w", err)
	}

	return buf.Bytes(), nil
}

// The checks, in the order they run.
const (
	checkSetup    = "setup"
	checkTest     = "test"
	checkLint     = "lint"
	checkFormat   = "format"
	checkCoverage = "coverage"
)

// filesPlaceholder stands for the changed files in the format command.
const filesPlaceholder = "<files>"

// step is one command of a run, or a check that has none.
type step struct {
	check   string
	command string   // as the toolchain has it
	script  string   // what bash runs; empty: the check is skipped
	args    []string // its positional parameters: the files of a format command
}

// resolveToolchain returns the commands of the plan or the caller, or why they cannot be used.
// Findings of the plan about anything but its toolchain do not matter here.
func resolveToolchain(in VerifyInput) (tc Toolchain, problem string) {
	if in.Toolchain != nil {
		tc = *in.Toolchain
	} else {
		plan, err := LoadPlan(in.Plan)
		if err != nil {
			return Toolchain{}, err.Error()
		}

		var details []string

		for _, f := range plan.Findings {
			if f.Severity == severityBlocking && f.Check == "toolchain" {
				details = append(details, f.Detail)
			}
		}

		if len(details) > 0 {
			return Toolchain{}, "the toolchain of the plan is incomplete: " + strings.Join(details, "; ")
		}

		tc = plan.Toolchain
	}

	blank := func(name, command string) {
		if problem == "" && strings.TrimSpace(command) == "" {
			problem = fmt.Sprintf("the command of %s is empty", name)
		}
	}

	for _, command := range tc.Setup {
		blank(checkSetup, command)
	}

	for _, c := range []struct {
		name    string
		command *string
	}{{checkTest, tc.Test}, {checkLint, tc.Lint}, {checkFormat, tc.Format}, {checkCoverage, tc.Coverage}} {
		if c.command != nil {
			blank(c.name, *c.command)
		}
	}

	if problem == "" && tc.Format != nil && placeholderQuoted(*tc.Format) {
		problem = "the format command has " + filesPlaceholder + " inside quotes or after a backslash, where the file names would not arrive as one argument each; put it outside the quotes"
	}

	return tc, problem
}

// ansiQuote is the state of placeholderQuoted inside $'...', where a backslash escapes the quote.
const ansiQuote = '$'

// placeholderQuoted reports whether a placeholder of command stands inside quotes ('...', "..." or
// $'...') or after a backslash. formatSteps puts "$@" there, which the shell expands to the file
// names only outside of them: elsewhere it is literal text, or its quotes end the ones around it. It
// reads quotes as bash does, without command substitutions: a placeholder in one that stands inside
// double quotes counts as quoted.
func placeholderQuoted(command string) bool {
	var quote byte // 0 outside quotes, else the quote character or ansiQuote

	for i := 0; i < len(command); i++ {
		if quote != 0 && strings.HasPrefix(command[i:], filesPlaceholder) {
			return true
		}

		switch c := command[i]; {
		case quote == '\'':
			if c == '\'' {
				quote = 0
			}
		case c == '\\':
			if strings.HasPrefix(command[i+1:], filesPlaceholder) {
				return true
			}

			i++ // the next byte is literal
		case quote == '"':
			if c == '"' {
				quote = 0
			}
		case quote == ansiQuote:
			if c == '\'' {
				quote = 0
			}
		case c == '$' && strings.HasPrefix(command[i+1:], "'"):
			quote = ansiQuote
			i++
		case c == '\'' || c == '"':
			quote = c
		}
	}

	return false
}

// planSteps lists what a run does. A check without a command has one skipped step.
func planSteps(tc Toolchain, final bool, changed []string, limit int) []step {
	var steps []step

	for _, command := range tc.Setup {
		steps = append(steps, step{check: checkSetup, command: command, script: command})
	}

	if len(tc.Setup) == 0 {
		steps = append(steps, step{check: checkSetup})
	}

	add := func(check string, command *string, runs bool) {
		s := step{check: check}

		if command != nil {
			s.command = *command

			if runs {
				s.script = *command
			}
		}

		steps = append(steps, s)
	}

	add(checkTest, tc.Test, true)
	add(checkLint, tc.Lint, true)

	if tc.Format != nil && final && len(changed) > 0 {
		steps = append(steps, formatSteps(*tc.Format, changed, limit)...)
	} else {
		add(checkFormat, tc.Format, false)
	}

	if final {
		add(checkCoverage, tc.Coverage, tc.Test != nil)
	}

	return steps
}

// formatSteps are the runs of the format command on files, which are not empty. A file name never
// becomes text of the script: the placeholder becomes "$@", and each run gets files as positional
// parameters, as many as fit with the script into limit bytes, but at least one. A name that starts
// with "-" gets "./" in front, so that no tool takes it for an option.
func formatSteps(command string, files []string, limit int) []step {
	if !strings.Contains(command, filesPlaceholder) {
		return []step{{check: checkFormat, command: command, script: command}}
	}

	script := strings.ReplaceAll(command, filesPlaceholder, `"$@"`)

	var (
		steps []step
		args  []string
		size  = len(script)
	)

	for _, file := range files {
		if strings.HasPrefix(file, "-") {
			file = "./" + file
		}

		if len(args) > 0 && size+1+len(file) > limit {
			steps = append(steps, step{checkFormat, command, script, args})
			args, size = nil, len(script)
		}

		args = append(args, file)
		size += 1 + len(file)
	}

	return append(steps, step{checkFormat, command, script, args})
}

const (
	resultPass    = "pass"
	resultFail    = "fail"
	resultSkipped = "skipped"
	resultPlanned = "planned"
)

var (
	commitPattern = regexp.MustCompile(`\A([0-9a-f]{40}|[0-9a-f]{64})\z`)
	unsafeInName  = regexp.MustCompile(`[^A-Za-z0-9._-]`)

	errInterrupted = errors.New("interrupted")
)

// Verify runs the toolchain on the checkout that contains dir. An error means that there is no
// result: the out directory, git or the cleaning of the tree failed, or ctx ended.
func Verify(ctx context.Context, dir string, in VerifyInput) (*VerifyResult, error) {
	return verify(ctx, dir, in, limits{grace: 10 * time.Second, output: 32 << 20, command: 100_000})
}

// run is the state of one verify call.
type run struct {
	in           VerifyInput
	lim          limits
	bash         string
	tree         *tree
	steps        []step
	evidencePath string
	evidence     *os.File
	result       *VerifyResult
}

func verify(ctx context.Context, dir string, in VerifyInput, lim limits) (*VerifyResult, error) {
	r := &run{in: in, lim: lim, tree: &tree{restored: map[string]bool{}, stray: map[string]bool{}}}
	r.result = &VerifyResult{
		Mode: "baseline", Checks: []CheckResult{}, Failures: []Failure{}, Changed: []string{}, Restored: []string{}, Stray: []string{},
	}

	if in.Base != nil {
		r.result.Mode, r.result.Base = "final", *in.Base
	}

	if _, err := exec.LookPath("git"); err != nil {
		return r.blocked("git was not found: " + err.Error())
	}

	root, err := toplevel(ctx, dir)

	switch {
	case errors.Is(err, projcfg.ErrNotRepo):
		return r.blocked(err.Error())
	case err != nil:
		return nil, err
	}

	r.result.Root, r.tree.root = root, root
	lookup := projcfg.ExecGit{Bin: "git"}

	if !in.DryRun {
		if problem, err := r.prepareOut(ctx, lookup); err != nil || problem != "" {
			return r.stop(problem, err)
		}
	}

	if problem, err := r.prepare(ctx, lookup); err != nil || problem != "" {
		return r.stop(problem, err)
	}

	if in.DryRun {
		return r.plan(), nil
	}

	if err := r.execute(ctx); err != nil {
		return nil, err
	}

	r.result.Restored, r.result.Stray = sortedKeys(r.tree.restored), sortedKeys(r.tree.stray)
	r.result.Status = "green"

	if len(r.result.Failures) > 0 {
		r.result.Status = "red"
	}

	return r.save()
}

func (r *run) stop(problem string, err error) (*VerifyResult, error) {
	if err != nil {
		return nil, err
	}

	return r.blocked(problem)
}

// blocked ends a call that ran nothing.
func (r *run) blocked(detail string) (*VerifyResult, error) {
	r.result.Status, r.result.Detail = "blocked", detail

	return r.save()
}

// save writes the result file, unless the run has none.
func (r *run) save() (*VerifyResult, error) {
	if r.result.Result == "" {
		return r.result, nil
	}

	data, err := EncodeJSON(r.result)
	if err == nil {
		err = config.WriteFileAtomic(r.result.Result, data)
	}

	if err != nil {
		return nil, fmt.Errorf("write the result file: %w", err)
	}

	return r.result, nil
}

// prepareOut creates the out directory and removes the files of an earlier run with the same names:
// an old result must not be taken for that of a run that died. The problem is an out directory in
// the checkout that git does not ignore, whose files would count as strays.
func (r *run) prepareOut(ctx context.Context, lookup projcfg.ExecGit) (problem string, err error) {
	common, err := lookup.CommonDir(ctx, r.tree.root)
	if err != nil {
		return "", err
	}

	out := r.in.Out
	if out == "" {
		out = outDir(common)
	}

	failed := func(err error) (string, error) {
		return "", fmt.Errorf("prepare the out directory %s (name another one with out): %w", out, err)
	}

	if err := os.MkdirAll(out, 0o700); err != nil {
		return failed(err)
	}

	resolved, err := filepath.EvalSymlinks(out)
	if err != nil {
		return failed(err)
	}

	name := outName(r.in.Branch, r.in.Label)
	result := filepath.Join(resolved, "verify-"+name+".json")
	evidence := filepath.Join(resolved, "verify-"+name+".txt")
	stray := filepath.Join(resolved, "stray-"+name)

	if inside(r.tree.root, resolved) && !inside(common, resolved) {
		// The stray directory does not exist yet, and a rule may name directories only.
		for _, path := range []string{result, evidence, stray + "/"} {
			ok, err := ignored(ctx, r.tree.root, path)
			if err != nil {
				return failed(err)
			}

			if !ok {
				return fmt.Sprintf("the out directory %s is in the checkout, so git must ignore it", out), nil
			}
		}
	}

	for _, path := range []string{result, evidence} {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return failed(err)
		}
	}

	if err := os.RemoveAll(stray); err != nil {
		return failed(err)
	}

	r.result.Result, r.evidencePath, r.tree.strayDir = result, evidence, stray

	return "", nil
}

// outName is the part that the names of a branch, or of a branch and a label, have in the names of
// the files of a run. The out directory belongs to all worktrees, and the readable part is the same
// for "feature/x" and "feature_x" or for ("a", "b-c") and ("a-b", "c"), so the start of a hash of the
// exact names follows it: one run never removes the files of another.
func outName(names ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(names, "\x00")))

	return unsafeInName.ReplaceAllString(strings.Join(names, "-"), "_") + "-" + hex.EncodeToString(sum[:4])
}

// outDir is where the session commands write by default, next to the out files of the daemon.
func outDir(common string) string {
	return filepath.Join(common, "aidevassist", "out")
}

func inside(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)

	return err == nil && filepath.IsLocal(rel)
}

// prepare checks everything a run needs and plans its steps. The first problem blocks the run.
func (r *run) prepare(ctx context.Context, lookup projcfg.ExecGit) (problem string, err error) {
	if r.bash, err = exec.LookPath("bash"); err != nil {
		return "bash was not found: " + err.Error(), nil //nolint:nilerr // a missing bash is the problem the result reports, not a failure of the run
	}

	problem, err = r.tree.start(ctx, lookup, r.in.Branch)
	r.result.Head = r.tree.head

	if err != nil || problem != "" {
		return problem, err
	}

	tc, problem := resolveToolchain(r.in)
	if problem != "" {
		return problem, nil
	}

	final := r.in.Base != nil
	if final {
		if problem, err := r.checkBase(ctx, *r.in.Base); err != nil || problem != "" {
			return problem, err
		}

		if r.result.Changed, err = changedFiles(ctx, r.tree.root, *r.in.Base, r.tree.head); err != nil {
			return "", err
		}
	}

	r.steps = planSteps(tc, final, r.result.Changed, r.lim.command)

	return "", nil
}

// wrongBranch is the problem of a checkout that has branch, empty for none, checked out instead of want.
func wrongBranch(branch, want string) string {
	if branch == "" {
		return fmt.Sprintf("no branch is checked out, want %q", want)
	}

	return fmt.Sprintf("the branch %q is checked out, not %q", branch, want)
}

// notClean is the problem of a tree with changes; changes is not empty.
func notClean(changes []change) string {
	return fmt.Sprintf("the tree is not clean: %d entries, the first is %q", len(changes), changes[0].path)
}

func (r *run) checkBase(ctx context.Context, base string) (problem string, err error) {
	if !commitPattern.MatchString(base) {
		return fmt.Sprintf("base must be a full commit id, got %q", base), nil
	}

	out, err := git(ctx, r.tree.root, "", "rev-parse", "--verify", "--quiet", base+"^{commit}")

	// git answered: with an exit code that it knows no such commit, or with another name for it.
	if exitCode(err) >= 0 || (err == nil && strings.TrimSpace(out) != base) {
		return fmt.Sprintf("base %s is no commit of this repository", base), nil
	}

	if err != nil {
		return "", err
	}

	ancestor, err := gitSays(ctx, r.tree.root, "merge-base", "--is-ancestor", base, r.tree.head)
	if err == nil && !ancestor {
		return fmt.Sprintf("base %s is no ancestor of HEAD", base), nil
	}

	return "", err
}

// plan is the result of a dry run.
func (r *run) plan() *VerifyResult {
	r.result.Status = "dry_run"

	for _, s := range r.steps {
		check := CheckResult{Name: s.check, Command: s.command, Result: resultPlanned}
		if s.script == "" {
			check.Result = resultSkipped
		}

		r.result.Checks = append(r.result.Checks, check)
	}

	return r.result
}

// execute runs the steps and records them in the evidence file.
func (r *run) execute(ctx context.Context) error {
	file, err := os.OpenFile(r.evidencePath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create the evidence file (name another directory with out): %w", err)
	}
	defer file.Close() // a second time after success; an error on the way has its own message

	r.evidence, r.result.Evidence = file, r.evidencePath

	if r.in.Base != nil {
		r.result.Coverage = noCoverage("the coverage check did not run")
	}

	var planned strings.Builder

	for _, s := range r.steps {
		if s.script != "" {
			fmt.Fprintf(&planned, "# %s: %s\n", s.check, strings.ReplaceAll(s.command, "\n", "\n#   "))
		}
	}

	if _, err := fmt.Fprintln(file, planned.String()); err != nil {
		return fmt.Errorf("write the evidence file: %w", err)
	}

	stopped := false

	for _, s := range r.steps {
		if s.script == "" || stopped {
			r.result.Checks = append(r.result.Checks, CheckResult{Name: s.check, Command: s.command, Result: resultSkipped})

			continue
		}

		if ctx.Err() != nil {
			return errInterrupted
		}

		if stopped, err = r.runStep(ctx, s); err != nil {
			return err
		}
	}

	if ctx.Err() != nil {
		return errInterrupted
	}

	if err := file.Close(); err != nil {
		return fmt.Errorf("write the evidence file: %w", err)
	}

	return nil
}

// runStep runs one command, cleans the tree and records the check. It reports whether the rest of
// the run is skipped.
func (r *run) runStep(ctx context.Context, s step) (stopped bool, err error) {
	var (
		before fs.FileInfo
		lines  map[string][]int
	)

	if s.check == checkCoverage && r.in.CoverageReport != "" {
		if lines, err = changedLines(ctx, r.tree.root, r.result.Base, r.tree.head); err != nil {
			return false, err
		}

		before = statReport(r.tree.root, r.in.CoverageReport)
	}

	timeout := int64(defaultTimeoutMs)
	if r.in.TimeoutMs != nil {
		timeout = *r.in.TimeoutMs
	}

	if err := r.tree.remember(context.WithoutCancel(ctx)); err != nil {
		return false, err
	}

	res, runErr := runCommand(ctx, r.bash, r.tree.root, s.script, time.Duration(timeout)*time.Millisecond, r.lim, r.evidence, s.args...)

	// Before the tree is cleaned: a report git does not ignore is a stray.
	if s.check == checkCoverage {
		r.result.Coverage = readCoverage(r.tree.root, r.in.CoverageReport, before, r.result.Changed, lines)
	}

	restored, moved, err := r.tree.clean(context.WithoutCancel(ctx))
	if err != nil {
		return false, errors.Join(runErr, fmt.Errorf("clean the checkout %s, whose tree may be changed: %w", r.tree.root, err))
	}

	switch {
	case runErr != nil:
		return false, runErr
	case res.interrupted && moved:
		return false, fmt.Errorf("%w; the command moved HEAD, switched the branch or left a merge, cherry-pick or revert open, so the tree of %s was left as it is", errInterrupted, r.tree.root)
	case res.interrupted:
		return false, errInterrupted
	}

	failures := r.judge(s, res, timeout, restored, moved)
	check := CheckResult{Name: s.check, Command: s.command, Exit: res.exit, Result: resultPass, Ms: res.ms, TimedOut: res.timedOut}

	if len(failures) > 0 {
		check.Result = resultFail
	}

	r.result.Checks = append(r.result.Checks, check)
	r.result.Failures = append(r.result.Failures, failures...)

	return moved || (s.check == checkSetup && len(failures) > 0), nil
}

// judge returns why the check of a step failed.
func (r *run) judge(s step, res commandResult, timeout int64, restored []string, moved bool) []Failure {
	var failures []Failure

	fail := func(file, detail, tail string) {
		failures = append(failures, Failure{Check: s.check, File: file, Detail: detail, Tail: tail})
	}

	switch {
	case res.err != nil:
		fail("", res.err.Error(), res.tail)
	case res.timedOut:
		fail("", fmt.Sprintf("timed out after %d ms", timeout), res.tail)
	case *res.exit != 0:
		fail("", fmt.Sprintf("exit %d", *res.exit), res.tail)
	}

	if moved {
		fail("", "moved HEAD, switched the branch or left a merge, cherry-pick or revert open; the tree was left as it is", "")
	}

	// A setup command may rewrite a lockfile.
	if s.check != checkSetup {
		for _, file := range restored {
			fail(file, "modified a tracked file", "")
		}
	}

	if s.check == checkCoverage {
		minPercent := defaultMinPercent
		if r.in.MinPercent != nil {
			minPercent = *r.in.MinPercent
		}

		failures = append(failures, lowCoverage(r.result.Coverage, minPercent)...)
	}

	return failures
}
