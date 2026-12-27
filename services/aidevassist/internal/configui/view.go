package configui

import (
	"fmt"
	"sort"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
)

const (
	minWidth    = 40
	minHeight   = 10
	headerLines = 2
	footerLines = 2
	// maxValueLines is how much of a value the detail pane shows.
	maxValueLines = 4
	// tagWidth holds the last column of a row: "required" is the longest entry.
	tagWidth = 8
	// alignedValue is the room for a value below which the values are no longer aligned.
	alignedValue = 10

	notice = "changes are written at once; comments in the file are not kept"
)

var keysLine = map[mode]string{
	modeList:      "enter edit  d reset  / search  q quit",
	modeSearch:    "enter keep the filter  esc clear it",
	modeChoice:    "up/down move  enter write  esc cancel",
	modeChecklist: "space toggle  enter write  esc cancel",
	modeText:      "enter write  esc cancel",
	modeConfirm:   "y confirms, any other key cancels",
}

var kindNames = map[config.Kind]string{
	config.KindString: "string", config.KindInt: "integer", config.KindFloat: "number",
	config.KindBool: "true or false", config.KindStrings: "list",
}

// keyColumn is the width of the longest name of the schema.
var keyColumn = func() int {
	width := 0
	for _, k := range config.Keys() {
		width = max(width, len(k.Name))
	}

	return width
}()

func (m Model) tooSmall() bool { return m.width < minWidth || m.height < minHeight }

// View implements tea.Model.
func (m Model) View() tea.View {
	if m.tooSmall() {
		v := tea.NewView(ansi.Truncate("terminal too small", m.width, ""))
		v.AltScreen = true

		return v
	}

	header, body, panel := m.layout()
	lines := make([]string, 0, m.height)

	if header {
		lines = append(lines, safe(m.path), notice)
	}

	lines = append(lines, m.body(body)...)
	inputLine := len(lines)
	lines = append(lines, panel...)

	last := shorten(m.message, func(s string) bool { return ansi.StringWidth(s) <= m.width })

	if m.mode == modeSearch {
		inputLine = len(lines) + 1
		last = m.input.View()
	}

	lines = append(lines, keysLine[m.mode], last)
	for i, line := range lines {
		lines[i] = ansi.Truncate(line, m.width, "…")
	}

	v := tea.NewView(strings.Join(lines, "\n"))
	v.AltScreen = true

	if m.mode == modeSearch || m.mode == modeText {
		if c := m.input.Cursor(); c != nil {
			c.Y = inputLine
			v.Cursor = c
		}
	}

	return v
}

// layout gives out the lines above the footer: how many the body gets, and the panel below it. The
// panel is the detail pane, or the active control, which may displace the header but not the cursor row.
func (m Model) layout() (header bool, body int, panel []string) {
	free := m.height - footerLines

	if m.mode == modeList || m.mode == modeSearch {
		free -= headerLines
		panel = m.detail()
		panel = panel[:min(len(panel), free/2)]

		return true, free - len(panel), panel
	}

	panel = m.control(free - 1)
	free -= len(panel)

	if free > headerLines {
		return true, free - headerLines, panel
	}

	return false, free, panel
}

// body returns the part of the list around the cursor, exactly height lines.
func (m Model) body(height int) []string {
	var lines []string

	group, at := "", 0

	for i, r := range m.visible() {
		if g := r.group(); g != group {
			group = g
			lines = append(lines, g)
		}

		if i == m.cursor {
			at = len(lines)
		}

		lines = append(lines, m.line(r, i == m.cursor))
	}

	if len(lines) == 0 {
		lines = append(lines, "no key matches the filter")
	}

	lines = window(lines, at, at+1, height)
	for len(lines) < height {
		lines = append(lines, "")
	}

	return lines
}

// window returns at most height lines with the lines from..to in their middle.
func window(lines []string, from, to, height int) []string {
	if len(lines) <= height {
		return lines
	}

	start := from - max(height-(to-from), 0)/2
	start = max(0, min(start, len(lines)-height))

	return lines[start : start+height]
}

// line renders one row. When it is too narrow the value gives way first, then the name.
func (m Model) line(r row, active bool) string {
	marker := "  "
	if active {
		marker = "> "
	}

	tag := config.SourceDefault

	switch {
	case r.problem != "":
		tag = "invalid"
	case r.missing:
		tag = "required"
	case r.set:
		tag = config.SourceDaemon
	}

	room := m.width - len(marker) - len(gap) - tagWidth
	name := ansi.Truncate(safe(r.name), room, "…")

	column := ansi.StringWidth(name)
	if room-keyColumn-len(gap) >= alignedValue {
		column = max(column, keyColumn)
	}

	text := pad(name, column)
	if space := room - column - len(gap); r.known && space > 0 {
		text += gap + ansi.Truncate(inline(r.value), space, "…")
	}

	return marker + pad(text, room) + gap + tag
}

// detail describes the current key.
func (m Model) detail() []string {
	r, ok := m.current()
	if !ok {
		return nil
	}

	var lines []string

	add := func(label, text string) { lines = append(lines, wordWrap(label+": "+text, m.width)...) }

	if r.problem != "" {
		add("rejected", safe(r.problem))
	}

	if !r.known {
		return lines
	}

	value := hardWrap("value: "+inline(r.value), m.width)
	if len(value) > maxValueLines {
		value = value[:maxValueLines]
		value[maxValueLines-1] = ansi.Truncate(value[maxValueLines-1], m.width-1, "") + "…"
	}

	lines = append(lines, value...)

	add("type", kindNames[r.key.Kind])
	add("default", inline(r.key.Default))
	add("class", string(r.key.Class))

	if r.key.Min != 0 || r.key.Max != 0 {
		add("range", fmt.Sprintf("%d..%d", r.key.Min, r.key.Max))
	}

	if len(r.key.Enum) > 0 {
		add("allowed", strings.Join(r.key.Enum, ", "))
	}

	return lines
}

// shorten returns s, or s with as little as possible of its middle replaced by "…" so that fits
// accepts it: the start and the end of an error stay readable.
func shorten(s string, fits func(string) bool) string {
	if fits(s) {
		return s
	}

	runes := []rune(s)
	middle := func(keep int) string {
		head := (keep + 1) / 2

		return string(runes[:head]) + "…" + string(runes[len(runes)-(keep-head):])
	}

	return middle(sort.Search(len(runes), func(n int) bool { return !fits(middle(n + 1)) }))
}
