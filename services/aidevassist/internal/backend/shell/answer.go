package shell

import (
	"cmp"
	"context"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
)

// symbolLimit bounds the symbols of one outline. Only tests change it.
var symbolLimit = 20_000

// resultLimit bounds the places of one answer. Only tests change it.
var resultLimit = 50_000

// nearLimit bounds the files of level 2 for one file.
const nearLimit = 64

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

		k := lsp.KindFunction
		if s.fn == none {
			k = lsp.KindVariable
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

// at returns the mark that a position names: the one that stands there, else the first symbol whose declaration
// starts on the line, when the position lies between that start, or the blanks in front of it at the beginning of
// the line, and the name. Any other word names nothing.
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

	i = sort.Search(len(f.symbols), func(i int) bool { return int(f.symbols[i].from) >= line })
	if i == len(f.symbols) || int(f.symbols[i].from) != line {
		return mark{}, false
	}

	s := f.symbols[i]
	if char < int(s.fromChar) || int(s.line) == line && char >= int(s.char) {
		return mark{}, false
	}

	if s.fn == none {
		return mark{name: s.name, in: none, line: s.line, char: s.char, kind: globalDef}, true
	}

	return mark{name: s.name, in: s.fn, line: s.line, char: s.char, kind: funcDef}, true
}

// near are the files that a file reads with source, over several files.
type near struct {
	files []int32
	ends  []int32 // where each step ends in files
}

// source returns the file that a path behind source leads to in a file of dir, which is empty or ends with a
// slash. It opens nothing. The path is joined in buf: path.Join would allocate as many bytes as the directory
// is long for every line of a file.
func (s *state) source(dir, name string, buf *[]byte) (to int32, ok bool) {
	if filepath.IsAbs(name) {
		rel, err := filepath.Rel(s.root, name)
		if err != nil {
			return 0, false
		}

		to, ok = s.index[rel]

		return to, ok
	}

	name = path.Clean(name)
	below := name

	for dir != "" {
		behind, up := strings.CutPrefix(below, "../")
		if !up {
			break
		}

		dir, below = dir[:strings.LastIndexByte(dir[:len(dir)-1], '/')+1], behind
	}

	*buf = append(append((*buf)[:0], dir...), below...)
	if to, ok = s.index[string(*buf)]; ok {
		return to, true
	}

	to, ok = s.index[name]

	return to, ok
}

// sourced returns the files that a file reads itself, each once and without the file. More than what
// around can use are not looked up: at most nearLimit of them are known already, and one more ends it.
func (s *state) sourced(work *steps, from int32) []int32 {
	if known := s.sources[from].Load(); known != nil {
		return *known
	}

	var buf []byte

	out, seen := []int32{}, map[int32]bool{from: true}
	dir, _ := path.Split(s.files[from].rel)

	for _, name := range s.files[from].facts.paths {
		if work.over() {
			return nil
		}

		if to, ok := s.source(dir, name, &buf); ok && !seen[to] {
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
		seen, step := map[int32]bool{from: true}, []int32{from}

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
func (s *state) step(work *steps, last []int32, seen map[int32]bool, room int) []int32 {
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

// find returns the files of the root and the relative path of a file that a request names. more holds the facts of
// one that is not among them, nil for one that is.
func (h *Handle) find(ctx context.Context, name string) (s *state, rel string, more *facts, err error) {
	rel, ok := h.relative(name)
	if !ok {
		return nil, rel, nil, &Error{"cannot read " + rel + " for the shell index"}
	}

	if s, err = h.files(ctx); err != nil {
		return nil, rel, nil, err
	}

	if _, listed := s.index[rel]; !listed {
		if more, err = h.one(ctx, rel); err != nil {
			return nil, rel, nil, err
		}
	}

	return s, rel, more, nil
}

// named returns the files of an answer and what a position names in them. ok is false when it names nothing.
func (h *Handle) named(work *steps, pos lsp.Position) (s *state, t target, ok bool, err error) {
	s, rel, more, err := h.find(work.ctx, pos.Path)
	if err != nil {
		return nil, target{}, false, err
	}

	if more != nil {
		if s, err = h.with(work.ctx, s, rel, more); err != nil {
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

// location is the place of a name, or from its line to the last one of what it defines.
func (s *state) location(file, line, last int32) lsp.Location {
	return lsp.Location{Path: s.path(file), Line: int(line), EndLine: int(last)}
}

// Definition returns where the name at pos is defined: the line of the name and the last one of the function,
// the declaration or the first assignment.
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
				found.add(s.location(t.file, m.line, m.ref))

				break
			}
		}
	case t.first:
		id, _ := f.id(t.name)
		m := &f.marks[f.first[id]]
		found.add(s.location(t.file, m.line, m.ref))
	}

	for _, file := range t.files {
		f := s.files[file].facts

		for _, i := range f.definitions(t.name, t.variable) {
			if !found.add(s.location(file, f.symbols[i].line, f.symbols[i].last)) {
				return nil, work.err
			}
		}
	}

	return found.list, work.err
}

// concerned reports whether the uses of a name in a file have a definition of the target. id is the name in
// that file, defs are the files that define it.
func (s *state) concerned(work *steps, t *target, file, id int32, defs []def) bool {
	switch {
	case t.local != none, t.first:
		return file == t.file
	case len(t.files) == 0:
		// No file defines the name. A variable that the file assigns has its first assignment.
		return !t.variable || s.files[file].facts.first[id] == none
	}

	files, every := s.which(work, file, defs)

	return every || slices.ContainsFunc(files, func(file int32) bool {
		_, ok := slices.BinarySearch(t.files, file)

		return ok
	})
}

// uses hands out the uses of a target in the order of the files, until do returns false.
func (s *state) uses(work *steps, t target, do func(file int32, m *mark) bool) {
	defs := s.defs(t.name, t.variable)

	for i := range s.files {
		if work.over() {
			return
		}

		f := s.files[i].facts

		id, ok := f.id(t.name)
		if !ok || !s.concerned(work, &t, i32(i), id, defs) {
			continue
		}

		for _, at := range f.usesOf(id) {
			if work.over() {
				return
			}

			m := &f.marks[at]
			if t.variable == (m.kind == call) || m.in != t.local || t.first && at == f.first[id] {
				continue
			}

			if !do(i32(i), m) {
				return
			}
		}
	}
}

// References returns the uses of the name at pos, without its definitions.
func (h *Handle) References(ctx context.Context, pos lsp.Position) (out []lsp.Location, err error) {
	defer done(ctx, &out, &err)

	work := steps{ctx: ctx}

	s, t, ok, err := h.named(&work, pos)
	if err != nil || !ok {
		return nil, err
	}

	found := results[lsp.Location]{work: &work}

	s.uses(&work, t, func(file int32, m *mark) bool { return found.add(s.location(file, m.line, m.line)) })

	return found.list, work.err
}

// call returns one end of a call relation: a function, or the script for a call outside of functions, which
// has the kind File, the name of its file and the line 0.
func (s *state) call(file, fn int32) lsp.Call {
	f := s.files[file]
	c := lsp.Call{Name: path.Base(f.rel), Path: s.path(file), Kind: lsp.KindFile}

	if fn != none {
		symbol := f.facts.symbols[f.facts.funcs[fn]]
		c.Name, c.Line, c.Char, c.Kind = f.facts.names[symbol.name], int(symbol.line), int(symbol.char), lsp.KindFunction
	}

	return c
}

// sortCalls orders an answer by path, line and name. The kind of a script is lower than that of a function, so the
// script comes before a function with the name of its file on line 1.
func sortCalls(work *steps, list []lsp.Call) ([]lsp.Call, error) {
	order(work, list, func(a, b lsp.Call) int {
		return cmp.Or(strings.Compare(a.Path, b.Path), cmp.Compare(a.Line, b.Line), strings.Compare(a.Name, b.Name), cmp.Compare(a.Kind, b.Kind))
	})

	return list, work.err
}

// Incoming returns the callers of the function at pos.
func (h *Handle) Incoming(ctx context.Context, pos lsp.Position) (out []lsp.Call, err error) {
	defer done(ctx, &out, &err)

	work := steps{ctx: ctx}

	s, t, ok, err := h.named(&work, pos)
	if err != nil || !ok || t.variable {
		return nil, err
	}

	// What tells two callers apart: two functions of one name can stand on one line, and a function can have the
	// name of its script.
	type caller struct {
		file   int32
		line   int
		name   string
		script bool
	}

	found, seen := results[lsp.Call]{work: &work}, map[caller]bool{}

	s.uses(&work, t, func(file int32, m *mark) bool {
		call := s.call(file, m.fn)

		c := caller{file: file, line: call.Line, name: call.Name, script: m.fn == none}
		if seen[c] {
			return true
		}

		seen[c] = true

		return found.add(call)
	})

	return sortCalls(&work, found.list)
}

// Outgoing returns the functions that the one at pos calls.
func (h *Handle) Outgoing(ctx context.Context, pos lsp.Position) (out []lsp.Call, err error) {
	defer done(ctx, &out, &err)

	work := steps{ctx: ctx}

	s, t, ok, err := h.named(&work, pos)
	if err != nil || !ok || t.variable {
		return nil, err
	}

	c := callees{s: s, found: results[lsp.Call]{work: &work}, all: map[string]bool{}, seen: map[def]bool{}}

	for _, file := range t.files {
		if !c.of(file, t.name) {
			break
		}
	}

	return sortCalls(&work, c.found.list)
}

// Prepare returns the function whose name stands at pos, as the start of a walk with Callers and Callees: a
// definition, or a call, also of a command that no file defines. The entry stands at the first column of the name, as
// in every other answer, so that a walk knows its start again. For any other place it returns nothing. A file that git
// does not list is an error: the next question of the walk would not know the calls in it.
func (h *Handle) Prepare(ctx context.Context, pos lsp.Position) (out []lsp.Call, err error) {
	defer done(ctx, &out, &err)

	s, rel, more, err := h.find(ctx, pos.Path)

	switch {
	case err != nil:
		return nil, err
	case more != nil:
		return nil, &Error{rel + " is not among the files that git lists"}
	}

	f := s.files[s.index[rel]].facts

	m, ok := f.at(pos.Line, pos.Char)
	if !ok || m.kind != call && m.kind != funcDef {
		return nil, nil
	}

	return []lsp.Call{{Name: f.names[m.name], Path: pos.Path, Line: int(m.line), Char: int(m.char), Kind: lsp.KindFunction}}, nil
}

// Callers returns the callers of an entry of an earlier answer, as Incoming does at its place. A script has none:
// nothing calls it, and its line 0 is the place of whatever else stands there.
func (h *Handle) Callers(ctx context.Context, of lsp.Call) ([]lsp.Call, error) {
	if of.Kind == lsp.KindFile {
		return nil, nil
	}

	return h.Incoming(ctx, lsp.Position{Path: of.Path, Line: of.Line, Char: of.Char})
}

// Callees returns the functions that an entry of an earlier answer calls, as Outgoing does at its place. The calls of
// a script are not asked.
func (h *Handle) Callees(ctx context.Context, of lsp.Call) ([]lsp.Call, error) {
	if of.Kind == lsp.KindFile {
		return nil, nil
	}

	return h.Outgoing(ctx, lsp.Position{Path: of.Path, Line: of.Line, Char: of.Char})
}

// Implementation has no answer; the lenses do not ask for one.
func (h *Handle) Implementation(context.Context, lsp.Position) ([]lsp.Location, error) {
	return nil, &Error{"the shell index has no implementations"}
}

// callees collects the definitions of calls, each once.
type callees struct {
	s     *state
	found results[lsp.Call]
	all   map[string]bool // the names whose definitions of level 3 are in the answer
	seen  map[def]bool    // the names and files whose definitions are
}

// of adds the callees of the functions of a name in a file. It returns false when the work is over.
func (c *callees) of(file int32, name string) bool {
	f, asked := c.s.files[file].facts, map[int32]bool{}

	for _, i := range f.definitions(name, false) {
		if c.found.work.over() {
			return false
		}

		for _, at := range f.callsOf(f.symbols[i].fn) {
			if c.found.work.over() {
				return false
			}

			if callee := f.marks[at].name; !asked[callee] {
				asked[callee] = true

				if !c.add(file, f.names[callee]) {
					return false
				}
			}
		}
	}

	return true
}

// add adds the definitions of a name that count in a file.
func (c *callees) add(from int32, name string) bool {
	defs := c.s.defs(name, false)

	files, every := c.s.which(c.found.work, from, defs)
	for _, file := range files {
		if !c.in(def{name: name, file: file}) {
			return false
		}
	}

	if !every || c.all[name] {
		return c.found.work.err == nil
	}

	c.all[name] = true

	for _, d := range defs {
		if !c.in(d) {
			return false
		}
	}

	return true
}

// in adds the functions of a name in a file, once, and only one of those on the same line.
func (c *callees) in(d def) bool {
	if c.found.work.over() {
		return false
	}

	if c.seen[d] {
		return true
	}

	c.seen[d] = true
	f, last := c.s.files[d.file].facts, int32(none)

	for _, i := range f.definitions(d.name, false) {
		if c.found.work.over() {
			return false
		}

		if s := f.symbols[i]; s.line != last {
			last = s.line

			if !c.found.add(c.s.call(d.file, s.fn)) {
				return false
			}
		}
	}

	return true
}
