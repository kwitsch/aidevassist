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
	body := "#!/bin/sh\nprintf '%s\\n' \"$@\" >>'" + argv + "'\necho fake-ls-4.3.3\nexit " + strconv.Itoa(code) + "\n"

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
	warmConfig(t, "[explore.bin]\nnpx = \""+bin+"\"\ngo = \"/nonexistent/go\"\n")

	code, stdout, stderr := exec1(t, "lsp", "warm")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}

	if !strings.Contains(stdout, "fake-ls-4.3.3") {
		t.Errorf("stdout = %q, want the child's output", stdout)
	}

	if !strings.Contains(stdout, "go: /nonexistent/go not found, skipped") {
		t.Errorf("stdout = %q, want the missing go named", stdout)
	}

	// The test helper moves the configuration with XDG_CONFIG_HOME, which the daemon does not see.
	if !strings.Contains(stdout, "XDG_CONFIG_HOME (not supported by the daemon)") {
		t.Errorf("stdout = %q, want the notice about XDG_CONFIG_HOME", stdout)
	}

	data, err := os.ReadFile(argv)
	if err != nil {
		t.Fatal(err)
	}

	want := []string{"--yes", "--package=typescript@7", "--", "tsc", "--version",
		"--yes", "--package=bash-language-server@5", "--", "bash-language-server", "--version"}
	if got := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n"); !slices.Equal(got, want) {
		t.Errorf("npx argv = %q, want %q", got, want)
	}
}

// Exit 2 means "no such subcommand" to install.sh, so no child failure may surface as 2.
func TestLSPWarmMapsEveryChildFailureToOne(t *testing.T) {
	for _, child := range []int{1, 2, 3} {
		t.Run("child exit "+strconv.Itoa(child), func(t *testing.T) {
			bin, _ := fakeNPX(t, child)
			warmConfig(t, "[explore.bin]\nnpx = \""+bin+"\"\ngo = \"/nonexistent/go\"\n")

			code, _, stderr := exec1(t, "lsp", "warm")
			if code != exitFailure || !strings.Contains(stderr, "aidevassist lsp warm: run "+bin) {
				t.Errorf("exit %d, stderr %q; want %d and the failed command", code, stderr, exitFailure)
			}
		})
	}
}

func TestLSPWarmWithoutNPX(t *testing.T) {
	warmConfig(t, "[explore.bin]\nnpx = \"/nonexistent/npx\"\ngo = \"/nonexistent/go\"\n")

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

	warmConfig(t, "[explore.bin]\nnpx = \""+bin+"\"\ngo = \"/nonexistent/go\"\n")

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
	if resolved, err := filepath.EvalSymlinks(project); err == nil {
		project = resolved
	}

	if got == project || got == "" {
		t.Errorf("npx ran in %q, want a directory other than the project %q", got, project)
	}

	if _, err := os.Stat(got); !os.IsNotExist(err) {
		t.Errorf("working directory %q still exists after warmLSP (stat error %v)", got, err)
	}
}

func TestLSPWarmBuildsTheGoServerAndGoesOnAfterAFailure(t *testing.T) {
	npx, _ := fakeNPX(t, 1)
	gobin, argv := fakeNPX(t, 0)
	warmConfig(t, "[explore.bin]\nnpx = \""+npx+"\"\ngo = \""+gobin+"\"\n")

	if code, stdout, _ := exec1(t, "lsp", "warm"); code != exitFailure || strings.Count(stdout, "failed") != 2 {
		t.Errorf("exit %d, stdout %q; want both npx servers failed", code, stdout)
	}

	data, err := os.ReadFile(argv)
	if err != nil || string(data) != "run\ngolang.org/x/tools/gopls@v0.25.0\nversion\n" {
		t.Errorf("go argv = %q (%v)", data, err)
	}
}

// The caches that are filled must be the ones the daemon starts from, so the children get the daemon's
// environment, and the user learns which settings that leaves out.
func TestLSPWarmUsesTheEnvironmentOfTheDaemon(t *testing.T) {
	dir := t.TempDir()
	config := "[explore.bin]\n"

	var configSb171 strings.Builder
	for _, name := range []string{"npx", "go"} {
		bin := filepath.Join(dir, name)
		if err := os.WriteFile(bin, []byte("#!/bin/sh\nenv >>'"+bin+".env'\n"), 0o700); err != nil {
			t.Fatal(err)
		}

		configSb171.WriteString(name + " = \"" + bin + "\"\n")
	}
	config += configSb171.String()

	warmConfig(t, config)
	t.Setenv("HOME", dir)
	t.Setenv("npm_config_cache", "/hidden/npm")
	t.Setenv("NPM_CONFIG_REGISTRY", "https://registry.example/private")
	t.Setenv("GOCACHE", "/hidden/go")

	code, stdout, stderr := exec1(t, "lsp", "warm")
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}

	hidden := []string{"npm_config_cache", "NPM_CONFIG_REGISTRY", "GOCACHE"}

	for _, name := range []string{"npx", "go"} {
		data, err := os.ReadFile(filepath.Join(dir, name+".env"))
		if err != nil {
			t.Fatal(err)
		}

		lines := strings.Split(string(data), "\n")
		if !slices.Contains(lines, "HOME="+dir) {
			t.Errorf("%s does not see HOME", name)
		}

		for _, setting := range hidden {
			if slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, setting+"=") }) {
				t.Errorf("%s sees %s, which the daemon's child does not", name, setting)
			}
		}
	}

	notice, _, found := strings.Cut(stdout, "typescript: ")
	if !found || !strings.HasPrefix(notice, "note: ") || strings.Count(notice, "\n") != 1 {
		t.Errorf("stdout = %q, want one line of notice before the first server", stdout)
	}

	for _, setting := range hidden {
		if !strings.Contains(notice, setting+" (") {
			t.Errorf("notice = %q, want %s named", notice, setting)
		}
	}

	// A registry or proxy address can hold credentials.
	if strings.Contains(stdout+stderr, "registry.example") || strings.Contains(stdout+stderr, "/hidden/") {
		t.Errorf("a value is printed: stdout %q, stderr %q", stdout, stderr)
	}
}

func TestLSPWarmIsSilentWithoutHiddenSettings(t *testing.T) {
	userHome := t.TempDir()

	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")

		for _, s := range cacheSettings {
			if strings.EqualFold(name, s.name) {
				t.Setenv(name, "")
			}
		}
	}

	t.Setenv("HOME", userHome)
	// The default location: the daemon reads the same files.
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(userHome, ".config"))

	bin, _ := fakeNPX(t, 0)

	dir := filepath.Join(userHome, ".config", "aidevassist")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	content := "[explore.bin]\nnpx = \"" + bin + "\"\ngo = \"/nonexistent/go\"\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	if code, stdout, stderr := exec1(t, "lsp", "warm"); code != 0 || strings.Contains(stdout, "note:") {
		t.Errorf("exit %d, stdout %q, stderr %q; want no notice", code, stdout, stderr)
	}
}

func TestHiddenSettings(t *testing.T) {
	const (
		npmrc = " (set it in ~/.npmrc)"
		goEnv = " (set it with `go env -w`)"
		none  = " (not supported by the daemon)"
	)

	cases := []struct {
		name    string
		environ []string
		want    []string
	}{
		{"nothing set", nil, nil},
		{"unrelated", []string{"PATH=/bin", "HOME=/home/u", "EDITOR=vi", "GOROOT=/opt/go", "npm_config_loglevel=silent"}, nil},
		{"empty values", []string{"HTTPS_PROXY=", "GOCACHE=", "npm_config_cache="}, nil},
		{"defaults", []string{"GOPATH=/home/u/go", "GOMODCACHE=/home/u/go/pkg/mod/", "GOCACHE=/home/u/.cache/go-build", "GOENV=/home/u/.config/go/env", "XDG_CONFIG_HOME=/home/u/.config", "XDG_CACHE_HOME=/home/u/.cache", "npm_config_cache=/home/u/.npm", "npm_config_userconfig=/home/u/.npmrc"}, nil},
		{"other than the default", []string{"GOPATH=/srv/go"}, []string{"GOPATH" + goEnv}},
		{"value with an equals sign", []string{"GOFLAGS=-tags=x"}, []string{"GOFLAGS" + goEnv}},
		{"go", []string{"GOTOOLCHAIN=local", "GOPROXY=direct", "GOMODCACHE=/x", "GOCACHE=/x"}, []string{"GOCACHE" + goEnv, "GOMODCACHE" + goEnv, "GOPROXY" + goEnv, "GOTOOLCHAIN" + goEnv}},
		{"npm in both spellings", []string{"npm_config_registry=https://registry.example", "NPM_CONFIG_CACHE=/x"}, []string{"NPM_CONFIG_CACHE" + npmrc, "npm_config_registry" + npmrc}},
		{
			"unsupported",
			[]string{"npm_config_userconfig=/x", "npm_config_globalconfig=/x", "https_proxy=http://proxy.example", "HTTPS_PROXY=http://proxy.example", "HTTP_PROXY=http://proxy.example", "NO_PROXY=x", "XDG_CONFIG_HOME=/x", "XDG_CACHE_HOME=/x", "GOENV=off"},
			[]string{"GOENV" + none, "HTTPS_PROXY" + none, "HTTP_PROXY" + none, "NO_PROXY" + none, "XDG_CACHE_HOME" + none, "XDG_CONFIG_HOME" + none, "https_proxy" + none, "npm_config_globalconfig" + none, "npm_config_userconfig" + none},
		},
	}

	for _, c := range cases {
		if got := hiddenSettings(c.environ, "/home/u"); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestUsageOfLSPWarm(t *testing.T) {
	if _, stdout, _ := exec1(t, "help"); !strings.Contains(stdout, "fetch and build the language servers in the npx and Go caches the daemon uses") {
		t.Errorf("help = %q", stdout)
	}
}
