package flow

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const maxReportBytes = 64 << 20

// span is a range of lines that count as code; lcov reports single lines.
type span struct {
	from, to int
	ran      bool
}

func noCoverage(note string) *CoverageResult {
	return &CoverageResult{Report: "none", Note: note, Files: []FileCoverage{}, Unreported: []string{}}
}

// statReport describes the report before the coverage command runs; nil when there is none.
func statReport(root, report string) fs.FileInfo {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil // readCoverage meets the same error and reports it
	}
	defer func() { _ = dir.Close() }() // opened for reading only

	info, err := dir.Stat(report)
	if err != nil {
		return nil
	}

	return info
}

// readCoverage compares the report with the changed lines of the changed files. before describes the
// report as it was before the command. A report that cannot be used gives a note, not a failure.
func readCoverage(root, report string, before fs.FileInfo, changed []string, lines map[string][]int) *CoverageResult {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return noCoverage(err.Error())
	}
	defer func() { _ = dir.Close() }() // opened for reading only

	data, err := readReport(dir, report, before)
	if err != nil {
		return noCoverage(err.Error())
	}

	kind, spans, err := parseReport(string(data))
	if err != nil {
		return noCoverage(err.Error())
	}

	files := map[string][]span{} // by path in the checkout

	if kind == "go" {
		for _, file := range changed {
			if found, ok := spans[goName(dir, file)]; ok {
				files[file] = found
			}
		}
	} else {
		for name, found := range spans {
			if file, ok := lcovFile(dir, root, path.Dir(filepath.ToSlash(report)), name); ok {
				files[file] = append(files[file], found...)
			}
		}
	}

	res := &CoverageResult{Report: kind, Files: []FileCoverage{}, Unreported: []string{}}

	for _, file := range changed {
		found, ok := files[file]
		if !ok {
			res.Unreported = append(res.Unreported, file)

			continue
		}

		code, covered := measure(found, lines[file])

		percent := 100
		if code > 0 {
			percent = covered * 100 / code
		}

		res.Files = append(res.Files, FileCoverage{File: file, Lines: code, Covered: covered, Percent: percent})
	}

	return res
}

// readReport reads the report inside the checkout. The root refuses links that lead out of it.
func readReport(dir *os.Root, report string, before fs.FileInfo) ([]byte, error) {
	if report == "" {
		return nil, errors.New("no coverage_report was given")
	}

	info, err := dir.Stat(report)
	if err != nil {
		return nil, fmt.Errorf("the coverage report cannot be read: %w", err)
	}

	switch {
	case !info.Mode().IsRegular(): // opening a FIFO would block
		return nil, errors.New("the coverage report is not a regular file")
	case before != nil && os.SameFile(before, info) && before.Size() == info.Size() && before.ModTime().Equal(info.ModTime()):
		return nil, errors.New("the coverage command did not write the coverage report; it is from an earlier run")
	case info.Size() > maxReportBytes:
		return nil, errors.New("the coverage report is larger than 64 MiB")
	}

	f, err := dir.Open(report)
	if err != nil {
		return nil, fmt.Errorf("the coverage report cannot be read: %w", err)
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxReportBytes+1))
	if err != nil {
		return nil, fmt.Errorf("the coverage report cannot be read: %w", err)
	}

	if len(data) > maxReportBytes {
		return nil, errors.New("the coverage report is larger than 64 MiB")
	}

	return data, nil
}

// parseReport recognizes the format and returns the spans by the name the report uses. A file
// without code has an entry too: the report knows it.
func parseReport(text string) (kind string, spans map[string][]span, err error) {
	switch {
	case strings.HasPrefix(strings.TrimLeft(text, "\r\n\t "), "mode:"):
		spans, err = parseGoProfile(text)

		return "go", spans, err
	case strings.HasPrefix(text, "SF:") || strings.Contains(text, "\nSF:"):
		spans, err = parseLcov(text)

		return "lcov", spans, err
	default:
		return "", nil, errors.New("the coverage report is neither lcov nor a Go cover profile")
	}
}

func parseLcov(text string) (map[string][]span, error) {
	var (
		spans  = map[string][]span{}
		name   string // of the open record
		number int
	)

	malformed := func() error { return fmt.Errorf("the coverage report is malformed: lcov, line %d", number) }

	for record := range strings.SplitSeq(text, "\n") {
		number++

		record = strings.TrimSuffix(record, "\r")

		switch {
		case strings.HasPrefix(record, "SF:"):
			if name != "" || record == "SF:" {
				return nil, malformed()
			}

			name = strings.TrimPrefix(record, "SF:")
			if _, ok := spans[name]; !ok {
				spans[name] = []span{}
			}
		case strings.HasPrefix(record, "DA:"):
			fields := strings.Split(strings.TrimPrefix(record, "DA:"), ",")
			if name == "" || len(fields) < 2 {
				return nil, malformed()
			}

			at, lineErr := strconv.Atoi(fields[0])
			hits, hitsErr := strconv.ParseInt(fields[1], 10, 64)

			// A count beyond an integer is returned as the largest one of its sign.
			if lineErr != nil || (hitsErr != nil && !errors.Is(hitsErr, strconv.ErrRange)) {
				return nil, malformed()
			}

			spans[name] = append(spans[name], span{from: at, to: at, ran: hits > 0})
		case record == "end_of_record":
			if name == "" {
				return nil, malformed()
			}

			name = ""
		}
	}

	if name != "" {
		return nil, malformed()
	}

	return spans, nil
}

var goBlock = regexp.MustCompile(`^(.+):([0-9]+)\.[0-9]+,([0-9]+)\.[0-9]+ ([0-9]+) ([0-9]+)$`)

func parseGoProfile(text string) (map[string][]span, error) {
	var (
		spans  = map[string][]span{}
		number int
	)

	malformed := func() error { return fmt.Errorf("the coverage report is malformed: Go cover profile, line %d", number) }

	for record := range strings.SplitSeq(text, "\n") {
		number++

		record = strings.TrimSpace(record)
		if record == "" || strings.HasPrefix(record, "mode:") {
			continue
		}

		m := goBlock.FindStringSubmatch(record)
		if m == nil {
			return nil, malformed()
		}

		from, fromErr := strconv.Atoi(m[2])
		to, toErr := strconv.Atoi(m[3])

		if fromErr != nil || toErr != nil || to < from {
			return nil, malformed()
		}

		if _, ok := spans[m[1]]; !ok {
			spans[m[1]] = []span{}
		}

		// A block without statements is no code. The counts are digits; they may exceed an integer.
		if strings.Trim(m[4], "0") != "" {
			spans[m[1]] = append(spans[m[1]], span{from: from, to: to, ran: strings.Trim(m[5], "0") != ""})
		}
	}

	return spans, nil
}

// measure counts the lines that are code and those of them that ran. lines is in ascending order.
func measure(spans []span, lines []int) (code, covered int) {
	ran := map[int]bool{}

	for _, s := range spans {
		i, _ := slices.BinarySearch(lines, s.from)
		for ; i < len(lines) && lines[i] <= s.to; i++ {
			ran[lines[i]] = ran[lines[i]] || s.ran
		}
	}

	for _, r := range ran {
		if r {
			covered++
		}
	}

	return len(ran), covered
}

// lcovFile returns the path in the checkout of a name in an lcov report. The packages of a monorepo
// write names relative to themselves, so a relative name is looked up from the directory of the
// report upwards.
func lcovFile(dir *os.Root, root, reportDir, name string) (string, bool) {
	if filepath.IsAbs(name) {
		rel, err := filepath.Rel(root, name)

		return filepath.ToSlash(rel), err == nil && filepath.IsLocal(rel)
	}

	for d := reportDir; ; d = path.Dir(d) {
		file := path.Join(d, filepath.ToSlash(name))

		if filepath.IsLocal(file) {
			if info, err := dir.Stat(file); err == nil && info.Mode().IsRegular() {
				return file, true
			}
		}

		if d == "." {
			return "", false
		}
	}
}

// goName returns the name a Go cover profile uses for file: its import path. It is empty when no
// go.mod up to the root names a module.
func goName(dir *os.Root, file string) string {
	for d := path.Dir(file); ; d = path.Dir(d) {
		mod := path.Join(d, "go.mod")

		if info, err := dir.Stat(mod); err == nil && info.Mode().IsRegular() {
			data, err := dir.ReadFile(mod)
			module := modulePath(string(data))

			if err != nil || module == "" {
				return ""
			}

			if d != "." {
				file = strings.TrimPrefix(file, d+"/")
			}

			return module + "/" + file
		}

		if d == "." {
			return ""
		}
	}
}

// modulePath reads the module directive of a go.mod.
func modulePath(text string) string {
	for directive := range strings.SplitSeq(text, "\n") {
		directive, _, _ = strings.Cut(directive, "//")

		fields := strings.Fields(directive)
		if len(fields) != 2 || fields[0] != "module" {
			continue
		}

		if unquoted, err := strconv.Unquote(fields[1]); err == nil {
			return unquoted
		}

		return fields[1]
	}

	return ""
}

// lowCoverage returns a failure for each file whose changed lines ran too rarely.
func lowCoverage(c *CoverageResult, minPercent int) []Failure {
	var failures []Failure

	for _, f := range c.Files {
		if f.Covered*100 < minPercent*f.Lines {
			failures = append(failures, Failure{
				Check: checkCoverage, File: f.File,
				Detail: fmt.Sprintf("%d %% of %d changed lines ran, %d %% are needed", f.Percent, f.Lines, minPercent),
			})
		}
	}

	return failures
}
