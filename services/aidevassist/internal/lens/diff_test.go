package lens

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/cbm"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/rg"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
)

// classOutline is an outline as the language servers give it: 0-based lines, parents before
// children. main and tmp are flat, as the shell server lists a function and its local variable.
var classOutline = []lsp.Symbol{
	{Name: "A", Kind: 5, Line: 0, EndLine: 9},
	{Name: "field", Kind: 8, Line: 1, EndLine: 1, Depth: 1},
	{Name: "constructor", Kind: 9, Line: 2, EndLine: 3, Depth: 1},
	{Name: "(*A).run", Kind: 6, Line: 4, EndLine: 7, Depth: 1},
	{Name: "local", Kind: 13, Line: 5, EndLine: 5, Depth: 2},
	{Name: "helper", Kind: 12, Line: 11, EndLine: 13},
	{Name: "inner", Kind: 12, Line: 12, EndLine: 12, Depth: 1},
	{Name: "main", Kind: 12, Line: 20, EndLine: 25},
	{Name: "tmp", Kind: 13, Line: 21, EndLine: 21},
}

func TestEnclosing(t *testing.T) {
	cases := []struct {
		name        string
		first, last int
		want        string
	}{
		{"method in a class", 6, 6, "(*A).run"},
		{"local variable of a method", 5, 5, "(*A).run"},
		{"field", 1, 1, "A"},
		{"constructor", 2, 2, "A"},
		{"function in a function", 12, 12, "helper"},
		{"flat shell list", 21, 21, "main"},
		{"outside", 15, 15, ""},
		{"removal inside a method", 5, 6, "(*A).run"},
		{"removal between two members", 7, 8, "A"},
		{"removal behind a class", 9, 10, ""},
		{"removal at the top of the file", -1, 0, ""},
	}

	for _, c := range cases {
		got, ok := enclosing(classOutline, c.first, c.last)
		if got.Name != c.want || ok != (c.want != "") {
			t.Errorf("%s: enclosing(%d, %d) = %q, %v; want %q", c.name, c.first, c.last, got.Name, ok, c.want)
		}
	}
}

// declared returns the declaration around a 1-based line and its line.
func declared(lines []string, rel string, line int) (name string, at int) {
	return newDeclarations(lines, rel).around(line)
}

func TestDeclared(t *testing.T) {
	python := "class A:\n    x = 1\n    async def run(self):\n        y = 2\n\nprint(1)"
	script := "export async function load() {\n  const inner = 1\n  return inner\n}\nexport const top = {\n  a: 1,\n}"
	golang := "func (c *Client) Run(a int) error {\n\treturn nil\n}\ntype Foo struct {\n\tA int\n}"
	shell := "main() {\n  run\n}\nfunction warm_lsp {\n  go\n}"

	nested := "def foo():\n    x()\nif DEBUG:\n    y()"
	block := "func foo() {\n}\n\nconst (\n\tX = 1\n)"
	signature := "def f(\n    a,\n) -> int:\n# note\n    return a\n\ndef g():\n    \"\"\"\n    class of users\n    type of x\n    \"\"\"\n    pass"
	brace := "main()\n{\n  run\n}"
	jsdoc := "export function foo() {\n  x()\n}\n\n/**\n * Adds.\n */\nexport function bar() {\n}"
	oneLine := "const x = 1\n\n/**\n * Adds.\n */"
	inner := "class A {\n  run() {}\n  /**\n   * y\n   */\n}"
	goComment := "func foo() {\n}\n/*\n  text\n*/"
	label := "func f() {\nouter:\n\tfor {\n\t\tbreak outer\n\t}\n}"
	raw := "func f() {\n\tq := `\nSELECT 1\n`\n\trun(q)\n}"
	triple := "def f():\n    s = \"\"\"\ntext\n\"\"\"\n    return s"
	heredoc := "main() {\n  cat <<-'EOF'\nbody\nEOF\n  done_\n}"
	unclosed := "def f():\n    x = 1 # \"\"\"\n    y = \"\"\"\ndef g():\n    pass"
	regex := "function f(s) {\n  return s.replace(/`/g, '')\n}\nfunction g() {\n  x\n}"
	types := "type J [4]int\nvar f [3]int\nvar g <-chan int\ntype M [N]struct{}\nvar p *[4]int"

	cases := []struct {
		file, text string
		line       int
		name       string
		at         int
	}{
		{"a.py", python, 1, "A", 1},
		{"a.py", python, 2, "A", 1},
		{"a.py", python, 3, "run", 3},
		{"a.py", python, 4, "run", 3},
		{"a.py", python, 5, "", 0},
		{"a.py", python, 6, "", 0},
		{"a.py", python, 99, "", 0},
		{"a.ts", script, 1, "load", 1},
		{"a.ts", script, 2, "load", 1},
		{"a.ts", script, 3, "load", 1},
		{"a.ts", script, 4, "", 0},
		{"a.ts", script, 5, "top", 5},
		{"a.ts", script, 6, "top", 5},
		{"a.go", golang, 1, "Run", 1},
		{"a.go", golang, 2, "Run", 1},
		{"a.go", golang, 5, "Foo", 4},
		{"a.sh", shell, 1, "main", 1},
		{"a.bats", shell, 2, "main", 1},
		{"a.sh", shell, 3, "", 0},
		{"a.bash", shell, 5, "warm_lsp", 4},
		{"a.py", nested, 2, "foo", 1},
		{"a.py", nested, 4, "", 0},
		{"a.go", block, 5, "", 0},
		{"a.py", signature, 5, "f", 1},
		{"a.py", signature, 10, "g", 7},
		{"a.py", signature, 11, "g", 7},
		{"a.go", "// type of users\nfunc (s *S) Str() {\n\tx\n}", 1, "", 0},
		{"a.ts", "  class of users\n  function of the thing", 1, "", 0},
		{"a.ts", "export const enum E {\n  A,\n}", 2, "E", 1},
		{"a.ts", "function *gen<T>() {\n  yield 1\n}", 2, "gen", 1},
		{"a.sh", brace, 3, "main", 1},
		{"a.ts", jsdoc, 6, "", 0},
		{"a.ts", jsdoc, 7, "", 0},
		{"a.ts", oneLine, 4, "", 0},
		{"a.ts", inner, 4, "A", 1},
		{"a.go", goComment, 4, "", 0},
		{"a.go", label, 2, "", 0},
		{"a.go", label, 4, "", 0},
		// Text at the left margin ends the declaration: rather none than a wrong one.
		{"a.go", raw, 3, "", 0},
		{"a.go", raw, 5, "", 0},
		{"a.py", triple, 3, "", 0},
		{"a.py", triple, 5, "", 0},
		{"a.sh", heredoc, 3, "", 0},
		{"a.sh", heredoc, 5, "", 0},
		{"a.py", unclosed, 5, "g", 4},
		{"a.ts", regex, 5, "g", 4},
		{"a.go", types, 1, "J", 1},
		{"a.go", types, 2, "f", 2},
		{"a.go", types, 3, "g", 3},
		{"a.go", types, 4, "M", 4},
		{"a.go", types, 5, "p", 5},
	}

	for _, c := range cases {
		if name, at := declared(strings.Split(c.text, "\n"), c.file, c.line); name != c.name || at != c.at {
			t.Errorf("%s:%d = %q at %d, want %q at %d", c.file, c.line, name, at, c.name, c.at)
		}
	}
}

func TestMapRanges(t *testing.T) {
	outline := outlineMapper("a.go", classOutline)
	scan := declarationMapper("a.py", strings.Split("class A:\n    def run(self):\n        y = 2\nprint(1)", "\n"))

	cases := []struct {
		name    string
		m       mapper
		ranges  []projcfg.LineRange
		want    []changedSymbol
		outside int
	}{
		{"a range over several symbols", outline, []projcfg.LineRange{{First: 8, Last: 12}},
			[]changedSymbol{{"a.go", "run", 5, 8, "A"}, {"a.go", "A", 1, 10, ""}, {"a.go", "helper", 12, 14, ""}}, 0},
		{"the same symbol twice", outline, []projcfg.LineRange{{First: 6, Last: 6}, {First: 7, Last: 7}},
			[]changedSymbol{{"a.go", "run", 5, 8, "A"}}, 0},
		{"partly and fully outside", outline, []projcfg.LineRange{{First: 14, Last: 17}, {First: 16, Last: 17}},
			[]changedSymbol{{"a.go", "helper", 12, 14, ""}}, 1},
		{"an untracked file", outline, []projcfg.LineRange{{First: 1, Last: math.MaxInt}},
			[]changedSymbol{{"a.go", "A", 1, 10, ""}, {"a.go", "run", 5, 8, "A"}, {"a.go", "helper", 12, 14, ""}, {"a.go", "main", 21, 26, ""}}, 0},
		{"removals", outline, []projcfg.LineRange{{First: 7, Last: 6}, {First: 1, Last: 0}},
			[]changedSymbol{{"a.go", "run", 5, 8, "A"}}, 1},
		{"no outline", outlineMapper("a.go", nil), []projcfg.LineRange{{First: 1, Last: math.MaxInt}}, nil, 1},
		{"no name", outlineMapper("a.go", []lsp.Symbol{{Kind: 12, EndLine: 3}}), []projcfg.LineRange{{First: 1, Last: 1}}, nil, 1},
		{"declaration lines", scan, []projcfg.LineRange{{First: 3, Last: math.MaxInt}},
			[]changedSymbol{{"a.py", "run", 2, 2, "A"}}, 0},
		{"removal after an indented and after a top-level line", scan, []projcfg.LineRange{{First: 4, Last: 3}, {First: 2, Last: 1}, {First: 1, Last: 0}},
			[]changedSymbol{{"a.py", "run", 2, 2, "A"}, {"a.py", "A", 1, 1, ""}}, 1},
	}

	for _, c := range cases {
		found, outside := mapRanges(context.Background(), c.ranges, c.m)
		if !reflect.DeepEqual(found, c.want) || outside != c.outside {
			t.Errorf("%s: %+v, %d outside; want %+v, %d", c.name, found, outside, c.want, c.outside)
		}
	}
}

func TestMapRangesAroundRemovalsInDeclarationLines(t *testing.T) {
	cases := []struct {
		name, text string
		r          projcfg.LineRange
		want       string
	}{
		{"first statement", "def save(user):\n    write(user)", projcfg.LineRange{First: 2, Last: 1}, "save"},
		{"after a blank line in a body", "def f():\n    a\n\n    b", projcfg.LineRange{First: 4, Last: 3}, "f"},
		{"last statement before the next method", "class A:\n    def a(self):\n        x\n\n    def b(self):\n        y", projcfg.LineRange{First: 4, Last: 3}, "a"},
		{"whole body", "function f() {\n}", projcfg.LineRange{First: 2, Last: 1}, "f"},
		{"end of a nested function", "function outer() {\n  function inner() {\n    a\n  }\n}", projcfg.LineRange{First: 4, Last: 3}, "inner"},
	}

	for _, c := range cases {
		rel := "a.py"
		if strings.HasPrefix(c.text, "func") {
			rel = "a.ts"
		}

		found, _ := mapRanges(context.Background(), []projcfg.LineRange{c.r}, declarationMapper(rel, strings.Split(c.text, "\n")))
		if len(found) != 1 || found[0].Name != c.want {
			t.Errorf("%s: %+v, want %s", c.name, found, c.want)
		}
	}
}

func TestMapRangesKeepsMethodsOfTheSameNameApart(t *testing.T) {
	lines := strings.Split("func (a A) Str() {\n}\nfunc (b *B) Str() {\n}", "\n")
	found, _ := mapRanges(context.Background(), []projcfg.LineRange{{First: 1, Last: 4}}, declarationMapper("a.go", lines))

	want := []changedSymbol{{"a.go", "Str", 1, 1, "A"}, {"a.go", "Str", 3, 3, "B"}}
	if !reflect.DeepEqual(found, want) {
		t.Errorf("found %+v, want %+v", found, want)
	}
}

func TestMapRangesIsLinearInTheLines(t *testing.T) {
	lines := append([]string{"ROWS = ["}, slices.Repeat([]string{"    1,"}, 100_000)...)
	start := time.Now()

	mapRanges(context.Background(), []projcfg.LineRange{{First: 1, Last: math.MaxInt}}, declarationMapper("a.py", lines))

	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("mapping took %s", took)
	}
}

// whole is an untracked file: every line changed.
func whole(rel string) projcfg.ChangedFile {
	return projcfg.ChangedFile{Path: rel, Lines: []projcfg.LineRange{{First: 1, Last: math.MaxInt}}}
}

func symbolNames(syms []changedSymbol) []string {
	names := []string{}
	for _, s := range syms {
		names = append(names, s.Name)
	}

	return names
}

// functions is an outline of one-line functions, one per line from the top.
func functions(names ...string) []lsp.Symbol {
	var out []lsp.Symbol
	for i, name := range names {
		out = append(out, lsp.Symbol{Name: name, Kind: kindFunction, Line: i, EndLine: i})
	}

	return out
}

func TestChangedSymbolsAsksForAbsolutePathsAndTakesTestsLast(t *testing.T) {
	root := tsRepo(t, map[string]string{"a_test.go": "x\n", "a.go": "x\ny\n"})
	lang := &fakeLanguage{byPath: map[string][]lsp.Symbol{abs(root, "a.go"): functions("One", "Two"), abs(root, "a_test.go"): functions("TestOne")}}

	var (
		res api.LensResult
		st  Stats
	)

	syms, partial := (&Env{LSP: &fakeProvider{lang: lang}}).changedSymbols(context.Background(), langParams(root), []projcfg.ChangedFile{whole("a_test.go"), whole("a.go")}, &res, &st)

	want := []changedSymbol{{"a.go", "One", 1, 1, ""}, {"a.go", "Two", 2, 2, ""}, {"a_test.go", "TestOne", 1, 1, ""}}
	if !reflect.DeepEqual(syms, want) || partial || res.Truncated || len(res.Gaps) != 0 {
		t.Errorf("symbols %+v, partial %v, result %+v; want %+v", syms, partial, res, want)
	}

	if !slices.Equal(lang.outlined, []string{abs(root, "a.go"), abs(root, "a_test.go")}) {
		t.Errorf("asked for %q, want absolute paths", lang.outlined)
	}

	if !st.LSP || !st.Cold || lang.released != 1 || !slices.Equal(res.Backends, []string{"lsp"}) {
		t.Errorf("stats %+v, released %d, backends %v; want one cold server, given back", st, lang.released, res.Backends)
	}
}

func TestChangedSymbolsStopsAtTheLimit(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.go": "x\n", "b.go": "x\n", "c.go": "x\n"})
	lang := &fakeLanguage{byPath: map[string][]lsp.Symbol{abs(root, "a.go"): functions("One", "Two", "Three")}}
	files := []projcfg.ChangedFile{whole("a.go"), whole("b.go"), whole("c.go")}

	cases := []struct {
		limit int
		files []projcfg.ChangedFile
		gap   string
	}{
		{2, files, "only the first 2 changed symbols were traced; 1 more and 2 files were left out"},
		{1, files[:1], "only the first 1 changed symbol was traced; 2 more were left out"},
		{3, files[:2], "only the first 3 changed symbols were traced; 1 file was left out"},
		{3, files[:1], ""},
	}

	for _, c := range cases {
		var (
			res api.LensResult
			st  Stats
		)

		p := langParams(root)
		p.EvidenceLimit = c.limit
		lang.outlined = nil

		syms, _ := (&Env{LSP: &fakeProvider{lang: lang}}).changedSymbols(context.Background(), p, c.files, &res, &st)

		if len(syms) != c.limit || strings.Join(res.Gaps, "|") != c.gap || res.Truncated != (c.gap != "") {
			t.Errorf("limit %d: %v, result %+v; want the gap %q", c.limit, symbolNames(syms), res, c.gap)
		}

		if len(lang.outlined) != 1 {
			t.Errorf("limit %d: read %q, want only the first file", c.limit, lang.outlined)
		}
	}
}

func TestChangedSymbolsCountsWhatItCannotTrace(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.go": "x\n", "docs/a.md": "# a\n", "b.yml": "a: 1\n"})
	if err := os.Symlink("a.go", abs(root, "link.go")); err != nil {
		t.Fatal(err)
	}

	lang := &fakeLanguage{byPath: map[string][]lsp.Symbol{abs(root, "a.go"): functions("One")}}

	var (
		res api.LensResult
		st  Stats
	)

	syms, partial := (&Env{LSP: &fakeProvider{lang: lang}}).changedSymbols(context.Background(), langParams(root), []projcfg.ChangedFile{
		whole("docs/a.md"), whole("b.yml"), whole("link.go"),
		{Path: "gone.go", Deleted: true}, {Path: "old.go", Deleted: true},
		{Path: "a.go", Lines: []projcfg.LineRange{{First: 1, Last: 3}, {First: 5, Last: 6}, {First: 9, Last: 9}}},
	}, &res, &st)

	want := []string{
		"3 changed files without symbols to trace, such as docs/a.md",
		"2 deleted files: what used them is not traced",
		"2 changed places outside any symbol",
	}

	if !slices.Equal(symbolNames(syms), []string{"One"}) || partial || res.Truncated || !slices.Equal(res.Gaps, want) {
		t.Errorf("symbols %+v, partial %v, result %+v; want the gaps %q", syms, partial, res, want)
	}

	if !slices.Equal(lang.outlined, []string{abs(root, "a.go")}) {
		t.Errorf("read %q, want only a.go: a symlink is never opened", lang.outlined)
	}
}

func TestChangedSymbolsWithoutAServerComeFromDeclarationLines(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.go": "func One() {\n\tx()\n}\n", "b.py": "def two():\n    pass\n", "big.go": strings.Repeat("// x\n", 500_000)})
	files := []projcfg.ChangedFile{whole("a.go"), whole("b.py"), whole("big.go")}

	cases := []struct {
		name    string
		prov    Provider
		timeout time.Duration
		gap     string
	}{
		{"no server", nil, time.Second, "language server unavailable: no language server for .go files; symbols taken from declaration lines"},
		{"failing server", &fakeProvider{err: errors.New("spawn failed")}, time.Second, "language server unavailable: spawn failed; symbols taken from declaration lines"},
		{"slow server", slowProvider{}, 600 * time.Millisecond, "language server unavailable: no answer within 300 ms; symbols taken from declaration lines"},
	}

	for _, c := range cases {
		var (
			res api.LensResult
			st  Stats
		)

		p := langParams(root)
		p.Timeout = c.timeout

		syms, partial := (&Env{LSP: c.prov}).changedSymbols(context.Background(), p, files, &res, &st)

		if !slices.Equal(symbolNames(syms), []string{"One", "two"}) || !partial || st.LSP || len(res.Backends) != 0 {
			t.Errorf("%s: symbols %+v, partial %v, result %+v", c.name, syms, partial, res)
		}

		if want := []string{c.gap, "1 changed file without symbols to trace, such as big.go"}; !slices.Equal(res.Gaps, want) {
			t.Errorf("%s: gaps %q, want %q", c.name, res.Gaps, want)
		}
	}
}

func TestChangedSymbolsNamesFilesItHadNoTimeFor(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.go": "x\n", "b.go": "x\n"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var (
		res api.LensResult
		st  Stats
	)

	syms, partial := (&Env{}).changedSymbols(ctx, langParams(root), []projcfg.ChangedFile{whole("a.go"), whole("b.go")}, &res, &st)

	if len(syms) != 0 || !partial || !res.Truncated || !slices.Equal(res.Gaps, []string{"2 changed files were not read: context canceled"}) {
		t.Errorf("symbols %+v, partial %v, result %+v", syms, partial, res)
	}
}

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()

	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// diffRepo commits before, tags the commit "base" and writes after into the working tree.
func diffRepo(t *testing.T, before, after map[string]string) string {
	t.Helper()

	root := tsRepo(t, before)
	gitRun(t, root, "init", "-q")
	gitRun(t, root, "add", "-A")
	gitRun(t, root, "commit", "-q", "-m", "base")
	gitRun(t, root, "tag", "base")

	for name, content := range after {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	return root
}

// twoChanged is a repository in which the bodies of One (lines 3 to 5) and Two (7 to 9) of a.go changed.
func twoChanged(t *testing.T) string {
	t.Helper()

	return diffRepo(t,
		map[string]string{"a.go": "package a\n\nfunc One() {\n}\n\nfunc Two() {\n}\n"},
		map[string]string{"a.go": "package a\n\nfunc One() {\n\tx()\n}\n\nfunc Two() {\n\ty()\n}\n"})
}

// twoOutlined serves the outline of a.go in twoChanged.
func twoOutlined(root string) *fakeProvider {
	return &fakeProvider{warm: true, lang: &fakeLanguage{byPath: map[string][]lsp.Symbol{abs(root, "a.go"): {
		{Name: "One", Kind: kindFunction, Line: 2, EndLine: 4},
		{Name: "Two", Kind: kindFunction, Line: 6, EndLine: 8},
	}}}}
}

func diffEnv(g Graph, prov Provider, search Searcher) *Env {
	return &Env{Search: search, LSP: prov, Graph: g, Git: projcfg.ExecGit{Bin: "git"}, Slots: make(chan struct{}, 2)}
}

func diffParams(root string) Params {
	return Params{Root: root, EvidenceLimit: 8, Timeout: 20 * time.Second}
}

var diffLens = api.Lens{ID: "d", Kind: api.KindImpact, Base: "base"}

func graphHit(root, name, file string, line, hop int) cbm.Hit {
	return cbm.Hit{Name: name, Path: abs(root, file), Line: line, Hop: hop}
}

// described lists the evidence of the lens itself, without companions.
func described(evs []api.Evidence) []string {
	out := []string{}

	for _, ev := range evs {
		if ev.Role != "companion" {
			out = append(out, fmt.Sprintf("%s:%d %s %s %d %s", ev.Path, ev.Line, ev.Symbol, ev.Role, ev.Hop, ev.Note))
		}
	}

	return out
}

func traced(g *fakeGraph) []string {
	names := []string{}
	for _, r := range g.reqs {
		names = append(names, r.Name)
	}

	return names
}

func TestImpactOfADiffTracesTheChangedSymbols(t *testing.T) {
	root := twoChanged(t)
	g := &fakeGraph{byName: map[string]graphAnswer{
		"One": {res: cbm.Result{Total: 3, Gaps: []string{"stale"}, Hits: []cbm.Hit{graphHit(root, "m", "m.go", 1, 1), graphHit(root, "shared", "s.go", 2, 1), graphHit(root, "far", "f.go", 3, 2)}}},
		"Two": {res: cbm.Result{Total: 2, Gaps: []string{"stale"}, Hits: []cbm.Hit{graphHit(root, "n", "n.go", 4, 1), graphHit(root, "shared", "s.go", 2, 1)}}},
	}}
	env := diffEnv(g, twoOutlined(root), &fakeSearch{})

	got, st := env.Run(context.Background(), diffParams(root), diffLens)

	want := []string{
		"m.go:1 m impact 1 through One", "n.go:4 n impact 1 through Two",
		"s.go:2 shared impact 1 through One", "f.go:3 far impact 2 through One",
	}
	if got.Status != api.LensResolved || !slices.Equal(described(got.Evidence), want) || got.Evidence[0].Via != "cbm" {
		t.Fatalf("result = %+v, want %q", got, want)
	}

	if got.Total != 4 || got.Truncated || got.Next != "" || !slices.Equal(got.Gaps, []string{"stale"}) || !slices.Equal(got.Backends, []string{"lsp", "cbm"}) || !st.LSP {
		t.Errorf("result = %+v, stats %+v", got, st)
	}

	req := cbm.Request{Name: "One", Path: "a.go", Dir: cbm.Inbound, Depth: 3, Limit: 8, StrictFile: true}
	if len(g.reqs) != 2 || g.reqs[0] != req || g.reqs[1].Name != "Two" {
		t.Fatalf("requests = %+v, want %+v first", g.reqs, req)
	}

	shallow := diffLens
	shallow.Depth = 1
	env.Run(context.Background(), diffParams(root), shallow)

	if len(g.reqs) != 4 || g.reqs[2].Depth != 1 {
		t.Errorf("requests = %+v, want the depth of the lens", g.reqs)
	}
}

func TestImpactOfAnUntrackedFileWithoutALanguageServer(t *testing.T) {
	root := diffRepo(t, map[string]string{"a.go": "package a\n"}, map[string]string{"new.go": "package a\n\nfunc Fresh() {\n}\n"})
	g := &fakeGraph{res: cbm.Result{Total: 1, Hits: []cbm.Hit{graphHit(root, "m", "m.go", 1, 1)}}}

	got, _ := diffEnv(g, nil, &fakeSearch{}).Run(context.Background(), diffParams(root), diffLens)

	if got.Status != api.LensPartial || !slices.Equal(traced(g), []string{"Fresh"}) || !hasGap(got.Gaps, "symbols taken from declaration lines") {
		t.Errorf("result = %+v, traced %v; want a partial answer for Fresh", got, traced(g))
	}
}

func TestImpactOfADiffWithoutSymbols(t *testing.T) {
	clean := diffRepo(t, map[string]string{"a.go": "package a\n"}, nil)
	docs := diffRepo(t, map[string]string{"a.md": "# a\n"}, map[string]string{"a.md": "# b\n"})
	removed := diffRepo(t, map[string]string{"a.go": "package a\n"}, nil)

	if err := os.Remove(abs(removed, "a.go")); err != nil {
		t.Fatal(err)
	}

	for root, gap := range map[string]string{
		clean:   "nothing changed since the merge base with base",
		docs:    "1 changed file without symbols to trace, such as a.md",
		removed: "1 deleted file: what used it is not traced",
	} {
		g := &fakeGraph{}
		got, _ := diffEnv(g, nil, &fakeSearch{}).Run(context.Background(), diffParams(root), diffLens)

		if got.Status != api.LensUnresolved || !slices.Equal(got.Gaps, []string{gap}) || len(g.reqs) != 0 || got.Truncated {
			t.Errorf("result = %+v, traced %v; want unresolved with %q", got, traced(g), gap)
		}
	}
}

func TestImpactOfADiffNamesMovedFiles(t *testing.T) {
	root := diffRepo(t, map[string]string{"a.go": "package a\n"}, nil)
	gitRun(t, root, "mv", "a.go", "b.go")

	got, _ := diffEnv(&fakeGraph{}, nil, &fakeSearch{}).Run(context.Background(), diffParams(root), diffLens)

	want := []string{"1 file was moved or changed without changed lines: what used it is not traced"}
	if got.Status != api.LensUnresolved || !slices.Equal(got.Gaps, want) {
		t.Errorf("result = %+v, want the gaps %q", got, want)
	}
}

func TestImpactOfADiffNamesTheContainerOfAMethod(t *testing.T) {
	root := diffRepo(t, map[string]string{"a.go": "package a\n"}, map[string]string{"new.go": "package a\n\nfunc (d *D) Str() {\n}\n"})
	g := &fakeGraph{res: cbm.Result{Total: 1, Hits: []cbm.Hit{graphHit(root, "m", "m.go", 1, 1)}}}

	got, _ := diffEnv(g, nil, &fakeSearch{}).Run(context.Background(), diffParams(root), diffLens)

	if len(g.reqs) != 1 || g.reqs[0].Container != "D" || len(got.Evidence) == 0 || got.Evidence[0].Note != "through D.Str" {
		t.Errorf("result = %+v, requests %+v", got, g.reqs)
	}
}

func TestImpactOfADiffNamesTheProblemWithTheBase(t *testing.T) {
	long := strings.Repeat("x", 200)
	root := diffRepo(t, map[string]string{"a.go": "package a\n"}, nil)
	gitRun(t, root, "tag", long)
	gitRun(t, root, "checkout", "-q", "--orphan", "other")

	l := diffLens

	for base, want := range map[string]string{long: `base and HEAD have no common history: "xx`, long + "y": `base names no commit: "xx`} {
		l.Base = base

		got, _ := diffEnv(&fakeGraph{}, nil, &fakeSearch{}).Run(context.Background(), diffParams(root), l)
		if got.Status != api.LensError || len(got.Gaps) != 1 || !strings.HasPrefix(got.Gaps[0], want) || len(got.Gaps[0]) > api.MaxGapLength {
			t.Errorf("result = %+v, want an error that starts with %s", got, want)
		}
	}

	env := diffEnv(&fakeGraph{}, nil, &fakeSearch{})
	env.Git.Bin = "/nonexistent/git"

	if got, _ := env.Run(context.Background(), diffParams(root), diffLens); got.Status != api.LensError || !hasGap(got.Gaps, "changed lines: ") {
		t.Errorf("without git: %+v", got)
	}
}

func TestImpactOfADiffNamesSymbolsLeftOutWithoutAnEvidenceGap(t *testing.T) {
	root := twoChanged(t)
	g := &fakeGraph{res: cbm.Result{Total: 1, Hits: []cbm.Hit{graphHit(root, "m", "m.go", 1, 1)}}}
	p := diffParams(root)
	p.EvidenceLimit = 1

	got, _ := diffEnv(g, twoOutlined(root), &fakeSearch{}).Run(context.Background(), p, diffLens)

	if !slices.Equal(traced(g), []string{"One"}) || !got.Truncated || got.Next != "refine" || got.Status != api.LensResolved {
		t.Errorf("result = %+v, traced %v", got, traced(g))
	}

	if want := []string{"only the first 1 changed symbol was traced; 1 more was left out"}; !slices.Equal(got.Gaps, want) {
		t.Errorf("gaps = %q, want %q", got.Gaps, want)
	}
}

func TestImpactOfADiffNamesEveryEvidenceCut(t *testing.T) {
	root := twoChanged(t)
	near := cbm.Result{Total: 2, Hits: []cbm.Hit{graphHit(root, "m", "m.go", 1, 1), graphHit(root, "n", "n.go", 1, 1)}}
	far := cbm.Result{Total: 2, Hits: []cbm.Hit{graphHit(root, "o", "o.go", 1, 2), graphHit(root, "p", "p.go", 1, 2)}}
	more := cbm.Result{Total: 23, Truncated: true, Hits: near.Hits}
	overlap := cbm.Result{Total: 3, Hits: []cbm.Hit{near.Hits[0], near.Hits[1], far.Hits[0]}}
	shared := cbm.Result{Total: 1, Hits: near.Hits[:1]}

	cases := []struct {
		name          string
		one, two      graphAnswer
		limit, tokens int
		gap           string
	}{
		{"evidence limit", graphAnswer{res: near}, graphAnswer{res: far}, 2, 0, "showing 2 of about 4 results; none shown for 1 changed symbol: Two"},
		{"shared place", graphAnswer{res: overlap}, graphAnswer{res: shared}, 2, 0, "showing 2 of about 3 results"},
		{"token budget", graphAnswer{res: near}, graphAnswer{res: far}, 8, 1, "showing 1 of about 4 results; none shown for 1 changed symbol: Two"},
		{"truncated trace", graphAnswer{res: more}, graphAnswer{res: far}, 8, 0, "showing 4 of about 23 results"},
		{"truncated text search", graphAnswer{res: near}, graphAnswer{err: cbm.ErrNotFound}, 8, 0, "showing 3 of about 40 results"},
		{"no cut", graphAnswer{res: near}, graphAnswer{res: far}, 8, 0, ""},
	}

	for _, c := range cases {
		search := &fakeSearch{res: rg.Result{Hits: []rg.Hit{{Path: "a.go", Line: 1}}, Total: 40, Truncated: true}}
		p := diffParams(root)
		p.EvidenceLimit, p.TokensPerLens = c.limit, c.tokens

		got, _ := diffEnv(&fakeGraph{byName: map[string]graphAnswer{"One": c.one, "Two": c.two}}, twoOutlined(root), search).Run(context.Background(), p, diffLens)

		var cuts strings.Builder

		for _, gap := range got.Gaps {
			if strings.HasPrefix(gap, "showing ") {
				cuts.WriteString(gap)
			}
		}

		cut := cuts.String()

		if cut != c.gap || got.Truncated != (c.gap != "") || (got.Next == "refine") != (c.gap != "") {
			t.Errorf("%s: result %+v, want the gap %q", c.name, got, c.gap)
		}

		if shown := fmt.Sprintf("showing %d of", len(described(got.Evidence))); c.gap != "" && !strings.HasPrefix(cut, shown) {
			t.Errorf("%s: gap %q, but %d places were returned", c.name, cut, len(described(got.Evidence)))
		}
	}
}

func TestImpactOfADiffSearchesSymbolsTheGraphDoesNotKnow(t *testing.T) {
	root := diffRepo(t, map[string]string{"a.go": "package a\n\nfunc One() {\n}\n"}, map[string]string{"a.go": "package a\n\nfunc One() {\n\tx()\n}\n"})
	prov := &fakeProvider{lang: &fakeLanguage{syms: []lsp.Symbol{{Name: "One", Kind: kindFunction, Line: 2, EndLine: 4}}}}
	search := &fakeSearch{res: rg.Result{Total: 5, Hits: []rg.Hit{{Path: "a.go", Line: 3}, {Path: "../x.go", Line: 1}, {Path: "b.go", Line: 1}, {Path: "b.go", Line: 2}, {Path: "c.go", Line: 3}}}}
	p := diffParams(root)
	p.EvidenceLimit = 2

	l := diffLens
	l.Scope = []string{"*.go"}

	got, _ := diffEnv(&fakeGraph{err: cbm.ErrNotFound}, prov, search).Run(context.Background(), p, l)

	want := []string{"b.go:1 One mention 0 through One", "c.go:3 One mention 0 through One"}
	if got.Status != api.LensPartial || !slices.Equal(described(got.Evidence), want) || got.Total != 3 || !got.Truncated || !slices.Equal(got.Backends, []string{"lsp", "rg"}) {
		t.Errorf("result = %+v, want %q", got, want)
	}

	if want := []string{"1 changed symbol is not in the code graph; showing text matches", "showing 2 of about 3 results"}; !slices.Equal(got.Gaps, want) {
		t.Errorf("gaps = %q, want %q", got.Gaps, want)
	}

	if q := (rg.Query{Root: root, Pattern: "One", Word: true, Globs: l.Scope, Limit: 2 * spreadFactor}); len(search.calls) != 1 || !reflect.DeepEqual(search.calls[0], q) {
		t.Errorf("searches = %+v, want %+v", search.calls, q)
	}
}

func TestImpactOfADiffWithAFailingGraphOrSearch(t *testing.T) {
	root := twoChanged(t)
	found := graphAnswer{res: cbm.Result{Total: 1, Hits: []cbm.Hit{graphHit(root, "m", "m.go", 1, 1)}}}
	unknown := graphAnswer{err: cbm.ErrNotFound}
	broken := graphAnswer{err: errors.New("boom")}
	mention := rg.Result{Total: 1, Hits: []rg.Hit{{Path: "b.go", Line: 1}}}

	cases := []struct {
		name     string
		one, two graphAnswer
		search   *fakeSearch
		status   api.LensStatus
		places   int
		traces   int
		gaps     []string
	}{
		{"first trace fails", broken, found, &fakeSearch{res: mention}, api.LensError, 0, 1,
			[]string{"code graph unavailable: boom", "2 changed symbols were not traced"}},
		{"second trace fails", found, broken, &fakeSearch{res: mention}, api.LensPartial, 1, 2,
			[]string{"code graph unavailable: boom", "1 changed symbol was not traced"}},
		{"unknown, then a failure", unknown, broken, &fakeSearch{res: mention}, api.LensPartial, 1, 2,
			[]string{"1 changed symbol is not in the code graph; showing text matches", "code graph unavailable: boom", "1 changed symbol was not traced"}},
		{"unknown without a mention, then a failure", unknown, broken, &fakeSearch{}, api.LensError, 0, 2,
			[]string{"1 changed symbol is not in the code graph; showing text matches", "code graph unavailable: boom", "1 changed symbol was not traced"}},
		{"not indexed", graphAnswer{err: cbm.ErrNotIndexed}, found, &fakeSearch{}, api.LensUnresolved, 0, 1,
			[]string{"the project is not indexed in the code graph and reindexing is off", "2 changed symbols were not traced"}},
		{"search fails", unknown, unknown, &fakeSearch{err: errors.New("rg broke")}, api.LensError, 0, 2,
			[]string{"2 changed symbols are not in the code graph and were not searched: rg broke", "no result from the code graph"}},
		{"search fails beside a trace", unknown, found, &fakeSearch{err: errors.New("rg broke")}, api.LensPartial, 1, 2,
			[]string{"1 changed symbol is not in the code graph and was not searched: rg broke"}},
	}

	for _, c := range cases {
		g := &fakeGraph{byName: map[string]graphAnswer{"One": c.one, "Two": c.two}}

		got, _ := diffEnv(g, twoOutlined(root), c.search).Run(context.Background(), diffParams(root), diffLens)

		if got.Status != c.status || len(described(got.Evidence)) != c.places || len(g.reqs) != c.traces || !slices.Equal(got.Gaps, c.gaps) {
			t.Errorf("%s: result %+v after %d traces; want %s, %d places, %d traces, gaps %q", c.name, got, len(g.reqs), c.status, c.places, c.traces, c.gaps)
		}
	}
}

// stallingGraph answers the first trace and lets the others run into the timeout.
type stallingGraph struct {
	first cbm.Result
	calls int
}

func (s *stallingGraph) Trace(ctx context.Context, _ string, _ cbm.Request) (cbm.Result, error) {
	s.calls++
	if s.calls == 1 {
		return s.first, nil
	}

	<-ctx.Done()

	return cbm.Result{}, fmt.Errorf("cbm trace_path: %w", ctx.Err())
}

func TestImpactOfADiffKeepsWhatItHasAtTheTimeout(t *testing.T) {
	root := twoChanged(t)
	g := &stallingGraph{first: cbm.Result{Total: 1, Hits: []cbm.Hit{graphHit(root, "m", "m.go", 1, 1)}}}
	p := diffParams(root)
	p.Timeout = 2 * time.Second

	got, _ := diffEnv(g, twoOutlined(root), &fakeSearch{}).Run(context.Background(), p, diffLens)

	want := []string{"code graph unavailable: timeout after 2000 ms", "1 changed symbol was not traced"}
	if got.Status != api.LensPartial || len(got.Evidence) != 1 || !slices.Equal(got.Gaps, want) {
		t.Errorf("result = %+v, want one place and the gaps %q", got, want)
	}
}

func TestImpactWithoutABaseIsUnchanged(t *testing.T) {
	root := twoChanged(t)
	g := &fakeGraph{res: cbm.Result{Total: 23, Truncated: true, Hits: []cbm.Hit{graphHit(root, "m", "m.go", 1, 1)}}}

	got, _ := diffEnv(g, twoOutlined(root), &fakeSearch{}).Run(context.Background(), diffParams(root), api.Lens{ID: "i", Kind: api.KindImpact, Symbol: "One"})

	if len(g.reqs) != 1 || len(got.Gaps) != 0 || !got.Truncated || got.Total != 23 {
		t.Errorf("result = %+v after %d traces; want one trace and no gap", got, len(g.reqs))
	}
}

// A link that replaces a changed file must not make the scan read a file outside the repository.
func TestReadLinesStaysInTheRepository(t *testing.T) {
	root, outside := t.TempDir(), filepath.Join(t.TempDir(), "secret.py")

	if err := os.WriteFile(outside, []byte("def secret():\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(outside, filepath.Join(root, "a.py")); err != nil {
		t.Fatal(err)
	}

	if lines, err := readLines(root, "a.py"); err == nil {
		t.Errorf("readLines = %q, want an error", lines)
	}
}

func TestOutlineMapperNames(t *testing.T) {
	cases := []struct {
		rel, label, want string
	}{
		{"a.ts", "run", "run"},
		{"a.ts", "$run_2", "$run_2"},
		{"a.ts", "#run", "#run"},
		{"a.go", "(*A).run", "run"},
		{"a.go", "(A).run", "run"},
		{"a.go", "(*List[K, V]).Push", "Push"},
		{"a.sh", "do-it", "do-it"},
		{"a.sh", "ns::do", "ns::do"},
		{"a.ts", "do-it", ""},
		{"a.ts", `describe("a.b") callback`, ""},
		{"a.ts", `describe("x") callback`, ""},
		{"a.ts", "default", ""},
		{"a.ts", "<function>", ""},
	}

	for _, c := range cases {
		m := outlineMapper(c.rel, []lsp.Symbol{{Name: c.label, Kind: kindFunction, EndLine: 3}})

		s, ok := m.find(2, 2)
		if ok != (c.want != "") || s.Name != c.want {
			t.Errorf("%s %q: got %q, %v, want %q", c.rel, c.label, s.Name, ok, c.want)
		}
	}
}

// A lens with a base asks the graph once per changed symbol, and each question counts.
func TestImpactOfADiffCountsEveryGraphLookup(t *testing.T) {
	root := twoChanged(t)
	cached := graphAnswer{res: cbm.Result{Cached: true}}
	asked := graphAnswer{}

	cases := map[string]struct {
		one, two     graphAnswer
		hits, misses int
	}{
		"both cached":                {cached, cached, 2, 0},
		"one cached":                 {cached, asked, 1, 1},
		"unknown symbol":             {graphAnswer{err: cbm.ErrNotFound}, cached, 1, 1},
		"a failure ends the lookups": {graphAnswer{err: errors.New("boom")}, cached, 0, 1},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			g := &fakeGraph{byName: map[string]graphAnswer{"One": c.one, "Two": c.two}}

			_, st := diffEnv(g, twoOutlined(root), &fakeSearch{}).Run(context.Background(), diffParams(root), diffLens)

			if st.GraphHits != c.hits || st.GraphMisses != c.misses {
				t.Errorf("stats = %+v, want %d graph hits and %d graph misses", st, c.hits, c.misses)
			}
		})
	}
}

// The file type follows from the extension in any case, as for the declaration patterns.
func TestHasDeclarationsIgnoresTheCaseOfTheExtension(t *testing.T) {
	for rel, want := range map[string]bool{"a.py": true, "A.PY": true, "stubs/B.Pyi": true, "T.BATS": true, "a.go": true, "NOTES.MD": false, "py": false} {
		if got := hasDeclarations(rel); got != want {
			t.Errorf("hasDeclarations(%q) = %v, want %v", rel, got, want)
		}
	}
}
