package main

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// fakeNPX writes an npx stand-in that records its arguments one per line, prints a version and exits
// with code. It returns the script and the file with the recorded arguments.
func fakeNPX(t *testing.T, code int) (bin, argv string) {
	t.Helper()

	dir := t.TempDir()
	bin = filepath.Join(dir, "npx")
	argv = filepath.Join(dir, "argv.txt")
	body := "#!/bin/sh\nprintf '%s\\n' \"$@\" >'" + argv + "'\necho fake-ls-4.3.3\nexit " + strconv.Itoa(code) + "\n"

	if err := os.WriteFile(bin, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}

	return bin, argv
}

// warmConfig writes the daemon configuration that `lsp warm` reads through XDG_CONFIG_HOME.
func warmConfig(t *testing.T, content string) {
	t.Helper()

	dir := filepath.Join(home(t), "config", "aidevassist")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLSPWarmRunsTheLanguageServerThroughNPX(t *testing.T) {
	bin, argv := fakeNPX(t, 0)
	warmConfig(t, "[explore.bin]\nnpx = \""+bin+"\"\n")

	code, stdout, stderr := exec1(t, "lsp", "warm")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}

	if !strings.Contains(stdout, "fake-ls-4.3.3") {
		t.Errorf("stdout = %q, want the child's output", stdout)
	}

	data, err := os.ReadFile(argv)
	if err != nil {
		t.Fatal(err)
	}

	want := []string{"--yes", "--package=typescript@5", "--package=typescript-language-server", "--", "typescript-language-server", "--version"}
	if got := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n"); !slices.Equal(got, want) {
		t.Errorf("npx argv = %q, want %q", got, want)
	}
}

// Exit 2 means "no such subcommand" to install.sh, so no child failure may surface as 2.
func TestLSPWarmMapsEveryChildFailureToOne(t *testing.T) {
	for _, child := range []int{1, 2, 3} {
		t.Run("child exit "+strconv.Itoa(child), func(t *testing.T) {
			bin, _ := fakeNPX(t, child)
			warmConfig(t, "[explore.bin]\nnpx = \""+bin+"\"\n")

			code, _, stderr := exec1(t, "lsp", "warm")
			if code != exitFailure || !strings.Contains(stderr, "aidevassist lsp warm: run "+bin) {
				t.Errorf("exit %d, stderr %q; want %d and the failed command", code, stderr, exitFailure)
			}
		})
	}
}

func TestLSPWarmWithoutNPX(t *testing.T) {
	warmConfig(t, "[explore.bin]\nnpx = \"/nonexistent/npx\"\n")

	code, _, stderr := exec1(t, "lsp", "warm")
	if code != exitFailure || !strings.Contains(stderr, "aidevassist lsp warm: run /nonexistent/npx") {
		t.Errorf("exit %d, stderr %q", code, stderr)
	}
}

func TestLSPWarmRejectsABrokenConfiguration(t *testing.T) {
	warmConfig(t, "[explore.bin]\ntsls = \"x\"\n")

	code, _, stderr := exec1(t, "lsp", "warm")
	if code != exitFailure || !strings.Contains(stderr, "aidevassist lsp warm: configuration:") || !strings.Contains(stderr, "config check") {
		t.Errorf("exit %d, stderr %q; want %d and a config check hint", code, stderr, exitFailure)
	}
}

// npx runs in an empty temporary directory, so a typescript in the caller's project does not skip the
// cache fill; the directory is removed afterwards.
func TestLSPWarmRunsInAnEmptyTemporaryDirectory(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "npx")
	cwdFile := filepath.Join(dir, "cwd.txt")
	body := "#!/bin/sh\npwd -P >'" + cwdFile + "'\nexit 0\n"

	if err := os.WriteFile(bin, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}

	warmConfig(t, "[explore.bin]\nnpx = \""+bin+"\"\n")

	project := t.TempDir()
	t.Chdir(project)

	if code, _, stderr := exec1(t, "lsp", "warm"); code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}

	data, err := os.ReadFile(cwdFile)
	if err != nil {
		t.Fatal(err)
	}

	got := strings.TrimSpace(string(data))
	if real, err := filepath.EvalSymlinks(project); err == nil {
		project = real
	}

	if got == project || got == "" {
		t.Errorf("npx ran in %q, want a directory other than the project %q", got, project)
	}

	if _, err := os.Stat(got); !os.IsNotExist(err) {
		t.Errorf("working directory %q still exists after warmLSP (stat error %v)", got, err)
	}
}
