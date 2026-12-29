package flow

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/nofollow"
)

// moveTime has nanoseconds, so that a time cut to seconds or microseconds shows.
var moveTime = time.Date(2020, 1, 2, 3, 4, 5, 123456789, time.UTC)

// moveDirs returns <tmp>, <tmp>/src and <tmp>/dst. The cleanup makes read-only directories removable.
func moveDirs(t *testing.T) (tmp, src, dst string) {
	t.Helper()

	tmp = t.TempDir()
	t.Cleanup(func() {
		_ = filepath.WalkDir(tmp, func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(path, 0o700)
			}

			return nil
		})
	})

	src, dst = filepath.Join(tmp, "src"), filepath.Join(tmp, "dst")
	for _, dir := range []string{src, dst} {
		must(t, os.Mkdir(dir, 0o700))
	}

	return tmp, src, dst
}

func must(t *testing.T, err error) {
	t.Helper()

	if err != nil {
		t.Fatal(err)
	}
}

// snapshot maps every entry below root to its mode and its content or link text. Only a readable
// regular file is read: a named pipe would block.
func snapshot(t *testing.T, root string) map[string]string {
	t.Helper()

	got := map[string]string{}
	must(t, filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		info, err := os.Lstat(path)
		if err != nil {
			return err
		}

		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}

		got[rel] = info.Mode().String()

		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			text, err := os.Readlink(path)
			got[rel] += " " + text

			return err
		case info.Mode().IsRegular() && info.Mode().Perm()&0o400 != 0:
			data, err := os.ReadFile(path)
			got[rel] += " " + string(data)

			return err
		}

		return nil
	}))

	return got
}

func equalSnapshot(t *testing.T, want map[string]string, root string) {
	t.Helper()

	got := snapshot(t, root)
	if len(got) != len(want) {
		t.Errorf("%d entries below %s, want %d", len(got), root, len(want))
	}

	for name, entry := range want {
		if got[name] != entry {
			t.Errorf("%s is %.80q, want %.80q", name, got[name], entry)
		}
	}
}

func emptyDir(t *testing.T, dir string) {
	t.Helper()

	entries, err := os.ReadDir(dir)
	must(t, err)

	if len(entries) != 0 {
		t.Errorf("left in %s: %v", dir, entries)
	}
}

// nothingMoved checks that the source is complete and that dst has no target and no temporary entry.
func nothingMoved(t *testing.T, want map[string]string, src, dst string) {
	t.Helper()

	equalSnapshot(t, want, src)
	emptyDir(t, dst)
}

// hookFileOpens calls hook before every open of a file; an error of hook is the result of the open.
func hookFileOpens(t *testing.T, hook func(name string) error) {
	t.Helper()

	old := nofollow.Openat
	t.Cleanup(func() { nofollow.Openat = old })

	nofollow.Openat = func(dirfd int, path string, flags int, mode uint32) (int, error) {
		if flags&syscall.O_DIRECTORY == 0 {
			if err := hook(path); err != nil {
				return -1, err
			}
		}

		return old(dirfd, path, flags, mode)
	}
}

// moveWithDeadline moves and fails the test when the move blocks.
func moveWithDeadline(t *testing.T, from, to string) error {
	t.Helper()

	done := make(chan error, 1)
	go func() { done <- moveAcross(context.Background(), from, to) }()

	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("moveAcross blocks")

		return nil
	}
}

func lstat(t *testing.T, path string) fs.FileInfo {
	t.Helper()

	info, err := os.Lstat(path)
	must(t, err)

	return info
}

func TestMoveAcrossTreeWithLinks(t *testing.T) {
	tmp, src, dst := moveDirs(t)
	writeFile(t, tmp, "outside/keep", "keep")
	writeFile(t, src, "tree/f", "f")

	from, to := filepath.Join(src, "tree"), filepath.Join(dst, "tree")
	links := map[string]string{"rel": "f", "abs": filepath.Join(tmp, "outside", "keep"), "dangling": "nowhere", "dir": "../../outside"}
	mtime, err := unix.TimeToTimespec(moveTime)
	must(t, err)

	for name, text := range links {
		link := filepath.Join(from, name)
		must(t, os.Symlink(text, link))
		must(t, unix.UtimesNanoAt(unix.AT_FDCWD, link, []unix.Timespec{{Nsec: unix.UTIME_OMIT}, mtime}, unix.AT_SYMLINK_NOFOLLOW))
	}

	must(t, moveAcross(context.Background(), from, to))

	for name, text := range links {
		got, err := os.Readlink(filepath.Join(to, name))
		must(t, err)

		if info := lstat(t, filepath.Join(to, name)); got != text || !info.ModTime().Equal(moveTime) {
			t.Errorf("%s is %q of %v", name, got, info.ModTime())
		}
	}

	if readFile(t, tmp, "outside/keep") != "keep" || exists(from) {
		t.Error("the outside file changed or the source is still there")
	}
}

func TestMoveAcrossLinkAsFrom(t *testing.T) {
	tmp, src, dst := moveDirs(t)
	writeFile(t, tmp, "outside/keep", "keep")

	outside := filepath.Join(tmp, "outside")
	from, to := filepath.Join(src, "link"), filepath.Join(dst, "link")
	must(t, os.Symlink(outside, from))
	want := snapshot(t, outside)

	must(t, moveAcross(context.Background(), from, to))

	if got, err := os.Readlink(to); err != nil || got != outside || exists(from) {
		t.Errorf("target %q, %v; source there: %v", got, err, exists(from))
	}

	equalSnapshot(t, want, outside)
}

func TestMoveAcrossModesAndTimes(t *testing.T) {
	_, src, dst := moveDirs(t)
	from, to := filepath.Join(src, "tree"), filepath.Join(dst, "tree")
	modes := map[string]fs.FileMode{
		"exe": 0o755, "readonly": 0o444, "setuid": os.ModeSetuid | 0o755,
		"sticky": fs.ModeDir | os.ModeSticky | 0o755, "setgid": fs.ModeDir | os.ModeSetgid | 0o755,
	}

	for name, mode := range modes {
		path := filepath.Join(from, name)
		if mode.IsDir() {
			writeFile(t, from, name+"/f", "f")
		} else {
			writeFile(t, from, name, "content") // writing clears setuid
		}

		must(t, os.Chmod(path, mode&^fs.ModeDir))
		must(t, os.Chtimes(path, moveTime, moveTime))
	}

	must(t, moveAcross(context.Background(), from, to))

	for name, mode := range modes {
		if info := lstat(t, filepath.Join(to, name)); info.Mode() != mode || !info.ModTime().Equal(moveTime) {
			t.Errorf("%s is %v of %v, want %v", name, info.Mode(), info.ModTime(), mode)
		}
	}
}

// otherGroup returns a group of the user that new files below dir do not get.
func otherGroup(t *testing.T, dir string) int {
	t.Helper()

	writeFile(t, dir, "probe", "")

	stat, ok := lstat(t, filepath.Join(dir, "probe")).Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("no stat of the system")
	}

	groups, err := os.Getgroups()
	must(t, err)

	i := slices.IndexFunc(groups, func(gid int) bool { return gid != int(stat.Gid) })
	if i < 0 {
		t.Skip("the user has no supplementary group")
	}

	return groups[i]
}

// A test cannot give a file another owner, so it names another owner of the source.
func TestMoveAcrossSetuidOnlyForTheSameOwner(t *testing.T) {
	_, src, _ := moveDirs(t)
	writeFile(t, src, "f", "f")

	path := filepath.Join(src, "f")
	f, err := os.Open(path)
	must(t, err)

	defer f.Close()

	stat, ok := lstat(t, path).Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("no stat of the system")
	}

	for _, c := range []struct {
		uid  uint32
		want fs.FileMode
	}{
		{stat.Uid + 1, 0o755},
		{stat.Uid, os.ModeSetuid | 0o755},
	} {
		must(t, setMode(f, 0o4755, c.uid, stat.Gid))

		if mode := lstat(t, path).Mode(); mode != c.want {
			t.Errorf("owner %d of the source: mode %v, want %v", c.uid, mode, c.want)
		}
	}
}

func TestMoveAcrossSetgidOfAnotherGroup(t *testing.T) {
	tmp, src, dst := moveDirs(t)
	gid := otherGroup(t, tmp)
	writeFile(t, src, "f", "f")

	from, to := filepath.Join(src, "f"), filepath.Join(dst, "f")
	must(t, os.Chown(from, -1, gid))
	must(t, os.Chmod(from, os.ModeSetgid|0o750))

	must(t, moveAcross(context.Background(), from, to))

	if mode := lstat(t, to).Mode(); mode != 0o750 {
		t.Errorf("mode %v, want %v", mode, fs.FileMode(0o750))
	}
}

func TestMoveAcrossEmptyDirectoryWithoutSearch(t *testing.T) {
	_, src, dst := moveDirs(t)
	from, to := filepath.Join(src, "tree"), filepath.Join(dst, "tree")
	empty := filepath.Join(from, "empty")
	must(t, os.MkdirAll(empty, 0o700))
	must(t, os.Chtimes(empty, moveTime, moveTime))
	must(t, os.Chmod(empty, 0o400))

	must(t, moveAcross(context.Background(), from, to))

	if info := lstat(t, filepath.Join(to, "empty")); info.Mode() != fs.ModeDir|0o400 || !info.ModTime().Equal(moveTime) {
		t.Errorf("%v of %v", info.Mode(), info.ModTime())
	}
}

func TestMoveAcrossManyNames(t *testing.T) {
	_, src, dst := moveDirs(t)

	for i := range 1100 {
		writeFile(t, src, fmt.Sprintf("tree/f%04d", i), "x")
	}

	want := snapshot(t, src)

	must(t, moveAcross(context.Background(), filepath.Join(src, "tree"), filepath.Join(dst, "tree")))
	equalSnapshot(t, want, dst)

	if exists(filepath.Join(src, "tree")) {
		t.Error("the source is still there")
	}
}

func TestMoveAcrossLinkTextLengths(t *testing.T) {
	_, src, dst := moveDirs(t)
	from := filepath.Join(src, "tree")
	must(t, os.Mkdir(from, 0o700))

	for _, n := range []int{255, 256, 257, 1000} {
		must(t, os.Symlink(strings.Repeat("x", n), filepath.Join(from, strconv.Itoa(n))))
	}

	want := snapshot(t, src)

	must(t, moveAcross(context.Background(), from, filepath.Join(dst, "tree")))
	equalSnapshot(t, want, dst)
}

func TestMoveAcrossReadOnlyDirectories(t *testing.T) {
	_, src, dst := moveDirs(t)
	from := filepath.Join(src, "tree")
	writeFile(t, from, "f", "f")
	writeFile(t, from, "sub/g", "g")
	must(t, os.Chmod(filepath.Join(from, "sub"), 0o555))
	must(t, os.Chmod(from, 0o555))
	want := snapshot(t, src)

	must(t, moveAcross(context.Background(), from, filepath.Join(dst, "tree")))
	equalSnapshot(t, want, dst)

	if exists(from) {
		t.Error("the source is still there")
	}
}

func TestMoveAcrossLargeFile(t *testing.T) {
	_, src, dst := moveDirs(t)
	data := make([]byte, 3<<20+17)

	for i := range data {
		data[i] = byte(i % 251)
	}

	must(t, os.WriteFile(filepath.Join(src, "big"), data, 0o600))
	must(t, moveAcross(context.Background(), filepath.Join(src, "big"), filepath.Join(dst, "big")))

	got, err := os.ReadFile(filepath.Join(dst, "big"))
	must(t, err)

	if !bytes.Equal(got, data) {
		t.Errorf("%d bytes differ from the %d of the source", len(got), len(data))
	}
}

func TestMoveAcrossSpecialFiles(t *testing.T) {
	pipe := func(path string) error { return syscall.Mkfifo(path, 0o600) }
	socket := func(path string) error { return syscall.Mknod(path, syscall.S_IFSOCK|0o600, 0) }

	for name, c := range map[string]struct {
		make          func(string) error
		special, from string
	}{
		"pipe in a tree":   {pipe, "tree/special", "tree"},
		"pipe as from":     {pipe, "special", "special"},
		"socket in a tree": {socket, "tree/special", "tree"},
	} {
		t.Run(name, func(t *testing.T) {
			_, src, dst := moveDirs(t)
			writeFile(t, src, "tree/f", "f")
			must(t, c.make(filepath.Join(src, c.special)))
			want := snapshot(t, src)

			err := moveWithDeadline(t, filepath.Join(src, c.from), filepath.Join(dst, c.from))
			if err == nil || !strings.Contains(err.Error(), "special") {
				t.Errorf("error %v", err)
			}

			nothingMoved(t, want, src, dst)
		})
	}
}

// swapAtOpen replaces the source file tree/f by what replace makes, right before it is opened.
func swapAtOpen(t *testing.T, src string, replace func(path string) error) {
	t.Helper()

	f := filepath.Join(src, "tree", "f")
	hookFileOpens(t, func(name string) error {
		if name == "f" {
			must(t, os.Remove(f))
			must(t, replace(f))
		}

		return nil
	})
}

func TestMoveAcrossSwappedForLink(t *testing.T) {
	tmp, src, dst := moveDirs(t)
	writeFile(t, tmp, "outside", "outside")
	writeFile(t, src, "tree/f", "f")
	swapAtOpen(t, src, func(path string) error { return os.Symlink(filepath.Join(tmp, "outside"), path) })

	if err := moveAcross(context.Background(), filepath.Join(src, "tree"), filepath.Join(dst, "tree")); err == nil {
		t.Error("no error")
	}

	emptyDir(t, dst)

	if readFile(t, tmp, "outside") != "outside" {
		t.Error("the outside file changed")
	}
}

func TestMoveAcrossSwappedForPipe(t *testing.T) {
	_, src, dst := moveDirs(t)
	writeFile(t, src, "tree/f", "f")
	swapAtOpen(t, src, func(path string) error { return syscall.Mkfifo(path, 0o600) })

	if err := moveWithDeadline(t, filepath.Join(src, "tree"), filepath.Join(dst, "tree")); err == nil {
		t.Error("no error")
	}

	emptyDir(t, dst)
}

func TestMoveAcrossUnreadableInjected(t *testing.T) {
	_, src, dst := moveDirs(t)

	for _, name := range []string{"tree/a", "tree/secret", "tree/sub/b"} {
		writeFile(t, src, name, name)
	}

	want := snapshot(t, src)
	hookFileOpens(t, func(name string) error {
		if name == "secret" {
			return syscall.EACCES
		}

		return nil
	})

	err := moveAcross(context.Background(), filepath.Join(src, "tree"), filepath.Join(dst, "tree"))
	if !errors.Is(err, syscall.EACCES) {
		t.Errorf("error %v", err)
	}

	nothingMoved(t, want, src, dst)
}

func TestMoveAcrossUnreadableReal(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}

	_, src, dst := moveDirs(t)
	writeFile(t, src, "tree/secret", "s")
	must(t, os.Chmod(filepath.Join(src, "tree", "secret"), 0))
	want := snapshot(t, src)

	err := moveAcross(context.Background(), filepath.Join(src, "tree"), filepath.Join(dst, "tree"))
	if !errors.Is(err, fs.ErrPermission) {
		t.Errorf("error %v", err)
	}

	nothingMoved(t, want, src, dst)
}

func TestMoveAcrossCancelled(t *testing.T) {
	for name, from := range map[string]string{"a tree": "tree", "a file": "tree/f"} {
		t.Run(name, func(t *testing.T) {
			_, src, dst := moveDirs(t)
			writeFile(t, src, "tree/f", "f")
			want := snapshot(t, src)
			opens := 0
			hookFileOpens(t, func(string) error {
				opens++

				return nil
			})

			ctx, cancel := context.WithCancel(context.Background())
			cancel()

			err := moveAcross(ctx, filepath.Join(src, from), filepath.Join(dst, "to"))
			if !errors.Is(err, context.Canceled) || opens != 0 {
				t.Errorf("error %v after %d opens", err, opens)
			}

			nothingMoved(t, want, src, dst)
		})
	}
}

func TestMoveAcrossCancelledBetweenEntries(t *testing.T) {
	_, src, dst := moveDirs(t)

	for _, name := range []string{"tree/a", "tree/b", "tree/c"} {
		writeFile(t, src, name, name)
	}

	want := snapshot(t, src)
	ctx, cancel := context.WithCancel(context.Background())
	opens := 0
	hookFileOpens(t, func(string) error {
		if opens++; opens == 2 {
			cancel()
		}

		return nil
	})

	err := moveAcross(ctx, filepath.Join(src, "tree"), filepath.Join(dst, "tree"))
	if !errors.Is(err, context.Canceled) || opens != 2 {
		t.Errorf("error %v after %d opens", err, opens)
	}

	nothingMoved(t, want, src, dst)
}

func TestMoveAcrossCancelledAtTheOnlyFile(t *testing.T) {
	_, src, dst := moveDirs(t)
	writeFile(t, src, "f", "f")
	want := snapshot(t, src)
	ctx, cancel := context.WithCancel(context.Background())
	hookFileOpens(t, func(string) error {
		cancel()

		return nil
	})

	err := moveAcross(ctx, filepath.Join(src, "f"), filepath.Join(dst, "f"))
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error %v", err)
	}

	nothingMoved(t, want, src, dst)
}

func TestMoveAcrossInterruptedCall(t *testing.T) {
	_, src, dst := moveDirs(t)
	writeFile(t, src, "tree/f", "content")
	interrupted := false
	hookFileOpens(t, func(name string) error {
		if name == "f" && !interrupted {
			interrupted = true

			return syscall.EINTR
		}

		return nil
	})

	must(t, moveAcross(context.Background(), filepath.Join(src, "tree"), filepath.Join(dst, "tree")))

	if readFile(t, dst, "tree/f") != "content" || !interrupted {
		t.Error("the interrupted open was not repeated")
	}
}

func TestMoveAcrossRenameFails(t *testing.T) {
	_, src, dst := moveDirs(t)
	writeFile(t, src, "tree/readonly/f", "f")
	must(t, os.Chmod(filepath.Join(src, "tree", "readonly"), 0o555))
	writeFile(t, dst, "tree/old", "old")
	want, old := snapshot(t, src), snapshot(t, dst)

	if err := moveAcross(context.Background(), filepath.Join(src, "tree"), filepath.Join(dst, "tree")); err == nil {
		t.Error("no error")
	}

	equalSnapshot(t, want, src)
	equalSnapshot(t, old, dst)
}

// failRemoval moves name out of src, which does not allow to remove it.
func failRemoval(t *testing.T, src, dst, name string) {
	t.Helper()

	to := filepath.Join(dst, name)
	must(t, os.Chmod(src, 0o500))

	err := moveAcross(context.Background(), filepath.Join(src, name), to)
	message := "the copy at " + to + " is complete, but the source could not be removed"

	if err == nil || !strings.Contains(err.Error(), message) || !errors.Is(err, fs.ErrPermission) {
		t.Errorf("error %v", err)
	}
}

func TestMoveAcrossRemovalFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes from every directory")
	}

	t.Run("a directory", func(t *testing.T) {
		_, src, dst := moveDirs(t)
		writeFile(t, src, "tree/f", "f")
		writeFile(t, src, "tree/sub/g", "g")
		want := snapshot(t, filepath.Join(src, "tree"))

		failRemoval(t, src, dst, "tree")
		equalSnapshot(t, want, filepath.Join(dst, "tree"))
		emptyDir(t, filepath.Join(src, "tree"))
	})

	t.Run("a file", func(t *testing.T) {
		_, src, dst := moveDirs(t)
		writeFile(t, src, "f", "f")

		failRemoval(t, src, dst, "f")

		if readFile(t, src, "f") != "f" || readFile(t, dst, "f") != "f" {
			t.Error("content changed")
		}
	})
}

func TestMoveAcrossIntoItself(t *testing.T) {
	_, src, _ := moveDirs(t)
	writeFile(t, src, "tree/f", "f")
	want := snapshot(t, src)

	// Without the refusal the copy would go on inside itself.
	if err := moveWithDeadline(t, filepath.Join(src, "tree"), filepath.Join(src, "tree", "sub")); err == nil {
		t.Error("no error")
	}

	equalSnapshot(t, want, src)
}

// The parent of the target lies in the source only through a link, which the path text does not show.
func TestMoveAcrossIntoItselfByAnotherPath(t *testing.T) {
	tmp, src, _ := moveDirs(t)
	writeFile(t, src, "tree/f", "f")

	from, link := filepath.Join(src, "tree"), filepath.Join(tmp, "link")
	sub := filepath.Join(from, "sub")
	must(t, os.Mkdir(sub, 0o700))
	must(t, os.Symlink(sub, link))
	want := snapshot(t, src)

	// Without the refusal the copy goes on inside itself until the deadline.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	err := moveAcross(ctx, from, filepath.Join(link, "x"))
	if message := "cannot move " + from + " into itself"; err == nil || err.Error() != message {
		t.Errorf("error %.300v, want %q", err, message)
	}

	equalSnapshot(t, want, src)
	emptyDir(t, sub)
}

// The attributes of the directories are set before the rename: a failure there leaves no target. That
// pass opens each copied directory a second time.
func TestMoveAcrossAttributesFail(t *testing.T) {
	_, src, dst := moveDirs(t)
	writeFile(t, src, "tree/f", "f")

	want := snapshot(t, src)
	old := nofollow.Openat

	t.Cleanup(func() { nofollow.Openat = old })

	opens := 0
	nofollow.Openat = func(fd int, path string, flags int, mode uint32) (int, error) {
		if flags&syscall.O_DIRECTORY != 0 && strings.HasPrefix(path, ".aidevassist-move-") {
			if opens++; opens == 2 {
				return -1, syscall.EACCES
			}
		}

		return old(fd, path, flags, mode)
	}

	err := moveAcross(context.Background(), filepath.Join(src, "tree"), filepath.Join(dst, "tree"))
	if !errors.Is(err, syscall.EACCES) {
		t.Errorf("err = %v, want EACCES", err)
	}

	nothingMoved(t, want, src, dst)
}

func TestMoveAcrossDropsSetgidOfAnotherGroupOnDirectory(t *testing.T) {
	tmp, src, dst := moveDirs(t)
	gid := otherGroup(t, tmp)
	dir := filepath.Join(src, "d")

	must(t, os.Mkdir(dir, 0o700))
	must(t, os.Chown(dir, -1, gid))
	must(t, os.Chmod(dir, os.ModeSetgid|0o750))
	must(t, moveAcross(context.Background(), dir, filepath.Join(dst, "d")))

	if mode := lstat(t, filepath.Join(dst, "d")).Mode(); mode != os.ModeDir|0o750 {
		t.Errorf("mode = %v, want %v", mode, os.ModeDir|0o750)
	}
}

func TestMoveAcrossClosesItsHandles(t *testing.T) {
	_, src, dst := moveDirs(t)
	count := func() int {
		entries, err := os.ReadDir("/proc/self/fd")
		must(t, err)

		return len(entries)
	}

	writeFile(t, src, "a/sub/f", "f")
	writeFile(t, src, "b/sub/f", "f")

	// The first move also opens what the runtime keeps for polling.
	must(t, moveAcross(context.Background(), filepath.Join(src, "a"), filepath.Join(dst, "a")))

	before := count()

	must(t, moveAcross(context.Background(), filepath.Join(src, "b"), filepath.Join(dst, "b")))

	if after := count(); after != before {
		t.Errorf("open handles = %d, want %d", after, before)
	}
}
