package egress

import (
	"context"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// maxPayload caps one outside call: the caller's text plus all file content. Files are never truncated.
const maxPayload = 1 << 20

const reasonTooLarge = "payload exceeds 1048576 bytes"

// checkPaths blocks a path that is empty, absolute, leaves the repository or is not clean.
func checkPaths(paths []string) *Blocked {
	for _, p := range paths {
		if !filepath.IsLocal(p) || p != filepath.Clean(p) {
			return &Blocked{Check: "origin", Reason: "invalid path: " + p}
		}
	}

	return nil
}

// checkTracked blocks every path that is not an exact name git tracks in home (egress.tracked_only).
func (g *Gate) checkTracked(ctx context.Context, home string, paths []string) *Blocked {
	if !g.TrackedOnly || len(paths) == 0 {
		return nil
	}

	tracked, err := g.Git.Tracked(ctx, home, paths)
	if err != nil {
		log.Printf("egress: %v", err)

		return &Blocked{Check: "origin", Reason: "git ls-files failed"}
	}

	var missing []string

	for _, p := range paths {
		if !tracked[p] {
			missing = append(missing, p)
		}
	}

	if len(missing) > 0 {
		return &Blocked{Check: "origin", Reason: "not tracked by git: " + strings.Join(missing, ", ")}
	}

	return nil
}

// readFiles reads every path below home as a regular file with no symlink in its path, after used
// bytes of the payload are taken. Every open goes through one os.Root on home, so a parent
// directory swapped for a symlink between the precheck and the open cannot lead outside the
// repository. It returns the files and the payload bytes so far; when it blocks it returns no files
// and the bytes before the blocking file. A file that does not fit is never truncated.
func readFiles(home string, paths []string, used int) ([]File, int, *Blocked) {
	files := make([]File, 0, len(paths))
	if len(paths) == 0 {
		return files, used, nil
	}

	root, err := os.OpenRoot(home)
	if err != nil {
		log.Printf("egress: %v", err)

		return nil, used, &Blocked{Check: "origin", Reason: "cannot open the repository"}
	}

	defer func() {
		if err := root.Close(); err != nil {
			log.Printf("egress: %v", err)
		}
	}()

	for _, p := range paths {
		data, b := readFile(root, home, p, maxPayload-used)
		if b != nil {
			return nil, used, b
		}

		files = append(files, File{Path: p, Data: data})
		used += len(data)
	}

	return files, used, nil
}

func readFile(root *os.Root, home, p string, remaining int) ([]byte, *Blocked) {
	refused := &Blocked{Check: "origin", Reason: "cannot read " + p + " as a regular file inside the repository"}
	full := filepath.Join(home, p)

	// The static precheck refuses a symlink anywhere below home; the confined open below keeps a
	// later swap inside the repository.
	if real, err := filepath.EvalSymlinks(full); err != nil || real != full {
		return nil, refused
	}

	f, err := openConfined(root, p)
	if err != nil {
		return nil, refused
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, refused
	}

	data, err := io.ReadAll(io.LimitReader(f, int64(remaining)+1))
	if err != nil {
		return nil, refused
	}

	if len(data) > remaining {
		return nil, &Blocked{Check: "payload", Reason: reasonTooLarge}
	}

	return data, nil
}

// openConfined opens p below root without following a final symlink and without blocking on a
// FIFO. os.Root refuses every path that resolves outside root, including through a parent
// directory that became a symlink. Root.OpenFile does not honor O_NOFOLLOW for a final in-root
// symlink, so the opened file is checked against the link itself.
func openConfined(root *os.Root, p string) (*os.File, error) {
	f, err := root.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}

	link, lerr := root.Lstat(p)
	opened, serr := f.Stat()

	if lerr != nil || serr != nil || link.Mode()&os.ModeSymlink != 0 || !os.SameFile(link, opened) {
		f.Close()

		return nil, errors.New("egress: the final path component is a symlink or changed during the open")
	}

	return f, nil
}
