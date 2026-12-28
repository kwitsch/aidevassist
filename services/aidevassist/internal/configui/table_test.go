package configui

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

func table(t *testing.T, width int, entries ...api.ConfigEntry) string {
	t.Helper()

	var b strings.Builder
	if err := Table(&b, &api.EffectiveConfig{Entries: entries}, width); err != nil {
		t.Fatal(err)
	}

	return b.String()
}

func TestTableColumns(t *testing.T) {
	got := table(t, 80,
		api.ConfigEntry{Key: "a.list", Value: []string{"one", "two"}, Source: "daemon", Class: "strict"},
		api.ConfigEntry{Key: "a.text", Value: "", Source: "default", Class: "strict"},
		api.ConfigEntry{Key: "b.none", Value: []string{}, Source: "project", Class: "tuning", Note: "clamped", Requested: int64(9)},
	)

	want := `KEY     VALUE    SOURCE   CLASS
a.list  one,two  daemon   strict
a.text  (empty)  default  strict

b.none  (none)   project  tuning
  note: clamped
  project asks: 9
`
	if got != want {
		t.Errorf("table =\n%s\nwant\n%s", got, want)
	}
}

func TestTableWrapsAListAtItsCommas(t *testing.T) {
	// KEY 3, SOURCE 7, CLASS 6 and three gaps leave 22 cells for the value at a width of 44.
	got := table(t, 44, api.ConfigEntry{Key: "a.b", Value: []string{"0123456789", "0123456789", "0123456789"}, Source: "default", Class: "strict"})

	want := `KEY  VALUE                   SOURCE   CLASS
a.b  0123456789,0123456789,  default  strict
     0123456789
`
	if got != want {
		t.Errorf("table =\n%s\nwant\n%s", got, want)
	}

	// An element longer than the column and a scalar wrap at the column width; nothing is lost.
	long := strings.Repeat("0123456789", 5)
	for _, value := range []any{long, []string{long}} {
		got := table(t, 44, api.ConfigEntry{Key: "a.b", Value: value, Source: "default", Class: "strict"})
		if joined := strings.Join(strings.Fields(got), ""); !strings.Contains(strings.Replace(joined, "defaultstrict", "", 1), long) {
			t.Errorf("%T: the value is not complete in\n%s", value, got)
		}
	}
}

func TestTableStacked(t *testing.T) {
	entry := api.ConfigEntry{Key: "explore.limits.search", Value: int64(4), Source: "default", Class: "strict"}

	if got, want := table(t, 40, entry), "KEY  SOURCE  CLASS\n  VALUE\nexplore.limits.search  default  strict\n  4\n"; got != want {
		t.Errorf("at 40 =\n%s\nwant\n%s", got, want)
	}

	if got, want := table(t, 30, entry), "KEY  SOURCE  CLASS\n  VALUE\nexplore.limits.search\n  default  strict\n  4\n"; got != want {
		t.Errorf("at 30 =\n%s\nwant\n%s", got, want)
	}
}

func TestTableQuotesWhatATerminalWouldInterpret(t *testing.T) {
	got := table(t, 200, api.ConfigEntry{
		Key: "a.b", Value: []string{"x\x1b[31m", "ok"}, Source: "project", Class: "policy",
		Note: "n\x07", Requested: "r\x1b]0;t\x07",
	})

	if strings.ContainsAny(got, "\x1b\x07") {
		t.Errorf("control characters reach the terminal: %q", got)
	}

	for _, want := range []string{`"x\x1b[31m",ok`, `note: "n\a"`, `project asks: "r\x1b]0;t\a"`} {
		if !strings.Contains(got, want) {
			t.Errorf("table lacks %s:\n%s", want, got)
		}
	}
}

func TestSafe(t *testing.T) {
	for in, want := range map[string]string{
		"plain text": "plain text", "ümläut": "ümläut", "a\nb": `"a\nb"`, "\xff": `"\xff"`, "a\u00a0b": `"a\u00a0b"`, "": "",
	} {
		if got := safe(in); got != want {
			t.Errorf("safe(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestNoTableLineIsWiderThanTheWidth(t *testing.T) {
	entries := []api.ConfigEntry{
		{Key: "a.b", Value: strings.Repeat("word ", 30), Source: "default", Class: "strict", Note: strings.Repeat("note ", 30)},
		{Key: "a.long.key.name.that.fills.a.line", Value: []string{strings.Repeat("x", 90), "日本語日本語日本語日本語日本語日本語", "c"}, Source: "project-untrusted", Class: "restrict", Requested: []string{strings.Repeat("y", 150)}},
		{Key: "a.c", Value: "v", Source: "default", Class: "strict", Note: strings.Repeat("n", 130)},
	}

	for _, width := range []int{20, 40, 60, 80, 120} {
		for line := range strings.SplitSeq(table(t, width, entries...), "\n") {
			alone := []string{entries[1].Key, "project-untrusted  restrict"}
			if ansi.StringWidth(line) > width && !slices.Contains(alone, strings.TrimSpace(line)) {
				t.Errorf("width %d: line of %d cells: %q", width, ansi.StringWidth(line), line)
			}
		}
	}
}

type brokenWriter struct{}

var errBroken = errors.New("broken pipe")

func (brokenWriter) Write([]byte) (int, error) { return 0, errBroken }

func TestTableReturnsTheWriteError(t *testing.T) {
	if err := Table(brokenWriter{}, &api.EffectiveConfig{}, 80); !errors.Is(err, errBroken) {
		t.Errorf("err = %v", err)
	}
}

func TestWordWrapStaysWithinTheWidthAndLosesNoRune(t *testing.T) {
	for _, prefix := range []string{"note: ", "", "a b "} {
		for _, suffix := range []string{"", " tail"} {
			for _, word := range []string{"/ab-", "a-", "word"} {
				for l := 1; l <= 129; l += 16 {
					s := prefix + strings.Repeat(word, l) + suffix
					for w := 2; w <= 60; w++ {
						lines := wordWrap(s, w)
						for _, line := range lines {
							if got := ansi.StringWidth(line); got > w {
								t.Fatalf("wordWrap(%q, %d): line of %d cells: %q", s, w, got, line)
							}
						}
						if got, want := strings.Join(strings.Fields(strings.Join(lines, "")), ""), strings.Join(strings.Fields(s), ""); got != want {
							t.Fatalf("wordWrap(%q, %d) lost runes: got %q", s, w, got)
						}
					}
				}
			}
		}
	}
}
