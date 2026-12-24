// Package flow holds the session commands of `aidevassist flow`: deterministic steps of a
// build-task run that a session starts through its Bash tool. They need no daemon; only ci asks it
// one optional question per failed job.
package flow

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// maxPlanBytes bounds the plan file.
const maxPlanBytes = 4 << 20

const (
	severityBlocking = "blocking"
	severityMinor    = "minor"
)

// The sections the command reads.
const (
	constraintsHeading = "## Global Constraints"
	toolchainHeading   = "## Verification toolchain"
	tasksHeading       = "## Machine-readable tasks"
	taskPrefix         = "### Task "
)

var (
	toolchainNames = []string{"Setup", "Test", "Lint", "Format check", "Coverage"}
	complexities   = []string{"trivial", "standard", "complex"}
	placeholders   = []string{"TBD", "TODO", "similar to Task"}

	toolchainLine = regexp.MustCompile(`^\s{0,3}[-*+]\s+(Setup|Test|Lint|Format check|Coverage):\s*(.*)$`)
	taskHeading   = regexp.MustCompile(`^### Task ([1-9][0-9]*):\s+\S`)
)

// Plan is the output of plan_load.
type Plan struct {
	Status      string    `json:"status"` // "ok" or "invalid"
	Plan        string    `json:"plan"`
	SHA256      string    `json:"sha256"`
	Bytes       int       `json:"bytes"`
	Constraints string    `json:"constraints"`
	Toolchain   Toolchain `json:"toolchain"`
	Tasks       []Task    `json:"tasks"`
	Waves       [][]int   `json:"waves"`
	Findings    []Finding `json:"findings"`
}

// Toolchain holds the check commands of a plan; a line that says none is nil (Setup: empty).
type Toolchain struct {
	Setup    []string `json:"setup"`
	Test     *string  `json:"test"`
	Lint     *string  `json:"lint"`
	Format   *string  `json:"format"`
	Coverage *string  `json:"coverage"`
}

// toolchainKeys are the keys of a toolchain object. A caller has to name all of them, so that a
// forgotten one is an error and never a check that is silently skipped.
var toolchainKeys = []string{"setup", "test", "lint", "format", "coverage"}

// UnmarshalJSON reads a toolchain of a caller strictly: exactly the five keys, whose values may be
// null. A decoder does not pass DisallowUnknownFields on to a custom unmarshaler.
func (t *Toolchain) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return fmt.Errorf("toolchain: %w", err)
	}

	for _, key := range toolchainKeys {
		if _, ok := fields[key]; !ok {
			return fmt.Errorf("toolchain: the key %q is missing", key)
		}
	}

	for key := range fields {
		if !slices.Contains(toolchainKeys, key) {
			return fmt.Errorf("toolchain: unknown key %q", key)
		}
	}

	type plain Toolchain

	var p plain
	if err := json.Unmarshal(data, &p); err != nil {
		return fmt.Errorf("toolchain: %w", err)
	}

	*t = Toolchain(p)

	return nil
}

// Task is one entry of the plan's task block with its computed wave.
type Task struct {
	ID         int      `json:"id"`
	Title      string   `json:"title"`
	Files      []string `json:"files"`
	Consumes   []string `json:"consumes"`
	Produces   []string `json:"produces"`
	Complexity string   `json:"complexity"`
	Wave       int      `json:"wave"`
}

// Finding is one problem of the plan.
type Finding struct {
	Severity string `json:"severity"` // "blocking" or "minor"
	Check    string `json:"check"`
	Detail   string `json:"detail"`
	Line     int    `json:"line,omitempty"` // 1-based
}

// LoadPlan reads and checks the plan file at path. An error means that the file could not be
// read; problems of the plan itself are findings.
func LoadPlan(path string) (*Plan, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("read the plan: %w", err)
	}

	// Opening a FIFO would block forever.
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("read the plan: %s is not a regular file", path)
	}

	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read the plan: %w", err)
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxPlanBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read the plan: %w", err)
	}

	if len(data) > maxPlanBytes {
		return nil, errors.New("the plan is larger than 4 MiB")
	}

	if !utf8.Valid(data) {
		return nil, errors.New("the plan is not valid UTF-8")
	}

	return parsePlan(path, data), nil
}

// parsePlan does the work on the bytes read; tests use it for inline plans.
func parsePlan(path string, data []byte) *Plan {
	text := string(data)
	lines, blocks := scan(text)
	sum := sha256.Sum256(data)

	p := &Plan{
		Status:    "ok",
		Plan:      path,
		SHA256:    hex.EncodeToString(sum[:]),
		Bytes:     len(data),
		Toolchain: Toolchain{Setup: []string{}},
		Tasks:     []Task{},
		Waves:     [][]int{},
		Findings:  []Finding{},
	}

	p.readConstraints(text, lines)
	p.readToolchain(lines)
	p.readTasks(lines, blocks)
	p.findPlaceholders(lines)

	if slices.ContainsFunc(p.Findings, func(f Finding) bool { return f.Severity == severityBlocking }) {
		p.Status = "invalid"
	}

	return p
}

// add appends a finding; line is 1-based, 0 when there is none.
func (p *Plan) add(severity, check string, line int, format string, args ...any) {
	p.Findings = append(p.Findings, Finding{Severity: severity, Check: check, Detail: fmt.Sprintf(format, args...), Line: line})
}

func (p *Plan) readConstraints(text string, lines []line) {
	sec, ok := findSection(lines, constraintsHeading)
	if !ok {
		p.add(severityBlocking, "constraints", 0, "the section %q is missing", constraintsHeading)

		return
	}

	offset := func(i int) int {
		if i < len(lines) {
			return lines[i].start
		}

		return len(text)
	}

	p.Constraints = text[offset(sec.heading+1):offset(sec.end)]
}

// readToolchain reads the five lines of the toolchain section. The first line of a name counts. The
// lines end at the first "### " heading: a task has its own "- Test:" line.
func (p *Plan) readToolchain(lines []line) {
	sec, ok := findSection(lines, toolchainHeading)
	if !ok {
		p.add(severityBlocking, "toolchain", 0, "the section %q is missing", toolchainHeading)

		return
	}

	type entry struct {
		line     int
		commands []string
	}

	var (
		entries  = map[string]entry{}
		seen     = map[string]int{}
		problems []Finding
	)

	for i := sec.heading + 1; i < sec.end; i++ {
		if !lines[i].fenced && strings.HasPrefix(lines[i].text, "### ") {
			break
		}

		m := toolchainLine.FindStringSubmatch(lines[i].text)
		if lines[i].fenced || m == nil {
			continue
		}

		name := m[1]
		seen[name]++

		if seen[name] > 1 {
			if seen[name] == 2 {
				problems = append(problems, Finding{severityBlocking, "toolchain", fmt.Sprintf("the line %q occurs more than once; the first counts", name), i + 1})
			}

			continue
		}

		commands, problem := toolchainCommands(name, m[2])
		if problem != "" {
			problems = append(problems, Finding{severityBlocking, "toolchain", problem, i + 1})
		}

		entries[name] = entry{line: i + 1, commands: commands}
	}

	for _, name := range toolchainNames {
		if seen[name] == 0 {
			p.add(severityBlocking, "toolchain", sec.heading+1, "the line %q is missing", name)
		}
	}

	p.Findings = append(p.Findings, problems...)

	first := func(name string) *string {
		if commands := entries[name].commands; len(commands) > 0 {
			return &commands[0]
		}

		return nil
	}

	p.Toolchain.Setup = append(p.Toolchain.Setup, entries["Setup"].commands...)
	p.Toolchain.Test = first("Test")
	p.Toolchain.Lint = first("Lint")
	p.Toolchain.Format = first("Format check")
	p.Toolchain.Coverage = first("Coverage")

	if format := p.Toolchain.Format; format != nil && !strings.Contains(*format, "<files>") {
		p.add(severityMinor, "format_files", entries["Format check"].line, "the format command has no <files> placeholder, so it runs on the whole repository")
	}
}

// toolchainCommands returns the commands in the value of a toolchain line, none for a line that says
// none, and the problem of the line. Text outside the code spans is a note.
func toolchainCommands(name, value string) (commands []string, problem string) {
	if words := strings.Fields(value); len(words) > 0 && strings.TrimRight(words[0], ",;.:") == "none" {
		return nil, ""
	}

	spans := codeSpans(value)

	switch {
	case len(spans) == 0:
		return nil, fmt.Sprintf("the line %q is neither none nor holds a command in backticks", name)
	case spans[0] == "none":
		return nil, ""
	case len(spans) > 1 && name != "Setup":
		return spans, fmt.Sprintf("the line %q holds %d commands; only Setup may hold more than one", name, len(spans))
	default:
		return spans, ""
	}
}

// readTasks reads the task block, compares it with the task headings and computes the waves.
func (p *Plan) readTasks(lines []line, blocks []block) {
	sec, ok := findSection(lines, tasksHeading)
	if !ok {
		p.add(severityBlocking, "tasks_block", 0, "the section %q is missing", tasksHeading)

		return
	}

	i := slices.IndexFunc(blocks, func(b block) bool {
		words := strings.Fields(b.info)

		return b.line > sec.heading+1 && b.line <= sec.end && len(words) > 0 && words[0] == "json"
	})
	if i < 0 {
		p.add(severityBlocking, "tasks_block", sec.heading+1, "the section %q has no fenced json block", tasksHeading)

		return
	}

	var (
		at       = blocks[i].line
		elements []json.RawMessage
	)

	if err := json.Unmarshal([]byte(blocks[i].body), &elements); err != nil {
		p.add(severityBlocking, "tasks_block", at, "the task block is no JSON array: %v", err)

		return
	}

	if len(elements) == 0 {
		detail := "the task block is empty"
		if elements == nil {
			detail = "the task block is no JSON array: it is null"
		}

		p.add(severityBlocking, "tasks_block", at, "%s", detail)

		return
	}

	tasks, findings := decodeTasks(elements, at)
	p.Tasks = tasks
	p.Findings = append(p.Findings, findings...)
	p.checkHeadings(lines, at)

	waves, serialized := assignWaves(p.Tasks, at)
	p.Waves = waves
	p.Findings = append(p.Findings, serialized...)
}

// decodeTasks returns the tasks with a usable id, sorted by id and without repeated ids, and the
// findings of task_fields followed by those of task_ids. line is the line of the block.
func decodeTasks(elements []json.RawMessage, line int) ([]Task, []Finding) {
	var (
		tasks         = []Task{}
		seen          = map[int]int{}
		fields, idErr []Finding
	)

	for i, raw := range elements {
		name := fmt.Sprintf("the task at position %d", i+1)

		// A map keeps null and wrong types visible and matches keys by exact case.
		var element map[string]any
		if err := json.Unmarshal(raw, &element); err != nil || element == nil {
			fields = append(fields, Finding{severityBlocking, "task_fields", name + " is no object", line})

			continue
		}

		id, usable := taskID(element["id"])
		if usable {
			name = fmt.Sprintf("task %d", id)
		}

		task, problems := decodeTask(element)
		for _, problem := range problems {
			fields = append(fields, Finding{severityBlocking, "task_fields", name + ": " + problem, line})
		}

		if _, present := element["id"]; !present {
			continue
		}

		if !usable {
			idErr = append(idErr, Finding{severityBlocking, "task_ids", name + ": the id is no whole number from 1 to 2^53", line})

			continue
		}

		seen[id]++

		switch seen[id] {
		case 1:
			task.ID = id
			tasks = append(tasks, task)
		case 2:
			idErr = append(idErr, Finding{severityBlocking, "task_ids", name + ": the id occurs more than once", line})
		}
	}

	slices.SortFunc(tasks, func(a, b Task) int { return cmp.Compare(a.ID, b.ID) })

	return tasks, append(fields, idErr...)
}

// taskID accepts whole numbers from 1 to 2^53, the range a JSON number holds exactly.
func taskID(value any) (int, bool) {
	n, ok := value.(float64)
	if !ok || n < 1 || n > 1<<53 || n != math.Trunc(n) {
		return 0, false
	}

	return int(n), true
}

// decodeTask reads the fields of one task except the value of the id. A field that cannot be read is
// empty and has a problem.
func decodeTask(element map[string]any) (Task, []string) {
	var problems []string

	present := func(key string) bool {
		_, ok := element[key]
		if !ok {
			problems = append(problems, fmt.Sprintf("the field %q is missing", key))
		}

		return ok
	}

	text := func(key string) string {
		s, ok := element[key].(string)
		if present(key) && !ok {
			problems = append(problems, fmt.Sprintf("the field %q is no string", key))
		}

		return s
	}

	list := func(key string) []string {
		if !present(key) {
			return []string{}
		}

		values, ok := stringList(element[key])
		if !ok {
			problems = append(problems, fmt.Sprintf("the field %q is no array of strings", key))
		}

		return values
	}

	present("id")

	task := Task{Title: text("title"), Files: list("files"), Consumes: list("consumes"), Produces: list("produces"), Complexity: text("complexity")}

	if _, ok := element["complexity"].(string); ok && !slices.Contains(complexities, task.Complexity) {
		problems = append(problems, fmt.Sprintf("the complexity %q is not trivial, standard or complex", task.Complexity))
	}

	return task, problems
}

// stringList returns an empty list and false when value is not an array of strings.
func stringList(value any) ([]string, bool) {
	values, ok := value.([]any)
	if !ok {
		return []string{}, false
	}

	out := make([]string, 0, len(values))

	for _, v := range values {
		s, ok := v.(string)
		if !ok {
			return []string{}, false
		}

		out = append(out, s)
	}

	return out, true
}

// checkHeadings compares the task headings with the ids of the block that starts at line block.
func (p *Plan) checkHeadings(lines []line, block int) {
	ids := map[int]bool{}
	for _, t := range p.Tasks {
		ids[t.ID] = true
	}

	seen := map[int]int{}

	for i, l := range lines {
		if l.fenced || !strings.HasPrefix(l.text, taskPrefix) {
			continue
		}

		n, ok := headingNumber(l.text)
		if !ok {
			p.add(severityBlocking, "task_headings", i+1, "the heading %q is not of the form \"### Task <n>: <title>\"", l.text)

			continue
		}

		seen[n]++

		switch {
		case seen[n] == 2:
			p.add(severityBlocking, "task_headings", i+1, "the heading of task %d occurs more than once", n)
		case seen[n] == 1 && !ids[n]:
			p.add(severityBlocking, "task_headings", i+1, "task %d has a heading but no entry in the task block", n)
		}
	}

	for _, t := range p.Tasks {
		if seen[t.ID] == 0 {
			p.add(severityBlocking, "task_headings", block, "task %d of the task block has no heading", t.ID)
		}
	}
}

// headingNumber returns the number of a well-formed task heading.
func headingNumber(text string) (int, bool) {
	m := taskHeading.FindStringSubmatch(text)
	if m == nil {
		return 0, false
	}

	n, err := strconv.Atoi(m[1])

	return n, err == nil
}

func (p *Plan) findPlaceholders(lines []line) {
	for i, l := range lines {
		if l.fenced {
			continue
		}

		for _, word := range placeholders {
			if strings.Contains(l.text, word) {
				p.add(severityMinor, "placeholder", i+1, "the line contains %q", word)

				break
			}
		}
	}
}
