package configui

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
)

func read(t *testing.T, path string) string {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return ""
		}

		t.Fatal(err)
	}

	return string(data)
}

// stored fails unless the file sets the key to want.
func stored(t *testing.T, path, name string, want any) {
	t.Helper()

	cfg, _, err := config.LoadLenient(path)
	if err != nil {
		t.Fatal(err)
	}

	if !cfg.IsSet(name) || !reflect.DeepEqual(cfg.Get(name), want) {
		t.Errorf("%s = %v (set: %v), want %v", name, cfg.Get(name), cfg.IsSet(name), want)
	}
}

// says fails unless the view shows the text; line breaks count as spaces.
func says(t *testing.T, m Model, want string) {
	t.Helper()

	if !strings.Contains(strings.Join(strings.Fields(content(m)), " "), want) {
		t.Errorf("the view lacks %q:\n%s", want, content(m))
	}
}

func TestBool(t *testing.T) {
	m, path := open(t, "")
	m = send(t, goTo(t, m, "advise.subagents"), "enter")
	stored(t, path, "advise.subagents", true)

	if !m.Changed() {
		t.Error("Changed() is false after a write")
	}

	send(t, m, "space")
	stored(t, path, "advise.subagents", false)
}

func TestARejectedBoolIsNotNegated(t *testing.T) {
	for _, name := range []string{"enter", "space"} {
		m, path := open(t, "[egress]\nscan_secrets = \"yes\"\n")
		m = goTo(t, m, "egress.scan_secrets")

		if m.Rejected() != 1 || m.Changed() {
			t.Errorf("before: Rejected() %d, Changed() %v", m.Rejected(), m.Changed())
		}

		m = send(t, m, name)
		stored(t, path, "egress.scan_secrets", true)

		if m.Rejected() != 0 || !m.Changed() {
			t.Errorf("after: Rejected() %d, Changed() %v", m.Rejected(), m.Changed())
		}

		send(t, m, name)
		stored(t, path, "egress.scan_secrets", false)
	}
}

func TestChoiceWritesOnlyTheChosenValue(t *testing.T) {
	m, path := open(t, "")
	m = send(t, goTo(t, m, "advise.mode"), "enter", "down", "down")

	if read(t, path) != "" {
		t.Error("moving the cursor writes")
	}

	send(t, m, "up", "enter")
	stored(t, path, "advise.mode", "brief")
}

func TestChecklist(t *testing.T) {
	m, path := open(t, "")
	m = goTo(t, m, "loop.project_may_set")

	m = send(t, m, "enter", "space", "enter")
	stored(t, path, "loop.project_may_set", []string{"external", "route"})

	// Checked again, the value comes back in the order of the enum.
	m = send(t, m, "enter", "space", "enter")
	stored(t, path, "loop.project_may_set", []string{"claude_p", "external", "route"})

	send(t, m, "enter", "space", "down", "space", "down", "space", "enter")
	stored(t, path, "loop.project_may_set", []string{})
}

func TestText(t *testing.T) {
	m, path := open(t, "")

	m = send(t, goTo(t, m, "explore.max_lenses"), "enter", "ctrl+u", "7", "enter")
	stored(t, path, "explore.max_lenses", int64(7))

	m = send(t, goTo(t, m, "llm.models"), "enter")
	m, _ = update(t, m, tea.PasteMsg{Content: "one, two"})
	m = send(t, m, "enter")
	stored(t, path, "llm.models", []string{"one", "two"})

	send(t, goTo(t, m, "gates.accept"), "enter", "ctrl+u", "0.9", "enter")
	stored(t, path, "gates.accept", 0.9)
}

func TestARefusedInputStaysOpen(t *testing.T) {
	cases := []struct{ key, input, want string }{
		{"explore.max_lenses", "99", "explore.max_lenses: 99 is outside 1..12"},
		{"explore.max_lenses", "many", "explore.max_lenses: expected an integer"},
		{"gates.accept", "x", "gates.accept: expected a number"},
		{"gates.accept", "2", "gates.accept: must be between 0 and 1"},
		{"decide.url", "ftp://user:" + "hunter2@h", "decide.url: not an http(s) URL"},
		{"data_classes.c2", "a?b", "? is not supported"},
	}

	for _, size := range [][2]int{{80, 24}, {40, 10}} {
		for _, c := range cases {
			m, path := open(t, "[gates]\nreject = 0.1\n")
			before := read(t, path)
			m = resize(t, goTo(t, m, c.key), size[0], size[1])
			m = send(t, m, "enter", "ctrl+u", c.input, "enter")

			if m.mode != modeText || m.Changed() || read(t, path) != before {
				t.Errorf("%s = %s: mode %d, file %q", c.key, c.input, m.mode, read(t, path))
			}

			says(t, m, c.want)
			says(t, m, "> "+c.input)

			if strings.Contains(m.refusal, "hunter2") {
				t.Errorf("the reason holds the URL: %s", m.refusal)
			}

			if m = send(t, m, "esc"); m.mode != modeList || read(t, path) != before {
				t.Errorf("esc: mode %d", m.mode)
			}
		}
	}
}

func TestALongReasonKeepsItsStartAndEnd(t *testing.T) {
	m, _ := open(t, "")
	m = resize(t, goTo(t, m, "explore.max_lenses"), 40, 10)
	m = send(t, m, "enter", strings.Repeat("x", 600)+"end", "enter")

	says(t, m, "explore.max_lenses: expected an integer")
	says(t, m, `end"`)
	says(t, m, "…")
}

func TestEnterWithoutAChange(t *testing.T) {
	// Valid keys, set in the file and default: nothing is written.
	file := "[decide]\nurl = \"http://d:1\"\n[advise]\nmode = \"brief\"\n[loop]\nproject_may_set = [\"route\", \"claude_p\"]\n[explore]\nmax_lenses = 3\n"

	for _, name := range []string{
		"decide.url", "explore.max_lenses", "decide.model", "llm.models", "data_classes.c3",
		"advise.mode", "loop.backend", "loop.project_may_set",
	} {
		m, path := open(t, file)
		m = send(t, goTo(t, m, name), "enter", "enter")

		if m.mode != modeList || m.Changed() || read(t, path) != file {
			t.Errorf("%s: mode %d, changed %v", name, m.mode, m.Changed())
		}
	}

	m, path := open(t, "")
	if send(t, goTo(t, m, "loop.project_may_set"), "enter", "enter").Changed() || read(t, path) != "" {
		t.Error("the default checklist was written")
	}
}

func TestEnterWritesAMissingKey(t *testing.T) {
	m, path := open(t, "")
	send(t, goTo(t, m, "decide.url"), "enter", "enter")
	stored(t, path, "decide.url", "http://127.0.0.1:8080")
}

func TestEnterWritesARejectedKey(t *testing.T) {
	// Another key stays rejected meanwhile.
	m, path := open(t, "[explore]\nmax_lenses = 99\n[loop]\nbackend = \"nope\"\nproject_may_set = [\"nope\"]\n[advise]\nmode = 3\n")

	m = send(t, goTo(t, m, "explore.max_lenses"), "enter", "enter")
	stored(t, path, "explore.max_lenses", int64(12))

	m = send(t, goTo(t, m, "loop.backend"), "enter", "enter")
	stored(t, path, "loop.backend", "claude_p")

	m = send(t, goTo(t, m, "loop.project_may_set"), "enter", "enter")
	stored(t, path, "loop.project_may_set", []string{"claude_p", "external", "route"})

	if m.Rejected() != 1 {
		t.Errorf("Rejected() = %d, want 1", m.Rejected())
	}
}

func TestCtrlCQuitsEveryMode(t *testing.T) {
	m, path := open(t, "[data_classes]\nc2 = [\"a\"]\n")
	before := read(t, path)

	for want, m := range map[mode]Model{
		modeSearch:    send(t, m, "/"),
		modeText:      send(t, goTo(t, m, "decide.model"), "enter", "x"),
		modeChoice:    send(t, goTo(t, m, "advise.mode"), "enter", "down"),
		modeChecklist: send(t, goTo(t, m, "loop.project_may_set"), "enter", "space"),
		modeConfirm:   send(t, goTo(t, m, "data_classes.c2"), "d"),
	} {
		if m.mode != want {
			t.Errorf("mode %d, want %d", m.mode, want)
		}

		if _, cmd := update(t, m, key("ctrl+c")); !quits(cmd) || read(t, path) != before {
			t.Errorf("mode %d: ctrl+c does not quit without a change", want)
		}
	}
}

func TestReset(t *testing.T) {
	m, path := open(t, "[explore]\nmax_lenses = 99\ntokens_per_lens = 400\n[nope]\nx = 1\n")

	m = send(t, goTo(t, m, "decide.model"), "d")
	if m.Changed() {
		t.Error("d on a key that is not in the file writes")
	}

	says(t, m, "not set in the file")

	m = goTo(t, m, "nope.x")
	if send(t, m, "enter", "space").Changed() {
		t.Error("enter on an unknown key writes")
	}

	m = send(t, m, "d")
	m = send(t, goTo(t, m, "explore.max_lenses"), "d")
	m = send(t, goTo(t, m, "explore.tokens_per_lens"), "d")

	if m.Rejected() != 0 || strings.TrimSpace(read(t, path)) != "" {
		t.Errorf("Rejected() %d, file %q", m.Rejected(), read(t, path))
	}
}

func TestDataClassQuestions(t *testing.T) {
	cases := map[string]struct {
		file, key string
		keys      []string
		want      []string
	}{
		"an edit that drops patterns": {
			"[data_classes]\nc2 = [\"docs/**\", \"keep\", \"b.txt\"]\n", "data_classes.c2",
			[]string{"enter", "ctrl+u", "keep, new", "enter"}, []string{"drops these patterns", "docs/**,b.txt"},
		},
		"a reset that drops patterns": {
			"[data_classes]\nc3 = [\"mine\"]\n", "data_classes.c3", []string{"d"}, []string{"drops these patterns", "mine"},
		},
		"an edit of a rejected key": {
			"[data_classes]\nc2 = [\"good\", \"b?d\"]\n", "data_classes.c2",
			[]string{"enter", "x", "enter"}, []string{"The whole list in the file is replaced.", "the good ones included", "neither shown nor compared"},
		},
		"removal of a rejected key": {
			"[data_classes]\nc2 = [\"b?d\"]\n", "data_classes.c2", []string{"d"}, []string{"may lift a restriction"},
		},
		"removal of an unknown key": {
			"[data_classes]\nc4 = [\"x\"]\n", "data_classes.c4", []string{"d"}, []string{"may lift a restriction"},
		},
		"removal of an unknown key with a control character": {
			"[data_classes]\n\"c\\t4\" = [\"x\"]\n", `"data_classes.c\t4"`, []string{"d"}, []string{"may lift a restriction"},
		},
		"removal of data_classes itself": {
			"data_classes = 3\n", "data_classes", []string{"d"}, []string{"may lift a restriction"},
		},
		"an edit with an unknown key below": {
			"[data_classes.c2]\nx = 1\n", "data_classes.c2", []string{"enter", "new", "enter"}, []string{"may remove", "data_classes.c2.x"},
		},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			for _, size := range [][2]int{{80, 24}, {40, 10}} {
				m, path := open(t, c.file)
				m = send(t, resize(t, goTo(t, m, c.key), size[0], size[1]), c.keys...)

				if m.mode != modeConfirm || read(t, path) != c.file {
					t.Fatalf("mode %d, file %q", m.mode, read(t, path))
				}

				for _, want := range append(c.want, "y confirms, any other key cancels") {
					says(t, m, want)
				}

				if canceled := send(t, m, "n"); canceled.mode != modeList || canceled.Changed() || read(t, path) != c.file {
					t.Errorf("n: mode %d, file %q", canceled.mode, read(t, path))
				}

				if done := send(t, m, "y"); done.mode != modeList || !done.Changed() || read(t, path) == c.file {
					t.Errorf("y: mode %d, message %q, file %q", done.mode, done.message, read(t, path))
				}
			}
		})
	}
}

func TestNoQuestion(t *testing.T) {
	m, path := open(t, "[data_classes]\nc2 = [\"a\"]\n")

	m = send(t, goTo(t, m, "data_classes.c2"), "enter", ",b", "enter")
	stored(t, path, "data_classes.c2", []string{"a", "b"})

	m = send(t, goTo(t, m, "decide.model"), "enter", "x", "enter", "d")
	if m.mode != modeList {
		t.Errorf("a key outside data_classes asks: mode %d", m.mode)
	}
}

func TestAQuestionCountsTheNamesItCannotShow(t *testing.T) {
	patterns := make([]string, 60)
	for i := range patterns {
		patterns[i] = fmt.Sprintf("%q", fmt.Sprintf("directory-%02d/**", i))
	}

	m, _ := open(t, "[data_classes]\nc3 = ["+strings.Join(patterns, ", ")+"]\n\"c3.x\" = 1\n")
	m = send(t, resize(t, goTo(t, m, "data_classes.c3"), 40, 10), "d")

	says(t, m, "directory-00/**")
	says(t, m, " more")
	says(t, m, "data_classes.c3.x")
	says(t, m, "y confirms, any other key cancels")

	// The fixed text takes at most 5 lines at 40 columns, with every combination of reasons.
	for _, q := range []question{
		{replaces: true, below: []string{"n"}}, {lifts: true, below: []string{"n"}}, {dropped: []string{"n"}, below: []string{"n"}},
	} {
		names := min(len(q.dropped), 1) + min(len(q.below), 1)
		if lines := q.lines(40, 7); len(lines)-names > 5 || len(lines) > 7 {
			t.Errorf("%d lines: %q", len(lines), lines)
		}
	}

	if got := nameLines([]string{strings.Repeat("x", 100), "b"}, 20, 1); len(got) != 1 || !strings.HasSuffix(got[0], "… and 1 more") {
		t.Errorf("a long first name = %q", got)
	}
}

func TestTheInputDoesNotOpenForAValueItWouldChange(t *testing.T) {
	cases := map[string]struct{ file, key string }{
		"a comma in an element":    {"[llm]\nmodels = [\"a,b\"]\n", "llm.models"},
		"outer white space":        {"[llm]\nmodels = [\" a\"]\n", "llm.models"},
		"an empty element":         {"[llm]\nmodels = [\"\"]\n", "llm.models"},
		"a control character":      {"[loop.claude_p]\nmodel = \"a\\u0007b\"\n", "loop.claude_p.model"},
		"a rune that is not shown": {"[loop.claude_p]\nmodel = \"a\\u00a0b\"\n", "loop.claude_p.model"},
	}

	for name, c := range cases {
		m, path := open(t, c.file)
		m = send(t, goTo(t, m, c.key), "enter")

		if m.mode != modeList || read(t, path) != c.file {
			t.Errorf("%s: mode %d", name, m.mode)
		}

		says(t, m, "edit the file or use config set")
	}

	m, _ := open(t, "[llm]\nmodels = [\"a,b\", 3]\n")
	if m = send(t, goTo(t, m, "llm.models"), "enter"); m.mode != modeText {
		t.Errorf("a rejected key does not open: mode %d", m.mode)
	}
}

func TestTheFileChangedOnDisk(t *testing.T) {
	cases := map[string]struct {
		before, after, key string
		open, confirm      []string
	}{
		"a value":                   {"[explore]\nmax_lenses = 3\n", "[explore]\nmax_lenses = 4\n", "explore.max_lenses", []string{"enter", "0"}, []string{"enter"}},
		"a value now set":           {"", "[explore]\nmax_lenses = 12\n", "explore.max_lenses", []string{"enter", "ctrl+u", "5"}, []string{"enter"}},
		"the reason of a key":       {"[explore]\nmax_lenses = 99\n", "[explore]\nmax_lenses = 98\n", "explore.max_lenses", []string{"enter"}, []string{"enter"}},
		"an unknown key":            {"[nope]\nx = 1\n", "[decide]\nmodel = \"m\"\n", "nope.x", nil, []string{"d"}},
		"a key under data_classes":  {"[data_classes]\nc2 = [\"a\"]\n", "[data_classes]\nc2 = [\"a\", \"b\"]\n", "data_classes.c2", []string{"d"}, []string{"y"}},
		"a new unknown key below":   {"[data_classes]\nc2 = [\"a\"]\n", "[data_classes]\nc2 = [\"a\"]\n\"c2.x\" = 1\n", "data_classes.c2", []string{"enter", ",b"}, []string{"enter"}},
		"a new unknown key at y":    {"[data_classes]\nc2 = [\"a\"]\n", "[data_classes]\nc2 = [\"a\"]\n\"c2.x\" = 1\n", "data_classes.c2", []string{"d"}, []string{"y"}},
		"an unknown key with a tab": {"\"a\\tb\" = 1\n", "\n", `"a\tb"`, nil, []string{"d"}},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			m, path := open(t, c.before)
			m = send(t, goTo(t, m, c.key), c.open...)
			write(t, path, c.after)

			if name == "a value" {
				m = send(t, m, "ctrl+u", "5")
			}

			m = send(t, m, c.confirm...)

			if m.mode != modeList || m.Changed() || read(t, path) != c.after {
				t.Errorf("mode %d, changed %v, file %q", m.mode, m.Changed(), read(t, path))
			}

			says(t, m, "changed on disk")

			rows, err := load(path)
			if err != nil || len(rows) != len(m.rows) || m.Rejected() != (Model{rows: rows}).Rejected() {
				t.Errorf("the rows are not those of the new load: %v", err)
			}
		})
	}
}

func TestErrorsOfTheFileShowInTheFooter(t *testing.T) {
	m, path := open(t, "")
	m = goTo(t, m, "egress.scan_secrets")
	write(t, path, "[decide\n")

	m = send(t, m, "enter")
	if m.mode != modeList || m.Changed() || read(t, path) != "[decide\n" {
		t.Errorf("load error: mode %d, file %q", m.mode, read(t, path))
	}

	says(t, m, "invalid TOML syntax at line")

	// loop is no table, so config.Set cannot write a key below it.
	m, path = open(t, "loop = 3\n")
	m = send(t, goTo(t, m, "loop.claude_p.max_children"), "enter", "ctrl+u", "3", "enter")

	if m.Changed() || read(t, path) != "loop = 3\n" {
		t.Errorf("write error: file %q", read(t, path))
	}

	// The footer shortens the middle of a long message; a wide window shows all of it.
	says(t, resize(t, m, 200, 24), "in the existing file is not a table")
}

func TestExternalValuesAreMarked(t *testing.T) {
	const mark = "sends data outside this machine and Claude"

	m, _ := open(t, "")
	m = resize(t, m, 200, 40)

	for name, want := range map[string]string{"loop.backend": "external", "advise.backend": "external", "explore.plan.mode": "local"} {
		m := send(t, goTo(t, m, name), "enter")

		for line := range strings.SplitSeq(content(m), "\n") {
			option := strings.TrimLeft(line, "> ")
			if strings.Contains(line, mark) != (strings.HasPrefix(option, want+gap) || strings.HasPrefix(option, "opencode_run"+gap)) {
				t.Errorf("%s: %q", name, line)
			}
		}

		says(t, m, mark)
	}

	// In a narrow window the mark wraps below its option and scrolls with it.
	narrow := send(t, resize(t, goTo(t, m, "loop.backend"), 40, 10), "enter", "down")
	says(t, narrow, "> external "+mark)
}

// An opencode value sends data to the model of its group: the mark names that model, or the key of
// it while the model is not set.
func TestAnOpencodeValueNamesItsModel(t *testing.T) {
	const mark = "sends data outside this machine and Claude: "

	for name, want := range map[string]string{
		"decide.backend": "decide.opencode_run.model", "decide.fallback": "decide.opencode_run.model",
		"loop.backend": "acme/fast", "loop.fallback": "acme/fast", "explore.plan.mode": "acme/fast", "explore.concept.mode": "acme/fast",
		"advise.backend": "advise.opencode_run.model", "advise.fallback": "advise.opencode_run.model",
	} {
		m, _ := open(t, "[loop.opencode_run]\nmodel = \"acme/fast\"\n")
		says(t, send(t, goTo(t, resize(t, m, 200, 40), name), "enter"), "opencode_run "+mark+want)
	}
}

func TestTheMinimumSizeShowsTheActiveControl(t *testing.T) {
	m, _ := open(t, "")
	m = resize(t, m, 40, 10)

	text := send(t, goTo(t, m, "explore.lsp.typescript.package"), "enter", strings.Repeat("0123456789", 9), "end9")
	says(t, text, "end9")

	if v := text.View(); v.Cursor == nil || v.Cursor.X >= 40 || v.Cursor.Y >= 10 {
		t.Errorf("cursor = %+v", v.Cursor)
	}

	cursorRow(t, text)

	choice := send(t, goTo(t, m, "advise.claude_p.effort"), "enter")
	for _, value := range []string{"medium", "high", "xhigh", "max"} {
		says(t, choice, "> "+value)
		choice = send(t, choice, "down")
	}

	checklist := send(t, goTo(t, m, "loop.project_may_set"), "enter")
	for _, value := range []string{"claude_p", "external", "route"} {
		says(t, checklist, "> [x] "+value)
		checklist = send(t, checklist, "down")
	}

	// A window that shrinks while the input is open.
	wide := send(t, resize(t, goTo(t, m, "decide.model"), 120, 30), "enter", strings.Repeat("y", 90))
	resize(t, wide, 40, 10)
}

func TestEscAfterAMoveOrToggleKeepsTheFile(t *testing.T) {
	const file = "[advise]\nmode = \"brief\"\n"

	cases := map[string]struct {
		key  string
		keys []string
	}{
		"a choice list": {"advise.mode", []string{"enter", "down", "esc"}},
		"a checklist":   {"loop.project_may_set", []string{"enter", "space", "down", "space", "esc"}},
	}

	for name, c := range cases {
		m, path := open(t, file)
		m = send(t, goTo(t, m, c.key), c.keys...)

		if m.mode != modeList || m.Changed() || read(t, path) != file {
			t.Errorf("%s: mode %d, changed %v, file %q", name, m.mode, m.Changed(), read(t, path))
		}
	}
}
