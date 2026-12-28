package shell

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

const (
	nameLimit = 256  // bytes of a name
	pathLimit = 4096 // bytes of a path behind source
	looks     = 1024 // steps between two looks at the context
	none      = -1   // no function, no mark, no symbol
)

// The estimate of the memory that a fact takes, with its part of the lists that a handle makes. A test
// compares it with the heap.
const (
	markCost   = 40
	nameCost   = 40 // and the bytes of the name
	symbolCost = 64
	pathCost   = 32  // and the bytes of the path
	nearCost   = 640 // of a file that reads others
)

// errSyntax says that a try to read a file failed. The error of the parser can quote the source, so it
// goes nowhere.
var errSyntax = errors.New("syntax error")

// steps counts the steps of a loop and looks at the context after every 1,024 of them.
type steps struct {
	ctx context.Context
	n   int
	err error // the first one ends the work
}

// over counts a step and reports whether the work is over.
func (s *steps) over() bool {
	if s.n++; s.err == nil && s.n%looks == 0 {
		s.err = s.ctx.Err()
	}

	return s.err != nil
}

// i32 stores a number of things in a file or a root.
func i32(n int) int32 {
	return int32(n) //nolint:gosec // a file has at most 2 MiB and a root fewer files and facts than bytes
}

func offset(p syntax.Pos) int32 {
	return int32(p.Offset()) //nolint:gosec // a file has at most 2 MiB
}

type kind uint8

// The uses come first, the definitions behind them.
const (
	call kind = iota
	expansion
	assignment
	funcDef
)

// mark is a place in a file that holds a name.
type mark struct {
	name int32 // in names
	at   int32 // the offset of its first byte
	fn   int32 // the innermost function around it
	in   int32 // of funcDef the function itself
	kind kind
}

// function is a function of the file. The one around it stands in front of it.
type function struct {
	parent int32
}

// frame is a node around the current one.
type frame struct {
	node   syntax.Node
	fn     int32 // the function around what lies below
	bare   bool  // the node stands where a bare name is a variable
	target bool  // an operator assigns to the node
}

// walker takes the facts out of the trees of one file.
type walker struct {
	steps

	text  []byte
	ids   map[string]int32
	names []string
	marks []mark
	funcs []function
	paths []string // behind source, each once
	known map[string]bool
	cost  int
	stack []frame
}

// textReader returns the error of the context once it is over.
type textReader struct {
	ctx  context.Context
	text *bytes.Reader
}

func (r textReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}

	return r.text.Read(p)
}

// reading is a variable for the tests, which count, stop and break reads with it.
var reading = func(ctx context.Context, text []byte) io.Reader {
	return textReader{ctx: ctx, text: bytes.NewReader(text)}
}

// parse reads a file as Bash and, when that fails, once more as POSIX. It returns nil without an error
// when it is neither.
func parse(ctx context.Context, text []byte) (*walker, error) {
	for _, lang := range []syntax.LangVariant{syntax.LangBash, syntax.LangPOSIX} {
		w, err := walk(ctx, text, lang)
		if !errors.Is(err, errSyntax) {
			return w, err
		}
	}

	return nil, nil
}

// walk reads a file in one dialect, one statement at the top level after the other, so that only one tree
// is in memory.
func walk(ctx context.Context, text []byte, lang syntax.LangVariant) (*walker, error) {
	w := &walker{steps: steps{ctx: ctx}, text: text, ids: map[string]int32{}, known: map[string]bool{}, stack: []frame{{fn: none}}}

	for stmt, err := range syntax.NewParser(syntax.Variant(lang)).StmtsSeq(reading(ctx, text)) {
		if err != nil {
			if ended := ctx.Err(); ended != nil {
				return nil, ended
			}

			return nil, errSyntax
		}

		syntax.Walk(stmt, w.visit)

		if w.err != nil {
			return nil, w.err
		}
	}

	return w, nil
}

// visit is called for every node, and with nil when the children of one are done.
func (w *walker) visit(node syntax.Node) bool {
	if node == nil {
		w.stack = w.stack[:len(w.stack)-1]

		return true
	}

	if w.over() {
		return false
	}

	parent := &w.stack[len(w.stack)-1]
	child := frame{node: node, fn: parent.fn}
	child.bare, child.target = operand(parent, node)

	switch n := node.(type) {
	case *syntax.FuncDecl:
		w.function(n, &child)
	case *syntax.CallExpr:
		w.command(n, &child)
	case *syntax.DeclClause:
		w.declaration(n, &child)
	case *syntax.Assign:
		w.assign(n, parent)
	case *syntax.WordIter:
		if n.Name != nil {
			w.variable(assignment, n.Name, child.fn)
		}
	case *syntax.Word:
		w.word(n, &child)
	case *syntax.ParamExp:
		w.parameter(n, parent, child.fn)
	}

	w.stack = append(w.stack, child)

	return true
}

// operand says how a node stands in the arithmetic of the node above it.
func operand(parent *frame, node syntax.Node) (bare, target bool) {
	switch p := parent.node.(type) {
	case *syntax.ArithmExp, *syntax.ArithmCmd, *syntax.LetClause, *syntax.CStyleLoop:
		return true, false
	case *syntax.ParenArithm:
		return parent.bare, false
	case *syntax.UnaryArithm:
		return parent.bare, p.Op == syntax.Inc || p.Op == syntax.Dec
	case *syntax.BinaryArithm:
		return parent.bare, assigns(p.Op) && node == p.X
	case *syntax.BinaryTest:
		return compares(p.Op), false
	case *syntax.ParamExp:
		// The index is no such place: a bare word in it can be a key.
		return p.Slice != nil && (node == p.Slice.Offset || node == p.Slice.Length), false
	}

	return false, false
}

func assigns(op syntax.BinAritOperator) bool {
	switch op {
	case syntax.Assgn, syntax.AddAssgn, syntax.SubAssgn, syntax.MulAssgn, syntax.QuoAssgn, syntax.RemAssgn, syntax.AndAssgn,
		syntax.OrAssgn, syntax.XorAssgn, syntax.ShlAssgn, syntax.ShrAssgn, syntax.AndBoolAssgn, syntax.OrBoolAssgn,
		syntax.XorBoolAssgn, syntax.PowAssgn:
		return true
	}

	return false
}

// compares reports whether an operator of [[ ]] calculates with both sides.
func compares(op syntax.BinTestOperator) bool {
	switch op {
	case syntax.TsEql, syntax.TsNeq, syntax.TsLss, syntax.TsLeq, syntax.TsGtr, syntax.TsGeq:
		return true
	}

	return false
}

// literal is a text that stands in the file as it is.
type literal struct {
	value string
	at    int32
}

// lit returns the text of a literal. ok is false for an empty one, one with a backslash and one that an
// escaped line break cuts.
func lit(l *syntax.Lit) (literal, bool) {
	return piece(l.Value, offset(l.ValuePos), offset(l.ValueEnd))
}

func piece(value string, from, to int32) (literal, bool) {
	return literal{value: value, at: from}, value != "" && int(to-from) == len(value) && !strings.Contains(value, `\`)
}

// plain returns the text of a word that is one literal, or one quoted string that holds only a literal.
func plain(w *syntax.Word) (literal, bool) {
	if w == nil || len(w.Parts) != 1 {
		return literal{}, false
	}

	switch p := w.Parts[0].(type) {
	case *syntax.Lit:
		return lit(p)
	case *syntax.SglQuoted:
		if !p.Dollar {
			return piece(p.Value, offset(p.Left)+1, offset(p.Right))
		}
	case *syntax.DblQuoted:
		if p.Dollar || len(p.Parts) != 1 {
			break
		}

		if l, ok := p.Parts[0].(*syntax.Lit); ok {
			return lit(l)
		}
	}

	return literal{}, false
}

// isCommand reports whether a text can name a command: it holds nothing that an unquoted word cannot hold.
func isCommand(value string) bool {
	return len(value) <= nameLimit && !strings.ContainsAny(value, " \t\r\n;&|<>()$\"'`")
}

func isVariable(value string) bool { return len(value) <= nameLimit && syntax.ValidName(value) }

// pay adds to the estimate and ends the walk above the bound.
func (w *walker) pay(bytes int) {
	if w.cost += bytes; w.cost > factsLimit && w.err == nil {
		w.err = errFacts
	}
}

// id returns the number of a name. The name is copied: that of an assignment is a part of its whole text.
func (w *walker) id(name string) int32 {
	id, ok := w.ids[name]
	if !ok {
		name = strings.Clone(name)
		id = i32(len(w.names))
		w.ids[name] = id
		w.names = append(w.names, name)
		w.pay(nameCost + len(name))
	}

	return id
}

// add keeps a mark. It returns nil when the name does not stand at its place, which an escaped line break
// causes. The pointer is good until the next call.
func (w *walker) add(k kind, name literal, fn int32) *mark {
	if !bytes.HasPrefix(w.text[name.at:], []byte(name.value)) {
		return nil
	}

	w.pay(markCost)
	w.marks = append(w.marks, mark{name: w.id(name.value), at: name.at, fn: fn, in: none, kind: k})

	return &w.marks[len(w.marks)-1]
}

// variable adds the name of a literal when it is the name of a variable.
func (w *walker) variable(k kind, l *syntax.Lit, fn int32) {
	if name, ok := lit(l); ok && isVariable(name.value) {
		w.add(k, name, fn)
	}
}

func (w *walker) call(name literal, fn int32) {
	if isCommand(name.value) {
		w.add(call, name, fn)
	}
}

// function adds a function; what lies in it belongs to it. One without a name that counts is none.
func (w *walker) function(n *syntax.FuncDecl, child *frame) {
	if n.Name == nil {
		return
	}

	name, ok := lit(n.Name)
	if !ok || !isCommand(name.value) {
		return
	}

	m := w.add(funcDef, name, child.fn)
	if m == nil {
		return
	}

	w.pay(symbolCost)

	m.in = i32(len(w.funcs))
	w.funcs = append(w.funcs, function{parent: child.fn})
	child.fn = m.in
}

// declares reports whether a command declares the names behind it.
func declares(command string) bool {
	switch command {
	case "readonly", "export", "declare", "typeset", "local":
		return true
	}

	return false
}

// declaration reads a declaring command. The parser takes nameref for one too, but Bash has no such command.
func (w *walker) declaration(n *syntax.DeclClause, child *frame) {
	if name, ok := lit(n.Variant); ok && !declares(name.value) {
		w.call(name, child.fn)
	}
}

// command reads the words of a simple command.
func (w *walker) command(n *syntax.CallExpr, child *frame) {
	if len(n.Args) == 0 {
		return
	}

	name, ok := plain(n.Args[0])
	if !ok || declares(name.value) {
		return
	}

	w.call(name, child.fn)

	args := n.Args[1:]

	if name.value == "command" || name.value == "builtin" {
		args = w.behindOptions(args)
		if len(args) == 0 {
			return
		}

		// Any other word behind them is no call: they run a command and skip the functions.
		name, ok = plain(args[0])
		if !ok || name.value != "trap" && name.value != "source" && name.value != "." {
			return
		}

		w.call(name, child.fn)

		args = args[1:]
	}

	switch name.value {
	case "trap":
		args = w.behindOptions(args)
		if len(args) < 2 {
			return
		}

		if action, ok := plain(args[0]); ok && action.value != "-" {
			w.call(action, child.fn)
		}
	case "source", ".":
		if len(args) > 0 {
			w.source(args[0])
		}
	}
}

// behindOptions returns the words behind the options and "--".
func (w *walker) behindOptions(args []*syntax.Word) []*syntax.Word {
	for len(args) > 0 && !w.over() {
		option, ok := plain(args[0])
		if !ok || len(option.value) < 2 || option.value[0] != '-' {
			break
		}

		args = args[1:]

		if option.value == "--" {
			break
		}
	}

	return args
}

// source keeps the path of a file that this one reads.
func (w *walker) source(word *syntax.Word) {
	path, ok := plain(word)
	if !ok || len(path.value) > pathLimit || w.known[path.value] {
		return
	}

	if len(w.paths) == 0 {
		w.pay(nearCost)
	}

	w.pay(pathCost + len(path.value))

	value := strings.Clone(path.value)
	w.known[value] = true
	w.paths = append(w.paths, value)
}

// assign reads NAME=, NAME+= and NAME[i]= of a simple command.
func (w *walker) assign(n *syntax.Assign, parent *frame) {
	if _, ok := parent.node.(*syntax.CallExpr); ok && n.Name != nil {
		w.variable(assignment, n.Name, parent.fn)
	}
}

// word adds a bare name in arithmetic.
func (w *walker) word(n *syntax.Word, child *frame) {
	if !child.bare && !child.target || len(n.Parts) != 1 {
		return
	}

	if l, ok := n.Parts[0].(*syntax.Lit); ok {
		w.variable(use(child.target), l, child.fn)
	}
}

// parameter adds the name of a parameter expansion. In arithmetic a[i] is one without a dollar, and an
// operator can assign to it.
func (w *walker) parameter(n *syntax.ParamExp, parent *frame, fn int32) {
	if n.Param != nil {
		w.variable(use(parent.target && !n.Dollar.IsValid()), n.Param, fn)
	}
}

func use(target bool) kind {
	if target {
		return assignment
	}

	return expansion
}
