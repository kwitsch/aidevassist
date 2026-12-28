package search

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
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

	root, err := openRoot(dir)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { root.Close() })

	return root
}

// content reads dir/name below root; ok is false when the directory or the file is refused.
func content(t *testing.T, root *os.File, dir, name string) (text string, ok bool) {
	t.Helper()

	d, err := openDir(root, dir)
	if err != nil {
		return "", false
	}
	defer d.Close()

	data, err := readFile(d, name, nil)

	return string(data), err == nil
}

func TestLinksAreRefusedAtEveryComponent(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "real/sub/a.txt", "text")
	link(t, "real", filepath.Join(dir, "dirlink"))
	link(t, "sub", filepath.Join(dir, "real", "sublink"))
	link(t, "a.txt", filepath.Join(dir, "real", "sub", "filelink"))
	link(t, "nowhere", filepath.Join(dir, "real", "sub", "dangling"))

	root := mustRoot(t, dir)

	if text, ok := content(t, root, "real/sub", "a.txt"); !ok || text != "text" {
		t.Errorf("a plain file: %q, %v", text, ok)
	}

	for _, c := range [][2]string{
		{"dirlink/sub", "a.txt"}, {"real/sublink", "a.txt"}, {"real/sub", "filelink"}, {"real/sub", "dangling"},
		{"real/none", "a.txt"}, {"real/sub", "none"}, {"real/sub/a.txt", "x"}, {"real", "sub"},
	} {
		if text, ok := content(t, root, c[0], c[1]); ok {
			t.Errorf("%s/%s was read: %q", c[0], c[1], text)
		}
	}

	if _, err := openRoot(filepath.Join(dir, "none")); err == nil {
		t.Error("a missing root was opened")
	}
}

func TestTheRootMayBeALink(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "sub/a.txt", "text")

	name := filepath.Join(t.TempDir(), "root")
	link(t, dir, name)

	if text, ok := content(t, mustRoot(t, name), "sub", "a.txt"); !ok || text != "text" {
		t.Errorf("content = %q, %v", text, ok)
	}
}

func TestOnlyRegularFilesUpToTheLimitAreRead(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "d/limit", strings.Repeat("x", 2_097_152))
	put(t, dir, "d/above", strings.Repeat("x", 2_097_153))
	put(t, dir, "d/secret", "x")

	if err := os.Chmod(filepath.Join(dir, "d", "secret"), 0); err != nil {
		t.Fatal(err)
	}

	if err := syscall.Mkfifo(filepath.Join(dir, "d", "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}

	root := mustRoot(t, dir)
	done := make(chan map[string]int, 1)

	go func() {
		sizes := map[string]int{}

		for _, name := range []string{"limit", "above", "secret", "pipe"} {
			if text, ok := content(t, root, "d", name); ok {
				sizes[name] = len(text)
			}
		}

		done <- sizes
	}()

	select {
	case sizes := <-done:
		if os.Geteuid() == 0 {
			delete(sizes, "secret") // root reads every file
		}

		if len(sizes) != 1 || sizes["limit"] != 2_097_152 {
			t.Errorf("sizes = %v, want only the file at the limit", sizes)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("opening a named pipe waits for a writer")
	}
}

// Without O_DIRECTORY the open would wait for a writer.
func TestAPipeInPlaceOfADirectoryIsRefused(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}

	root := mustRoot(t, dir)
	done := make(chan bool, 1)

	go func() {
		d, err := openDir(root, "pipe")
		done <- err != nil

		if err == nil {
			d.Close()
		}
	}()

	select {
	case refused := <-done:
		if !refused {
			t.Error("a named pipe was opened as a directory")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("opening a named pipe as a directory waits for a writer")
	}
}

func TestReadFileUsesTheBuffer(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "a", "first text")
	put(t, dir, "b", "second")

	root := mustRoot(t, dir)

	data, err := readFile(root, "a", make([]byte, 0, 4096))
	if err != nil || string(data) != "first text" {
		t.Fatalf("a = %q, %v", data, err)
	}

	again, err := readFile(root, "b", data)
	if err != nil || string(again) != "second" || &again[0] != &data[0] {
		t.Errorf("b = %q, %v; want it in the same buffer", again, err)
	}

	// The buffer comes back from a failed read too.
	if failed, err := readFile(root, "none", again); err == nil || cap(failed) != cap(again) {
		t.Errorf("a failed read: %v, capacity %d", err, cap(failed))
	}

	// A file can be longer than its size says: those of /proc have the size 0.
	if status, err := readFile(mustRoot(t, "/proc/self"), "status", nil); err != nil || !strings.Contains(string(status), "Name:") {
		t.Errorf("status = %q, %v", status, err)
	}
}

func closesOnExec(t *testing.T, fd uintptr) bool {
	t.Helper()

	flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_GETFD, 0)
	if errno != 0 {
		t.Fatal(errno)
	}

	return flags&syscall.FD_CLOEXEC != 0
}

// git and the language servers start while a search runs; they must not inherit its handles.
func TestHandlesCloseOnExec(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "a/b/c.txt", "x")

	root := mustRoot(t, dir)

	sub, err := openDir(root, "a/b")
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()

	file, err := openAt(int(sub.Fd()), "c.txt", fileFlags)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = syscall.Close(file) }()

	for name, fd := range map[string]uintptr{"root": root.Fd(), "directory": sub.Fd(), "file": uintptr(file)} {
		if !closesOnExec(t, fd) {
			t.Errorf("the handle of the %s has no FD_CLOEXEC", name)
		}
	}
}
