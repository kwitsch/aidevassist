package daemon

import (
	"os"
	"path/filepath"
	"testing"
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

func TestTSServerPrefersTheConfiguredPathThenTheRootThenTheLanguageServersNeighbor(t *testing.T) {
	root := t.TempDir()
	modules := t.TempDir() // node_modules next to the language server package
	tsls := touch(t, filepath.Join(modules, "typescript-language-server", "lib", "cli.mjs"))
	bin := filepath.Join(t.TempDir(), "typescript-language-server")

	if err := os.Symlink(tsls, bin); err != nil {
		t.Fatal(err)
	}

	neighbor := touch(t, filepath.Join(modules, "typescript", "lib", "tsserver.js"))

	path, why := resolveTSServer("", root, bin)
	if path != neighbor || why == "" {
		t.Errorf("neighbor: %q (%s)", path, why)
	}

	local := touch(t, filepath.Join(root, "node_modules", "typescript", "lib", "tsserver.js"))
	if path, _ := resolveTSServer("", root, bin); path != local {
		t.Errorf("root: %q, want %q", path, local)
	}

	configured := touch(t, filepath.Join(t.TempDir(), "tsserver.js"))
	if path, _ := resolveTSServer(configured, root, bin); path != configured {
		t.Errorf("configured: %q, want %q", path, configured)
	}

	// A configured path that does not exist is not silently replaced.
	if path, _ := resolveTSServer("/nonexistent/tsserver.js", root, bin); path != "/nonexistent/tsserver.js" {
		t.Errorf("missing configured path replaced by %q", path)
	}
}

func TestTSServerNotFound(t *testing.T) {
	if path, why := resolveTSServer("", t.TempDir(), "/nonexistent/tsls"); path != "" || why != "" {
		t.Errorf("path %q, why %q; want nothing", path, why)
	}
}
