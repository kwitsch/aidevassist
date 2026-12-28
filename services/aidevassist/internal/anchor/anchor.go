// Package anchor turns what a lens says about a place (an exact position, or just a symbol name) into
// the exact position a language server needs.
//
// A symbol is found by a literal word search; candidate files are asked for their outline, and the
// outline entry with that name gives the position. If no outline matches, the best text hit is used
// and the result says so.
package anchor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/search"
)

const (
	// maxHits is how many text hits are looked at.
	maxHits = 30
	// maxOutlines is how many candidate files are asked for their outline.
	maxOutlines = 5
)

// Language is the part of a language server the anchor needs.
type Language interface {
	DocumentSymbols(ctx context.Context, path string) ([]lsp.Symbol, error)
}

// Searcher is the text search backend.
type Searcher interface {
	Search(ctx context.Context, q search.Query) (search.Result, error)
}

// Anchor is a position in a file: Line and Char are 0-based, Char in UTF-16 units.
type Anchor struct {
	Path string
	Line int
	Char int
}

// Resolver resolves anchors. Lang and Search may be nil if the lens needs only a position.
type Resolver struct {
	Lang   Language
	Search Searcher
}

var identifier = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)

// Name returns the symbol name a lens is about: its symbol, else its query if that is an identifier.
func Name(l api.Lens) string {
	if l.Symbol != "" {
		return l.Symbol
	}

	if identifier.MatchString(l.Query) {
		return l.Query
	}

	return ""
}

// OutlineFile returns the file an outline lens is about: at.path, else the first scope entry that is a
// plain file name.
func OutlineFile(l api.Lens) (string, bool) {
	if l.At != nil && l.At.Path != "" {
		return l.At.Path, true
	}

	for _, s := range l.Scope {
		if !strings.ContainsAny(s, "*?[{!") && filepath.Ext(s) != "" {
			return s, true
		}
	}

	return "", false
}

// Resolve returns the anchor of a lens and notes about how it was found. It returns an error if the
// lens names no place or the place does not exist.
func (r *Resolver) Resolve(ctx context.Context, root string, l api.Lens) (Anchor, []string, error) {
	name := Name(l)

	if l.At != nil {
		a, err := fromPosition(root, l.At, name)

		return a, nil, err
	}

	if name == "" {
		return Anchor{}, nil, errors.New("the lens needs a symbol or a position (at)")
	}

	return r.fromSymbol(ctx, root, l, name)
}

func fromPosition(root string, at *api.Pos, name string) (Anchor, error) {
	path := filepath.Join(root, at.Path)

	text, err := readRegular(path)
	if err != nil {
		return Anchor{}, fmt.Errorf("at.path %s cannot be read", at.Path)
	}

	lines := strings.Split(string(text), "\n")
	if at.Line < 1 || at.Line > len(lines) {
		return Anchor{}, fmt.Errorf("at.line %d is outside %s (%d lines)", at.Line, at.Path, len(lines))
	}

	line := strings.TrimRight(lines[at.Line-1], "\r")

	var byteCol int

	switch {
	case at.Character > 0:
		byteCol = min(at.Character-1, len(line))
	case name != "" && wordIndex(at.Path, line, name) >= 0:
		byteCol = wordIndex(at.Path, line, name)
	default:
		byteCol = len(line) - len(strings.TrimLeft(line, " \t"))
	}

	return Anchor{Path: path, Line: at.Line - 1, Char: lsp.UTF16Col(line, byteCol)}, nil
}

// wordIndex returns the byte offset of name as a whole word in a line of the file rel, or -1. In a shell file
// the dollar in front of a name is no part of it, in the line as in name.
func wordIndex(rel, line, name string) int {
	shell := isShell(rel)
	inWord := func(b byte) bool { return isWordByte(b) || b == '$' && !shell }

	if shell && len(name) > 1 {
		name = strings.TrimPrefix(name, "$")
	}

	for from := 0; ; {
		i := strings.Index(line[from:], name)
		if i < 0 {
			return -1
		}

		i += from
		end := i + len(name)

		if (i == 0 || !inWord(line[i-1])) && (end == len(line) || !inWord(line[end])) {
			return i
		}

		from = i + 1
	}
}

func isWordByte(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= 0x80
}

type candidate struct {
	name string // the wanted one, as a file of this type writes it
	rel  string
	line int // 1-based
	text string
	decl bool
}

func (r *Resolver) fromSymbol(ctx context.Context, root string, l api.Lens, name string) (Anchor, []string, error) {
	if r.Search == nil {
		return Anchor{}, nil, fmt.Errorf("no text search available to find %s", name)
	}

	cands, err := r.candidates(ctx, root, l, name)
	if err != nil {
		return Anchor{}, nil, err
	}

	if len(cands) == 0 {
		return Anchor{}, nil, fmt.Errorf("symbol %s was not found", name)
	}

	// Declaration-like lines first, order otherwise kept (the search sorts by path).
	ordered := make([]candidate, 0, len(cands))

	for _, want := range []bool{true, false} {
		for _, c := range cands {
			if c.decl == want {
				ordered = append(ordered, c)
			}
		}
	}

	var (
		found []Anchor
		where []string
		seen  = map[string]bool{}
		asked = 0
		note  []string
	)

	if r.Lang != nil {
		for _, c := range ordered {
			// Declaration-like candidates are enough once one matched: later files only add noise.
			if len(found) > 0 && !c.decl {
				break
			}

			if seen[c.rel] || asked >= maxOutlines {
				continue
			}

			seen[c.rel] = true

			// No language server reads this file; its text hit still counts below.
			if _, ok := lsp.LanguageOf(c.rel); !ok {
				continue
			}

			asked++

			path := filepath.Join(root, c.rel)

			syms, err := r.Lang.DocumentSymbols(ctx, path)
			if err != nil {
				if ctx.Err() != nil {
					return Anchor{}, nil, ctx.Err()
				}

				note = append(note, fmt.Sprintf("outline of %s failed", c.rel))

				continue
			}

			if s, ok := shallowest(syms, c.name); ok {
				found = append(found, Anchor{Path: path, Line: s.SelLine, Char: s.SelChar})
				where = append(where, fmt.Sprintf("%s:%d", c.rel, s.SelLine+1))
			}
		}
	}

	if len(found) > 0 {
		var gaps []string
		if len(found) > 1 {
			gaps = append(gaps, fmt.Sprintf("ambiguous: %d declarations of %s, using %s", len(found), name, where[0]))
		}

		return found[0], gaps, nil
	}

	// The first hit in a file a language server reads; the first of all when there is none.
	c := ordered[max(slices.IndexFunc(ordered, func(c candidate) bool {
		_, ok := lsp.LanguageOf(c.rel)

		return ok
	}), 0)]
	path := filepath.Join(root, c.rel)

	return Anchor{Path: path, Line: c.line - 1, Char: lsp.UTF16Col(c.text, wordIndex(c.rel, c.text, c.name))}, append(note, "anchor from text search: no outline entry named "+name), nil
}

// candidates returns the hits of a text search for name. No declaration of a shell file has the dollar of $NAME, so
// the shell files are searched for the name without it.
func (r *Resolver) candidates(ctx context.Context, root string, l api.Lens, name string) ([]candidate, error) {
	type part struct {
		name string
		skip func(rel string) bool
	}

	parts := []part{{name: name}}

	if bare := strings.TrimPrefix(name, "$"); bare != name && bare != "" {
		parts = []part{{name, isShell}, {bare, func(rel string) bool { return !isShell(rel) }}}
	}

	src := source{root: root}

	var cands []candidate

	for _, p := range parts {
		res, err := r.Search.Search(ctx, search.Query{Root: root, Pattern: p.name, Word: true, Globs: l.Scope, Limit: maxHits, Skip: p.skip})
		if err != nil {
			return nil, err
		}

		decl := declaration(p.name)

		for _, h := range res.Hits {
			if err := ctx.Err(); err != nil {
				return nil, err
			}

			text := src.line(h.Path, h.Line)

			// The search ignores case for a lower-case name: a line with another spelling only is no hit.
			if wordIndex(h.Path, text, p.name) < 0 {
				continue
			}

			cands = append(cands, candidate{name: p.name, rel: h.Path, line: h.Line, text: text, decl: decl.MatchString(text)})
		}
	}

	return cands, nil
}

func isShell(rel string) bool {
	lang, _ := lsp.LanguageOf(rel)

	return lang == lsp.Shell
}

func shallowest(syms []lsp.Symbol, name string) (lsp.Symbol, bool) {
	best, ok := lsp.Symbol{}, false

	for _, s := range syms {
		if named(s.Name, name) && (!ok || s.Depth < best.Depth) {
			best, ok = s, true
		}
	}

	return best, ok
}

// named reports whether an outline entry declares name. gopls writes a method with its receiver,
// "(*Client).Run" or "Client.Run".
func named(entry, name string) bool {
	return entry == name || strings.HasSuffix(entry, "."+name)
}

func declaration(name string) *regexp.Regexp {
	n := regexp.QuoteMeta(name)

	// A keyword declaration, a method (name, parameters, body brace) or a property assigned a function.
	return regexp.MustCompile(`\b(function\*?|class|interface|type|enum|namespace|const|let|var|def|func)\s+(\([^)]*\)\s*)?` + n + `\b` +
		`|^\s*((export|default|public|private|protected|static|async|get|set|readonly)\s+)*` + n + `\s*(<[^>]*>)?\(.*\)\s*(:[^=;]*)?\{` +
		`|^\s*` + n + `\s*[:=]\s*(async\s*)?(\(|function\b|\w+\s*=>)`)
}

// readRegular reads a regular file. Opening a named pipe would wait for a writer forever, so the
// open does not block and anything that is no regular file is refused.
func readRegular(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	if info, err := f.Stat(); err != nil {
		return nil, err
	} else if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}

	return io.ReadAll(f)
}

// source hands out lines of the files below root. It reads each file once: a symbol often has
// several hits in one file.
type source struct {
	root  string
	files map[string][]string
}

// line returns line number n (1-based) of a file below the root, or "".
func (s *source) line(rel string, n int) string {
	lines, read := s.files[rel]
	if !read {
		if text, err := readRegular(filepath.Join(s.root, rel)); err == nil {
			lines = strings.Split(string(text), "\n")
		}

		if s.files == nil {
			s.files = map[string][]string{}
		}

		s.files[rel] = lines
	}

	if n < 1 || n > len(lines) {
		return ""
	}

	return strings.TrimRight(lines[n-1], "\r")
}
