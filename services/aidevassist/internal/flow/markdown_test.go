package flow

import (
	"slices"
	"strings"
	"testing"
)

func TestScan(t *testing.T) {
	cases := []struct {
		name, text string
		fenced     string // one character per line: x is fenced
		blocks     []block
	}{
		{"empty file", "", "", nil},
		{"backticks", "a\n```json x\nb\n```\nc", ".xxx.", []block{{"json x", 2, "b\n"}}},
		{"tildes around backticks", "~~~\n```\n~~~\nb\n", "xxx.", []block{{"", 1, "```\n"}}},
		{"four backticks around three", "````md\n```\nx\n```\n````\ny", "xxxxx.", []block{{"md", 1, "```\nx\n```\n"}}},
		{"indented in a list", "- step\n\n    ```go\n    x\n    ```\ny", "..xxx.", []block{{"go", 3, "    x\n"}}},
		{"indented by a tab", "\t```\nx\n\t```\ny", "xxx.", []block{{"", 1, "x\n"}}},
		{"closing fence too deep", "```\n    ```\n```\ny", "xxx.", []block{{"", 1, "    ```\n"}}},
		{"closing fence with three more spaces", "```\nx\n   ```\ny", "xxx.", []block{{"", 1, "x\n"}}},
		{"closing fence with text", "```\n``` x\n```\n", "xxx", []block{{"", 1, "``` x\n"}}},
		{"longer closing fence", "```\nx\n`````  \ny", "xxx.", []block{{"", 1, "x\n"}}},
		{"backtick in the info string", "``` a`b\nx", "..", nil},
		{"backtick in a tilde info string", "~~~ a`b\nx\n~~~", "xxx", []block{{"a`b", 1, "x\n"}}},
		{"two backticks are no fence", "``\nx", "..", nil},
		{"unclosed", "a\n```\nb\nc", ".xxx", []block{{"", 2, "b\nc"}}},
		{"unclosed on the last line", "```json", "x", []block{{"json", 1, ""}}},
		{"two blocks", "```\na\n```\n\n~~~x\nb\n~~~", "xxx.xxx", []block{{"", 1, "a\n"}, {"x", 5, "b\n"}}},
		{"windows line ends", "```json\r\n[]\r\n```\r\nx\r\n", "xxx.", []block{{"json", 1, "[]\r\n"}}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			lines, blocks := scan(c.text)

			var fenced strings.Builder

			for _, l := range lines {
				if l.fenced {
					fenced.WriteByte('x')
				} else {
					fenced.WriteByte('.')
				}
			}

			if fenced.String() != c.fenced {
				t.Errorf("fenced = %q, want %q", fenced.String(), c.fenced)
			}

			if !slices.Equal(blocks, c.blocks) {
				t.Errorf("blocks = %+v, want %+v", blocks, c.blocks)
			}
		})
	}
}

func TestScanLines(t *testing.T) {
	lines, _ := scan("one\r\n\nthree")
	want := []line{{text: "one", start: 0}, {text: "", start: 5}, {text: "three", start: 6}}

	if !slices.Equal(lines, want) {
		t.Errorf("lines = %+v, want %+v", lines, want)
	}
}

func TestFindSection(t *testing.T) {
	const text = "# Plan\n```\n## A\n```\n## A  \nx\n### sub\n# top\n```\n## fenced\n```\n## B\ny\n##C\n"

	lines, _ := scan(text)

	cases := []struct {
		heading string
		want    section
		found   bool
	}{
		{"## A", section{heading: 4, end: 11}, true},
		{"## B", section{heading: 11, end: 14}, true},
		{"## a", section{}, false},
		{"## fenced", section{}, false},
		{"##C", section{heading: 13, end: 14}, true},
	}

	for _, c := range cases {
		got, found := findSection(lines, c.heading)
		if got != c.want || found != c.found {
			t.Errorf("findSection(%q) = %+v, %v, want %+v, %v", c.heading, got, found, c.want, c.found)
		}
	}
}

func TestCodeSpans(t *testing.T) {
	cases := []struct {
		text string
		want []string
	}{
		{"no code", nil},
		{"`a` and `b c` (note)", []string{"a", "b c"}},
		{"``a ` b`` x", []string{"a ` b"}},
		{"` a `", []string{"a"}},
		{"` ` `b`", []string{"b"}},
		{"open `a", nil},
		{"``open `a`", []string{"a"}},
		{"`a``b`", []string{"a``b"}},
	}

	for _, c := range cases {
		if got := codeSpans(c.text); !slices.Equal(got, c.want) {
			t.Errorf("codeSpans(%q) = %q, want %q", c.text, got, c.want)
		}
	}
}
