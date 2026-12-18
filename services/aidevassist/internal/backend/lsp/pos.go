// Package lsp talks to language servers: JSON-RPC framing, a client for the requests explore needs,
// and a pool of one server per root. Positions follow the protocol: lines and columns are 0-based and
// columns count UTF-16 code units.
package lsp

import "unicode/utf16"

// UTF16Col converts a byte offset within line to UTF-16 code units. Offsets are clamped to the line.
func UTF16Col(line string, byteCol int) int {
	n := 0

	for i, r := range line {
		if i >= byteCol {
			break
		}

		n += len(utf16.Encode([]rune{r}))
	}

	return n
}

// ByteCol converts UTF-16 code units within line to a byte offset. A column inside a surrogate pair
// rounds down to the start of the character; one past the end clamps to the line length.
func ByteCol(line string, utf16Col int) int {
	n := 0

	for i, r := range line {
		w := len(utf16.Encode([]rune{r}))
		if n+w > utf16Col {
			return i
		}

		n += w
	}

	return len(line)
}
