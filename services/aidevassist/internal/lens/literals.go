package lens

import (
	"regexp"
	"strings"
)

// A light scan of the strings, comments and brackets of a file, so that the declaration scan does not
// read text inside them as code.

// lineStart says in what a line starts; the zero value is code.
type lineStart int

const (
	// inBlockComment is a line that starts a block comment or lies in one.
	inBlockComment lineStart = iota + 1
	// inString is a line that goes on with a multi-line string or a heredoc.
	inString
)

type lineState struct {
	start lineStart
	// depth counts the brackets open at the start of the line.
	depth int
}

// lexis is what the scan has to know about a language.
type lexis struct {
	// multiline are the delimiters of strings that go over several lines.
	multiline []string
	// slash is true for "//" and "/* */" comments, hash for "#" comments.
	slash, hash, regex, heredoc bool
}

var (
	pythonLexis = lexis{multiline: []string{`"""`, `'''`}, hash: true}
	goLexis     = lexis{multiline: []string{"`"}, slash: true}
	scriptLexis = lexis{multiline: []string{"`"}, slash: true, regex: true}
	shellLexis  = lexis{hash: true, heredoc: true}
)

var heredocStart = regexp.MustCompile(`^<<-?\s*(?:\\|['"])?([A-Za-z_]\w*)`)

type scanner struct {
	lexis lexis
	depth int
	// until closes the open string, comment is true in a block comment.
	until   string
	comment bool
	// heredocs are the end words still to come.
	heredocs []string
}

// lineStates reads the lines once. A file that ends inside a string, a comment or a heredoc was
// probably misread, so then every line counts as code.
func lineStates(lines []string, l lexis) []lineState {
	states := make([]lineState, len(lines))
	s := scanner{lexis: l}

	for i, text := range lines {
		states[i].depth = s.depth

		switch {
		case s.until != "" || len(s.heredocs) > 0:
			states[i].start = inString
		case s.comment || l.slash && strings.HasPrefix(strings.TrimSpace(text), "/*"):
			states[i].start = inBlockComment
		}

		s.line(text)
	}

	if s.until != "" || s.comment || len(s.heredocs) > 0 {
		return make([]lineState, len(lines))
	}

	return states
}

func (s *scanner) line(text string) {
	if len(s.heredocs) > 0 {
		if strings.TrimSpace(text) == s.heredocs[0] {
			s.heredocs = s.heredocs[1:]
		}

		return
	}

	for i := 0; i < len(text); {
		switch {
		case s.comment:
			i = s.skipTo(text, i, "*/")
			s.comment = i < 0
		case s.until != "":
			if i = s.skipTo(text, i, s.until); i >= 0 {
				s.until = ""
			}
		default:
			i = s.code(text, i)
		}

		if i < 0 {
			return
		}
	}
}

// skipTo returns the position after the next unescaped end, or -1.
func (s *scanner) skipTo(text string, i int, end string) int {
	for ; i < len(text); i++ {
		if text[i] == '\\' && end != "*/" {
			i++
		} else if strings.HasPrefix(text[i:], end) {
			return i + len(end)
		}
	}

	return -1
}

// code reads what starts at i outside strings and comments and returns where to go on, or -1.
func (s *scanner) code(text string, i int) int {
	rest := text[i:]

	for _, d := range s.lexis.multiline {
		if strings.HasPrefix(rest, d) {
			s.until = d

			return i + len(d)
		}
	}

	switch c := rest[0]; {
	case s.lexis.slash && strings.HasPrefix(rest, "//"):
		return -1
	case s.lexis.slash && strings.HasPrefix(rest, "/*"):
		s.comment = true

		return i + 2
	case s.lexis.hash && c == '#' && (i == 0 || strings.IndexByte(" \t;", text[i-1]) >= 0):
		return -1
	case c == '"' || c == '\'':
		return s.skipTo(text, i+1, string(c))
	case c == '\\':
		return i + 2
	case c == '{' || c == '(' || c == '[':
		s.depth++
	case c == '}' || c == ')' || c == ']':
		s.depth--
	case c == '/' && s.lexis.regex && startsRegex(text[:i]):
		if end := s.skipTo(text, i+1, "/"); end >= 0 {
			return end
		}
	case c == '<' && s.lexis.heredoc:
		return s.redirect(text, i)
	}

	return i + 1
}

// redirect notes the end word of a heredoc; "<<<" is none.
func (s *scanner) redirect(text string, i int) int {
	if strings.HasPrefix(text[i:], "<<<") {
		return i + 3
	}

	if m := heredocStart.FindStringSubmatch(text[i:]); m != nil {
		s.heredocs = append(s.heredocs, m[1])

		return i + len(m[0])
	}

	return i + 1
}

// startsRegex reports whether a slash after this text starts a regular expression, not a division.
func startsRegex(before string) bool {
	before = strings.TrimRight(before, " \t")

	return before == "" || strings.HasSuffix(before, "return") || strings.IndexByte("(,=:[!&|?{};+-*%<>~^", before[len(before)-1]) >= 0
}
