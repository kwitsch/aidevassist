package search

import (
	"cmp"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"
)

// ignoreNames are the kinds of ignore files; every file of an earlier kind comes before those of a later
// one.
var ignoreNames = [3]string{".rgignore", ".ignore", ".gitignore"}

// gitKind is the place of .gitignore in ignoreNames. git applies that file to the root repository
// itself, so it is read in walked repositories only.
const gitKind = 2

// cleanNames returns the names as clean paths below the root. It leaves out what is not below it, the
// root itself, everything in a .git and names that are not valid UTF-8.
func cleanNames(names []string) []string {
	out := make([]string, 0, len(names))

	for _, name := range names {
		rel := filepath.Clean(name)

		if rel != "." && filepath.IsLocal(rel) && utf8.ValidString(rel) && !inGit(rel) {
			out = append(out, rel)
		}
	}

	return out
}

// inGit reports whether a component of the path is .git.
func inGit(rel string) bool {
	return strings.Contains(rel, ".git") && slices.Contains(strings.Split(rel, "/"), ".git")
}

// inOrder sorts names in place and returns them without duplicates.
func inOrder(names []string) []string {
	slices.SortFunc(names, comparePaths)

	return slices.Compact(names)
}

// comparePaths compares component by component, each one by its bytes. That is the order of the bytes
// with the slash before every other one: a/x, a-b/x, a.go.
func comparePaths(a, b string) int {
	for i := range min(len(a), len(b)) {
		switch {
		case a[i] == b[i]:
		case a[i] == '/':
			return -1
		case b[i] == '/':
			return 1
		default:
			return cmp.Compare(a[i], b[i])
		}
	}

	return cmp.Compare(len(a), len(b))
}

// ignoreFile holds the rules of one ignore file and its directory.
type ignoreFile struct {
	dir   string
	globs []glob
}

// folder is what the rules say about a directory and the files directly in it.
type folder struct {
	out     bool            // nothing below it is searched: Exclude, the scope or an ignore rule
	hidden  bool            // a component starts with "." and no ignore rule re-includes it
	walked  bool            // it lies in a walked repository, where .gitignore counts
	ignores [3][]ignoreFile // for every kind the ignore files that count here, the nearest first
}

// rule returns the line of the ignore files that decides about a path in the directory, nil for none.
func (f *folder) rule(rel string, dir bool) *glob {
	for _, kind := range f.ignores {
		for _, file := range kind {
			below := rel
			if file.dir != "." {
				below = rel[len(file.dir)+1:]
			}

			if g := last(file.globs, below, dir); g != nil {
				return g
			}
		}
	}

	return nil
}

// tree applies the rules of one search to the paths below its root. The state of a directory is
// computed once; several goroutines can ask.
type tree struct {
	root    *os.File
	scope   scope
	exclude func(rel string) bool

	mu      sync.Mutex
	folders map[string]func() *folder
}

func newTree(root *os.File, globs scope, exclude func(rel string) bool) *tree {
	return &tree{root: root, scope: globs, exclude: exclude, folders: map[string]func() *folder{}}
}

// excluded asks Exclude. It comes before every open and every other rule.
func (t *tree) excluded(rel string) bool { return t.exclude != nil && t.exclude(rel) }

// folder returns the state of a directory. After a panic of Exclude it panics again for every caller, so
// a directory whose state is unknown never counts as allowed.
func (t *tree) folder(rel string) *folder {
	t.mu.Lock()

	get, ok := t.folders[rel]
	if !ok {
		get = sync.OnceValue(func() *folder { return t.load(rel) })
		t.folders[rel] = get
	}

	t.mu.Unlock()

	return get()
}

// load computes the state of a directory of the root repository.
func (t *tree) load(rel string) *folder {
	if rel == "." {
		f := &folder{}
		t.readRules(f, rel, t.root)

		return f
	}

	f := t.judge(rel)
	if f.out {
		return f
	}

	if dir := openDir(t.root, rel); dir != nil {
		defer dir.Close()

		t.readRules(f, rel, dir)
	}

	return f
}

// judge says what Exclude, the scope and the ignore files above a directory mean for it. It opens
// nothing below the directory above.
func (t *tree) judge(rel string) *folder {
	above := t.folder(path.Dir(rel))
	f := &folder{out: true, walked: above.walked, ignores: above.ignores}

	if above.out || t.excluded(rel) {
		return f
	}

	if g := last(t.scope.globs, rel, true); g != nil && g.not {
		return f
	}

	rule := above.rule(rel, true)
	if rule != nil && !rule.not {
		return f
	}

	f.out = false
	f.hidden = above.hidden || rule == nil && strings.HasPrefix(path.Base(rel), ".")

	return f
}

// readRules adds the ignore files of the directory rel, whose handle is dir, to its state. One that is
// excluded, a link, no regular file or too large counts as missing.
func (t *tree) readRules(f *folder, rel string, dir *os.File) {
	for kind, name := range ignoreNames {
		if kind == gitKind && !f.walked || t.excluded(path.Join(rel, name)) {
			continue
		}

		data, ok := readFile(dir, name, nil)
		if !ok {
			continue
		}

		if globs := parseIgnore(data); len(globs) > 0 {
			// A new slice: the directory above keeps its own.
			f.ignores[kind] = slices.Concat([]ignoreFile{{dir: rel, globs: globs}}, f.ignores[kind])
		}
	}
}

// selects reports whether a file is searched.
func (t *tree) selects(rel string) bool {
	if t.excluded(rel) {
		return false
	}

	f := t.folder(path.Dir(rel))
	if f.out {
		return false
	}

	named := false

	switch g := last(t.scope.globs, rel, false); {
	case g == nil && t.scope.positive, g != nil && g.not:
		return false
	case g != nil:
		named = true
	}

	rule := f.rule(rel, false)
	if rule != nil && !rule.not {
		return false
	}

	hidden := f.hidden || rule == nil && strings.HasPrefix(path.Base(rel), ".")

	return named || !hidden
}
