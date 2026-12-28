package search

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// patternLimit is the length of the longest pattern. The time of a match grows with the length of the
// pattern times that of the path, and nothing can interrupt it.
const patternLimit = 1024

// glob is one pattern of a scope or one line of an ignore file, in the syntax of gitignore with braces.
type glob struct {
	re  *regexp.Regexp
	not bool // starts with !: excludes in a scope, re-includes in an ignore file
	dir bool // ends with /: matches directories only
}

// matches reports whether g matches the path itself, not one below it. rel is relative to the root or
// to the directory of the ignore file.
func (g glob) matches(rel string, dir bool) bool { return (dir || !g.dir) && g.re.MatchString(rel) }

// scope holds the globs of a query that count.
type scope struct {
	globs    []glob
	text     int  // the bytes of these globs
	positive bool // one of them has no !
}

// parseScope reads the globs of a query. One that is no valid pattern is an error, and so are too many.
func parseScope(ctx context.Context, texts []string) (scope, error) {
	var s scope

	for _, text := range texts {
		if err := ctx.Err(); err != nil {
			return scope{}, err
		}

		pattern := trimGlob(text)
		if pattern == "" {
			continue
		}

		if s.text += len(pattern); s.text > ruleBytes || len(s.globs) == ruleLimit {
			return scope{}, errors.New("the scope holds too many globs")
		}

		g, err := compileGlob(pattern)
		if err != nil {
			return scope{}, fmt.Errorf("text search: invalid glob %q: %w", text, err)
		}

		s.globs = append(s.globs, g)
		s.positive = s.positive || !g.not
	}

	return s, nil
}

// last returns the last glob that matches the path, nil for none and when the context is over.
func last(ctx context.Context, globs []glob, rel string, dir bool) *glob {
	for i := range slices.Backward(globs) {
		if ctx.Err() != nil {
			return nil
		}

		if globs[i].matches(rel, dir) {
			return &globs[i]
		}
	}

	return nil
}

// trimGlob returns the pattern in text, empty for a text that counts as none: an empty one, a comment and
// a lone "!".
func trimGlob(text string) string {
	s := trimBlank(text)
	if s == "!" || strings.HasPrefix(s, "#") {
		return ""
	}

	return s
}

// compileGlob makes one regular expression of a pattern that trimGlob returned.
func compileGlob(s string) (g glob, err error) {
	if len(s) > patternLimit {
		return glob{}, fmt.Errorf("longer than %d bytes", patternLimit)
	}

	s, g.not = strings.CutPrefix(s, "!")

	s, g.dir = strings.CutSuffix(s, "/")
	if g.dir && escapes(s) {
		s = s[:len(s)-1]
	}

	prefix := "(?:[^/]+/)*"
	if strings.Contains(s, "/") {
		prefix = "" // anchored
		s = strings.TrimPrefix(s, "/")
	}

	expr, err := translate(s)
	if err == nil {
		g.re, err = regexp.Compile("(?s)^" + prefix + expr + "$")
	}

	if err != nil {
		return glob{}, err
	}

	return g, nil
}

// trimBlank removes the white space at the end, except for a character that a backslash escapes.
func trimBlank(s string) string {
	short := strings.TrimRightFunc(s, unicode.IsSpace)
	if len(short) == len(s) || !escapes(short) {
		return short
	}

	_, size := utf8.DecodeRuneInString(s[len(short):])

	return s[:len(short)+size]
}

// escapes reports whether s ends with a backslash that escapes the character behind s.
func escapes(s string) bool { return (len(s)-len(strings.TrimRight(s, `\`)))%2 == 1 }

// translate turns a pattern without its "!" and without the slashes at its ends into an expression.
func translate(s string) (string, error) {
	var (
		b      strings.Builder
		braces []bool // for every open brace whether it stands at the start of a component
		start  = true // the next character starts a component
	)

	for s != "" {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]

		switch r {
		case '\\':
			if s == "" {
				return "", errors.New("a backslash at the end")
			}

			r, size = utf8.DecodeRuneInString(s)
			s, start = s[size:], r == '/'

			b.WriteString(regexp.QuoteMeta(string(r)))
		case '*':
			rest := strings.TrimLeft(s, "*")
			component := len(s)-len(rest) == 1 && start && endsComponent(rest, len(braces) > 0)
			s = rest

			switch {
			case !component:
				b.WriteString("[^/]*")
			case strings.HasPrefix(s, "/"):
				b.WriteString("(?:[^/]+/)*")

				s = s[1:]

				continue // still at the start of a component
			default:
				b.WriteString(".+")
			}

			start = false
		case '?':
			b.WriteString("[^/]")

			start = false
		case '[':
			class, rest, err := translateClass(s)
			if err != nil {
				return "", err
			}

			b.WriteString(class)

			s, start = rest, false
		case '{':
			b.WriteString("(?:")

			braces = append(braces, start)
		case '}':
			if len(braces) == 0 {
				return "", errors.New("} without its {")
			}

			b.WriteString(")")

			braces, start = braces[:len(braces)-1], false
		case ',':
			if len(braces) == 0 {
				b.WriteString(",")

				start = false

				break
			}

			b.WriteString("|")

			start = braces[len(braces)-1]
		default:
			b.WriteString(regexp.QuoteMeta(string(r)))

			start = r == '/'
		}
	}

	if len(braces) > 0 {
		return "", errors.New("{ without its }")
	}

	return b.String(), nil
}

// endsComponent reports whether a component ends in front of rest.
func endsComponent(rest string, inBraces bool) bool {
	return rest == "" || rest[0] == '/' || inBraces && (rest[0] == ',' || rest[0] == '}')
}

// translateClass translates the class whose "[" stands in front of s and returns what follows its "]".
func translateClass(s string) (class, rest string, err error) {
	var b strings.Builder

	if strings.HasPrefix(s, "!") || strings.HasPrefix(s, "^") {
		s = s[1:]

		b.WriteString("[^/")
	} else {
		b.WriteString("[")
	}

	// A "]" in the first place is a character of the class.
	for first := true; first || s[0] != ']'; first = false {
		low, after := member(s)
		high := low

		if next, ok := strings.CutPrefix(after, "-"); ok && next != "" && next[0] != ']' {
			high, after = member(next)
		}

		if after == "" {
			return "", "", errors.New("[ without its ]")
		}

		if high < low {
			return "", "", errors.New("a reversed range")
		}

		writeRange(&b, low, high)

		s = after
	}

	if b.Len() == 1 {
		return `[^\x00-\x{10FFFF}]`, s[1:], nil // [/] matches nothing
	}

	b.WriteString("]")

	return b.String(), s[1:], nil
}

// member reads one character of a class; a backslash takes the next one as it is.
func member(s string) (r rune, rest string) {
	s = strings.TrimPrefix(s, `\`)
	r, size := utf8.DecodeRuneInString(s)

	return r, s[size:]
}

// writeRange writes the characters from low to high without the slash, which no class matches.
func writeRange(b *strings.Builder, low, high rune) {
	for _, part := range [][2]rune{{low, min(high, '/'-1)}, {max(low, '/'+1), high}} {
		if part[0] <= part[1] {
			fmt.Fprintf(b, `\x{%x}-\x{%x}`, part[0], part[1])
		}
	}
}
