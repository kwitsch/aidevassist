package flow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gittest"
)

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
		{"timeout 0", func(in *VerifyInput) { in.TimeoutMs = new(int64(0)) }, "timeout_ms"},
		{"timeout 1", func(in *VerifyInput) { in.TimeoutMs = new(int64(1)) }, ""},
		{"longest timeout", func(in *VerifyInput) { in.TimeoutMs = new(int64(10_800_000)) }, ""},
		{"timeout too long", func(in *VerifyInput) { in.TimeoutMs = new(int64(10_800_001)) }, "timeout_ms"},
		{"percent -1", func(in *VerifyInput) { in.MinPercent = new(-1) }, "min_percent"},
		{"percent 0", func(in *VerifyInput) { in.MinPercent = new(0) }, ""},
		{"percent 100", func(in *VerifyInput) { in.MinPercent = new(100) }, ""},
		{"percent 101", func(in *VerifyInput) { in.MinPercent = new(101) }, "min_percent"},
		{"local report", func(in *VerifyInput) { in.CoverageReport = "a/lcov.info" }, ""},
		{"absolute report", func(in *VerifyInput) { in.CoverageReport = "/lcov.info" }, "coverage_report"},
		{"report outside", func(in *VerifyInput) { in.CoverageReport = "../lcov.info" }, "coverage_report"},
		{"empty base is no input error", func(in *VerifyInput) { in.Base = new("") }, ""},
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

	if want := (Toolchain{Setup: []string{"a"}, Test: new("b"), Format: new("c <files>")}); !reflect.DeepEqual(got, want) {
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
	st := func(check, command, script string, args ...string) step { return step{check, command, script, args} }

	cases := []struct {
		name    string
		tc      *Toolchain
		final   bool
		changed []string
		want    []step
	}{
		{"baseline", all, false, nil, []step{st("setup", "s1", "s1"), st("setup", "s2", "s2"), st("test", "t", "t"), st("lint", "l", "l"), st("format", "f <files>", "")}},
		{"final", all, true, []string{"a", "b"}, []step{
			st("setup", "s1", "s1"), st("setup", "s2", "s2"), st("test", "t", "t"), st("lint", "l", "l"), st("format", "f <files>", `f "$@"`, "a", "b"), st("coverage", "c", "c"),
		}},
		{"final without changed files", all, true, []string{}, []step{
			st("setup", "s1", "s1"), st("setup", "s2", "s2"), st("test", "t", "t"), st("lint", "l", "l"), st("format", "f <files>", ""), st("coverage", "c", "c"),
		}},
		{"baseline of none", tools(nil, "", "", "", ""), false, nil, []step{st("setup", "", ""), st("test", "", ""), st("lint", "", ""), st("format", "", "")}},
		{"final of none", tools(nil, "", "", "", ""), true, []string{"a"}, []step{st("setup", "", ""), st("test", "", ""), st("lint", "", ""), st("format", "", ""), st("coverage", "", "")}},
		{"coverage without a test", tools(nil, "", "", "", "c"), true, []string{"a"}, []step{st("setup", "", ""), st("test", "", ""), st("lint", "", ""), st("format", "", ""), st("coverage", "c", "")}},
	}

	for _, c := range cases {
		if got := planSteps(*c.tc, c.final, c.changed, 1000); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: steps = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestFormatSteps(t *testing.T) {
	const script = `f "$@"`

	cases := []struct {
		name, command string
		files         []string
		limit         int
		script        string
		want          [][]string // the files of each run
	}{
		{"no placeholder", "f .", []string{"a", "b"}, 1, "f .", [][]string{nil}},
		{
			"names are parameters, not text", "f <files>", []string{"a b", "q'q", "-x", "n\nl", "<files>", "n;echo INJECTED >&2;", "$(id)"}, 1000, script,
			[][]string{{"a b", "q'q", "./-x", "n\nl", "<files>", "n;echo INJECTED >&2;", "$(id)"}},
		},
		{"exactly the limit", "f <files>", []string{"a", "b", "c"}, len(script + " a b"), script, [][]string{{"a", "b"}, {"c"}}},
		{"one byte less", "f <files>", []string{"a", "b"}, len(script+" a b") - 1, script, [][]string{{"a"}, {"b"}}},
		{"the dot of a dash counts", "f <files>", []string{"a", "-b"}, len(script+" a ./-b") - 1, script, [][]string{{"a"}, {"./-b"}}},
		{"at least one file", "f <files>", []string{"long", "b"}, 1, script, [][]string{{"long"}, {"b"}}},
		{"placeholder twice", "f <files> && g <files>", []string{"a", "b"}, 1000, `f "$@" && g "$@"`, [][]string{{"a", "b"}}},
	}

	for _, c := range cases {
		var want []step
		for _, files := range c.want {
			want = append(want, step{checkFormat, c.command, c.script, files})
		}

		if got := formatSteps(c.command, c.files, c.limit); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: steps = %q, want %q", c.name, got, want)
		}
	}
}

// The names of two runs differ whenever the branches or the labels do, also when their readable
// parts are the same.
func TestOutName(t *testing.T) {
	if got := outName("main", "l"); got != "main-l-"+sha("main\x00l") {
		t.Errorf("name = %q, want the readable names and the start of the SHA-256 of both", got)
	}

	for _, c := range [][2][]string{
		{{"feature/x", "final"}, {"feature_x", "final"}},
		{{"a", "b-c"}, {"a-b", "c"}},
		{{"feature/x"}, {"feature_x"}},
		{{"a-b"}, {"a", "b"}},
	} {
		one, other := outName(c[0]...), outName(c[1]...)
		if one == other || one[:len(one)-8] != other[:len(other)-8] || unsafeInName.MatchString(one) {
			t.Errorf("names of %q and %q = %q and %q, want the same readable part and another hash", c[0], c[1], one, other)
		}
	}
}

// sha is the start of the SHA-256 of text, as outName appends it.
func sha(text string) string {
	sum := sha256.Sum256([]byte(text))

	return hex.EncodeToString(sum[:4])
}

func TestPlaceholderQuoted(t *testing.T) {
	cases := []struct {
		command string
		want    bool
	}{
		{"f <files>", false},
		{"f --check <files> && g <files>", false},
		{"f 'a b' <files>", false},
		{`f "a b" <files> 'c'`, false},
		{`f \"<files>\"`, false},
		{`f \'<files>`, false},
		{`f "a \" b" <files>`, false},
		{"f '<files>'", true},
		{`f "<files>"`, true},
		{`sh -c 'f <files>'`, true},
		{`sh -c "f \"x\" <files>"`, true},
		{`f <files> && g "<files>"`, true},
		{`f 'it'\''s' <files>`, false},
		{"f 'no placeholder'", false},
		{"f 'unclosed <files>", true},
		{`f $'<files>'`, true},
		{`f $'a\'b <files>'`, true},
		{`f $'a\'b' <files>`, false},
		{`f "$'" <files> "'"`, false},
		{`f \<files>`, true},
		{`f "\<files>"`, true},
		{`f $'\<files>'`, true},
		{`f \\<files>`, false},
		{`f <files>\`, false},
	}

	for _, c := range cases {
		if got := placeholderQuoted(c.command); got != c.want {
			t.Errorf("placeholderQuoted(%q) = %v, want %v", c.command, got, c.want)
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

	for _, format := range []string{"f '<files>'", `sh -c "f <files>"`, `sh -c 'printf "[%s]" <files>'`} {
		if _, problem := resolveToolchain(VerifyInput{Toolchain: &Toolchain{Format: new(format)}}); !strings.Contains(problem, "inside quotes") {
			t.Errorf("format command %q: problem = %q, want one about quotes", format, problem)
		}
	}

	for _, tc := range []*Toolchain{tools([]string{"a", " "}, "b", "", "", ""), tools(nil, "\t\n", "", "", ""), {Coverage: new("")}} {
		if _, problem := resolveToolchain(VerifyInput{Toolchain: tc}); !strings.Contains(problem, "is empty") {
			t.Errorf("blank command: problem = %q", problem)
		}
	}
}

func mustVerify(t *testing.T, dir string, in VerifyInput) *VerifyResult {
	t.Helper()

	return mustVerifyWith(t, dir, in, testLimits)
}

// mustVerifyWith runs verify and checks what holds for every result.
func mustVerifyWith(t *testing.T, dir string, in VerifyInput, lim limits) *VerifyResult {
	t.Helper()

	if err := in.Check(); err != nil {
		t.Fatal(err)
	}

	res, err := verify(context.Background(), dir, in, lim)
	if err != nil {
		t.Fatal(err)
	}

	out, err := EncodeJSON(res)
	if err != nil {
		t.Fatal(err)
	}

	for _, field := range []string{"checks", "failures", "changed", "restored", "stray"} {
		if strings.Contains(string(out), `"`+field+`":null`) {
			t.Errorf("%s is null: %s", field, out)
		}
	}

	if res.Result != "" {
		if got := readFile(t, "/", res.Result); got != string(out) {
			t.Errorf("result file = %s, want %s", got, out)
		}
	}

	return res
}

func summary(res *VerifyResult) string {
	parts := []string{res.Status}
	for _, c := range res.Checks {
		parts = append(parts, c.Name+"="+c.Result)
	}

	return strings.Join(parts, " ")
}

func checkSummary(t *testing.T, res *VerifyResult, want string) {
	t.Helper()

	if got := summary(res); got != want {
		t.Errorf("result = %q, want %q; failures = %+v, detail = %q", got, want, res.Failures, res.Detail)
	}
}

func exists(path string) bool {
	_, err := os.Lstat(path)

	return err == nil
}

func baselineInput(tc *Toolchain) VerifyInput {
	return VerifyInput{Toolchain: tc, Branch: "main", Label: "l"}
}

func finalInput(tc *Toolchain, base string) VerifyInput {
	in := baselineInput(tc)
	in.Base = &base

	return in
}

func TestVerifyGreen(t *testing.T) {
	root := newRepo(t, map[string]string{"a": "a\n", "sub/b": "b\n"})
	res := mustVerify(t, filepath.Join(root, "sub"), baselineInput(tools([]string{"echo s"}, "echo out; echo err >&2", "pwd", "f <files>", "c")))

	checkSummary(t, res, "green setup=pass test=pass lint=pass format=skipped")
	checkClean(t, root)

	out := filepath.Join(root, ".git", "aidevassist", "out")
	if res.Mode != "baseline" || res.Root != root || res.Head != gittest.Run(t, root, "rev-parse", "HEAD") || res.Base != "" || res.Coverage != nil ||
		res.Result != filepath.Join(out, "verify-"+outName("main", "l")+".json") || res.Evidence != filepath.Join(out, "verify-"+outName("main", "l")+".txt") {
		t.Errorf("result = %+v", res)
	}

	want := "# setup: echo s\n# test: echo out; echo err >&2\n# lint: pwd\n\n" +
		"$ echo s\ns\nexit=0\n$ echo out; echo err >&2\nout\nerr\nexit=0\n$ pwd\n" + root + "\nexit=0\n"
	if got := readFile(t, "/", res.Evidence); got != want {
		t.Errorf("evidence = %q, want %q", got, want)
	}

	for _, path := range []string{res.Result, res.Evidence} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: info = %v, err = %v, want mode 0600", path, info, err)
		}
	}
}

func TestVerifyChecks(t *testing.T) {
	cases := []struct {
		name, want string
		tc         *Toolchain
		failures   []Failure
	}{
		{"a failing test does not stop lint", "red setup=skipped test=fail lint=pass format=skipped", tools(nil, "echo no; exit 3", "true", "", ""),
			[]Failure{{Check: "test", Detail: "exit 3", Tail: "no\n"}}},
		{"a failing setup stops the run", "red setup=pass setup=fail setup=skipped test=skipped lint=skipped format=skipped", tools([]string{"true", "exit 1", "true"}, "true", "true", "", ""),
			[]Failure{{Check: "setup", Detail: "exit 1"}}},
		{"nothing to run", "green setup=skipped test=skipped lint=skipped format=skipped", tools(nil, "", "", "", ""), nil},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res := mustVerify(t, newRepo(t, map[string]string{"a": "a\n"}), baselineInput(c.tc))
			checkSummary(t, res, c.want)

			if len(res.Failures) != len(c.failures) || (len(c.failures) > 0 && !reflect.DeepEqual(res.Failures, c.failures)) {
				t.Errorf("failures = %+v, want %+v", res.Failures, c.failures)
			}
		})
	}
}

func TestVerifyTimeout(t *testing.T) {
	in := baselineInput(tools(nil, "sleep 60", "", "", ""))
	in.TimeoutMs = new(int64(200))

	res := mustVerify(t, newRepo(t, map[string]string{"a": "a\n"}), in)
	checkSummary(t, res, "red setup=skipped test=fail lint=skipped format=skipped")

	if c := res.Checks[1]; !c.TimedOut || c.Exit != nil || res.Failures[0].Detail != "timed out after 200 ms" {
		t.Errorf("check = %+v, failures = %+v", c, res.Failures)
	}
}

// onlyGit returns a directory for PATH that holds git and nothing else.
func onlyGit(t *testing.T) string {
	t.Helper()

	bin := t.TempDir()

	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(git, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}

	return bin
}

func TestVerifyBlocked(t *testing.T) {
	planned := func(t *testing.T, in *VerifyInput, plan string) {
		t.Helper()

		dir := t.TempDir()
		writeFile(t, dir, "plan.md", plan)

		in.Plan, in.Toolchain = filepath.Join(dir, "plan.md"), nil
	}

	cases := []struct {
		name, detail string
		file         bool // there is a result file
		prepare      func(t *testing.T, root string, in *VerifyInput)
	}{
		{"no git", "git was not found", false, func(t *testing.T, _ string, _ *VerifyInput) { t.Helper(); t.Setenv("PATH", t.TempDir()) }},
		{"no checkout", "not a git repository", false, func(t *testing.T, root string, _ *VerifyInput) {
			t.Helper()

			if err := os.RemoveAll(filepath.Join(root, ".git")); err != nil {
				t.Fatal(err)
			}
		}},
		{"out is not ignored", "git must ignore it", false, func(_ *testing.T, root string, in *VerifyInput) { in.Out = filepath.Join(root, "out") }},
		{"no bash", "bash was not found", true, func(t *testing.T, _ string, _ *VerifyInput) { t.Helper(); t.Setenv("PATH", onlyGit(t)) }},
		{"no commit", "no commit", true, func(t *testing.T, root string, _ *VerifyInput) {
			t.Helper()
			gittest.Run(t, root, "update-ref", "-d", "HEAD")
		}},
		{"another branch", `"main"`, true, func(_ *testing.T, _ string, in *VerifyInput) { in.Branch = "other" }},
		{"detached HEAD", "no branch", true, func(t *testing.T, root string, _ *VerifyInput) {
			t.Helper()
			gittest.Run(t, root, "switch", "-q", "--detach")
		}},
		{"modified file", `"a"`, true, func(t *testing.T, root string, _ *VerifyInput) { t.Helper(); writeFile(t, root, "a", "x\n") }},
		{"new file", `"n"`, true, func(t *testing.T, root string, _ *VerifyInput) { t.Helper(); writeFile(t, root, "n", "x\n") }},
		{"unreadable plan", "no such file", true, func(_ *testing.T, _ string, in *VerifyInput) { in.Plan, in.Toolchain = "/missing/plan.md", nil }},
		{"incomplete plan", "incomplete", true, func(t *testing.T, _ string, in *VerifyInput) { t.Helper(); planned(t, in, "# Plan\n") }},
		{"blank command", "is empty", true, func(_ *testing.T, _ string, in *VerifyInput) { in.Toolchain.Lint = new(" ") }},
		{"empty base", "full commit id", true, func(_ *testing.T, _ string, in *VerifyInput) { in.Base = new("") }},
		{"short base", "full commit id", true, func(t *testing.T, root string, in *VerifyInput) {
			t.Helper()

			in.Base = new(gittest.Run(t, root, "rev-parse", "--short", "HEAD"))
		}},
		{"missing base", "is no commit", true, func(_ *testing.T, _ string, in *VerifyInput) { in.Base = new(strings.Repeat("1", 40)) }},
		{"base is a tree", "is no commit", true, func(t *testing.T, root string, in *VerifyInput) {
			t.Helper()

			in.Base = new(gittest.Run(t, root, "rev-parse", "HEAD^{tree}"))
		}},
		{"base is no ancestor", "no ancestor", true, func(t *testing.T, root string, in *VerifyInput) {
			t.Helper()

			in.Base = new(gittest.Run(t, root, "commit-tree", "HEAD^{tree}", "-m", "x"))
		}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := newRepo(t, map[string]string{"a": "a\n"})
			marker := filepath.Join(t.TempDir(), "marker")
			in := baselineInput(tools([]string{"echo > " + marker}, "echo > "+marker, "", "", ""))
			c.prepare(t, root, &in)

			res := mustVerify(t, root, in)
			if res.Status != "blocked" || !strings.Contains(res.Detail, c.detail) || len(res.Checks) != 0 || res.Evidence != "" {
				t.Errorf("result = %+v, want a detail with %q", res, c.detail)
			}

			if (res.Result != "") != c.file {
				t.Errorf("result file = %q, want one: %v", res.Result, c.file)
			}

			if exists(marker) {
				t.Error("a command ran")
			}
		})
	}
}

func TestVerifyPlanWithOtherFindings(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "marker")
	writeFile(t, dir, "plan.md", edited(t, `"id": 1`, `"id": 0`, "- Test: `go test ./...`", "- Test: `echo > "+marker+"`", "- Lint: `go vet ./...`", "- Lint: none"))

	res := mustVerify(t, newRepo(t, map[string]string{"a": "a\n"}), VerifyInput{Plan: filepath.Join(dir, "plan.md"), Branch: "main", Label: "l"})
	checkSummary(t, res, "green setup=skipped test=pass lint=skipped format=skipped")

	if !exists(marker) {
		t.Error("the test command did not run")
	}
}

func TestVerifyCleansTheTree(t *testing.T) {
	cases := []struct {
		name, want      string
		tc              *Toolchain
		restored, stray []string
		failed          []string // files of the failures
	}{
		{"test modifies a file", "red setup=skipped test=fail lint=pass format=skipped", tools(nil, "echo x >> a", "grep -qx a a && ! grep -q x a", "", ""), []string{"a"}, nil, []string{"a"}},
		{"test fails and modifies a file", "red setup=skipped test=fail lint=skipped format=skipped", tools(nil, "echo x >> a; exit 2", "", "", ""), []string{"a"}, nil, []string{"", "a"}},
		{"setup modifies a file", "green setup=pass test=pass lint=skipped format=skipped", tools([]string{"echo x >> a"}, "true", "", "", ""), []string{"a"}, nil, nil},
		{"test leaves a new file", "green setup=skipped test=pass lint=pass format=skipped", tools(nil, "echo n > n", "test ! -e n", "", ""), nil, []string{"n"}, nil},
		{"test empties the rules", "red setup=skipped test=fail lint=skipped format=skipped", tools(nil, ": > .gitignore", "", "", ""), []string{".gitignore"}, nil, []string{".gitignore"}},
		{"test hides a new file", "red setup=skipped test=fail lint=skipped format=skipped", tools(nil, "echo gen >> .gitignore; echo g > gen", "", "", ""), []string{".gitignore"}, []string{"gen"}, []string{".gitignore"}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := newRepo(t, map[string]string{"a": "a\n", ".gitignore": ".env\n"})
			writeFile(t, root, ".env", "secret\n")

			res := mustVerify(t, root, baselineInput(c.tc))
			checkSummary(t, res, c.want)
			checkList(t, "restored", res.Restored, c.restored)
			checkList(t, "stray", res.Stray, c.stray)
			checkClean(t, root)

			var failed []string
			for _, f := range res.Failures {
				failed = append(failed, f.File)

				if f.File != "" && f.Detail != "modified a tracked file" {
					t.Errorf("failure = %+v", f)
				}
			}

			checkList(t, "files of the failures", failed, c.failed)

			if readFile(t, root, ".env") != "secret\n" {
				t.Error("the ignored file changed")
			}

			for _, name := range c.stray {
				if !exists(filepath.Join(filepath.Dir(res.Result), "stray-"+outName("main", "l"), name)) {
					t.Errorf("the stray file %q is gone", name)
				}
			}
		})
	}
}

func TestVerifyMovedHead(t *testing.T) {
	gittest.Isolate(t) // the command commits, with the environment of the session

	root := newRepo(t, map[string]string{"a": "a\n"})
	res := mustVerify(t, root, baselineInput(tools(nil, gitCommit+"--allow-empty -m x; echo y >> a", "true", "", "")))

	checkSummary(t, res, "red setup=skipped test=fail lint=skipped format=skipped")

	if len(res.Failures) != 1 || res.Failures[0].Detail != "moved HEAD, switched the branch or left a merge, cherry-pick or revert open; the tree was left as it is" {
		t.Errorf("failures = %+v", res.Failures)
	}

	if readFile(t, root, "a") != "a\ny\n" || res.Head == gittest.Run(t, root, "rev-parse", "HEAD") {
		t.Error("the tree and the commit must stay as the command left them")
	}
}

func TestVerifyOutInTheCheckout(t *testing.T) {
	root := newRepo(t, map[string]string{"a": "a\n", ".gitignore": "out/\n"})
	in := baselineInput(tools([]string{"echo n > n"}, "true", "", "", ""))
	in.Out = filepath.Join(root, "out")

	res := mustVerify(t, root, in)
	checkSummary(t, res, "green setup=pass test=pass lint=skipped format=skipped")
	checkClean(t, root)

	if res.Result != filepath.Join(root, "out", "verify-"+outName("main", "l")+".json") || !exists(res.Evidence) || !exists(filepath.Join(root, "out", "stray-"+outName("main", "l"), "n")) {
		t.Errorf("result = %+v", res)
	}

	in.Toolchain.Test = new(": > .gitignore; echo end")

	res = mustVerify(t, root, in)
	checkSummary(t, res, "red setup=pass test=fail lint=skipped format=skipped")
	checkList(t, "restored", res.Restored, []string{".gitignore"})
	checkList(t, "stray", res.Stray, []string{"n"})
	checkClean(t, root)

	if !strings.HasSuffix(readFile(t, "/", res.Evidence), "\nend\nexit=0\n") || !exists(filepath.Join(root, "out", "stray-"+outName("main", "l"), "n")) {
		t.Error("the evidence file or the stray directory did not stay in place")
	}
}

func TestVerifyFileNames(t *testing.T) {
	root := newRepo(t, map[string]string{"a": "a\n"})
	linked := filepath.Join(t.TempDir(), "linked")
	gittest.Run(t, root, "worktree", "add", "-q", "-b", "feature/x", linked)

	in := baselineInput(tools(nil, "echo n > n", "", "", ""))
	in.Branch = "feature/x"
	res := mustVerify(t, linked, in)

	out := filepath.Join(root, ".git", "aidevassist", "out")
	if res.Status != "green" || res.Result != filepath.Join(out, "verify-feature_x-l-"+sha("feature/x\x00l")+".json") || !exists(filepath.Join(out, "stray-"+outName("feature/x", "l"), "n")) {
		t.Errorf("result = %+v", res)
	}

	// A later run removes what this one left.
	in.Toolchain = tools(nil, "true", "", "", "")

	if mustVerify(t, linked, in); exists(filepath.Join(out, "stray-"+outName("feature/x", "l"))) {
		t.Error("the stray directory of the earlier run is still there")
	}

	// A branch or label whose readable name is the same has files of its own.
	in.Toolchain = tools(nil, "echo n > n", "", "", "")
	first := mustVerify(t, linked, in)

	other := filepath.Join(t.TempDir(), "other")
	gittest.Run(t, root, "worktree", "add", "-q", "-b", "feature_x", other)

	in.Branch = "feature_x"
	second := mustVerify(t, other, in)

	if first.Result == second.Result || first.Evidence == second.Evidence || !exists(first.Result) || !exists(first.Evidence) {
		t.Errorf("results %q and %q, want two files", first.Result, second.Result)
	}

	for _, res := range []*VerifyResult{first, second} {
		if got := readFile(t, "/", res.Result); !strings.Contains(got, `"result":"`+res.Result+`"`) {
			t.Errorf("%s holds another run: %s", res.Result, got)
		}
	}

	strays, err := filepath.Glob(filepath.Join(out, "stray-feature_x-l*", "n"))
	if err != nil || len(strays) != 2 {
		t.Errorf("stray files = %q, err = %v, want one per branch", strays, err)
	}
}

func TestVerifyErrors(t *testing.T) {
	t.Run("out cannot be created", func(t *testing.T) {
		root := newRepo(t, map[string]string{"a": "a\n"})
		file := filepath.Join(t.TempDir(), "file")
		writeFile(t, "/", file, "")

		in := baselineInput(tools(nil, "true", "", "", ""))
		in.Out = filepath.Join(file, "out")

		if res, err := verify(context.Background(), root, in, testLimits); err == nil || res != nil || !strings.Contains(err.Error(), "name another one with out") {
			t.Errorf("result = %+v, err = %v", res, err)
		}
	})

	t.Run("the tree cannot be cleaned", func(t *testing.T) {
		root := newRepo(t, map[string]string{"a": "a\n"})
		shell(t, root, "git init -q -b main mod; cd mod; echo a > f; git add f; "+gitCommit+"-m x")
		shell(t, root, "git add mod; "+gitCommit+"-m mod")

		in := baselineInput(tools(nil, "true", "", "", ""))
		old := mustVerify(t, root, in)
		in.Toolchain.Test = new("echo b > mod/f")

		if res, err := verify(context.Background(), root, in, testLimits); err == nil || res != nil || !strings.Contains(err.Error(), root) {
			t.Errorf("result = %+v, err = %v", res, err)
		}

		if exists(old.Result) || !exists(old.Evidence) {
			t.Error("the old result must be gone and the evidence file must stay")
		}
	})
}

func TestVerifyInterrupted(t *testing.T) {
	root := newRepo(t, map[string]string{"a": "a\n"})
	in := baselineInput(tools(nil, "true", "", "", ""))
	old := mustVerify(t, root, in)

	pid := filepath.Join(t.TempDir(), "pid")
	marker := filepath.Join(t.TempDir(), "marker")
	in.Toolchain = tools(nil, "echo x >> a; echo n > n; echo $$ > "+pid+"; sleep 60", "echo > "+marker, "", "")

	ctx := endAt(t, pid)

	res, err := verify(ctx, root, in, testLimits)
	if err == nil || res != nil || !strings.Contains(err.Error(), "interrupted") {
		t.Errorf("result = %+v, err = %v", res, err)
	}

	checkGone(t, waitForFile(pid))
	checkClean(t, root)

	if exists(old.Result) || exists(marker) || !strings.HasSuffix(readFile(t, "/", old.Evidence), "\nexit=interrupted\n") {
		t.Error("want no result file, no further command and the interruption in the evidence file")
	}

	if res, err := verify(ctx, root, in, testLimits); err == nil || res != nil {
		t.Errorf("ended before the start: result = %+v, err = %v", res, err)
	}
}

func TestVerifyDryRun(t *testing.T) {
	root := newRepo(t, map[string]string{"a": "a\n"})
	base := gittest.Run(t, root, "rev-parse", "HEAD")
	shell(t, root, "echo b > b; git add b; "+gitCommit+"-m b")

	marker := filepath.Join(t.TempDir(), "marker")
	command := "echo > " + marker
	in := finalInput(tools([]string{command}, command, "", command+" <files>", command), base)
	in.DryRun = true

	res := mustVerify(t, root, in)
	checkSummary(t, res, "dry_run setup=planned test=planned lint=skipped format=planned coverage=planned")
	checkList(t, "changed", res.Changed, []string{"b"})

	if exists(marker) || exists(filepath.Join(root, ".git", "aidevassist")) || res.Result != "" || res.Evidence != "" {
		t.Errorf("a dry run left something behind: %+v", res)
	}

	in.Branch = "other"
	if res := mustVerify(t, root, in); res.Status != "blocked" || exists(filepath.Join(root, ".git", "aidevassist")) {
		t.Errorf("result = %+v, want blocked without a file", res)
	}
}

func TestVerifyFormat(t *testing.T) {
	root := newRepo(t, map[string]string{"a": "a\n", "gone": "g\n"})
	base := gittest.Run(t, root, "rev-parse", "HEAD")
	shell(t, root, "echo > 'b c'; echo > \"q'q\"; echo > ./-dash; echo > $'n\\nl'; rm gone; git add -A; "+gitCommit+"-m x")

	log := filepath.Join(t.TempDir(), "log")
	command := `printf '%s\0' <files> >> ` + log
	changed := []string{"-dash", "b c", "n\nl", "q'q"}

	res := mustVerify(t, root, finalInput(tools(nil, "", "", command, ""), base))
	checkSummary(t, res, "green setup=skipped test=skipped lint=skipped format=pass coverage=skipped")
	checkList(t, "changed", res.Changed, changed)

	if got := readFile(t, "/", log); got != "./-dash\x00b c\x00n\nl\x00q'q\x00" {
		t.Errorf("arguments = %q", got)
	}

	want := "# format: " + command + "\n\n$ printf '%s\\0' \"$@\" >> " + log + "\n# \"$@\": './-dash' 'b c' 'n\nl' 'q'\\''q'\nexit=0\n"
	if got := readFile(t, "/", res.Evidence); res.Checks[3].Command != command || got != want {
		t.Errorf("check = %+v, evidence = %q, want the template there and %q here", res.Checks[3], got, want)
	}

	lim := testLimits
	lim.command = 1

	res = mustVerifyWith(t, root, finalInput(tools(nil, "", "", "test <files> != 'b c'", ""), base), lim)
	checkSummary(t, res, "red setup=skipped test=skipped lint=skipped format=pass format=fail format=pass format=pass coverage=skipped")

	head := gittest.Run(t, root, "rev-parse", "HEAD")
	res = mustVerify(t, root, finalInput(tools(nil, "", "", "false", ""), head))
	checkSummary(t, res, "green setup=skipped test=skipped lint=skipped format=skipped coverage=skipped")
}

// A file name is data: it never runs as text of the format command. Each of these commands took the
// name apart before, and the part between its quotes ran.
func TestVerifyFormatNeverRunsAFileName(t *testing.T) {
	for _, c := range []struct{ name, format, file string }{
		{"in an ANSI-C string", `echo $'it\'s <files>'`, "n;echo INJECTED > injected;"},
		{"after a backslash", `echo \<files>`, "a;echo INJECTED > injected;'b"},
		{"after a backslash in double quotes", `echo "\<files>"`, `x";echo INJECTED > injected;"y`},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := newRepo(t, map[string]string{"a": "a\n"})
			base := gittest.Run(t, root, "rev-parse", "HEAD")
			writeFile(t, root, c.file, "x\n")
			gittest.CommitAll(t, root, "x")

			res := mustVerify(t, root, finalInput(tools(nil, "", "", c.format, ""), base))
			if res.Status != "blocked" || !strings.Contains(res.Detail, "inside quotes or after a backslash") {
				t.Errorf("status = %q, detail = %q, want the command refused", res.Status, res.Detail)
			}

			if len(res.Stray) > 0 || exists(filepath.Join(root, "injected")) {
				t.Errorf("the file name ran as a command: stray = %q", res.Stray)
			}

			// The same name is one argument of a command that has the placeholder where it belongs.
			log := filepath.Join(t.TempDir(), "log")
			res = mustVerify(t, root, finalInput(tools(nil, "", "", `printf '%s\0' <files> >> `+log, ""), base))
			checkSummary(t, res, "green setup=skipped test=skipped lint=skipped format=pass coverage=skipped")

			if got := readFile(t, "/", log); got != c.file+"\x00" || len(res.Stray) > 0 {
				t.Errorf("arguments = %q, stray = %q, want the name alone", got, res.Stray)
			}
		})
	}
}

// A command that leaves a directory behind finds the tree of the second run as that of the first.
func TestVerifyTwiceWithANewDirectory(t *testing.T) {
	root := newRepo(t, map[string]string{"a": "a\n"})
	in := baselineInput(tools(nil, "mkdir gen && echo g > gen/g", "", "", ""))

	for run := range 2 {
		res := mustVerify(t, root, in)
		checkSummary(t, res, "green setup=skipped test=pass lint=skipped format=skipped")
		checkList(t, "stray", res.Stray, []string{"gen/g"})

		if exists(filepath.Join(root, "gen")) {
			t.Errorf("run %d left the directory behind", run)
		}
	}
}

func TestVerifyCoverage(t *testing.T) {
	root := newRepo(t, map[string]string{"a.ts": "1\n"})
	base := gittest.Run(t, root, "rev-parse", "HEAD")
	shell(t, root, "printf '1\\n2\\n3\\n' > a.ts; echo > b.md; git add -A; "+gitCommit+"-m x")

	// The report is a new file git does not ignore, so it is read before the tree is cleaned.
	in := finalInput(tools(nil, "true", "", "", `printf 'SF:a.ts\nDA:2,1\nDA:3,0\nend_of_record\n' > lcov.info`), base)
	in.CoverageReport = "lcov.info"

	res := mustVerify(t, root, in)
	checkSummary(t, res, "red setup=skipped test=pass lint=skipped format=skipped coverage=fail")
	checkList(t, "stray", res.Stray, []string{"lcov.info"})
	checkClean(t, root)

	want := &CoverageResult{Report: "lcov", Files: []FileCoverage{{"a.ts", 2, 1, 50}}, Unreported: []string{"b.md"}}
	if !reflect.DeepEqual(res.Coverage, want) {
		t.Errorf("coverage = %+v, want %+v", res.Coverage, want)
	}

	if len(res.Failures) != 1 || res.Failures[0].File != "a.ts" || res.Failures[0].Detail != "50 % of 2 changed lines ran, 80 % are needed" {
		t.Errorf("failures = %+v", res.Failures)
	}

	in.MinPercent = new(50)
	checkSummary(t, mustVerify(t, root, in), "green setup=skipped test=pass lint=skipped format=skipped coverage=pass")

	in.CoverageReport = ""

	res = mustVerify(t, root, in)
	if res.Status != "green" || res.Coverage.Report != "none" || !strings.Contains(res.Coverage.Note, "no coverage_report") {
		t.Errorf("without a report: status = %q, coverage = %+v", res.Status, res.Coverage)
	}

	in.Toolchain.Test = nil

	res = mustVerify(t, root, in)
	checkSummary(t, res, "green setup=skipped test=skipped lint=skipped format=skipped coverage=skipped")

	if res.Coverage == nil || res.Coverage.Report != "none" || !strings.Contains(res.Coverage.Note, "did not run") {
		t.Errorf("skipped check: coverage = %+v", res.Coverage)
	}
}

func TestVerifyUsesTheRealLimits(t *testing.T) {
	root := newRepo(t, map[string]string{"a": "a\n"})

	res, err := Verify(context.Background(), root, baselineInput(tools(nil, "true", "", "", "")))
	if err != nil {
		t.Fatal(err)
	}

	if checkSummary(t, res, "green setup=skipped test=pass lint=skipped format=skipped"); !slices.Equal(res.Stray, []string{}) {
		t.Errorf("stray = %q", res.Stray)
	}
}
