package flow

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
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
