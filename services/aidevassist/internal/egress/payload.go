package egress

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// maxPayload caps the prompt plus the named files of one generative call. Files are never truncated.
const maxPayload = 1 << 20

// reasonNoRepository refuses a call whose repository root cannot be opened.
const reasonNoRepository = "cannot open the repository"

var reasonTooLarge = fmt.Sprintf("payload exceeds %d bytes", maxPayload)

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

	root, done, ok := openRepo(home)
	if !ok {
		return nil, used, &Blocked{Check: "origin", Reason: reasonNoRepository}
	}

	defer done()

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

// openRepo opens home as the root of every read of one call. done closes it. ok is false when home
// cannot be opened: the reason is logged, and there is nothing to close.
func openRepo(home string) (root *os.Root, done func(), ok bool) {
	root, err := os.OpenRoot(home)
	if err != nil {
		log.Printf("egress: %v", err)

		return nil, nil, false
	}

	return root, func() {
		if err := root.Close(); err != nil {
			log.Printf("egress: %v", err)
		}
	}, true
}

func readFile(root *os.Root, home, p string, remaining int) ([]byte, *Blocked) {
	refused := &Blocked{Check: "origin", Reason: unreadable(p)}

	f, _, ok := openRegular(root, home, p)
	if !ok {
		return nil, refused
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, int64(remaining)+1))
	if err != nil {
		return nil, refused
	}

	if len(data) > remaining {
		return nil, &Blocked{Check: "payload", Reason: reasonTooLarge}
	}

	return data, nil
}

// unreadable is the refusal of a path openRegular rejects.
func unreadable(p string) string {
	return "cannot read " + p + " as a regular file inside the repository"
}

// openRegular opens p below home as a regular file with no symlink anywhere in its path and
// returns its size. ok is false for every other case; then there is no file to close.
func openRegular(root *os.Root, home, p string) (f *os.File, size int64, ok bool) {
	full := filepath.Join(home, p)

	// The static precheck refuses a symlink anywhere below home; the confined open below keeps a
	// later swap inside the repository.
	if resolved, err := filepath.EvalSymlinks(full); err != nil || resolved != full {
		return nil, 0, false
	}

	f, err := openConfined(root, p)
	if err != nil {
		return nil, 0, false
	}

	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		f.Close()

		return nil, 0, false
	}

	return f, info.Size(), true
}

// CheckPayload refuses a generative call before anything runs: when one of paths is not a readable
// regular file inside home with no symlink in its path, or when prompt and files together hold more
// than maxPayload bytes. It takes the sizes from stat and reads no file content.
func CheckPayload(home, prompt string, paths []string) error {
	total := int64(len(prompt))

	if len(paths) > 0 {
		root, done, ok := openRepo(home)
		if !ok {
			return errors.New(reasonNoRepository)
		}

		defer done()

		for _, p := range paths {
			f, size, ok := openRegular(root, home, p)
			if !ok {
				return errors.New(unreadable(p))
			}

			f.Close()

			total += size
		}
	}

	if total > maxPayload {
		return fmt.Errorf("prompt and files hold %d bytes, at most %d are allowed", total, maxPayload)
	}

	return nil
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
