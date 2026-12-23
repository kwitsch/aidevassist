package flow

import "strings"

// line is one line of the plan file.
type line struct {
	text   string // without the line end; a trailing \r is dropped
	start  int    // byte offset in the file
	fenced bool   // part of a fenced code block, its delimiter lines included
}

// block is one fenced code block.
type block struct {
	info string // text after the opening fence, trimmed
	line int    // 1-based line of the opening fence
	body string
}

// section is the part of the file below a "## " heading, as indexes into the lines: the heading
// itself and the first line after the section.
type section struct {
	heading, end int
}

// fence is a run of at least three backticks or tildes at the start of a line.
type fence struct {
	char           byte
	length, indent int
}

// scan splits text into lines and marks those in fenced code. A fence may have any indentation,
// because plans indent the code of a list step. An unclosed fence runs to the end of the file.
func scan(text string) (lines []line, blocks []block) {
	var (
		open   fence
		inside bool
		body   int // offset of the current block's first line
	)

	for start := 0; start < len(text); {
		end, next := len(text), len(text)
		if i := strings.IndexByte(text[start:], '\n'); i >= 0 {
			end, next = start+i, start+i+1
		}

		l := line{text: strings.TrimSuffix(text[start:end], "\r"), start: start, fenced: inside}
		f, rest, ok := parseFence(l.text)

		switch {
		case inside:
			if ok && f.closes(open) && strings.TrimSpace(rest) == "" {
				blocks[len(blocks)-1].body = text[body:start]
				inside = false
			}
		case ok && (f.char == '~' || !strings.Contains(rest, "`")):
			open, inside, body = f, true, next
			l.fenced = true
			blocks = append(blocks, block{info: strings.TrimSpace(rest), line: len(lines) + 1})
		}

		lines = append(lines, l)
		start = next
	}

	if inside {
		blocks[len(blocks)-1].body = text[body:]
	}

	return lines, blocks
}

// parseFence reads the fence at the start of a line and returns the text after it.
func parseFence(text string) (f fence, rest string, ok bool) {
	rest = strings.TrimLeft(text, " \t")
	if rest == "" || (rest[0] != '`' && rest[0] != '~') {
		return fence{}, "", false
	}

	f = fence{char: rest[0], length: runLength(rest), indent: indentWidth(text)}

	return f, rest[f.length:], f.length >= 3
}

// closes reports whether f can end the block that open started.
func (f fence) closes(open fence) bool {
	return f.char == open.char && f.length >= open.length && f.indent <= open.indent+3
}

// indentWidth is the width of the leading white space; a tab advances to the next multiple of four.
func indentWidth(text string) int {
	width := 0

	for i := 0; i < len(text); i++ {
		switch text[i] {
		case ' ':
			width++
		case '\t':
			width += 4 - width%4
		default:
			return width
		}
	}

	return width
}

// runLength counts how often the first byte of s, which must not be empty, repeats.
func runLength(s string) int {
	n := 1
	for n < len(s) && s[n] == s[0] {
		n++
	}

	return n
}

// findSection returns the section of the first unfenced line that equals heading. It ends before the
// next unfenced "## " heading; "# " and "### " lines do not end it.
func findSection(lines []line, heading string) (section, bool) {
	for i, l := range lines {
		if l.fenced || strings.TrimRight(l.text, " \t") != heading {
			continue
		}

		end := i + 1
		for end < len(lines) && (lines[end].fenced || !strings.HasPrefix(lines[end].text, "## ")) {
			end++
		}

		return section{heading: i, end: end}, true
	}

	return section{}, false
}

// codeSpans returns the inline code of one line. A run of n backticks is closed by the next run of
// exactly n; an unclosed run is plain text. The spans are trimmed and empty ones dropped.
func codeSpans(s string) []string {
	var spans []string

	for i := 0; i < len(s); {
		if s[i] != '`' {
			i++

			continue
		}

		n := runLength(s[i:])
		content := i + n

		end := closingRun(s, content, n)
		if end < 0 {
			i = content

			continue
		}

		if span := strings.TrimSpace(s[content:end]); span != "" {
			spans = append(spans, span)
		}

		i = end + n
	}

	return spans
}

// closingRun returns the offset of the first run of exactly n backticks at or after from, or -1.
func closingRun(s string, from, n int) int {
	for i := from; i < len(s); {
		if s[i] != '`' {
			i++

			continue
		}

		length := runLength(s[i:])
		if length == n {
			return i
		}

		i += length
	}

	return -1
}
