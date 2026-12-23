package lens

import (
	"context"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
)

// changedSymbol is a symbol that a diff touches. Lines are 1-based; Last equals First when the end is unknown.
type changedSymbol struct {
	Path, Name  string
	First, Last int
}

// Symbol kinds of the language server protocol that enclosing tells apart.
const (
	kindModule    = 2
	kindNamespace = 3
	kindPackage   = 4
	kindClass     = 5
	kindMethod    = 6
	kindEnum      = 10
	kindInterface = 11
	kindFunction  = 12
	kindStruct    = 23
)

func isContainer(kind int) bool {
	switch kind {
	case kindModule, kindNamespace, kindPackage, kindClass, kindEnum, kindInterface, kindStruct:
		return true
	}

	return false
}

// enclosing returns the symbol around the 0-based lines first to last. The first containing symbol
// of depth 0 wins, because the shell server lists local variables at depth 0 too. From there it
// descends through containers to a container, function or method: a changed field or constructor
// belongs to its type, and a local variable never replaces its function.
func enclosing(syms []lsp.Symbol, first, last int) (lsp.Symbol, bool) {
	at := -1

	for i, s := range syms {
		holds := s.Line <= first && last <= s.EndLine

		if at < 0 {
			if s.Depth == 0 && holds {
				at = i
			}

			continue
		}

		if s.Depth <= syms[at].Depth {
			break
		}

		named := isContainer(s.Kind) || s.Kind == kindFunction || s.Kind == kindMethod
		if holds && named && s.Depth == syms[at].Depth+1 && isContainer(syms[at].Kind) {
			at = i
		}
	}

	if at < 0 {
		return lsp.Symbol{}, false
	}

	return syms[at], true
}

// Lines that declare a name, for files without a language server.
var (
	codeDeclaration  = regexp.MustCompile(`^(\s*)(?:(?:export|default|declare|async|abstract)\s+)*(function\*?|class|interface|type|enum|const|let|var|func|def)\s+(?:\([^)]*\)\s*)?([\w$]+)`)
	shellDeclaration = regexp.MustCompile(`^(\s*)(?:function\s+([\w:-]+)|([\w:-]+)\s*\(\))`)
)

// declaration returns the name that a line declares. Indented const, let and var are locals.
func declaration(line, rel string) (string, bool) {
	switch strings.ToLower(filepath.Ext(rel)) {
	case ".sh", ".bash", ".bats":
		m := shellDeclaration.FindStringSubmatch(line)
		if m == nil {
			return "", false
		}

		return m[2] + m[3], true
	}

	m := codeDeclaration.FindStringSubmatch(line)
	if m == nil {
		return "", false
	}

	switch m[2] {
	case "const", "let", "var":
		if m[1] != "" {
			return "", false
		}
	}

	return m[3], true
}

func indentation(line string) int { return len(line) - len(strings.TrimLeft(line, " \t")) }

// declared returns the declaration around a 1-based line of a file without a language server and its
// line: the line itself, or the nearest declaration above with less indentation. The name is empty
// when there is none.
func declared(lines []string, rel string, line int) (name string, at int) {
	if line < 1 || line > len(lines) {
		return "", 0
	}

	text := lines[line-1]
	if name, ok := declaration(text, rel); ok {
		return name, line
	}

	indent := indentation(text)
	if indent == 0 || strings.TrimSpace(text) == "" {
		return "", 0
	}

	for at := line - 1; at >= 1; at-- {
		above := lines[at-1]
		if indentation(above) >= indent {
			continue
		}

		if name, ok := declaration(above, rel); ok {
			return name, at
		}
	}

	return "", 0
}

// mapper finds the symbol around the 1-based lines first to last of one file. first and last differ
// only for a removal: they are then the lines before and after it. end is the last line it knows.
type mapper struct {
	end  int
	find func(first, last int) (changedSymbol, bool)
}

// outlineMapper maps lines with the outline of a language server.
func outlineMapper(rel string, syms []lsp.Symbol) mapper {
	end := 0
	for _, s := range syms {
		end = max(end, s.EndLine+1)
	}

	return mapper{end: end, find: func(first, last int) (changedSymbol, bool) {
		s, ok := enclosing(syms, first-1, last-1)

		name := baseName(s.Name)
		if !ok || name == "" {
			return changedSymbol{}, false
		}

		return changedSymbol{Path: rel, Name: name, First: s.Line + 1, Last: s.EndLine + 1}, true
	}}
}

// declarationMapper maps lines with the declaration lines of the file. After a removal only the
// line before it is looked up, and only if it is indented.
func declarationMapper(rel string, lines []string) mapper {
	return mapper{end: len(lines), find: func(first, last int) (changedSymbol, bool) {
		if first != last && (first < 1 || first > len(lines) || indentation(lines[first-1]) == 0) {
			return changedSymbol{}, false
		}

		name, at := declared(lines, rel, first)
		if name == "" {
			return changedSymbol{}, false
		}

		return changedSymbol{Path: rel, Name: name, First: at, Last: at}, true
	}}
}

// mapRanges returns the distinct symbols that the changed ranges of one file touch, and the number of
// ranges of which no line lies in a symbol.
func mapRanges(ctx context.Context, ranges []projcfg.LineRange, m mapper) (found []changedSymbol, outside int) {
	seen := map[string]bool{}

	for _, r := range ranges {
		hit := false

		look := func(first, last int) {
			s, ok := m.find(first, last)
			if !ok {
				return
			}

			hit = true

			if !seen[s.Name] {
				seen[s.Name] = true
				found = append(found, s)
			}
		}

		if r.First > r.Last {
			look(r.Last, r.First)
		} else {
			for line := r.First; line <= min(r.Last, m.end) && ctx.Err() == nil; line++ {
				look(line, line)
			}
		}

		if !hit && ctx.Err() == nil {
			outside++
		}
	}

	return found, outside
}
