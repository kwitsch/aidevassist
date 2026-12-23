package flow

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// mark is the part of a finding the tests compare exactly.
type mark struct {
	severity, check string
	line            int
}

func marks(findings []Finding) []mark {
	var out []mark
	for _, f := range findings {
		out = append(out, mark{f.Severity, f.Check, f.Line})
	}

	return out
}

func wantStatus(want []mark) string {
	for _, m := range want {
		if m.severity == "blocking" {
			return "invalid"
		}
	}

	return "ok"
}

func checkFindings(t *testing.T, p *Plan, want []mark) {
	t.Helper()

	if !slices.Equal(marks(p.Findings), want) {
		t.Errorf("findings = %+v, want %+v", p.Findings, want)
	}

	if p.Status != wantStatus(want) {
		t.Errorf("status = %q, want %q", p.Status, wantStatus(want))
	}

	for _, f := range p.Findings {
		if f.Detail == "" {
			t.Errorf("finding without a detail: %+v", f)
		}
	}
}

func TestLoadPlanValid(t *testing.T) {
	path := filepath.Join("testdata", "valid.md")

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	sum := sha256.Sum256(data)
	test, lint, format := "go test ./...", "go vet ./... && golangci-lint run", "dprint check --allow-no-files <files>"

	want := &Plan{
		Status:      "ok",
		Plan:        path,
		SHA256:      hex.EncodeToString(sum[:]),
		Bytes:       len(data),
		Constraints: "\n- Standard library only.\n- Keep `<files>` & quotes as written.\n\n",
		Toolchain: Toolchain{
			Setup:  []string{"pnpm install --frozen-lockfile", "pnpm -r build"},
			Test:   &test,
			Lint:   &lint,
			Format: &format,
		},
		Tasks: []Task{
			{ID: 1, Title: "Parser", Files: []string{"plan.go", "plan_test.go"}, Consumes: []string{}, Produces: []string{"LoadPlan"}, Complexity: "complex", Wave: 1},
			{ID: 2, Title: "Waves", Files: []string{"waves.go"}, Consumes: []string{}, Produces: []string{"assignWaves"}, Complexity: "standard", Wave: 1},
			{ID: 3, Title: "Command", Files: []string{"cmd/flow.go (lines 1-20)"}, Consumes: []string{"LoadPlan"}, Produces: []string{}, Complexity: "trivial", Wave: 2},
		},
		Waves:    [][]int{{1, 2}, {3}},
		Findings: []Finding{},
	}

	got, err := LoadPlan(path)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(got, want) {
		t.Errorf("plan = %+v\nwant %+v", got, want)
	}
}

func TestLoadPlanChecks(t *testing.T) {
	cases := []struct {
		file string
		want []mark
	}{
		{"constraints.md", []mark{{"blocking", "constraints", 0}}},
		{"toolchain.md", []mark{{"blocking", "toolchain", 7}, {"blocking", "toolchain", 11}}},
		{"format_files.md", []mark{{"minor", "format_files", 12}}},
		{"tasks_block.md", []mark{{"blocking", "tasks_block", 21}}},
		{"task_fields.md", []mark{{"blocking", "task_fields", 21}, {"blocking", "task_fields", 21}}},
		{"task_ids.md", []mark{{"blocking", "task_ids", 21}, {"blocking", "task_ids", 21}}},
		{"task_headings.md", []mark{{"blocking", "task_headings", 19}, {"blocking", "task_headings", 25}}},
		{"serialized.md", []mark{{"minor", "serialized", 25}}},
		{"placeholder.md", []mark{{"minor", "placeholder", 17}}},
	}

	for _, c := range cases {
		t.Run(c.file, func(t *testing.T) {
			p, err := LoadPlan(filepath.Join("testdata", c.file))
			if err != nil {
				t.Fatal(err)
			}

			checkFindings(t, p, c.want)
		})
	}
}

const (
	baseTask = `{"id": 1, "title": "Parser", "files": ["a.go"], "consumes": [], "produces": [], "complexity": "standard"}`

	basePlan = "## Global Constraints\n" + // line 1
		"\n" +
		"- Standard library only.\n" + // line 3
		"\n" +
		"## Verification toolchain\n" + // line 5
		"\n" +
		"- Setup: none\n" + // line 7
		"- Test: `go test ./...`\n" +
		"- Lint: `go vet ./...`\n" + // line 9
		"- Format check: `dprint check <files>`\n" +
		"- Coverage: none\n" + // line 11
		"\n" +
		"### Task 1: Parser\n" + // line 13
		"\n" +
		"## Machine-readable tasks\n" + // line 15
		"\n" +
		"```json\n" + // line 17
		"[" + baseTask + "]\n" +
		"```\n"
)

// edited returns basePlan with every pair of old and new text applied.
func edited(t *testing.T, pairs ...string) string {
	t.Helper()

	text := basePlan

	for i := 0; i < len(pairs); i += 2 {
		if strings.Count(text, pairs[i]) != 1 {
			t.Fatalf("%q must occur once in the plan", pairs[i])
		}

		text = strings.Replace(text, pairs[i], pairs[i+1], 1)
	}

	return text
}

func TestParsePlanVariants(t *testing.T) {
	const (
		array    = "[" + baseTask + "]"
		files    = `"files": ["a.go"]`
		testLine = "- Test: `go test ./...`"
	)

	fields := mark{"blocking", "task_fields", 17}
	block := mark{"blocking", "tasks_block", 17}
	badID := []mark{{"blocking", "task_ids", 17}, {"blocking", "task_headings", 13}}
	badHeading := []mark{{"blocking", "task_headings", 13}, {"blocking", "task_headings", 17}}

	cases := []struct {
		name  string
		edits []string
		want  []mark
		check func(p *Plan) bool
	}{
		{"unchanged", nil, nil, func(p *Plan) bool { return len(p.Tasks) == 1 && p.Toolchain.Coverage == nil }},

		{"empty constraints", []string{"- Standard library only.\n", ""}, nil, func(p *Plan) bool { return p.Constraints == "\n\n" }},
		{"heading in another case", []string{"## Global Constraints", "## Global constraints"}, []mark{{"blocking", "constraints", 0}}, func(p *Plan) bool { return p.Constraints == "" }},

		{"no toolchain section", []string{"## Verification toolchain", "## Toolchain"}, []mark{{"blocking", "toolchain", 0}}, func(p *Plan) bool { return p.Toolchain.Setup != nil && p.Toolchain.Test == nil }},
		{"none in backticks", []string{"- Setup: none", "- Setup: `none` (no build)", testLine, "- Test: `none`"}, nil, func(p *Plan) bool { return len(p.Toolchain.Setup) == 0 && p.Toolchain.Test == nil }},
		{"none before a note with code", []string{testLine, "- Test: none; `x` is not installed"}, nil, func(p *Plan) bool { return p.Toolchain.Test == nil }},
		{"none span before further code", []string{"- Setup: none", "- Setup: `none`, `pnpm` is preinstalled", "- Coverage: none", "- Coverage: `none`, no `vitest` provider"}, nil, func(p *Plan) bool { return len(p.Toolchain.Setup) == 0 && p.Toolchain.Coverage == nil }},
		{"several setup commands", []string{"- Setup: none", "- Setup: `a`, then `b <c>` (note)"}, nil, func(p *Plan) bool { return slices.Equal(p.Toolchain.Setup, []string{"a", "b <c>"}) }},
		{"setup without a command", []string{"- Setup: none", "- Setup: run it"}, []mark{{"blocking", "toolchain", 7}}, nil},
		{"line without a value", []string{testLine, "- Test:"}, []mark{{"blocking", "toolchain", 8}}, nil},
		{"two test commands", []string{testLine, "- Test: `a` and `b`"}, []mark{{"blocking", "toolchain", 8}}, func(p *Plan) bool { return p.Toolchain.Test != nil && *p.Toolchain.Test == "a" }},
		{
			"repeated line", []string{"- Coverage: none\n", "- Coverage: none\n- Test: `other`\n- Test: `third`\n"},
			[]mark{{"blocking", "toolchain", 12}},
			func(p *Plan) bool { return *p.Toolchain.Test == "go test ./..." },
		},
		{"another bullet", []string{testLine, "  * Test:   `go test ./...`"}, nil, func(p *Plan) bool { return *p.Toolchain.Test == "go test ./..." }},
		{"nested bullet does not count", []string{"- Lint:", "    - Lint:"}, []mark{{"blocking", "toolchain", 5}}, func(p *Plan) bool { return p.Toolchain.Lint == nil }},
		{"no format command", []string{"- Format check: `dprint check <files>`", "- Format check: none"}, nil, func(p *Plan) bool { return p.Toolchain.Format == nil }},

		{"test line of a task", []string{"### Task 1: Parser\n", "### Task 1: Parser\n\n**Files:**\n\n- Test: `a_test.go`\n"}, nil, func(p *Plan) bool { return *p.Toolchain.Test == "go test ./..." }},
		{
			"test line of a task only", []string{testLine + "\n", "", "### Task 1: Parser\n", "### Task 1: Parser\n\n- Test: `a_test.go`\n"},
			[]mark{{"blocking", "toolchain", 5}},
			func(p *Plan) bool { return p.Toolchain.Test == nil },
		},

		{"no task section", []string{"## Machine-readable tasks", "## Tasks"}, []mark{{"blocking", "tasks_block", 0}}, func(p *Plan) bool { return p.Tasks != nil && p.Waves != nil }},
		{"no json block", []string{"```json", "```text"}, []mark{{"blocking", "tasks_block", 15}}, nil},
		{"block in the next section", []string{"```json", "## Next\n\n```json"}, []mark{{"blocking", "tasks_block", 15}}, nil},
		{"info string with more words", []string{"```json", "``` json title=x"}, nil, nil},
		{"null block", []string{array, "null"}, []mark{block}, nil},
		{"empty block", []string{array, "[]"}, []mark{block}, nil},
		{"broken JSON", []string{array, "[" + baseTask}, []mark{block}, nil},
		{"data after the array", []string{array, "[] []"}, []mark{block}, nil},

		{"element is null", []string{array, "[" + baseTask + ", null]"}, []mark{fields}, func(p *Plan) bool { return len(p.Tasks) == 1 }},
		{"element is a string", []string{array, "[" + baseTask + `, "x"]`}, []mark{fields}, nil},
		{"every field is missing", []string{array, "[" + baseTask + ", {}]"}, []mark{fields, fields, fields, fields, fields, fields}, nil},
		{"null in files", []string{files, `"files": ["a.go", null]`}, []mark{fields, {"minor", "serialized", 17}}, func(p *Plan) bool { return p.Tasks[0].Files != nil && len(p.Tasks[0].Files) == 0 }},
		{"title is a number", []string{`"Parser"`, "5"}, []mark{fields}, func(p *Plan) bool { return p.Tasks[0].Title == "" }},
		{"consumes is a string", []string{`"consumes": []`, `"consumes": "A"`}, []mark{fields}, func(p *Plan) bool { return p.Tasks[0].Consumes != nil }},
		{"produces is null", []string{`"produces": []`, `"produces": null`}, []mark{fields}, func(p *Plan) bool { return p.Tasks[0].Produces != nil }},
		{"complexity is a number", []string{`"standard"`, "1"}, []mark{fields}, func(p *Plan) bool { return p.Tasks[0].Complexity == "" }},
		{"unknown complexity", []string{`"standard"`, `"Complex"`}, []mark{fields}, func(p *Plan) bool { return p.Tasks[0].Complexity == "Complex" }},
		{"key in another case", []string{`"title"`, `"Title"`}, []mark{fields}, nil},

		{"id 0", []string{`"id": 1`, `"id": 0`}, badID, func(p *Plan) bool { return len(p.Tasks) == 0 }},
		{"negative id", []string{`"id": 1`, `"id": -1`}, badID, nil},
		{"fraction as id", []string{`"id": 1`, `"id": 1.5`}, badID, nil},
		{"string as id", []string{`"id": 1`, `"id": "1"`}, badID, nil},
		{"null as id", []string{`"id": 1`, `"id": null`}, badID, nil},
		{"id above 2^53", []string{`"id": 1`, `"id": 9007199254740994`}, badID, nil},
		{"id 2^53", []string{`"id": 1`, `"id": 9007199254740992`, "Task 1:", "Task 9007199254740992:"}, nil, func(p *Plan) bool { return p.Tasks[0].ID == 1<<53 }},
		{"whole number with a fraction part", []string{`"id": 1`, `"id": 1.0`}, nil, nil},
		{"id three times", []string{array, "[" + baseTask + "," + baseTask + "," + baseTask + "]"}, []mark{{"blocking", "task_ids", 17}}, func(p *Plan) bool { return len(p.Tasks) == 1 }},

		{"heading without a number", []string{"### Task 1: Parser", "### Task one: Parser"}, badHeading, nil},
		{"heading without a title", []string{"### Task 1: Parser", "### Task 1:"}, badHeading, nil},
		{"heading with a leading zero", []string{"### Task 1: Parser", "### Task 01: Parser"}, badHeading, nil},
		{"heading number too large", []string{"### Task 1: Parser", "### Task 99999999999999999999: Parser"}, badHeading, nil},
		{"repeated heading", []string{"### Task 1: Parser\n", "### Task 1: Parser\n### Task 1: Again\n### Task 1: More\n"}, []mark{{"blocking", "task_headings", 14}}, nil},

		{"no files", []string{files, `"files": []`}, []mark{{"minor", "serialized", 17}}, nil},

		{"placeholders once per line", []string{"- Standard library only.", "- `TODO` and similar to Task 2."}, []mark{{"minor", "placeholder", 3}}, nil},
		{"lower case is no placeholder", []string{"- Standard library only.", "- todo, tbd, Similar to task 2."}, nil, nil},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := parsePlan("/plan.md", []byte(edited(t, c.edits...)))
			checkFindings(t, p, c.want)

			if c.check != nil && !c.check(p) {
				t.Errorf("unexpected plan: %+v", p)
			}
		})
	}
}

func TestParsePlanIgnoresFencedCode(t *testing.T) {
	const example = "````markdown\n## Global Constraints\n\n### Task 9: x\n\n## Machine-readable tasks\n\n```json\n[]\n```\n\nTODO\n````\n\n"

	p := parsePlan("/plan.md", []byte(example+edited(t, "### Task 1: Parser\n", "### Task 1: Parser\n\n"+example)))
	checkFindings(t, p, nil)

	if p.Constraints != "\n- Standard library only.\n\n" || len(p.Tasks) != 1 {
		t.Errorf("plan = %+v", p)
	}
}

func TestParsePlanWindowsLineEnds(t *testing.T) {
	p := parsePlan("/plan.md", []byte(strings.ReplaceAll(basePlan, "\n", "\r\n")))
	checkFindings(t, p, nil)

	if p.Constraints != "\r\n- Standard library only.\r\n\r\n" || *p.Toolchain.Test != "go test ./..." || len(p.Tasks) != 1 {
		t.Errorf("plan = %+v", p)
	}
}

func TestParsePlanKeepsWhatCanBeRead(t *testing.T) {
	const block = `[
{"id": 3, "title": "C", "files": ["a.go (new)"], "consumes": [], "produces": [], "complexity": "huge"},
{"id": "2", "title": "B", "files": ["b.go"], "consumes": [], "produces": [], "complexity": "standard"},
` + baseTask + `,
{"id": 1, "title": "Again", "files": ["c.go"], "consumes": [], "produces": [], "complexity": "standard"}]`

	p := parsePlan("/plan.md", []byte(edited(t, "["+baseTask+"]", block, "### Task 1: Parser\n", "### Task 1: Parser\n### Task 3: C\n")))
	checkFindings(t, p, []mark{{"blocking", "task_fields", 18}, {"blocking", "task_ids", 18}, {"blocking", "task_ids", 18}})

	want := []Task{
		{ID: 1, Title: "Parser", Files: []string{"a.go"}, Consumes: []string{}, Produces: []string{}, Complexity: "standard", Wave: 1},
		{ID: 3, Title: "C", Files: []string{"a.go (new)"}, Consumes: []string{}, Produces: []string{}, Complexity: "huge", Wave: 2},
	}

	if !reflect.DeepEqual(p.Tasks, want) || !reflect.DeepEqual(p.Waves, [][]int{{1}, {3}}) {
		t.Errorf("tasks = %+v, waves = %v", p.Tasks, p.Waves)
	}
}

func TestParsePlanEmptyListsAreNotNull(t *testing.T) {
	p := parsePlan("/plan.md", nil)
	checkFindings(t, p, []mark{{"blocking", "constraints", 0}, {"blocking", "toolchain", 0}, {"blocking", "tasks_block", 0}})

	out, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}

	for _, part := range []string{`"bytes":0`, `"setup":[]`, `"test":null`, `"tasks":[]`, `"waves":[]`} {
		if !strings.Contains(string(out), part) {
			t.Errorf("output = %s, want it to contain %s", out, part)
		}
	}

	if strings.Contains(string(out), `"line"`) {
		t.Errorf("output = %s, want no line for missing sections", out)
	}
}

func TestLoadPlanFileErrors(t *testing.T) {
	dir := t.TempDir()

	write := func(name string, data []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}

		return path
	}

	if _, err := LoadPlan(filepath.Join(dir, "missing.md")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing file: err = %v", err)
	}

	cases := []struct{ name, path, want string }{
		{"directory", dir, "not a regular file"},
		{"too large", write("large.md", bytes.Repeat([]byte("a"), maxPlanBytes+1)), "larger than 4 MiB"},
		{"invalid UTF-8", write("latin1.md", []byte("caf\xe9")), "not valid UTF-8"},
	}

	for _, c := range cases {
		if p, err := LoadPlan(c.path); err == nil || p != nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: plan = %v, err = %v, want an error with %q", c.name, p, err, c.want)
		}
	}

	p, err := LoadPlan(write("limit.md", bytes.Repeat([]byte("a"), maxPlanBytes)))
	if err != nil || p.Bytes != maxPlanBytes {
		t.Errorf("exactly 4 MiB: err = %v", err)
	}
}
