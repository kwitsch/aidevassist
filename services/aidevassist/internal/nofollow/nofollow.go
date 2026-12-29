// Package nofollow opens files below a root without following a link. The kernel refuses a link at every
// component at the moment of the open, so no name can lead out of the root or to a file under another name.
package nofollow

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"
)

// MaxSize is the size of the largest file that Open accepts.
const MaxSize = 2 << 20

// maxPath is the length of the longest path that Clean accepts.
const maxPath = 4096

// errRefused is the error of a file that is not read for its type or its size.
var errRefused = errors.New("no regular file, or too large")

// Exhausted reports whether err says that the system has no handle or no memory left.
func Exhausted(err error) bool {
	return errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) || errors.Is(err, syscall.ENOMEM)
}

// Every open sets O_CLOEXEC, which package syscall does not do itself: git and the language servers that
// the daemon starts meanwhile would inherit the handle. O_NONBLOCK lets the open of a named pipe return.
const (
	rootFlags = syscall.O_RDONLY | syscall.O_DIRECTORY | syscall.O_CLOEXEC
	dirFlags  = syscall.O_RDONLY | syscall.O_DIRECTORY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
	fileFlags = syscall.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK | syscall.O_CLOEXEC
)

// Clean returns name as a clean path below the root. ok is false for what is not below it, the root
// itself, everything in a .git, a name that is not valid UTF-8 and one of more than 4,096 bytes.
func Clean(name string) (rel string, ok bool) {
	rel = filepath.Clean(name)

	return rel, rel != "." && len(rel) <= maxPath && filepath.IsLocal(rel) && utf8.ValidString(rel) && !inGit(rel)
}

// inGit reports whether a component of the path is .git.
func inGit(rel string) bool {
	return strings.Contains(rel, ".git") && slices.Contains(strings.Split(rel, "/"), ".git")
}

// Root opens the root. It is the only open that may follow a link.
func Root(name string) (*os.File, error) {
	for {
		fd, err := syscall.Open(name, rootFlags, 0)
		if errors.Is(err, syscall.EINTR) {
			continue
		}

		if err != nil {
			return nil, fmt.Errorf("open the root: %w", err)
		}

		return os.NewFile(uintptr(fd), name), nil
	}
}

// Openat is a variable for the tests, which have no other way to an error of the system.
var Openat = syscall.Openat

// openAt opens name in the directory at. The caller closes the handle.
func openAt(at int, name string, flags int) (int, error) {
	for {
		fd, err := Openat(at, name, flags, 0)
		if !errors.Is(err, syscall.EINTR) {
			return fd, err
		}
	}
}

// Dir opens the directory rel below root, one component per call. No check before it can be outrun.
// Everything that is no readable directory is an error; os.Root would follow a link that stays inside.
func Dir(root *os.File, rel string) (*os.File, error) {
	at, own := int(root.Fd()), false

	for name := range strings.SplitSeq(rel, "/") {
		fd, err := openAt(at, name, dirFlags)

		if own {
			_ = syscall.Close(at)
		}

		if err != nil {
			return nil, err
		}

		at, own = fd, true
	}

	return os.NewFile(uintptr(at), filepath.Join(root.Name(), rel)), nil
}

// Stamp tells two states of a file apart. It is comparable.
type Stamp struct {
	Dev, Ino uint64
	Size     int64
	// Modified can be set by anyone; Changed is set by the kernel at every change.
	Modified, Changed syscall.Timespec
}

// File is an open regular file.
type File struct {
	fd    int
	stamp Stamp
}

// Open opens the file name of dir: a regular file of at most MaxSize bytes. The caller closes it.
func Open(dir *os.File, name string) (File, error) {
	fd, err := openAt(int(dir.Fd()), name, fileFlags)
	if err != nil {
		return File{}, err
	}

	f := File{fd: fd}

	var st syscall.Stat_t

	err = syscall.Fstat(fd, &st)
	if err == nil && (st.Mode&syscall.S_IFMT != syscall.S_IFREG || st.Size > MaxSize) {
		err = errRefused
	}

	if err != nil {
		f.Close()

		return File{}, err
	}

	f.stamp = Stamp{Dev: st.Dev, Ino: st.Ino, Size: st.Size, Modified: st.Mtim, Changed: st.Ctim}

	return f, nil
}

// Stamp is the state of the file when it was opened, before any read.
func (f File) Stamp() Stamp { return f.stamp }

// Close closes the file.
func (f File) Close() { _ = syscall.Close(f.fd) }

// Read reads the file into buf, which grows when it is too small. It returns the buffer in every case.
func (f File) Read(buf []byte) ([]byte, error) {
	buf = slices.Grow(buf[:0], int(f.stamp.Size)+1)

	// The file can grow while it is read, so the bytes that come are counted too.
	for len(buf) <= MaxSize {
		if len(buf) == cap(buf) {
			buf = slices.Grow(buf, 4096)
		}

		n, err := syscall.Read(f.fd, buf[len(buf):min(cap(buf), MaxSize+1)])

		switch {
		case errors.Is(err, syscall.EINTR):
			continue
		case err != nil:
			return buf, err
		case n == 0:
			return buf, nil
		}

		buf = buf[:len(buf)+n]
	}

	return buf, errRefused
}

// Opener opens files by their path below root and keeps the last directory open, because the next file
// mostly lies in the same one. It is for one goroutine and does not close root.
type Opener struct {
	root *os.File
	rel  string
	dir  *os.File // of rel, nil when it cannot be opened: err says why
	err  error
}

// NewOpener returns an Opener for the files below root.
func NewOpener(root *os.File) *Opener { return &Opener{root: root} }

// Open opens the file rel. The error is that of its directory or of the file.
func (o *Opener) Open(rel string) (File, error) {
	dir, err := o.directory(path.Dir(rel))
	if err != nil {
		return File{}, err
	}

	return Open(dir, path.Base(rel))
}

func (o *Opener) directory(rel string) (*os.File, error) {
	if rel == "." {
		return o.root, nil
	}

	if rel != o.rel {
		o.Close()
		o.dir, o.err = Dir(o.root, rel)
		o.rel = rel
	}

	return o.dir, o.err
}

// Close closes the directory.
func (o *Opener) Close() {
	if o.dir != nil {
		o.dir.Close()
	}

	o.rel, o.dir, o.err = "", nil, nil
}
