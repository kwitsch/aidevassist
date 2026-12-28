package shell

import (
	"cmp"
	"context"
	"path"
	"path/filepath"
	"slices"
	"sort"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
)

// symbolLimit bounds the symbols of one outline. Only tests change it.
var symbolLimit = 20_000

// resultLimit bounds the places of one answer. Only tests change it.
var resultLimit = 50_000

// nearLimit bounds the files of level 2 for one file.
const nearLimit = 64

// Symbol kinds of the language server protocol.
const (
	kindFunction = 12
	kindVariable = 13
)

// DocumentSymbols returns the outline of a file: its functions and global declarations, parents before
// children.
func (h *Handle) DocumentSymbols(ctx context.Context, path string) (out []lsp.Symbol, err error) {
	defer done(ctx, &out, &err)

	rel, ok := h.relative(path)
	if !ok {
		return nil, &Error{"cannot read " + rel + " for the shell index"}
	}

	f, err := h.one(ctx, rel)
	if err != nil {
		return nil, err
	}

	if len(f.symbols) > symbolLimit {
		return nil, &Error{"more than 20000 symbols in " + rel}
	}

	out = make([]lsp.Symbol, 0, len(f.symbols))
	work := steps{ctx: ctx}

	for _, s := range f.symbols {
		if work.over() {
			return nil, work.err
		}

		k := kindFunction
		if s.fn == none {
			k = kindVariable
		}

		out = append(out, lsp.Symbol{
			Name: f.names[s.name], Kind: k, Line: int(s.first), EndLine: int(s.last),
			SelLine: int(s.line), SelChar: int(s.char), Depth: int(s.depth),
		})
	}

	return out, nil
}

// results collects an answer up to resultLimit. An error of the work leaves it unfinished.
type results[T any] struct {
	work *steps
	list []T
}

// add returns false when the work is over.
func (r *results[T]) add(v T) bool {
	if len(r.list) >= resultLimit && r.work.err == nil {
		r.work.err = &Error{"more than 50000 places"}
	}

	if r.work.over() {
		return false
	}

	r.list = append(r.list, v)

	return true
}

// at returns the mark that a position names.
func (f *facts) at(line, char int) (mark, bool) {
	i := sort.Search(len(f.marks), func(i int) bool {
		m := &f.marks[i]

		return int(m.line) > line || int(m.line) == line && int(m.char) > char
	})

	if i > 0 {
		if m := f.marks[i-1]; int(m.line) == line && char < int(m.char)+width(f.names[m.name]) {
			return m, true
		}
	}

	i = sort.Search(len(f.symbols), func(i int) bool { return int(f.symbols[i].first) >= line })
	if i == len(f.symbols) || int(f.symbols[i].first) != line {
		return mark{}, false
	}

	s := f.symbols[i]
	if s.fn == none {
		return mark{name: s.name, in: none, kind: globalDef}, true
	}

	return mark{name: s.name, in: s.fn, kind: funcDef}, true
}

// near are the files that a file reads with source, over several files.
type near struct {
	files []int32
	ends  []int32 // where each step ends in files
}

// source returns the file that a path behind source leads to. It opens nothing.
func (s *state) source(from int32, name string) (to int32, ok bool) {
	if filepath.IsAbs(name) {
		rel, err := filepath.Rel(s.root, name)
		if err != nil {
			return 0, false
		}

		to, ok = s.index[rel]

		return to, ok
	}

	if to, ok = s.index[path.Join(path.Dir(s.files[from].rel), name)]; ok {
		return to, true
	}

	to, ok = s.index[path.Clean(name)]

	return to, ok
}

// sourced returns the files that a file reads itself, each once and without the file. More than what
// around can use are not looked up: at most nearLimit of them are known already, and one more ends it.
func (s *state) sourced(work *steps, from int32) []int32 {
	if known := s.sources[from].Load(); known != nil {
		return *known
	}

	out, seen := []int32{}, map[int32]bool{from: true}

	for _, name := range s.files[from].facts.paths {
		if work.over() {
			return nil
		}

		if to, ok := s.source(from, name); ok && !seen[to] {
			seen[to] = true
			out = append(out, to)
		}

		if len(out) > 2*nearLimit+1 {
			break
		}
	}

	s.sources[from].Store(&out)

	return out
}

// around returns the files of level 2 of a file.
func (s *state) around(work *steps, from int32) *near {
	if known := s.near[from].Load(); known != nil {
		return known
	}

	n := &near{}

	if len(s.files[from].facts.paths) > 0 {
		seen, step := make([]bool, len(s.files)), []int32{from}
		seen[from] = true

		for len(step) > 0 {
			step = s.step(work, step, seen, nearLimit-len(n.files))
			if len(step) > 0 {
				n.files = append(n.files, step...)
				n.ends = append(n.ends, i32(len(n.files)))
			}
		}
	}

	if work.err == nil {
		s.near[from].Store(n)
	}

	return n
}

// step returns what the files of the last step read and nobody before, nothing when that is more than room.
func (s *state) step(work *steps, last []int32, seen []bool, room int) []int32 {
	var next []int32

	for _, from := range last {
		for _, to := range s.sourced(work, from) {
			if work.over() {
				return nil
			}

			if seen[to] {
				continue
			}

			if len(next) == room {
				return nil
			}

			seen[to] = true
			next = append(next, to)
		}
	}

	return next
}

// defs returns the files that define a name.
func (s *state) defs(name string, variable bool) []def {
	list := s.funcs
	if variable {
		list = s.vars
	}

	from := sort.Search(len(list), func(i int) bool { return list[i].name >= name })
	to := from + sort.Search(len(list)-from, func(i int) bool { return list[from+i].name > name })

	return list[from:to]
}

// which returns the files of defs whose definitions count in a file: its own, or those of the nearest step.
// every is true when these are all others; there is no list of them.
func (s *state) which(work *steps, from int32, defs []def) (files []int32, every bool) {
	defines := func(file int32) bool {
		_, ok := slices.BinarySearchFunc(defs, file, func(d def, file int32) int { return cmp.Compare(d.file, file) })

		return ok
	}

	if len(defs) == 0 {
		return nil, false
	}

	if defines(from) {
		return []int32{from}, false
	}

	near, start := s.around(work, from), int32(0)

	for _, end := range near.ends {
		for _, file := range near.files[start:end] {
			if work.over() {
				return nil, false
			}

			if defines(file) {
				files = append(files, file)
			}
		}

		if len(files) > 0 {
			slices.Sort(files)

			return files, false
		}

		start = end
	}

	return nil, true
}

// target is what a position names: all definitions of the name in files, else one variable of file, else a
// name without a definition.
type target struct {
	name     string
	variable bool
	files    []int32 // sorted
	file     int32
	local    int32 // the function that declares the variable, none for one that is not local
	first    bool  // the first assignment in file stands for a definition
}

// aim returns what a mark of a file names.
func (s *state) aim(work *steps, file int32, m mark) target {
	f := s.files[file].facts
	t := target{name: f.names[m.name], variable: m.kind != call && m.kind != funcDef, file: file, local: none}

	switch {
	case m.kind == funcDef, m.kind == globalDef:
		t.files = []int32{file}
	case m.in != none:
		t.local = m.in
	default:
		defs := s.defs(t.name, t.variable)

		files, every := s.which(work, file, defs)
		if every {
			for _, d := range defs {
				if work.over() {
					break
				}

				files = append(files, d.file)
			}
		}

		t.files = files
		t.first = t.variable && len(files) == 0 && f.first[m.name] != none
	}

	return t
}

// named returns the files of an answer and what a position names in them. ok is false when it names nothing.
func (h *Handle) named(work *steps, pos lsp.Position) (s *state, t target, ok bool, err error) {
	rel, ok := h.relative(pos.Path)
	if !ok {
		return nil, target{}, false, &Error{"cannot read " + rel + " for the shell index"}
	}

	if s, err = h.files(work.ctx); err != nil {
		return nil, target{}, false, err
	}

	if _, listed := s.index[rel]; !listed {
		f, err := h.one(work.ctx, rel)
		if err != nil {
			return nil, target{}, false, err
		}

		if s, err = h.with(work.ctx, s, rel, f); err != nil {
			return nil, target{}, false, err
		}
	}

	file := s.index[rel]

	m, ok := s.files[file].facts.at(pos.Line, pos.Char)
	if !ok {
		return nil, target{}, false, nil
	}

	return s, s.aim(work, file, m), true, work.err
}

// definitions returns the functions or the global variable of a name in a file, as symbols.
func (f *facts) definitions(name string, variable bool) []int32 {
	id, ok := f.id(name)

	switch {
	case !ok, variable && f.global[id] == none:
		return nil
	case variable:
		return f.global[id : id+1]
	}

	return f.defsOf(id)
}

// path returns the absolute path of a file. An answer has up to 50,000 places and a path up to 4,096 bytes,
// so the places in one file share it.
func (s *state) path(file int32) string {
	if known := s.paths[file].Load(); known != nil {
		return *known
	}

	name := filepath.Join(s.root, s.files[file].rel)
	s.paths[file].Store(&name)

	return name
}

// location is the place of a name.
func (s *state) location(file, line int32) lsp.Location {
	return lsp.Location{Path: s.path(file), Line: int(line), EndLine: int(line)}
}

// Definition returns where the name at pos is defined.
func (h *Handle) Definition(ctx context.Context, pos lsp.Position) (out []lsp.Location, err error) {
	defer done(ctx, &out, &err)

	work := steps{ctx: ctx}

	s, t, ok, err := h.named(&work, pos)
	if err != nil || !ok {
		return nil, err
	}

	found := results[lsp.Location]{work: &work}
	f := s.files[t.file].facts

	switch {
	case t.local != none:
		for _, m := range f.marks {
			if work.over() {
				break
			}

			if m.kind == localDef && m.in == t.local && f.names[m.name] == t.name {
				found.add(s.location(t.file, m.line))

				break
			}
		}
	case t.first:
		id, _ := f.id(t.name)
		found.add(s.location(t.file, f.marks[f.first[id]].line))
	}

	for _, file := range t.files {
		f := s.files[file].facts

		for _, i := range f.definitions(t.name, t.variable) {
			if !found.add(s.location(file, f.symbols[i].line)) {
				return nil, work.err
			}
		}
	}

	return found.list, work.err
}
