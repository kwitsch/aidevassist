package configui

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode"

	tea "charm.land/bubbletea/v2"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
)

// change is one write of the editor.
type change struct {
	// row is the key as the view showed it when the change was made.
	row row
	// reset removes the key from the file; else text is written, in the form of `config set`.
	reset bool
	text  string
	// value is the effective value after the change.
	value any
}

// mustWrite reports whether Enter writes even without a change: the file has no valid value of the key.
func (r row) mustWrite() bool { return r.problem != "" || r.missing }

// same reports whether the file still holds the key as r shows it.
func (r row) same(now row) bool {
	return r.set == now.set && r.problem == now.problem && reflect.DeepEqual(r.value, now.value)
}

// toList returns to the list with a message for the footer.
func (m Model) toList(message string) Model {
	m.mode, m.message, m.refusal = modeList, safe(message), ""
	m.pending, m.asked = change{}, question{}

	return m
}

// edit starts the edit of the current key, or does it at once for a bool.
func (m Model) edit() (Model, tea.Cmd) {
	r, ok := m.current()

	switch {
	case !ok:
		return m, nil
	case !r.known:
		return m.toList("this key is unknown; d removes it"), nil
	case r.key.Kind == config.KindBool:
		// A rejected key shows its default, not its value: only a valid one is negated.
		on, _ := r.value.(bool)
		if r.problem == "" {
			on = !on
		}

		return m.submit(change{row: r, text: strconv.FormatBool(on), value: on}), nil
	case len(r.key.Enum) == 0:
		return m.openText(r)
	case r.key.Kind == config.KindStrings:
		list, _ := r.value.([]string)

		m.before = make([]bool, len(r.key.Enum))
		for i, value := range r.key.Enum {
			m.before[i] = slices.Contains(list, value)
		}

		m.mode, m.active, m.checked = modeChecklist, 0, slices.Clone(m.before)

		return m, nil
	default:
		m.mode, m.active = modeChoice, max(slices.Index(r.key.Enum, config.Format(r.value)), 0)

		return m, nil
	}
}

func (m Model) openText(r row) (Model, tea.Cmd) {
	text := config.Format(r.value)
	in, cmd := newInput("> ", text, m.width)

	if r.problem == "" && !survives(r, text, in.Value()) {
		return m.toList("the input would change this value; edit the file or use config set"), nil
	}

	m.mode, m.input, m.opened, m.refusal = modeText, in, in.Value(), ""

	return m, cmd
}

// survives reports whether the value of r stays the same on its way through text and input.
func survives(r row, text, input string) bool {
	v, err := config.ParseValue(r.key, input)

	return err == nil && input == text && safe(text) == text && reflect.DeepEqual(v, r.value)
}

func (m Model) pressText(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	switch msg.String() {
	case "esc":
		return m.toList(""), nil
	case "enter":
		return m.enterText(), nil
	}

	return m.forward(msg)
}

func (m Model) enterText() Model {
	r, _ := m.current()
	text := m.input.Value()

	if text == m.opened && !r.mustWrite() {
		return m.toList("")
	}

	v, err := parse(r.key, text)
	if err != nil {
		m.refusal = safe(err.Error())

		return m
	}

	return m.submit(change{row: r, text: text, value: v})
}

// parse is the check of config.Set, with its error, before a question is asked or the file is touched.
func parse(k config.Key, text string) (any, error) {
	v, err := config.ParseValue(k, text)
	if err == nil {
		v, err = config.Coerce(k, v)
	}

	if err == nil {
		err = config.InRange(k, v)
	}

	if err != nil {
		return nil, fmt.Errorf("%s: %w", k.Name, err)
	}

	return v, nil
}

func (m Model) pressOptions(name string) Model {
	r, _ := m.current()

	switch name {
	case "up":
		m.active = max(m.active-1, 0)
	case "down":
		m.active = min(m.active+1, len(r.key.Enum)-1)
	case "space":
		if m.mode == modeChecklist {
			m.checked = slices.Clone(m.checked)
			m.checked[m.active] = !m.checked[m.active]
		}
	case "esc":
		return m.toList("")
	case "enter":
		return m.enterOptions(r)
	}

	return m
}

func (m Model) enterOptions(r row) Model {
	if m.mode == modeChoice {
		value := r.key.Enum[m.active]
		if value == r.value && !r.mustWrite() {
			return m.toList("")
		}

		return m.submit(change{row: r, text: value, value: value})
	}

	if slices.Equal(m.checked, m.before) && !r.mustWrite() {
		return m.toList("")
	}

	list := []string{}

	for i, value := range r.key.Enum {
		if m.checked[i] {
			list = append(list, value)
		}
	}

	return m.submit(change{row: r, text: config.Format(list), value: list})
}

// reset removes the current key from the file.
func (m Model) reset() Model {
	r, ok := m.current()
	if !ok {
		return m
	}

	if !r.set && r.problem == "" {
		return m.toList("not set in the file; nothing to reset")
	}

	return m.submit(change{row: r, reset: true, value: r.key.Default})
}

// submit writes a change, after a question when it may lift a restriction.
func (m Model) submit(c change) Model {
	q := m.question(c)
	if q.empty() {
		return m.apply(c)
	}

	m.mode, m.pending, m.asked = modeConfirm, c, q

	return m
}

// apply writes a change unless the file no longer holds the key as the view showed it.
func (m Model) apply(c change) Model {
	rows, err := load(m.path)
	if err != nil {
		return m.toList(err.Error())
	}

	i := slices.IndexFunc(rows, func(r row) bool { return r.name == c.row.name })
	if i < 0 || !c.row.same(rows[i]) {
		return m.refresh(rows).toList("changed on disk")
	}

	done := "written"
	if c.reset {
		done = "removed from the file"
		err = config.Unset(m.path, c.row.name)
	} else {
		err = config.Set(m.path, c.row.name, c.text)
	}

	if err != nil {
		return m.toList(err.Error())
	}

	m.changed = true

	if rows, err = load(m.path); err != nil {
		return m.toList(err.Error())
	}

	return m.refresh(rows).toList(done)
}

// refresh shows new rows and keeps the cursor on its key.
func (m Model) refresh(rows []row) Model {
	r, _ := m.current()
	m.rows = rows

	return m.at(r.name)
}

const dataClasses = "data_classes"

// question collects why a change needs a confirmation.
type question struct {
	// replaces is an edit of a rejected key, lifts the removal of a rejected or unknown one.
	replaces, lifts bool
	// dropped are the patterns a valid key loses, below the unknown keys the change may remove.
	dropped, below []string
}

func (q question) empty() bool {
	return !q.replaces && !q.lifts && len(q.dropped) == 0 && len(q.below) == 0
}

func (m Model) question(c change) question {
	name := unquoted(c.row.name)
	if name != dataClasses && !strings.HasPrefix(name, dataClasses+".") {
		return question{}
	}

	rejected := c.row.problem != ""
	q := question{replaces: rejected && !c.reset, lifts: rejected && c.reset}

	if !rejected {
		current, _ := c.row.value.([]string)
		next, _ := c.value.([]string)

		for _, pattern := range current {
			if !slices.Contains(next, pattern) && !slices.Contains(q.dropped, pattern) {
				q.dropped = append(q.dropped, pattern)
			}
		}
	}

	if c.row.known {
		for _, r := range m.rows {
			if !r.known && strings.HasPrefix(unquoted(r.name), name+".") {
				q.below = append(q.below, r.name)
			}
		}
	}

	return q
}

// unquoted returns the name behind a Problem.Key, which is quoted when it holds a control character.
func unquoted(name string) string {
	if raw, err := strconv.Unquote(name); err == nil && strings.ContainsFunc(raw, unicode.IsControl) {
		return raw
	}

	return name
}
