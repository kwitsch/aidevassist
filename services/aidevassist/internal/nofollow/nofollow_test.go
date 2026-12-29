package nofollow

import (
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync/atomic"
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

	root, err := Root(dir)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { root.Close() })

	return root
}

// read opens and reads the file name of dir.
func read(dir *os.File, name string, buf []byte) ([]byte, error) {
	f, err := Open(dir, name)
	if err != nil {
		return buf, err
	}
	defer f.Close()

	return f.Read(buf)
}

// content reads dir/name below root; ok is false when the directory or the file is refused.
func content(t *testing.T, root *os.File, dir, name string) (text string, ok bool) {
	t.Helper()

	d, err := Dir(root, dir)
	if err != nil {
		return "", false
	}
	defer d.Close()

	data, err := read(d, name, nil)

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

	if _, err := Root(filepath.Join(dir, "none")); err == nil {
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

	root, before := mustRoot(t, dir), openHandles(t)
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

		// The refused ones were open too.
		if after := openHandles(t); after != before {
			t.Errorf("%d open handles, before %d", after, before)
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
		d, err := Dir(root, "pipe")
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

	data, err := read(root, "a", make([]byte, 0, 4096))
	if err != nil || string(data) != "first text" {
		t.Fatalf("a = %q, %v", data, err)
	}

	again, err := read(root, "b", data)
	if err != nil || string(again) != "second" || &again[0] != &data[0] {
		t.Errorf("b = %q, %v; want it in the same buffer", again, err)
	}

	// A file can be longer than its size says: those of /proc have the size 0.
	if status, err := read(mustRoot(t, "/proc/self"), "status", nil); err != nil || !strings.Contains(string(status), "Name:") {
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

	sub, err := Dir(root, "a/b")
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()

	file, err := Open(sub, "c.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()

	for name, fd := range map[string]uintptr{"root": root.Fd(), "directory": sub.Fd(), "file": uintptr(file.fd)} {
		if !closesOnExec(t, fd) {
			t.Errorf("the handle of the %s has no FD_CLOEXEC", name)
		}
	}
}

func TestExhausted(t *testing.T) {
	for err, want := range map[error]bool{
		syscall.EMFILE: true, syscall.ENFILE: true, syscall.ENOMEM: true, &os.PathError{Op: "readdirent", Err: syscall.ENOMEM}: true,
		syscall.ENOENT: false, syscall.EACCES: false, syscall.ELOOP: false, syscall.ENOTDIR: false, syscall.EIO: false, errRefused: false,
	} {
		if got := Exhausted(err); got != want {
			t.Errorf("Exhausted(%v) = %v, want %v", err, got, want)
		}
	}
}

func TestClean(t *testing.T) {
	long := strings.Repeat("x", 4096)

	for name, want := range map[string]string{
		"a": "a", "a//b": "a/b", "./c": "c", "x/../d": "d", ".gitignore": ".gitignore", "sub/.gitattributes": "sub/.gitattributes", long: long,
		"../x": "", "/abs": "", ".": "", "": "", ".git": "", ".git/config": "", "sub/.git/hooks/x": "", "bad\xff.txt": "", long + "x": "",
	} {
		if rel, ok := Clean(name); ok != (want != "") || ok && rel != want {
			t.Errorf("Clean(%.50q) = %.50q, %v; want %.50q", name, rel, ok, want)
		}
	}
}

func openHandles(t *testing.T) int {
	t.Helper()

	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}

	return len(entries)
}

func TestOpenerKeepsTheLastDirectory(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"top", "a/one", "a/two", "b/one"} {
		put(t, dir, name, name)
	}

	root := mustRoot(t, dir)

	open := Openat
	t.Cleanup(func() { Openat = open })

	var dirs atomic.Int64

	Openat = func(at int, name string, flags int, mode uint32) (int, error) {
		if flags&syscall.O_DIRECTORY != 0 {
			dirs.Add(1)
		}

		return open(at, name, flags, mode)
	}

	before := openHandles(t)
	o := NewOpener(root)

	for _, c := range []struct {
		rel  string
		ok   bool
		dirs int64
	}{{"top", true, 0}, {"a/one", true, 1}, {"a/two", true, 1}, {"a/none", false, 1}, {"none/x", false, 2}, {"none/y", false, 2}, {"b/one", true, 3}, {"a/one", true, 4}} {
		f, err := o.Open(c.rel)
		if (err == nil) != c.ok || dirs.Load() != c.dirs {
			t.Errorf("%s: %v after %d opened directories, want %v and %d", c.rel, err, dirs.Load(), c.ok, c.dirs)
		}

		if err != nil {
			continue
		}

		if text, err := f.Read(nil); err != nil || string(text) != c.rel {
			t.Errorf("%s: %q, %v", c.rel, text, err)
		}

		f.Close()
	}

	o.Close()

	if after := openHandles(t); after != before {
		t.Errorf("%d open handles, before %d", after, before)
	}
}

// Every open fails once; no handle is left behind.
func TestAFailedOpenLeavesNoHandle(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "a/b/c.txt", "x")

	root := mustRoot(t, dir)

	open := Openat
	t.Cleanup(func() { Openat = open })

	before := openHandles(t)

	for failing := range 4 {
		n := 0
		Openat = func(at int, name string, flags int, mode uint32) (int, error) {
			if n++; n == failing+1 {
				return -1, syscall.EMFILE
			}

			return open(at, name, flags, mode)
		}

		o := NewOpener(root)

		f, err := o.Open("a/b/c.txt")
		if err == nil {
			f.Close()
		}

		o.Close()

		if (failing < 3) != Exhausted(err) || openHandles(t) != before {
			t.Errorf("open %d fails: %v, %d handles, before %d", failing+1, err, openHandles(t), before)
		}
	}
}

func TestStamp(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "a", "one")

	root := mustRoot(t, dir)
	stamp := func() Stamp {
		f, err := Open(root, "a")
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()

		return f.Stamp()
	}

	first := stamp()
	if first != stamp() || first.Size != 3 || time.Since(time.Unix(first.Changed.Unix())) > time.Minute {
		t.Errorf("stamp = %+v", first)
	}

	// Another file of the same size and modification time in its place.
	put(t, dir, "b", "two")

	when := time.Unix(first.Modified.Unix())
	if err := errors.Join(os.Chtimes(path.Join(dir, "b"), when, when), os.Rename(path.Join(dir, "b"), path.Join(dir, "a"))); err != nil {
		t.Fatal(err)
	}

	if again := stamp(); again == first || again.Modified != first.Modified || again.Size != first.Size {
		t.Errorf("after the rename %+v, before %+v; want another inode and change time only", again, first)
	}
}
