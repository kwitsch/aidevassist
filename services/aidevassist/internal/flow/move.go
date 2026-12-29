package flow

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"

	"golang.org/x/sys/unix"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/nofollow"
)

// copiedDir is one directory of the moved tree.
type copiedDir struct {
	rel      string // below the top entry; "" for the top entry itself
	mode     uint32 // source Mode & 0o7777
	mtime    unix.Timespec
	uid, gid uint32
}

// treeCopy copies the entry base of src to the entry tmp of dst.
type treeCopy struct {
	src, dst  *os.File
	base, tmp string
	dirs      []copiedDir
	// dstDev and dstIno are those of dst: a source directory that has them holds the copy.
	dstDev, dstIno uint64
	itself         error // the refusal of a move into itself
}

var errSpecial = errors.New("no regular file, directory or symbolic link")

// retry repeats a raw call that a signal interrupted.
func retry(call func() error) error {
	for {
		if err := call(); !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

// openat opens name in dir through nofollow.Openat.
func openat(dir *os.File, name string, flags int) (*os.File, error) {
	var fd int

	err := retry(func() (err error) {
		fd, err = nofollow.Openat(int(dir.Fd()), name, flags, 0)

		return err
	})
	if err != nil {
		return nil, err
	}

	return os.NewFile(uintptr(fd), filepath.Join(dir.Name(), name)), nil
}

func fstat(f *os.File) (st unix.Stat_t, err error) {
	err = retry(func() error { return unix.Fstat(int(f.Fd()), &st) })

	return st, err
}

// moveAcross moves a file, link or directory to another file system.
func moveAcross(ctx context.Context, from, to string) (err error) {
	// The path text shows only the plain case; copyDir also knows the target's directory by identity.
	itself := fmt.Errorf("cannot move %s into itself", from)
	if inside(from, to) {
		return itself
	}

	src, err := nofollow.Root(filepath.Dir(from))
	if err != nil {
		return err
	}
	defer src.Close()

	dst, err := nofollow.Root(filepath.Dir(to))
	if err != nil {
		return err
	}
	defer dst.Close()

	st, err := fstat(dst)
	if err != nil {
		return err
	}

	c := &treeCopy{
		src: src, dst: dst, base: filepath.Base(from), tmp: ".aidevassist-move-" + rand.Text(),
		dstDev: st.Dev, dstIno: st.Ino, itself: itself,
	}
	renamed := false

	defer func() {
		if !renamed {
			err = errors.Join(err, removeTree(dst, c.tmp, c.dirs))
		}
	}()

	if err := c.copyAll(ctx); err != nil {
		return err
	}

	if err := c.setAttributes(); err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if err := os.Rename(filepath.Join(filepath.Dir(to), c.tmp), to); err != nil {
		return err
	}

	renamed = true

	if err := dst.Sync(); err != nil {
		return err
	}

	if err := removeTree(src, c.base, c.dirs); err != nil {
		return fmt.Errorf("the copy at %s is complete, but the source could not be removed: %w", to, err)
	}

	return nil
}

func (c *treeCopy) failed(rel string, err error) error {
	return fmt.Errorf("copy %q: %w", path.Join(c.base, rel), err)
}

func (c *treeCopy) copyAll(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if err := c.copyEntry(c.src, c.base, c.dst, c.tmp, ""); err != nil {
		return c.failed("", err)
	}

	// The loop body assigns the slice: it grows while it is walked, and intrange would otherwise ask for a
	// range that misses the appended directories.
	for i := 0; i < len(c.dirs); i++ {
		var err error
		if c.dirs, err = c.copyDir(ctx, i); err != nil {
			return err
		}
	}

	return nil
}

// copyDir copies the entries of directory i and returns the slice with the directories found in it.
func (c *treeCopy) copyDir(ctx context.Context, i int) ([]copiedDir, error) {
	rel := c.dirs[i].rel

	from, err := nofollow.Dir(c.src, path.Join(c.base, rel))
	if err != nil {
		return c.dirs, c.failed(rel, err)
	}
	defer from.Close()

	to, err := nofollow.Dir(c.dst, path.Join(c.tmp, rel))
	if err != nil {
		return c.dirs, c.failed(rel, err)
	}
	defer to.Close()

	st, err := fstat(from)
	if err != nil {
		return c.dirs, c.failed(rel, err)
	}

	// The temporary entry lies in dst: a copy of this directory would copy itself without end.
	if st.Dev == c.dstDev && st.Ino == c.dstIno {
		return c.dirs, c.itself
	}

	d := &c.dirs[i]
	d.mode, d.mtime, d.uid, d.gid = st.Mode&0o7777, st.Mtim, st.Uid, st.Gid

	for {
		names, err := from.Readdirnames(1024)

		for _, name := range names {
			if err := ctx.Err(); err != nil {
				return c.dirs, err
			}

			child := path.Join(rel, name)
			if err := c.copyEntry(from, name, to, name, child); err != nil {
				return c.dirs, c.failed(child, err)
			}
		}

		switch {
		case errors.Is(err, io.EOF):
			return c.dirs, nil
		case err != nil:
			return c.dirs, c.failed(rel, err)
		}
	}
}

// copyEntry copies name of dir to copyName of copyDir; rel is its place below the top entry.
func (c *treeCopy) copyEntry(dir *os.File, name string, copyDir *os.File, copyName, rel string) error {
	var st unix.Stat_t

	if err := retry(func() error { return unix.Fstatat(int(dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW) }); err != nil {
		return err
	}

	switch st.Mode & unix.S_IFMT {
	case unix.S_IFDIR:
		if err := retry(func() error { return unix.Mkdirat(int(copyDir.Fd()), copyName, 0o700) }); err != nil {
			return err
		}

		c.dirs = append(c.dirs, copiedDir{rel: rel})

		return nil
	case unix.S_IFLNK:
		return copyLink(dir, name, copyDir, copyName, st.Mtim)
	case unix.S_IFREG:
		return copyFile(dir, name, copyDir, copyName)
	default:
		return errSpecial
	}
}

func copyLink(dir *os.File, name string, copyDir *os.File, copyName string, mtime unix.Timespec) error {
	buf := make([]byte, 256)

	var n int

	for {
		if err := retry(func() (err error) {
			n, err = unix.Readlinkat(int(dir.Fd()), name, buf)

			return err
		}); err != nil {
			return err
		}

		if n < len(buf) {
			break
		}

		buf = make([]byte, 2*len(buf))
	}

	if err := retry(func() error { return unix.Symlinkat(string(buf[:n]), int(copyDir.Fd()), copyName) }); err != nil {
		return err
	}

	return setTime(copyDir, copyName, mtime)
}

func setTime(dir *os.File, name string, mtime unix.Timespec) error {
	times := []unix.Timespec{{Nsec: unix.UTIME_OMIT}, mtime}

	return retry(func() error { return unix.UtimesNanoAt(int(dir.Fd()), name, times, unix.AT_SYMLINK_NOFOLLOW) })
}

// setMode sets mode on f. setuid and setgid stay only with the owner and group of the source.
func setMode(f *os.File, mode, uid, gid uint32) error {
	st, err := fstat(f)
	if err != nil {
		return err
	}

	if st.Uid != uid {
		mode &^= unix.S_ISUID
	}

	if st.Gid != gid {
		mode &^= unix.S_ISGID
	}

	return retry(func() error { return unix.Fchmod(int(f.Fd()), mode) })
}

func copyFile(dir *os.File, name string, copyDir *os.File, copyName string) (err error) {
	in, err := openat(dir, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC)
	if err != nil {
		return err
	}
	defer in.Close()

	st, err := fstat(in)
	if err != nil {
		return err
	}

	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return errSpecial
	}

	var fd int

	if err := retry(func() (err error) {
		fd, err = unix.Openat(int(copyDir.Fd()), copyName,
			unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)

		return err
	}); err != nil {
		return err
	}

	out := os.NewFile(uintptr(fd), filepath.Join(copyDir.Name(), copyName))
	defer func() {
		if closed := out.Close(); err == nil {
			err = closed
		}
	}()

	if _, err := io.Copy(out, in); err != nil {
		return err
	}

	if err := setMode(out, st.Mode&0o7777, st.Uid, st.Gid); err != nil {
		return err
	}

	if err := setTime(copyDir, copyName, st.Mtim); err != nil {
		return err
	}

	return out.Sync()
}

// setAttributes sets those of the copied directories, deepest first.
func (c *treeCopy) setAttributes() error {
	for _, d := range slices.Backward(c.dirs) {
		if err := c.setDirAttributes(d); err != nil {
			return c.failed(d.rel, err)
		}
	}

	return nil
}

func (c *treeCopy) setDirAttributes(d copiedDir) error {
	dir, err := nofollow.Dir(c.dst, path.Join(c.tmp, d.rel))
	if err != nil {
		return err
	}
	defer dir.Close()

	// The time before the mode: "." cannot be resolved without search permission.
	if err := setTime(dir, ".", d.mtime); err != nil {
		return err
	}

	if err := setMode(dir, d.mode, d.uid, d.gid); err != nil {
		return err
	}

	return dir.Sync()
}

// removeTree removes the entry top of parent; dirs are its directories, parents first.
func removeTree(parent *os.File, top string, dirs []copiedDir) error {
	var failed []error

	for _, d := range dirs {
		if d.mode&0o700 != 0o700 {
			if err := makeWritable(parent, path.Join(top, d.rel), d.mode); err != nil {
				failed = append(failed, err)
			}
		}
	}

	if err := os.RemoveAll(filepath.Join(parent.Name(), top)); err != nil {
		return errors.Join(append([]error{err}, failed...)...)
	}

	return nil
}

func makeWritable(parent *os.File, rel string, mode uint32) error {
	dir, err := nofollow.Dir(parent, rel)
	if err != nil {
		return err
	}
	defer dir.Close()

	return retry(func() error { return unix.Fchmod(int(dir.Fd()), mode|0o700) })
}
