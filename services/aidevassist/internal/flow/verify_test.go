package flow

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func ptr[T any](v T) *T { return &v }

func TestVerifyInputCheck(t *testing.T) {
	cases := []struct {
		name string
		edit func(in *VerifyInput)
		want string // empty: valid
	}{
		{"plan", func(*VerifyInput) {}, ""},
		{"toolchain", func(in *VerifyInput) { in.Plan, in.Toolchain = "", &Toolchain{} }, ""},
		{"both sources", func(in *VerifyInput) { in.Toolchain = &Toolchain{} }, "exactly one"},
		{"no source", func(in *VerifyInput) { in.Plan = "" }, "exactly one"},
		{"relative plan", func(in *VerifyInput) { in.Plan = "p.md" }, "plan must be an absolute path"},
		{"no branch", func(in *VerifyInput) { in.Branch = "" }, "branch"},
		{"no label", func(in *VerifyInput) { in.Label = "" }, "label"},
		{"longest label", func(in *VerifyInput) { in.Label = strings.Repeat("a", 32) }, ""},
		{"label too long", func(in *VerifyInput) { in.Label = strings.Repeat("a", 33) }, "label"},
		{"label with a slash", func(in *VerifyInput) { in.Label = "a/b" }, "label"},
		{"label with a final newline", func(in *VerifyInput) { in.Label = "a\n" }, "label"},
		{"absolute out", func(in *VerifyInput) { in.Out = "/out" }, ""},
		{"relative out", func(in *VerifyInput) { in.Out = "out" }, "out must be an absolute path"},
		{"timeout 0", func(in *VerifyInput) { in.TimeoutMs = ptr(int64(0)) }, "timeout_ms"},
		{"timeout 1", func(in *VerifyInput) { in.TimeoutMs = ptr(int64(1)) }, ""},
		{"longest timeout", func(in *VerifyInput) { in.TimeoutMs = ptr(int64(10_800_000)) }, ""},
		{"timeout too long", func(in *VerifyInput) { in.TimeoutMs = ptr(int64(10_800_001)) }, "timeout_ms"},
		{"percent -1", func(in *VerifyInput) { in.MinPercent = ptr(-1) }, "min_percent"},
		{"percent 0", func(in *VerifyInput) { in.MinPercent = ptr(0) }, ""},
		{"percent 100", func(in *VerifyInput) { in.MinPercent = ptr(100) }, ""},
		{"percent 101", func(in *VerifyInput) { in.MinPercent = ptr(101) }, "min_percent"},
		{"local report", func(in *VerifyInput) { in.CoverageReport = "a/lcov.info" }, ""},
		{"absolute report", func(in *VerifyInput) { in.CoverageReport = "/lcov.info" }, "coverage_report"},
		{"report outside", func(in *VerifyInput) { in.CoverageReport = "../lcov.info" }, "coverage_report"},
		{"empty base is no input error", func(in *VerifyInput) { in.Base = ptr("") }, ""},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := VerifyInput{Plan: "/p.md", Branch: "main", Label: "l"}
			c.edit(&in)

			err := in.Check()
			if c.want == "" && err != nil {
				t.Errorf("err = %v, want none", err)
			}

			if c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
				t.Errorf("err = %v, want one with %q", err, c.want)
			}
		})
	}
}

func TestToolchainNeedsAllKeys(t *testing.T) {
	const full = `{"setup":["a"],"test":"b","lint":null,"format":"c <files>","coverage":null}`

	var got Toolchain
	if err := json.Unmarshal([]byte(full), &got); err != nil {
		t.Fatal(err)
	}

	if want := (Toolchain{Setup: []string{"a"}, Test: ptr("b"), Format: ptr("c <files>")}); !reflect.DeepEqual(got, want) {
		t.Errorf("toolchain = %+v, want %+v", got, want)
	}

	if err := json.Unmarshal([]byte(`{"setup":null,"test":null,"lint":null,"format":null,"coverage":null}`), &got); err != nil {
		t.Errorf("null values: %v", err)
	}

	for name, c := range map[string]struct{ input, want string }{
		"missing key":  {`{"setup":[],"test":null,"lint":null,"format":null}`, `"coverage" is missing`},
		"unknown key":  {`{"setup":[],"test":null,"lint":null,"format":null,"coverage":null,"tests":null}`, `unknown key "tests"`},
		"another case": {`{"Setup":[],"test":null,"lint":null,"format":null,"coverage":null}`, `"setup" is missing`},
		"wrong type":   {`{"setup":"a","test":null,"lint":null,"format":null,"coverage":null}`, "toolchain"},
		"no object":    {`[]`, "toolchain"},
	} {
		if err := json.Unmarshal([]byte(c.input), &Toolchain{}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want one with %q", name, err, c.want)
		}
	}
}

func TestEncodeJSONKeepsCommandsReadable(t *testing.T) {
	out, err := EncodeJSON(map[string]string{"c": "a <files> && b"})
	if err != nil || string(out) != "{\"c\":\"a <files> && b\"}\n" {
		t.Errorf("out = %q, err = %v", out, err)
	}

	if _, err := EncodeJSON(func() {}); err == nil {
		t.Error("a value JSON cannot hold must give an error")
	}
}

// tools returns a toolchain; an empty command is none.
func tools(setup []string, test, lint, format, coverage string) *Toolchain {
	optional := func(command string) *string {
		if command == "" {
			return nil
		}

		return &command
	}

	return &Toolchain{Setup: setup, Test: optional(test), Lint: optional(lint), Format: optional(format), Coverage: optional(coverage)}
}

func TestPlanSteps(t *testing.T) {
	all := tools([]string{"s1", "s2"}, "t", "l", "f <files>", "c")

	cases := []struct {
		name    string
		tc      *Toolchain
		final   bool
		changed []string
		want    []step
	}{
		{"baseline", all, false, nil, []step{{"setup", "s1", "s1"}, {"setup", "s2", "s2"}, {"test", "t", "t"}, {"lint", "l", "l"}, {"format", "f <files>", ""}}},
		{"final", all, true, []string{"a", "b"}, []step{
			{"setup", "s1", "s1"}, {"setup", "s2", "s2"}, {"test", "t", "t"}, {"lint", "l", "l"}, {"format", "f <files>", "f 'a' 'b'"}, {"coverage", "c", "c"},
		}},
		{"final without changed files", all, true, []string{}, []step{
			{"setup", "s1", "s1"}, {"setup", "s2", "s2"}, {"test", "t", "t"}, {"lint", "l", "l"}, {"format", "f <files>", ""}, {"coverage", "c", "c"},
		}},
		{"baseline of none", tools(nil, "", "", "", ""), false, nil, []step{{"setup", "", ""}, {"test", "", ""}, {"lint", "", ""}, {"format", "", ""}}},
		{"final of none", tools(nil, "", "", "", ""), true, []string{"a"}, []step{{"setup", "", ""}, {"test", "", ""}, {"lint", "", ""}, {"format", "", ""}, {"coverage", "", ""}}},
		{"coverage without a test", tools(nil, "", "", "", "c"), true, []string{"a"}, []step{{"setup", "", ""}, {"test", "", ""}, {"lint", "", ""}, {"format", "", ""}, {"coverage", "c", ""}}},
	}

	for _, c := range cases {
		if got := planSteps(*c.tc, c.final, c.changed, 1000); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: steps = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestFormatScripts(t *testing.T) {
	cases := []struct {
		name, command string
		files         []string
		limit         int
		want          []string
	}{
		{"no placeholder", "f .", []string{"a", "b"}, 1, []string{"f ."}},
		{"quoting", "f <files>", []string{"a b", "q'q", "-x", "n\nl", "<files>"}, 1000, []string{`f 'a b' 'q'\''q' './-x' 'n` + "\n" + `l' '<files>'`}},
		{"exactly the limit", "f <files>", []string{"a", "b", "c"}, len("f 'a' 'b'"), []string{"f 'a' 'b'", "f 'c'"}},
		{"one byte less", "f <files>", []string{"a", "b"}, len("f 'a' 'b'") - 1, []string{"f 'a'", "f 'b'"}},
		{"at least one file", "f <files>", []string{"long", "b"}, 1, []string{"f 'long'", "f 'b'"}},
		{"placeholder twice", "f <files> && g <files>", []string{"a", "b"}, len("f 'a' && g 'a'"), []string{"f 'a' && g 'a'", "f 'b' && g 'b'"}},
	}

	for _, c := range cases {
		if got := formatScripts(c.command, c.files, c.limit); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: scripts = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestResolveToolchain(t *testing.T) {
	dir := t.TempDir()

	const testLine = "- Test: `go test ./...`"

	cases := []struct {
		name    string
		edits   []string
		problem string // empty: usable
	}{
		{"valid", nil, ""},
		{"findings of other checks", []string{`"id": 1`, `"id": 0`, "## Global Constraints", "## Constraints"}, ""},
		{"no section", []string{"## Verification toolchain", "## Toolchain"}, "is missing"},
		{"missing line", []string{testLine + "\n", ""}, `"Test" is missing`},
		{"line without a command", []string{testLine, "- Test: run it"}, "neither none"},
	}

	for _, c := range cases {
		writeFile(t, dir, "plan.md", edited(t, c.edits...))

		tc, problem := resolveToolchain(VerifyInput{Plan: filepath.Join(dir, "plan.md")})
		if (problem == "") != (c.problem == "") || !strings.Contains(problem, c.problem) {
			t.Errorf("%s: problem = %q, want %q", c.name, problem, c.problem)
		}

		if c.problem == "" && (tc.Test == nil || *tc.Test != "go test ./...") {
			t.Errorf("%s: toolchain = %+v", c.name, tc)
		}
	}

	if _, problem := resolveToolchain(VerifyInput{Plan: filepath.Join(dir, "missing.md")}); !strings.Contains(problem, "no such file") {
		t.Errorf("missing plan: problem = %q", problem)
	}

	if _, problem := resolveToolchain(VerifyInput{Toolchain: tools([]string{"a"}, "b", "", "", "")}); problem != "" {
		t.Errorf("toolchain of the caller: problem = %q", problem)
	}

	for _, tc := range []*Toolchain{tools([]string{"a", " "}, "b", "", "", ""), tools(nil, "\t\n", "", "", ""), {Coverage: ptr("")}} {
		if _, problem := resolveToolchain(VerifyInput{Toolchain: tc}); !strings.Contains(problem, "is empty") {
			t.Errorf("blank command: problem = %q", problem)
		}
	}
}
