package shell

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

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
	fileCost   = 1024 // of every file, its places in the cache and in a handle included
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
	furtherUse // a further declaration
	funcDef
	localDef
	globalDef
	// These three exist only until settle: the first one of a name becomes globalDef, the others uses.
	maybeAssigned // by a command that only assigns, outside of functions
	maybeDeclared // by a command that declares it for the whole script
	maybeLocal    // by readonly or export in a function: when it has a local variable of that name, that one
)

// mark is a place in a file that holds a name.
type mark struct {
	name int32 // in names
	at   int32 // the offset of its first byte
	fn   int32 // the innermost function around it
	in   int32 // the function that declares the variable locally; of funcDef the function itself
	line int32
	char int32 // in UTF-16 units
	ref  int32 // its span, none without one; in the finished facts of a function or global declaration its symbol, else the last line
	kind kind
}

// span is the extent of a function, a declaration or an assignment: offsets first, lines after place. The
// one around it stands in front of it.
type span struct {
	parent int32
	first  int32
	end    int32 // the offset behind the last character, then the last line
	// Where the words begin that stand for a declaration: function, the declaring command, else the name. The offset,
	// then the line and the column; the column is 0 when only blanks are in front of them.
	start, startChar int32
}

// function is a function of the file. In the order of the file the one around it stands in front of it;
// after settle its place is its number in the preorder of the tree of functions.
type function struct {
	parent int32 // in the order of the file
	last   int32 // the last number inside of it
	depth  int32 // the functions around it
	span   int32 // in spans
}

// frame is a node around the current one.
type frame struct {
	node   syntax.Node
	fn     int32     // the function around what lies below
	span   int32     // the innermost span around it
	def    int32     // of the first statement of a body and the chains it leads: the place of its function in the stack
	bare   bool      // the node stands where a bare name is a variable
	target bool      // an operator assigns to the node
	args   bool      // the first word of the command is behind us
	decl   declaring // of a declaring command
}

// declaring says how a command declares the names behind it.
type declaring struct {
	command string // "" for every other command
	at      int32  // its offset
	global  bool   // an option holds g
	nothing bool   // an option holds f, F or p
}

// option reads what plain returns for a word behind the command. It returns false for the first one that is
// no option. A word made at run time can be one.
func (d *declaring) option(o literal, ok bool) bool {
	switch {
	case !ok:
		return true
	case o.value == "--" || len(o.value) < 2 || o.value[0] != '-' && o.value[0] != '+':
		return false
	case o.value[0] == '-':
		d.global = d.global || strings.Contains(o.value, "g")
		d.nothing = d.nothing || strings.ContainsAny(o.value, "fFp")
	}

	return true
}

// kind says what a name behind the command is in the function fn. ok is false when it is nothing.
func (d *declaring) kind(fn int32) (k kind, ok bool) {
	inside := fn != none

	switch {
	case d.command == "" || d.nothing:
		return 0, false
	case inside && (d.command == "readonly" || d.command == "export"):
		return maybeLocal, true
	case inside && !d.global:
		return localDef, true
	case d.command == "local" && !d.global:
		return furtherUse, true
	}

	return maybeDeclared, true
}

// walker takes the facts out of the trees of one file.
type walker struct {
	steps

	text   []byte
	ids    map[string]int32
	names  []string
	marks  []mark
	funcs  []function
	spans  []span
	global []int32  // for every name the mark of its global declaration, none without one
	first  []int32  // for every name the mark of the first assignment to a variable that is not local
	paths  []string // behind source, each once
	known  map[string]bool
	queue  []body // here-documents without a body yet
	cost   int
	stack  []frame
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

func newWalker(ctx context.Context, text []byte) *walker {
	return &walker{steps: steps{ctx: ctx}, text: text, ids: map[string]int32{}, known: map[string]bool{}, stack: []frame{{fn: none, span: none}}}
}

// statement takes the facts out of a statement at the top level and the here-documents that have arrived.
func (w *walker) statement(stmt *syntax.Stmt) error {
	syntax.Walk(stmt, w.visit)
	w.drain(false)

	return w.err
}

// walk reads a file in one dialect, one statement at the top level after the other, so that only one tree
// is in memory.
func walk(ctx context.Context, text []byte, lang syntax.LangVariant) (*walker, error) {
	w := newWalker(ctx, text)

	for stmt, err := range syntax.NewParser(syntax.Variant(lang)).StmtsSeq(reading(ctx, text)) {
		if err != nil {
			if ended := ctx.Err(); ended != nil {
				return nil, ended
			}

			return nil, errSyntax
		}

		if err := w.statement(stmt); err != nil {
			return nil, err
		}
	}

	w.drain(true)

	if w.err != nil {
		return nil, w.err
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
	child := frame{node: node, fn: parent.fn, span: parent.span}
	child.bare, child.target = operand(parent, node)
	w.leave(parent, &child)

	switch n := node.(type) {
	case *syntax.Lit:
		// The command of a clause: the assignments in front of it come before, its arguments behind.
		if _, ok := parent.node.(*syntax.DeclClause); ok {
			parent.args = true
		}
	case *syntax.FuncDecl:
		w.function(n, &child)
	case *syntax.CallExpr:
		w.command(n, &child)
	case *syntax.DeclClause:
		w.declaration(n, &child)
	case *syntax.Assign:
		w.assign(n, parent, &child)
	case *syntax.WordIter:
		if n.Name != nil {
			w.variable(assignment, n.Name, child.fn)
		}
	case *syntax.Word:
		w.word(n, parent, &child)
	case *syntax.ParamExp:
		w.parameter(n, parent, child.fn)
	case *syntax.Redirect:
		if n.Op == syntax.Hdoc || n.Op == syntax.DashHdoc {
			w.hereDocument(n, child)

			return false
		}
	}

	end, length := closing(node)
	w.reach(child.span, end, length)

	w.stack = append(w.stack, child)

	return true
}

// leave takes the right side of a chain out of the function whose body leads it. The parser puts the commands
// behind &&, ||, | and |& into the body, but they run where the function is defined. Every node looks only at
// the one above it, so a chain costs nothing extra, however its links nest.
func (w *walker) leave(parent, child *frame) {
	switch p := parent.node.(type) {
	case *syntax.FuncDecl:
		if child.node == p.Body {
			child.def = i32(len(w.stack) - 1)
		}
	case *syntax.Stmt:
		if _, ok := child.node.(*syntax.BinaryCmd); ok {
			child.def = parent.def
		}
	case *syntax.BinaryCmd:
		switch {
		case parent.def == 0: // the frame at the bottom of the stack is no function
		case child.node == p.X:
			child.def = parent.def
		default:
			around := &w.stack[parent.def-1]
			child.fn, child.span = around.fn, around.span
		}
	}
}

// closing returns the place and the length of the word, bracket or quote that closes a node; the place is
// not valid for a node that ends with a child. End is never called: for a chain it is linear in its length.
func closing(node syntax.Node) (syntax.Pos, int32) {
	switch n := node.(type) {
	case *syntax.Lit:
		return n.ValueEnd, 0
	case *syntax.SglQuoted:
		return n.Right, 1
	case *syntax.DblQuoted:
		return n.Right, 1
	case *syntax.CmdSubst:
		return n.Right, 1
	case *syntax.ProcSubst:
		return n.Rparen, 1
	case *syntax.ParamExp:
		return n.Rbrace, 1
	case *syntax.ArithmExp:
		if n.Bracket {
			return n.Right, 1
		}

		return n.Right, 2
	case *syntax.ArithmCmd:
		return n.Right, 2
	case *syntax.ParenArithm:
		return n.Rparen, 1
	case *syntax.UnaryArithm:
		return n.OpPos, 1
	case *syntax.ArrayExpr:
		return n.Rparen, 1
	case *syntax.ExtGlob:
		return n.Pattern.ValueEnd, 1
	case *syntax.Subshell:
		return n.Rparen, 1
	case *syntax.Block:
		return n.Rbrace, 1
	case *syntax.IfClause:
		return n.FiPos, 2
	case *syntax.WhileClause:
		return n.DonePos, loopEnd(n.Braces)
	case *syntax.ForClause:
		return n.DonePos, loopEnd(n.Braces)
	case *syntax.CStyleLoop:
		return n.Rparen, 2
	case *syntax.CaseClause:
		return n.Esac, 4
	case *syntax.TestClause:
		return n.Right, 2
	case *syntax.ParenTest:
		return n.Rparen, 1
	case *syntax.TimeClause:
		return n.Time, 4
	}

	return syntax.Pos{}, 0
}

// loopEnd is the length of done, or of the brace of a loop with braces.
func loopEnd(braces bool) int32 {
	if braces {
		return 1
	}

	return 4
}

// reach moves the end of the innermost span to the end of a closing word.
func (w *walker) reach(span int32, end syntax.Pos, length int32) {
	if span != none && end.IsValid() {
		w.spans[span].end = max(w.spans[span].end, offset(end)+length)
	}
}

// open starts a span at the offset first; what lies below child belongs to it. start is where the words of a
// declaration begin.
func (w *walker) open(child *frame, first, start int32) int32 {
	w.spans = append(w.spans, span{parent: child.span, first: first, end: first + 1, start: start})
	child.span = i32(len(w.spans) - 1)

	return child.span
}

// extent opens the span of a declaration or an assignment. The mark pays for the span, and one that can become
// a global declaration for its symbol too. command is what declares the name.
func (w *walker) extent(m *mark, command declaring, child *frame) {
	if m == nil {
		return
	}

	if m.kind >= maybeAssigned {
		w.pay(symbolCost)
	}

	start := m.at
	if command.command != "" {
		start = command.at
	}

	m.ref = w.open(child, m.at, start)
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
func (w *walker) lit(l *syntax.Lit) (literal, bool) {
	return w.piece(l.Value, offset(l.ValuePos), offset(l.ValueEnd))
}

func (w *walker) piece(value string, from, to int32) (literal, bool) {
	// The parser skips the \r of a \r\n but counts it, so that a literal in front of it ends behind it.
	end := int(from) + len(value)
	if int(to) == end+1 && bytes.HasPrefix(w.text[end:], []byte("\r\n")) {
		to--
	}

	return literal{value: value, at: from}, value != "" && int(to) == end && !strings.Contains(value, `\`)
}

// plain returns the text of a word that is one literal, or one quoted string that holds only a literal.
func (w *walker) plain(word *syntax.Word) (literal, bool) {
	if word == nil || len(word.Parts) != 1 {
		return literal{}, false
	}

	switch p := word.Parts[0].(type) {
	case *syntax.Lit:
		return w.lit(p)
	case *syntax.SglQuoted:
		if !p.Dollar {
			return w.piece(p.Value, offset(p.Left)+1, offset(p.Right))
		}
	case *syntax.DblQuoted:
		if p.Dollar || len(p.Parts) != 1 {
			break
		}

		if l, ok := p.Parts[0].(*syntax.Lit); ok {
			return w.lit(l)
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
	w.marks = append(w.marks, mark{name: w.id(name.value), at: name.at, fn: fn, in: none, ref: none, kind: k})

	return &w.marks[len(w.marks)-1]
}

// variable adds the name of a literal when it is the name of a variable.
func (w *walker) variable(k kind, l *syntax.Lit, fn int32) *mark {
	if name, ok := w.lit(l); ok && isVariable(name.value) {
		return w.add(k, name, fn)
	}

	return nil
}

func (w *walker) call(name literal, fn int32) {
	if isCommand(name.value) {
		w.add(call, name, fn)
	}
}

// function adds a function; what lies in it belongs to it, but see leave. One without a name that counts is none.
func (w *walker) function(n *syntax.FuncDecl, child *frame) {
	if n.Name == nil {
		return
	}

	name, ok := w.lit(n.Name)
	if !ok || !isCommand(name.value) {
		return
	}

	m := w.add(funcDef, name, child.fn)
	if m == nil {
		return
	}

	w.pay(symbolCost)

	m.in = i32(len(w.funcs))
	w.funcs = append(w.funcs, function{parent: child.fn, span: w.open(child, offset(n.Position), offset(n.Position))})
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
	if !declares(n.Variant.Value) {
		if name, ok := w.lit(n.Variant); ok {
			w.call(name, child.fn)
		}

		return
	}

	child.decl.command, child.decl.at = n.Variant.Value, offset(n.Variant.ValuePos)

	for _, arg := range n.Args {
		if w.over() || arg.Name != nil || !child.decl.option(w.plain(arg.Value)) {
			break
		}
	}
}

// command reads the words of a simple command.
func (w *walker) command(n *syntax.CallExpr, child *frame) {
	if len(n.Args) == 0 {
		return
	}

	name, ok := w.plain(n.Args[0])
	if !ok {
		return
	}

	if declares(name.value) {
		child.decl.command, child.decl.at = name.value, name.at
		if _, bare := n.Args[0].Parts[0].(*syntax.Lit); !bare {
			child.decl.at-- // the quote
		}

		for _, arg := range n.Args[1:] {
			if _, named := w.declared(arg); named || w.over() || !child.decl.option(w.plain(arg)) {
				break
			}
		}

		return
	}

	w.call(name, child.fn)

	args := n.Args[1:]

	if name.value == "command" || name.value == "builtin" {
		args = w.behindOptions(args, "vV") // with these they only say what the words are
		if len(args) == 0 {
			return
		}

		// Any other word behind them is no call: they run a command and skip the functions.
		name, ok = w.plain(args[0])
		if !ok || name.value != "trap" && name.value != "source" && name.value != "." {
			return
		}

		w.call(name, child.fn)

		args = args[1:]
	}

	switch name.value {
	case "trap":
		args = w.behindOptions(args, "")
		if len(args) < 2 {
			return
		}

		if action, ok := w.plain(args[0]); ok && action.value != "-" {
			w.call(action, child.fn)
		}
	case "source", ".":
		w.source(args)
	}
}

// behindOptions returns the words behind the options and "--", none behind an option that holds a letter of last.
func (w *walker) behindOptions(args []*syntax.Word, last string) []*syntax.Word {
	for len(args) > 0 && !w.over() {
		option, ok := w.plain(args[0])
		if !ok || len(option.value) < 2 || option.value[0] != '-' {
			break
		}

		args = args[1:]

		if option.value == "--" {
			break
		}

		if strings.ContainsAny(option.value, last) {
			return nil
		}
	}

	return args
}

// source keeps the path of a file that this one reads: the first argument behind an optional "--".
func (w *walker) source(args []*syntax.Word) {
	if len(args) > 0 {
		if first, ok := w.plain(args[0]); ok && first.value == "--" {
			args = args[1:]
		}
	}

	if len(args) == 0 {
		return
	}

	path, ok := w.plain(args[0])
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

// assign reads NAME=, NAME+= and NAME[i]= of a command, and the arguments of a declaring clause.
func (w *walker) assign(n *syntax.Assign, parent, child *frame) {
	switch p := parent.node.(type) {
	case *syntax.CallExpr:
		k := assignment
		if len(p.Args) == 0 && parent.fn == none {
			k = maybeAssigned
		}

		if n.Name != nil {
			w.extent(w.variable(k, n.Name, parent.fn), declaring{}, child)
		}
	case *syntax.DeclClause:
		switch {
		case n.Name == nil:
			w.declare(n.Value, parent, child)
		case !parent.args:
			w.extent(w.variable(assignment, n.Name, parent.fn), declaring{}, child)
		default:
			if k, ok := parent.decl.kind(parent.fn); ok {
				w.extent(w.variable(k, n.Name, parent.fn), parent.decl, child)
			}
		}
	}
}

// declare reads an argument of a declaring command that is a word.
func (w *walker) declare(word *syntax.Word, parent, child *frame) {
	k, ok := parent.decl.kind(parent.fn)
	if !ok {
		return
	}

	if name, ok := w.declared(word); ok {
		w.extent(w.add(k, name, parent.fn), parent.decl, child)
	}
}

// declared returns the name in NAME, "NAME", NAME=…, NAME+=… and NAME[…
func (w *walker) declared(word *syntax.Word) (literal, bool) {
	if name, ok := w.plain(word); ok && isVariable(name.value) {
		return name, true
	}

	if word == nil || len(word.Parts) == 0 {
		return literal{}, false
	}

	first, ok := word.Parts[0].(*syntax.Lit)
	if !ok {
		return literal{}, false
	}

	end := strings.IndexAny(first.Value, "=+[")

	// In a quoted declaring command Bash mode makes a literal of its own of the index.
	if end < 0 && len(word.Parts) > 1 {
		if index, ok := word.Parts[1].(*syntax.Lit); ok && strings.HasPrefix(index.Value, "[") {
			end = len(first.Value)
		}
	}

	if end < 0 || end < len(first.Value) && first.Value[end] == '+' && !strings.HasPrefix(first.Value[end:], "+=") {
		return literal{}, false
	}

	name := literal{value: first.Value[:end], at: offset(first.ValuePos)}

	return name, isVariable(name.value)
}

// word adds a bare name in arithmetic, and the names behind a declaring command.
func (w *walker) word(n *syntax.Word, parent, child *frame) {
	if _, ok := parent.node.(*syntax.CallExpr); ok {
		if parent.args {
			w.declare(n, parent, child)
		}

		parent.args = true

		return
	}

	if !child.bare && !child.target || len(n.Parts) != 1 {
		return
	}

	if l, ok := n.Parts[0].(*syntax.Lit); ok {
		w.variable(use(child.target), l, child.fn)
	}
}

// parameter adds the name of a parameter expansion. In arithmetic a[i] is one without a dollar, and an
// operator can assign to it. ${!pre*} and ${!pre@} hold only the start of names.
func (w *walker) parameter(n *syntax.ParamExp, parent *frame, fn int32) {
	if n.Param != nil && n.Names == 0 {
		w.variable(use(parent.target && !n.Dollar.IsValid()), n.Param, fn)
	}
}

func use(target bool) kind {
	if target {
		return assignment
	}

	return expansion
}

// order sorts list and reports whether it did. When the work is over all elements count as equal, so that
// the sort has nothing left to do.
func order[T any](s *steps, list []T, compare func(a, b T) int) bool {
	slices.SortFunc(list, func(a, b T) int {
		if s.over() {
			return 0
		}

		return compare(a, b)
	})

	return s.err == nil
}

// settle says what every mark is, once the whole file is read. Each of its parts stops when the work is over
// and then leaves the marks unfinished, so the next one must not use them.
func (w *walker) settle() error {
	w.number()

	if order(&w.steps, w.marks, func(a, b mark) int { return cmp.Compare(a.at, b.at) }) {
		w.scopes()
		w.choose()
	}

	return w.err
}

// number gives the functions their numbers in the preorder of the tree, by passes over the list: the
// function around another one stands in front of it.
func (w *walker) number() {
	size, next, numbers := make([]int32, len(w.funcs)), make([]int32, len(w.funcs)), make([]int32, len(w.funcs))

	for i := len(w.funcs) - 1; i >= 0; i-- {
		if w.over() {
			return
		}

		size[i]++

		if p := w.funcs[i].parent; p != none {
			size[p] += size[i]
		}
	}

	sorted, root := make([]function, len(w.funcs)), int32(0)

	for i, f := range w.funcs {
		if w.over() {
			return
		}

		free := &root // the next free number in the function around this one
		if f.parent != none {
			free = &next[f.parent]
			f.depth = sorted[numbers[f.parent]].depth + 1
		}

		numbers[i] = *free
		next[i] = *free + 1
		f.last = *free + size[i] - 1
		*free += size[i]
		sorted[numbers[i]] = f
	}

	w.funcs = sorted

	for i := range w.marks {
		if w.over() {
			return
		}

		m := &w.marks[i]
		if m.fn != none {
			m.fn = numbers[m.fn]
		}

		if m.kind == funcDef {
			m.in = numbers[m.in]
		}
	}
}

// scopes finds for every use of a variable the innermost function around it that declares the name locally.
// The declarations and the uses are sorted by name and function; one pass with a stack of the open declaring
// functions touches each of them once. A declaration counts for what stands in front of it too.
func (w *walker) scopes() {
	var declared, uses []int32

	for i := range w.marks {
		if w.over() {
			return
		}

		switch m := &w.marks[i]; m.kind {
		case localDef:
			declared = append(declared, i32(i))
		case expansion, assignment, furtherUse, maybeLocal:
			if m.fn != none {
				uses = append(uses, i32(i))
			}
		}
	}

	byName := func(a, b int32) int {
		x, y := &w.marks[a], &w.marks[b]

		return cmp.Or(cmp.Compare(x.name, y.name), cmp.Compare(x.fn, y.fn), cmp.Compare(a, b))
	}

	if !order(&w.steps, declared, byName) || !order(&w.steps, uses, byName) {
		return
	}

	// The first declaration per name and function is the definition, a further one names its variable.
	kept := declared[:0]

	for _, i := range declared {
		if w.over() {
			return
		}

		m := &w.marks[i]
		m.in = m.fn

		if len(kept) > 0 && w.marks[kept[len(kept)-1]].name == m.name && w.marks[kept[len(kept)-1]].fn == m.fn {
			m.kind = furtherUse
		} else {
			kept = append(kept, i)
		}
	}

	var open []int32 // the functions around the current use that declare its name, the innermost last

	name := int32(none)

	for _, i := range uses {
		m := &w.marks[i]

		if m.name != name {
			name, open = m.name, open[:0]
		}

		for len(kept) > 0 {
			d := &w.marks[kept[0]]
			if w.over() || d.name > name || d.name == name && d.fn > m.fn {
				break
			}

			if d.name == name {
				open = append(w.closed(open, d.fn), d.fn)
			}

			kept = kept[1:]
		}

		if w.over() {
			return
		}

		open = w.closed(open, m.fn)
		if len(open) > 0 {
			m.in = open[len(open)-1]
		}
	}
}

// closed takes the functions off the stack that end in front of the function fn.
func (w *walker) closed(open []int32, fn int32) []int32 {
	for len(open) > 0 && !w.over() && w.funcs[open[len(open)-1]].last < fn {
		open = open[:len(open)-1]
	}

	return open
}

// choose picks the global declaration and the first assignment of every name, in the order of the file.
func (w *walker) choose() {
	w.global, w.first = slices.Repeat([]int32{none}, len(w.names)), slices.Repeat([]int32{none}, len(w.names))

	for i := range w.marks {
		if w.over() {
			return
		}

		m := &w.marks[i]

		switch {
		case m.kind == maybeLocal && m.in != none:
			m.kind = furtherUse
		case m.kind < maybeAssigned:
		case w.global[m.name] == none:
			w.global[m.name], m.kind = i32(i), globalDef
		case m.kind == maybeAssigned:
			m.kind = assignment
		default:
			m.kind = furtherUse
		}

		if m.kind == assignment && m.in == none && w.first[m.name] == none {
			w.first[m.name] = i32(i)
		}
	}
}

// symbol is an entry of the outline: a function or a global declaration.
type symbol struct {
	name  int32
	first int32 // its first line
	last  int32 // its last line
	line  int32 // of the name
	char  int32
	depth int32 // the functions around it
	fn    int32 // the number of the function, none for a variable
	// From here to the name a position means the symbol: a line, and a column that is 0 when only blanks are in front.
	from, fromChar int32
}

// behind sets from where on a position means the symbol, which is the next one of a list: from the start of its span,
// but only when no other name lies in between. So the declaring command stands for its first name.
func (s symbol) behind(list []symbol, at span) symbol {
	s.from, s.fromChar = at.start, at.startChar

	if len(list) > 0 {
		last := list[len(list)-1]
		if last.line > s.from || last.line == s.from && last.char >= s.fromChar {
			s.from, s.fromChar = s.line, s.char
		}
	}

	return s
}

// facts are what one file says. They do not change once extract has returned them.
type facts struct {
	broken bool // it does not parse
	size   int64
	cost   int // the estimate of its memory

	names  []string // sorted
	global []int32  // for every name its global declaration in symbols
	first  []int32  // for every name the mark of the first assignment to a variable that is not local
	marks  []mark   // in the order of the file
	// In the order of the file, so a function stands in front of what is in it, but not always right in front: in
	// f() { cat <<E; }; g() { :; } a function in the body of the here-document stands behind g and lies in f.
	symbols []symbol
	funcs   []int32  // for every function its symbol
	paths   []string // behind source

	// Lists of marks and symbols by a number: those of n lie from From[n] to From[n+1].
	uses, usesFrom   []int32 // the uses by name
	defs, defsFrom   []int32 // the functions by name, as symbols
	calls, callsFrom []int32 // the calls by the function around them
}

// id returns the number of a name.
func (f *facts) id(name string) (int32, bool) {
	at, ok := slices.BinarySearch(f.names, name)

	return i32(at), ok
}

func (f *facts) usesOf(name int32) []int32 { return f.uses[f.usesFrom[name]:f.usesFrom[name+1]] }
func (f *facts) defsOf(name int32) []int32 { return f.defs[f.defsFrom[name]:f.defsFrom[name+1]] }
func (f *facts) callsOf(fn int32) []int32  { return f.calls[f.callsFrom[fn]:f.callsFrom[fn+1]] }

// width is the length of a name in UTF-16 units.
func width(name string) int {
	n := 0
	for _, r := range name {
		n += utf16.RuneLen(r)
	}

	return n
}

// extract reads a file. One that does not parse is an answer too.
func extract(ctx context.Context, text []byte) (*facts, error) {
	w, err := parse(ctx, text)
	if err != nil {
		return nil, err
	}

	if w == nil {
		return &facts{broken: true, size: int64(len(text)), cost: fileCost}, nil
	}

	return w.facts()
}

// facts makes the facts of a file whose statements are all read.
func (w *walker) facts() (*facts, error) {
	if err := w.settle(); err != nil {
		return nil, err
	}

	w.place()

	return w.build()
}

// spot is an offset whose line is wanted. to is a mark, or for the span s ^(3*s) for its first and ^(3*s+1) for
// its last character, and ^(3*s+2) for its start.
type spot struct{ at, to int32 }

// place turns the offsets into lines and columns, with one pass over the text.
func (w *walker) place() {
	// The end of a function counts for all around it.
	for _, s := range slices.Backward(w.spans) {
		if w.over() {
			return
		}

		if s.parent != none {
			w.spans[s.parent].end = max(w.spans[s.parent].end, s.end)
		}
	}

	spots := make([]spot, 0, len(w.marks)+3*len(w.spans))

	for i := range w.marks {
		if w.over() {
			return
		}

		spots = append(spots, spot{at: w.marks[i].at, to: i32(i)})
	}

	for i, s := range w.spans {
		if w.over() {
			return
		}

		spots = append(spots, spot{at: s.first, to: ^i32(3 * i)}, spot{at: s.end - 1, to: ^i32(3*i + 1)}, spot{at: s.start, to: ^i32(3*i + 2)})
	}

	if !order(&w.steps, spots, func(a, b spot) int { return cmp.Compare(a.at, b.at) }) {
		return
	}

	at, line, char := 0, int32(0), int32(0)
	blank := true // so far the line holds only blanks

	for _, s := range spots {
		for at < int(s.at) && at < len(w.text) {
			if w.over() {
				return
			}

			r, size := utf8.DecodeRune(w.text[at:])
			at += size

			if r == '\n' {
				line, char, blank = line+1, 0, true
			} else {
				char += i32(utf16.RuneLen(r))
				blank = blank && (r == ' ' || r == '\t')
			}
		}

		if w.over() {
			return
		}

		switch to := ^s.to; {
		case s.to >= 0:
			w.marks[s.to].line, w.marks[s.to].char = line, char
		case to%3 == 0:
			w.spans[to/3].first = line
		case to%3 == 1:
			w.spans[to/3].end = line
		default:
			w.spans[to/3].start, w.spans[to/3].startChar = line, char
			if blank {
				w.spans[to/3].startChar = 0
			}
		}
	}
}

// build makes the lists. The names get their place in the alphabet as their number.
func (w *walker) build() (*facts, error) {
	ids := make([]int32, len(w.names))
	for i := range ids {
		if w.over() {
			break
		}

		ids[i] = i32(i)
	}

	if !order(&w.steps, ids, func(a, b int32) int { return strings.Compare(w.names[a], w.names[b]) }) {
		return nil, w.err
	}

	f := &facts{
		size: int64(len(w.text)), cost: w.cost + fileCost, paths: slices.Clone(w.paths),
		names: make([]string, len(ids)), global: slices.Repeat([]int32{none}, len(ids)), first: make([]int32, len(ids)),
		funcs: make([]int32, len(w.funcs)),
	}

	rank := make([]int32, len(ids))

	for i, id := range ids {
		if w.over() {
			return nil, w.err
		}

		rank[id], f.names[i], f.first[i] = i32(i), w.names[id], w.first[id]
	}

	var uses, defs, calls []int32

	for i := range w.marks {
		if w.over() {
			return nil, w.err
		}

		m := &w.marks[i]
		m.name = rank[m.name]

		switch m.kind {
		case funcDef:
			at := w.spans[w.funcs[m.in].span]
			m.ref = i32(len(f.symbols))
			f.funcs[m.in] = m.ref
			defs = append(defs, m.ref)
			f.symbols = append(f.symbols, symbol{name: m.name, first: at.first, last: at.end, line: m.line, char: m.char, depth: w.funcs[m.in].depth, fn: m.in}.behind(f.symbols, at))
		case globalDef:
			at, depth := w.spans[m.ref], int32(0)
			if m.fn != none {
				depth = w.funcs[m.fn].depth + 1
			}

			m.ref = i32(len(f.symbols))
			f.global[m.name] = m.ref
			f.symbols = append(f.symbols, symbol{name: m.name, first: at.first, last: at.end, line: m.line, char: m.char, depth: depth, fn: none}.behind(f.symbols, at))
		case localDef:
			m.ref = w.lastLine(m)
		default:
			m.ref = w.lastLine(m)
			uses = append(uses, i32(i))

			if m.kind == call && m.fn != none {
				calls = append(calls, i32(i))
			}
		}
	}

	f.marks, f.symbols = slices.Clone(w.marks), slices.Clone(f.symbols)
	f.uses, f.usesFrom = w.group(len(ids), uses, func(i int32) int32 { return f.marks[i].name })
	f.defs, f.defsFrom = w.group(len(ids), defs, func(i int32) int32 { return f.symbols[i].name })
	f.calls, f.callsFrom = w.group(len(w.funcs), calls, func(i int32) int32 { return f.marks[i].fn })

	if w.err != nil {
		return nil, w.err
	}

	return f, nil
}

// lastLine is the last line of a mark that becomes no symbol.
func (w *walker) lastLine(m *mark) int32 {
	if m.ref == none {
		return m.line
	}

	return w.spans[m.ref].end
}

// group sorts list by a key from 0 to n-1 and keeps the order inside of a key. The elements of the key k
// are out[from[k]:from[k+1]].
func (w *walker) group(n int, list []int32, key func(int32) int32) (out, from []int32) {
	from, out = make([]int32, n+1), make([]int32, len(list))

	for _, i := range list {
		if w.over() {
			return nil, nil
		}

		from[key(i)+1]++
	}

	for k := range n {
		if w.over() {
			return nil, nil
		}

		from[k+1] += from[k]
	}

	next := slices.Clone(from)

	for _, i := range list {
		if w.over() {
			return nil, nil
		}

		k := key(i)
		out[next[k]] = i
		next[k]++
	}

	return out, from
}

// body is a here-document and what is around it. The parser fills the redirect when it reads the lines
// behind the statement.
type body struct {
	redirect *syntax.Redirect
	fn, span int32
}

func (b body) arrived() bool { return b.redirect.Hdoc != nil || b.redirect.ClosePos.IsValid() }

// hereDocument reads << and <<-. The word behind it holds no use.
func (w *walker) hereDocument(n *syntax.Redirect, around frame) {
	w.stack = append(w.stack, around)

	if n.N != nil {
		syntax.Walk(n.N, w.visit)
	}

	syntax.Walk(n.Word, w.visit)

	w.stack = w.stack[:len(w.stack)-1]

	if b := (body{redirect: n, fn: around.fn, span: around.span}); b.arrived() {
		w.read(b)
	} else {
		w.queue = append(w.queue, b)
	}
}

// read walks a body. It belongs to the function and the declaration around the redirect, and so does the
// line of its closing word.
func (w *walker) read(b body) {
	w.reach(b.span, b.redirect.ClosePos, 1)

	if b.redirect.Hdoc == nil {
		return
	}

	w.stack = append(w.stack, frame{node: b.redirect, fn: b.fn, span: b.span})

	syntax.Walk(b.redirect.Hdoc, w.visit)

	w.stack = w.stack[:len(w.stack)-1]
}

// drain reads the bodies at the front of the queue that have arrived. At the end of the file it goes through
// the whole queue; what has no body then never gets one. A body can add to the queue.
func (w *walker) drain(end bool) {
	for len(w.queue) > 0 && !w.over() {
		b := w.queue[0]
		if !end && !b.arrived() {
			return
		}

		w.queue[0] = body{} // so that the tree can go
		w.queue = w.queue[1:]

		if b.arrived() {
			w.read(b)
		}
	}
}
