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

		n += utf16.RuneLen(r)
	}

	return n
}
