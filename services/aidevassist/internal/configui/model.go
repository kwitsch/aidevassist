package configui

import (
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
)

type mode int

const (
	modeList mode = iota
	modeSearch
	modeChoice
	modeChecklist
	modeText
	modeConfirm
)

// row is one key of the view as the last load found it.
type row struct {
	// name is the name of a schema key, or Problem.Key for a key that is not in the schema.
	name  string
	known bool
	// key, value, set and missing hold for a known key only. The value of a rejected key is its default.
	key     config.Key
	value   any
	set     bool
	missing bool
	// problem is the reason of a rejected key, "" for a valid one.
	problem string
}

func (r row) group() string {
	if !r.known {
		return "unknown"
	}

	return groupOf(r.name)
}

func load(path string) ([]row, error) {
	cfg, problems, err := config.LoadLenient(path)
	if err != nil {
		return nil, err
	}

	reasons := make(map[string]string, len(problems))
	for _, p := range problems {
		reasons[p.Key] = p.Err.Error()
	}

	missing := map[string]bool{}
	for _, k := range cfg.Missing() {
		missing[k.Name] = true
	}

	keys := config.Keys()
	rows := make([]row, 0, len(keys)+len(problems))

	for _, k := range keys {
		rows = append(rows, row{
			name: k.Name, known: true, key: k, value: cfg.Get(k.Name), set: cfg.IsSet(k.Name),
			missing: missing[k.Name], problem: reasons[k.Name],
		})
	}

	for _, p := range problems {
		if _, ok := config.Lookup(p.Key); !ok {
			rows = append(rows, row{name: p.Key, problem: p.Err.Error()})
		}
	}

	return rows, nil
}

// Model is the view of `config edit`. It is driven by messages only.
type Model struct {
	path string
	rows []row
	mode mode
	// filter limits the rows to the names that hold it; cursor counts the rows that are left.
	filter string
	cursor int
	// width and height are the size of the window.
	width, height int
	// message is the last line of the footer.
	message string
	// input is the text field of the search and of an edit.
	input textinput.Model
	// changed is true once a write succeeded.
	changed bool
	// opened is the text the input of an edit held when it opened, refusal the reason it was refused.
	opened, refusal string
	// active is the option of the cursor in a choice list or checklist. checked are the boxes of a
	// checklist, before those it opened with.
	active          int
	checked, before []bool
	// pending waits for the answer to asked.
	pending change
	asked   question
}

// NewModel reads the configuration file. Rejected keys are no error; the view shows them.
func NewModel(path string) (Model, error) {
	rows, err := load(path)
	if err != nil {
		return Model{}, err
	}

	m := Model{path: path, rows: rows, width: 80, height: 24}
	m.input, _ = newInput("", "", m.width)

	return m, nil
}

// Rejected returns the number of keys the daemon refuses, unknown ones included.
func (m Model) Rejected() int {
	n := 0

	for _, r := range m.rows {
		if r.problem != "" {
			n++
		}
	}

	return n
}

// Changed reports whether this view has written the file.
func (m Model) Changed() bool { return m.changed }

// Init implements tea.Model.
func (m Model) Init() tea.Cmd { return nil }

// Update implements tea.Model.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.input = fitInput(m.input, m.width)

		return m, nil
	case tea.KeyPressMsg:
		return m.press(msg)
	default:
		return m.forward(msg)
	}
}

func (m Model) press(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	name := msg.String()

	switch {
	case name == "ctrl+c", m.tooSmall() && name == "q":
		return m, tea.Quit
	case m.tooSmall():
		return m, nil
	}

	switch m.mode {
	case modeSearch:
		return m.pressSearch(msg)
	case modeText:
		return m.pressText(msg)
	case modeChoice, modeChecklist:
		return m.pressOptions(name), nil
	case modeConfirm:
		if name == "y" {
			return m.apply(m.pending), nil
		}

		return m.toList(""), nil
	default:
		return m.pressList(name)
	}
}

func (m Model) pressList(name string) (Model, tea.Cmd) {
	m.message = ""

	switch name {
	case "up", "k":
		return m.move(-1), nil
	case "down", "j":
		return m.move(1), nil
	case "pgup":
		return m.move(-m.page()), nil
	case "pgdown":
		return m.move(m.page()), nil
	case "home":
		return m.move(-len(m.rows)), nil
	case "end":
		return m.move(len(m.rows)), nil
	case "enter", "space":
		return m.edit()
	case "d":
		return m.reset(), nil
	case "/":
		var cmd tea.Cmd

		m.mode = modeSearch
		m.input, cmd = newInput("/ ", m.filter, m.width)

		return m, cmd
	case "esc":
		if m.filter != "" {
			return m.filtered(""), nil
		}

		return m, tea.Quit
	case "q":
		return m, tea.Quit
	}

	return m, nil
}

func (m Model) pressSearch(msg tea.KeyPressMsg) (Model, tea.Cmd) {
	switch msg.String() {
	case "up":
		return m.move(-1), nil
	case "down":
		return m.move(1), nil
	case "enter":
		m.mode = modeList
		if m.filter != "" {
			m.message = "the filter stays; esc clears it"
		}

		return m, nil
	case "esc":
		m.mode = modeList

		return m.filtered(""), nil
	}

	return m.forward(msg)
}

// forward gives the text field a message the view does not handle itself.
func (m Model) forward(msg tea.Msg) (Model, tea.Cmd) {
	if m.tooSmall() || (m.mode != modeSearch && m.mode != modeText) {
		return m, nil
	}

	var cmd tea.Cmd

	m.input, cmd = m.input.Update(msg)
	m.input = fitInput(m.input, m.width)

	if m.mode == modeSearch {
		m = m.filtered(m.input.Value())
	}

	return m, cmd
}

// visible returns the rows the filter leaves.
func (m Model) visible() []row {
	var rows []row

	for _, r := range m.rows {
		if strings.Contains(strings.ToLower(r.name), strings.ToLower(m.filter)) {
			rows = append(rows, r)
		}
	}

	return rows
}

// current returns the row of the cursor; ok is false when no key matches the filter.
func (m Model) current() (r row, ok bool) {
	rows := m.visible()
	if m.cursor >= len(rows) {
		return row{}, false
	}

	return rows[m.cursor], true
}

func (m Model) move(by int) Model {
	m.cursor = max(0, min(m.cursor+by, len(m.visible())-1))

	return m
}

// at puts the cursor on the row with this name, or keeps it inside the rows when there is none.
func (m Model) at(name string) Model {
	for i, r := range m.visible() {
		if r.name == name {
			m.cursor = i

			return m
		}
	}

	return m.move(0)
}

// filtered applies a filter and keeps the cursor on its key.
func (m Model) filtered(filter string) Model {
	r, _ := m.current()
	m.filter = filter

	return m.at(r.name)
}

// page is how far PgUp and PgDn move.
func (m Model) page() int {
	_, body, _ := m.layout()

	return max(body-1, 1)
}

// newInput returns a focused text field without colours; the terminal shows its cursor.
func newInput(prompt, value string, width int) (textinput.Model, tea.Cmd) {
	in := textinput.New()
	in.Prompt = prompt
	in.SetVirtualCursor(false)
	in.SetStyles(textinput.Styles{})
	in.SetWidth(inputWidth(in, width))
	in.SetValue(value)

	cmd := in.Focus()

	return in, cmd
}

// inputWidth leaves room for the prompt and for the cursor behind the text.
func inputWidth(in textinput.Model, width int) int {
	return max(width-ansi.StringWidth(in.Prompt)-1, 1)
}

// fitInput fits the field into the window. The field scrolls again only when its cursor leaves the
// visible part, which is too late after the window shrank or a wide character came in.
func fitInput(in textinput.Model, width int) textinput.Model {
	pos := in.Position()
	in.SetWidth(inputWidth(in, width))
	in.SetCursor(pos)

	if ansi.StringWidth(in.View()) > width {
		in.CursorEnd()
		in.SetCursor(pos)
	}

	return in
}
