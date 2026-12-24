package egress

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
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

// The state after a parent directory was swapped for a symlink past the EvalSymlinks precheck:
// the directory sub of the repository points to a directory outside it that holds secret.
func TestOpenConfinedRefusesAParentSymlinkThatLeavesTheRoot(t *testing.T) {
	home := newRepo(t)
	outside := t.TempDir()
	put(t, outside, "secret", "outside\n")
	mustSymlink(t, outside, filepath.Join(home, "sub"))

	// The open the old code did reaches the file outside the repository.
	old, err := os.OpenFile(filepath.Join(home, "sub", "secret"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatalf("plain open: %v; the fixture must reach the outside file", err)
	}

	data, err := io.ReadAll(old)
	old.Close()

	if err != nil || string(data) != "outside\n" {
		t.Fatalf("plain open read %q (%v), want the outside file", data, err)
	}

	root, err := os.OpenRoot(home)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = root.Close() })

	if f, err := openConfined(root, filepath.Join("sub", "secret")); err == nil {
		f.Close()
		t.Fatal("openConfined followed a parent symlink out of the repository")
	}
}

func TestOpenConfinedRefusesAFinalSymlink(t *testing.T) {
	home := newRepo(t)
	put(t, home, "a.txt", "inside\n")
	mustSymlink(t, "a.txt", filepath.Join(home, "link"))

	root, err := os.OpenRoot(home)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = root.Close() })

	f, err := openConfined(root, "a.txt")
	if err != nil {
		t.Fatalf("regular file: %v", err)
	}
	f.Close()

	if f, err := openConfined(root, "link"); err == nil {
		f.Close()
		t.Fatal("openConfined followed a final symlink (O_NOFOLLOW not honored)")
	}
}

func TestGateReadFilesBlocksWhenTheRepositoryCannotBeOpened(t *testing.T) {
	files, total, b := readFiles(filepath.Join(t.TempDir(), "missing"), []string{"a.go"}, 3)
	wantBlocked(t, b, "origin", "cannot open the repository")

	if files != nil || total != 3 {
		t.Errorf("files %v, total %d; want none and the bytes before", files, total)
	}
}

func TestGateReadFilesWithoutPathsOpensNothing(t *testing.T) {
	files, total, b := readFiles(filepath.Join(t.TempDir(), "missing"), nil, 5)
	if b != nil || len(files) != 0 || total != 5 {
		t.Errorf("readFiles without paths = %v, %d, %+v", files, total, b)
	}
}

// errText is the text of err, "" for nil.
func errText(err error) string {
	if err == nil {
		return ""
	}

	return err.Error()
}

func TestCheckPayloadLimitsPromptPlusFiles(t *testing.T) {
	home := newRepo(t)
	put(t, home, "big.txt", strings.Repeat("x", maxPayload-100))
	put(t, home, "small.txt", strings.Repeat("y", 10))

	over := func(total int) string {
		return fmt.Sprintf("prompt and files hold %d bytes, at most 1048576 are allowed", total)
	}

	for name, c := range map[string]struct {
		prompt string
		paths  []string
		want   string
	}{
		"exact fit":          {strings.Repeat("p", 100), []string{"big.txt"}, ""},
		"one byte more":      {strings.Repeat("p", 101), []string{"big.txt"}, over(maxPayload + 1)},
		"several files fit":  {strings.Repeat("p", 90), []string{"big.txt", "small.txt"}, ""},
		"several files over": {strings.Repeat("p", 91), []string{"big.txt", "small.txt"}, over(maxPayload + 1)},
		"a repeated path":    {"p", []string{"big.txt", "big.txt"}, over(2*(maxPayload-100) + 1)},
		"prompt alone fits":  {strings.Repeat("p", maxPayload), nil, ""},
		"prompt alone over":  {strings.Repeat("p", maxPayload+1), nil, over(maxPayload + 1)},
	} {
		t.Run(name, func(t *testing.T) {
			err := CheckPayload(home, c.prompt, c.paths)
			if got := errText(err); got != c.want {
				t.Errorf("CheckPayload = %q, want %q", got, c.want)
			}

			if b, ok := errors.AsType[*Blocked](err); ok {
				t.Errorf("CheckPayload returned an egress block: %+v", b)
			}
		})
	}
}

func TestCheckPayloadRefusesWhatIsNotARegularFileInsideTheRepository(t *testing.T) {
	home := newRepo(t)
	outside := filepath.Join(t.TempDir(), "outside.txt")

	if err := os.WriteFile(outside, []byte("outside content\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	put(t, home, "secret.txt", "inside content\n")
	put(t, home, "dir/x.go", "package dir\n")
	mustSymlink(t, outside, filepath.Join(home, "out.link"))
	mustSymlink(t, "secret.txt", filepath.Join(home, "in.link"))
	mustSymlink(t, "dir", filepath.Join(home, "dirlink"))

	for _, p := range []string{"out.link", "in.link", "dir", "dirlink/x.go", "missing.txt"} {
		// The exact text: the caller's path and nothing of a file's content or an OS error.
		want := "cannot read " + p + " as a regular file inside the repository"
		if got := errText(CheckPayload(home, "q", []string{"secret.txt", p})); got != want {
			t.Errorf("%s: CheckPayload = %q, want %q", p, got, want)
		}
	}
}

func TestCheckPayloadRefusesAFifoWithoutBlocking(t *testing.T) {
	home := newRepo(t)

	if err := syscall.Mkfifo(filepath.Join(home, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)

	go func() { done <- CheckPayload(home, "q", []string{"pipe"}) }()

	select {
	case err := <-done:
		if got := errText(err); got != "cannot read pipe as a regular file inside the repository" {
			t.Errorf("CheckPayload = %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("CheckPayload blocked on a FIFO without a writer")
	}
}

func TestCheckPayloadRefusesAnUnreadableFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a file without read permission")
	}

	home := newRepo(t)
	put(t, home, "locked.txt", "x\n")

	if err := os.Chmod(filepath.Join(home, "locked.txt"), 0); err != nil {
		t.Fatal(err)
	}

	if got := errText(CheckPayload(home, "q", []string{"locked.txt"})); got != "cannot read locked.txt as a regular file inside the repository" {
		t.Errorf("CheckPayload = %q", got)
	}
}

func TestCheckPayloadNeedsTheRepositoryOnlyForFiles(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")

	if got := errText(CheckPayload(missing, "q", []string{"a.go"})); got != "cannot open the repository" {
		t.Errorf("CheckPayload = %q", got)
	}

	if err := CheckPayload(missing, "q", nil); err != nil {
		t.Errorf("CheckPayload without paths = %v, want nil", err)
	}
}
