package flow

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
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
	command string // as the toolchain has it
	script  string // what bash runs; empty: the check is skipped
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

	return tc, problem
}

// planSteps lists what a run does. A check without a command has one skipped step.
func planSteps(tc Toolchain, final bool, changed []string, limit int) []step {
	var steps []step

	for _, command := range tc.Setup {
		steps = append(steps, step{checkSetup, command, command})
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
		for _, script := range formatScripts(*tc.Format, changed, limit) {
			steps = append(steps, step{checkFormat, *tc.Format, script})
		}
	} else {
		add(checkFormat, tc.Format, false)
	}

	if final {
		add(checkCoverage, tc.Coverage, tc.Test != nil)
	}

	return steps
}

// formatScripts puts the files into the format command. A command gets as many files as fit into
// limit bytes, but at least one.
func formatScripts(command string, files []string, limit int) []string {
	places := strings.Count(command, filesPlaceholder)
	if places == 0 {
		return []string{command}
	}

	var (
		scripts []string
		list    string
	)

	for _, file := range files {
		quoted := shellQuote(file)

		if list == "" {
			list = quoted

			continue
		}

		if len(command)+places*(len(list)+1+len(quoted)-len(filesPlaceholder)) > limit {
			scripts = append(scripts, strings.ReplaceAll(command, filesPlaceholder, list))
			list = quoted

			continue
		}

		list += " " + quoted
	}

	return append(scripts, strings.ReplaceAll(command, filesPlaceholder, list))
}

// shellQuote quotes path as one argument that no tool takes for an option.
func shellQuote(path string) string {
	if strings.HasPrefix(path, "-") {
		path = "./" + path
	}

	return "'" + strings.ReplaceAll(path, "'", `'\''`) + "'"
}
