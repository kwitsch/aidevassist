package configui

import (
	"fmt"

	"github.com/charmbracelet/x/ansi"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
)

const (
	externalMark = "sends data outside this machine and Claude"
	opencodeRun  = "opencode_run"
)

// external reports whether a value sends data to a recipient other than this machine and Claude.
// The schema lists external values only for policy keys, where a project file needs trust for them;
// the strict keys that send data too are named here.
func external(k config.Key, value string) bool {
	if k.IsExternal(value) {
		return true
	}

	switch k.Name {
	case "advise.backend":
		return value == "external" || value == opencodeRun
	case "advise.fallback", "loop.fallback", "decide.backend", "decide.fallback":
		return value == opencodeRun
	}

	return false
}

// mark is the text behind an external value. For opencode_run it names the model of the key's group,
// or the key of that model while the model is not set.
func (m Model) mark(k config.Key, value string) string {
	if value != opencodeRun {
		return externalMark
	}

	group := groupOf(k.Name)
	if group != "decide" && group != "advise" {
		group = "loop"
	}

	name := group + ".opencode_run.model"

	for _, r := range m.rows {
		if model, _ := r.value.(string); r.name == name && model != "" {
			return externalMark + ": " + model
		}
	}

	return externalMark + ": " + name
}

// control returns the lines of the active control, at most space.
func (m Model) control(space int) []string {
	switch m.mode {
	case modeText:
		lines := []string{m.input.View()}
		if m.refusal != "" {
			lines = append(lines, shortenLines(m.refusal, m.width, space-1)...)
		}

		return lines
	case modeConfirm:
		return m.asked.lines(m.width, space)
	default:
		return m.options(space)
	}
}

// shortenLines wraps s to at most height lines; the middle of a longer text gives way.
func shortenLines(s string, width, height int) []string {
	return wordWrap(shorten(s, func(s string) bool { return len(wordWrap(s, width)) <= height }), width)
}

// options renders a choice list or checklist, scrolled to the active option.
func (m Model) options(space int) []string {
	r, _ := m.current()

	var lines []string

	from, to := 0, 0

	for i, value := range r.key.Enum {
		block := m.option(r.key, i, value)
		if i == m.active {
			from, to = len(lines), len(lines)+len(block)
		}

		lines = append(lines, block...)
	}

	return window(lines, from, to, space)
}

func (m Model) option(k config.Key, i int, value string) []string {
	text := "  "
	if i == m.active {
		text = "> "
	}

	if m.mode == modeChecklist {
		if m.checked[i] {
			text += "[x] "
		} else {
			text += "[ ] "
		}
	}

	text += value

	if !external(k, value) {
		return []string{text}
	}

	mark := m.mark(k, value)

	if marked := text + gap + mark; ansi.StringWidth(marked) <= m.width {
		return []string{marked}
	}

	return append([]string{text}, indented(indented(wordWrap(mark, m.width-2*len(gap))))...)
}

// lines renders the question. Its fixed text takes at most 5 lines at 40 columns; the names share
// what is left of height, at least one line for each kind.
func (q question) lines(width, height int) []string {
	type part struct {
		text  string
		names []string
	}

	var parts []part

	if q.replaces {
		parts = append(parts, part{text: "The whole list in the file is replaced. Its patterns, the good ones included, are neither shown nor compared."})
	}

	if q.lifts {
		parts = append(parts, part{text: "Removing it may lift a restriction."})
	}

	if len(q.dropped) > 0 {
		parts = append(parts, part{"The new list drops these patterns:", q.dropped})
	}

	if len(q.below) > 0 {
		parts = append(parts, part{"This may remove these unknown keys:", q.below})
	}

	parts = append(parts, part{text: "Continue?"})

	free, kinds := height, 0

	for _, p := range parts {
		free -= len(wordWrap(p.text, width))

		if len(p.names) > 0 {
			kinds++
		}
	}

	var lines []string

	for _, p := range parts {
		lines = append(lines, wordWrap(p.text, width)...)

		if len(p.names) == 0 {
			continue
		}

		kinds--

		names := nameLines(p.names, width-len(gap), max(free-kinds, 1))
		free -= len(names)
		lines = append(lines, indented(names)...)
	}

	return lines
}

// nameLines lists as many names as fit into height lines, at least the first, and counts the rest.
func nameLines(names []string, width, height int) []string {
	shown := showAll(names)

	for n := len(shown); n > 0; n-- {
		items := append([]string{}, shown[:n]...)
		if rest := len(shown) - n; rest > 0 {
			items[n-1] += fmt.Sprintf(" and %d more", rest)
		}

		if lines := wrapList(items, width); len(lines) <= height {
			return lines
		}
	}

	more := ""
	if rest := len(shown) - 1; rest > 0 {
		more = fmt.Sprintf(" and %d more", rest)
	}

	return []string{ansi.Truncate(shown[0], width-len(more), "…") + more}
}
