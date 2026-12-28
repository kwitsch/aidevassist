package search

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/nofollow"
)

// put writes a file below root and makes its directories.
func put(t *testing.T, root, name, content string) {
	t.Helper()

	file := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func link(t *testing.T, target, name string) {
	t.Helper()

	if err := os.Symlink(target, name); err != nil {
		t.Fatal(err)
	}
}

func mustRoot(t *testing.T, dir string) *os.File {
	t.Helper()

	root, err := nofollow.Root(dir)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { root.Close() })

	return root
}

// content reads dir/name below root; ok is false when the directory or the file is refused.
func content(t *testing.T, root *os.File, dir, name string) (text string, ok bool) {
	t.Helper()

	d, err := nofollow.Dir(root, dir)
	if err != nil {
		return "", false
	}
	defer d.Close()

	data, err := readFile(d, name, nil)

	return string(data), err == nil
}
