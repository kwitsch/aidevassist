package shell

import (
	"context"
	"fmt"
	"math/rand/v2"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
)

// spotOf is a mark of a file.
type spotOf struct{ file, mark int }

// plainIndex answers by the rules alone. It uses the marks of the facts and none of their lists.
type plainIndex struct{ files []file }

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

// step returns the files that some files read with source and that are not known yet.
func (p plainIndex) step(from, known []int) []int {
	var out []int

	for _, file := range from {
		for _, source := range p.files[file].facts.paths {
			to := p.find(path.Join(path.Dir(p.files[file].rel), source))
			if to < 0 {
				to = p.find(path.Clean(source))
			}

			if to >= 0 && !slices.Contains(known, to) && !slices.Contains(out, to) {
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
			return fmt.Sprintf("%s:%06d %s", f.rel, m.line, f.facts.names[m.name])
		}
	}

	return fmt.Sprintf("%s:%06d %s", f.rel, 0, path.Base(f.rel))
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
				out = append(out, fmt.Sprintf("%s:%06d %s", p.files[target.file].rel, t.line, p.name(target)))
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

// script writes a random script with few names, so that they meet.
func script(r *rand.Rand, b *strings.Builder, depth int) {
	name := func() string { return string(rune('a' + r.IntN(4))) }
	sources := []string{"x.sh", "./y.sh", "d/x.sh", "../x.sh", "d/z.sh", "z.sh", "none.sh"}

	for range 1 + r.IntN(6) {
		switch r.IntN(12) {
		case 0, 1:
			b.WriteString(name() + "\n")
		case 2:
			b.WriteString("trap " + name() + " EXIT\n")
		case 3:
			b.WriteString(name() + "=1\n")
		case 4, 5:
			b.WriteString(": $" + name() + "\n")
		case 6:
			b.WriteString("local " + name() + "\n")
		case 7:
			b.WriteString("export " + name() + "\n")
		case 8:
			b.WriteString(". " + sources[r.IntN(len(sources))] + "\n")
		case 9:
			b.WriteString("cat <<E; " + name() + "\n$(" + name() + ") $" + name() + "\nE\n")
		default:
			if depth < 3 {
				b.WriteString(name() + "() { :\n")
				script(r, b, depth+1)
				b.WriteString("}\n")
			}
		}
	}
}

func TestEveryAnswerEqualsThatOfThePlainIndex(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))

	for round := range 150 {
		files := map[string]string{}

		for _, rel := range []string{"x.sh", "y.sh", "z.sh", "d/x.sh", "d/z.sh"} {
			var b strings.Builder

			script(r, &b, 0)

			files[rel] = b.String()
		}

		h := openHandle(t, files)

		s, err := h.files(context.Background())
		if err != nil || len(s.files) != len(files) {
			t.Fatalf("round %d: %v, %v", round, s, err)
		}

		p := plainIndex{files: s.files}

		for file, f := range s.files {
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
			got = append(got, fmt.Sprintf("%s:%06d %s", strings.TrimPrefix(l.Path, h.root+"/"), l.Line, l.Name))
		}

		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s of %s: %q, %v; want %q", name, where, got, err, c.want)
		}
	}
}

// repository returns a handle on the shell files of this repository.
func repository(t *testing.T) *Handle {
	t.Helper()

	root, err := filepath.Abs("../../../../..")
	if err != nil {
		t.Fatal(err)
	}

	git := &fakeGit{}

	for _, dir := range []string{".github/scripts", "development/scripts/test/support", "install"} {
		found, err := filepath.Glob(filepath.Join(root, dir, "*.sh"))
		if err != nil || len(found) == 0 {
			t.Fatalf("%s: %v, %v", dir, found, err)
		}

		for _, name := range found {
			git.files = append(git.files, strings.TrimPrefix(name, root+"/"))
		}
	}

	return NewIndex().Open(git, root, nil)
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

// A call is in the references of a definition exactly when that definition is in the definition of the call.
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

			// All calls of a name in a file have the same definitions.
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
