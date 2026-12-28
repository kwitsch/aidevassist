package search

import (
	"bytes"
	"context"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// linesOf returns the matching lines of text.
func linesOf(t *testing.T, pattern string, word bool, text string, limit int) []int {
	t.Helper()

	m, err := newMatcher(pattern, word)
	if err != nil {
		t.Fatalf("newMatcher(%q): %v", pattern, err)
	}

	return m.lines(context.Background(), []byte(text), limit)
}

func TestRefusedPatterns(t *testing.T) {
	for pattern, want := range map[string]string{"": "empty", "a\nb": "line break", "a\x00b": "NUL"} {
		if _, err := newMatcher(pattern, false); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("newMatcher(%q) = %v, want an error with %q", pattern, err, want)
		}
	}
}

func TestCase(t *testing.T) {
	for _, c := range []struct {
		pattern, text string
		want          bool
	}{
		{"foo", "a FOO b", true},
		{"Foo", "a foo b", false},
		{"Foo", "a Foo b", true},
		{"k", "K", true},
		{"k", "\u212a", true}, // the Kelvin sign
		{"K", "\u212a", false},
		{"s", "\u017f", true}, // the long s
		{"ks", "K\u017f", true},
		{"kelvin", "\u212aELVIN", true},
		{"ä", "Ä", true},
		{"Ä", "ä", false},
		{"ß", "\u1e9e", true},
		{"ß", "ss", false},
		{"ss", "ß", false},
		{"\u24b6", "\u24d0", false}, // Other_Uppercase: a circled A, so case counts
		{"ı", "I", false},           // the dotless i has no other case
		{"ı", "i", false},
		{"ı", "ı", true},
		{"i", "ı", false},
		{"σ", "ς", true},
		{"größe 1", "GRÖẞE 1", true},
		{"=>", "a => b", true},
		// An invalid byte equals no character.
		{"ä", "\xc3", false},
		{"ä", "\xc3\xc3\xa4", true},
		{"ä\ufffd", "ä\xff", false},
		{"ä\ufffd", "ä\ufffd", true},
	} {
		if got := len(linesOf(t, c.pattern, false, c.text, 10)) == 1; got != c.want {
			t.Errorf("%q in %q = %v, want %v", c.pattern, c.text, got, c.want)
		}
	}
}

// A pattern with a letter outside ASCII skips a text that holds no form of it, so every form must count.
func TestEveryFormOfALetterCounts(t *testing.T) {
	for _, c := range []struct {
		pattern, text string
		want          bool
	}{
		{"å", "å", true},
		{"å", "Å", true},
		{"å", "\u212b", true}, // the Angstrom sign
		{"å", "a A ä", false},
		{"σ", "σ", true},
		{"σ", "ς", true},
		{"σ", "Σ", true},
		{"σ", "s S", false},
		{"ſ", "s", true},
		{"ſ", "S", true},
		{"ſ", "ſ", true},
		{"ſ", "f", false},
		{"xå", "XÅ", true},
		{"xå", "X\u212b", true},
		{"xå", "xa XA å", false},
		// An invalid byte of the pattern stands for U+FFFD.
		{"a\xff", "A\ufffd", true},
		{"a\xff", "a\xff", false},
	} {
		if got := len(linesOf(t, c.pattern, false, c.text, 10)) == 1; got != c.want {
			t.Errorf("%q in %q = %v, want %v", c.pattern, c.text, got, c.want)
		}
	}
}

func TestWord(t *testing.T) {
	for _, c := range []struct {
		pattern, text string
		want          bool
	}{
		{"foo", "foo", true},
		{"foo", "foo.bar", true},
		{"foo", "foo\u2013", true},
		{"foo", "foox foo", true},
		{"foo", "foo1", false},
		{"foo", "_foo", false},
		{"foo", "éfoo", false},
		{"foo", "foo\u0301", false}, // a mark
		{"foo", "foo\u203f", false}, // Pc
		{"foo", "foo\u2160", false}, // Nl
		{"foo", "foo\u0663", false}, // Nd
		{"foo", "foo\u24b6", false}, // Other_Alphabetic
		{"foo", "foo\u200d", false}, // Join_Control
		{"foo", "\xfffoo", false},
		{"foo", "foo\xff", false},
		{"foo", "foo\ufffd", true},
		{"-z", "needle-z", false},
		{"-z", "needle -z", true},
		{"$foo", "a$foo", false},
		{"$foo", "x $foo", true},
		{"foo(", "foo(x", false},
		{"foo(", "foo( x", true},
		{"aa", "aaa aa", true},
		{"aa", "aaa", false},
		{"--", "a---", true}, // after a rejected place the search goes on one character later
		{"ää", "äää ÄÄ", true},
	} {
		if got := len(linesOf(t, c.pattern, true, c.text, 10)) == 1; got != c.want {
			t.Errorf("the word %q in %q = %v, want %v", c.pattern, c.text, got, c.want)
		}
	}
}

func TestLines(t *testing.T) {
	for _, c := range []struct {
		pattern, text string
		limit         int
		want          []int
	}{
		{"x", "x x\n\nx", 10, []int{1, 3}},
		{"x", "a\r\nx\r\nx\r\n", 10, []int{2, 3}},
		{"x", "a\rx\nx\n", 10, []int{1, 2}},
		{"x", "x\nx\nx\n", 2, []int{1, 2}},
		{"x", "", 10, nil},
		// U+0130 gets longer when it is lowered; the lines must not move.
		{"ä", "\u0130\u0130\nÄ\n", 10, []int{2}},
		// A NUL byte anywhere makes a file binary.
		{"x", "\x00\nx\n", 10, nil},
		{"x", "x\nx\n\x00", 10, nil},
	} {
		if got := linesOf(t, c.pattern, false, c.text, c.limit); !slices.Equal(got, c.want) {
			t.Errorf("%q in %q: lines %v, want %v", c.pattern, c.text, got, c.want)
		}
	}
}

func FuzzFoldingAgreesWithRegexp(f *testing.F) {
	for _, seed := range [][2]string{
		{"k", "K\n\u212a\nx"}, {"s", "\u017fS"}, {"ä", "Ä\nä"}, {"ß", "\u1e9e\nss"}, {"ı", "I\ni\nı"},
		{"foo", "FOO\nfOo\nbar"}, {"Foo", "foo\nFoo"}, {"a.b", "axb\na.b"}, {"å", "\u212b\nÅ"}, {"σ", "ς\nΣ"},
	} {
		f.Add(seed[0], seed[1])
	}

	f.Fuzz(func(t *testing.T, pattern, text string) {
		m, err := newMatcher(pattern, false)
		if err != nil || !utf8.ValidString(pattern) || !utf8.ValidString(text) || strings.Contains(text, "\x00") {
			t.Skip()
		}

		flag := "(?i)"
		if strings.ContainsFunc(pattern, isUpper) {
			flag = ""
		}

		re := regexp.MustCompile(flag + regexp.QuoteMeta(pattern))

		var want []int

		for i, line := range strings.Split(text, "\n") {
			if re.MatchString(line) {
				want = append(want, i+1)
			}
		}

		if got := m.lines(context.Background(), []byte(text), len(text)+1); !slices.Equal(got, want) {
			t.Errorf("%q in %q: lines %v, regexp %v", pattern, text, got, want)
		}
	})
}

// hitAt returns the end of pattern when it stands at the start of text, comparing character by
// character, and -1 otherwise.
func hitAt(text []byte, pattern string, exact bool) int {
	end := 0

	for _, want := range pattern {
		got, size := utf8.DecodeRune(text[end:])
		same := got == want

		for r := unicode.SimpleFold(want); !exact && !same && r != want; r = unicode.SimpleFold(r) {
			same = got == r
		}

		if !same || got == utf8.RuneError && size <= 1 {
			return -1
		}

		end += size
	}

	return end
}

// wordAt reports whether a word character or an invalid byte stands at the given end of text.
func wordAt(r rune, size int) bool {
	return size > 0 && (isWord(r) || r == utf8.RuneError && size == 1)
}

func FuzzWordAgreesWithEveryPosition(f *testing.F) {
	for _, seed := range [][2]string{
		{"aa", "aaa aa\naaa"}, {"-z", "needle-z\n-z"}, {"$foo", "a$foo\nx $foo"}, {"foo", "\xfffoo\nfoo\xff\nfoo"},
		{"k", "\u212a k\n\u212ax"}, {"ä", "Ä1\nÄ"}, {"foo(", "foo(x\nfoo( x"}, {"Aa", "aa Aa"}, {"--", "a---"},
	} {
		f.Add(seed[0], []byte(seed[1]))
	}

	f.Fuzz(func(t *testing.T, pattern string, text []byte) {
		m, err := newMatcher(pattern, true)
		if err != nil || !utf8.ValidString(pattern) || bytes.Contains(text, []byte{0}) {
			t.Skip()
		}

		exact := strings.ContainsFunc(pattern, isUpper)

		var want []int

		for i, line := range bytes.Split(text, []byte("\n")) {
			for at := range line {
				end := hitAt(line[at:], pattern, exact)
				if end >= 0 && !wordAt(utf8.DecodeLastRune(line[:at])) && !wordAt(utf8.DecodeRune(line[at+end:])) {
					want = append(want, i+1)

					break
				}
			}
		}

		if got := m.lines(context.Background(), bytes.Clone(text), len(text)+1); !slices.Equal(got, want) {
			t.Errorf("the word %q in %q: lines %v, want %v", pattern, text, got, want)
		}
	})
}
