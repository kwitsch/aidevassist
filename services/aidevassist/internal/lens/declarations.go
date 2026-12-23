package lens

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Lines that declare a name, per language, for files without a language server. Each pattern also
// requires what may follow a declared name, so that prose is not taken for a declaration.
var (
	pythonDeclaration = regexp.MustCompile(`^\s*(?:async\s+)?(?P<kind>def|class)\s+(?P<name>[\p{L}\p{N}_]+)\s*[(:\[]`)
	goFunction        = regexp.MustCompile(`^\s*func\s+(?:\(\s*(?:[\p{L}\p{N}_]+\s+)?\*?(?P<receiver>[\p{L}\p{N}_]+)[^)]*\)\s*)?(?P<name>[\p{L}\p{N}_]+)\s*[(\[]`)
	goValue           = regexp.MustCompile(`^(?:type|const|var)\s+(?P<name>[\p{L}\p{N}_]+)(?:\[|\s*[=,]|\s+(?:struct|interface|func|map|chan)\b|\s+(?:\*|<-|\[[^\]]*\])*(?:(?:struct|interface|func|map|chan)\b|[\p{L}\p{N}_.]+(?:\[.*\])?\s*(?:$|=|//|\{)))`)
	goType            = regexp.MustCompile(`^\s+type\s+(?P<name>[\p{L}\p{N}_]+)(?:\[|\s*=|\s+(?:struct|interface|func|map|chan)\b)`)
	scriptDeclaration = regexp.MustCompile(`^(?P<indent>\s*)(?:(?:export|default|declare|async|abstract)\s+)*` +
		`(?P<kind>function\s*\*|function\s|const\s+enum\s|class\s|interface\s|type\s|enum\s|const\s|let\s|var\s)\s*` +
		`(?P<name>[\p{L}\p{N}_$]+)\s*(?:[({=:<;!]|extends\b|implements\b)`)
	shellDeclaration = regexp.MustCompile(`^\s*(?:function\s+(?P<name>[\w:-]+)|(?P<name>[\w:-]+)\s*\(\))`)
)

var (
	// closingBrace is a line that only closes a block, label a Go or TypeScript label at column 0.
	closingBrace = regexp.MustCompile(`^\s*\}[)\];,]*\s*$`)
	label        = regexp.MustCompile(`^\w+:\s*$`)
)

// declarationLine is what a line declares.
type declarationLine struct {
	name, receiver string
	// class is true for a declaration whose members are named after it.
	class bool
}

// syntax is how the declaration scan reads one language.
type syntax struct {
	patterns []*regexp.Regexp
	comments []string
	lexis    lexis
	// braces is true where a closing brace ends a declaration.
	braces, labels bool
}

func syntaxOf(rel string) syntax {
	switch strings.ToLower(filepath.Ext(rel)) {
	case ".sh", ".bash", ".bats":
		return syntax{patterns: []*regexp.Regexp{shellDeclaration}, comments: []string{"#"}, lexis: shellLexis, braces: true}
	case ".py", ".pyi":
		return syntax{patterns: []*regexp.Regexp{pythonDeclaration}, comments: []string{"#"}, lexis: pythonLexis}
	case ".go":
		return syntax{
			patterns: []*regexp.Regexp{goFunction, goValue, goType}, comments: []string{"//", "/*", "*"},
			lexis: goLexis, braces: true, labels: true,
		}
	}

	return syntax{
		patterns: []*regexp.Regexp{scriptDeclaration}, comments: []string{"//", "/*", "*"},
		lexis: scriptLexis, braces: true, labels: true,
	}
}

// declaration returns what a line declares. Indented const, let and var are locals.
func (s syntax) declaration(line string) (declarationLine, bool) {
	for _, pattern := range s.patterns {
		m := pattern.FindStringSubmatch(line)
		if m == nil {
			continue
		}

		var (
			d            declarationLine
			kind, indent string
		)

		for i, group := range pattern.SubexpNames() {
			switch group {
			case "name":
				d.name += m[i]
			case "receiver":
				d.receiver = m[i]
			case "kind":
				kind = strings.TrimSpace(m[i])
			case "indent":
				indent = m[i]
			}
		}

		if indent != "" && (kind == "const" || kind == "let" || kind == "var") {
			return declarationLine{}, false
		}

		d.class = kind == "class" || kind == "interface"

		return d, true
	}

	return declarationLine{}, false
}

// endsNothing reports whether a line leaves the open declarations as they are: a comment, a closing
// bracket, the end of a multi-line signature or an opening brace on its own line.
func (s syntax) endsNothing(line string) bool {
	text := strings.TrimSpace(line)
	if text == "{" || strings.HasPrefix(text, ")") || strings.HasPrefix(text, "]") || strings.HasPrefix(text, "}") {
		return true
	}

	return slices.ContainsFunc(s.comments, func(c string) bool { return strings.HasPrefix(text, c) })
}

func indentation(line string) int { return len(line) - len(strings.TrimLeft(line, " \t")) }

func blank(line string) bool { return strings.TrimSpace(line) == "" }

// openDeclaration is a declaration that has not ended yet; depth counts the brackets around it.
type openDeclaration struct{ indent, line, depth int }

// declarations holds the declaration around every line of a file. Lines are 1-based, 0 is none.
type declarations struct {
	lines  []string
	syntax syntax
	// enclosing is the line that declares what a line lies in, parent the one around a declaration.
	enclosing, parent []int
	found             map[int]declarationLine
	// continued marks the lines of a declaration that the indentation says nothing about.
	continued map[int]bool
}

// openDeclarations is the stack of the open declarations, ordered by indentation.
type openDeclarations []openDeclaration

// around returns how many of the open declarations have less than the indentation.
func (o openDeclarations) around(indent int) int {
	n, _ := slices.BinarySearchFunc(o, indent, func(d openDeclaration, want int) int { return d.indent - want })

	return n
}

// innermost returns the line of the nearest open declaration, or 0.
func (o openDeclarations) innermost() int {
	if len(o) == 0 {
		return 0
	}

	return o[len(o)-1].line
}

// holding returns the line of the nearest open declaration with a bracket open at the depth, or 0.
func (o openDeclarations) holding(depth int) int {
	for i := len(o) - 1; i >= 0; i-- {
		if o[i].depth < depth {
			return o[i].line
		}
	}

	return 0
}

// newDeclarations reads the file once, with a stack of the open declarations by indentation. A
// non-blank line ends those it is not indented inside of, and a closing brace the one it closes.
// Lines of strings, block comments and labels end nothing.
func newDeclarations(lines []string, rel string) declarations {
	d := declarations{
		lines: lines, syntax: syntaxOf(rel), found: map[int]declarationLine{}, continued: map[int]bool{},
		enclosing: make([]int, len(lines)+1), parent: make([]int, len(lines)+1),
	}
	states := lineStates(lines, d.syntax.lexis)

	var open openDeclarations

	for i, text := range lines {
		line := i + 1

		switch {
		case blank(text):
		case states[i].start == inString || d.syntax.labels && label.MatchString(text):
			d.enclosing[line] = open.innermost()
			d.continued[line] = d.enclosing[line] > 0
		case states[i].start == inBlockComment:
			d.enclosing[line] = open.holding(states[i].depth)
		default:
			open = d.read(open, line, states[i].depth)
		}
	}

	return d
}

// read takes a line of code and returns the declarations open after it.
func (d declarations) read(open openDeclarations, line, depth int) openDeclarations {
	text := d.lines[line-1]
	indent := indentation(text)
	found, declares := d.syntax.declaration(text)
	n := open.around(indent)

	if declares || !d.syntax.endsNothing(text) {
		open = open[:n]
	}

	switch {
	case declares:
		if n > 0 {
			d.parent[line] = open[n-1].line
		}

		d.found[line] = found
		d.enclosing[line] = line

		return append(open, openDeclaration{indent, line, depth})
	case indent > 0 && n > 0:
		d.enclosing[line] = open[n-1].line
	}

	if d.syntax.braces && closingBrace.MatchString(text) {
		return open[:n]
	}

	return open
}

// around returns the name of the declaration around a line and its line: the line itself, or the
// nearest one it is indented inside of. The name is empty when there is none.
func (d declarations) around(line int) (name string, at int) {
	if line < 1 || line > len(d.lines) {
		return "", 0
	}

	at = d.enclosing[line]

	return d.found[at].name, at
}

// container names the receiver of the declaration at a line, or the class around it.
func (d declarations) container(at int) string {
	if r := d.found[at].receiver; r != "" {
		return r
	}

	if p := d.found[d.parent[at]]; p.class {
		return p.name
	}

	return ""
}

// removal returns the line that stands for a removal between the lines before and after it, or 0.
// next is the first non-blank line from after on, or 0.
func (d declarations) removal(before, next int) int {
	if before < 1 || before > len(d.lines) {
		return 0
	}

	above := d.lines[before-1]
	_, opens := d.found[before]

	if next > 0 {
		below := d.lines[next-1]
		indent := indentation(below)
		_, declares := d.found[next]

		switch {
		case opens && indent > indentation(above):
			return before
		case indent > 0 && !declares && !d.syntax.endsNothing(below):
			return next
		case opens && !declares && indent == indentation(above) && d.syntax.endsNothing(below):
			return before
		}
	}

	if blank(above) || indentation(above) == 0 && !d.continued[before] {
		return 0
	}

	return before
}

// declarationMapper maps lines with the declaration lines of the file.
func declarationMapper(rel string, lines []string) mapper {
	d := newDeclarations(lines, rel)

	// next[i] is the first non-blank line from line i on.
	next := make([]int, len(lines)+2)
	for i := len(lines); i >= 1; i-- {
		next[i] = next[i+1]
		if !blank(lines[i-1]) {
			next[i] = i
		}
	}

	return mapper{end: len(lines), find: func(first, last int) (changedSymbol, bool) {
		if first != last {
			first = d.removal(first, next[min(max(last, 1), len(lines)+1)])
		}

		name, at := d.around(first)
		if name == "" {
			return changedSymbol{}, false
		}

		return changedSymbol{Path: rel, Name: name, First: at, Last: at, Container: d.container(at)}, true
	}}
}
