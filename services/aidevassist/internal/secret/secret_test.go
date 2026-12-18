package secret

import (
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
		"missing":        {filepath.Join(t.TempDir(), "none"), "read the token"},
		"empty":          {write(t, "\n", 0o600), "empty"},
		"group readable": {write(t, token, 0o640), "0640"},
		"world readable": {write(t, token, 0o644), "0644"},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Read(c.path)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}

			if strings.Contains(err.Error(), token) {
				t.Errorf("error leaks the token: %v", err)
			}
		})
	}
}
