package dataclass

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// maxLinks is how many links a name may lead over. Linux opens no file behind more of them.
const maxLinks = 40

// TooManyLinks is why a path without a pattern is C3: where it leads is not looked up to the end.
const TooManyLinks = "more than 40 links"

// errRefused ends the way of a name that leads over too many links, and of one whose caller has no time left.
var errRefused = errors.New(TooManyLinks)

// lstat is a variable for the tests, which count its calls.
var lstat = os.Lstat

// Tree classifies paths below one root as they are given and, when they lead to a place inside of it, as that
// place, so that a link does not hide the class. It opens no file. The root and each directory are resolved
// once and every verdict is kept: a file or directory that becomes a link later counts as it was at the first
// look. So a Tree is for one request. It is not safe for concurrent use.
type Tree struct {
	rules    Rules
	root     string
	verdicts map[string]verdict
	dirs     map[string]string // where a directory leads, "" when it leads nowhere
}

type verdict struct {
	class   Class
	pattern string
}

// Below returns the rules for the paths below root.
func (r Rules) Below(root string) *Tree {
	return &Tree{rules: r, root: root, verdicts: map[string]verdict{}, dirs: map[string]string{}}
}

// OfUntil returns the stricter class of name as given and as resolved, with its pattern. Like
// Rules.OfUntil it asks stop before every pattern, and before it follows a link; once stop returns true, the
// class is C3 without a pattern. So is that of a path that leads over too many links. It does not ask without a
// pattern, nor for a path whose class is known already.
func (t *Tree) OfUntil(name string, stop func() bool) (Class, string) {
	if len(t.rules.C2)+len(t.rules.C3) == 0 {
		return C1, ""
	}

	if v, ok := t.verdicts[name]; ok {
		return v.class, v.pattern
	}

	stopped := false
	over := func() bool {
		stopped = stopped || stop()

		return stopped
	}

	class, pattern := t.rules.OfUntil(name, over)

	if class < C3 && !over() {
		target, err := t.resolve(name, over)

		switch {
		case errors.Is(err, errRefused):
			class, pattern = C3, ""
		case err == nil && target != name && filepath.IsLocal(target):
			if c, p := t.rules.OfUntil(target, over); c > class {
				class, pattern = c, p
			}
		}
	}

	if stopped {
		return C3, "" // nothing is known, so nothing is kept
	}

	t.verdicts[name] = verdict{class, pattern}

	return class, pattern
}

// resolve returns where name leads, relative to the root.
func (t *Tree) resolve(name string, stop func() bool) (string, error) {
	base, err := t.directory(".", stop)
	if err != nil {
		return "", err
	}

	name = filepath.Clean(name)

	dir, err := t.directory(filepath.Dir(name), stop)
	if err != nil {
		return "", err
	}

	target, err := follow(dir, filepath.Base(name), stop)
	if err != nil {
		return "", err
	}

	return filepath.Rel(base, target)
}

// directory returns where a directory leads.
func (t *Tree) directory(rel string, stop func() bool) (at string, err error) {
	at, known := t.dirs[rel]

	if !known {
		if rel == "." {
			at, err = filepath.Abs(t.root)
			if err == nil {
				at, err = follow("/", at, stop)
			}
		} else if at, err = t.directory(".", stop); err == nil {
			at, err = follow(at, rel, stop)
		}

		if errors.Is(err, errRefused) {
			return "", err
		}

		if err != nil {
			at = ""
		}

		t.dirs[rel] = at
	}

	if at == "" {
		return "", fs.ErrNotExist
	}

	return at, nil
}

// follow returns where name leads from the directory at, which holds no link: filepath.EvalSymlinks for a caller
// whose time is limited. One name of a hostile repository can lead over 255 links, and each of them over
// thousands of directories.
func follow(at, name string, stop func() bool) (string, error) {
	for links, more := 0, true; more; {
		var part string

		part, name, more = strings.Cut(name, "/")

		switch part {
		case "", ".":
			continue
		case "..":
			at = filepath.Dir(at)

			continue
		}

		next := filepath.Join(at, part)

		info, err := lstat(next)
		if err != nil {
			return "", err
		}

		if info.Mode()&fs.ModeSymlink == 0 {
			if more && !info.IsDir() {
				return "", syscall.ENOTDIR
			}

			at = next

			continue
		}

		if links++; links > maxLinks || stop() {
			return "", errRefused
		}

		target, err := os.Readlink(next)
		if err != nil {
			return "", err
		}

		if filepath.IsAbs(target) {
			at = "/"
		}

		if more {
			target += "/" + name
		}

		name, more = target, true
	}

	return at, nil
}
