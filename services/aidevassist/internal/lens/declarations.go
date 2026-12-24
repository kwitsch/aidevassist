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

// declarationLine is what a line declares.
type declarationLine struct {
	name, receiver string
	// class is true for a declaration whose members are named after it.
	class bool
}

// shellFile reports whether a file is a shell script or a bats test, by its extension.
func shellFile(rel string) bool {
	switch strings.ToLower(filepath.Ext(rel)) {
	case ".sh", ".bash", ".bats":
		return true
	}

	return false
}

// patternsOf returns the declaration patterns of a file type.
func patternsOf(rel string) []*regexp.Regexp {
	if shellFile(rel) {
		return []*regexp.Regexp{shellDeclaration}
	}

	switch strings.ToLower(filepath.Ext(rel)) {
	case ".py", ".pyi":
		return []*regexp.Regexp{pythonDeclaration}
	case ".go":
		return []*regexp.Regexp{goFunction, goValue, goType}
	}

	return []*regexp.Regexp{scriptDeclaration}
}

// declaration returns what a line declares. Indented const, let and var are locals.
func declaration(line string, patterns []*regexp.Regexp) (declarationLine, bool) {
	for _, pattern := range patterns {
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

func indentation(line string) int { return len(line) - len(strings.TrimLeft(line, " \t")) }

func blank(line string) bool { return strings.TrimSpace(line) == "" }

// openDeclaration is a declaration that has not ended yet.
type openDeclaration struct{ indent, line int }

// declarations holds the declaration around every line of a file. Lines are 1-based, 0 is none.
type declarations struct {
	lines []string
	// enclosing is the line that declares what a line lies in, parent the one around a declaration.
	enclosing, parent []int
	found             map[int]declarationLine
}

// newDeclarations reads the file once, with a stack of the open declarations by indentation. It is a
// heuristic that rather finds no declaration than a wrong one: text at the left margin, such as a
// label or the content of a multi-line string, ends a declaration too early.
func newDeclarations(lines []string, rel string) declarations {
	d := declarations{lines: lines, enclosing: make([]int, len(lines)+1), parent: make([]int, len(lines)+1), found: map[int]declarationLine{}}
	patterns := patternsOf(rel)

	var open []openDeclaration

	// around returns the open declarations with less than the indentation.
	around := func(indent int) []openDeclaration {
		n, _ := slices.BinarySearchFunc(open, indent, func(o openDeclaration, want int) int { return o.indent - want })

		return open[:n]
	}
	innermost := func(outer []openDeclaration) int {
		if len(outer) == 0 {
			return 0
		}

		return outer[len(outer)-1].line
	}

	for i, text := range lines {
		line, indent, code := i+1, indentation(text), strings.TrimSpace(text)

		found, declares := declaration(text, patterns)

		switch {
		case code == "":
		case declares:
			open = around(indent)
			d.found[line], d.enclosing[line], d.parent[line] = found, line, innermost(open)
			open = append(open, openDeclaration{indent, line})
		case strings.HasPrefix(code, "#"):
			d.enclosing[line] = innermost(around(indent))
		case code == "{", strings.HasPrefix(code, ")"), strings.HasPrefix(code, "]"):
			// The end of a multi-line signature or the brace below it belongs to the declaration.
			d.enclosing[line] = innermost(around(indent + 1))
		default:
			open = around(indent)
			d.enclosing[line] = innermost(open)
		}
	}

	return d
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
// next is the first non-blank line after the removal, or 0.
func (d declarations) removal(before, next int) int {
	if before < 1 || before > len(d.lines) {
		return 0
	}

	above := d.lines[before-1]
	_, opens := d.found[before]

	if next > 0 {
		below := d.lines[next-1]
		_, declares := d.found[next]
		closes := strings.HasPrefix(strings.TrimSpace(below), "}")

		switch {
		case opens && (closes || indentation(below) > indentation(above)):
			return before
		case indentation(below) > 0 && !declares && !closes:
			return next
		}
	}

	if indentation(above) == 0 || blank(above) {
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
