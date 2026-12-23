package daemon

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
)

func touch(t *testing.T, path string) string {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte("//"), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

func TestTSServerPrefersTheConfiguredPathThenTheRoot(t *testing.T) {
	root := t.TempDir()

	if path, why := resolveTSServer("", root); path != "" || why != "" {
		t.Errorf("empty root: %q (%s); want nothing", path, why)
	}

	local := touch(t, filepath.Join(root, "node_modules", "typescript", "lib", "tsserver.js"))
	if path, why := resolveTSServer("", root); path != local || why == "" {
		t.Errorf("root: %q (%s), want %q", path, why, local)
	}

	configured := touch(t, filepath.Join(t.TempDir(), "tsserver.js"))
	if path, _ := resolveTSServer(configured, root); path != configured {
		t.Errorf("configured: %q, want %q", path, configured)
	}

	// A configured path that does not exist is not silently replaced.
	if path, _ := resolveTSServer("/nonexistent/tsserver.js", root); path != "/nonexistent/tsserver.js" {
		t.Errorf("missing configured path replaced by %q", path)
	}
}

func TestTSServerNotFound(t *testing.T) {
	if path, why := resolveTSServer("", t.TempDir()); path != "" || why != "" {
		t.Errorf("path %q, why %q; want nothing", path, why)
	}
}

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
		"[explore.lsp.typescript]\npackage = \"typescript-language-server@4\"\ntypescript_package = \"typescript@5.6.3\"\n"+
		"[explore.lsp.go]\npackage = \"golang.org/x/tools/gopls@v0.1.0\"\n[explore.lsp.shell]\npackage = \"bash-language-server@4\"\n")

	cases := []struct {
		name    string
		cfg     *config.Config
		lang    lsp.Language
		version bool
		want    ServerCommand
	}{
		// A bare name adds no environment: the child keeps the daemon's PATH.
		{"typescript", defaults, lsp.TypeScript, false, ServerCommand{"npx", []string{"--yes", "--package=typescript@5", "--package=typescript-language-server", "--", "typescript-language-server", "--stdio"}, nil}},
		{"go", defaults, lsp.Go, false, ServerCommand{"go", []string{"run", "golang.org/x/tools/gopls@v0.25.0", "serve"}, nil}},
		{"shell", defaults, lsp.Shell, false, ServerCommand{"npx", []string{"--yes", "--package=bash-language-server@5", "--", "bash-language-server", "start"}, nil}},
		{"typescript version", custom, lsp.TypeScript, true, ServerCommand{"/opt/npm/bin/npx", []string{"--yes", "--package=typescript@5.6.3", "--package=typescript-language-server@4", "--", "typescript-language-server", "--version"}, []string{"PATH=/opt/node/bin:/usr/bin:/bin"}}},
		{"go version", custom, lsp.Go, true, ServerCommand{"/opt/go/bin/go", []string{"run", "golang.org/x/tools/gopls@v0.1.0", "version"}, []string{"PATH=/opt/go/bin:/usr/bin:/bin"}}},
		{"shell version", custom, lsp.Shell, true, ServerCommand{"/opt/npm/bin/npx", []string{"--yes", "--package=bash-language-server@4", "--", "bash-language-server", "--version"}, []string{"PATH=/opt/node/bin:/usr/bin:/bin"}}},
	}

	for _, c := range cases {
		if got := LanguageServer(c.cfg, c.lang, c.version); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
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
