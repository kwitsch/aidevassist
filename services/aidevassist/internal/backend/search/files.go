package search

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/nofollow"
)

// ignoreNames are the kinds of ignore files; every file of an earlier kind comes before those of a later
// one.
var ignoreNames = [3]string{".rgignore", ".ignore", ".gitignore"}

// gitKind is the place of .gitignore in ignoreNames. git applies that file to the root repository
// itself, so it is read in walked repositories only.
const gitKind = 2

// ruleLimit and ruleBytes bound the rules that one search compiles for its scope and for ignore files
// together, and the text of these. Only tests change them.
var ruleLimit, ruleBytes = 20_000, 1 << 20

// cleanNames returns the names as clean paths below the root. It leaves out what is not below it, the
// root itself, everything in a .git, names that are not valid UTF-8 and those that are too long for nofollow.Clean.
// When the context is over it returns nothing.
func cleanNames(ctx context.Context, names []string) []string {
	out := make([]string, 0, len(names))

	for _, name := range names {
		if ctx.Err() != nil {
			return nil
		}

		if rel, ok := nofollow.Clean(name); ok {
			out = append(out, rel)
		}
	}

	return out
}

// inOrder sorts names in place and returns them without duplicates. It ends with the context: from then on
// all names count as equal, so that the sort has nothing left to do.
func inOrder(ctx context.Context, names []string) ([]string, error) {
	calls, over := 0, false

	slices.SortFunc(names, func(a, b string) int {
		if calls++; calls%1024 == 0 {
			over = over || ctx.Err() != nil
		}

		if over {
			return 0
		}

		return comparePaths(a, b)
	})

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	return slices.Compact(names), nil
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

// ignoreFile holds the rules of one ignore file and its directory. above is the next file of its kind on
// the way to the root; the directories below share it, so that a deep tree needs no copies.
type ignoreFile struct {
	dir   string
	globs []glob
	above *ignoreFile
}

// folder is what the rules say about a directory and the files directly in it.
type folder struct {
	out     bool           // nothing below it is searched: Exclude, the scope or an ignore rule
	hidden  bool           // a component starts with "." and no ignore rule re-includes it
	walked  bool           // it lies in a walked repository, where .gitignore counts
	ignores [3]*ignoreFile // for every kind the nearest ignore file that counts here, nil for none
}

// rule returns the line of the ignore files that decides about a path in the directory, nil for none and
// when the context is over.
func (f *folder) rule(ctx context.Context, rel string, dir bool) *glob {
	for _, kind := range f.ignores {
		for file := kind; file != nil; file = file.above {
			below := rel
			if file.dir != "." {
				below = rel[len(file.dir)+1:]
			}

			if g := last(ctx, file.globs, below, dir); g != nil {
				return g
			}
		}
	}

	return nil
}

// tree applies the rules of one search to the paths below its root. The state of a directory is
// computed once; several goroutines can ask. It also knows how the search ended early: after the first
// error every directory counts as out.
type tree struct {
	ctx     context.Context // of this search; fail ends it
	cancel  context.CancelFunc
	root    *os.File
	scope   scope
	exclude func(rel string) bool

	mu      sync.Mutex
	folders map[string]func() *folder
	err     error // the first one, but not that of the context
	rules   int   // compiled for the scope and the ignore files
	text    int   // the bytes of these rules
}

// newTree binds a tree to the context of its search. The caller calls cancel at the end.
func newTree(ctx context.Context, root *os.File, globs scope, exclude func(rel string) bool) *tree {
	ctx, cancel := context.WithCancel(ctx)

	return &tree{
		ctx: ctx, cancel: cancel, root: root, scope: globs, exclude: exclude, folders: map[string]func() *folder{},
		rules: len(globs.globs), text: globs.text,
	}
}

// fail ends the search with err, unless it has ended already.
func (t *tree) fail(err error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if !t.over() {
		t.err = err
		t.cancel()
	}
}

// over reports whether the search has failed or its context is over. That never changes back.
func (t *tree) over() bool { return t.ctx.Err() != nil }

// failure returns the first error of the search, nil for none.
func (t *tree) failure() error {
	t.mu.Lock()
	defer t.mu.Unlock()

	return cmp.Or(t.err, t.ctx.Err())
}

// unread takes the error of a file or directory that was not read. It is skipped, unless the system has
// no handle or no memory left: that says nothing about the file.
func (t *tree) unread(err error) {
	if nofollow.Exhausted(err) {
		t.fail(fmt.Errorf("text search: %w", err))
	}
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
	if t.over() {
		return &folder{out: true}
	}

	if rel == "." {
		f := &folder{}
		t.readRules(f, rel, t.root)

		return f
	}

	f := t.judge(rel)
	if f.out {
		return f
	}

	dir, err := nofollow.Dir(t.root, rel)
	if err != nil {
		t.unread(err)

		return f
	}
	defer dir.Close()

	t.readRules(f, rel, dir)

	return f
}

// judge says what Exclude, the scope and the ignore files above a directory mean for it. It opens
// nothing below the directory above.
func (t *tree) judge(rel string) *folder {
	above := t.folder(path.Dir(rel))
	f := &folder{out: true, walked: above.walked, ignores: above.ignores}

	if above.out || t.over() || t.excluded(rel) {
		return f
	}

	if g := last(t.ctx, t.scope.globs, rel, true); g != nil && g.not {
		return f
	}

	// When the search is over, last and rule may have left out a rule.
	rule := above.rule(t.ctx, rel, true)
	if rule != nil && !rule.not || t.over() {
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

		data, err := readFile(dir, name, nil)
		if err != nil {
			t.unread(err)

			continue
		}

		if globs := t.parseIgnore(data); len(globs) > 0 {
			f.ignores[kind] = &ignoreFile{dir: rel, globs: globs, above: f.ignores[kind]}
		}
	}
}

// parseIgnore reads an ignore file. A line that is no valid pattern is left out. It returns nothing when
// the search is over.
func (t *tree) parseIgnore(data []byte) []glob {
	var globs []glob

	for line := range strings.SplitSeq(strings.TrimPrefix(string(data), "\ufeff"), "\n") {
		if t.over() {
			return nil
		}

		text := trimGlob(line)
		if text == "" || len(text) > patternLimit {
			continue
		}

		if !t.reserve(len(text)) {
			return nil
		}

		if g, err := compileGlob(text); err == nil {
			globs = append(globs, g)
		}
	}

	return globs
}

// reserve counts a rule of size bytes before it is compiled. One beyond the bound fails the search.
func (t *tree) reserve(size int) bool {
	t.mu.Lock()

	fits := t.rules < ruleLimit && t.text+size <= ruleBytes
	if fits {
		t.rules++
		t.text += size
	}

	t.mu.Unlock()

	if !fits {
		t.fail(errors.New("the ignore files hold too many rules"))
	}

	return fits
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

	switch g := last(t.ctx, t.scope.globs, rel, false); {
	case g == nil && t.scope.positive, g != nil && g.not:
		return false
	case g != nil:
		named = true
	}

	rule := f.rule(t.ctx, rel, false)
	if rule != nil && !rule.not {
		return false
	}

	hidden := f.hidden || rule == nil && strings.HasPrefix(path.Base(rel), ".")

	return (named || !hidden) && !t.over()
}

// readFile reads the file name of dir into buf. data is the buffer in every case.
func readFile(dir *os.File, name string, buf []byte) (data []byte, err error) {
	f, err := nofollow.Open(dir, name)
	if err != nil {
		return buf[:0], err
	}
	defer f.Close()

	return f.Read(buf)
}
