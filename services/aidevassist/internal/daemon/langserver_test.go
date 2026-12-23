package daemon

import (
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
)

// loadConfig writes content to a temporary daemon configuration and loads it.
func loadConfig(t *testing.T, content string) *config.Config {
	t.Helper()

	path := filepath.Join(t.TempDir(), "config.toml")
	writeFile(t, path, content)

	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}

	return cfg
}

func TestLanguageServerCommands(t *testing.T) {
	t.Setenv("PATH", "/usr/bin:/bin")

	defaults := config.Defaults()
	custom := loadConfig(t, "[explore.bin]\nnpx = \"/opt/npm/bin/npx\"\nnode = \"/opt/node/bin/node\"\ngo = \"/opt/go/bin/go\"\n"+
		"[explore.lsp.typescript]\npackage = \"typescript@7.0.2\"\n"+
		"[explore.lsp.go]\npackage = \"golang.org/x/tools/gopls@v0.1.0\"\n[explore.lsp.shell]\npackage = \"bash-language-server@4\"\n")

	cases := []struct {
		name    string
		cfg     *config.Config
		lang    lsp.Language
		version bool
		want    ServerCommand
	}{
		// A bare name adds no PATH entry: the child keeps the daemon's PATH.
		{"typescript", defaults, lsp.TypeScript, false, ServerCommand{"npx", []string{"--yes", "--prefer-offline", "--package=typescript@7", "-c", findTSC}, []string{"--lsp", "--stdio"}, nil}},
		{"go", defaults, lsp.Go, false, ServerCommand{"go", []string{"run", "golang.org/x/tools/gopls@v0.25.0", "serve"}, nil, nil}},
		{"shell", defaults, lsp.Shell, false, ServerCommand{"npx", []string{"--yes", "--prefer-offline", "--package=bash-language-server@5", "-c", "command -v bash-language-server"}, []string{"start"}, []string{"SHELLCHECK_PATH="}}},
		{"typescript version", custom, lsp.TypeScript, true, ServerCommand{"/opt/npm/bin/npx", []string{"--yes", "--package=typescript@7.0.2", "--", "tsc", "--version"}, nil, []string{"PATH=/opt/node/bin:/usr/bin:/bin"}}},
		{"go version", custom, lsp.Go, true, ServerCommand{"/opt/go/bin/go", []string{"run", "golang.org/x/tools/gopls@v0.1.0", "version"}, nil, []string{"PATH=/opt/go/bin:/usr/bin:/bin"}}},
		{"shell version", custom, lsp.Shell, true, ServerCommand{"/opt/npm/bin/npx", []string{"--yes", "--package=bash-language-server@4", "--", "bash-language-server", "--version"}, nil, []string{"PATH=/opt/node/bin:/usr/bin:/bin", "SHELLCHECK_PATH="}}},
	}

	for _, c := range cases {
		if got := LanguageServer(c.cfg, c.lang, c.version); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
}

// `lsp warm` and doctor take the entries from LanguageServer; the pool must not add any of its own.
func TestThePoolAddsNothingToTheServerEnvironment(t *testing.T) {
	cfg := loadConfig(t, "[explore.bin]\nnode = \"/opt/node/bin/node\"\ngo = \"/opt/go/bin/go\"\n")

	for _, lang := range lsp.Languages() {
		got, want := languageServerSpec(cfg, lang, t.TempDir()).Env, LanguageServer(cfg, lang, false).Env
		if !slices.Equal(got, want) {
			t.Errorf("%s: env = %q, want %q", lang, got, want)
		}
	}
}

// An empty PATH adds no trailing separator: "PATH=<dir>:" would put the current directory on PATH.
func TestLanguageServerCommandWithAnEmptyPath(t *testing.T) {
	t.Setenv("PATH", "")

	if got := pathWith("/opt/node/bin/node"); !slices.Equal(got, []string{"PATH=/opt/node/bin"}) {
		t.Errorf("env = %q", got)
	}
}

// The server must not run npm to download type packages on its own.
func TestTypeScriptServerAcquiresNoTypings(t *testing.T) {
	spec := languageServerSpec(config.Defaults(), lsp.TypeScript, t.TempDir())

	opts, _ := spec.InitOptions.(map[string]any)
	prefs, _ := opts["userPreferences"].(map[string]any)

	if prefs["disableAutomaticTypeAcquisition"] != true {
		t.Errorf("init options = %+v", spec.InitOptions)
	}
}
