package record

import (
	"bytes"
	"encoding/json"
	"strings"
	"unicode/utf8"
)

const (
	// maxValue bounds one written string, maxLine one written record, in bytes.
	maxValue = 64 << 10
	maxLine  = 1 << 20
)

// job is a finished call on its way to the file. Its values are uncut.
type job struct {
	entry             Entry
	request, response []byte
	steps             []step
	guards            []string
	unscanned         bool
	size              int64
}

// scanText is everything the scan has to clear: the values as raw bytes, because a scanner may need
// their form, then decoded with one line per string, because escapes hide a secret, then the
// guarded texts.
func (j *job) scanText() string {
	values := [][]byte{j.request, j.response}

	for _, s := range j.steps {
		if s.data != nil {
			values = append(values, s.data)
		}
	}

	var b strings.Builder

	for _, v := range values {
		b.Write(v)
		b.WriteByte('\n')
	}

	for _, v := range values {
		if json.Valid(v) {
			writeStrings(&b, v)
		} else {
			b.Write(v)
			b.WriteByte('\n')
		}
	}

	for _, text := range j.guards {
		b.WriteString(text)
		b.WriteByte('\n')
	}

	return b.String()
}

// writeStrings writes one line per string of the valid JSON raw: "key: value" for a string member,
// the key alone for any other member, the string for anything else. It walks over the tokens, so
// that every member of a duplicate key counts. A string that is JSON itself is decoded too.
func writeStrings(b *strings.Builder, raw []byte) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	var (
		objects []bool // the open containers; true for an object
		key     string
		named   bool // key is set and waits for its value
	)

	line := func(text string) {
		b.WriteString(text)
		b.WriteByte('\n')
	}

	for {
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

		switch {
		case isDelim && (delim == '}' || delim == ']'):
			objects = objects[:len(objects)-1]
		case isText && named:
			line(key + ": " + text)
		case isText:
			line(text)
		case named:
			line(key)
		}

		named = false

		if isDelim && (delim == '{' || delim == '[') {
			objects = append(objects, delim == '{')
		}

		if inner := strings.TrimSpace(text); isText && inner != "" && strings.ContainsRune(`{["`, rune(inner[0])) && json.Valid([]byte(inner)) {
			writeStrings(b, []byte(inner))
		}
	}
}

// encode returns the line of the record without its line break. With a withheld reason it holds no
// request, no response and of each step only kind and ms.
func (j *job) encode(withheld string) ([]byte, error) {
	e := j.entry
	e.Withheld = withheld

	var (
		cut bool
		err error
	)

	if withheld == "" {
		if e.Request, err = written(j.request, &cut); err != nil {
			return nil, err
		}

		if e.Response, err = written(j.response, &cut); err != nil {
			return nil, err
		}
	}

	for _, s := range j.steps {
		var raw json.RawMessage

		switch {
		case withheld != "":
			raw, err = json.Marshal(bareStep{Kind: s.kind, Ms: s.ms})
		case s.data == nil:
			raw, err = omittedStep(s, s.omitted)
		default:
			raw, err = writtenStep(s, &cut)
		}

		if err != nil {
			return nil, err
		}

		e.Steps = append(e.Steps, raw)
	}

	e.Truncated = e.Truncated || cut

	return j.fit(e)
}

// fit replaces whole values until the line fits: the steps from the last one, then the response,
// then the request.
func (j *job) fit(e Entry) ([]byte, error) {
	line, err := json.Marshal(e)
	if err != nil || len(line) <= maxLine {
		return line, err
	}

	over := len(line) - maxLine
	if !e.Truncated {
		e.Truncated, over = true, over+len(`"truncated":true,`)
	}

	replace := func(value *json.RawMessage, marker json.RawMessage) {
		if over > 0 && len(marker) < len(*value) {
			over -= len(*value) - len(marker)
			*value = marker
		}
	}

	for i := len(e.Steps) - 1; i >= 0; i-- {
		marker, err := omittedStep(j.steps[i], int64(len(j.steps[i].data)))
		if err != nil {
			return nil, err
		}

		replace(&e.Steps[i], marker)
	}

	replace(&e.Response, Marker(int64(len(j.response))))
	replace(&e.Request, Marker(int64(len(j.request))))

	// Only thousands of steps are left to be too long.
	for {
		if line, err = json.Marshal(e); err != nil || len(line) <= maxLine || len(e.Steps) == 0 {
			return line, err
		}

		e.Steps = e.Steps[:len(e.Steps)/2]
	}
}

// bareStep is a step without its data.
type bareStep struct {
	Kind  string `json:"kind"`
	Ms    int64  `json:"ms"`
	Bytes int64  `json:"omittedBytes,omitempty"`
}

func omittedStep(s step, n int64) (json.RawMessage, error) {
	return json.Marshal(bareStep{Kind: s.kind, Ms: s.ms, Bytes: n})
}

func writtenStep(s step, cut *bool) (json.RawMessage, error) {
	var fields map[string]any
	if err := decode(s.data, &fields); err != nil {
		return nil, err
	}

	for name, v := range fields {
		fields[name] = shorten(v, cut)
	}

	fields["kind"], fields["ms"] = s.kind, s.ms

	return json.Marshal(fields)
}

// written is raw with cut strings; raw that is not valid JSON becomes a string.
func written(raw []byte, cut *bool) (json.RawMessage, error) {
	var v any = string(raw)

	if json.Valid(raw) {
		if err := decode(raw, &v); err != nil {
			return nil, err
		}
	}

	return json.Marshal(shorten(v, cut))
}

// decode keeps numbers as they were written.
func decode(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	return dec.Decode(v)
}

// shorten cuts every string of v at a rune and sets cut when it did.
func shorten(v any, cut *bool) any {
	switch x := v.(type) {
	case string:
		x = strings.ToValidUTF8(x, "\uFFFD")
		if len(x) <= maxValue {
			return x
		}

		*cut = true

		end := maxValue
		for end > 0 && !utf8.RuneStart(x[end]) {
			end--
		}

		return x[:end]
	case []any:
		for i := range x {
			x[i] = shorten(x[i], cut)
		}
	case map[string]any:
		for name := range x {
			x[name] = shorten(x[name], cut)
		}
	}

	return v
}
