package search

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// errRefused is the error of a file that is not read for its type or its size.
var errRefused = errors.New("no regular file, or too large")

// exhausted reports whether err says that the system has no handle or no memory left.
func exhausted(err error) bool {
	return errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) || errors.Is(err, syscall.ENOMEM)
}

// maxFileSize is the size of the largest file that is searched.
const maxFileSize = 2 << 20

// Every open sets O_CLOEXEC, which package syscall does not do itself: git and the language servers that
// the daemon starts meanwhile would inherit the handle. O_NONBLOCK lets the open of a named pipe return.
const (
	rootFlags = syscall.O_RDONLY | syscall.O_DIRECTORY | syscall.O_CLOEXEC
	dirFlags  = syscall.O_RDONLY | syscall.O_DIRECTORY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
	fileFlags = syscall.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK | syscall.O_CLOEXEC
)

// openRoot opens the root of a search. It is the only open that may follow a link.
func openRoot(name string) (*os.File, error) {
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

// openat is a variable for the tests, which have no other way to an error of the system.
var openat = syscall.Openat

// openAt opens name in the directory at. The caller closes the handle.
func openAt(at int, name string, flags int) (int, error) {
	for {
		fd, err := openat(at, name, flags, 0)
		if !errors.Is(err, syscall.EINTR) {
			return fd, err
		}
	}
}

// openDir opens the directory rel below root, one component per call. The kernel refuses a link at every
// one of them, at the moment of the open, so no check before it can be outrun. Everything that is no
// readable directory is an error; os.Root would follow a link that stays inside.
func openDir(root *os.File, rel string) (*os.File, error) {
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

// readFile reads the file name of dir into buf, which grows when it is too small. Everything but a
// readable regular file of at most maxFileSize bytes is an error. data is the buffer in both cases.
func readFile(dir *os.File, name string, buf []byte) (data []byte, err error) {
	buf = buf[:0]

	fd, err := openAt(int(dir.Fd()), name, fileFlags)
	if err != nil {
		return buf, err
	}

	defer func() { _ = syscall.Close(fd) }()

	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return buf, err
	}

	if st.Mode&syscall.S_IFMT != syscall.S_IFREG || st.Size > maxFileSize {
		return buf, errRefused
	}

	buf = slices.Grow(buf, int(st.Size)+1)

	// The file can grow while it is read, so the bytes that come are counted too.
	for len(buf) <= maxFileSize {
		if len(buf) == cap(buf) {
			buf = slices.Grow(buf, 4096)
		}

		n, err := syscall.Read(fd, buf[len(buf):min(cap(buf), maxFileSize+1)])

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
