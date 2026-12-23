package lens

import (
	"context"
	"errors"
	"math"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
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

func TestDeclared(t *testing.T) {
	python := "class A:\n    x = 1\n    async def run(self):\n        y = 2\n\nprint(1)"
	script := "export async function load() {\n  const inner = 1\n  return inner\n}\nexport const top = {\n  a: 1,\n}"
	golang := "func (c *Client) Run(a int) error {\n\treturn nil\n}\ntype Foo struct {\n\tA int\n}"
	shell := "main() {\n  run\n}\nfunction warm_lsp {\n  go\n}"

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
			[]changedSymbol{{"a.go", "run", 5, 8}, {"a.go", "A", 1, 10}, {"a.go", "helper", 12, 14}}, 0},
		{"the same symbol twice", outline, []projcfg.LineRange{{First: 6, Last: 6}, {First: 7, Last: 7}},
			[]changedSymbol{{"a.go", "run", 5, 8}}, 0},
		{"partly and fully outside", outline, []projcfg.LineRange{{First: 14, Last: 17}, {First: 16, Last: 17}},
			[]changedSymbol{{"a.go", "helper", 12, 14}}, 1},
		{"an untracked file", outline, []projcfg.LineRange{{First: 1, Last: math.MaxInt}},
			[]changedSymbol{{"a.go", "A", 1, 10}, {"a.go", "run", 5, 8}, {"a.go", "helper", 12, 14}, {"a.go", "main", 21, 26}}, 0},
		{"removals", outline, []projcfg.LineRange{{First: 7, Last: 6}, {First: 1, Last: 0}},
			[]changedSymbol{{"a.go", "run", 5, 8}}, 1},
		{"no outline", outlineMapper("a.go", nil), []projcfg.LineRange{{First: 1, Last: math.MaxInt}}, nil, 1},
		{"no name", outlineMapper("a.go", []lsp.Symbol{{Kind: 12, EndLine: 3}}), []projcfg.LineRange{{First: 1, Last: 1}}, nil, 1},
		{"declaration lines", scan, []projcfg.LineRange{{First: 3, Last: math.MaxInt}},
			[]changedSymbol{{"a.py", "run", 2, 2}}, 0},
		{"removal after an indented and after a top-level line", scan, []projcfg.LineRange{{First: 4, Last: 3}, {First: 2, Last: 1}, {First: 1, Last: 0}},
			[]changedSymbol{{"a.py", "run", 2, 2}}, 2},
	}

	for _, c := range cases {
		found, outside := mapRanges(context.Background(), c.ranges, c.m)
		if !reflect.DeepEqual(found, c.want) || outside != c.outside {
			t.Errorf("%s: %+v, %d outside; want %+v, %d", c.name, found, outside, c.want, c.outside)
		}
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

	want := []changedSymbol{{"a.go", "One", 1, 1}, {"a.go", "Two", 2, 2}, {"a_test.go", "TestOne", 1, 1}}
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
