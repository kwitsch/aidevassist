package daemon

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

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

func TestTypeScriptCommand(t *testing.T) {
	t.Setenv("PATH", "/usr/local/bin:/usr/bin:/bin")

	nodeDir := filepath.Join(t.TempDir(), "node", "bin")
	cfg := loadConfig(t, "[explore.bin]\nnpx = \"/opt/npm/bin/npx\"\nnode = \""+filepath.Join(nodeDir, "node")+"\"\n"+
		"[explore.lsp.typescript]\npackage = \"typescript-language-server@4.3.3\"\ntypescript_package = \"typescript@5.6.3\"\n")

	bin, args, env := TypeScriptCommand(cfg, "--version")

	wantArgs := []string{"--yes", "--package=typescript@5.6.3", "--package=typescript-language-server@4.3.3", "--", "typescript-language-server", "--version"}
	wantEnv := []string{"PATH=" + nodeDir + ":/usr/local/bin:/usr/bin:/bin"}

	if bin != "/opt/npm/bin/npx" || !slices.Equal(args, wantArgs) || !slices.Equal(env, wantEnv) {
		t.Errorf("TypeScriptCommand = %q %q %q; want %q %q %q", bin, args, env, "/opt/npm/bin/npx", wantArgs, wantEnv)
	}
}

// An empty PATH adds no trailing separator: "PATH=<dir>:" would put the current directory on PATH.
func TestTypeScriptCommandEmptyPath(t *testing.T) {
	t.Setenv("PATH", "")

	nodeDir := filepath.Join(t.TempDir(), "node", "bin")
	cfg := loadConfig(t, "[explore.bin]\nnode = \""+filepath.Join(nodeDir, "node")+"\"\n")

	_, _, env := TypeScriptCommand(cfg, "--version")

	if want := []string{"PATH=" + nodeDir}; !slices.Equal(env, want) {
		t.Errorf("env = %q, want %q", env, want)
	}
}

func TestTypeScriptCommandDefaults(t *testing.T) {
	bin, args, env := TypeScriptCommand(config.Defaults(), "--version")

	wantArgs := []string{"--yes", "--package=typescript@5", "--package=typescript-language-server", "--", "typescript-language-server", "--version"}

	// A bare node name adds nothing: the child keeps the daemon's PATH.
	if bin != "npx" || !slices.Equal(args, wantArgs) || env != nil {
		t.Errorf("TypeScriptCommand = %q %q %q; want %q %q nil", bin, args, env, "npx", wantArgs)
	}
}
