package egress

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
)

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()

	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

// newRepo returns the resolved path of a new, empty repository.
func newRepo(t *testing.T) string {
	t.Helper()

	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	gitIn(t, dir, "init", "-q")

	return dir
}

// put writes name below dir, creating parent directories.
func put(t *testing.T, dir, name, content string) {
	t.Helper()

	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func commitAll(t *testing.T, dir string) {
	t.Helper()

	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-q", "-m", "c")
}

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()

	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func wantBlocked(t *testing.T, b *Blocked, check, reason string) {
	t.Helper()

	if b == nil || b.Check != check || b.Reason != reason {
		t.Fatalf("blocked = %+v, want %s: %s", b, check, reason)
	}
}

func TestGatePayloadCapIsOneMebibyte(t *testing.T) {
	if maxPayload != 1<<20 || reasonTooLarge != "payload exceeds 1048576 bytes" {
		t.Errorf("maxPayload = %d, reason %q", maxPayload, reasonTooLarge)
	}
}

func TestGateCheckPathsRejectsNonLocalAndUncleanPaths(t *testing.T) {
	if b := checkPaths([]string{"a.go", "sub/b.go", "with space ü.txt"}); b != nil {
		t.Fatalf("valid paths blocked: %+v", b)
	}

	for _, p := range []string{"", "../x", "/etc/passwd", "a/../b", "./a", "a/", "sub//b"} {
		wantBlocked(t, checkPaths([]string{"a.go", p}), "origin", "invalid path: "+p)
	}
}

func TestGateCheckTracked(t *testing.T) {
	home := newRepo(t)
	put(t, home, "a.go", "package a\n")
	put(t, home, "sub/x.go", "package sub\n")
	commitAll(t, home)
	put(t, home, "u.go", "package a\n")
	put(t, home, "v.go", "package a\n")

	g := &Gate{Git: projcfg.ExecGit{Bin: "git"}, TrackedOnly: true}
	ctx := context.Background()

	if b := g.checkTracked(ctx, home, []string{"a.go", "sub/x.go"}); b != nil {
		t.Fatalf("tracked files blocked: %+v", b)
	}

	wantBlocked(t, g.checkTracked(ctx, home, []string{"a.go", "u.go", "v.go"}), "origin", "not tracked by git: u.go, v.go")
	wantBlocked(t, g.checkTracked(ctx, home, []string{"sub"}), "origin", "not tracked by git: sub")

	g.Git.Bin = "/nonexistent/git"
	wantBlocked(t, g.checkTracked(ctx, home, []string{"a.go"}), "origin", "git ls-files failed")

	g.TrackedOnly = false
	if b := g.checkTracked(ctx, home, []string{"u.go"}); b != nil {
		t.Fatalf("tracked_only off still checked: %+v", b)
	}
}

func TestGateReadFilesReturnsTheExactBytes(t *testing.T) {
	home := newRepo(t)
	put(t, home, "a.go", "package a\n")
	put(t, home, "sub/b.txt", "hello\n")

	files, total, b := readFiles(home, []string{"a.go", "sub/b.txt"}, 7)
	if b != nil {
		t.Fatalf("blocked: %+v", b)
	}

	if len(files) != 2 || files[0].Path != "a.go" || string(files[0].Data) != "package a\n" ||
		files[1].Path != "sub/b.txt" || string(files[1].Data) != "hello\n" {
		t.Errorf("files = %+v", files)
	}

	if total != 7+10+6 {
		t.Errorf("total = %d, want 23", total)
	}
}

func TestGateReadFilesRefusesWhatIsNotARegularFileInsideTheRepository(t *testing.T) {
	home := newRepo(t)
	outside := filepath.Join(t.TempDir(), "outside.txt")

	if err := os.WriteFile(outside, []byte("outside\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	put(t, home, "secret.txt", "inside\n")
	put(t, home, "dir/x.go", "package dir\n")
	mustSymlink(t, outside, filepath.Join(home, "out.link"))
	mustSymlink(t, "secret.txt", filepath.Join(home, "in.link"))
	mustSymlink(t, "dir", filepath.Join(home, "dirlink"))

	for _, p := range []string{"out.link", "in.link", "dir", "dirlink/x.go", "missing.txt"} {
		_, _, b := readFiles(home, []string{p}, 0)
		wantBlocked(t, b, "origin", "cannot read "+p+" as a regular file inside the repository")
	}
}

func TestGateReadFilesRefusesAFifoWithoutBlocking(t *testing.T) {
	home := newRepo(t)

	if err := syscall.Mkfifo(filepath.Join(home, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}

	done := make(chan *Blocked, 1)

	go func() {
		_, _, b := readFiles(home, []string{"pipe"}, 0)
		done <- b
	}()

	select {
	case b := <-done:
		wantBlocked(t, b, "origin", "cannot read pipe as a regular file inside the repository")
	case <-time.After(5 * time.Second):
		t.Fatal("readFiles blocked on a FIFO without a writer")
	}
}

func TestGateReadFilesNeverTruncates(t *testing.T) {
	home := newRepo(t)
	put(t, home, "big.txt", string(bytes.Repeat([]byte("x"), maxPayload-100)))

	files, total, b := readFiles(home, []string{"big.txt"}, 100)
	if b != nil || total != maxPayload || len(files) != 1 || len(files[0].Data) != maxPayload-100 {
		t.Fatalf("exact fit: files %d, total %d, blocked %+v", len(files), total, b)
	}

	files, total, b = readFiles(home, []string{"big.txt"}, 101)
	wantBlocked(t, b, "payload", reasonTooLarge)

	if files != nil || total != 101 {
		t.Errorf("over the cap: files %d, total %d; want none and the bytes before the file", len(files), total)
	}
}
