package secret

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const token = "secret-token-value"

func write(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}

	return path
}

func TestNoPathMeansNoToken(t *testing.T) {
	got, err := Read("")
	if err != nil || got != "" {
		t.Fatalf("%q %v", got, err)
	}
}

func TestReadTrims(t *testing.T) {
	got, err := Read(write(t, " "+token+"\n", 0o600))
	if err != nil || got != token {
		t.Fatalf("%q %v", got, err)
	}
}

func TestReadRefusals(t *testing.T) {
	cases := map[string]struct{ path, want string }{
		"missing":        {filepath.Join(t.TempDir(), "none"), "read the token file: no such file or directory"},
		"empty":          {write(t, "\n", 0o600), "the token file is empty"},
		"group readable": {write(t, token, 0o640), "the token file has mode 0640; it must not be accessible to group or others (chmod 600)"},
		"world readable": {write(t, token, 0o644), "the token file has mode 0644; it must not be accessible to group or others (chmod 600)"},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Read(c.path)
			if err == nil || err.Error() != c.want {
				t.Fatalf("err = %v, want %q", err, c.want)
			}

			// A token that starts with "/" passes as an absolute path, so the path stays out as well.
			if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), c.path) {
				t.Errorf("error leaks the token or the path: %v", err)
			}
		})
	}
}

func TestReadKeepsTheCause(t *testing.T) {
	if _, err := Read(filepath.Join(t.TempDir(), "none")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("err = %v, want fs.ErrNotExist", err)
	}
}
