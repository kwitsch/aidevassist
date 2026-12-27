package record

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

// wordSecret finds the secret only at a word boundary, like the rules of gitleaks.
func wordSecret(_ context.Context, text string) error {
	if regexp.MustCompile(`\b` + secret + `\b`).MatchString(text) {
		return ErrSecret
	}

	return nil
}

func jsonString(t *testing.T, s string) string {
	t.Helper()

	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}

	return string(raw)
}

// An escape in front of a secret glues a letter to it: only the unescaped form shows the boundary.
func TestAnEscapedSecretIsFoundInEveryForm(t *testing.T) {
	escaped := `note\n` + secret + ` b`
	stdout := "warning: x\n" + `{"result":"` + escaped + `"}`

	for name, c := range map[string]struct{ request, stdout, guard string }{
		"trailing data":          {request: `{"scope":{},"input":{"text":"` + escaped + `"}}x`},
		"a line before the JSON": {stdout: stdout},
		"doubly escaped":         {request: `x "note\\n` + secret + ` b"`},
		"four times escaped":     {request: `x "note\\\\\\\\n` + secret + ` b"`},
		"escaped backslash":      {request: `x "note\u005cn` + secret + ` b"`},
		"unicode escape":         {request: `x "note\u000a` + secret + ` b"`},
		"a string with JSON":     {request: `{"s":` + jsonString(t, "log: "+`{"k":"`+escaped+`"}`) + `}`},
		"a key":                  {request: `{` + jsonString(t, escaped) + `:1}`},
		"guarded text":           {request: `{}`, guard: `{"result":"` + escaped + `"}`},
	} {
		t.Run(name, func(t *testing.T) {
			w := open(t, newClock().now)
			w.Configure(month, wordSecret)

			cl := NewCall()
			ctx := WithCall(context.Background(), cl)

			if c.stdout != "" {
				Step(ctx, "child", map[string]any{"stdout": c.stdout})
			}

			if c.guard != "" {
				Guard(ctx, c.guard)
			}

			w.Submit(call(c.request), cl)
			closeWriter(w)

			if got, text := stored(t, w.dir); len(got) != 1 || got[0]["withheld"] != "secret" {
				t.Errorf("records = %.300s", text)
			}
		})
	}
}

// nested wraps a string of n letters depth times, with \u0022 and \u005c for quote and backslash,
// so that every level is hardly smaller than the one around it.
func nested(n, depth int) string {
	s := strings.Repeat("a", n)
	escape := strings.NewReplacer(`\`, `\u005c`, `"`, `\u0022`)

	for range depth {
		s = `"` + escape.Replace(s) + `"`
	}

	return s
}

func TestADecodedFormThatGrowsTooMuchIsWithheld(t *testing.T) {
	for name, request := range map[string]string{
		"nested strings": nested(200<<10, 20),
		// Every pass resolves one escape only.
		"chain of escapes": `x \u005c` + strings.Repeat("u005c", 200_000),
	} {
		t.Run(name, func(t *testing.T) {
			captureLog(t)

			w := open(t, newClock().now)
			w.Configure(month, func(context.Context, string) error {
				t.Error("the scanner was called")

				return nil
			})
			w.Submit(call(request), nil)
			closeWriter(w)

			if got, text := stored(t, w.dir); len(got) != 1 || got[0]["withheld"] != "scan_failed" || got[0]["request"] != nil {
				t.Errorf("records = %.300s", text)
			}

			j := finished(t, call(request), nil)
			if text, ok := j.scanText(); ok || int64(len(text)) > 4*j.size+1<<20 {
				t.Errorf("ok = %v, %d bytes of scan text for %d captured", ok, len(text), j.size)
			}
		})
	}
}

func TestAnOrdinaryNestedChildStdoutIsScanned(t *testing.T) {
	source := strings.Repeat("fmt.Printf(\"%s\\n\", `a\\b`) // \"quoted\"\n", 5000)
	answer := jsonString(t, `{"findings":[{"text":`+jsonString(t, source)+`}]}`)

	j := finished(t, call(`{}`), func(ctx context.Context, _ *Call) {
		Step(ctx, "child", map[string]any{"stdin": source, "stdout": `{"type":"result","result":` + answer + `}`})
	})

	if text, ok := j.scanText(); !ok {
		t.Errorf("withheld: %d bytes of scan text for %d captured", len(text), j.size)
	}
}

// A pass adds only the lines it changed: the others are in the scan text already.
func TestOneEscapedLineAddsOnlyThatLine(t *testing.T) {
	plain := strings.Repeat("an ordinary line\n", 1000)
	escaped := `a\\\\nb` // three passes

	for name, entry := range map[string]func(text string) (Entry, string){
		"guarded text":     func(text string) (Entry, string) { return call(`{}`), text },
		"no JSON":          func(text string) (Entry, string) { return call("x " + text), "" },
		"a decoded string": func(text string) (Entry, string) { return call(`{"s":` + jsonString(t, text) + `}`), "" },
	} {
		t.Run(name, func(t *testing.T) {
			scanned := func(text string) string {
				e, guard := entry(text)
				j := finished(t, e, func(ctx context.Context, _ *Call) { Guard(ctx, guard) })

				out, ok := j.scanText()
				if !ok {
					t.Fatal("the scan text is over its bound")
				}

				return out
			}

			got := scanned(plain + escaped)
			if !strings.Contains(got, "a\nb") {
				t.Error("the resolved line is missing")
			}

			if extra := len(got) - len(scanned(plain)); extra > 20*len(escaped) {
				t.Errorf("one escaped line adds %d bytes", extra)
			}
		})
	}
}

func TestUnescape(t *testing.T) {
	for in, want := range map[string]string{
		`a\n\r\t\b\f\"\\\/b`: "a\n\r\t\b\f\"\\/b",
		`\u0041\u00e9`:       "Aé",
		`\ud83d\ude00`:       "\U0001F600",
		`\ud83d x \ude00`:    `\ud83d x \ude00`,
		`\x \u12 \u12g4 \`:   `\x \u12 \u12g4 \`,
		`plain`:              `plain`,
	} {
		if got := unescape(in); got != want {
			t.Errorf("unescape(%q) = %q, want %q", in, got, want)
		}
	}
}
