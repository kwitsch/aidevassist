package record

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// The scan text holds at most scanFactor times the captured bytes plus scanFloor.
const (
	scanFactor = 4
	scanFloor  = 1 << 20
)

// scanBuffer collects the scan text up to its limit. A line that does not fit sets over; nothing is
// added after that.
type scanBuffer struct {
	strings.Builder

	limit int64
	over  bool
}

func (b *scanBuffer) line(text string) {
	if b.over || int64(b.Len())+int64(len(text))+1 > b.limit {
		b.over = true

		return
	}

	b.WriteString(text)
	b.WriteByte('\n')
}

// unescaped adds the lines of text with their escapes resolved, one form per pass until a pass
// resolves nothing, because escapes nest. A pass adds only the lines it changed, the others are in
// the scan text already. So the limit bounds the passes too.
func (b *scanBuffer) unescaped(text string) {
	for pending := []string{text}; len(pending) > 0; {
		var changed []string

		for _, chunk := range pending {
			for line := range strings.SplitSeq(chunk, "\n") {
				if b.over {
					return
				}

				next := unescape(line)
				if len(next) == len(line) { // every escape is longer than what it stands for
					continue
				}

				b.line(next)
				changed = append(changed, next)
			}
		}

		pending = changed
	}
}

// scanText is everything the scan has to clear: the values and guarded texts as raw bytes, because a
// scanner may need their form, then decoded with one line per string, because escapes hide a secret.
// What is no JSON is unescaped instead of decoded. ok is false when that grows beyond the bound:
// the text is incomplete then and must not clear the record.
func (j *job) scanText() (text string, ok bool) {
	values := [][]byte{j.request, j.response}

	for _, s := range j.steps {
		if s.data != nil {
			values = append(values, s.data)
		}
	}

	b := &scanBuffer{limit: scanFactor*j.size + scanFloor}

	for _, v := range values {
		b.line(string(v))
	}

	for _, guard := range j.guards {
		b.line(guard)
	}

	for _, v := range values {
		if json.Valid(v) {
			writeStrings(b, v)
		} else {
			b.unescaped(string(v))
		}
	}

	for _, guard := range j.guards {
		b.unescaped(guard)
	}

	return b.String(), !b.over
}

// writeStrings writes one line per string of the valid JSON raw: "key: value" for a string member,
// the key alone for any other member, the string for anything else. It walks over the tokens, so
// that every member of a duplicate key counts. A string that is JSON itself is decoded too, any
// other one with a backslash is unescaped.
func writeStrings(b *scanBuffer, raw []byte) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	var (
		objects []bool // the open containers; true for an object
		key     string
		named   bool // key is set and waits for its value
	)

	for !b.over {
		token, err := dec.Token()
		if err != nil {
			return // the end: raw is valid
		}

		text, isText := token.(string)
		delim, isDelim := token.(json.Delim)

		if isText && !named && len(objects) > 0 && objects[len(objects)-1] {
			key, named = text, true

			continue
		}

		var line string

		switch {
		case isDelim && (delim == '}' || delim == ']'):
			objects = objects[:len(objects)-1]
		case isText && named:
			line = key + ": " + text
		case isText:
			line = text
		case named:
			line = key
		}

		if line != "" || isText {
			b.line(line)
		}

		inner := strings.TrimSpace(text)

		switch {
		case b.over:
		case inner != "" && strings.ContainsRune(`{["`, rune(inner[0])) && json.Valid([]byte(inner)):
			if named {
				b.unescaped(key)
			}

			writeStrings(b, []byte(inner))
		default:
			b.unescaped(line)
		}

		named = false

		if isDelim && (delim == '{' || delim == '[') {
			objects = append(objects, delim == '{')
		}
	}
}

// unescape resolves the escapes of a JSON string wherever they stand in text. An unknown or broken
// one stays as it is.
func unescape(text string) string {
	i := strings.IndexByte(text, '\\')
	if i < 0 {
		return text
	}

	var b strings.Builder

	b.Grow(len(text))

	for i >= 0 {
		b.WriteString(text[:i])

		r, n := escapeAt(text[i:])
		b.WriteRune(r)

		text = text[i+n:]
		i = strings.IndexByte(text, '\\')
	}

	b.WriteString(text)

	return b.String()
}

// escapeAt returns what the escape at the start of s stands for and its length. Without one it
// returns the backslash itself.
func escapeAt(s string) (rune, int) {
	if len(s) < 2 {
		return '\\', 1
	}

	switch s[1] {
	case '"', '\\', '/':
		return rune(s[1]), 2
	case 'n':
		return '\n', 2
	case 'r':
		return '\r', 2
	case 't':
		return '\t', 2
	case 'b':
		return '\b', 2
	case 'f':
		return '\f', 2
	}

	r, ok := hexEscape(s)

	switch {
	case !ok:
		return '\\', 1
	case !utf16.IsSurrogate(r):
		return r, 6
	}

	if low, ok := hexEscape(s[6:]); ok {
		if pair := utf16.DecodeRune(r, low); pair != utf8.RuneError {
			return pair, 12
		}
	}

	return '\\', 1
}

// hexEscape reads a \uXXXX at the start of s.
func hexEscape(s string) (rune, bool) {
	if len(s) < 6 || s[0] != '\\' || s[1] != 'u' {
		return 0, false
	}

	n, err := strconv.ParseUint(s[2:6], 16, 16)

	return rune(n), err == nil
}
