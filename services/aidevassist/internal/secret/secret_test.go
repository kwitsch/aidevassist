package secret

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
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

// A named pipe with the right mode passes a check of the mode alone, and opening it waits for a
// writer that never comes.
func TestReadRefusesAFifoWithoutBlocking(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)

	go func() {
		_, err := Read(path)
		done <- err
	}()

	select {
	case err := <-done:
		if err == nil || err.Error() != "the token file is not a regular file" {
			t.Errorf("err = %v, want a refusal of what is no regular file", err)
		}
	case <-time.After(5 * time.Second):
		// A writer lets the blocked read end.
		if w, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			w.Close()
		}

		t.Fatal("Read blocks on a named pipe")
	}
}

func TestReadRefusesADirectory(t *testing.T) {
	if _, err := Read(t.TempDir()); err == nil || err.Error() != "the token file is not a regular file" {
		t.Errorf("err = %v, want a refusal of what is no regular file", err)
	}
}

// A file behind a link counts with its own mode, as before.
func TestReadFollowsALink(t *testing.T) {
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(write(t, token, 0o600), link); err != nil {
		t.Fatal(err)
	}

	if got, err := Read(link); err != nil || got != token {
		t.Errorf("a link to a private file: %q %v", got, err)
	}

	open := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(write(t, token, 0o644), open); err != nil {
		t.Fatal(err)
	}

	if _, err := Read(open); err == nil || !strings.Contains(err.Error(), "mode 0644") {
		t.Errorf("a link to a readable file: %v, want the mode refused", err)
	}
}

func TestReadLimitsTheSize(t *testing.T) {
	if got, err := Read(write(t, strings.Repeat("a", maxTokenFile), 0o600)); err != nil || len(got) != maxTokenFile {
		t.Errorf("a file of the largest size: %d bytes, %v", len(got), err)
	}

	_, err := Read(write(t, strings.Repeat("a", maxTokenFile+1), 0o600))
	if err == nil || err.Error() != "the token file holds more than 65536 bytes" {
		t.Errorf("a larger file: %v, want a refusal that names the limit", err)
	}
}

func TestReadKeepsTheCause(t *testing.T) {
	if _, err := Read(filepath.Join(t.TempDir(), "none")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("err = %v, want fs.ErrNotExist", err)
	}
}
