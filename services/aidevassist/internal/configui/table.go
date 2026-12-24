package configui

import (
	"io"
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

// minValueWidth is the narrowest value column; below it the table is stacked.
const minValueWidth = 20

// Table writes the effective configuration for a reader. No line is wider than width unless a key
// alone, or a source and a class alone, are.
func Table(w io.Writer, eff *api.EffectiveConfig, width int) error {
	keyWidth, valueWidth, sourceWidth, classWidth := len("KEY"), len("VALUE"), len("SOURCE"), len("CLASS")

	for _, e := range eff.Entries {
		keyWidth = max(keyWidth, ansi.StringWidth(safe(e.Key)))
		valueWidth = max(valueWidth, ansi.StringWidth(inline(e.Value)))
		sourceWidth = max(sourceWidth, ansi.StringWidth(safe(e.Source)))
		classWidth = max(classWidth, ansi.StringWidth(safe(e.Class)))
	}

	room := width - keyWidth - sourceWidth - classWidth - 3*len(gap)
	stacked := room < minValueWidth

	valueWidth = min(valueWidth, room)
	if stacked {
		valueWidth = width - len(gap)
	}

	row := func(key string, value []string, source, class string) []string {
		if stacked {
			return stackedRow(key, value, source, class, width)
		}

		lines := []string{pad(key, keyWidth) + gap + pad(value[0], valueWidth) + gap + pad(source, sourceWidth) + gap + class}
		for _, part := range value[1:] {
			lines = append(lines, strings.Repeat(" ", keyWidth)+gap+part)
		}

		return lines
	}

	lines := row("KEY", []string{"VALUE"}, "SOURCE", "CLASS")

	for i, e := range eff.Entries {
		if i > 0 && groupOf(e.Key) != groupOf(eff.Entries[i-1].Key) {
			lines = append(lines, "")
		}

		lines = append(lines, row(safe(e.Key), valueLines(e.Value, valueWidth), safe(e.Source), safe(e.Class))...)

		if e.Note != "" {
			lines = append(lines, indented(wordWrap("note: "+safe(e.Note), width-len(gap)))...)
		}

		if e.Requested != nil {
			lines = append(lines, indented(hardWrap("project asks: "+inline(e.Requested), width-len(gap)))...)
		}
	}

	_, err := io.WriteString(w, strings.Join(lines, "\n")+"\n")

	return err
}

// stackedRow puts the value below its key, and source and class too when they do not fit beside it.
func stackedRow(key string, value []string, source, class string, width int) []string {
	lines := []string{key + gap + source + gap + class}
	if ansi.StringWidth(lines[0]) > width {
		lines = []string{key, gap + source + gap + class}
	}

	return append(lines, indented(value)...)
}

func indented(lines []string) []string {
	out := make([]string, len(lines))
	for i, line := range lines {
		out[i] = gap + line
	}

	return out
}
