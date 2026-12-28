package lens

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/cbm"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/search"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/shell"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
)

type fakeLanguage struct {
	syms []lsp.Symbol
	// byPath replaces syms by the symbols of each absolute path.
	byPath map[string][]lsp.Symbol
	// outlined are the paths whose symbols were asked for.
	outlined []string
	locs     []lsp.Location
	calls    []lsp.Call
	err      error
	lastPos  lsp.Position
	released int
	end      func() // called with every answer, nil for nothing
}

// answered is called with every answer.
func (f *fakeLanguage) answered() {
	if f.end != nil {
		f.end()
	}
}

func (f *fakeLanguage) DocumentSymbols(_ context.Context, path string) ([]lsp.Symbol, error) {
	f.outlined = append(f.outlined, path)
	f.answered()

	if f.byPath != nil {
		return f.byPath[path], f.err
	}

	return f.syms, f.err
}
func (f *fakeLanguage) Definition(_ context.Context, p lsp.Position) ([]lsp.Location, error) {
	f.lastPos = p
	f.answered()

	return f.locs, f.err
}
func (f *fakeLanguage) References(_ context.Context, p lsp.Position) ([]lsp.Location, error) {
	f.lastPos = p
	f.answered()

	return f.locs, f.err
}
func (f *fakeLanguage) Implementation(_ context.Context, p lsp.Position) ([]lsp.Location, error) {
	f.lastPos = p
	f.answered()

	return f.locs, f.err
}
func (f *fakeLanguage) Incoming(context.Context, lsp.Position) ([]lsp.Call, error) {
	f.answered()

	return f.calls, f.err
}
func (f *fakeLanguage) Outgoing(context.Context, lsp.Position) ([]lsp.Call, error) {
	f.answered()

	return f.calls, f.err
}

type fakeProvider struct {
	lang *fakeLanguage
	warm bool
	err  error
	// asked are the languages a server was wanted for.
	asked   []lsp.Language
	exclude shell.Exclude // of the last request
}

func (f *fakeProvider) Acquire(_ context.Context, lang lsp.Language, _ string, exclude shell.Exclude) (Server, func(), bool, error) {
	f.asked = append(f.asked, lang)
	f.exclude = exclude

	if f.err != nil {
		return nil, nil, false, f.err
	}

	return f.lang, func() { f.lang.released++ }, f.warm, nil
}

// tsRepo creates a root with a package.json and the given files.
func tsRepo(t *testing.T, files map[string]string) string {
	t.Helper()

	root := t.TempDir()
	files["package.json"] = "{}"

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

func langEnv(f *fakeSearch, prov Provider) *Env {
	return &Env{Search: f, LSP: prov, Slots: make(chan struct{}, 2)}
}

func langParams(root string) Params {
	return Params{Root: root, EvidenceLimit: 8, Timeout: time.Second}
}

func abs(root, rel string) string { return filepath.Join(root, rel) }

func TestDefinitionBySymbol(t *testing.T) {
	root := tsRepo(t, map[string]string{"def.ts": "export function run() {}\n", "use.ts": "run();\n"})
	lang := &fakeLanguage{
		syms: []lsp.Symbol{{Name: "run", SelLine: 0, SelChar: 16}},
		locs: []lsp.Location{{Path: abs(root, "def.ts"), Line: 0, EndLine: 0}},
	}
	search := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "def.ts", Line: 1}}, Total: 1}}

	got, st := langEnv(search, &fakeProvider{lang: lang, warm: true}).Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindDefinition, Query: "where is run", Symbol: "run"})

	if got.Status != api.LensResolved || len(got.Evidence) != 1 || got.Evidence[0].Path != "def.ts" || got.Evidence[0].Line != 1 || got.Evidence[0].Role != "definition" || got.Evidence[0].Via != "lsp" {
		t.Fatalf("result = %+v", got)
	}

	if lang.lastPos.Path != abs(root, "def.ts") || lang.lastPos.Line != 0 || lang.lastPos.Char != 16 {
		t.Errorf("position sent = %+v", lang.lastPos)
	}

	if !st.LSP || st.Cold || lang.released != 1 {
		t.Errorf("stats %+v, released %d; want warm lsp use and one release", st, lang.released)
	}

	if strings.Join(got.Backends, ",") != "lsp,text" {
		t.Errorf("backends = %v", got.Backends)
	}
}

func TestColdStartIsReported(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.ts": "x\n"})
	lang := &fakeLanguage{locs: []lsp.Location{{Path: abs(root, "a.ts")}}}

	_, st := langEnv(&fakeSearch{}, &fakeProvider{lang: lang, warm: false}).Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindDefinition, Query: "q", At: &api.Pos{Path: "a.ts", Line: 1}})

	if !st.LSP || !st.Cold {
		t.Errorf("stats = %+v, want a cold lsp run", st)
	}
}

func TestReferencesAreSortedDedupedAndKeptInsideTheRoot(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.ts": "x\n"})
	lang := &fakeLanguage{locs: []lsp.Location{
		{Path: abs(root, "z.ts"), Line: 4}, {Path: abs(root, "a.ts"), Line: 9}, {Path: abs(root, "a.ts"), Line: 9},
		{Path: "/usr/lib/lib.d.ts", Line: 1}, {Path: abs(root, "a.ts"), Line: 2},
	}}

	got, _ := langEnv(&fakeSearch{}, &fakeProvider{lang: lang}).Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindReferences, Query: "q", At: &api.Pos{Path: "a.ts", Line: 1}})

	var places []string
	for _, e := range got.Evidence {
		places = append(places, e.Path+":"+strconv.Itoa(e.Line)+":"+e.Role)
	}

	if strings.Join(places, " ") != "a.ts:3:reference a.ts:10:reference z.ts:5:reference" || got.Total != 3 {
		t.Errorf("evidence %v total %d", places, got.Total)
	}

	if len(got.Gaps) != 1 || !strings.Contains(got.Gaps[0], "outside the root") {
		t.Errorf("gaps = %v", got.Gaps)
	}
}

func TestReferencesTruncateToTheEvidenceLimit(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.ts": "x\n"})

	var locs []lsp.Location
	for i := range 20 {
		locs = append(locs, lsp.Location{Path: abs(root, "a.ts"), Line: i})
	}

	p := langParams(root)
	p.EvidenceLimit = 5

	got, _ := langEnv(&fakeSearch{}, &fakeProvider{lang: &fakeLanguage{locs: locs}}).Run(context.Background(), p, api.Lens{ID: "l", Kind: api.KindReferences, Query: "q", At: &api.Pos{Path: "a.ts", Line: 1}})

	if len(got.Evidence) != 5 || got.Total != 20 || !got.Truncated || got.Next != "refine" {
		t.Errorf("result = %+v", got)
	}
}

func TestImplementationsRole(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.ts": "x\n"})
	lang := &fakeLanguage{locs: []lsp.Location{{Path: abs(root, "impl.ts"), Line: 3}}}

	got, _ := langEnv(&fakeSearch{}, &fakeProvider{lang: lang}).Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindImplementations, Query: "q", At: &api.Pos{Path: "a.ts", Line: 1}})

	if len(got.Evidence) != 1 || got.Evidence[0].Role != "implementation" {
		t.Errorf("result = %+v", got)
	}
}

func TestOutlineListsTheSymbolsOfAFile(t *testing.T) {
	root := tsRepo(t, map[string]string{"src/a.ts": "x\n"})
	lang := &fakeLanguage{syms: []lsp.Symbol{
		{Name: "A", Kind: 5, Line: 0, EndLine: 9, Depth: 0}, {Name: "m", Kind: 6, Line: 2, EndLine: 4, Depth: 1},
	}}

	got, _ := langEnv(&fakeSearch{}, &fakeProvider{lang: lang}).Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindOutline, Query: "outline", Scope: []string{"src/a.ts"}})

	if got.Status != api.LensResolved || len(got.Evidence) != 2 || got.Evidence[0].Symbol != "A" || got.Evidence[0].EndLine != 10 || got.Evidence[1].Symbol != "m" || got.Evidence[1].Hop != 0 || got.Evidence[0].Role != "symbol" || got.Evidence[0].Path != "src/a.ts" {
		t.Errorf("result = %+v", got)
	}

	noFile, _ := langEnv(&fakeSearch{}, &fakeProvider{lang: lang}).Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindOutline, Query: "outline"})
	if noFile.Status != api.LensUnresolved || !strings.Contains(strings.Join(noFile.Gaps, " "), "file") {
		t.Errorf("outline without a file = %+v", noFile)
	}
}

// evidenceNames are the symbols of the evidence, in order.
func evidenceNames(evs []api.Evidence) []string {
	var out []string
	for _, ev := range evs {
		out = append(out, ev.Symbol)
	}

	return out
}

func TestOutlineShowsDeclarationsFirstAndNamesTheRest(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.ts": "x\n"})
	syms := []lsp.Symbol{{Name: "S", Kind: 23, Line: 0, EndLine: 31}}
	want := []string{"v3:43"}

	for i := 1; i <= 30; i++ {
		syms = append(syms, lsp.Symbol{Name: fmt.Sprintf("F%d", i), Kind: 8, Line: i, EndLine: i, Depth: 1})
		want = append(want, fmt.Sprintf("F%d:%d", i, i+1))
	}

	// The last symbol after the limit has no name: it counts, but nothing can name it.
	syms[30].Name, want = "", want[:30]

	for i := 1; i <= 3; i++ {
		syms = append(syms, lsp.Symbol{Name: fmt.Sprintf("v%d", i), Kind: 13, Line: 39 + i, EndLine: 39 + i})
	}

	for i := 1; i <= 5; i++ {
		syms = append(syms, lsp.Symbol{Name: fmt.Sprintf("f%d", i), Kind: 12, Line: 49 + i, EndLine: 49 + i})
	}

	got, _ := langEnv(&fakeSearch{}, &fakeProvider{lang: &fakeLanguage{syms: syms}}).Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindOutline, At: &api.Pos{Path: "a.ts", Line: 1}})

	if names := evidenceNames(got.Evidence); !slices.Equal(names, []string{"S", "v1", "v2", "f1", "f2", "f3", "f4", "f5"}) {
		t.Errorf("evidence = %q", names)
	}

	if got.More != strings.Join(want, " ") {
		t.Errorf("more = %q, want %q", got.More, strings.Join(want, " "))
	}

	if got.Total != 39 || !got.Truncated || got.Next != "refine" || got.Status != api.LensResolved {
		t.Errorf("result = %+v", got)
	}
}

func TestOutlineWithinTheLimitKeepsTheFileOrder(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.ts": "x\n"})
	syms := []lsp.Symbol{{Name: "v", Kind: 13}, {Name: "S", Kind: 23, Line: 1, EndLine: 3}, {Name: "F", Kind: 8, Line: 2, Depth: 1}}

	for i := range 5 {
		syms = append(syms, lsp.Symbol{Name: fmt.Sprintf("f%d", i), Kind: 12, Line: 5 + i})
	}

	got, _ := langEnv(&fakeSearch{}, &fakeProvider{lang: &fakeLanguage{syms: syms}}).Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindOutline, At: &api.Pos{Path: "a.ts", Line: 1}})

	if names := evidenceNames(got.Evidence); !slices.Equal(names, []string{"v", "S", "F", "f0", "f1", "f2", "f3", "f4"}) || got.More != "" || got.Truncated {
		t.Errorf("evidence = %q, result %+v", names, got)
	}
}

func TestCallersAndCallees(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.ts": "x\n"})
	lang := &fakeLanguage{calls: []lsp.Call{{Name: "main", Path: abs(root, "m.ts"), Line: 6}}}
	env := langEnv(&fakeSearch{}, &fakeProvider{lang: lang})

	for kind, role := range map[api.Kind]string{api.KindCallers: "caller", api.KindCallees: "callee"} {
		got, _ := env.Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: kind, Query: "q", At: &api.Pos{Path: "a.ts", Line: 1}})

		if len(got.Evidence) != 1 || got.Evidence[0].Role != role || got.Evidence[0].Symbol != "main" || got.Evidence[0].Hop != 1 || got.Evidence[0].Line != 7 || got.Evidence[0].Path != "m.ts" {
			t.Errorf("%s: result = %+v", kind, got)
		}
	}

	deep, _ := env.Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindCallers, Query: "q", Depth: 2, At: &api.Pos{Path: "a.ts", Line: 1}})
	if deep.Status != api.LensResolved || len(deep.Gaps) != 1 || !strings.Contains(deep.Gaps[0], "depth") {
		t.Errorf("depth 2 = %+v, want depth 1 evidence and a gap", deep)
	}
}

func TestRootWithoutATypeScriptProjectIsNotAskedTheServer(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.ts"), []byte("s()\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	prov := &fakeProvider{lang: &fakeLanguage{}}
	search := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "a.ts", Line: 1}}, Total: 1}}

	got, st := langEnv(search, prov).Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindDefinition, Query: "q", Symbol: "s"})

	if got.Status != api.LensPartial || !strings.Contains(strings.Join(got.Gaps, " "), "TypeScript project") || st.LSP || len(prov.asked) != 0 {
		t.Errorf("result %+v stats %+v asked %v", got, st, prov.asked)
	}
}

func TestUnavailableServerFallsBackToTextSearchForDefinitionAndReferences(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.ts": "target()\n"})
	search := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "a.ts", Line: 1}}, Total: 1}}

	for _, err := range []error{lsp.ErrBusy, context.DeadlineExceeded, errors.New("spawn failed")} {
		got, st := langEnv(search, &fakeProvider{err: err}).Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindReferences, Query: "q", Symbol: "target"})

		if got.Status != api.LensPartial || len(got.Evidence) != 1 || got.Evidence[0].Via != "text" || got.Evidence[0].Role != "mention" || st.LSP {
			t.Errorf("%v: result %+v", err, got)
		}

		if len(got.Gaps) == 0 || !strings.Contains(got.Gaps[0], "language server unavailable") {
			t.Errorf("%v: gaps = %v", err, got.Gaps)
		}
	}

	callers, _ := langEnv(search, &fakeProvider{err: lsp.ErrBusy}).Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindCallers, Query: "q", Symbol: "target"})
	if callers.Status != api.LensError {
		t.Errorf("callers without a server = %+v, want error", callers)
	}
}

func TestAnchorProblemsAreUnresolvedNotErrors(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.ts": "x\n"})

	got, _ := langEnv(&fakeSearch{}, &fakeProvider{lang: &fakeLanguage{}}).Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindDefinition, Query: "ghost", Symbol: "ghost"})

	if got.Status != api.LensUnresolved || len(got.Gaps) != 1 || !strings.Contains(got.Gaps[0], "ghost") {
		t.Errorf("result = %+v", got)
	}
}

func TestEmptyAnswerIsUnresolvedAndServerErrorIsAnError(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.ts": "x\n"})
	l := api.Lens{ID: "l", Kind: api.KindDefinition, Query: "q", At: &api.Pos{Path: "a.ts", Line: 1}}

	empty, _ := langEnv(&fakeSearch{}, &fakeProvider{lang: &fakeLanguage{}}).Run(context.Background(), langParams(root), l)
	if empty.Status != api.LensUnresolved || len(empty.Gaps) != 1 {
		t.Errorf("empty answer = %+v", empty)
	}

	failed, _ := langEnv(&fakeSearch{}, &fakeProvider{lang: &fakeLanguage{err: errors.New("tsserver crashed")}}).Run(context.Background(), langParams(root), l)
	if failed.Status != api.LensError || !strings.Contains(failed.Gaps[0], "tsserver crashed") {
		t.Errorf("server error = %+v", failed)
	}
}

// Without a language server an outline lens reads the file for its declaration lines.
func TestOutlineFallsBackToADeclarationScan(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.ts": "import x from 'y';\nexport function run() {}\n\nclass A {\n  m() {}\n}\n"})
	search := &fakeSearch{}

	got, _ := langEnv(search, &fakeProvider{err: errors.New("spawn failed")}).Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindOutline, Scope: []string{"a.ts"}})

	want := []api.Evidence{
		{Path: "a.ts", Line: 2, Role: "declaration", Via: "fs"},
		{Path: "a.ts", Line: 4, Role: "declaration", Via: "fs"},
	}
	if got.Status != api.LensPartial || !reflect.DeepEqual(got.Evidence, want) || got.Total != 2 || got.Truncated || !slices.Equal(got.Backends, []string{"fs"}) {
		t.Fatalf("result %+v", got)
	}

	if len(search.calls) != 0 {
		t.Errorf("the text search was asked: %+v", search.calls)
	}

	if len(got.Gaps) != 1 || !strings.Contains(got.Gaps[0], "language server unavailable") || !strings.Contains(got.Gaps[0], "showing declaration lines") {
		t.Errorf("gaps = %v", got.Gaps)
	}
}

// The scan names in more what the evidence limit leaves out. It reads the one named file: a file of
// the same name elsewhere adds nothing.
func TestOutlineFallbackNamesWhatTheEvidenceLeavesOut(t *testing.T) {
	var source strings.Builder

	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&source, "export function run%d(a: number) {}\n", i)
	}

	// The local is a declaration line that declares no name.
	source.WriteString("  const local = 1\n")

	root := tsRepo(t, map[string]string{"a.ts": source.String(), "sub/a.ts": "function other() {}\n", "a.md": strings.Repeat("# type Secret = x\n", 12)})
	search := &fakeSearch{}
	prov := &fakeProvider{err: errors.New("down")}

	got, _ := langEnv(search, prov).Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindOutline, At: &api.Pos{Path: "a.ts", Line: 1}})

	shown := textOf(got.Evidence, "declaration")

	if len(shown) != 8 || got.More != "run9:9 run10:10" || got.Total != 11 || !got.Truncated || got.Next != "refine" || got.Status != api.LensPartial {
		t.Errorf("result = %+v", got)
	}

	// The evidence holds locations, not names.
	for _, ev := range shown {
		if ev.Symbol != "" || ev.Path != "a.ts" || ev.Via != "fs" {
			t.Errorf("evidence = %+v", ev)
		}
	}

	if len(search.calls) != 0 {
		t.Errorf("the text search was asked: %+v", search.calls)
	}

	// Headings are text, not names.
	got, _ = langEnv(search, prov).Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindOutline, At: &api.Pos{Path: "a.md", Line: 1}})
	if got.More != "" || !got.Truncated || got.Total != 12 {
		t.Errorf("Markdown: result = %+v", got)
	}
}

// The scan reads the one file the lens names: no other file of that name, and a name is no pattern.
func TestOutlineFallbackReadsTheNamedFileOnly(t *testing.T) {
	root := tsRepo(t, map[string]string{
		"README.md":                "# root\n",
		"docs/README.md":           "# docs\n## more\n",
		"pages/[id].tsx":           "export function Page() {}\n",
		"pages/i.tsx":              "export function Other() {}\nexport function More() {}\n",
		".github/workflows/ci.yml": "name: ci\njobs:\n  build:\n",
		"src/a.py":                 "def run():\n    pass\n",
		"src/lib.rs":               "use std::fmt;\n\npub struct Config {\n    name: String,\n}\n\nimpl Config {\n    pub fn new() -> Self {\n        Config { name: String::new() }\n    }\n}\n",
	})

	for file, lines := range map[string][]int{
		"README.md":                {1},
		"pages/[id].tsx":           {1},
		".github/workflows/ci.yml": {1, 2, 3},
		"./src/../src/a.py":        {1},
		"src/lib.rs":               {3, 7, 8},
	} {
		search := &fakeSearch{}

		got, _ := langEnv(search, &fakeProvider{err: errors.New("down")}).Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindOutline, At: &api.Pos{Path: file, Line: 1}})

		var found []int

		for _, ev := range got.Evidence {
			if ev.Role == "declaration" {
				found = append(found, ev.Line)

				if ev.Path != filepath.Clean(file) {
					t.Errorf("%s: evidence in %s", file, ev.Path)
				}
			}
		}

		if got.Status != api.LensPartial || !slices.Equal(found, lines) || got.Total != len(lines) || len(search.calls) != 0 {
			t.Errorf("%s: lines %v, want %v; result %+v, %d searches", file, found, lines, got, len(search.calls))
		}
	}
}

// A scan without a declaration line says so instead of announcing lines it does not show.
func TestOutlineFallbackWithoutEvidence(t *testing.T) {
	root := tsRepo(t, map[string]string{"plain.md": "no heading here\n", "big.md": "# h\n" + strings.Repeat("x", maxScanned)})
	env := langEnv(&fakeSearch{}, &fakeProvider{err: errors.New("down")})

	got, _ := env.Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindOutline, At: &api.Pos{Path: "plain.md", Line: 1}})
	if got.Status != api.LensUnresolved || len(got.Evidence) != 0 || !slices.Equal(got.Gaps, []string{"language server unavailable: no language server for .md files", "no declaration lines in plain.md"}) {
		t.Errorf("no declaration: %+v", got)
	}

	for file, problem := range map[string]string{"gone.md": "cannot read gone.md: no such file or directory", "big.md": "cannot read big.md: the file is too large to scan"} {
		got, _ = env.Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindOutline, At: &api.Pos{Path: file, Line: 1}})
		if got.Status != api.LensError || len(got.Evidence) != 0 || len(got.Backends) != 0 || len(got.Gaps) != 2 || got.Gaps[1] != problem {
			t.Errorf("%s: %+v", file, got)
		}
	}
}

// Opening a named pipe waits for a writer that never comes; the outline refuses it instead.
func TestOutlineOfANamedPipeIsRefusedAtOnce(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.md": "# h\n"})
	if err := syscall.Mkfifo(filepath.Join(root, "pipe.md"), 0o600); err != nil {
		t.Fatal(err)
	}

	env := langEnv(&fakeSearch{}, &fakeProvider{err: errors.New("down")})
	done := make(chan api.LensResult, 1)

	go func() {
		got, _ := env.Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindOutline, At: &api.Pos{Path: "pipe.md", Line: 1}})
		done <- got
	}()

	select {
	case got := <-done:
		if got.Status != api.LensError || len(got.Evidence) != 0 || len(got.Gaps) != 2 || got.Gaps[1] != "cannot read pipe.md: not a regular file" {
			t.Errorf("named pipe: %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the outline of a named pipe did not return")
	}
}

// lateProvider answers only after the time of the lens is up.
type lateProvider struct{ after time.Duration }

func (l lateProvider) Acquire(context.Context, lsp.Language, string, shell.Exclude) (Server, func(), bool, error) {
	time.Sleep(l.after)

	return nil, nil, false, errors.New("late")
}

func TestOutlineFallbackKeepsTheTimeout(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.ts": "function run() {}\n"})
	p := langParams(root)
	p.Timeout = 30 * time.Millisecond

	got, _ := (&Env{Search: &fakeSearch{}, LSP: lateProvider{after: 60 * time.Millisecond}, Slots: make(chan struct{}, 1)}).Run(context.Background(), p, api.Lens{ID: "l", Kind: api.KindOutline, At: &api.Pos{Path: "a.ts", Line: 1}})
	if got.Status != api.LensError || len(got.Evidence) != 0 || len(got.Gaps) != 2 || got.Gaps[1] != "timeout after 30 ms" {
		t.Errorf("result = %+v", got)
	}
}

func TestOutlineFallbackKeepsTheEvidenceLimit(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.md": strings.Repeat("# h\n", 20)})
	p := langParams(root)
	p.EvidenceLimit = 5

	got, _ := langEnv(&fakeSearch{}, &fakeProvider{err: errors.New("down")}).Run(context.Background(), p, api.Lens{ID: "l", Kind: api.KindOutline, At: &api.Pos{Path: "a.md", Line: 1}})
	if got.Status != api.LensPartial || len(textOf(got.Evidence, "declaration")) != 5 || got.Total != 20 || !got.Truncated || got.Next != "refine" {
		t.Errorf("result = %+v", got)
	}
}

// textOf returns the evidence with a role.
func textOf(evs []api.Evidence, role string) []api.Evidence {
	var out []api.Evidence

	for _, ev := range evs {
		if ev.Role == role {
			out = append(out, ev)
		}
	}

	return out
}

// A file without a language server is scanned, and no server is asked for it.
func TestOutlineOfAFileWithoutAServerIsScanned(t *testing.T) {
	for file, line := range map[string]string{"docs/x.md": "# heading", "ci.yml": "build:", "x.toml": "[table]", "i.bats": `@test "installs" {`, "a.py": "def run():"} {
		root := tsRepo(t, map[string]string{file: "\n\n\n" + line + "\n"})
		prov := &fakeProvider{lang: &fakeLanguage{syms: []lsp.Symbol{{Name: "<unknown>"}}}}

		got, st := langEnv(&fakeSearch{}, prov).Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindOutline, At: &api.Pos{Path: file, Line: 1}})

		if got.Status != api.LensPartial || len(got.Evidence) == 0 || got.Evidence[0].Line != 4 || st.LSP || len(prov.asked) != 0 {
			t.Errorf("%s: result %+v, asked %v", file, got, prov.asked)

			continue
		}

		if !strings.Contains(got.Gaps[0], "no language server for "+filepath.Ext(file)) {
			t.Errorf("%s: gaps %v", file, got.Gaps)
		}
	}
}

// Go and shell need no TypeScript project, and each file goes to the server of its language.
func TestTheServerFollowsFromTheFile(t *testing.T) {
	for file, lang := range map[string]lsp.Language{"a.go": lsp.Go, "run.sh": lsp.Shell} {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, file), []byte("Run\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		srv := &fakeLanguage{syms: []lsp.Symbol{{Name: "(*C).Run", SelChar: 9}}, locs: []lsp.Location{{Path: abs(root, file), Line: 2}}}
		prov := &fakeProvider{lang: srv}
		env := langEnv(&fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "notes.md", Line: 1}, {Path: file, Line: 1}}, Total: 2}}, prov)

		outline, _ := env.Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindOutline, At: &api.Pos{Path: file, Line: 1}})
		refs, st := env.Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindReferences, Query: "q", Symbol: "Run"})

		if outline.Evidence[0].Symbol != "(*C).Run" || refs.Status != api.LensResolved || refs.Evidence[0].Line != 3 || srv.lastPos.Char != 9 || !st.LSP {
			t.Errorf("%s: outline %+v, references %+v at %+v", file, outline, refs, srv.lastPos)
		}

		if !slices.Equal(prov.asked, []lsp.Language{lang, lang}) || srv.released != 2 {
			t.Errorf("%s: asked %v, released %d; want one server per lens, given back", file, prov.asked, srv.released)
		}
	}
}

func TestShellHasNoImplementations(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.sh"), []byte("run\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	got, _ := langEnv(&fakeSearch{}, &fakeProvider{lang: &fakeLanguage{}}).Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindImplementations, Query: "q", At: &api.Pos{Path: "a.sh", Line: 1}})
	if got.Status != api.LensError || !slices.Equal(got.Gaps, []string{"language server unavailable: the shell index cannot answer implementations"}) {
		t.Errorf("result %+v", got)
	}
}

// shellGit lists the files of a test.
type shellGit struct{ files []string }

func (g shellGit) Listing(context.Context, string) (files, repos []string, err error) {
	return g.files, nil, nil
}

// shellEnv returns an Env with the real index and no pool, and a root with the files.
func shellEnv(t *testing.T, search *fakeSearch, files map[string]string) (*Env, string) {
	t.Helper()

	root, git := t.TempDir(), shellGit{}

	for name, content := range files {
		path := filepath.Join(root, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(content), 0o600)); err != nil {
			t.Fatal(err)
		}

		git.files = append(git.files, name)
	}

	return langEnv(search, Servers{Shell: shell.NewIndex(), Git: git}), root
}

func TestShellFilesAreAnsweredByTheIndex(t *testing.T) {
	env, root := shellEnv(t, &fakeSearch{}, map[string]string{"a.sh": "f() { :; }\nmain() { f; }\nf\n", "b.sh": "x=1\n"})
	at := &api.Pos{Path: "a.sh", Line: 1}

	for kind, want := range map[api.Kind][]string{
		api.KindOutline:    {"f a.sh:1 symbol", "main a.sh:2 symbol"},
		api.KindDefinition: {" a.sh:1 definition"},
		api.KindReferences: {" a.sh:2 reference", " a.sh:3 reference"},
		api.KindCallers:    {"a.sh a.sh:1 caller", "main a.sh:2 caller"},
	} {
		got, st := env.Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: kind, Query: "q", At: at})

		var places []string
		for _, ev := range got.Evidence {
			places = append(places, fmt.Sprintf("%s %s:%d %s", ev.Symbol, ev.Path, ev.Line, ev.Role))

			if ev.Via != "lsp" {
				t.Errorf("%s: %+v, want it via lsp", kind, ev)
			}
		}

		if got.Status != api.LensResolved || !slices.Equal(places, want) || !slices.Equal(got.Backends, []string{"lsp"}) || !st.LSP || st.Cold {
			t.Errorf("%s: %q, result %+v, stats %+v; want %q and a warm server", kind, places, got, st, want)
		}
	}

	got, _ := env.Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindCallees, Query: "q", At: &api.Pos{Path: "a.sh", Line: 2}})
	if got.Status != api.LensResolved || len(got.Evidence) != 1 || got.Evidence[0].Symbol != "f" || got.Evidence[0].Role != "callee" {
		t.Errorf("callees: %+v", got)
	}
}

// The index never reads a C3 file, so nothing is dropped from its answer and no gap tells of one. An index that
// had read it would name it, and the lens would drop that with a gap.
func TestTheIndexKnowsNothingOfASecretFile(t *testing.T) {
	env, root := shellEnv(t, &fakeSearch{}, map[string]string{"a.sh": "f\n", "secrets/lib.sh": "f() { g; }\nf\n"})

	for kind, want := range map[api.Kind]int{api.KindDefinition: 0, api.KindReferences: 1, api.KindCallers: 1, api.KindCallees: 0} {
		got, _ := env.Run(context.Background(), classParams(root), api.Lens{ID: "l", Kind: kind, Query: "q", At: &api.Pos{Path: "a.sh", Line: 1}})

		if text := fmt.Sprintf("%+v", got); len(got.Evidence) != want || strings.Contains(text, "C3") || strings.Contains(text, "secrets") || !slices.Contains(got.Backends, "lsp") {
			t.Errorf("%s: %+v; want %d places and no word of the C3 file", kind, got, want)
		}
	}

	// Without the pattern the file is read.
	got, _ := env.Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindDefinition, Query: "q", At: &api.Pos{Path: "a.sh", Line: 1}})
	if len(got.Evidence) != 1 || got.Evidence[0].Path != "secrets/lib.sh" {
		t.Errorf("without a pattern: %+v", got)
	}
}

// An error of the index says that it has no answer: something else answers. Any other error stays one.
func TestAnErrorOfTheIndexLeadsToTheFallback(t *testing.T) {
	files := map[string]string{"a.sh": "f() {\n  :\n}\nif\n"}
	env, root := shellEnv(t, &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "a.sh", Line: 1}}, Total: 1}}, files)

	const gap = "language server unavailable: shell syntax error in a.sh; showing "

	for kind, showing := range map[api.Kind]string{api.KindDefinition: "text matches", api.KindReferences: "text matches", api.KindOutline: "declaration lines"} {
		got, _ := env.Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: kind, Query: "q", Symbol: "f", At: &api.Pos{Path: "a.sh", Line: 1}})

		if got.Status != api.LensPartial || len(got.Evidence) != 1 || got.Evidence[0].Line != 1 || !slices.Equal(got.Gaps, []string{gap + showing}) || slices.Contains(got.Backends, "lsp") {
			t.Errorf("%s: %+v, want the gap %q", kind, got, gap+showing)
		}
	}

	// Callers go on to the code graph.
	graph := &fakeGraph{res: cbm.Result{Total: 1, Hits: []cbm.Hit{{Name: "main", Path: abs(root, "a.sh"), Line: 7, Hop: 1}}}}
	env.Graph = graph

	got, _ := env.Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindCallers, Query: "q", Symbol: "f", At: &api.Pos{Path: "a.sh", Line: 1}})
	if len(graph.reqs) != 1 || len(got.Evidence) != 1 || got.Evidence[0].Via != "cbm" || !strings.Contains(strings.Join(got.Gaps, " "), "shell syntax error in a.sh") {
		t.Errorf("callers: %+v after %d questions to the graph", got, len(graph.reqs))
	}
}

func TestTheC3PatternsReachTheProvider(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.sh"), []byte("run\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	l := api.Lens{ID: "l", Kind: api.KindOutline, At: &api.Pos{Path: "a.sh", Line: 1}}
	prov := &fakeProvider{lang: &fakeLanguage{}}

	langEnv(&fakeSearch{}, prov).Run(context.Background(), langParams(root), l)

	if prov.exclude != nil {
		t.Error("exclude is set without a pattern")
	}

	over, cancel := context.WithCancel(context.Background())
	cancel()

	check := func(ctx context.Context, how string) {
		t.Helper()

		if prov.exclude == nil {
			t.Fatalf("%s: no exclude", how)
		}

		for rel, want := range map[string]bool{"secrets/a.sh": true, "x/key.pem": true, "a.sh": false} {
			if got := prov.exclude(ctx, rel); got != want {
				t.Errorf("%s: exclude(%s) = %v", how, rel, got)
			}
		}

		if !prov.exclude(over, "a.sh") {
			t.Errorf("%s: a file is allowed although the context is over", how)
		}
	}

	langEnv(&fakeSearch{}, prov).Run(context.Background(), classParams(root), l)
	check(context.Background(), "a lens")

	prov.exclude = nil
	res, st := emptyResult("l", api.KindImpact), Stats{}
	langEnv(&fakeSearch{}, prov).changedSymbols(context.Background(), classParams(root), []projcfg.ChangedFile{whole("a.sh")}, &res, &st)
	check(context.Background(), "changed symbols")
}

// slowProvider is a server that is still starting when the caller's time is up.
type slowProvider struct{}

func (slowProvider) Acquire(ctx context.Context, _ lsp.Language, _ string, _ shell.Exclude) (Server, func(), bool, error) {
	<-ctx.Done()

	return nil, nil, false, ctx.Err()
}

func TestAStartingServerLeavesTimeForTheTextSearch(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.ts": "function run() {}\n"})
	p := langParams(root)
	p.Timeout = 200 * time.Millisecond

	for _, l := range []api.Lens{{ID: "l", Kind: api.KindOutline, At: &api.Pos{Path: "a.ts", Line: 1}}, {ID: "l", Kind: api.KindReferences, Query: "q", Symbol: "run"}} {
		// The deadline of the search is the lens's, not the server's.
		search := &ctxSearch{fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "a.ts", Line: 1}}, Total: 1}}}

		got, _ := (&Env{Search: search, LSP: slowProvider{}, Slots: make(chan struct{}, 2)}).Run(context.Background(), p, l)
		if got.Status != api.LensPartial || !strings.Contains(strings.Join(got.Gaps, " "), "still starting") {
			t.Errorf("%s: result %+v", l.Kind, got)
		}
	}
}

// ctxSearch fails when its context is over, as the real search does.
type ctxSearch struct{ fakeSearch }

func (c *ctxSearch) Search(ctx context.Context, q search.Query) (search.Result, error) {
	if ctx.Err() != nil {
		return search.Result{}, ctx.Err()
	}

	return c.fakeSearch.Search(ctx, q)
}

func TestOutlinePatterns(t *testing.T) {
	cases := []struct {
		file, line string
		want       bool
	}{
		{"a.go", "func (c *Client) Run(a int) error {", true},
		{"a.go", "	return run(a)", false},
		{"i.sh", "main() {", true},
		{"i.sh", "function warm_lsp {", true},
		{"i.sh", "  main \"$@\"", false},
		{"i.bats", "@test \"installs\" {", true},
		{"ci.yml", "  build:", true},
		{"ci.yml", "      - run: x", false},
		{"c.toml", "[explore.bin]", true},
		{"c.toml", "git = \"git\"", false},
		{"lib.rs", "pub fn run(a: i32) -> i32 {", true},
		{"lib.rs", "pub(crate) struct Config {", true},
		{"lib.rs", "    pub async fn get(&self) -> Reply {", true},
		{"lib.rs", "unsafe fn raw() {", true},
		{"lib.rs", "impl<T: Into<String>> Client<T> {", true},
		{"lib.rs", "impl Runner for Client {", true},
		{"lib.rs", "pub trait Runner {", true},
		{"lib.rs", "mod tests {", true},
		{"lib.rs", "pub enum Mode {", true},
		{"lib.rs", "use std::fmt;", false},
		{"lib.rs", "    run(a)", false},
		{"lib.rs", "    implement(a);", false},
		{"a.ts", "export async function run() {", true},
		{"a.ts", "  publish(x);", false},
	}

	for _, c := range cases {
		if got := outlinePattern(c.file).MatchString(c.line); got != c.want {
			t.Errorf("%s %q: match = %v, want %v", c.file, c.line, got, c.want)
		}
	}
}

func TestShellFile(t *testing.T) {
	for rel, want := range map[string]bool{
		"install.sh": true, "lib/run.bash": true, "test/i.bats": true, "RUN.SH": true,
		"a.go": false, "sh": false, "notes.sh.md": false, "": false,
	} {
		if got := shellFile(rel); got != want {
			t.Errorf("shellFile(%q) = %v, want %v", rel, got, want)
		}
	}
}

// The wait for a search slot of a helper search counts as queue time like that of a text lens.
func TestTheWaitOfAHelperSearchIsQueueTime(t *testing.T) {
	root := tsRepo(t, map[string]string{"def.ts": "export function run() {}\n"})
	lang := &fakeLanguage{syms: []lsp.Symbol{{Name: "run", SelChar: 16}}, locs: []lsp.Location{{Path: abs(root, "def.ts")}}}
	search := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "def.ts", Line: 1}}, Total: 1}}

	for name, prov := range map[string]Provider{"anchor": &fakeProvider{lang: lang}, "fallback": &fakeProvider{err: errors.New("down")}} {
		env := &Env{Search: search, LSP: prov, Slots: make(chan struct{}, 1)}
		env.Slots <- struct{}{}

		go func() {
			time.Sleep(200 * time.Millisecond)
			<-env.Slots
		}()

		got, st := env.Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindDefinition, Query: "q", Symbol: "run"})
		if len(got.Evidence) == 0 || st.QueueMs < 100 {
			t.Errorf("%s: queued %d ms, want the wait of about 200 ms; result %+v", name, st.QueueMs, got)
		}
	}
}

// The scan reads a bounded number of declaration lines: the others are counted and not named.
func TestOutlineFallbackCountsWhatLiesAfterTheScanLimit(t *testing.T) {
	var source strings.Builder

	for i := 1; i <= outlineScan+3; i++ {
		fmt.Fprintf(&source, "function f%d() {}\n", i)
	}

	root := tsRepo(t, map[string]string{"a.ts": source.String(), "few.md": strings.Repeat("# h\n", 3)})
	env := langEnv(&fakeSearch{}, &fakeProvider{err: errors.New("down")})

	got, _ := env.Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindOutline, At: &api.Pos{Path: "a.ts", Line: 1}})

	last := fmt.Sprintf(" f%d:%d", outlineScan, outlineScan)
	if got.Total != outlineScan+3 || !got.Truncated || got.Next != "refine" || !strings.HasPrefix(got.More, "f9:9 ") || !strings.HasSuffix(got.More, last) {
		t.Errorf("total %d truncated %v next %q, more ends with %q", got.Total, got.Truncated, got.Next, got.More[max(0, len(got.More)-40):])
	}

	got, _ = env.Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindOutline, At: &api.Pos{Path: "few.md", Line: 1}})
	if got.Total != 3 || got.Truncated || got.Next != "" || got.More != "" {
		t.Errorf("within the limits: result = %+v", got)
	}
}

// A file that became a link to a C3 file after the lens was accepted is read, but nothing of it is
// told: no line, no name in more and none for the token budget.
func TestOutlineFallbackNamesNothingOfASecretFile(t *testing.T) {
	root := tsRepo(t, map[string]string{"secrets/s.ts": strings.Repeat("export function hidden() {}\n", 12)})
	if err := os.Symlink("secrets/s.ts", filepath.Join(root, "a.ts")); err != nil {
		t.Fatal(err)
	}

	p := classParams(root)
	p.tree, p.cuts = secretTree(p), newCuts()
	l := api.Lens{ID: "l", Kind: api.KindOutline, At: &api.Pos{Path: "a.ts", Line: 1}}

	got := scanDeclarations(context.Background(), p, l, emptyResult(l.ID, api.KindOutline), "language server unavailable")

	if got.Status != api.LensUnresolved || len(got.Evidence) != 0 || got.More != "" || got.Total != 0 || len(p.cuts.name) != 0 || leaks(t, got, "hidden") {
		t.Errorf("result = %+v, names %v", got, p.cuts.name)
	}

	if len(got.Gaps) != 2 || !strings.Contains(got.Gaps[1], "12 results in C3 files were dropped") {
		t.Errorf("gaps = %v", got.Gaps)
	}
}

// With a small budget the declarations that a scan shows but the budget cuts are named in more.
func TestOutlineFallbackNamesWhatTheTokenBudgetCuts(t *testing.T) {
	var source strings.Builder

	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&source, "export function run%d(a: number) {}\n", i)
	}

	root := tsRepo(t, map[string]string{"a.ts": source.String()})
	p := langParams(root)
	p.TokensPerLens = 2 * evidenceTokens([]api.Evidence{{Path: "a.ts", Line: 1, Role: "declaration", Via: "fs"}})

	got, _ := langEnv(&fakeSearch{}, &fakeProvider{err: errors.New("down")}).Run(context.Background(), p, api.Lens{ID: "l", Kind: api.KindOutline, At: &api.Pos{Path: "a.ts", Line: 1}})

	if len(got.Evidence) != 2 || got.Evidence[0].Symbol != "" || !strings.HasPrefix(got.More, "run3:3 run4:4 ") {
		t.Errorf("result = %+v", got)
	}
}

// Constants in front of functions that are assigned to a name give way to them.
func TestOutlineRanksAssignedFunctionsAsDeclarations(t *testing.T) {
	source := []string{
		"export const A = 1", "export const B = 2", "const c: (a: number) => void = noop",
		"export const run = () => 1", "export const load = async <T>(", "const one = x => x", "const old = function () {}",
	}
	root := tsRepo(t, map[string]string{"a.ts": strings.Join(source, "\n") + "\n"})

	var syms []lsp.Symbol
	for i, name := range []string{"A", "B", "c", "run", "load", "one", "old"} {
		syms = append(syms, lsp.Symbol{Name: name, Kind: kindVariable, Line: i, EndLine: i})
	}

	p := langParams(root)
	p.EvidenceLimit = 4

	got, _ := langEnv(&fakeSearch{}, &fakeProvider{lang: &fakeLanguage{syms: syms}}).Run(context.Background(), p, api.Lens{ID: "l", Kind: api.KindOutline, At: &api.Pos{Path: "a.ts", Line: 1}})

	if names := evidenceNames(got.Evidence); !slices.Equal(names, []string{"run", "load", "one", "old"}) || got.More != "A:1 B:2 c:3" {
		t.Errorf("evidence = %q, more %q", names, got.More)
	}
}
