// Package configui shows the daemon configuration in a terminal: the table of `config show` and the
// view of `config edit`.
package configui

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
)

// gap separates two columns and indents what belongs to the line above.
const gap = "  "

// safe returns s unchanged when every rune of it is printable, else strconv.Quote of it, so that no
// escape sequence from a configuration or project file reaches the terminal.
func safe(s string) string {
	if !utf8.ValidString(s) || strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return strconv.Quote(s)
	}

	return s
}

// show is safe for a value: an empty one has a name.
func show(s string) string {
	if s == "" {
		return "(empty)"
	}

	return safe(s)
}

func showAll(list []string) []string {
	out := make([]string, len(list))
	for i, s := range list {
		out[i] = show(s)
	}

	return out
}

// inline renders a value on one line.
func inline(v any) string {
	list, ok := v.([]string)
	if !ok {
		return show(config.Format(v))
	}

	if len(list) == 0 {
		return "(none)"
	}

	return strings.Join(showAll(list), ",")
}

// valueLines renders a value in a column: a list wraps at its commas, any other value at the width.
func valueLines(v any, width int) []string {
	if list, ok := v.([]string); ok && len(list) > 0 {
		return wrapList(showAll(list), width)
	}

	return hardWrap(inline(v), width)
}

// hardWrap breaks s after width cells.
func hardWrap(s string, width int) []string {
	return strings.Split(ansi.Hardwrap(s, max(width, 1), true), "\n")
}

// wordWrap breaks s between words, and a word that is longer than a line after width cells.
func wordWrap(s string, width int) []string {
	return strings.Split(ansi.Wrap(s, max(width, 1), ""), "\n")
}

// wrapList joins items with commas and breaks after a comma; an item longer than a line breaks after width cells.
func wrapList(items []string, width int) []string {
	var lines []string

	line := ""

	for i, item := range items {
		if i < len(items)-1 {
			item += ","
		}

		if line != "" && ansi.StringWidth(line+item) > width {
			lines = append(lines, line)
			line = ""
		}

		parts := hardWrap(line+item, width)
		lines = append(lines, parts[:len(parts)-1]...)
		line = parts[len(parts)-1]
	}

	return append(lines, line)
}

func pad(s string, width int) string {
	return s + strings.Repeat(" ", max(width-ansi.StringWidth(s), 0))
}

// groupOf returns the first dotted segment of a key.
func groupOf(key string) string {
	group, _, _ := strings.Cut(key, ".")

	return group
}
