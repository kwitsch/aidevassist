package flow

import (
	"fmt"
	"regexp"
	"strings"
)

// fileNote is the note after a file name, such as "(lines 10-20)".
var fileNote = regexp.MustCompile(`\s*\([^)]*\)\s*$`)

// assignWaves sets the wave of every task, which must be sorted by id, and returns the ids per
// wave and a finding for each task that has to wait for all earlier ones.
//
// It gives the waves of taskflow's implement script: a wave depends only on the highest wave among
// the dependencies, so one pass that remembers it per file and per name is enough.
func assignWaves(tasks []Task, line int) ([][]int, []Finding) {
	var (
		waves    = [][]int{}
		findings []Finding
		byFile   = map[string]int{} // highest wave of the earlier tasks that name the file
		byName   = map[string]int{} // highest wave of the earlier tasks that produce the name
	)

	for i := range tasks {
		t := &tasks[i]
		dep := 0

		for _, file := range t.Files {
			dep = max(dep, byFile[normalizeFile(file)])
		}

		var unknown []string

		for _, name := range t.Consumes {
			wave, ok := byName[name]
			if !ok {
				unknown = append(unknown, fmt.Sprintf("%q", name))
			}

			dep = max(dep, wave)
		}

		if reason := serializedReason(len(t.Files) == 0, unknown); reason != "" {
			dep = len(waves)
			findings = append(findings, Finding{
				Severity: severityMinor,
				Check:    "serialized",
				Detail:   fmt.Sprintf("task %d waits for all earlier tasks: %s", t.ID, reason),
				Line:     line,
			})
		}

		t.Wave = dep + 1
		if t.Wave > len(waves) {
			waves = append(waves, nil)
		}

		waves[dep] = append(waves[dep], t.ID)

		// Recorded last, so that a task cannot satisfy its own consumes.
		for _, file := range t.Files {
			name := normalizeFile(file)
			byFile[name] = max(byFile[name], t.Wave)
		}

		for _, name := range t.Produces {
			byName[name] = max(byName[name], t.Wave)
		}
	}

	return waves, findings
}

// serializedReason says why a task has to wait for all earlier ones, or "" when it does not.
func serializedReason(noFiles bool, unknown []string) string {
	var reasons []string

	if noFiles {
		reasons = append(reasons, "it has no files")
	}

	if len(unknown) > 0 {
		reasons = append(reasons, "no earlier task produces "+strings.Join(unknown, ", "))
	}

	return strings.Join(reasons, "; ")
}

// normalizeFile drops one trailing note in parentheses, as the implement script does.
func normalizeFile(entry string) string {
	return strings.TrimSpace(fileNote.ReplaceAllString(entry, ""))
}
