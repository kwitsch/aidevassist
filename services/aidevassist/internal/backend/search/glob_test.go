package search

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// ignoreGlobs reads text as an ignore file.
func ignoreGlobs(t *testing.T, text string) []glob {
	t.Helper()

	return testTree(t, nil, scope{}, nil).parseIgnore([]byte(text))
}

func TestGlobMatches(t *testing.T) {
	const file, dir = false, true

	for _, c := range []struct {
		glob, rel string
		dir, want bool
	}{
		// Without a slash at any depth, and only the path itself.
		{"*.go", "a.go", file, true},
		{"*.go", "pkg/a.go", file, true},
		{"*.go", "a.go.txt", file, false},
		{"a", "a", file, true},
		{"a", "a", dir, true},
		{"a", "x/a", file, true},
		{"a", "a/one.txt", file, false},
		{"A", "a", file, false},
		// A slash at the end: directories only.
		{"a/", "a", dir, true},
		{"a/", "x/a", dir, true},
		{"a/", "a", file, false},
		{"a/", "a/one.txt", file, false},
		// A slash in front or inside anchors.
		{"/a", "a", file, true},
		{"/a", "x/a", file, false},
		{"a/b", "a/b", file, true},
		{"a/b", "x/a/b", file, false},
		{"./a/**", "a/one.txt", file, false},
		{"/*", "a", file, true},
		{"/*", "a/b", file, false},
		// Two stars as a component.
		{"a/**", "a", dir, false},
		{"a/**", "a/one.txt", file, true},
		{"a/**", "a/b/c", file, true},
		{"a/**", "x/a/b", file, false},
		{"**", "a", file, true},
		{"**", ".git/config", file, true},
		{"**/a", "a", file, true},
		{"**/a", "x/y/a", file, true},
		{"**/a", "xa", file, false},
		{"a/**/b", "a/b", file, true},
		{"a/**/b", "a/x/y/b", file, true},
		{"a/**/b", "a/xb", file, false},
		{"a/**/", "a/b", dir, true},
		{"a/**/", "a/b", file, false},
		// Two stars inside a component are one.
		{"a**", "abc", file, true},
		{"a**", "x/abc", file, true},
		{"a**", "a/b", file, false},
		{"a/x**", "a/xy", file, true},
		{"a/x**", "a/x/y", file, false},
		// One character, never a slash.
		{"?.go", "é.go", file, true},
		{"?.go", "ab.go", file, false},
		{"/a?b", "a/b", file, false},
		{"[ab].go", "a.go", file, true},
		{"[ab].go", "c.go", file, false},
		{"[a-c]", "b", file, true},
		{"[!a]", "b", file, true},
		{"[!a]", "a", file, false},
		{"[^a]", "a", file, false},
		{"[é]", "é", file, true},
		{"[]a]", "]", file, true},
		{"[]a]", "a", file, true},
		{"[]a]", "b", file, false},
		{"[a-]", "-", file, true},
		{"/x[!a]y", "x/y", file, false},
		{"/x[+-9]y", "x/y", file, false},
		{"/x[+-9]y", "x5y", file, true},
		{"/x[+-9]y", "x-y", file, true},
		// Alternatives.
		{"{a,b}.go", "b.go", file, true},
		{"{a,b}.go", "c.go", file, false},
		{"{a,{b,c}d}", "cd", file, true},
		{"{a,{b,c}d}", "b", file, false},
		{"{a/b,c}", "a/b", file, true},
		{"{**/x,y}", "p/q/x", file, true},
		{"a,b", "a,b", file, true},
		{"*.js{,x}", "a.js", file, true},
		{"*.js{,x}", "a.jsx", file, true},
		{"*.js{,x}", "a.jsy", file, false},
		// A backslash takes the next character as it is.
		{`\*`, "*", file, true},
		{`\*`, "a", file, false},
		{`\!a`, "!a", file, true},
		{`\#a`, "#a", file, true},
		{`\[a]`, "[a]", file, true},
		// White space at the end.
		{"tail  ", "tail", file, true},
		{`tail\ `, "tail ", file, true},
		{`tail\ `, "tail", file, false},
		{`tail\\ `, `tail\`, file, true},
		{"tail\r", "tail", file, true},
	} {
		g, err := compileGlob(trimGlob(c.glob))
		if err != nil || g.not {
			t.Errorf("compileGlob(%q) = %+v, %v", c.glob, g, err)

			continue
		}

		if got := g.matches(c.rel, c.dir); got != c.want {
			t.Errorf("%q matches %q (directory %v) = %v, want %v", c.glob, c.rel, c.dir, got, c.want)
		}
	}
}

func TestGlobsThatCountAsNone(t *testing.T) {
	for _, text := range []string{"", "  ", "#foo", "!", "! "} {
		if got := trimGlob(text); got != "" {
			t.Errorf("trimGlob(%q) = %q, want none", text, got)
		}
	}

	got, err := parseScope(context.Background(), []string{"#foo", "!", ""})
	if err != nil || len(got.globs) != 0 || got.positive {
		t.Errorf("a scope of nothing = %+v, %v", got, err)
	}
}

func TestInvalidGlobs(t *testing.T) {
	deadline(t)

	for _, text := range []string{"{a", "{a,{b}", "a}", "a}b", "[a", "[a-", `a\`, `[a\`, "[z-a]", "[!]", "[]", strings.Repeat("a", 1025), "*" + strings.Repeat("{,x}", 4000) + "z"} {
		if _, err := parseScope(context.Background(), []string{"*.go", text}); err == nil || !strings.Contains(err.Error(), "invalid glob ") {
			t.Errorf("scope %.40q: %v, want an error", text, err)
		}

		// In an ignore file only the line is left out.
		if globs := ignoreGlobs(t, "one\n"+text+"\ntwo\n"); len(globs) != 2 {
			t.Errorf("ignore line %.40q: %d globs, want 2", text, len(globs))
		}
	}

	if _, err := parseScope(context.Background(), []string{"src/{a"}); err == nil || !strings.Contains(err.Error(), `"src/{a"`) {
		t.Errorf("err = %v, want one that names the glob", err)
	}
}

func TestThePatternOfTheGreatestLength(t *testing.T) {
	name := strings.Repeat("a", 1023)

	// The white space at the end is no part of the pattern.
	for _, text := range []string{"/" + name, "!" + name, name + "/" + strings.Repeat(" ", 10)} {
		if _, err := parseScope(context.Background(), []string{text}); err != nil {
			t.Errorf("scope: %v", err)
		}

		if globs := ignoreGlobs(t, text); len(globs) != 1 {
			t.Errorf("ignore line: %d globs, want 1", len(globs))
		}
	}
}

func TestTheLastMatchDecides(t *testing.T) {
	s, err := parseScope(context.Background(), []string{"*.go", "!a.go", "#x", "sub/a.go"})
	if err != nil || !s.positive || len(s.globs) != 3 {
		t.Fatalf("scope = %+v, %v", s, err)
	}

	for rel, want := range map[string]string{"b.go": "in", "a.go": "out", "sub/a.go": "in", "x/a.go": "out", "a.ts": "none"} {
		got := "none"
		if g := last(context.Background(), s.globs, rel, false); g != nil {
			got = map[bool]string{true: "out", false: "in"}[g.not]
		}

		if got != want {
			t.Errorf("%s: %s, want %s", rel, got, want)
		}
	}

	if s, err := parseScope(context.Background(), []string{"!a"}); err != nil || s.positive {
		t.Errorf("a scope of exclusions = %+v, %v", s, err)
	}
}

func TestIgnoreLines(t *testing.T) {
	globs := ignoreGlobs(t, "# a comment\n\n*.log   \r\n!keep.log\ntail\\ \n!\n{one,two}.tmp\nd/")

	var ignored []string

	for _, rel := range []string{"a.log", "keep.log", "tail ", "tail", "one.tmp", "three.tmp", "# a comment"} {
		if g := last(context.Background(), globs, rel, false); g != nil && !g.not {
			ignored = append(ignored, rel)
		}
	}

	if want := []string{"a.log", "tail ", "one.tmp"}; len(globs) != 5 || !slices.Equal(ignored, want) {
		t.Errorf("%d rules ignore %q, want 5 and %q", len(globs), ignored, want)
	}

	if g := last(context.Background(), globs, "d", true); g == nil || g.not {
		t.Error("d/ does not ignore the directory d")
	}
}
