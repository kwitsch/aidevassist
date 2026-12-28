package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/configui"
)

// The results must not depend on whether go test runs in a terminal.
func TestMain(m *testing.M) {
	terminal = func() terminalState { return terminalState{width: defaultWidth} }

	os.Exit(m.Run())
}

func withTerminal(t *testing.T, state terminalState) {
	t.Helper()

	orig := terminal
	terminal = func() terminalState { return state }

	t.Cleanup(func() { terminal = orig })
}

// withEditor replaces the view: it gets the messages and ends with err.
func withEditor(t *testing.T, err error, msgs ...tea.Msg) *bool {
	t.Helper()

	called := false
	orig := runEditor
	runEditor = func(m configui.Model) (configui.Model, error) {
		called = true

		var view tea.Model = m
		for _, msg := range msgs {
			view, _ = view.Update(msg)
		}

		return view.(configui.Model), err
	}

	t.Cleanup(func() { runEditor = orig })

	return &called
}

// toggle searches a bool key and presses Enter on it.
func toggle(name string) []tea.Msg {
	enter := tea.KeyPressMsg{Code: tea.KeyEnter}

	return []tea.Msg{tea.KeyPressMsg{Code: '/', Text: "/"}, tea.PasteMsg{Content: name}, enter, enter}
}

func TestConfigHelp(t *testing.T) {
	for _, arg := range []string{"help", "-h", "--help"} {
		code, stdout, stderr := exec1(t, "config", arg)
		if code != 0 || stdout != configHelp || stderr != "" {
			t.Errorf("config %s: exit %d, stdout %q, stderr %q", arg, code, stdout, stderr)
		}
	}

	if code, stdout, stderr := exec1(t, "config"); code != exitUsage || stdout != "" || stderr != configHelp {
		t.Errorf("config: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}

	if code, _, stderr := exec1(t, "config", "nope"); code != exitUsage || stderr != "aidevassist config: unknown subcommand \"nope\"\n"+configUsage+"\n" {
		t.Errorf("config nope: exit %d, stderr %q", code, stderr)
	}

	for _, want := range []string{
		"\n  show [--project <dir>] [--format table|tsv|json] ", "\n  edit ", "\n  set <key> <value> ", "comma-separated",
		"\n  unset <key> ", "\n  check [--format tsv] ", "~/.config/aidevassist/config.toml", "$XDG_CONFIG_HOME", "comments",
		"systemctl --user try-restart aidevassist.service",
	} {
		if !strings.Contains(configHelp, want) {
			t.Errorf("the help lacks %q", want)
		}
	}

	if n := strings.Count(usage, "\n  config"); n != 1 {
		t.Errorf("usage holds %d lines for config, want 1", n)
	}
}

func TestConfigShowFormats(t *testing.T) {
	home(t)
	mustRun(t, "config", "set", "decide.url", "http://d1:8080")

	tsv := mustRun(t, "config", "show")
	if !strings.HasPrefix(tsv, "decide.backend\ttypesafe\tdefault\tstrict\t\ndecide.url\thttp://d1:8080\tdaemon\tstrict\t\n") {
		t.Errorf("without a terminal = %q", tsv)
	}

	table := mustRun(t, "config", "show", "--format", "table")
	if !strings.HasPrefix(table, "KEY ") || strings.Contains(table, "\t") {
		t.Errorf("--format table = %q", table)
	}

	var eff api.EffectiveConfig
	if err := json.Unmarshal([]byte(mustRun(t, "config", "show", "--format", "json")), &eff); err != nil || len(eff.Entries) == 0 {
		t.Errorf("--format json: %v", err)
	}

	withTerminal(t, terminalState{stdout: true, width: 50})

	if out := mustRun(t, "config", "show"); out == table || !strings.HasPrefix(out, "KEY ") {
		t.Errorf("in a terminal of 50 columns = %q", out)
	}

	if out := mustRun(t, "config", "show", "--format", "tsv"); out != tsv {
		t.Errorf("--format tsv in a terminal = %q", out)
	}
}

func TestConfigShowRefusesOtherArguments(t *testing.T) {
	// The arguments are checked before the file is read.
	writeConfig(t, home(t), "[decide\n")

	for _, args := range [][]string{{"--format", "yaml"}, {"--format", ""}, {"--json"}, {"--nope"}, {"x"}} {
		code, stdout, stderr := exec1(t, append([]string{"config", "show"}, args...)...)
		if code != exitUsage || stdout != "" || !strings.HasSuffix(stderr, configUsage+"\n") {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, stdout, stderr)
		}
	}
}

func TestConfigShowPointsToTheRepair(t *testing.T) {
	hinted := func(stderr string) bool {
		return strings.Contains(stderr, "aidevassist config edit") && strings.Contains(stderr, "aidevassist config check")
	}

	dir := home(t)
	writeConfig(t, dir, "[decide]\ntimeout_ms = 1\n")

	if code, _, stderr := exec1(t, "config", "show"); code != exitFailure || !hinted(stderr) || !strings.Contains(stderr, "decide.timeout_ms: 1 is outside") {
		t.Errorf("a rejected key: exit %d, stderr %q", code, stderr)
	}

	writeConfig(t, dir, "[decide\n")

	if code, _, stderr := exec1(t, "config", "show"); code != exitFailure || hinted(stderr) {
		t.Errorf("a syntax error: exit %d, stderr %q", code, stderr)
	}

	writeConfig(t, dir, "")

	if code, _, stderr := exec1(t, "config", "show", "--project", gitRepo(t, "[llm]\nurl = \"http://evil:1\"\n")); code != exitFailure || hinted(stderr) {
		t.Errorf("a rejected project file: exit %d, stderr %q", code, stderr)
	}

	path := filepath.Join(dir, "config", "aidevassist", "config.toml")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(filepath.Join(dir, "gone"), path); err != nil {
		t.Fatal(err)
	}

	if code, _, stderr := exec1(t, "config", "show"); code != exitFailure || hinted(stderr) {
		t.Errorf("a link without a target: exit %d, stderr %q", code, stderr)
	}
}

func TestConfigEditNeedsATerminal(t *testing.T) {
	const file = "[decide\n"

	dir := home(t)
	writeConfig(t, dir, file)

	called := withEditor(t, nil)

	for _, state := range []terminalState{{}, {stdin: true}, {stdout: true}} {
		withTerminal(t, state)

		code, stdout, stderr := exec1(t, "config", "edit")
		if code != exitFailure || stdout != "" || !strings.Contains(stderr, "needs a terminal") || !strings.Contains(stderr, "config show") || !strings.Contains(stderr, "config set") {
			t.Errorf("%+v: exit %d, stdout %q, stderr %q", state, code, stdout, stderr)
		}
	}

	for _, arg := range []string{"x", "--project"} {
		if code, _, stderr := exec1(t, "config", "edit", arg); code != exitUsage || stderr != configUsage+"\n" {
			t.Errorf("config edit %s: exit %d, stderr %q", arg, code, stderr)
		}
	}

	if data, err := os.ReadFile(filepath.Join(dir, "config", "aidevassist", "config.toml")); err != nil || string(data) != file {
		t.Errorf("file = %q, %v", data, err)
	}

	withTerminal(t, terminalState{stdin: true, stdout: true, width: 80})

	if code, _, stderr := exec1(t, "config", "edit"); code != exitFailure || !strings.HasPrefix(stderr, "aidevassist config edit: ") || !strings.Contains(stderr, "invalid TOML syntax at line") {
		t.Errorf("a syntax error: exit %d, stderr %q", code, stderr)
	}

	if *called {
		t.Error("the view started")
	}

	writeConfig(t, dir, "")
	withEditor(t, errors.New("no tty"))

	if code, _, stderr := exec1(t, "config", "edit"); code != exitFailure || stderr != "aidevassist config edit: no tty\n" {
		t.Errorf("an error of the view: exit %d, stderr %q", code, stderr)
	}
}

func TestConfigEditExitHints(t *testing.T) {
	const (
		apply    = "Apply with: systemctl --user try-restart aidevassist.service\n"
		rejected = "The daemon does not load the file until the rejected keys are fixed.\n"
		restart  = "systemctl --user reset-failed aidevassist.service aidevassist.socket\nsystemctl --user start aidevassist.socket\n"
	)

	cases := map[string]struct {
		file string
		msgs []tea.Msg
		want string
	}{
		"no change":                {"", nil, ""},
		"no change, rejected keys": {"[egress]\nscan_secrets = 1\n", nil, ""},
		"a change":                 {"", toggle("egress.scan_secrets"), apply},
		"a key is still rejected":  {"[egress]\nscan_secrets = 1\ntracked_only = 1\n", toggle("egress.scan_secrets"), apply + rejected},
		"repaired":                 {"[egress]\nscan_secrets = 1\n", toggle("egress.scan_secrets"), apply + restart},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			writeConfig(t, home(t), c.file)
			withTerminal(t, terminalState{stdin: true, stdout: true, width: 80})
			withEditor(t, nil, c.msgs...)

			if code, stdout, stderr := exec1(t, "config", "edit"); code != 0 || stdout != c.want || stderr != "" {
				t.Errorf("exit %d, stdout %q, stderr %q, want %q", code, stdout, stderr, c.want)
			}
		})
	}
}

func TestConfigEditHintsAfterAViewThatFails(t *testing.T) {
	writeConfig(t, home(t), "")
	withTerminal(t, terminalState{stdin: true, stdout: true, width: 80})
	withEditor(t, errors.New("terminal gone"), toggle("egress.scan_secrets")...)

	code, stdout, stderr := exec1(t, "config", "edit")
	if code != exitFailure || stdout != "Apply with: systemctl --user try-restart aidevassist.service\n" || stderr != "aidevassist config edit: terminal gone\n" {
		t.Errorf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

func TestLastView(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")

	opened, err := configui.NewModel(path)
	if err != nil {
		t.Fatal(err)
	}

	var changed tea.Model = opened
	for _, msg := range toggle("advise.subagents") {
		changed, _ = changed.Update(msg)
	}

	gone := errors.New("terminal gone")

	if view, err := lastView(opened, changed, gone); !errors.Is(err, gone) || !view.Changed() {
		t.Errorf("with an error: Changed() %v, %v", view.Changed(), err)
	}

	if view, err := lastView(opened, changed, nil); err != nil || !view.Changed() {
		t.Errorf("without an error: Changed() %v, %v", view.Changed(), err)
	}

	if _, err := lastView(opened, nil, gone); !errors.Is(err, gone) {
		t.Errorf("no model: %v", err)
	}

	if _, err := lastView(opened, nil, nil); err == nil {
		t.Error("no model and no error passes")
	}
}
