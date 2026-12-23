package lens

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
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

// maxScanned is the size of the largest file that is read for its declaration lines, as for rg.
const maxScanned = 2 << 20

// plural counts things: one is the noun, with its verb where needed, for a count of one.
func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}

	return fmt.Sprintf("%d %s", n, many)
}

// leftOut counts the parts of a diff that yield no traced symbol, for the gaps.
type leftOut struct {
	// more are symbols and files the files behind the symbol limit.
	more, files int
	// unread are the files the time did not suffice for, ended says why.
	unread int
	ended  error
	// plain are files without symbols, example is the first of them.
	plain   int
	example string
	deleted int
	outside int
	// cause is the first reason why declaration lines replaced a language server.
	cause error
}

func (o *leftOut) addPlain(rel string) {
	if o.plain == 0 {
		o.example = rel
	}

	o.plain++
}

func (o *leftOut) cut() bool { return o.more+o.files+o.unread > 0 }

// gaps names what was left out. A deadline of the language server is half of the lens timeout.
func (o *leftOut) gaps(p Params) []string {
	var out []string

	add := func(gap string) { out = append(out, clip(gap)) }

	if o.cause != nil {
		why := shortCause(o.cause, p.Timeout)
		if errors.Is(o.cause, context.DeadlineExceeded) {
			why = fmt.Sprintf("no answer within %d ms", (p.Timeout / 2).Milliseconds())
		}

		add("language server unavailable: " + why + "; symbols taken from declaration lines")
	}

	if o.more+o.files > 0 {
		var rest string

		switch {
		case o.files == 0:
			rest = plural(o.more, "more was left out", "more were left out")
		case o.more == 0:
			rest = plural(o.files, "file was left out", "files were left out")
		default:
			rest = fmt.Sprintf("%d more and %s were left out", o.more, plural(o.files, "file", "files"))
		}

		add("only the first " + plural(p.EvidenceLimit, "changed symbol was traced", "changed symbols were traced") + "; " + rest)
	}

	if o.unread > 0 {
		add(plural(o.unread, "changed file was not read: ", "changed files were not read: ") + reason(o.ended, p.Timeout))
	}

	if o.plain > 0 {
		add(plural(o.plain, "changed file", "changed files") + " without symbols to trace, such as " + o.example)
	}

	if o.deleted > 0 {
		add(plural(o.deleted, "deleted file: what used it is not traced", "deleted files: what used them is not traced"))
	}

	if o.outside > 0 {
		add(plural(o.outside, "changed place outside any symbol", "changed places outside any symbol"))
	}

	return out
}

// hasDeclarations reports whether a file type has symbols that a language server or the declaration
// scan can name.
func hasDeclarations(rel string) bool {
	switch filepath.Ext(rel) {
	case ".py", ".pyi", ".bats":
		return true
	}

	_, ok := lsp.LanguageOf(rel)

	return ok
}

// changedSymbols returns the symbols that a diff touches, at most p.EvidenceLimit, files in the given
// order with tests last: nothing calls a test function. partial is true when declaration lines
// replaced a language server or the time was up. The gaps go to res, and res.Truncated says that
// symbols or files were left out.
func (e *Env) changedSymbols(ctx context.Context, p Params, files []projcfg.ChangedFile, res *api.LensResult, st *Stats) (syms []changedSymbol, partial bool) {
	langs := &languages{prov: e.LSP, root: p.Root}

	defer func() {
		st.LSP, st.Cold = st.LSP || langs.used(), st.Cold || langs.cold
		langs.close()

		if langs.used() {
			res.Backends = append(res.Backends, backendLSP)
		}
	}()

	// Half of the time stays for the graph.
	srvCtx, cancel := context.WithTimeout(ctx, p.Timeout/2)
	defer cancel()

	files = slices.Clone(files)
	sort.SliceStable(files, func(i, j int) bool { return !isTest(files[i].Path) && isTest(files[j].Path) })

	var left leftOut

	for _, f := range files {
		switch {
		case f.Deleted:
			left.deleted++

			continue
		case !hasDeclarations(f.Path) || !regularFile(p.Root, f.Path):
			left.addPlain(f.Path)

			continue
		case len(syms) >= p.EvidenceLimit:
			left.files++

			continue
		}

		m, cause, err := e.mapperOf(srvCtx, p, langs, f.Path)

		if ctx.Err() != nil {
			left.unread, left.ended = left.unread+1, ctx.Err()

			continue
		}

		if err != nil {
			left.addPlain(f.Path)

			continue
		}

		if cause != nil {
			partial = true

			if left.cause == nil {
				left.cause = cause
			}
		}

		found, outside := mapRanges(ctx, f.Lines, m)
		room := min(len(found), p.EvidenceLimit-len(syms))
		syms = append(syms, found[:room]...)
		left.more += len(found) - room
		left.outside += outside
	}

	res.Gaps = append(res.Gaps, left.gaps(p)...)
	res.Truncated = left.cut()

	return syms, partial || left.unread > 0
}

// mapperOf prepares the lookup of lines in a file: with the outline of its language server, else
// with its declaration lines, and then cause says why. err means the file cannot be read.
func (e *Env) mapperOf(ctx context.Context, p Params, langs *languages, rel string) (m mapper, cause, err error) {
	path := filepath.Join(p.Root, rel)
	cause = noServer(rel)

	if e.LSP != nil {
		var syms []lsp.Symbol

		if cause = ctx.Err(); cause == nil {
			syms, cause = langs.DocumentSymbols(ctx, path)
		}

		if cause == nil {
			return outlineMapper(rel, syms), nil, nil
		}
	}

	lines, err := readLines(path)
	if err != nil {
		return mapper{}, cause, err
	}

	return declarationMapper(rel, lines), cause, nil
}

func readLines(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxScanned+1))
	if err != nil {
		return nil, err
	}

	if len(data) > maxScanned {
		return nil, errors.New("the file is too large to scan")
	}

	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n"), nil
}
