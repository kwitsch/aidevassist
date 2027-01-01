package configui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
)

// open returns the editor of a file with this content; without content there is no file.
func open(t *testing.T, content string) (Model, string) {
	t.Helper()

	path := filepath.Join(t.TempDir(), "config.toml")
	if content != "" {
		write(t, path, content)
	}

	m, err := NewModel(path)
	if err != nil {
		t.Fatal(err)
	}

	fits(t, m)

	return m, path
}

func write(t *testing.T, path, content string) {
	t.Helper()

	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// key is the message of a named key; any other name is typed text.
func key(name string) tea.KeyPressMsg {
	codes := map[string]rune{
		"enter": tea.KeyEnter, "esc": tea.KeyEscape, "up": tea.KeyUp, "down": tea.KeyDown,
		"pgup": tea.KeyPgUp, "pgdown": tea.KeyPgDown, "home": tea.KeyHome, "end": tea.KeyEnd,
		"left": tea.KeyLeft,
	}

	if code, ok := codes[name]; ok {
		return tea.KeyPressMsg{Code: code}
	}

	if name == "space" {
		return tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}
	}

	if letter, ok := strings.CutPrefix(name, "ctrl+"); ok {
		return tea.KeyPressMsg{Code: []rune(letter)[0], Mod: tea.ModCtrl}
	}

	return tea.KeyPressMsg{Code: []rune(name)[0], Text: name}
}

func update(t *testing.T, m Model, msg tea.Msg) (Model, tea.Cmd) {
	t.Helper()

	next, cmd := m.Update(msg)
	m = next.(Model)
	fits(t, m)

	return m, cmd
}

// send presses the keys one after the other and checks the size of every view.
func send(t *testing.T, m Model, keys ...string) Model {
	t.Helper()

	for _, name := range keys {
		m, _ = update(t, m, key(name))
	}

	return m
}

func resize(t *testing.T, m Model, width, height int) Model {
	t.Helper()

	m, _ = update(t, m, tea.WindowSizeMsg{Width: width, Height: height})

	return m
}

// fits checks what holds for every view: the size, the alternate screen and no control character but the line break.
func fits(t *testing.T, m Model) {
	t.Helper()

	v := m.View()
	if !v.AltScreen {
		t.Fatal("the view does not use the alternate screen")
	}

	if strings.ContainsFunc(v.Content, func(r rune) bool { return r != '\n' && unicode.IsControl(r) }) {
		t.Fatalf("the view holds a control character: %q", v.Content)
	}

	lines := strings.Split(v.Content, "\n")
	if len(lines) > m.height {
		t.Fatalf("mode %d: %d lines in a window of %d:\n%s", m.mode, len(lines), m.height, v.Content)
	}

	for _, line := range lines {
		if ansi.StringWidth(line) > m.width {
			t.Fatalf("mode %d: %d cells in a window of %d: %q", m.mode, ansi.StringWidth(line), m.width, line)
		}
	}
}

// goTo puts the cursor on a key.
func goTo(t *testing.T, m Model, name string) Model {
	t.Helper()

	m = m.at(name)
	if r, ok := m.current(); !ok || r.name != name {
		t.Fatalf("no row %s", name)
	}

	return m
}

func content(m Model) string { return m.View().Content }

// cursorRow returns the line of the view that holds the cursor marker and the name.
func cursorRow(t *testing.T, m Model) string {
	t.Helper()

	r, ok := m.current()
	if !ok {
		t.Fatal("no current row")
	}

	for line := range strings.SplitSeq(content(m), "\n") {
		if strings.HasPrefix(line, "> "+r.name[:min(len(r.name), 10)]) {
			return line
		}
	}

	t.Fatalf("the row of %s is not visible:\n%s", r.name, content(m))

	return ""
}

func quits(cmd tea.Cmd) bool {
	if cmd == nil {
		return false
	}

	_, ok := cmd().(tea.QuitMsg)

	return ok
}

func TestTheViewListsEveryKeyInItsGroup(t *testing.T) {
	m, path := open(t, "[explore]\nmax_lenses = 99\ntokens_per_lens = 400\n[nope]\nx = 1\n")

	if m.width != 80 || m.height != 24 {
		t.Errorf("size before the first message: %dx%d", m.width, m.height)
	}

	if m.Rejected() != 2 {
		t.Errorf("Rejected() = %d, want 2", m.Rejected())
	}

	first := content(m)
	if !strings.Contains(first, "changes are written at once; comments in the file are not kept") || !strings.HasPrefix(first, ansi.Truncate(path, 80, "…")) {
		t.Errorf("header of\n%s", first)
	}

	m = resize(t, m, 100, 300)
	view := content(m)

	for _, k := range config.Keys() {
		if !strings.Contains(view, " "+k.Name+" ") {
			t.Errorf("the view lacks %s", k.Name)
		}
	}

	for _, want := range []string{"\ndecide\n", "\nexplore\n", "\nunknown\n"} {
		if !strings.Contains(strings.ReplaceAll(view, " \n", "\n"), want) {
			t.Errorf("no heading %q", want)
		}
	}

	for name, tag := range map[string]string{
		"decide.url": "required", "decide.model": "default", "explore.tokens_per_lens": "daemon", "explore.max_lenses": "invalid", "nope.x": "invalid",
	} {
		if row := strings.TrimRight(cursorRow(t, goTo(t, m, name)), " "); !strings.HasSuffix(row, tag) {
			t.Errorf("%s: %q, want %s", name, row, tag)
		}
	}
}

func TestNewModelReturnsTheErrorOfTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	write(t, path, "[decide\n")

	_, _, want := config.LoadLenient(path)
	if _, err := NewModel(path); err == nil || err.Error() != want.Error() {
		t.Errorf("err = %v, want %v", err, want)
	}
}

func TestNavigation(t *testing.T) {
	m, _ := open(t, "")
	m = resize(t, m, 40, 10)

	last := config.Keys()[len(config.Keys())-1].Name

	steps := []struct{ key, want string }{
		{"up", "decide.backend"},
		{"down", "decide.url"},
		{"j", "decide.model"},
		{"k", "decide.url"},
		{"end", last},
		{"down", last},
		{"home", "decide.backend"},
	}

	for _, s := range steps {
		m = send(t, m, s.key)
		if r, _ := m.current(); r.name != s.want {
			t.Fatalf("after %s: %s, want %s", s.key, r.name, s.want)
		}

		cursorRow(t, m)
	}

	for range config.Keys() {
		m = send(t, m, "pgdown")
		cursorRow(t, m)
	}

	if r, _ := m.current(); r.name != last {
		t.Errorf("pgdown ends at %s", r.name)
	}

	if r, _ := send(t, m, "pgup").current(); r.name == last {
		t.Error("pgup does not move")
	}
}

func TestSearch(t *testing.T) {
	m, _ := open(t, "")
	m = send(t, m, "/", "MAX_BUD")

	if got := len(m.visible()); got != 4 {
		t.Fatalf("%d rows match, want the two budgets of loop and the two of advise", got)
	}

	m = send(t, m, "down")
	if r, _ := m.current(); r.name != "loop.opencode_run.max_budget_usd" {
		t.Errorf("down in the search: %s", r.name)
	}

	m = send(t, m, "enter")
	if m.mode != modeList || len(m.visible()) != 4 {
		t.Errorf("enter keeps the filter: mode %d, %d rows", m.mode, len(m.visible()))
	}

	next, cmd := update(t, m, key("esc"))
	if quits(cmd) || len(next.visible()) != len(config.Keys()) {
		t.Errorf("esc clears the filter: %d rows", len(next.visible()))
	}

	if r, _ := next.current(); r.name != "loop.opencode_run.max_budget_usd" {
		t.Errorf("the cursor left its key: %s", r.name)
	}

	m = send(t, m, "/", "esc")
	if m.mode != modeList || m.filter != "" {
		t.Errorf("esc in the search: mode %d, filter %q", m.mode, m.filter)
	}

	m = send(t, m, "/")
	m, _ = update(t, m, tea.PasteMsg{Content: "egress"})

	// decide.egress, egress.tracked_only, egress.scan_secrets
	if got := len(m.visible()); got != 3 {
		t.Errorf("a pasted filter matches %d rows, want 3", got)
	}

	m = send(t, m, "zzz", "enter", "enter", "down", "pgdown")
	if len(m.visible()) != 0 {
		t.Errorf("%d rows match", len(m.visible()))
	}
}

func TestQuit(t *testing.T) {
	m, _ := open(t, "")

	for _, name := range []string{"q", "esc", "ctrl+c"} {
		if _, cmd := update(t, m, key(name)); !quits(cmd) {
			t.Errorf("%s does not quit", name)
		}
	}

	search := send(t, m, "/")
	if _, cmd := update(t, search, key("ctrl+c")); !quits(cmd) {
		t.Error("ctrl+c does not quit the search")
	}

	if _, cmd := update(t, search, key("q")); quits(cmd) {
		t.Error("q quits the search")
	}
}

func TestSmallWindow(t *testing.T) {
	m, _ := open(t, "")

	for _, size := range [][2]int{{39, 24}, {80, 9}, {5, 1}} {
		small := resize(t, m, size[0], size[1])
		if got := content(small); got != ansi.Truncate("terminal too small", size[0], "") {
			t.Errorf("%v: %q", size, got)
		}

		if after := send(t, small, "down", "/"); after.cursor != 0 || after.mode != modeList {
			t.Errorf("%v: input is not ignored", size)
		}

		for _, name := range []string{"q", "ctrl+c"} {
			if _, cmd := update(t, small, key(name)); !quits(cmd) {
				t.Errorf("%v: %s does not quit", size, name)
			}
		}
	}

	// q quits in every mode while the window is too small.
	search := resize(t, send(t, m, "/"), 30, 5)
	if _, cmd := update(t, search, key("q")); !quits(cmd) {
		t.Error("q does not quit a search in a small window")
	}
}

func TestDetail(t *testing.T) {
	m, _ := open(t, "[explore]\nmax_lenses = 99\n[llm]\nmodels = [\""+strings.Repeat("m", 500)+"\"]\n")

	lines := goTo(t, m, "explore.max_lenses").detail()
	want := []string{"rejected: 99 is outside 1..12", "value: 12", "type: integer", "default: 12", "class: strict", "range: 1..12"}

	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Errorf("detail = %q, want %q", lines, want)
	}

	if lines := goTo(t, m, "loop.backend").detail(); lines[len(lines)-1] != "allowed: claude_p, external, route, opencode_run" {
		t.Errorf("detail of an enum = %q", lines)
	}

	lines = goTo(t, m, "llm.models").detail()
	if len(lines) != 7 || !strings.HasSuffix(lines[3], "…") || lines[4] != "type: list" {
		t.Errorf("a long value is cut to 4 lines: %q", lines)
	}

	// The pane takes at most half of the height left after header and footer.
	small := resize(t, goTo(t, m, "explore.max_lenses"), 40, 10)
	if _, body, panel := small.layout(); body != 3 || len(panel) != 3 {
		t.Errorf("at 40x10: body %d, detail %d", body, len(panel))
	}
}

func TestShorten(t *testing.T) {
	within := func(width int) func(string) bool {
		return func(s string) bool { return ansi.StringWidth(s) <= width }
	}

	for _, c := range []struct {
		width int
		want  string
	}{{10, "0123456789"}, {9, "0123…6789"}, {4, "01…9"}, {1, "…"}} {
		if got := shorten("0123456789", within(c.width)); got != c.want {
			t.Errorf("width %d: %q, want %q", c.width, got, c.want)
		}
	}
}

func TestControlCharactersOfTheFileAreNotShown(t *testing.T) {
	m, _ := open(t, "[decide]\nmodel = \"a\\u001bb\"\n[data_classes]\nc2 = [\"p\\u001bq\"]\nc3 = [\"mine\"]\n\"c3.x\\u001by\" = 1\n[nope]\n\"k\\u001bl\" = 1\n")

	for _, size := range [][2]int{{80, 24}, {40, 10}} {
		walk := resize(t, m, size[0], size[1])

		// send checks every view on the way.
		for range walk.rows {
			walk = send(t, walk, "down")
		}

		for _, r := range walk.rows {
			send(t, goTo(t, walk, r.name), "enter")
		}

		for name, keys := range map[string][]string{
			"data_classes.c2": {"d"}, "data_classes.c3": {"d"},
		} {
			asked := send(t, goTo(t, walk, name), keys...)
			if asked.mode != modeConfirm {
				t.Errorf("%s: mode %d", name, asked.mode)
			}
		}

		says(t, send(t, goTo(t, walk, "data_classes.c3"), "d"), `x\x1by`)
	}
}

// Wide characters typed in the middle of a long text widen the part the field shows, which keeps
// its bounds because the cursor stays inside: the field has to scroll again.
func TestWideCharactersKeepTheCursorVisible(t *testing.T) {
	m, _ := open(t, "")
	m = resize(t, goTo(t, m, "decide.model"), 40, 10)
	m = send(t, m, "enter", "ctrl+u", strings.Repeat("a", 60)+"end")

	for range 10 {
		m = send(t, m, "left")
	}

	for range 30 {
		m = send(t, m, "界")

		v := m.View()

		var line string
		for l := range strings.SplitSeq(v.Content, "\n") {
			if strings.HasPrefix(l, "> ") && strings.Contains(l, "界") {
				line = l
			}
		}

		if line == "" || strings.HasSuffix(line, "…") {
			t.Fatalf("the input line is cut: %q", v.Content)
		}

		if v.Cursor == nil || v.Cursor.X >= 40 {
			t.Fatalf("cursor = %+v", v.Cursor)
		}

		if before := ansi.Truncate(line, v.Cursor.X, ""); !strings.HasSuffix(before, "界") {
			t.Fatalf("the cursor at %d is not behind the typed character: %q", v.Cursor.X, line)
		}
	}
}
