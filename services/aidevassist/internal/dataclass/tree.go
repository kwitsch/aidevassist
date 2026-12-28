package dataclass

import (
	"io/fs"
	"os"
	"path/filepath"
)

// evalSymlinks is a variable for the tests, which count its calls. It looks at every component of a path from
// the root of the file system on.
var evalSymlinks = filepath.EvalSymlinks

// Tree classifies paths below one root as they are given and, when they lead to a place inside of it, as that
// place, so that a link does not hide the class. It opens no file. The root and each directory are resolved
// once and every verdict is kept, so a Tree is for one request. It is not safe for concurrent use.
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
// class is C3 without a pattern. It does not ask without a pattern, nor for a path whose class is
// known already.
func (t *Tree) OfUntil(name string, stop func() bool) (Class, string) {
	if len(t.rules.C2)+len(t.rules.C3) == 0 {
		return C1, ""
	}

	if v, ok := t.verdicts[name]; ok {
		return v.class, v.pattern
	}

	class, pattern := t.rules.OfUntil(name, stop)

	if class < C3 {
		if stop() {
			return C3, ""
		}

		if target, ok := t.resolve(name); ok && target != name {
			if c, p := t.rules.OfUntil(target, stop); c > class {
				class, pattern = c, p
			}
		}
	}

	if class == C3 && pattern == "" {
		return class, pattern // stopped: nothing is known
	}

	t.verdicts[name] = verdict{class, pattern}

	return class, pattern
}

// resolve returns where name leads, relative to the root; ok is false when it does not resolve or leaves the root.
func (t *Tree) resolve(name string) (rel string, ok bool) {
	base := t.directory(".")
	if base == "" {
		return "", false
	}

	name = filepath.Clean(name)

	dir := t.directory(filepath.Dir(name))
	if dir == "" {
		return "", false
	}

	target := filepath.Join(dir, filepath.Base(name))

	info, err := os.Lstat(target)
	if err == nil && info.Mode()&fs.ModeSymlink != 0 {
		target, err = evalSymlinks(target)
	}

	if err != nil {
		return "", false
	}

	rel, err = filepath.Rel(base, target)

	return rel, err == nil && filepath.IsLocal(rel)
}

// directory returns where a directory leads, "" when it does not resolve.
func (t *Tree) directory(rel string) string {
	if at, known := t.dirs[rel]; known {
		return at
	}

	name := t.root
	if rel != "." {
		name = filepath.Join(t.directory("."), rel)
	}

	at, err := evalSymlinks(name)
	if err != nil {
		at = ""
	}

	t.dirs[rel] = at

	return at
}
