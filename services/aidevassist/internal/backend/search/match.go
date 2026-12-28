package search

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The only characters outside ASCII that equal an ASCII letter when case is ignored: k and s.
var kelvin, longS = []byte("\u212a"), []byte("\u017f")

// matcher finds the lines of a text that hold a literal. It does not change after newMatcher, so
// several goroutines can use it.
type matcher struct {
	pattern []byte
	word    bool
	// folded holds the characters of the pattern when case is ignored, each as canon returns it. Nil
	// means that the bytes of the pattern are compared.
	folded []rune
	ascii  bool // the pattern is ASCII only
	wide   bool // the pattern has a letter that a character outside ASCII equals
	// marks are the first character outside ASCII of folded and all that equal it. A text without any of
	// them has no hit; comparing one by one is slow.
	marks [][]byte
}

// pace looks at the context of a search every 1,024 steps, so that a loop over the characters of a file
// ends with it and is not slower for it.
type pace struct {
	ctx   context.Context
	steps int
}

// over counts steps and reports whether the context is over, which it finds out a little later.
func (p *pace) over(steps int) bool {
	if p.steps += steps; p.steps < 1024 {
		return false
	}

	p.steps = 0

	return p.ctx.Err() != nil
}

// newMatcher prepares a pattern. Case counts when the pattern has an upper-case character.
func newMatcher(pattern string, word bool) (*matcher, error) {
	switch {
	case pattern == "":
		return nil, errors.New("empty pattern")
	case strings.Contains(pattern, "\n"):
		return nil, errors.New("the pattern holds a line break")
	case strings.Contains(pattern, "\x00"):
		return nil, errors.New("the pattern holds a NUL byte")
	}

	m := &matcher{pattern: []byte(pattern), word: word}

	if strings.ContainsFunc(pattern, isUpper) || !strings.ContainsFunc(pattern, hasOtherCase) {
		return m, nil
	}

	m.ascii = true

	for _, r := range pattern {
		m.folded = append(m.folded, canon(r))
		m.ascii = m.ascii && r < utf8.RuneSelf
		m.wide = m.wide || r == 'k' || r == 's'

		if r >= utf8.RuneSelf && m.marks == nil {
			m.marks = sameLetter(r)
		}
	}

	return m, nil
}

// lines returns the numbers of the first lines, at most limit, that hold the pattern. A line counts once.
// A text with a NUL byte is binary and has no line. data is changed when case is ignored: its ASCII
// letters are lowered in place, which moves nothing. When the context is over it returns nothing, and the
// caller looks at the context.
func (m *matcher) lines(ctx context.Context, data []byte, limit int) []int {
	if bytes.IndexByte(data, 0) >= 0 {
		return nil
	}

	index := m.exact

	if m.folded != nil {
		switch {
		case m.ascii && (!m.wide || !bytes.Contains(data, kelvin) && !bytes.Contains(data, longS)):
			lowerASCII(data)
		case m.ascii || containsAny(data, m.marks):
			index = m.similar
		default:
			return nil
		}
	}

	var found []int

	line, counted := 1, 0 // line is the number of the line at the offset counted
	p := &pace{ctx: ctx}

	for from := 0; len(found) < limit; {
		if p.over(1 + len(m.pattern)/16) { // bytes.Index looks at the whole pattern
			return nil
		}

		start, end := index(p, data, from)
		if start < 0 {
			break
		}

		if m.word && !standsAlone(data, start, end) {
			_, size := utf8.DecodeRune(data[start:])
			from = start + size

			continue
		}

		line += bytes.Count(data[counted:start], []byte{'\n'})
		counted = start
		found = append(found, line)

		next := bytes.IndexByte(data[end:], '\n')
		if next < 0 {
			break
		}

		from = end + next + 1
	}

	// similar may have given up.
	if ctx.Err() != nil {
		return nil
	}

	return found
}

// exact returns the first place of the bytes of the pattern from from on, -1 for none.
func (m *matcher) exact(_ *pace, data []byte, from int) (start, end int) {
	i := bytes.Index(data[from:], m.pattern)
	if i < 0 {
		return -1, -1
	}

	return from + i, from + i + len(m.pattern)
}

// similar is exact with the characters compared one by one and without case. A hit can have another
// length than the pattern. It gives up when the context is over.
func (m *matcher) similar(p *pace, data []byte, from int) (start, end int) {
	for start = from; start < len(data) && !p.over(len(m.folded)); {
		if end := m.similarAt(data, start); end >= 0 {
			return start, end
		}

		_, size := utf8.DecodeRune(data[start:])
		start += size
	}

	return -1, -1
}

// similarAt returns the end of the pattern when it stands at start, -1 otherwise. An invalid byte equals
// no character.
func (m *matcher) similarAt(data []byte, start int) int {
	at := start

	for _, want := range m.folded {
		r, size := utf8.DecodeRune(data[at:])
		if r == utf8.RuneError && size <= 1 || canon(r) != want {
			return -1
		}

		at += size
	}

	return at
}

// sameLetter returns r and every character that equals it when case is ignored.
func sameLetter(r rune) [][]byte {
	all := [][]byte{[]byte(string(r))}
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		all = append(all, []byte(string(f)))
	}

	return all
}

func containsAny(data []byte, parts [][]byte) bool {
	return slices.ContainsFunc(parts, func(part []byte) bool { return bytes.Contains(data, part) })
}

func lowerASCII(data []byte) {
	for i, c := range data {
		if 'A' <= c && c <= 'Z' {
			data[i] = c + 'a' - 'A'
		}
	}
}

// canon returns the smallest of the characters that equal r when case is ignored.
func canon(r rune) rune {
	low := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		low = min(low, f)
	}

	return low
}

func hasOtherCase(r rune) bool { return unicode.SimpleFold(r) != r }

func isUpper(r rune) bool { return unicode.In(r, unicode.Lu, unicode.Other_Uppercase) }

// standsAlone reports whether no word character and no invalid byte touches the hit from start to end.
func standsAlone(data []byte, start, end int) bool {
	return !joins(utf8.DecodeLastRune(data[:start])) && !joins(utf8.DecodeRune(data[end:]))
}

// joins says whether a decoded character next to a hit makes it a part of a word. An invalid byte does,
// the end of the text (size 0) does not.
func joins(r rune, size int) bool {
	if r == utf8.RuneError && size <= 1 {
		return size == 1
	}

	return isWord(r)
}

func isWord(r rune) bool {
	if r < utf8.RuneSelf {
		return r == '_' || '0' <= r && r <= '9' || 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z'
	}

	return unicode.In(r, unicode.L, unicode.M, unicode.Nl, unicode.Nd, unicode.Pc, unicode.Other_Alphabetic, unicode.Join_Control)
}
