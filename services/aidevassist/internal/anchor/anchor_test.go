package anchor

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/search"
)

type fakeLang struct {
	syms  map[string][]lsp.Symbol // by absolute path
	err   error
	asked []string
}

func (f *fakeLang) DocumentSymbols(_ context.Context, path string) ([]lsp.Symbol, error) {
	f.asked = append(f.asked, filepath.Base(path))

	return f.syms[path], f.err
}

type fakeSearch struct {
	res search.Result
	err error
	q   search.Query
}

func (f *fakeSearch) Search(_ context.Context, q search.Query) (search.Result, error) {
	f.q = q

	return f.res, f.err
}

func repo(t *testing.T, files map[string]string) string {
	t.Helper()

	root := t.TempDir()

	for name, content := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	return root
}

func TestExplicitPositionWithColumnInBytes(t *testing.T) {
	root := repo(t, map[string]string{"a.ts": "é = foo(1);\n"})

	// 1-based byte column 6 is "f" after "é = " (é takes 2 bytes): UTF-16 column 4.
	got, gaps, err := (&Resolver{}).Resolve(context.Background(), root, api.Lens{Kind: api.KindDefinition, At: &api.Pos{Path: "a.ts", Line: 1, Character: 6}})
	if err != nil || len(gaps) != 0 || got.Path != filepath.Join(root, "a.ts") || got.Line != 0 || got.Char != 4 {
		t.Errorf("got %+v, gaps %v, err %v", got, gaps, err)
	}
}

func TestPositionWithoutColumnFindsTheNameOnTheLine(t *testing.T) {
	root := repo(t, map[string]string{"a.ts": "  const x = helper(call);\n"})

	got, _, err := (&Resolver{}).Resolve(context.Background(), root, api.Lens{Kind: api.KindDefinition, Symbol: "helper", At: &api.Pos{Path: "a.ts", Line: 1}})
	if err != nil || got.Char != 12 {
		t.Errorf("got %+v, err %v; want the column of helper", got, err)
	}

	got, _, _ = (&Resolver{}).Resolve(context.Background(), root, api.Lens{Kind: api.KindDefinition, Symbol: "absent", At: &api.Pos{Path: "a.ts", Line: 1}})
	if got.Char != 2 {
		t.Errorf("without the name on the line the first non-space column is used, got %d", got.Char)
	}
}

func TestPositionErrors(t *testing.T) {
	root := repo(t, map[string]string{"a.ts": "x\n"})
	r := &Resolver{}

	for name, l := range map[string]api.Lens{
		"missing file":  {Kind: api.KindDefinition, At: &api.Pos{Path: "nope.ts", Line: 1}},
		"line too high": {Kind: api.KindDefinition, At: &api.Pos{Path: "a.ts", Line: 9}},
		"nothing given": {Kind: api.KindDefinition, Query: "where is the thing used?"},
	} {
		if _, _, err := r.Resolve(context.Background(), root, l); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

// Opening a named pipe waits for a writer that never comes; a position in one is an error at once.
func TestANamedPipeIsNotRead(t *testing.T) {
	root := repo(t, map[string]string{"a.ts": "x\n"})
	if err := syscall.Mkfifo(filepath.Join(root, "pipe.ts"), 0o600); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)

	go func() {
		_, err := fromPosition(root, &api.Pos{Path: "pipe.ts", Line: 1}, "x")
		if err == nil {
			done <- errors.New("fromPosition read a named pipe")

			return
		}

		if got := (&source{root: root}).line("pipe.ts", 1); got != "" {
			done <- fmt.Errorf("line = %q, want nothing", got)

			return
		}

		done <- nil
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reading a named pipe did not return")
	}
}

func TestSymbolIsFoundThroughTheOutlineOfACandidateFile(t *testing.T) {
	root := repo(t, map[string]string{
		"use.ts": "import { run } from './def';\nrun();\n",
		"def.ts": "export function run() {}\n",
	})

	lang := &fakeLang{syms: map[string][]lsp.Symbol{
		filepath.Join(root, "def.ts"): {{Name: "run", Kind: 12, Line: 0, EndLine: 0, SelLine: 0, SelChar: 16}},
	}}
	search := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "use.ts", Line: 1}, {Path: "use.ts", Line: 2}, {Path: "def.ts", Line: 1}}, Total: 3}}

	got, gaps, err := (&Resolver{Lang: lang, Search: search}).Resolve(context.Background(), root, api.Lens{Kind: api.KindReferences, Symbol: "run"})
	if err != nil || len(gaps) != 0 || got.Path != filepath.Join(root, "def.ts") || got.Line != 0 || got.Char != 16 {
		t.Errorf("got %+v, gaps %v, err %v", got, gaps, err)
	}

	if !search.q.Word || search.q.Pattern != "run" {
		t.Errorf("search = %+v, want the symbol as a word", search.q)
	}

	// Declaration-like lines are tried first, so the outline of use.ts is not even requested.
	if len(lang.asked) != 1 || lang.asked[0] != "def.ts" {
		t.Errorf("outlines requested = %v, want only def.ts", lang.asked)
	}
}

func TestAmbiguousSymbolReportsTheChoice(t *testing.T) {
	root := repo(t, map[string]string{"a.ts": "function dup() {}\n", "b.ts": "function dup() {}\n"})

	lang := &fakeLang{syms: map[string][]lsp.Symbol{
		filepath.Join(root, "a.ts"): {{Name: "dup", SelLine: 0, SelChar: 9}},
		filepath.Join(root, "b.ts"): {{Name: "dup", SelLine: 0, SelChar: 9}},
	}}
	search := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "a.ts", Line: 1}, {Path: "b.ts", Line: 1}}, Total: 2}}

	got, gaps, err := (&Resolver{Lang: lang, Search: search}).Resolve(context.Background(), root, api.Lens{Kind: api.KindDefinition, Symbol: "dup"})
	if err != nil || got.Path != filepath.Join(root, "a.ts") || len(gaps) != 1 || !strings.Contains(gaps[0], "ambiguous") || !strings.Contains(gaps[0], "a.ts:1") {
		t.Errorf("got %+v, gaps %v, err %v", got, gaps, err)
	}
}

func TestShallowestSymbolWins(t *testing.T) {
	root := repo(t, map[string]string{"a.ts": "class A { run() {} }\nfunction run() {}\n"})

	lang := &fakeLang{syms: map[string][]lsp.Symbol{filepath.Join(root, "a.ts"): {
		{Name: "A", SelLine: 0}, {Name: "run", Depth: 1, SelLine: 0, SelChar: 10}, {Name: "run", Depth: 0, SelLine: 1, SelChar: 9},
	}}}
	search := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "a.ts", Line: 2}}, Total: 1}}

	got, _, err := (&Resolver{Lang: lang, Search: search}).Resolve(context.Background(), root, api.Lens{Kind: api.KindDefinition, Symbol: "run"})
	if err != nil || got.Line != 1 || got.Char != 9 {
		t.Errorf("got %+v, err %v; want the top-level run", got, err)
	}
}

func TestFallsBackToTheTextHitWhenTheOutlineHasNoMatch(t *testing.T) {
	root := repo(t, map[string]string{"a.ts": "// nothing\nexport const handler = () => 1;\n"})

	lang := &fakeLang{}
	search := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "a.ts", Line: 2}}, Total: 1}}

	got, gaps, err := (&Resolver{Lang: lang, Search: search}).Resolve(context.Background(), root, api.Lens{Kind: api.KindDefinition, Symbol: "handler"})
	if err != nil || got.Line != 1 || got.Char != 13 || len(gaps) != 1 || !strings.Contains(gaps[0], "text search") {
		t.Errorf("got %+v, gaps %v, err %v", got, gaps, err)
	}
}

func TestSymbolWithoutAnyHitIsAnError(t *testing.T) {
	root := repo(t, nil)

	if _, _, err := (&Resolver{Lang: &fakeLang{}, Search: &fakeSearch{}}).Resolve(context.Background(), root, api.Lens{Kind: api.KindDefinition, Symbol: "ghost"}); err == nil || !strings.Contains(err.Error(), "ghost") {
		t.Errorf("err = %v, want a not-found error naming the symbol", err)
	}
}

func TestIdentifierQueryServesAsSymbol(t *testing.T) {
	root := repo(t, map[string]string{"a.ts": "function go1() {}\n"})

	search := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "a.ts", Line: 1}}, Total: 1}}
	lang := &fakeLang{syms: map[string][]lsp.Symbol{filepath.Join(root, "a.ts"): {{Name: "go1", SelChar: 9}}}}

	if _, _, err := (&Resolver{Lang: lang, Search: search}).Resolve(context.Background(), root, api.Lens{Kind: api.KindDefinition, Query: "go1"}); err != nil || search.q.Pattern != "go1" {
		t.Errorf("err %v, pattern %q", err, search.q.Pattern)
	}
}

func TestBackendErrorsPropagate(t *testing.T) {
	root := repo(t, map[string]string{"a.ts": "function f() {}\n"})
	boom := errors.New("boom")

	if _, _, err := (&Resolver{Lang: &fakeLang{}, Search: &fakeSearch{err: boom}}).Resolve(context.Background(), root, api.Lens{Kind: api.KindDefinition, Symbol: "f"}); !errors.Is(err, boom) {
		t.Errorf("search error: %v", err)
	}

	// An outline that fails for a candidate does not stop the text fallback.
	search := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "a.ts", Line: 1}}, Total: 1}}
	if got, gaps, err := (&Resolver{Lang: &fakeLang{err: boom}, Search: search}).Resolve(context.Background(), root, api.Lens{Kind: api.KindDefinition, Symbol: "f"}); err != nil || got.Line != 0 || len(gaps) == 0 {
		t.Errorf("outline error: got %+v, gaps %v, err %v", got, gaps, err)
	}
}

func TestOutlineFileFromAtOrScope(t *testing.T) {
	if p, ok := OutlineFile(api.Lens{At: &api.Pos{Path: "src/a.ts", Line: 1}}); !ok || p != "src/a.ts" {
		t.Errorf("at: %q %v", p, ok)
	}

	if p, ok := OutlineFile(api.Lens{Scope: []string{"src/**", "lib/b.ts"}}); !ok || p != "lib/b.ts" {
		t.Errorf("scope: %q %v", p, ok)
	}

	if _, ok := OutlineFile(api.Lens{Scope: []string{"src/**"}}); ok {
		t.Error("a glob is not a file")
	}
}

// A symbol with many hits in one file must not read that file once per hit.
func TestSourceReadsEachFileOnce(t *testing.T) {
	root := repo(t, map[string]string{"a.ts": "one\r\ntwo\n"})
	src := source{root: root}

	if got := src.line("a.ts", 1); got != "one" {
		t.Errorf("line 1 = %q, want it without the line end", got)
	}

	if err := os.Remove(filepath.Join(root, "a.ts")); err != nil {
		t.Fatal(err)
	}

	if got := src.line("a.ts", 2); got != "two" {
		t.Errorf("line 2 = %q, want it from the first read", got)
	}

	for name, got := range map[string]string{
		"line 0":         src.line("a.ts", 0),
		"line past end":  src.line("a.ts", 9),
		"missing file":   src.line("gone.ts", 1),
		"missing, again": src.line("gone.ts", 1),
	} {
		if got != "" {
			t.Errorf("%s = %q, want nothing", name, got)
		}
	}
}

// The text search ignores case for a lower-case name, so a hit can hold another spelling only.
func TestAHitWithoutTheNameIsNoCandidate(t *testing.T) {
	root := repo(t, map[string]string{"a.go": "func Run() {}\n", "b.go": "\tx := run\n"})
	fake := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "a.go", Line: 1}, {Path: "b.go", Line: 1}}, Total: 2}}

	got, gaps, err := (&Resolver{Lang: &fakeLang{}, Search: fake}).Resolve(context.Background(), root, api.Lens{Kind: api.KindDefinition, Symbol: "run"})
	if err != nil || got.Path != filepath.Join(root, "b.go") || got.Line != 0 || got.Char != 6 || len(gaps) != 1 {
		t.Errorf("got %+v, gaps %v, err %v; want the hit that holds run", got, gaps, err)
	}

	fake.res = search.Result{Hits: []search.Hit{{Path: "a.go", Line: 1}}, Total: 1}

	if got, _, err := (&Resolver{Lang: &fakeLang{}, Search: fake}).Resolve(context.Background(), root, api.Lens{Kind: api.KindDefinition, Symbol: "run"}); err == nil || !strings.Contains(err.Error(), "run was not found") {
		t.Errorf("got %+v, err %v; want a not-found error", got, err)
	}
}

// Without an outline entry the anchor is a text hit; a language server must be able to read its file.
func TestTheTextAnchorPrefersAFileALanguageServerReads(t *testing.T) {
	root := repo(t, map[string]string{"AGENTS.md": "call handler here\n", "z.go": "\tx := handler()\n"})
	fake := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "AGENTS.md", Line: 1}, {Path: "z.go", Line: 1}}, Total: 2}}

	got, gaps, err := (&Resolver{Lang: &fakeLang{}, Search: fake}).Resolve(context.Background(), root, api.Lens{Kind: api.KindReferences, Symbol: "handler"})
	if err != nil || got.Path != filepath.Join(root, "z.go") || got.Char != 6 || len(gaps) != 1 || !strings.Contains(gaps[0], "text search") {
		t.Errorf("got %+v, gaps %v, err %v; want the hit in z.go", got, gaps, err)
	}

	fake.res = search.Result{Hits: []search.Hit{{Path: "AGENTS.md", Line: 1}}, Total: 1}

	got, _, err = (&Resolver{Lang: &fakeLang{}, Search: fake}).Resolve(context.Background(), root, api.Lens{Kind: api.KindReferences, Symbol: "handler"})
	if err != nil || got.Path != filepath.Join(root, "AGENTS.md") || got.Char != 5 {
		t.Errorf("got %+v, err %v; want the only hit", got, err)
	}
}

// In a shell file the dollar in front of a name is no part of it; in TypeScript it is.
func TestADollarInFrontOfAName(t *testing.T) {
	root := repo(t, map[string]string{"a.sh": "echo \"$MY_VERSION $VERSION\"\n", "a.ts": "f($VERSION);\n"})

	for file, want := range map[string]int{"a.sh": 19, "a.ts": 0} {
		got, _, err := (&Resolver{}).Resolve(context.Background(), root, api.Lens{Kind: api.KindDefinition, Symbol: "VERSION", At: &api.Pos{Path: file, Line: 1}})
		if err != nil || got.Char != want {
			t.Errorf("%s: %+v, %v; want column %d", file, got, err, want)
		}
	}

	// A name written with its dollar: the dollar is no place of a name in a shell file.
	for file, want := range map[string]int{"a.sh": 19, "a.ts": 2} {
		for _, l := range []api.Lens{{Symbol: "$VERSION"}, {Query: "$VERSION"}} {
			l.Kind, l.At = api.KindDefinition, &api.Pos{Path: file, Line: 1}

			got, _, err := (&Resolver{}).Resolve(context.Background(), root, l)
			if err != nil || got.Char != want {
				t.Errorf("$VERSION in %s: %+v, %v; want column %d", file, got, err, want)
			}
		}
	}

	if got := wordIndex("a.sh", "echo $", "$"); got != 5 {
		t.Errorf("a dollar alone stands at %d, want 5", got)
	}

	// The same for a hit of the text search.
	for file, found := range map[string]bool{"a.sh": true, "a.ts": false} {
		hits := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: file, Line: 1}}, Total: 1}}

		got, _, err := (&Resolver{Search: hits}).Resolve(context.Background(), root, api.Lens{Kind: api.KindDefinition, Symbol: "VERSION"})
		if (err == nil) != found || found && got.Char != 19 {
			t.Errorf("%s: %+v, %v; want it found: %v", file, got, err, found)
		}
	}
}

// literalSearch finds a word as the text search does, and says which words were asked for.
type literalSearch struct {
	files map[string]string
	asked []string
}

func (f *literalSearch) Search(_ context.Context, q search.Query) (search.Result, error) {
	f.asked = append(f.asked, q.Pattern)

	var res search.Result

	for _, name := range slices.Sorted(maps.Keys(f.files)) {
		for i, line := range strings.Split(f.files[name], "\n") {
			if strings.Contains(line, q.Pattern) && (q.Skip == nil || !q.Skip(name)) && len(res.Hits) < q.Limit {
				res.Hits = append(res.Hits, search.Hit{Path: name, Line: i + 1})
			}
		}
	}

	return res, nil
}

// No declaration of a shell file has the dollar, so a name written with it is searched and compared without.
func TestANameWithItsDollarAndNoPosition(t *testing.T) {
	files := map[string]string{
		"a.sh": "echo \"$VERSION\"\n", "b.sh": "# the release\nVERSION=1\n",
		"c.ts": "f($store);\n", "d.ts": "const store = 1;\nconst $store = 2;\n",
		// More uses than the anchor looks at, in files in front of the declaration.
		"a.yml": strings.Repeat("run: $VERSION\n", 2*maxHits),
	}
	root := repo(t, files)
	lang := &fakeLang{syms: map[string][]lsp.Symbol{
		filepath.Join(root, "b.sh"): {{Name: "VERSION", SelLine: 1}},
		filepath.Join(root, "d.ts"): {{Name: "store", SelLine: 0, SelChar: 6}, {Name: "$store", SelLine: 1, SelChar: 6}},
	}}

	for _, c := range []struct {
		name string
		want Anchor
		gaps int
	}{
		{"$VERSION", Anchor{Path: "b.sh", Line: 1}, 0},
		{"VERSION", Anchor{Path: "b.sh", Line: 1}, 0},
		{"$store", Anchor{Path: "d.ts", Line: 1, Char: 6}, 0}, // a name of its own in TypeScript
		{"store", Anchor{Path: "d.ts", Line: 0, Char: 6}, 0},
	} {
		c.want.Path = filepath.Join(root, c.want.Path)

		if c.name == "VERSION" {
			files = maps.Clone(files)
			delete(files, "a.yml") // in front of the scripts, as for every other name
		}

		for _, l := range []api.Lens{{Symbol: c.name}, {Query: c.name}} {
			l.Kind = api.KindDefinition

			got, gaps, err := (&Resolver{Lang: lang, Search: &literalSearch{files: files}}).Resolve(context.Background(), root, l)
			if err != nil || got != c.want || len(gaps) != c.gaps {
				t.Errorf("%s: %+v, %q, %v; want %+v", c.name, got, gaps, err, c.want)
			}
		}
	}

	// Nor do the uses in scripts push out the declaration in TypeScript.
	crowded := &literalSearch{files: map[string]string{"a.sh": strings.Repeat("echo $store\n", 2*maxHits), "d.ts": files["d.ts"]}}

	got, _, err := (&Resolver{Lang: lang, Search: crowded}).Resolve(context.Background(), root, api.Lens{Kind: api.KindDefinition, Symbol: "$store"})
	if want := (Anchor{Path: filepath.Join(root, "d.ts"), Line: 1, Char: 6}); err != nil || got != want {
		t.Errorf("%+v, %v; want %+v", got, err, want)
	}

	// Without an outline entry the first use in a script counts, at the name and not at the dollar.
	hits := &literalSearch{files: files}

	got, gaps, err := (&Resolver{Lang: &fakeLang{}, Search: hits}).Resolve(context.Background(), root, api.Lens{Kind: api.KindReferences, Symbol: "$VERSION"})
	if want := (Anchor{Path: filepath.Join(root, "a.sh"), Char: 7}); err != nil || got != want || len(gaps) != 1 {
		t.Errorf("%+v, %q, %v; want %+v", got, gaps, err, want)
	}

	if want := []string{"$VERSION", "VERSION"}; !slices.Equal(hits.asked, want) {
		t.Errorf("asked for %q, want %q", hits.asked, want)
	}

	// The dollar alone is a name in TypeScript, and no name without it is left.
	hits.asked = nil

	_, _, _ = (&Resolver{Lang: &fakeLang{}, Search: hits}).Resolve(context.Background(), root, api.Lens{Kind: api.KindReferences, Symbol: "$"})

	if !slices.Equal(hits.asked, []string{"$"}) {
		t.Errorf("asked for %q, want the dollar only", hits.asked)
	}
}

func TestTheHitsOfASymbolEndWithTheContext(t *testing.T) {
	root := repo(t, map[string]string{"a.go": "run()\n"})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	hits := &literalSearch{files: map[string]string{"a.go": "run()\n"}}
	if got, _, err := (&Resolver{Search: hits}).Resolve(ctx, root, api.Lens{Kind: api.KindReferences, Symbol: "run"}); !errors.Is(err, context.Canceled) {
		t.Errorf("%+v, %v; want the error of the context", got, err)
	}
}
