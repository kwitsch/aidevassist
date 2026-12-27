package main

import (
	"fmt"
	"io"
	"os"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/term"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/configui"
)

// defaultWidth is the width of a terminal that does not tell its own, and of an output that is none.
const defaultWidth = 80

// terminalState is what the config commands know about their terminal.
type terminalState struct {
	stdin, stdout bool
	// width is the width of stdout in cells.
	width int
}

// terminal looks at stdin and stdout. The mode of a file would not do: /dev/null is a character
// device too. Tests replace it.
var terminal = func() terminalState {
	out := os.Stdout.Fd()
	state := terminalState{stdin: term.IsTerminal(os.Stdin.Fd()), stdout: term.IsTerminal(out), width: defaultWidth}

	if state.stdout {
		if width, _, err := term.GetSize(out); err == nil && width > 0 {
			state.width = width
		}
	}

	return state
}

// runEditor shows the view until the user leaves it and returns its last state. Tests replace it.
var runEditor = func(m configui.Model) (configui.Model, error) {
	last, err := tea.NewProgram(m).Run()

	return lastView(m, last, err)
}

// lastView returns the view the program ended with, also next to an error: it knows what was
// written. Without one it returns the opened view.
func lastView(opened configui.Model, last tea.Model, err error) (configui.Model, error) {
	view, ok := last.(configui.Model)
	if ok {
		return view, err
	}

	if err == nil {
		err = fmt.Errorf("unexpected view %T", last)
	}

	return opened, err
}

// runConfigEdit edits the daemon configuration in the terminal. It never touches the daemon: it
// prints the commands that apply the changes.
func runConfigEdit(args []string, stdout, stderr io.Writer) int {
	if len(args) != 0 {
		fmt.Fprintln(stderr, configUsage)

		return exitUsage
	}

	if state := terminal(); !state.stdin || !state.stdout {
		fmt.Fprintln(stderr, "aidevassist config edit: needs a terminal; use `aidevassist config show` and `aidevassist config set` instead")

		return exitFailure
	}

	path, err := config.DefaultPath()
	if err != nil {
		return fail(stderr, "config edit", err)
	}

	opened, err := configui.NewModel(path)
	if err != nil {
		return fail(stderr, "config edit", err)
	}

	closed, err := runEditor(opened)

	// What was written stays written when the view fails.
	printApplyHints(stdout, opened, closed)

	if err != nil {
		return fail(stderr, "config edit", err)
	}

	return 0
}

// printApplyHints names the commands that apply what the view has written.
func printApplyHints(stdout io.Writer, opened, closed configui.Model) {
	if !closed.Changed() {
		return
	}

	fmt.Fprintln(stdout, "Apply with: systemctl --user try-restart aidevassist.service")

	switch {
	case closed.Rejected() > 0:
		fmt.Fprintln(stdout, "The daemon does not load the file until the rejected keys are fixed.")
	case opened.Rejected() > 0:
		// The socket stops after repeated failed starts of the daemon.
		fmt.Fprintln(stdout, "systemctl --user reset-failed aidevassist.service aidevassist.socket")
		fmt.Fprintln(stdout, "systemctl --user start aidevassist.socket")
	}
}
