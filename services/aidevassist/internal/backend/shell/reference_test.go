package shell

import (
	"context"
	"fmt"
	"math/rand/v2"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gittest"
)

// spotOf is a mark of a file.
type spotOf struct{ file, mark int }

// plainIndex answers by the rules alone: which definition a use has, and from that the uses, callers and callees.
// Of the facts it takes the marks with their names and the paths behind source, and none of the lists. So the
// kind of a mark, the function and the local variable it belongs to, and the source paths are those of the walk.
// The tests of the facts check them, and wantTheFunctionsOf the functions.
type plainIndex struct {
	root  string
	files []file
}

func (p plainIndex) mark(s spotOf) mark   { return p.files[s.file].facts.marks[s.mark] }
func (p plainIndex) name(s spotOf) string { return p.files[s.file].facts.names[p.mark(s).name] }

// in returns the marks of a kind and a name in some files.
func (p plainIndex) in(files []int, k kind, name string) []spotOf {
	var out []spotOf

	for _, file := range files {
		for i, m := range p.files[file].facts.marks {
			if m.kind == k && p.files[file].facts.names[m.name] == name {
				out = append(out, spotOf{file, i})
			}
		}
	}

	return out
}

func (p plainIndex) find(rel string) int {
	return slices.IndexFunc(p.files, func(f file) bool { return f.rel == rel })
}

// leads returns the file that a path behind source in a file leads to, or -1.
func (p plainIndex) leads(from int, source string) int {
	if path.IsAbs(source) {
		rel, err := filepath.Rel(p.root, source)
		if err != nil {
			return -1
		}

		return p.find(rel)
	}

	if to := p.find(path.Join(path.Dir(p.files[from].rel), source)); to >= 0 {
		return to
	}

	return p.find(path.Clean(source))
}

// step returns the files that some files read with source and that are not known yet.
func (p plainIndex) step(from, known []int) []int {
	var out []int

	for _, file := range from {
		for _, source := range p.files[file].facts.paths {
			if to := p.leads(file, source); to >= 0 && !slices.Contains(known, to) && !slices.Contains(out, to) {
				out = append(out, to)
			}
		}
	}

	return out
}

// definitions returns the definitions of a use, or for a definition what Definition gives for it.
func (p plainIndex) definitions(s spotOf) []spotOf {
	m, k := p.mark(s), globalDef

	switch m.kind {
	case funcDef:
		return p.in([]int{s.file}, funcDef, p.name(s))
	case localDef, globalDef:
		return []spotOf{s}
	case call:
		k = funcDef
	}

	if m.in != none {
		for _, d := range p.in([]int{s.file}, localDef, p.name(s)) {
			if p.mark(d).in == m.in {
				return []spotOf{d}
			}
		}
	}

	known := []int{s.file}

	// No random root has more than 64 files; TestLevelTwoIsBounded checks that bound.
	for step := known; len(step) > 0 && len(known) <= 65; step = p.step(step, known) {
		if len(step) > 1 || step[0] != s.file {
			known = append(known, step...)
		}

		if len(known) > 65 {
			break
		}

		if found := p.in(step, k, p.name(s)); len(found) > 0 {
			return found
		}
	}

	all := make([]int, len(p.files))
	for i := range all {
		all[i] = i
	}

	if found := p.in(all, k, p.name(s)); len(found) > 0 || m.kind == call {
		return found
	}

	for _, a := range p.in([]int{s.file}, assignment, p.name(s)) {
		if p.mark(a).in == none {
			return []spotOf{a}
		}
	}

	return nil
}

// references returns the uses that share a definition with s, or that have none like s.
func (p plainIndex) references(s spotOf) []spotOf {
	var out []spotOf

	wanted, calls := p.definitions(s), p.mark(s).kind == call || p.mark(s).kind == funcDef

	for file := range p.files {
		for i, m := range p.files[file].facts.marks {
			u := spotOf{file, i}
			if m.kind >= funcDef || (m.kind == call) != calls || p.name(u) != p.name(s) || slices.Contains(wanted, u) {
				continue
			}

			own := p.definitions(u)
			if len(wanted) == 0 && len(own) == 0 || slices.ContainsFunc(own, func(d spotOf) bool { return slices.Contains(wanted, d) }) {
				out = append(out, u)
			}
		}
	}

	return out
}

// around returns the function around a use, or the script.
func (p plainIndex) around(u spotOf) string {
	f, fn := p.files[u.file], p.mark(u).fn
	for _, m := range f.facts.marks {
		if m.kind == funcDef && m.in == fn {
			return fmt.Sprintf("%s:%06d %s %02d", f.rel, m.line, f.facts.names[m.name], lsp.KindFunction)
		}
	}

	return fmt.Sprintf("%s:%06d %s %02d", f.rel, 0, path.Base(f.rel), lsp.KindFile)
}

func (p plainIndex) callers(s spotOf) []string {
	var out []string
	for _, u := range p.references(s) {
		out = append(out, p.around(u))
	}

	return sorted(out)
}

func (p plainIndex) callees(s spotOf) []string {
	var out []string

	for _, d := range p.definitions(s) {
		for i, m := range p.files[d.file].facts.marks {
			if m.kind != call || m.fn != p.mark(d).in {
				continue
			}

			for _, target := range p.definitions(spotOf{d.file, i}) {
				t := p.mark(target)
				out = append(out, fmt.Sprintf("%s:%06d %s %02d", p.files[target.file].rel, t.line, p.name(target), lsp.KindFunction))
			}
		}
	}

	return sorted(out)
}

func sorted(list []string) []string {
	slices.Sort(list)

	return slices.Compact(list)
}

func (p plainIndex) lines(list []spotOf) []string {
	var out []string
	for _, s := range list {
		out = append(out, fmt.Sprintf("%s:%06d", p.files[s.file].rel, p.mark(s).line))
	}

	slices.Sort(out)

	return out
}

// writer writes a random script with few names, so that they meet. The call in3 stands in the function number 3,
// in0 outside of functions.
type writer struct {
	strings.Builder

	r         *rand.Rand
	root      string // of an absolute path
	functions int
}

func (w *writer) one(of ...string) string { return of[w.r.IntN(len(of))] }
func (w *writer) name() string            { return w.one("a", "b", "c", "d") }

// function writes a function, and behind it commands that run where it is defined: in the function fn.
func (w *writer) function(fn, depth int) {
	w.functions++
	name, own := w.name(), w.functions

	fmt.Fprintf(w, "%s\nin%d\n", w.one(name+"() {", "function "+name+" {", "function "+name+"() {"), own)
	w.script(own, depth+1)
	w.WriteString("}")

	for w.r.IntN(3) == 0 {
		w.WriteString(w.one(" && ", " || ", " | "))

		switch w.r.IntN(4) {
		case 0:
			w.WriteString(w.name())
		case 1:
			w.WriteString(": $" + w.name())
		case 2:
			fmt.Fprintf(w, "in%d", fn)
		default:
			w.functions++
			fmt.Fprintf(w, "%s() { in%d; %s; }", w.name(), w.functions, w.name())
		}
	}

	w.WriteString("\n")
}

// script writes some commands of the function fn.
func (w *writer) script(fn, depth int) {
	inside := func(front, end string) {
		w.WriteString(front + "\n")
		w.script(fn, depth+1)
		w.WriteString(end + "\n")
	}

	for range 1 + w.r.IntN(6) {
		k := w.r.IntN(17)
		if depth == 3 {
			k = w.r.IntN(12)
		}

		switch k {
		case 0, 1:
			w.WriteString(w.name() + "\n")
		case 2:
			w.WriteString("trap " + w.name() + " EXIT\n")
		case 3:
			w.WriteString(w.name() + "=1\n")
		case 4, 5:
			w.WriteString(": $" + w.name() + "\n")
		case 6:
			w.WriteString("local " + w.name() + "\n")
		case 7:
			w.WriteString(w.one("export ", "local -g ") + w.name() + "\n")
		case 8, 9:
			path := w.one("x.sh", "./y.sh", "d/x.sh", "../x.sh", "d/z.sh", "z.sh", "none.sh", w.root+"/d/x.sh", w.root+"/y.sh")
			w.WriteString(w.one(". ", "source ", "source -- ") + path + "\n")
		case 10:
			w.WriteString("$(" + w.name() + ")\n")
		case 11:
			fmt.Fprintf(w, "cat <<E; %s\n$(%s; in%d) $%s\nE\n", w.name(), w.name(), fn, w.name())
		case 12:
			inside("if "+w.name()+"; then", "fi")
		case 13:
			inside("while "+w.name()+"; do", "done")
		case 14:
			inside("case $"+w.name()+" in\n"+w.name()+")", ";;\nesac")
		default:
			w.function(fn, depth)
		}
	}
}

var placed = regexp.MustCompile(`\bin\d`)

// wantTheFunctionsOf checks what the plain index takes from the walk: which function a command stands in, and
// that none is missing.
func wantTheFunctionsOf(t *testing.T, f *facts, text string) {
	t.Helper()

	found, numbers, names := 0, map[string]int32{"in0": none}, map[int32]string{none: "in0"}

	for _, m := range f.marks {
		name := f.names[m.name]
		if m.kind != call || !strings.HasPrefix(name, "in") {
			continue
		}

		found++

		if numbers[name] == 0 && names[m.fn] == "" {
			numbers[name], names[m.fn] = m.fn, name
		}

		if numbers[name] != m.fn || names[m.fn] != name {
			t.Errorf("%s on line %d stands in the function %d, where %q stands", name, m.line+1, m.fn, names[m.fn])
		}
	}

	if want := len(placed.FindAllString(text, -1)); found != want {
		t.Errorf("%d of %d commands found", found, want)
	}
}

func TestEveryAnswerEqualsThatOfThePlainIndex(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))

	for round := range 150 {
		h, files := openHandle(t, nil), map[string]string{}
		git, _ := h.git.(*fakeGit)

		for _, rel := range []string{"x.sh", "y.sh", "z.sh", "d/x.sh", "d/z.sh"} {
			w := writer{r: r, root: h.root}
			w.script(0, 0)

			files[rel] = w.String()
			if r.IntN(4) == 0 {
				files[rel] = strings.ReplaceAll(files[rel], "\n", "\r\n")
			}

			put(t, h.root, rel, files[rel])
			git.files = append(git.files, rel)
		}

		s, err := h.files(context.Background())
		if err != nil || len(s.files) != len(files) {
			t.Fatalf("round %d: %v, %v", round, s, err)
		}

		p := plainIndex{root: h.root, files: s.files}

		for file, f := range s.files {
			wantTheFunctionsOf(t, f.facts, files[f.rel])

			for i, m := range f.facts.marks {
				at := spotOf{file, i}
				compare(t, h, p, at, lsp.Position{Path: filepath.Join(h.root, f.rel), Line: int(m.line), Char: int(m.char)})
			}
		}

		if t.Failed() {
			t.Fatalf("round %d: %q", round, files)
		}
	}
}

// The random scripts have no function with the name of a file.
func TestTheAnswersAboutAScriptAndAFunctionOfItsName(t *testing.T) {
	h := openHandle(t, map[string]string{
		"b.sh": "b.sh() { k; b.sh; }; k; b.sh\nx() { k; }\nk() { :; }", "c.sh": "c.sh() { b.sh; }; k", "d.sh": "k\nd.sh() { k; }",
	})

	s, err := h.files(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	p := plainIndex{root: h.root, files: s.files}

	for file, f := range s.files {
		for i, m := range f.facts.marks {
			compare(t, h, p, spotOf{file, i}, position(h, f.rel, m))
		}
	}
}

func compare(t *testing.T, h *Handle, p plainIndex, at spotOf, pos lsp.Position) {
	t.Helper()

	ctx := context.Background()
	where := fmt.Sprintf("%s %s in %s:%d", kindNames[p.mark(at).kind], p.name(at), p.files[at.file].rel, pos.Line+1)

	for name, c := range map[string]struct {
		ask  func(context.Context, lsp.Position) ([]lsp.Location, error)
		want []string
	}{"definition": {h.Definition, p.lines(p.definitions(at))}, "references": {h.References, p.lines(p.references(at))}} {
		locs, err := c.ask(ctx, pos)

		var got []string
		for _, l := range locs {
			got = append(got, fmt.Sprintf("%s:%06d", strings.TrimPrefix(l.Path, h.root+"/"), l.Line))
		}

		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s of %s: %q, %v; want %q", name, where, got, err, c.want)
		}
	}

	var callers, callees []string
	if k := p.mark(at).kind; k == call || k == funcDef {
		callers, callees = p.callers(at), p.callees(at)
	}

	for name, c := range map[string]struct {
		ask  func(context.Context, lsp.Position) ([]lsp.Call, error)
		want []string
	}{"callers": {h.Incoming, callers}, "callees": {h.Outgoing, callees}} {
		list, err := c.ask(ctx, pos)

		var got []string
		for _, l := range list {
			got = append(got, fmt.Sprintf("%s:%06d %s %02d", strings.TrimPrefix(l.Path, h.root+"/"), l.Line, l.Name, l.Kind))
		}

		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s of %s: %q, %v; want %q", name, where, got, err, c.want)
		}
	}
}

// scripts returns the root of this repository and its shell files.
func scripts(t *testing.T) (root string, files []string) {
	t.Helper()

	root, err := filepath.Abs("../../../../..")
	if err != nil {
		t.Fatal(err)
	}

	for name := range strings.SplitSeq(gittest.Run(t, root, "ls-files", "-z"), "\x00") {
		if lang, _ := lsp.LanguageOf(name); lang == lsp.Shell {
			files = append(files, name)
		}
	}

	if len(files) < 13 {
		t.Fatalf("%q, want at least 13 scripts", files)
	}

	return root, files
}

// repository returns a handle on the shell files of this repository.
func repository(t *testing.T) *Handle {
	t.Helper()

	root, files := scripts(t)

	return NewIndex().Open(&fakeGit{files: files}, root, nil)
}

func TestTheScriptsOfThisRepository(t *testing.T) {
	h := repository(t)
	git, _ := h.git.(*fakeGit)

	s, err := h.files(context.Background())
	if err != nil || len(s.files) != len(git.files) {
		t.Fatalf("%d of %d files parse, %v", len(s.files), len(git.files), err)
	}

	for name, want := range map[string]string{
		"cleanup": "fetch_release", "config_check": "configure_missing configure_repair",
	} {
		list, err := h.Incoming(context.Background(), cursor(t, h, "install/install.sh", "\n|"+name+"() {"))

		var got []string
		for _, c := range list {
			got = append(got, c.Name)
		}

		slices.Sort(got)

		if err != nil || strings.Join(got, " ") != want {
			t.Errorf("the callers of %s are %q, %v; want %q", name, got, err, want)
		}
	}
}

// A call is in the references of a definition exactly when that definition is in the definition of the call. This
// covers functions only: the definition of a variable can be a local declaration or a first assignment, which are
// no symbols. TestEveryAnswerEqualsThatOfThePlainIndex covers variables.
func TestReferencesAreTheInverseOfDefinitions(t *testing.T) {
	h := repository(t)

	s, err := h.files(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	ask := func(method func(context.Context, lsp.Position) ([]lsp.Location, error), f file, line, char int32) map[string]int {
		locs, err := method(context.Background(), lsp.Position{Path: filepath.Join(h.root, f.rel), Line: int(line), Char: int(char)})
		if err != nil {
			t.Fatal(err)
		}

		out := map[string]int{}
		for _, l := range locs {
			out[fmt.Sprintf("%s:%d", l.Path, l.Line)]++
		}

		return out
	}

	type pair struct{ definition, call string }

	forward, backward := map[pair]int{}, map[pair]int{}

	for _, f := range s.files {
		asked := map[string]map[string]int{}

		for _, m := range f.facts.marks {
			if m.kind != call {
				continue
			}

			// One question for each name and file is enough: a definition of a call depends on nothing else, neither on
			// its place nor on the function around it.
			name := f.facts.names[m.name]
			if asked[name] == nil {
				asked[name] = ask(h.Definition, f, m.line, m.char)
			}

			for d := range asked[name] {
				forward[pair{d, fmt.Sprintf("%s:%d", filepath.Join(h.root, f.rel), m.line)}]++
			}
		}

		for _, d := range f.facts.symbols {
			if d.fn == none {
				continue
			}

			for c, n := range ask(h.References, f, d.line, d.char) {
				backward[pair{fmt.Sprintf("%s:%d", filepath.Join(h.root, f.rel), d.line), c}] += n
			}
		}
	}

	if len(forward) < 100 {
		t.Errorf("only %d calls with a definition", len(forward))
	}

	for p, n := range forward {
		if backward[p] != n {
			t.Errorf("%s defines %d calls at %s, References gives %d", p.definition, n, p.call, backward[p])
		}

		delete(backward, p)
	}

	for p := range backward {
		t.Errorf("References gives %s for %s, Definition does not", p.call, p.definition)
	}
}
