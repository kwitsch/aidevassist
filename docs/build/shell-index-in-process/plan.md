# Plan: shell index in the process

Goal: the language lenses of `.sh` and `.bash` files are answered in the daemon by a new package `internal/backend/shell`, which reads the files with the parser `mvdan.cc/sh/v3/syntax`. Callers and callees work for shell files. `bash-language-server` leaves the configuration, `lsp warm`, `doctor`, the tests and the documentation.

Spec: `spec.md` (decided; this plan repeats what an implementer needs).

Conventions for every task:

- Go paths without a prefix are below `services/aidevassist/`; `go` and `golangci-lint` run in that directory. Everything else runs at the top of the checkout. The module path of the repository is `github.com/kwitsch/aidevassist/services/aidevassist`, written `MOD` in import lists below: replace it.
- "The package" is `internal/backend/shell`. Its tests are in the same package (`package shell`). "The parser" is package `syntax` of `mvdan.cc/sh/v3`.
- Write the test first, see it fail for the stated reason, then implement. While you work run only the tests of the package you touch; before the commit run the checks that the task names.
- The tasks run one after the other in one checkout. Every task ends with exactly one commit on a tree that builds and whose tests pass.
- The code of the tasks 1 to 14 was built and tested in this order: take it as it is. Before each commit run `golangci-lint fmt`, which repairs the alignment and the import order. When something does not build or a test fails, compare your files with the plan first. A `//nolint` names its linter and gives the reason.
- Where a task says "becomes", replace the whole function, type or file. Until task 13 no other package uses the package. golangci-lint analyses it together with its tests, so what a test of the same task uses is not unused. Do not add something for a later task.
- Every loop over something whose length a repository controls calls `over()` of a `steps` value in each round and stops when it returns true. That is how the context is looked at every 1,024 steps. Do not leave such a call out to save a line.
- The tests need the default `TMPDIR`: a long one breaks the socket paths of the daemon tests.
- In a table or a paragraph of a Markdown file the text to replace is given as a fragment of a long line: replace the fragment, keep the rest of the line.
- `dprint` leaves out `.claude/worktrees`, where this checkout may lie. Its command therefore always gets the option `--excludes-override` with the list of the toolchain section below. To repair formatting run the same command with `fmt` instead of `check`.

## Global Constraints

- New packages: `internal/backend/shell`, `internal/nofollow`.
- New direct dependency: `mvdan.cc/sh/v3 v3.15.0`, of it only the package `syntax`, imported by `internal/backend/shell` only. `golang.org/x/sync` and `golang.org/x/tools` may rise in `go.mod` and `go.sum`, because the new module asks for newer versions. No other direct dependency is added.
- Processes the index starts: one `git ls-files` per handle, through `ExecGit.Listing`, and only for a request about the whole root. None for an outline.
- `via` of the evidence and the entry in `backends` for shell files: `lsp`, as before.
- `warm` for shell files: always `true`. `lspStarts` does not count the index.
- Removed configuration key: `explore.lsp.shell.package`. No alias, no migration. No new configuration key.
- Extensions of the index: those that `lsp.LanguageOf` maps to `lsp.Shell`: `.sh` and `.bash`, in any case.
- Largest file: `2097152` bytes.
- Shell files of one root: at most `20000`. Their bytes together: at most `67108864`.
- Facts that one handle uses, by the estimate of section 7: at most `67108864` bytes. The bound is also checked for one file while its facts are extracted.
- Cached facts over all roots, by the same estimate: at most `134217728` bytes.
- Cached facts that no lens used for `10` minutes are dropped, at most `1000` entries per hold of the mutex.
- Length of a name: at most `256` bytes. Length of a path in `source`: at most `4096` bytes.
- Files of level 2 (section 5) for one file: at most `64`, without the file itself.
- Symbols of one outline: at most `20000`. Results of one answer: at most `50000`.
- Workers per load: `4`. Places for a parse over the whole process: `GOMAXPROCS`, but at least `2` and at most `4`. One load uses at most half of them.
- Files above `262144` bytes: one at a time is parsed in the whole process.
- Steps of a loop between two looks at the context: at most `1024`, in the walk, in all work after the parse, in the filter of names and in every answer, sorts included.
- Facts whose change time lies within `2` seconds of the open, before or after, are not taken from the cache.
- These values are constants. A value is a variable only where a test of the package lowers it.
- A C3 file is never opened, also not through a link or because of a `source`.
- Every open below the root sets `O_NOFOLLOW` and `O_CLOEXEC` at every component.
- An answer is complete within the rules of this page or an error, never a part of an answer.
- No text of a source file and no text of a parser error goes into an error, a gap or the log.
- The work for one file or one answer never contains the product of uses and definitions, or of uses and the depth of functions.
- Tests are written before the logic they test.
- All text, code and commits are in English.
- One pull request. No file below `plugins/` changes. `install/install.sh`, `units/` and `.github/` do not change.
- Steps 4a, 4b and 5 of `docs/external-programs.md` are not implemented. `impact`, and callers or callees deeper than one hop, still ask the code graph.
- `docs/build/**` of earlier tasks and `development/explore-training/results/**` are not changed.
- Every commit is made with `git -c user.name=Kwitsch -c user.email=10324063+kwitsch@users.noreply.github.com commit`. Messages have no `Co-authored-by:` trailer, no `Generated with` footer and no `Claude-Session:` line.
- Only the caller pushes, opens pull requests, switches the branch, runs the live test and the comparison with the previous version, and takes measurements with a daemon. No task does that.

## Verification toolchain

- Setup: `pnpm install --frozen-lockfile`, `cd services/aidevassist && go mod download` (two commands in this order)
- Test: `(cd services/aidevassist && go test -count=1 -p 3 ./... && go test -race -count=1 -p 3 -skip TestMapRangesIsLinearInTheLines $(go list ./... | grep -E '/(internal/(nofollow|backend/search|backend/shell|backend/lsp|lens|anchor|daemon|doctor|config)|cmd/aidevassist)$')) & go=$!; bats install/test; bats=$?; pnpm --filter build-scripts --filter explore-training test; pnpm=$?; wait "$go" && [ "$bats" = 0 ] && [ "$pnpm" = 0 ]` (the package list comes from go list, because two packages exist only from the tasks 1 and 2 on. The Go tests run next to the script and workspace tests. TMPDIR must be the default one)
- Lint: `(cd services/aidevassist && go vet ./... && golangci-lint run) && shellcheck install/install.sh .github/scripts/*.sh` (golangci-lint 2.16.0 type-checks and also reports gofmt and goimports)
- Format check: `dprint check --allow-no-files <files> --excludes-override '**/node_modules' '**/pnpm-lock.yaml' '**/*.mjs' '**/*.bats' 'plugins/*/plugin/**'` (Markdown, YAML, JSON, TypeScript and shell; Go formatting is part of Lint)
- Coverage: none

The machine of this run has a processor without AVX2, on which the published binaries of rolldown and oxlint end with an illegal instruction. The build and the tests of the plugin and `pnpm lint` therefore run only in CI, before the merge; no file of the plugin changes. It is also too slow for the fixed time limits of `TestMapRangesIsLinearInTheLines` (`internal/lens`) and `TestTheQueueIsBoundedInBytes` (`internal/record`) under the race detector, on `main` too. The race detector therefore runs here for the packages this plan changes, without the first of these tests, and in CI for all; `internal/record` does not change. The tests of this plan with hostile input use a smaller input under the race detector and compare no times there (task 11).

### Task 1: The functions that open files move to a package of their own

Files: create `internal/nofollow/nofollow.go`, `internal/nofollow/nofollow_test.go`, `internal/backend/search/helper_test.go`; delete `internal/backend/search/open.go`, `internal/backend/search/open_test.go`; change `internal/backend/search/files.go`, `internal/backend/search/walk.go`, `internal/backend/search/search.go`, `internal/backend/search/bounds_test.go`, `internal/backend/search/files_test.go`, `internal/backend/search/live_test.go`, `internal/backend/search/repo_test.go`.

Consumes: nothing. Produces: `nofollow.Clean`, `nofollow.Root`, `nofollow.Dir`, `nofollow.Open`, `nofollow.File`, `nofollow.Stamp`, `nofollow.Opener`, `nofollow.Exhausted`, `nofollow.Openat`, `nofollow.MaxSize`.

This is a security boundary: the kernel refuses a link at every component at the moment of the open. Behavior and results of the search do not change.

**Step 1.** `git mv internal/backend/search/open_test.go internal/nofollow/nofollow_test.go`, then change that file:

- `package nofollow`; the imports are `errors`, `os`, `path`, `path/filepath`, `strings`, `sync/atomic`, `syscall`, `testing`, `time`.
- In all of it `openRoot` becomes `Root`, `openDir` becomes `Dir`, and `readFile(` becomes `read(`, with this helper behind `mustRoot`:

  ```go
  // read opens and reads the file name of dir.
  func read(dir *os.File, name string, buf []byte) ([]byte, error) {
  	f, err := Open(dir, name)
  	if err != nil {
  		return buf, err
  	}
  	defer f.Close()

  	return f.Read(buf)
  }
  ```

- In `TestReadFileUsesTheBuffer` the lines about a failed read (`// The buffer comes back from a failed read too.` and the `if` behind it) go.
- `TestHandlesCloseOnExec` opened its file with other flags than `Open` could have. The part from the open of the file to the loop becomes

  ```go
  	file, err := Open(sub, "c.txt")
  	if err != nil {
  		t.Fatal(err)
  	}
  	defer file.Close()

  	for name, fd := range map[string]uintptr{"root": root.Fd(), "directory": sub.Fd(), "file": uintptr(file.fd)} {
  ```

- `TestExhausted` moves here from `internal/backend/search/bounds_test.go`; `exhausted` becomes `Exhausted`.
- New tests at the end:

  ```go
  func TestClean(t *testing.T) {
  	long := strings.Repeat("x", 4096)

  	for name, want := range map[string]string{
  		"a": "a", "a//b": "a/b", "./c": "c", "x/../d": "d", ".gitignore": ".gitignore", "sub/.gitattributes": "sub/.gitattributes", long: long,
  		"../x": "", "/abs": "", ".": "", "": "", ".git": "", ".git/config": "", "sub/.git/hooks/x": "", "bad\xff.txt": "", long + "x": "",
  	} {
  		if rel, ok := Clean(name); ok != (want != "") || ok && rel != want {
  			t.Errorf("Clean(%.50q) = %.50q, %v; want %.50q", name, rel, ok, want)
  		}
  	}
  }

  func openHandles(t *testing.T) int {
  	t.Helper()

  	entries, err := os.ReadDir("/proc/self/fd")
  	if err != nil {
  		t.Fatal(err)
  	}

  	return len(entries)
  }

  func TestOpenerKeepsTheLastDirectory(t *testing.T) {
  	dir := t.TempDir()
  	for _, name := range []string{"top", "a/one", "a/two", "b/one"} {
  		put(t, dir, name, name)
  	}

  	root := mustRoot(t, dir)

  	open := Openat
  	t.Cleanup(func() { Openat = open })

  	var dirs atomic.Int64

  	Openat = func(at int, name string, flags int, mode uint32) (int, error) {
  		if flags&syscall.O_DIRECTORY != 0 {
  			dirs.Add(1)
  		}

  		return open(at, name, flags, mode)
  	}

  	before := openHandles(t)
  	o := NewOpener(root)

  	for _, c := range []struct {
  		rel  string
  		ok   bool
  		dirs int64
  	}{{"top", true, 0}, {"a/one", true, 1}, {"a/two", true, 1}, {"a/none", false, 1}, {"none/x", false, 2}, {"none/y", false, 2}, {"b/one", true, 3}, {"a/one", true, 4}} {
  		f, err := o.Open(c.rel)
  		if (err == nil) != c.ok || dirs.Load() != c.dirs {
  			t.Errorf("%s: %v after %d opened directories, want %v and %d", c.rel, err, dirs.Load(), c.ok, c.dirs)
  		}

  		if err != nil {
  			continue
  		}

  		if text, err := f.Read(nil); err != nil || string(text) != c.rel {
  			t.Errorf("%s: %q, %v", c.rel, text, err)
  		}

  		f.Close()
  	}

  	o.Close()

  	if after := openHandles(t); after != before {
  		t.Errorf("%d open handles, before %d", after, before)
  	}
  }

  // Every open fails once; no handle is left behind.
  func TestAFailedOpenLeavesNoHandle(t *testing.T) {
  	dir := t.TempDir()
  	put(t, dir, "a/b/c.txt", "x")

  	root := mustRoot(t, dir)

  	open := Openat
  	t.Cleanup(func() { Openat = open })

  	before := openHandles(t)

  	for failing := range 4 {
  		n := 0
  		Openat = func(at int, name string, flags int, mode uint32) (int, error) {
  			if n++; n == failing+1 {
  				return -1, syscall.EMFILE
  			}

  			return open(at, name, flags, mode)
  		}

  		o := NewOpener(root)

  		f, err := o.Open("a/b/c.txt")
  		if err == nil {
  			f.Close()
  		}

  		o.Close()

  		if (failing < 3) != Exhausted(err) || openHandles(t) != before {
  			t.Errorf("open %d fails: %v, %d handles, before %d", failing+1, err, openHandles(t), before)
  		}
  	}
  }

  func TestStamp(t *testing.T) {
  	dir := t.TempDir()
  	put(t, dir, "a", "one")

  	root := mustRoot(t, dir)
  	stamp := func() Stamp {
  		f, err := Open(root, "a")
  		if err != nil {
  			t.Fatal(err)
  		}
  		defer f.Close()

  		return f.Stamp()
  	}

  	first := stamp()
  	if first != stamp() || first.Size != 3 || time.Since(time.Unix(first.Changed.Unix())) > time.Minute {
  		t.Errorf("stamp = %+v", first)
  	}

  	// Another file of the same size and modification time in its place.
  	put(t, dir, "b", "two")

  	when := time.Unix(first.Modified.Unix())
  	if err := errors.Join(os.Chtimes(path.Join(dir, "b"), when, when), os.Rename(path.Join(dir, "b"), path.Join(dir, "a"))); err != nil {
  		t.Fatal(err)
  	}

  	if again := stamp(); again == first || again.Modified != first.Modified || again.Size != first.Size {
  		t.Errorf("after the rename %+v, before %+v; want another inode and change time only", again, first)
  	}
  }
  ```

**Step 2.** Run `go test ./internal/nofollow`. Expected: it does not compile, `undefined: Root`.

**Step 3.** `git mv internal/backend/search/open.go internal/nofollow/nofollow.go` and change it to:

```go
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
```

**Step 4.** The search uses the package.

- `internal/backend/search/files.go`: `inGit` goes. The loop body of `cleanNames` behind the look at the context becomes

  ```go
  if rel, ok := nofollow.Clean(name); ok {
  	out = append(out, rel)
  }
  ```

  In `unread` `exhausted(err)` becomes `nofollow.Exhausted(err)`, in `load` `openDir(t.root, rel)` becomes `nofollow.Dir(t.root, rel)`. At the end of the file add

  ```go
  // readFile reads the file name of dir into buf. data is the buffer in every case.
  func readFile(dir *os.File, name string, buf []byte) (data []byte, err error) {
  	f, err := nofollow.Open(dir, name)
  	if err != nil {
  		return buf[:0], err
  	}
  	defer f.Close()

  	return f.Read(buf)
  }
  ```

  The imports `path/filepath` and `unicode/utf8` go, `MOD/internal/nofollow` comes.
- `internal/backend/search/walk.go`: `openDir(w.root, rel)` becomes `nofollow.Dir(w.root, rel)`.
- `internal/backend/search/search.go`: in `Search` `openRoot(q.Root)` becomes `nofollow.Root(q.Root)`. The type `opener` with its three methods goes. The first lines of `work` become `o := nofollow.NewOpener(s.tree.root)` and `defer o.Close()`; `group` takes `o *nofollow.Opener`, and `o.read(rel, *buf)` in it becomes `s.read(o, rel, *buf)`. Behind `group` add

  ```go
  // read reads a file of the list into buf. ok is false for one that is skipped.
  func (s *scan) read(o *nofollow.Opener, rel string, buf []byte) (data []byte, ok bool) {
  	file, err := o.Open(rel)
  	if err != nil {
  		s.tree.unread(err)

  		return buf, false
  	}
  	defer file.Close()

  	data, err = file.Read(buf)
  	if err != nil {
  		s.tree.unread(err)
  	}

  	return data, err == nil
  }
  ```

  The imports `os` and `path` go.
- The new file `internal/backend/search/helper_test.go` holds the helpers `put`, `link`, `mustRoot` and `content` as they were in `open_test.go`, with `nofollow.Root` and `nofollow.Dir`; `content` still calls `readFile` of the search.
- `internal/backend/search/bounds_test.go`: `TestExhausted` is gone (it moved); in `TestNoHandleLeftFailsTheSearch` the three places of the variable `openat` become `nofollow.Openat`; in `putDeep` `openAt(at, part, dirFlags)` becomes `syscall.Openat(at, part, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)`.
- `internal/backend/search/files_test.go`, `live_test.go`, `repo_test.go`: `maxFileSize` becomes `nofollow.MaxSize`.

**Step 5.** Run `go test -race ./internal/nofollow ./internal/backend/search`. Expected: `ok` twice.

**Step 6.** Show that the tests bite: remove `syscall.O_NOFOLLOW` from `fileFlags`, see `TestLinksAreRefusedAtEveryComponent` fail, restore it; the same with `syscall.O_CLOEXEC` in `dirFlags` and `TestHandlesCloseOnExec`.

**Step 7.** Checks: `go vet ./... && golangci-lint run`, `go test ./...`, `GOARCH=arm64 go vet ./internal/nofollow`; `git diff --stat -- go.mod go.sum` prints nothing. Commit with the message `Nofollow: the functions that open files without following a link are a package of their own`.

### Task 2: Reading a file: calls, uses and functions

Files: create `internal/backend/shell/index.go`, `internal/backend/shell/facts.go`, `internal/backend/shell/facts_test.go`; change `go.mod`, `go.sum`, `.golangci.yml`, `THIRD_PARTY_NOTICES.md` (at the top of the checkout).

Consumes: `nofollow.Clean` (only for the order of the tasks). Produces: `walker`, `walk`, `parse`, `steps`, `mark`, `frame`, `operand`, `plain`, `Error`, `factsLimit`, and for tests `scan`, `list`, `countdownFrom`.

What the parser does (read `nodes.go` and `walk.go` of the module when you are in doubt; do not guess field names):

- `StmtsSeq` yields `(stmt, nil)` for each statement at the top level and at the end once `(nil, err)`. An error of the reader comes back as that error. Errors of the syntax are values, not pointers; their text can quote the source and is never passed on.
- `syntax.Walk(node, f)` calls `f(node)`, then, only when that returned true, visits the children and calls `f(nil)`. So the stack of frames is pushed exactly when `visit` returns true and popped at `nil`.
- `Assign.Name`, `FuncDecl.Name` and `Redirect.N` can be nil. In a `DeclClause` an option such as `-g` is an `Assign` with `Naked` and only a `Value`. `Stmt.Cmd` is nil for a redirect alone, `TimeClause.Stmt` for `time` alone. `() a` gives a `FuncDecl` without a name and no error. `nameref x` is a `DeclClause` with the variant `nameref`, which is no command of Bash.
- Never call `Pos()` or `End()` on a node: for a chain they are linear in its length. Take the position fields.

The rules of this task:

1. **A name is plain** when its word is one literal without a backslash, or one quoted string, `'…'` or `"…"` without `$` in front, that holds only such a literal. A quoted text with a character that an unquoted word cannot hold is no such literal. It is no name when the length of its place in the file differs from its length (an escaped line break) or when it is longer than 256 bytes.
2. **Call:** the first word of a simple command, when it is plain. `trap`: options and `--` are skipped; when at least two arguments are left, the first one is the action and a call when it is plain and not `-`. `command` and `builtin`: their options are skipped; when the next word is `trap`, `source` or `.`, that command is read as if it stood alone; any other word is no call.
3. `readonly`, `export`, `declare`, `typeset` and `local` are no calls.
4. **Expansion:** the name in a parameter expansion (not `$1`, `$@` and the like: these are no names), and a bare name in `$(( ))`, `(( ))`, `let`, the head of a C-style `for`, the offset and length of `${s:o:1}`, and on both sides of `-eq`, `-ne`, `-lt`, `-le`, `-gt`, `-ge` in `[[ ]]`. A bare name in an array index is none, also inside of an expression such as `a[i+1]`.
5. **Assignment:** `NAME=`, `NAME+=`, `NAME[i]=`; the variable of `for` and `select`; the left side of an assigning operator and the operand of `++` and `--` in arithmetic, also in an index (`a[n++]=1` assigns to `n`).
6. **`source` path:** the first argument of `source` or `.`, when it is plain and at most 4,096 bytes long; blanks are allowed in it.
7. Every file is read as Bash, and once more as POSIX when that fails.

**Step 1.** The dependency: `go get mvdan.cc/sh/v3@v3.15.0`. `go mod tidy` runs in step 5, when a file imports the package.

**Step 2.** Write `internal/backend/shell/facts_test.go`:

```go
package shell

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"mvdan.cc/sh/v3/syntax"
)

// countdown is a context that is over after a number of looks at it.
type countdown struct {
	context.Context

	left atomic.Int64
}

func countdownFrom(looks int) *countdown {
	c := &countdown{Context: context.Background()}
	c.left.Store(int64(looks))

	return c
}

func (c *countdown) Err() error {
	if c.left.Add(-1) < 0 {
		return context.Canceled
	}

	return nil
}

func lower(t *testing.T, limit *int, to int) {
	t.Helper()

	old := *limit
	*limit = to

	t.Cleanup(func() { *limit = old })
}

var kindNames = map[kind]string{call: "call", expansion: "expansion", assignment: "assignment", funcDef: "function"}

// scan reads a script that must parse.
func scan(t *testing.T, src string) *walker {
	t.Helper()

	w, err := parse(context.Background(), []byte(src))
	if err != nil || w == nil {
		t.Fatalf("%.200q: %v, %v; want it read", src, w, err)
	}

	return w
}

// list returns the marks in the order of the file: "call a", "call a in f" for one in the function f, and
// "expansion x in g of f" for one that names a local variable of f.
func list(w *walker) []string {
	marks := slices.Clone(w.marks)
	slices.SortFunc(marks, func(a, b mark) int { return cmp.Compare(a.at, b.at) })

	functions := map[int32]string{}

	for _, m := range marks {
		if m.kind == funcDef {
			functions[m.in] = w.names[m.name]
		}
	}

	out := []string{}

	for _, m := range marks {
		text := kindNames[m.kind] + " " + w.names[m.name]
		if m.fn != none {
			text += " in " + functions[m.fn]
		}

		if m.kind < funcDef && m.in != none {
			text += " of " + functions[m.in]
		}

		out = append(out, text)
	}

	return out
}

func wantList(t *testing.T, src string, want ...string) {
	t.Helper()

	if got := list(scan(t, src)); !slices.Equal(got, want) {
		t.Errorf("%q:\n got %q\nwant %q", src, got, want)
	}
}

func TestCalls(t *testing.T) {
	long := strings.Repeat("x", 256)

	for src, want := range map[string][]string{
		"a | b && c; d & ! e":                              {"call a", "call b", "call c", "call d", "call e"},
		"x $(a) `b` <(c) \"$(d)\"":                         {"call x", "call a", "call b", "call c", "call d"},
		"case x in y) a ;; esac":                           {"call a"},
		"coproc a; coproc N { b; }":                        {"call a", "call b"},
		"if a; then b; elif c; then d; else e; fi":         {"call a", "call b", "call c", "call d", "call e"},
		"while a; do b; done; until c; do d; done":         {"call a", "call b", "call c", "call d"},
		"cat <<E\n$(a)\nE\n":                               {"call cat", "call a"},
		"\"run\" x; 'run' y; \\run; r\"un\"; $'run'; \"\"": {"call run", "call run"},
		"'a b'; \"a;b\"; 'a\nb'":                           {},
		long + "; " + long + "y; $" + long + "y":           {"call " + long},
		"fo\\\no x":                                        {},
		"trap a EXIT; trap 'a' EXIT; trap \"a\" INT EXIT":  {"call trap", "call a", "call trap", "call a", "call trap", "call a"},
		"trap 'a; b' EXIT; trap - EXIT; trap '' INT":       {"call trap", "call trap", "call trap"},
		"trap a; trap -p EXIT; trap -- a EXIT":             {"call trap", "call trap", "call trap", "call a"},
		"trap a b c":                                       {"call trap", "call a"},
		"command a; builtin b; command -v c":               {"call command", "call builtin", "call command"},
		"command trap a EXIT; builtin -- trap a EXIT":      {"call command", "call trap", "call a", "call builtin", "call trap", "call a"},
		"command -p source x.sh; command command trap a E": {"call command", "call source", "call command"},
		"command; command -p; trap; source; .":             {"call command", "call command", "call trap", "call source", "call ."},
		"readonly a; export b; declare c; typeset d":       {},
		"nameref a":                                        {"call nameref"},
		"> x; time; time a; ! { b; }":                      {"call a", "call b"},
		"() a":                                             {"call a"},
		"eval 'a'; read b; unset c; printf -v d; [[ -v e ]]": {
			"call eval", "call read", "call unset", "call printf"},
	} {
		t.Run(src[:min(len(src), 40)], func(t *testing.T) {
			got := list(scan(t, src))
			got = slices.DeleteFunc(got, func(s string) bool { return !strings.HasPrefix(s, "call ") })

			if !slices.Equal(got, want) {
				t.Errorf("%.200q:\n got %q\nwant %q", src, got, want)
			}
		})
	}
}

func TestFunctions(t *testing.T) {
	wantList(t, "f() { a; g() { b; }; c; }; d", "function f", "call a in f", "function g in f", "call b in g", "call c in f", "call d")
	wantList(t, "function f { a; }; function g() { b; }; h() (c)",
		"function f", "call a in f", "function g", "call b in g", "function h", "call c in h")
	wantList(t, "a() b() c() { d; }", "function a", "function b in a", "function c in b", "call d in c")
	wantList(t, "do-it() { :; }; ns::do() { :; }", "function do-it", "call : in do-it", "function ns::do", "call : in ns::do")

	// A function without a name that counts is none: its body belongs to what is around it.
	wantList(t, strings.Repeat("f", 257)+"() { a; }", "call a")
}

func TestVariables(t *testing.T) {
	for src, want := range map[string][]string{
		"echo $a ${b} \"$c\" ${!d} ${#e} ${f:-$g} ${h/$i/j} $1 $@ $? ${#}": {
			"call echo", "expansion a", "expansion b", "expansion c", "expansion d", "expansion e", "expansion f", "expansion g", "expansion h", "expansion i"},
		"echo $((a + b * 2)); ((c = d, e++, --f, g += h))": {
			"call echo", "expansion a", "expansion b", "assignment c", "expansion d", "assignment e", "assignment f", "assignment g", "expansion h"},
		"let i=j k++; echo $[l] $((m ? n : -o)) $((\"p\"))": {
			"assignment i", "expansion j", "assignment k", "call echo", "expansion l", "expansion m", "expansion n", "expansion o"},
		"for ((i = 0; i < n; i++)); do :; done": {"assignment i", "expansion i", "expansion n", "assignment i", "call :"},
		"for x in $y; do a; done; select z in q; do b; done": {
			"assignment x", "expansion y", "call a", "assignment z", "call b"},
		": ${s:o:n} ${t:(-u)}": {"call :", "expansion s", "expansion o", "expansion n", "expansion t", "expansion u"},
		"[[ a -eq b && $c == d && x -nt y ]]; [[ e -lt 5 || ( f -ge $g ) ]]": {
			"expansion a", "expansion b", "expansion c", "expansion e", "expansion f", "expansion g"},
		"f() { a[i]=1 b[$j]=2 c[n++]=3 d[k+1]=4; }": {
			"function f", "assignment a in f", "assignment b in f", "expansion j in f", "assignment c in f", "assignment n in f", "assignment d in f"},
		"echo ${c[k]} ${d[$l]} $((e[m])) $((g[$((h))]))": {
			"call echo", "expansion c", "expansion d", "expansion l", "expansion e", "expansion g", "expansion h"},
		"((a[1] = 2, b[i]++))":      {"assignment a", "assignment b"},
		"X=1 Y+=$a run":             {"assignment X", "assignment Y", "expansion a", "call run"},
		"f() { X=1; Y=(a $b); }":    {"function f", "assignment X in f", "assignment Y in f", "expansion b in f"},
		"a > $b {fd}> c":            {"call a", "expansion b"},
		"echo $fo\\\no $é":          {"call echo"},
	} {
		wantList(t, src, want...)
	}
}

func TestSourcePaths(t *testing.T) {
	long := strings.Repeat("x", 4096)
	w := scan(t, "source a.sh; . ./b.sh; source 'my lib.sh' x; . \"$dir/c.sh\"; source; . a.sh; command . d.sh; . "+long+"; . "+long+"y")

	if want := []string{"a.sh", "./b.sh", "my lib.sh", "d.sh", long}; !slices.Equal(w.paths, want) {
		t.Errorf("paths = %.300q", w.paths)
	}
}

// In POSIX mode the parser reads (( as two subshells, and Bash refuses this script.
const posixOnly = "((a); b)\n"

func TestDialects(t *testing.T) {
	// The first line does not matter: this is Bash for a file named sh too.
	wantList(t, "#!/bin/sh\n((x++)); let y=1; time a; coproc b", "assignment x", "assignment y", "call a", "call b")

	if _, err := walk(context.Background(), []byte(posixOnly), syntax.LangBash); !errors.Is(err, errSyntax) {
		t.Fatalf("as Bash: %v, want a syntax error", err)
	}

	wantList(t, posixOnly+"export X=$y; readonly Z", "call a", "call b", "expansion y")
}

func TestFilesThatDoNotParse(t *testing.T) {
	for _, src := range []string{"if", "a(", "f() {", "a\n)", "a \xff", "echo $(b", strings.Repeat("(", 20_000)} {
		if w, err := parse(context.Background(), []byte(src)); w != nil || err != nil {
			t.Errorf("%.20q: %v, %v; want neither", src, w, err)
		}
	}

	if w := scan(t, ""); len(w.marks) != 0 {
		t.Errorf("an empty file has %d marks", len(w.marks))
	}
}

func TestReadingEndsWithTheContext(t *testing.T) {
	text := []byte(strings.Repeat("a $b\n", 3000))

	for looks := 0; ; looks++ {
		w, err := parse(countdownFrom(looks), text)
		if err == nil {
			if len(w.marks) != 6000 || looks < 20 {
				t.Errorf("%d marks after %d looks", len(w.marks), looks)
			}

			break
		}

		if w != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("after %d looks: %v, %v; want the error of the context", looks, w, err)
		}
	}
}

func TestTheFactsOfAFileAreBounded(t *testing.T) {
	src := []byte(strings.Repeat("a $b\n", 100))
	cost := scan(t, string(src)).cost

	lower(t, &factsLimit, cost)

	if _, err := parse(context.Background(), src); err != nil {
		t.Errorf("at the bound: %v", err)
	}

	factsLimit--

	if w, err := parse(context.Background(), src); w != nil || err == nil || err.Error() != "the shell index needs more than 64 MiB" {
		t.Errorf("above the bound: %v, %v", w, err)
	}
}
```

**Step 3.** Run `go test ./internal/backend/shell`. Expected: it does not compile, `undefined: parse`.

**Step 4.** Write `internal/backend/shell/index.go`; task 6 adds the rest:

```go
// Package shell is the index of shell files: it reads them in the process with a parser and answers what a
// language server would, callers and callees included. It returns places in files, never source text.
package shell

// factsLimit bounds the facts that one handle uses, by their estimate; one file is checked while it is
// read. Only tests change it.
var factsLimit = 64 << 20

// errFacts is the error above factsLimit.
var errFacts = &Error{"the shell index needs more than 64 MiB"}

// Error says why the index has no answer. Its text holds no source text.
type Error struct{ text string }

func (e *Error) Error() string { return e.text }
```

**Step 5.** Write `internal/backend/shell/facts.go`, then run `go mod tidy`:

```go
package shell

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

const (
	nameLimit = 256  // bytes of a name
	pathLimit = 4096 // bytes of a path behind source
	looks     = 1024 // steps between two looks at the context
	none      = -1   // no function, no mark, no symbol
)

// The estimate of the memory that a fact takes, with its part of the lists that a handle makes. A test
// compares it with the heap.
const (
	markCost   = 40
	nameCost   = 40 // and the bytes of the name
	symbolCost = 64
	pathCost   = 32  // and the bytes of the path
	nearCost   = 640 // of a file that reads others
)

// errSyntax says that a try to read a file failed. The error of the parser can quote the source, so it
// goes nowhere.
var errSyntax = errors.New("syntax error")

// steps counts the steps of a loop and looks at the context after every 1,024 of them.
type steps struct {
	ctx context.Context
	n   int
	err error // the first one ends the work
}

// over counts a step and reports whether the work is over.
func (s *steps) over() bool {
	if s.n++; s.err == nil && s.n%looks == 0 {
		s.err = s.ctx.Err()
	}

	return s.err != nil
}

// i32 stores a number of things in a file or a root.
func i32(n int) int32 {
	return int32(n) //nolint:gosec // a file has at most 2 MiB and a root fewer files and facts than bytes
}

func offset(p syntax.Pos) int32 {
	return int32(p.Offset()) //nolint:gosec // a file has at most 2 MiB
}

type kind uint8

// The uses come first, the definitions behind them.
const (
	call kind = iota
	expansion
	assignment
	funcDef
)

// mark is a place in a file that holds a name.
type mark struct {
	name int32 // in names
	at   int32 // the offset of its first byte
	fn   int32 // the innermost function around it
	in   int32 // of funcDef the function itself
	kind kind
}

// function is a function of the file. The one around it stands in front of it.
type function struct {
	parent int32
}

// frame is a node around the current one.
type frame struct {
	node   syntax.Node
	fn     int32 // the function around what lies below
	bare   bool  // the node stands where a bare name is a variable
	target bool  // an operator assigns to the node
}

// walker takes the facts out of the trees of one file.
type walker struct {
	steps

	text  []byte
	ids   map[string]int32
	names []string
	marks []mark
	funcs []function
	paths []string // behind source, each once
	known map[string]bool
	cost  int
	stack []frame
}

// textReader returns the error of the context once it is over.
type textReader struct {
	ctx  context.Context
	text *bytes.Reader
}

func (r textReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}

	return r.text.Read(p)
}

// reading is a variable for the tests, which count, stop and break reads with it.
var reading = func(ctx context.Context, text []byte) io.Reader {
	return textReader{ctx: ctx, text: bytes.NewReader(text)}
}

// parse reads a file as Bash and, when that fails, once more as POSIX. It returns nil without an error
// when it is neither.
func parse(ctx context.Context, text []byte) (*walker, error) {
	for _, lang := range []syntax.LangVariant{syntax.LangBash, syntax.LangPOSIX} {
		w, err := walk(ctx, text, lang)
		if !errors.Is(err, errSyntax) {
			return w, err
		}
	}

	return nil, nil
}

// walk reads a file in one dialect, one statement at the top level after the other, so that only one tree
// is in memory.
func walk(ctx context.Context, text []byte, lang syntax.LangVariant) (*walker, error) {
	w := &walker{steps: steps{ctx: ctx}, text: text, ids: map[string]int32{}, known: map[string]bool{}, stack: []frame{{fn: none}}}

	for stmt, err := range syntax.NewParser(syntax.Variant(lang)).StmtsSeq(reading(ctx, text)) {
		if err != nil {
			if ended := ctx.Err(); ended != nil {
				return nil, ended
			}

			return nil, errSyntax
		}

		syntax.Walk(stmt, w.visit)

		if w.err != nil {
			return nil, w.err
		}
	}

	return w, nil
}

// visit is called for every node, and with nil when the children of one are done.
func (w *walker) visit(node syntax.Node) bool {
	if node == nil {
		w.stack = w.stack[:len(w.stack)-1]

		return true
	}

	if w.over() {
		return false
	}

	parent := &w.stack[len(w.stack)-1]
	child := frame{node: node, fn: parent.fn}
	child.bare, child.target = operand(parent, node)

	switch n := node.(type) {
	case *syntax.FuncDecl:
		w.function(n, &child)
	case *syntax.CallExpr:
		w.command(n, &child)
	case *syntax.DeclClause:
		w.declaration(n, &child)
	case *syntax.Assign:
		w.assign(n, parent)
	case *syntax.WordIter:
		if n.Name != nil {
			w.variable(assignment, n.Name, child.fn)
		}
	case *syntax.Word:
		w.word(n, &child)
	case *syntax.ParamExp:
		w.parameter(n, parent, child.fn)
	}

	w.stack = append(w.stack, child)

	return true
}

// operand says how a node stands in the arithmetic of the node above it.
func operand(parent *frame, node syntax.Node) (bare, target bool) {
	switch p := parent.node.(type) {
	case *syntax.ArithmExp, *syntax.ArithmCmd, *syntax.LetClause, *syntax.CStyleLoop:
		return true, false
	case *syntax.ParenArithm:
		return parent.bare, false
	case *syntax.UnaryArithm:
		return parent.bare, p.Op == syntax.Inc || p.Op == syntax.Dec
	case *syntax.BinaryArithm:
		return parent.bare, assigns(p.Op) && node == p.X
	case *syntax.BinaryTest:
		return compares(p.Op), false
	case *syntax.ParamExp:
		// The index is no such place: a bare word in it can be a key.
		return p.Slice != nil && (node == p.Slice.Offset || node == p.Slice.Length), false
	}

	return false, false
}

func assigns(op syntax.BinAritOperator) bool {
	switch op {
	case syntax.Assgn, syntax.AddAssgn, syntax.SubAssgn, syntax.MulAssgn, syntax.QuoAssgn, syntax.RemAssgn, syntax.AndAssgn,
		syntax.OrAssgn, syntax.XorAssgn, syntax.ShlAssgn, syntax.ShrAssgn, syntax.AndBoolAssgn, syntax.OrBoolAssgn,
		syntax.XorBoolAssgn, syntax.PowAssgn:
		return true
	}

	return false
}

// compares reports whether an operator of [[ ]] calculates with both sides.
func compares(op syntax.BinTestOperator) bool {
	switch op {
	case syntax.TsEql, syntax.TsNeq, syntax.TsLss, syntax.TsLeq, syntax.TsGtr, syntax.TsGeq:
		return true
	}

	return false
}

// literal is a text that stands in the file as it is.
type literal struct {
	value string
	at    int32
}

// lit returns the text of a literal. ok is false for an empty one, one with a backslash and one that an
// escaped line break cuts.
func lit(l *syntax.Lit) (literal, bool) {
	return piece(l.Value, offset(l.ValuePos), offset(l.ValueEnd))
}

func piece(value string, from, to int32) (literal, bool) {
	return literal{value: value, at: from}, value != "" && int(to-from) == len(value) && !strings.Contains(value, `\`)
}

// plain returns the text of a word that is one literal, or one quoted string that holds only a literal.
func plain(w *syntax.Word) (literal, bool) {
	if w == nil || len(w.Parts) != 1 {
		return literal{}, false
	}

	switch p := w.Parts[0].(type) {
	case *syntax.Lit:
		return lit(p)
	case *syntax.SglQuoted:
		if !p.Dollar {
			return piece(p.Value, offset(p.Left)+1, offset(p.Right))
		}
	case *syntax.DblQuoted:
		if p.Dollar || len(p.Parts) != 1 {
			break
		}

		if l, ok := p.Parts[0].(*syntax.Lit); ok {
			return lit(l)
		}
	}

	return literal{}, false
}

// isCommand reports whether a text can name a command: it holds nothing that an unquoted word cannot hold.
func isCommand(value string) bool {
	return len(value) <= nameLimit && !strings.ContainsAny(value, " \t\r\n;&|<>()$\"'`")
}

func isVariable(value string) bool { return len(value) <= nameLimit && syntax.ValidName(value) }

// pay adds to the estimate and ends the walk above the bound.
func (w *walker) pay(bytes int) {
	if w.cost += bytes; w.cost > factsLimit && w.err == nil {
		w.err = errFacts
	}
}

// id returns the number of a name. The name is copied: that of an assignment is a part of its whole text.
func (w *walker) id(name string) int32 {
	id, ok := w.ids[name]
	if !ok {
		name = strings.Clone(name)
		id = i32(len(w.names))
		w.ids[name] = id
		w.names = append(w.names, name)
		w.pay(nameCost + len(name))
	}

	return id
}

// add keeps a mark. It returns nil when the name does not stand at its place, which an escaped line break
// causes. The pointer is good until the next call.
func (w *walker) add(k kind, name literal, fn int32) *mark {
	if !bytes.HasPrefix(w.text[name.at:], []byte(name.value)) {
		return nil
	}

	w.pay(markCost)
	w.marks = append(w.marks, mark{name: w.id(name.value), at: name.at, fn: fn, in: none, kind: k})

	return &w.marks[len(w.marks)-1]
}

// variable adds the name of a literal when it is the name of a variable.
func (w *walker) variable(k kind, l *syntax.Lit, fn int32) {
	if name, ok := lit(l); ok && isVariable(name.value) {
		w.add(k, name, fn)
	}
}

func (w *walker) call(name literal, fn int32) {
	if isCommand(name.value) {
		w.add(call, name, fn)
	}
}

// function adds a function; what lies in it belongs to it. One without a name that counts is none.
func (w *walker) function(n *syntax.FuncDecl, child *frame) {
	if n.Name == nil {
		return
	}

	name, ok := lit(n.Name)
	if !ok || !isCommand(name.value) {
		return
	}

	m := w.add(funcDef, name, child.fn)
	if m == nil {
		return
	}

	w.pay(symbolCost)

	m.in = i32(len(w.funcs))
	w.funcs = append(w.funcs, function{parent: child.fn})
	child.fn = m.in
}

// declares reports whether a command declares the names behind it.
func declares(command string) bool {
	switch command {
	case "readonly", "export", "declare", "typeset", "local":
		return true
	}

	return false
}

// declaration reads a declaring command. The parser takes nameref for one too, but Bash has no such command.
func (w *walker) declaration(n *syntax.DeclClause, child *frame) {
	if name, ok := lit(n.Variant); ok && !declares(name.value) {
		w.call(name, child.fn)
	}
}

// command reads the words of a simple command.
func (w *walker) command(n *syntax.CallExpr, child *frame) {
	if len(n.Args) == 0 {
		return
	}

	name, ok := plain(n.Args[0])
	if !ok || declares(name.value) {
		return
	}

	w.call(name, child.fn)

	args := n.Args[1:]

	if name.value == "command" || name.value == "builtin" {
		args = w.behindOptions(args)
		if len(args) == 0 {
			return
		}

		// Any other word behind them is no call: they run a command and skip the functions.
		name, ok = plain(args[0])
		if !ok || name.value != "trap" && name.value != "source" && name.value != "." {
			return
		}

		w.call(name, child.fn)

		args = args[1:]
	}

	switch name.value {
	case "trap":
		args = w.behindOptions(args)
		if len(args) < 2 {
			return
		}

		if action, ok := plain(args[0]); ok && action.value != "-" {
			w.call(action, child.fn)
		}
	case "source", ".":
		if len(args) > 0 {
			w.source(args[0])
		}
	}
}

// behindOptions returns the words behind the options and "--".
func (w *walker) behindOptions(args []*syntax.Word) []*syntax.Word {
	for len(args) > 0 && !w.over() {
		option, ok := plain(args[0])
		if !ok || len(option.value) < 2 || option.value[0] != '-' {
			break
		}

		args = args[1:]

		if option.value == "--" {
			break
		}
	}

	return args
}

// source keeps the path of a file that this one reads.
func (w *walker) source(word *syntax.Word) {
	path, ok := plain(word)
	if !ok || len(path.value) > pathLimit || w.known[path.value] {
		return
	}

	if len(w.paths) == 0 {
		w.pay(nearCost)
	}

	w.pay(pathCost + len(path.value))

	value := strings.Clone(path.value)
	w.known[value] = true
	w.paths = append(w.paths, value)
}

// assign reads NAME=, NAME+= and NAME[i]= of a simple command.
func (w *walker) assign(n *syntax.Assign, parent *frame) {
	if _, ok := parent.node.(*syntax.CallExpr); ok && n.Name != nil {
		w.variable(assignment, n.Name, parent.fn)
	}
}

// word adds a bare name in arithmetic.
func (w *walker) word(n *syntax.Word, child *frame) {
	if !child.bare && !child.target || len(n.Parts) != 1 {
		return
	}

	if l, ok := n.Parts[0].(*syntax.Lit); ok {
		w.variable(use(child.target), l, child.fn)
	}
}

// parameter adds the name of a parameter expansion. In arithmetic a[i] is one without a dollar, and an
// operator can assign to it.
func (w *walker) parameter(n *syntax.ParamExp, parent *frame, fn int32) {
	if n.Param != nil {
		w.variable(use(parent.target && !n.Dollar.IsValid()), n.Param, fn)
	}
}

func use(target bool) kind {
	if target {
		return assignment
	}

	return expansion
}
```

**Step 6.** Run `go test ./internal/backend/shell`. Expected: `ok`.

**Step 7.** `.golangci.yml`: behind the rule `secret-packages` add

```yaml
# The parser reads scripts for the shell index. The other packages of its module run code.
shell-parser:
  files:
    - "!**/internal/backend/shell/**"
  deny:
    - pkg: mvdan.cc/sh
      desc: only internal/backend/shell may import the shell parser
shell-syntax:
  list-mode: lax
  files:
    - "**/internal/backend/shell/**"
  allow:
    - mvdan.cc/sh/v3/syntax$
  deny:
    - pkg: mvdan.cc/sh
      desc: internal/backend/shell uses only the package syntax of the shell parser
```

**Step 8.** `THIRD_PARTY_NOTICES.md`: the first sentence `This file covers what the secret scan brought into aidevassist; it is not a complete list of all modules the binary links.` becomes `This file covers what the secret scan and the shell index brought into aidevassist; it is not a complete list of all modules the binary links.` At the end of the file add the section

````markdown
## mvdan.cc/sh

The binary links the package `syntax` of [mvdan.cc/sh/v3](https://github.com/mvdan/sh) 3.15.0.

```text
Copyright (c) 2016, Daniel Martí. All rights reserved.
````

and below that line, in the same `text` block, the rest of the file `LICENSE` of the module, word for word (`cat "$(go list -m -f '{{.Dir}}' mvdan.cc/sh/v3)/LICENSE"`), then the closing fence.

**Step 9.** Checks: `go vet ./... && golangci-lint run`, `go test -race ./internal/backend/shell`; `git diff -- go.mod` shows the new line `mvdan.cc/sh/v3 v3.15.0` without `// indirect`; `golang.org/x/sync` rises to v0.25.0, the line of `golang.org/x/tools` goes, and `golang.org/x/crypto v0.59.0`, `golang.org/x/net v0.63.0` and `golang.org/x/text v0.44.0` come with `// indirect` (`go mod tidy` asks for them; the binary links nothing new of them). When another line changed, keep it and name it in the commit message. `dprint check` of the toolchain with `THIRD_PARTY_NOTICES.md services/aidevassist/.golangci.yml`. Commit with the message `Shell index: calls, uses and functions of a file from the parser mvdan.cc/sh, not in use yet`.

### Task 3: Declarations, scopes and the definition of a name in a file

Files: change `internal/backend/shell/facts.go`, `internal/backend/shell/facts_test.go`.

Consumes: `walker`, `walk`, `parse`, `steps`, `mark`, `frame`, `operand`, `plain`, `scan`, `list`, `countdownFrom`. Produces: `walker.settle`, `order`, `declaring`, `furtherUse`, `localDef`, `globalDef`.

The rules:

1. **Local declaration:** a name in `local`, or in `declare` or `typeset` without an option that holds `g`, inside of a function. It belongs to the innermost function around it. The first one per name and function is the definition.
2. **Global declaration:** outside of functions a name in a command that only assigns; a name in `readonly` or `export` anywhere; a name in `declare` or `typeset` outside of functions or with an option that holds `g`. The first one per name and file is the definition.
3. The variable of a loop and an assignment in front of a command are no declarations.
4. With an option that holds `f`, `F` or `p`, the declaring commands declare nothing, and their names are no uses.
5. `readonly x` and `export x` in a function that has a local declaration of `x`, or inside of such a function, name the local variable, wherever in the function the local declaration stands. They are no global declaration.
6. A name in a declaring command that is no definition by these rules is a **further declaration**, a use. A plain assignment that is not the first one is an assignment.
7. The declaring commands are read as `DeclClause` and, in POSIX mode or with a quoted first word, as a plain command, with the same result.

A here-document can arrive after later functions (task 5), so the functions get their numbers only after the parse: in preorder of the tree of functions, each with its own number and the last one inside of it. Function A lies in function B when the number of A lies in the range of B. The local variable of a use is then found with one pass per name over the sorted local declarations and uses and a stack of the open declaring functions: each is touched once, whatever the depth. Never walk from a use up through the functions around it.

**Step 1.** Change `internal/backend/shell/facts_test.go`:

- `kindNames` becomes

  ```go
  var kindNames = map[kind]string{
  	call: "call", expansion: "expansion", assignment: "assignment", furtherUse: "further",
  	funcDef: "function", localDef: "local", globalDef: "global",
  }
  ```

- In `scan` the last line becomes

  ```go
  	if err := w.settle(); err != nil {
  		t.Fatal(err)
  	}

  	return w
  ```

- In `TestDialects` the last line becomes `wantList(t, posixOnly+"export X=$y; readonly Z", "call a", "call b", "global X", "expansion y", "global Z")`.
- New tests at the end (the imports `fmt` and `math/rand/v2` come):

```go
func TestDeclarations(t *testing.T) {
	for src, want := range map[string][]string{
		"X=1; X=2; echo $X":      {"global X", "assignment X", "call echo", "expansion X"},
		"X+=1; A[0]=1; B=(x $y)": {"global X", "global A", "global B", "expansion y"},
		"f() { X=1; }":           {"function f", "assignment X in f"},
		"{ X=1; }; $(Y=1)":       {"global X", "global Y"},
		"readonly A=1 B; export C; declare D=1; typeset E": {
			"global A", "global B", "global C", "global D", "global E"},
		"declare -f A; declare -F B; export -p C; declare -p D; export -f E": {},
		"f() { readonly A; export B=1; }":                                    {"function f", "global A in f", "global B in f"},
		"f() { local a b=1; declare c; typeset -r d=1; }": {
			"function f", "local a in f", "local b in f", "local c in f", "local d in f"},
		"f() { declare -g A; declare -gA map; declare -gx X=1; typeset -g Y; }": {
			"function f", "global A in f", "global map in f", "global X in f", "global Y in f"},
		"f() { local x; x=1; echo $x; local x; }": {
			"function f", "local x in f", "assignment x in f of f", "call echo in f", "expansion x in f of f", "further x in f of f"},
		"f() { : $x; local x; }": {"function f", "call : in f", "expansion x in f of f", "local x in f"},
		"f() { local x; export x; readonly x; }; export x": {
			"function f", "local x in f", "further x in f of f", "further x in f of f", "global x"},
		"f() { export x; local x; }": {"function f", "further x in f of f", "local x in f"},
		"f() { local x; g() { export x; : $x; }; }; : $x": {
			"function f", "local x in f", "function g in f", "further x in g of f", "call : in g", "expansion x in g of f", "call :", "expansion x"},
		"f() { local x; g() { local x; : $x; }; : $x; }": {
			"function f", "local x in f", "function g in f", "local x in g", "call : in g", "expansion x in g of g", "call : in f", "expansion x in f of f"},
		"f() { local x; declare -g x=1; }; export x": {"function f", "local x in f", "global x in f", "further x"},
		"f() { local x; }; g() { : $x; }":            {"function f", "local x in f", "function g", "call : in g", "expansion x in g"},
		"local x":                            {"further x"},
		"X=1; export X":                      {"global X", "further X"},
		"export X; X=1":                      {"global X", "assignment X"},
		"for i in a; do i=1; done":           {"assignment i", "global i"},
		"X=1 run; X=2":                       {"assignment X", "call run", "global X"},
		"X=1 export Y":                       {"assignment X", "global Y"},
		"export \"A\" 'B' \"C=1\" $D E=1 \"$F\"": {"global A", "global B", "expansion D", "global E", "expansion F"},
		"declare -r $opts A; declare -- B; \"export\" C=$c": {
			"expansion opts", "global A", "global B", "global C", "expansion c"},
		"nameref a; X=1 nameref b": {"call nameref", "assignment X", "call nameref"},
	} {
		wantList(t, src, want...)
	}
}

// A declaring command is a clause for Bash and a plain command for POSIX.
func TestBothDialectsGiveTheSameDeclarations(t *testing.T) {
	for _, src := range []string{
		"export A=1 B C=\"$d\" E+=1 \"F\" 'G=1' H$i; readonly -p J; readonly -a K",
		"f() { export x; local x y=1; readonly y; local -r z; x=1; }; local w; export x",
		"X=1; export X; X=2 run; for i in $X; do readonly i; done",
	} {
		var got [][]string

		for _, lang := range []syntax.LangVariant{syntax.LangBash, syntax.LangPOSIX} {
			w, err := walk(context.Background(), []byte(src), lang)
			if err != nil {
				t.Fatalf("%q as %s: %v", src, lang, err)
			}

			if err := w.settle(); err != nil {
				t.Fatal(err)
			}

			got = append(got, list(w))
		}

		if !slices.Equal(got[0], got[1]) {
			t.Errorf("%q:\nBash  %q\nPOSIX %q", src, got[0], got[1])
		}
	}
}

func TestFunctionsAreNumberedInPreorder(t *testing.T) {
	w := scan(t, "a() { b() { c() { :; }; }; d() { :; }; }; e() { :; }")

	var got []string
	for _, f := range w.funcs {
		got = append(got, fmt.Sprintf("in %d, last %d, depth %d", f.parent, f.last, f.depth))
	}

	want := []string{"in -1, last 3, depth 0", "in 0, last 2, depth 1", "in 1, last 2, depth 2", "in 0, last 3, depth 1", "in -1, last 4, depth 0"}
	if !slices.Equal(got, want) {
		t.Errorf("functions = %q, want %q", got, want)
	}
}

// randomFunctions writes functions inside each other with local variables, uses and exports.
func randomFunctions(r *rand.Rand, b *strings.Builder, depth int) {
	for range 1 + r.IntN(4) {
		name := string(rune('a' + r.IntN(3)))

		switch r.IntN(6) {
		case 0:
			b.WriteString("local " + name + "\n")
		case 1:
			b.WriteString(": $" + name + "\n")
		case 2:
			b.WriteString("export " + name + "\n")
		case 3:
			b.WriteString(name + "=1\n")
		default:
			if depth < 5 {
				fmt.Fprintf(b, "f%d() { :\n", r.IntN(9))
				randomFunctions(r, b, depth+1)
				b.WriteString("}\n")
			}
		}
	}
}

// The pass with the stack must agree with a plain search through the functions around a use.
func TestLocalVariablesAgreeWithAPlainSearch(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))

	for range 300 {
		var b strings.Builder

		randomFunctions(r, &b, 0)

		w := scan(t, b.String())

		for _, m := range w.marks {
			if m.kind == call || m.kind == funcDef || m.kind == localDef {
				continue
			}

			want := int32(none)

			for _, d := range w.marks {
				if d.kind == localDef && d.name == m.name && d.fn <= m.fn && m.fn <= w.funcs[d.fn].last {
					want = max(want, d.fn)
				}
			}

			if m.in != want || m.kind == globalDef && want != none {
				t.Fatalf("%s\n%s %s at %d names the variable of %d, want %d", b.String(), kindNames[m.kind], w.names[m.name], m.at, m.in, want)
			}
		}
	}
}

func TestSettlingEndsWithTheContext(t *testing.T) {
	src := strings.Repeat("f() { local x; : $x; }\nX=1\n", 1000)

	for looks := 0; ; looks++ {
		w, err := walk(context.Background(), []byte(src), syntax.LangBash)
		if err != nil {
			t.Fatal(err)
		}

		w.steps = steps{ctx: countdownFrom(looks)}

		if err := w.settle(); err == nil {
			if looks < 10 {
				t.Errorf("only %d looks", looks)
			}

			break
		} else if !errors.Is(err, context.Canceled) {
			t.Fatalf("after %d looks: %v", looks, err)
		}
	}
}
```

**Step 2.** Run `go test ./internal/backend/shell`. Expected: it does not compile, `undefined: furtherUse`.

**Step 3.** Change `internal/backend/shell/facts.go`. The imports `cmp` and `slices` come.

The kinds, `mark`, `function` and `frame` become:

```go
// The uses come first, the definitions behind them.
const (
	call kind = iota
	expansion
	assignment
	furtherUse // a further declaration
	funcDef
	localDef
	globalDef
	// These three exist only until settle: the first one of a name becomes globalDef, the others uses.
	maybeAssigned // by a command that only assigns, outside of functions
	maybeDeclared // by a command that declares it for the whole script
	maybeLocal    // by readonly or export in a function: when it has a local variable of that name, that one
)

// mark is a place in a file that holds a name.
type mark struct {
	name int32 // in names
	at   int32 // the offset of its first byte
	fn   int32 // the innermost function around it
	in   int32 // the function that declares the variable locally; of funcDef the function itself
	kind kind
}

// function is a function of the file. In the order of the file the one around it stands in front of it;
// after settle its place is its number in the preorder of the tree of functions.
type function struct {
	parent int32 // in the order of the file
	last   int32 // the last number inside of it
	depth  int32 // the functions around it
}

// frame is a node around the current one.
type frame struct {
	node   syntax.Node
	fn     int32     // the function around what lies below
	bare   bool      // the node stands where a bare name is a variable
	target bool      // an operator assigns to the node
	args   bool      // the first word of the command is behind us
	decl   declaring // of a declaring command
}

// declaring says how a command declares the names behind it.
type declaring struct {
	command string // "" for every other command
	global  bool   // an option holds g
	nothing bool   // an option holds f, F or p
}

// option reads a word behind the command. It returns false for the first one that is no option. A word
// made at run time can be one.
func (d *declaring) option(w *syntax.Word) bool {
	o, ok := plain(w)

	switch {
	case !ok:
		return true
	case o.value == "--" || len(o.value) < 2 || o.value[0] != '-' && o.value[0] != '+':
		return false
	case o.value[0] == '-':
		d.global = d.global || strings.Contains(o.value, "g")
		d.nothing = d.nothing || strings.ContainsAny(o.value, "fFp")
	}

	return true
}

// kind says what a name behind the command is in the function fn. ok is false when it is nothing.
func (d *declaring) kind(fn int32) (k kind, ok bool) {
	inside := fn != none

	switch {
	case d.command == "" || d.nothing:
		return 0, false
	case d.command == "local" && !inside:
		return furtherUse, true
	case d.command == "local", inside && !d.global && (d.command == "declare" || d.command == "typeset"):
		return localDef, true
	case inside && (d.command == "readonly" || d.command == "export"):
		return maybeLocal, true
	}

	return maybeDeclared, true
}
```

`walker` gets two fields behind `funcs`:

```go
global []int32 // for every name the mark of its global declaration, none without one
first  []int32 // for every name the mark of the first assignment to a variable that is not local
```

In `visit` the switch becomes:

```go
switch n := node.(type) {
case *syntax.Lit:
	// The command of a clause: the assignments in front of it come before, its arguments behind.
	if _, ok := parent.node.(*syntax.DeclClause); ok {
		parent.args = true
	}
case *syntax.FuncDecl:
	w.function(n, &child)
case *syntax.CallExpr:
	w.command(n, &child)
case *syntax.DeclClause:
	w.declaration(n, &child)
case *syntax.Assign:
	w.assign(n, parent)
case *syntax.WordIter:
	if n.Name != nil {
		w.variable(assignment, n.Name, child.fn)
	}
case *syntax.Word:
	w.word(n, parent, &child)
case *syntax.ParamExp:
	w.parameter(n, parent, child.fn)
}
```

`declaration`, `assign` and `word` become:

```go
// declaration reads a declaring command. The parser takes nameref for one too, but Bash has no such command.
func (w *walker) declaration(n *syntax.DeclClause, child *frame) {
	if !declares(n.Variant.Value) {
		if name, ok := lit(n.Variant); ok {
			w.call(name, child.fn)
		}

		return
	}

	child.decl.command = n.Variant.Value

	for _, arg := range n.Args {
		if w.over() || arg.Name != nil || !child.decl.option(arg.Value) {
			break
		}
	}
}

// assign reads NAME=, NAME+= and NAME[i]= of a command, and the arguments of a declaring clause.
func (w *walker) assign(n *syntax.Assign, parent *frame) {
	switch p := parent.node.(type) {
	case *syntax.CallExpr:
		k := assignment
		if len(p.Args) == 0 && parent.fn == none {
			k = maybeAssigned
		}

		if n.Name != nil {
			w.variable(k, n.Name, parent.fn)
		}
	case *syntax.DeclClause:
		switch {
		case n.Name == nil:
			w.declare(n.Value, parent)
		case !parent.args:
			w.variable(assignment, n.Name, parent.fn)
		default:
			if k, ok := parent.decl.kind(parent.fn); ok {
				w.variable(k, n.Name, parent.fn)
			}
		}
	}
}

// declare reads an argument of a declaring command that is a word.
func (w *walker) declare(word *syntax.Word, parent *frame) {
	k, ok := parent.decl.kind(parent.fn)
	if !ok {
		return
	}

	if name, ok := declared(word); ok {
		w.add(k, name, parent.fn)
	}
}

// declared returns the name in NAME, "NAME", NAME=…, NAME+=… and NAME[…
func declared(word *syntax.Word) (literal, bool) {
	if name, ok := plain(word); ok && isVariable(name.value) {
		return name, true
	}

	if word == nil || len(word.Parts) == 0 {
		return literal{}, false
	}

	first, ok := word.Parts[0].(*syntax.Lit)
	if !ok {
		return literal{}, false
	}

	end := strings.IndexAny(first.Value, "=+[")
	if end < 0 || first.Value[end] == '+' && !strings.HasPrefix(first.Value[end:], "+=") {
		return literal{}, false
	}

	name := literal{value: first.Value[:end], at: offset(first.ValuePos)}

	return name, isVariable(name.value)
}

// word adds a bare name in arithmetic, and the names behind a declaring command.
func (w *walker) word(n *syntax.Word, parent, child *frame) {
	if _, ok := parent.node.(*syntax.CallExpr); ok {
		if parent.args {
			w.declare(n, parent)
		}

		parent.args = true

		return
	}

	if !child.bare && !child.target || len(n.Parts) != 1 {
		return
	}

	if l, ok := n.Parts[0].(*syntax.Lit); ok {
		w.variable(use(child.target), l, child.fn)
	}
}
```

In `command` the lines

```go
name, ok := plain(n.Args[0])
if !ok || declares(name.value) {
	return
}
```

become

```go
	name, ok := plain(n.Args[0])
	if !ok {
		return
	}

	if declares(name.value) {
		child.decl.command = name.value

		for _, arg := range n.Args[1:] {
			if _, named := declared(arg); named || w.over() || !child.decl.option(arg) {
				break
			}
		}

		return
	}
```

At the end of the file add:

```go
// order sorts list and reports whether it did. When the work is over all elements count as equal, so that
// the sort has nothing left to do.
func order[T any](s *steps, list []T, compare func(a, b T) int) bool {
	slices.SortFunc(list, func(a, b T) int {
		if s.over() {
			return 0
		}

		return compare(a, b)
	})

	return s.err == nil
}

// settle says what every mark is, once the whole file is read. Each of its parts stops when the work is over
// and then leaves the marks unfinished, so the next one must not use them.
func (w *walker) settle() error {
	w.number()

	if order(&w.steps, w.marks, func(a, b mark) int { return cmp.Compare(a.at, b.at) }) {
		w.scopes()
		w.choose()
	}

	return w.err
}

// number gives the functions their numbers in the preorder of the tree, by passes over the list: the
// function around another one stands in front of it.
func (w *walker) number() {
	size, next, numbers := make([]int32, len(w.funcs)), make([]int32, len(w.funcs)), make([]int32, len(w.funcs))

	for i := len(w.funcs) - 1; i >= 0; i-- {
		if w.over() {
			return
		}

		size[i]++

		if p := w.funcs[i].parent; p != none {
			size[p] += size[i]
		}
	}

	sorted, root := make([]function, len(w.funcs)), int32(0)

	for i, f := range w.funcs {
		if w.over() {
			return
		}

		free := &root // the next free number in the function around this one
		if f.parent != none {
			free = &next[f.parent]
			f.depth = sorted[numbers[f.parent]].depth + 1
		}

		numbers[i] = *free
		next[i] = *free + 1
		f.last = *free + size[i] - 1
		*free += size[i]
		sorted[numbers[i]] = f
	}

	w.funcs = sorted

	for i := range w.marks {
		if w.over() {
			return
		}

		m := &w.marks[i]
		if m.fn != none {
			m.fn = numbers[m.fn]
		}

		if m.kind == funcDef {
			m.in = numbers[m.in]
		}
	}
}

// scopes finds for every use of a variable the innermost function around it that declares the name locally.
// The declarations and the uses are sorted by name and function; one pass with a stack of the open declaring
// functions touches each of them once. A declaration counts for what stands in front of it too.
func (w *walker) scopes() {
	var declared, uses []int32

	for i := range w.marks {
		if w.over() {
			return
		}

		switch m := &w.marks[i]; m.kind {
		case localDef:
			declared = append(declared, i32(i))
		case expansion, assignment, furtherUse, maybeLocal:
			if m.fn != none {
				uses = append(uses, i32(i))
			}
		}
	}

	byName := func(a, b int32) int {
		x, y := &w.marks[a], &w.marks[b]

		return cmp.Or(cmp.Compare(x.name, y.name), cmp.Compare(x.fn, y.fn), cmp.Compare(a, b))
	}

	if !order(&w.steps, declared, byName) || !order(&w.steps, uses, byName) {
		return
	}

	// The first declaration per name and function is the definition, a further one names its variable.
	kept := declared[:0]

	for _, i := range declared {
		if w.over() {
			return
		}

		m := &w.marks[i]
		m.in = m.fn

		if len(kept) > 0 && w.marks[kept[len(kept)-1]].name == m.name && w.marks[kept[len(kept)-1]].fn == m.fn {
			m.kind = furtherUse
		} else {
			kept = append(kept, i)
		}
	}

	var open []int32 // the functions around the current use that declare its name, the innermost last

	name := int32(none)

	for _, i := range uses {
		m := &w.marks[i]

		if m.name != name {
			name, open = m.name, open[:0]
		}

		for len(kept) > 0 {
			d := &w.marks[kept[0]]
			if w.over() || d.name > name || d.name == name && d.fn > m.fn {
				break
			}

			if d.name == name {
				open = append(w.closed(open, d.fn), d.fn)
			}

			kept = kept[1:]
		}

		if w.over() {
			return
		}

		open = w.closed(open, m.fn)
		if len(open) > 0 {
			m.in = open[len(open)-1]
		}
	}
}

// closed takes the functions off the stack that end in front of the function fn.
func (w *walker) closed(open []int32, fn int32) []int32 {
	for len(open) > 0 && !w.over() && w.funcs[open[len(open)-1]].last < fn {
		open = open[:len(open)-1]
	}

	return open
}

// choose picks the global declaration and the first assignment of every name, in the order of the file.
func (w *walker) choose() {
	w.global, w.first = slices.Repeat([]int32{none}, len(w.names)), slices.Repeat([]int32{none}, len(w.names))

	for i := range w.marks {
		if w.over() {
			return
		}

		m := &w.marks[i]

		switch {
		case m.kind == maybeLocal && m.in != none:
			m.kind = furtherUse
		case m.kind < maybeAssigned:
		case w.global[m.name] == none:
			w.global[m.name], m.kind = i32(i), globalDef
		case m.kind == maybeAssigned:
			m.kind = assignment
		default:
			m.kind = furtherUse
		}

		if m.kind == assignment && m.in == none && w.first[m.name] == none {
			w.first[m.name] = i32(i)
		}
	}
}
```

**Step 4.** Run `go test ./internal/backend/shell`. Expected: `ok`.

**Step 5.** Checks: `go vet ./... && golangci-lint run`, `go test -race ./internal/backend/shell`. Commit with the message `Shell index: declarations, local variables and the global declaration of a name, not in use yet`.

### Task 4: Positions, last lines and the finished facts of a file

Files: change `internal/backend/shell/facts.go`, `internal/backend/shell/facts_test.go`.

Consumes: `walker.settle`, `order`, `walk`, `parse`, `steps`, `mark`, `frame`, `scan`, `countdownFrom`. Produces: `facts`, `symbol`, `extract`, `closing`, `facts.id`, `facts.usesOf`, `facts.callsOf`, `facts.defsOf`, `fileCost`, and for tests `factsOf`, `installer`.

The rules:

1. Positions come from byte offsets only. Never use `Line()` or `Col()` of the parser: they are 0 behind line 262,143 or column 16,383. One pass over the text turns the sorted offsets into 0-based lines and UTF-16 columns, with the rule of `lsp.UTF16Col`.
2. The first line of a function is that of its first character (`function` or the name), that of a global declaration the line of its name. The last line is that of the last character in front of the furthest end inside of it. The ends come from the position fields of the nodes, with the length of the closing word. A closing word can be shorter in another form: `}` instead of `done`, `]` instead of `))`.
3. Each end counts for all functions and declarations around it: one pass from the last to the first hands it on.
4. The facts are complete then, never change and hold no source text.

**Step 1.** Add to `internal/backend/shell/facts_test.go` (the imports `os`, `runtime`, `unicode/utf16`, `unsafe` and, as `lsp`, `MOD/internal/backend/lsp` come):

```go
// factsOf reads a script that must parse.
func factsOf(t *testing.T, src string) *facts {
	t.Helper()

	f, err := extract(context.Background(), []byte(src))
	if err != nil || f.broken {
		t.Fatalf("%.200q: %+v, %v; want it read", src, f, err)
	}

	return f
}

// outline returns the symbols as "name first-last line:column depth".
func outline(f *facts) []string {
	out := []string{}
	for _, s := range f.symbols {
		out = append(out, fmt.Sprintf("%s %d-%d %d:%d %d", f.names[s.name], s.first, s.last, s.line, s.char, s.depth))
	}

	return out
}

func wantOutline(t *testing.T, src string, want ...string) {
	t.Helper()

	if got := outline(factsOf(t, src)); !slices.Equal(got, want) {
		t.Errorf("%.200q:\n got %q\nwant %q", src, got, want)
	}
}

func TestLastLines(t *testing.T) {
	for src, want := range map[string][]string{
		"f() {\n  a\n}\nb\n":                        {"f 0-2 0:0 0"},
		"f() (\n  a\n)\nb\n":                        {"f 0-2 0:0 0"},
		"f() if a; then\n  b\nelse\n  c\nfi\nd\n":   {"f 0-4 0:0 0"},
		"f() while a; do\n  b\ndone\nc\n":           {"f 0-2 0:0 0"},
		"f() for i in x; do\n  b\ndone\nc\n":        {"f 0-2 0:0 0"},
		"f() for ((;;)) {\n  b\n}\nc\n":             {"f 0-2 0:0 0"},
		"f() case x in\n  y) a ;;\nesac\nb\n":       {"f 0-2 0:0 0"},
		"f() ((\n  1\n))\na\n":                      {"f 0-2 0:0 0"},
		"f() { a; } >x \\\n  2>y\nb\n":              {"f 0-1 0:0 0"},
		"f() {\n  a \"\n\" 'b\n'\n}\n":              {"f 0-4 0:0 0"},
		"function f\n{\n  a\n}\n":                   {"f 0-3 0:9 0"},
		"f() { g() { a; }; h() { b; }; }; i() { :; }": {
			"f 0-0 0:0 0", "g 0-0 0:6 1", "h 0-0 0:18 1", "i 0-0 0:33 0"},
		"X='a\nb'\nY=1\n":                           {"X 0-1 0:0 0", "Y 2-2 2:0 0"},
		"X=$(\n  a\n)\nb\n":                         {"X 0-2 0:0 0"},
		"X=$[\n1\n]\nb\n":                           {"X 0-2 0:0 0"},
		"X=`\na\n`\nY=\nb\n":                        {"X 0-2 0:0 0", "Y 3-3 3:0 0"},
		"readonly \\\n  X=1\n":                      {"X 1-1 1:2 0"},
		"export A=1 B=(\n1\n)\nb\n":                 {"A 0-0 0:7 0", "B 0-2 0:11 0"},
		"f() {\n  readonly X\n  g() { local y; }\n}": {"f 0-3 0:0 0", "X 1-1 1:11 1", "g 2-2 2:2 1"},
		posixOnly + "export X='\n'\nb\n":            {"X 1-2 1:7 0"},
	} {
		wantOutline(t, src, want...)
	}
}

func TestPositions(t *testing.T) {
	wantOutline(t, ": é😀; X=1", "X 0-0 0:7 0")
	wantOutline(t, ": a\r\nX=1\r\n", "X 1-1 1:0 0")
	wantOutline(t, strings.Repeat("\n", 262_144)+"X=1", "X 262144-262144 262144:0 0")
	wantOutline(t, strings.Repeat(" ", 16_384)+"X=1", "X 0-0 0:16384 0")

	const line = "a é😀 \t$x \"$y\" ü"

	for _, m := range factsOf(t, line).marks {
		if want := lsp.UTF16Col(line, int(m.at)); int(m.char) != want {
			t.Errorf("the name at byte %d has column %d, want %d", m.at, m.char, want)
		}
	}
}

func installer(t *testing.T) string {
	t.Helper()

	text, err := os.ReadFile("../../../../../install/install.sh")
	if err != nil {
		t.Fatal(err)
	}

	return string(text)
}

func TestEveryNameOfTheInstallerStandsAtItsPlace(t *testing.T) {
	text := installer(t)
	f, lines := factsOf(t, text), strings.Split(text, "\n")

	at := func(line, char int32, name string) {
		units := utf16.Encode([]rune(lines[line]))
		if end := int(char) + width(name); end > len(units) || string(utf16.Decode(units[char:end])) != name {
			t.Errorf("%s does not stand at %d:%d", name, line, char)
		}
	}

	for _, m := range f.marks {
		at(m.line, m.char, f.names[m.name])
	}

	functions := 0

	for _, s := range f.symbols {
		at(s.line, s.char, f.names[s.name])

		if s.fn != none {
			functions++
		}
	}

	if functions != 82 {
		t.Errorf("%d functions, want 82", functions)
	}
}

func TestTheListsOfAFile(t *testing.T) {
	f := factsOf(t, "f() { a; b; a; }\nf() { a $x; }\nx=1; a; x=2")

	texts := func(list []int32) []string {
		out := []string{}
		for _, i := range list {
			out = append(out, fmt.Sprintf("%s %d", kindNames[f.marks[i].kind], f.marks[i].line))
		}

		return out
	}

	uses := func(name string) []string {
		id, ok := f.id(name)
		if !ok {
			return nil
		}

		return texts(f.usesOf(id))
	}

	if !slices.IsSorted(f.names) || !slices.Equal(uses("a"), []string{"call 0", "call 0", "call 1", "call 2"}) ||
		!slices.Equal(uses("x"), []string{"expansion 1", "assignment 2"}) || len(uses("f")) != 0 || uses("none") != nil {
		t.Errorf("names %q, uses of a %q, of x %q", f.names, uses("a"), uses("x"))
	}

	if got := [][]string{texts(f.callsOf(0)), texts(f.callsOf(1))}; !slices.Equal(got[0], []string{"call 0", "call 0", "call 0"}) || !slices.Equal(got[1], []string{"call 1"}) {
		t.Errorf("calls = %q", got)
	}

	id, _ := f.id("f")
	x, _ := f.id("x")

	if !slices.Equal(f.defsOf(id), []int32{0, 1}) || f.global[id] != none || f.global[x] != 2 || f.symbols[2].fn != none || f.symbols[f.funcs[1]].first != 1 {
		t.Errorf("functions f %d, variables %d, symbols %+v", f.defsOf(id), f.global, f.symbols)
	}
}

func TestABrokenFileHasNoFacts(t *testing.T) {
	f, err := extract(context.Background(), []byte("a\nif"))
	if err != nil || !f.broken || f.cost != fileCost || len(f.marks) != 0 {
		t.Errorf("%+v, %v; want a broken file", f, err)
	}
}

func TestExtractingEndsWithTheContext(t *testing.T) {
	text := []byte(strings.Repeat("f() { local x; : $x; }\nX=1\n", 400))

	for looks := 0; ; looks++ {
		f, err := extract(countdownFrom(looks), text)
		if err == nil {
			if len(f.symbols) != 401 || looks < 40 {
				t.Errorf("%d symbols after %d looks", len(f.symbols), looks)
			}

			break
		}

		if f != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("after %d looks: %v, %v; want the error of the context", looks, f, err)
		}
	}
}

// The bounds of the memory rest on the estimate.
func TestTheEstimateIsNotFarBelowTheHeap(t *testing.T) {
	if size := unsafe.Sizeof(mark{}); size+8 != markCost {
		t.Errorf("a mark has %d bytes; with its places in two lists that is not markCost", size)
	}

	names, functions := strings.Builder{}, strings.Builder{}
	for i := range 20_000 {
		fmt.Fprintf(&names, "a%d\n", i)
		fmt.Fprintf(&functions, "f%d() { :; }\n", i)
	}

	for name, c := range map[string]struct {
		text   string
		copies int
	}{
		"calls":     {strings.Repeat("a $x;", 50_000), 1},
		"names":     {names.String(), 1},
		"functions": {functions.String(), 1},
		"a script":  {installer(t), 10},
		"small":     {"X=1\nf() { a; }\n. b.sh\n", 2000},
	} {
		text, all, cost := []byte(c.text), make([]*facts, c.copies), 0

		var before, after runtime.MemStats

		runtime.GC()
		runtime.ReadMemStats(&before)

		for i := range all {
			f, err := extract(context.Background(), text)
			if err != nil {
				t.Fatal(err)
			}

			all[i] = f
			cost += f.cost
		}

		runtime.GC()
		runtime.ReadMemStats(&after)

		if heap := int(after.HeapAlloc) - int(before.HeapAlloc); 2*cost < heap {
			t.Errorf("%s: %d bytes on the heap, estimated %d", name, heap, cost)
		}

		runtime.KeepAlive(all)
		runtime.KeepAlive(text)
	}
}
```

**Step 2.** Run `go test ./internal/backend/shell`. Expected: it does not compile, `undefined: extract`.

**Step 3.** Change `internal/backend/shell/facts.go`. The imports `unicode/utf16` and `unicode/utf8` come.

The constants of the estimate get `fileCost = 1024 // of every file, its places in the cache and in a handle included` as their first line. `mark` and `frame` become the following, `walker` gets the field `spans []span` behind `funcs`, `function` the field `span int32 // in spans` as its last one:

```go
// mark is a place in a file that holds a name.
type mark struct {
	name int32 // in names
	at   int32 // the offset of its first byte
	fn   int32 // the innermost function around it
	in   int32 // the function that declares the variable locally; of funcDef the function itself
	line int32
	char int32 // in UTF-16 units
	ref  int32 // of a global declaration its span, and in the finished facts of a definition its symbol
	kind kind
}

// span is the extent of a function or a global declaration: offsets first, lines after place. The one
// around it stands in front of it.
type span struct {
	parent int32
	first  int32
	end    int32 // the offset behind the last character, then the last line
}

// frame is a node around the current one.
type frame struct {
	node   syntax.Node
	fn     int32     // the function around what lies below
	span   int32     // the function or global declaration around it
	bare   bool      // the node stands where a bare name is a variable
	target bool      // an operator assigns to the node
	args   bool      // the first word of the command is behind us
	decl   declaring // of a declaring command
}
```

In `walk` the first frame becomes `{fn: none, span: none}`. `visit` becomes:

```go
// visit is called for every node, and with nil when the children of one are done.
func (w *walker) visit(node syntax.Node) bool {
	if node == nil {
		w.stack = w.stack[:len(w.stack)-1]

		return true
	}

	if w.over() {
		return false
	}

	parent := &w.stack[len(w.stack)-1]
	child := frame{node: node, fn: parent.fn, span: parent.span}
	child.bare, child.target = operand(parent, node)

	switch n := node.(type) {
	case *syntax.Lit:
		// The command of a clause: the assignments in front of it come before, its arguments behind.
		if _, ok := parent.node.(*syntax.DeclClause); ok {
			parent.args = true
		}
	case *syntax.FuncDecl:
		w.function(n, &child)
	case *syntax.CallExpr:
		w.command(n, &child)
	case *syntax.DeclClause:
		w.declaration(n, &child)
	case *syntax.Assign:
		w.assign(n, parent, &child)
	case *syntax.WordIter:
		if n.Name != nil {
			w.variable(assignment, n.Name, child.fn)
		}
	case *syntax.Word:
		w.word(n, parent, &child)
	case *syntax.ParamExp:
		w.parameter(n, parent, child.fn)
	}

	end, length := closing(node)
	w.reach(child.span, end, length)

	w.stack = append(w.stack, child)

	return true
}

// closing returns the place and the length of the word, bracket or quote that closes a node; the place is
// not valid for a node that ends with a child. End is never called: for a chain it is linear in its length.
func closing(node syntax.Node) (syntax.Pos, int32) {
	switch n := node.(type) {
	case *syntax.Lit:
		return n.ValueEnd, 0
	case *syntax.SglQuoted:
		return n.Right, 1
	case *syntax.DblQuoted:
		return n.Right, 1
	case *syntax.CmdSubst:
		return n.Right, 1
	case *syntax.ProcSubst:
		return n.Rparen, 1
	case *syntax.ParamExp:
		return n.Rbrace, 1
	case *syntax.ArithmExp:
		if n.Bracket {
			return n.Right, 1
		}

		return n.Right, 2
	case *syntax.ArithmCmd:
		return n.Right, 2
	case *syntax.ParenArithm:
		return n.Rparen, 1
	case *syntax.UnaryArithm:
		return n.OpPos, 1
	case *syntax.ArrayExpr:
		return n.Rparen, 1
	case *syntax.ExtGlob:
		return n.Pattern.ValueEnd, 1
	case *syntax.Subshell:
		return n.Rparen, 1
	case *syntax.Block:
		return n.Rbrace, 1
	case *syntax.IfClause:
		return n.FiPos, 2
	case *syntax.WhileClause:
		return n.DonePos, loopEnd(n.Braces)
	case *syntax.ForClause:
		return n.DonePos, loopEnd(n.Braces)
	case *syntax.CStyleLoop:
		return n.Rparen, 2
	case *syntax.CaseClause:
		return n.Esac, 4
	case *syntax.TestClause:
		return n.Right, 2
	case *syntax.ParenTest:
		return n.Rparen, 1
	case *syntax.TimeClause:
		return n.Time, 4
	}

	return syntax.Pos{}, 0
}

// loopEnd is the length of done, or of the brace of a loop with braces.
func loopEnd(braces bool) int32 {
	if braces {
		return 1
	}

	return 4
}

// reach moves the end of the innermost span to the end of a closing word.
func (w *walker) reach(span int32, end syntax.Pos, length int32) {
	if span != none && end.IsValid() {
		w.spans[span].end = max(w.spans[span].end, offset(end)+length)
	}
}

// open starts a span at the offset first; what lies below child belongs to it.
func (w *walker) open(child *frame, first int32) int32 {
	w.pay(symbolCost)
	w.spans = append(w.spans, span{parent: child.span, first: first, end: first + 1})
	child.span = i32(len(w.spans) - 1)

	return child.span
}

// candidate opens the span of a mark that can become a global declaration.
func (w *walker) candidate(m *mark, child *frame) {
	if m != nil && m.kind >= maybeAssigned {
		m.ref = w.open(child, m.at)
	}
}
```

`variable` returns its mark: `func (w *walker) variable(k kind, l *syntax.Lit, fn int32) *mark`, with `return w.add(k, name, fn)` in the `if` and `return nil` behind it. `function`, `assign` and `declare` become:

```go
// function adds a function; what lies in it belongs to it. One without a name that counts is none.
func (w *walker) function(n *syntax.FuncDecl, child *frame) {
	if n.Name == nil {
		return
	}

	name, ok := lit(n.Name)
	if !ok || !isCommand(name.value) {
		return
	}

	m := w.add(funcDef, name, child.fn)
	if m == nil {
		return
	}

	m.in = i32(len(w.funcs))
	w.funcs = append(w.funcs, function{parent: child.fn, span: w.open(child, offset(n.Position))})
	child.fn = m.in
}

// assign reads NAME=, NAME+= and NAME[i]= of a command, and the arguments of a declaring clause.
func (w *walker) assign(n *syntax.Assign, parent, child *frame) {
	switch p := parent.node.(type) {
	case *syntax.CallExpr:
		k := assignment
		if len(p.Args) == 0 && parent.fn == none {
			k = maybeAssigned
		}

		if n.Name != nil {
			w.candidate(w.variable(k, n.Name, parent.fn), child)
		}
	case *syntax.DeclClause:
		switch {
		case n.Name == nil:
			w.declare(n.Value, parent, child)
		case !parent.args:
			w.variable(assignment, n.Name, parent.fn)
		default:
			if k, ok := parent.decl.kind(parent.fn); ok {
				w.candidate(w.variable(k, n.Name, parent.fn), child)
			}
		}
	}
}

// declare reads an argument of a declaring command that is a word.
func (w *walker) declare(word *syntax.Word, parent, child *frame) {
	k, ok := parent.decl.kind(parent.fn)
	if !ok {
		return
	}

	if name, ok := declared(word); ok {
		w.candidate(w.add(k, name, parent.fn), child)
	}
}
```

In `word` the call becomes `w.declare(n, parent, child)`. At the end of the file add:

```go
// symbol is an entry of the outline: a function or a global declaration.
type symbol struct {
	name  int32
	first int32 // its first line
	last  int32 // its last line
	line  int32 // of the name
	char  int32
	depth int32 // the functions around it
	fn    int32 // the number of the function, none for a variable
}

// facts are what one file says. They do not change once extract has returned them.
type facts struct {
	broken bool // it does not parse
	size   int64
	cost   int // the estimate of its memory

	names   []string // sorted
	global  []int32  // for every name its global declaration in symbols
	first   []int32  // for every name the mark of the first assignment to a variable that is not local
	marks   []mark   // in the order of the file
	symbols []symbol // in the order of the file, so a function stands in front of what is in it
	funcs   []int32  // for every function its symbol
	paths   []string // behind source

	// Lists of marks and symbols by a number: those of n lie from From[n] to From[n+1].
	uses, usesFrom   []int32 // the uses by name
	defs, defsFrom   []int32 // the functions by name, as symbols
	calls, callsFrom []int32 // the calls by the function around them
}

// id returns the number of a name.
func (f *facts) id(name string) (int32, bool) {
	at, ok := slices.BinarySearch(f.names, name)

	return i32(at), ok
}

func (f *facts) usesOf(name int32) []int32 { return f.uses[f.usesFrom[name]:f.usesFrom[name+1]] }
func (f *facts) defsOf(name int32) []int32 { return f.defs[f.defsFrom[name]:f.defsFrom[name+1]] }
func (f *facts) callsOf(fn int32) []int32  { return f.calls[f.callsFrom[fn]:f.callsFrom[fn+1]] }

// width is the length of a name in UTF-16 units.
func width(name string) int {
	n := 0
	for _, r := range name {
		n += utf16.RuneLen(r)
	}

	return n
}

// extract reads a file. One that does not parse is an answer too.
func extract(ctx context.Context, text []byte) (*facts, error) {
	w, err := parse(ctx, text)
	if err != nil {
		return nil, err
	}

	if w == nil {
		return &facts{broken: true, size: int64(len(text)), cost: fileCost}, nil
	}

	if err := w.settle(); err != nil {
		return nil, err
	}

	w.place()

	return w.build()
}

// spot is an offset whose line is wanted. to is a mark, or ^(2*s) for the first and ^(2*s+1) for the last
// character of the span s.
type spot struct{ at, to int32 }

// place turns the offsets into lines and columns, with one pass over the text.
func (w *walker) place() {
	// The end of a function counts for all around it.
	for _, s := range slices.Backward(w.spans) {
		if w.over() {
			return
		}

		if s.parent != none {
			w.spans[s.parent].end = max(w.spans[s.parent].end, s.end)
		}
	}

	spots := make([]spot, 0, len(w.marks)+2*len(w.spans))

	for i := range w.marks {
		if w.over() {
			return
		}

		spots = append(spots, spot{at: w.marks[i].at, to: i32(i)})
	}

	for i, s := range w.spans {
		if w.over() {
			return
		}

		spots = append(spots, spot{at: s.first, to: ^i32(2 * i)}, spot{at: s.end - 1, to: ^i32(2*i + 1)})
	}

	if !order(&w.steps, spots, func(a, b spot) int { return cmp.Compare(a.at, b.at) }) {
		return
	}

	at, line, char := 0, int32(0), int32(0)

	for _, s := range spots {
		for at < int(s.at) && at < len(w.text) {
			if w.over() {
				return
			}

			r, size := utf8.DecodeRune(w.text[at:])
			at += size

			if r == '\n' {
				line, char = line+1, 0
			} else {
				char += i32(utf16.RuneLen(r))
			}
		}

		if w.over() {
			return
		}

		switch to := ^s.to; {
		case s.to >= 0:
			w.marks[s.to].line, w.marks[s.to].char = line, char
		case to%2 == 0:
			w.spans[to/2].first = line
		default:
			w.spans[to/2].end = line
		}
	}
}

// build makes the lists. The names get their place in the alphabet as their number.
func (w *walker) build() (*facts, error) {
	ids := make([]int32, len(w.names))
	for i := range ids {
		if w.over() {
			break
		}

		ids[i] = i32(i)
	}

	if !order(&w.steps, ids, func(a, b int32) int { return strings.Compare(w.names[a], w.names[b]) }) {
		return nil, w.err
	}

	f := &facts{
		size: int64(len(w.text)), cost: w.cost + fileCost, paths: slices.Clone(w.paths),
		names: make([]string, len(ids)), global: slices.Repeat([]int32{none}, len(ids)), first: make([]int32, len(ids)),
		funcs: make([]int32, len(w.funcs)),
	}

	rank := make([]int32, len(ids))

	for i, id := range ids {
		if w.over() {
			return nil, w.err
		}

		rank[id], f.names[i], f.first[i] = i32(i), w.names[id], w.first[id]
	}

	var uses, defs, calls []int32

	for i := range w.marks {
		if w.over() {
			return nil, w.err
		}

		m := &w.marks[i]
		m.name = rank[m.name]

		switch m.kind {
		case funcDef:
			at := w.spans[w.funcs[m.in].span]
			m.ref = i32(len(f.symbols))
			f.funcs[m.in] = m.ref
			defs = append(defs, m.ref)
			f.symbols = append(f.symbols, symbol{name: m.name, first: at.first, last: at.end, line: m.line, char: m.char, depth: w.funcs[m.in].depth, fn: m.in})
		case globalDef:
			at, depth := w.spans[m.ref], int32(0)
			if m.fn != none {
				depth = w.funcs[m.fn].depth + 1
			}

			m.ref = i32(len(f.symbols))
			f.global[m.name] = m.ref
			f.symbols = append(f.symbols, symbol{name: m.name, first: at.first, last: at.end, line: m.line, char: m.char, depth: depth, fn: none})
		case localDef:
		default:
			uses = append(uses, i32(i))

			if m.kind == call && m.fn != none {
				calls = append(calls, i32(i))
			}
		}
	}

	f.marks, f.symbols = slices.Clone(w.marks), slices.Clone(f.symbols)
	f.uses, f.usesFrom = w.group(len(ids), uses, func(i int32) int32 { return f.marks[i].name })
	f.defs, f.defsFrom = w.group(len(ids), defs, func(i int32) int32 { return f.symbols[i].name })
	f.calls, f.callsFrom = w.group(len(w.funcs), calls, func(i int32) int32 { return f.marks[i].fn })

	if w.err != nil {
		return nil, w.err
	}

	return f, nil
}

// group sorts list by a key from 0 to n-1 and keeps the order inside of a key. The elements of the key k
// are out[from[k]:from[k+1]].
func (w *walker) group(n int, list []int32, key func(int32) int32) (out, from []int32) {
	from, out = make([]int32, n+1), make([]int32, len(list))

	for _, i := range list {
		if w.over() {
			return nil, nil
		}

		from[key(i)+1]++
	}

	for k := range n {
		if w.over() {
			return nil, nil
		}

		from[k+1] += from[k]
	}

	next := slices.Clone(from)

	for _, i := range list {
		if w.over() {
			return nil, nil
		}

		k := key(i)
		out[next[k]] = i
		next[k]++
	}

	return out, from
}
```

`place` ends early when the work is over; `build` then returns the error at its first check, because `over` stays true.

**Step 4.** Run `go test ./internal/backend/shell`. Expected: `ok`.

**Step 5.** Checks: `go vet ./... && golangci-lint run`, `go test -race ./internal/backend/shell`. Commit with the message `Shell index: positions, last lines and the lists of a file, not in use yet`.

### Task 5: Here-documents that arrive after their statement

Files: change `internal/backend/shell/facts.go`, `internal/backend/shell/facts_test.go`.

Consumes: `extract`, `walk`, `frame`, `scan`, `list`, `factsOf`, `closing`. Produces: `body`, `walker.drain`.

The parser reads the body of a here-document at the end of the line. In `cat <<E; g` it hands out the first statement before that: its `Redirect` has `Hdoc == nil` and a `ClosePos` that is not valid, without an error, and the parser fills the same `Redirect` later. A body has arrived when `Hdoc` is set or `ClosePos` is valid; an empty one has only the second. A here-document that a closing backquote ends never gets a body.

**Step 1.** Add to `internal/backend/shell/facts_test.go`:

```go
func TestHereDocuments(t *testing.T) {
	for src, want := range map[string][]string{
		"cat <<E\n$(a) $x\nE\ng":          {"call cat", "call a", "expansion x", "call g"},
		"cat <<E; g\n$(a) $x\nE\nh":       {"call cat", "call g", "call a", "expansion x", "call h"},
		"cat <<E & g\n$(a) $((x))\nE\n":   {"call cat", "call g", "call a", "expansion x"},
		"cat <<A <<-B; g\n$(a)\nA\n\t$(b)\n\tB\n": {"call cat", "call g", "call a", "call b"},
		"cat <<A; cat <<B; g\n$(a)\nA\n$(b)\nB\n": {"call cat", "call cat", "call g", "call a", "call b"},
		"f() { cat <<E; }; g\n$(a) $x\nE\n": {
			"function f", "call cat in f", "call g", "call a in f", "expansion x in f"},
		"cat <<E; g\nE\nh\n":              {"call cat", "call g", "call h"},
		"cat <<E; g\n$(a)":                {"call cat", "call g", "call a"},
		"cat <<'E'; g\n$(a) $x\nE\n":      {"call cat", "call g"},
		"cat <<\"E\"; g\n$(a) $x\nE\n":    {"call cat", "call g"},
		"cat <<E; g\n$(cat <<F; h\n$(a)\nF\n)\nE\n": {"call cat", "call g", "call cat", "call h", "call a"},
		// The first one never gets a body and must not keep the next one waiting for good.
		"`cat <<E`; cat <<F; g\n$(a)\nF\n": {"call cat", "call cat", "call g", "call a"},
		// h stands behind g in the file and lies inside f.
		"f() { local x; cat <<E; }; g() { :; }\n$(h() { echo $x; }; h)\nE\n": {
			"function f", "local x in f", "call cat in f", "function g", "call : in g",
			"function h in f", "call echo in h", "expansion x in h of f", "call h in f"},
	} {
		wantList(t, src, want...)
	}
}

func TestLastLinesWithHereDocuments(t *testing.T) {
	for src, want := range map[string][]string{
		"f() { cat <<E; }\na\nE\nh\n":      {"f 0-2 0:0 0"},
		"f() { cat <<E; }; g\na\nE\nh\n":   {"f 0-2 0:0 0"},
		"f() { :; } <<E\na\nE\nh\n":        {"f 0-2 0:0 0"},
		"f() { cat <<E; }\nE\nh\n":         {"f 0-1 0:0 0"},
		"f() { cat <<E; }; g\nE\nh\n":      {"f 0-1 0:0 0"},
		"f() { cat <<E; }; g\na\nb":        {"f 0-2 0:0 0"},
		"f() { cat <<E; }; g\na\nb\n":      {"f 0-2 0:0 0"},
		"f() { cat <<'E'; }; g\na\nE\nh\n": {"f 0-2 0:0 0"},
		"X=$(cat <<E); g\na\nE\nh\n":       {"X 0-2 0:0 0"},
		"f() { g() { cat <<E; }; }; h() { :; }\na\nE\ni\n": {
			"f 0-2 0:0 0", "g 0-2 0:6 1", "h 0-0 0:27 0"},
	} {
		wantOutline(t, src, want...)
	}
}
```

**Step 2.** Run `go test ./internal/backend/shell -run HereDocuments`. Expected: every row with a `;` or `&` behind the here-document fails: the calls of the body are missing, and the function ends on its first line.

**Step 3.** Change `internal/backend/shell/facts.go`. `walker` gets the field `queue []body // here-documents without a body yet` behind `known`. In `visit` the switch gets the case

```go
	case *syntax.Redirect:
		if n.Op == syntax.Hdoc || n.Op == syntax.DashHdoc {
			w.hereDocument(n, child)

			return false
		}
```

In `walk` the lines behind the loop and the walk of a statement change; the function becomes:

```go
// walk reads a file in one dialect, one statement at the top level after the other, so that only one tree
// is in memory.
func walk(ctx context.Context, text []byte, lang syntax.LangVariant) (*walker, error) {
	w := &walker{steps: steps{ctx: ctx}, text: text, ids: map[string]int32{}, known: map[string]bool{}, stack: []frame{{fn: none, span: none}}}

	for stmt, err := range syntax.NewParser(syntax.Variant(lang)).StmtsSeq(reading(ctx, text)) {
		if err != nil {
			if ended := ctx.Err(); ended != nil {
				return nil, ended
			}

			return nil, errSyntax
		}

		syntax.Walk(stmt, w.visit)
		w.drain(false)

		if w.err != nil {
			return nil, w.err
		}
	}

	w.drain(true)

	if w.err != nil {
		return nil, w.err
	}

	return w, nil
}
```

At the end of the file add:

```go
// body is a here-document and what is around it. The parser fills the redirect when it reads the lines
// behind the statement.
type body struct {
	redirect *syntax.Redirect
	fn, span int32
}

func (b body) arrived() bool { return b.redirect.Hdoc != nil || b.redirect.ClosePos.IsValid() }

// hereDocument reads << and <<-. The word behind it holds no use.
func (w *walker) hereDocument(n *syntax.Redirect, around frame) {
	w.stack = append(w.stack, around)

	if n.N != nil {
		syntax.Walk(n.N, w.visit)
	}

	syntax.Walk(n.Word, w.visit)

	w.stack = w.stack[:len(w.stack)-1]

	if b := (body{redirect: n, fn: around.fn, span: around.span}); b.arrived() {
		w.read(b)
	} else {
		w.queue = append(w.queue, b)
	}
}

// read walks a body. It belongs to the function and the declaration around the redirect, and so does the
// line of its closing word.
func (w *walker) read(b body) {
	w.reach(b.span, b.redirect.ClosePos, 1)

	if b.redirect.Hdoc == nil {
		return
	}

	w.stack = append(w.stack, frame{node: b.redirect, fn: b.fn, span: b.span})

	syntax.Walk(b.redirect.Hdoc, w.visit)

	w.stack = w.stack[:len(w.stack)-1]
}

// drain reads the bodies at the front of the queue that have arrived. At the end of the file it goes through
// the whole queue; what has no body then never gets one. A body can add to the queue.
func (w *walker) drain(end bool) {
	for len(w.queue) > 0 && !w.over() {
		b := w.queue[0]
		if !end && !b.arrived() {
			return
		}

		w.queue[0] = body{} // so that the tree can go
		w.queue = w.queue[1:]

		if b.arrived() {
			w.read(b)
		}
	}
}
```

**Step 4.** Run `go test ./internal/backend/shell`. Expected: `ok`.

**Step 5.** Checks: `go vet ./... && golangci-lint run`, `go test -race ./internal/backend/shell`. Commit with the message `Shell index: here-documents whose body arrives after the statement, not in use yet`.

### Task 6: The cache and the outline of one file

Files: change `internal/backend/shell/index.go`; create `internal/backend/shell/load.go`, `internal/backend/shell/answer.go`, `internal/backend/shell/index_test.go`.

Consumes: `walker.drain`, `extract`, `facts`, `symbol`, `Error`, `factsLimit`, `steps`, `countdownFrom`, `nofollow.Clean`, `nofollow.Root`, `nofollow.Opener`, `nofollow.Stamp`, `nofollow.Exhausted`. Produces: `NewIndex`, `Index`, `Index.Open`, `Handle`, `Exclude`, `Git`, `Handle.DocumentSymbols`, `Index.fetch`, `Index.parse`, `Handle.one`, `done`, `places`, `now`, and for tests `put`, `fakeGit`, `openHandle`, `settled`, `countParses`, `symbols`.

The rules:

1. One map from root and path to an entry with facts and stamp, one mutex, one list by last use. New facts replace the entry of their path. A use moves the entry to the front. The mutex is never held during a git call, an open, a read, a parse or an answer.
2. A file is opened, its stamp taken from `Fstat`, and the cache asked. With an equal stamp the facts are used and the file is closed. Otherwise the bytes are read and the file is closed. Only then the parse waits for its places, in this order: for a file above 262,144 bytes the one place for large files, then one of the places of the load, then a place of the process. Every wait ends with the context. With the places the cache is asked once more. No deadlock is possible: who holds the large place waits only for parses, and these end.
3. Facts go into the cache only when the change time lies more than two seconds before or behind the time of the open. Others serve the handle that read them. The modification time has no part in this.
4. A file that does not parse is stored with its stamp too. The estimate of every entry covers the path of its file, which can be longer than all its facts.
5. When the cache is above its bound, the longest unused entries go. That never fails a load: a handle keeps its own pointers.
6. One timer, armed while there are entries, drops entries unused for ten minutes, at most 1,000 per hold of the mutex.
7. An outline reads its one file and lists nothing. It takes facts that the handle has already.
8. `exclude` is asked before the file is opened and before cached facts are used. When the context is over it can say yes to every file, so its error comes first then.
9. A panic is recovered in the goroutine where it happens and logged with its stack; places and handles go back, and nothing of that file is stored.
10. Every method looks at the context once more at its end and returns its error and nothing else when it is over.

| Case                                                                       | Error                                      |
| -------------------------------------------------------------------------- | ------------------------------------------ |
| the context is over, in any phase                                          | the error of the context, no `*Error`      |
| the named file does not parse                                              | `shell syntax error in <file>`             |
| the named file is C3, a link, no regular file, too large or cannot be read | `cannot read <file> for the shell index`   |
| more than 20,000 symbols in an outline                                     | `more than 20000 symbols in <file>`        |
| the root cannot be opened                                                  | `cannot open the root for the shell index` |
| no file handle or no memory left                                           | the text of the system error               |
| facts above the bound of the handle                                        | `the shell index needs more than 64 MiB`   |
| panic                                                                      | `internal error of the shell index`        |

**Step 1.** Write `internal/backend/shell/index_test.go`:

```go
package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"MOD/internal/backend/lsp"
	"MOD/internal/nofollow"
)

// put writes a file below root and makes its directories.
func put(t *testing.T, root, name, content string) {
	t.Helper()

	file := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// fakeGit lists what a test says and counts the calls.
type fakeGit struct {
	files []string
	err   error
	calls atomic.Int64
}

func (g *fakeGit) Listing(ctx context.Context, _ string) (files, repos []string, err error) {
	g.calls.Add(1)

	if err := ctx.Err(); err != nil {
		return nil, nil, fmt.Errorf("git ls-files: %w", err)
	}

	return g.files, nil, g.err
}

// openHandle writes files into a new root and returns a handle on a new index that lists all of them.
func openHandle(t *testing.T, files map[string]string) *Handle {
	t.Helper()

	root, git := t.TempDir(), &fakeGit{}

	for name, content := range files {
		put(t, root, name, content)

		git.files = append(git.files, name)
	}

	return NewIndex().Open(git, root, nil)
}

// settled moves the clock of the index so far that the files a test wrote just now are old enough for the cache.
func settled(t *testing.T) {
	t.Helper()

	old := now
	now = func() time.Time { return time.Now().Add(time.Hour) }

	t.Cleanup(func() { now = old })
}

// countParses counts the texts that the parser reads.
func countParses(t *testing.T) *atomic.Int64 {
	t.Helper()

	old, n := reading, &atomic.Int64{}
	reading = func(ctx context.Context, text []byte) io.Reader {
		n.Add(1)

		return old(ctx, text)
	}

	t.Cleanup(func() { reading = old })

	return n
}

func openHandles(t *testing.T) int {
	t.Helper()

	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}

	return len(entries)
}

func symbols(t *testing.T, h *Handle, rel string) ([]lsp.Symbol, error) {
	t.Helper()

	return h.DocumentSymbols(context.Background(), filepath.Join(h.root, rel))
}

func names(syms []lsp.Symbol) string {
	var out []string
	for _, s := range syms {
		out = append(out, s.Name)
	}

	return strings.Join(out, " ")
}

func wantError(t *testing.T, err error, text string) {
	t.Helper()

	var own *Error
	if !errors.As(err, &own) || own.Error() != text {
		t.Errorf("err = %v, want the error %q of the index", err, text)
	}
}

func TestOutline(t *testing.T) {
	h := openHandle(t, map[string]string{"d/a.sh": "readonly V=1\nf() {\n  g() { :; }\n}\n"})

	got, err := symbols(t, h, "d/a.sh")

	want := []lsp.Symbol{
		{Name: "V", Kind: 13, SelChar: 9},
		{Name: "f", Kind: 12, Line: 1, EndLine: 3, SelLine: 1},
		{Name: "g", Kind: 12, Line: 2, EndLine: 2, SelLine: 2, SelChar: 2, Depth: 1},
	}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("symbols = %+v, %v; want %+v", got, err, want)
	}

	if git, _ := h.git.(*fakeGit); git.calls.Load() != 0 {
		t.Error("an outline asked git")
	}
}

func TestFilesThatHaveNoOutline(t *testing.T) {
	h := openHandle(t, map[string]string{
		"a.sh": "a", "broken.sh": "a\nif", "dir/x.sh": "a", "secret/x.sh": "a", "utf.sh": "a \xff", "empty.sh": "",
		"limit.sh": "f() { :; }\n" + strings.Repeat("#", nofollow.MaxSize-11), "large.sh": strings.Repeat("#", nofollow.MaxSize+1),
	})
	h.exclude = func(_ context.Context, rel string) bool { return strings.HasPrefix(rel, "secret/") }

	for link, to := range map[string]string{"link.sh": "a.sh", "way": "dir", "out.sh": "/etc/hosts", "gone.sh": "nowhere"} {
		if err := os.Symlink(to, filepath.Join(h.root, link)); err != nil {
			t.Fatal(err)
		}
	}

	if err := syscall.Mkfifo(filepath.Join(h.root, "pipe.sh"), 0o600); err != nil {
		t.Fatal(err)
	}

	for rel, text := range map[string]string{
		"broken.sh": "shell syntax error in broken.sh", "utf.sh": "shell syntax error in utf.sh",
		"link.sh": "", "way/x.sh": "", "out.sh": "", "gone.sh": "", "none.sh": "", "secret/x.sh": "", "large.sh": "", "pipe.sh": "", "../x.sh": "", "dir": "",
	} {
		if text == "" {
			text = "cannot read " + rel + " for the shell index"
		}

		finished := make(chan error, 1)

		go func() {
			_, err := symbols(t, h, rel)
			finished <- err
		}()

		select {
		case err := <-finished:
			wantError(t, err, text)
		case <-time.After(20 * time.Second):
			t.Fatalf("%s: no answer", rel)
		}
	}

	for rel, want := range map[string]string{"limit.sh": "f", "empty.sh": "", "a.sh": ""} {
		if got, err := symbols(t, h, rel); err != nil || names(got) != want {
			t.Errorf("%s: %q, %v; want %q", rel, names(got), err, want)
		}
	}

	for _, bad := range []string{filepath.Join(h.root, "none"), filepath.Join(h.root, "a.sh")} {
		_, err := symbols(t, h.x.Open(h.git, bad, nil), "a.sh")
		wantError(t, err, "cannot open the root for the shell index")
	}
}

func TestTheOutlineIsBounded(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": "a=1; b=1; c=1", "b.sh": "a"})

	lower(t, &symbolLimit, 3)

	if got, err := symbols(t, h, "a.sh"); err != nil || len(got) != 3 {
		t.Errorf("at the bound: %+v, %v", got, err)
	}

	symbolLimit = 2
	_, err := symbols(t, h, "a.sh")
	wantError(t, err, "more than 20000 symbols in a.sh")

	// Two files of one handle count together, the same one only once.
	lower(t, &factsLimit, h.cost)

	if _, err := symbols(t, h, "a.sh"); err == nil || h.cost != factsLimit {
		t.Errorf("the second outline: %v, the handle uses %d bytes, want %d", err, h.cost, factsLimit)
	}

	_, err = symbols(t, h, "b.sh")
	wantError(t, err, "the shell index needs more than 64 MiB")
}

func TestAnUnchangedFileIsReadOnce(t *testing.T) {
	settled(t)

	parses := countParses(t)
	first := openHandle(t, map[string]string{"a.sh": "f() { :; }", "broken.sh": "if"})
	x, git, root := first.x, first.git, first.root

	for range 3 {
		h := x.Open(git, root, nil)

		if got, err := symbols(t, h, "a.sh"); err != nil || names(got) != "f" {
			t.Fatalf("%+v, %v", got, err)
		}
	}

	if n := parses.Load(); n != 1 {
		t.Errorf("%d parses, want 1", n)
	}

	// A broken file is tried as Bash and as POSIX, once.
	for range 3 {
		_, err := symbols(t, x.Open(git, root, nil), "broken.sh")
		wantError(t, err, "shell syntax error in broken.sh")
	}

	if n := parses.Load(); n != 3 {
		t.Errorf("%d parses, want 3", n)
	}

	// What one handle may see says nothing about another one.
	secret := x.Open(git, root, func(_ context.Context, rel string) bool { return rel == "a.sh" })
	_, err := symbols(t, secret, "a.sh")
	wantError(t, err, "cannot read a.sh for the shell index")
}

func TestEveryChangeIsNoticed(t *testing.T) {
	path := func(h *Handle) string { return filepath.Join(h.root, "a.sh") }

	equalSize := func(t *testing.T, h *Handle) { t.Helper(); put(t, h.root, "a.sh", "g() { :; }") }

	for name, c := range map[string]struct {
		clock  time.Duration // of the index, against that of the file system
		change func(t *testing.T, h *Handle)
	}{
		"equal size": {time.Hour, equalSize},
		// The first change lies in the future of the index, and its facts are in the cache all the same.
		"the clock was set back": {-time.Hour, equalSize},
		"another file": {time.Hour, func(t *testing.T, h *Handle) {
			t.Helper()

			info, err := os.Stat(path(h))
			if err != nil {
				t.Fatal(err)
			}

			put(t, h.root, "b.sh", "g() { :; }")

			if err := errors.Join(os.Chtimes(filepath.Join(h.root, "b.sh"), info.ModTime(), info.ModTime()), os.Rename(filepath.Join(h.root, "b.sh"), path(h))); err != nil {
				t.Fatal(err)
			}
		}},
		"the old modification time": {time.Hour, func(t *testing.T, h *Handle) {
			t.Helper()

			info, err := os.Stat(path(h))
			if err != nil {
				t.Fatal(err)
			}

			put(t, h.root, "a.sh", "g() { :; }")

			if err := os.Chtimes(path(h), info.ModTime(), info.ModTime()); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			settled(t) // puts the clock back at the end

			now = func() time.Time { return time.Now().Add(c.clock) }

			h := openHandle(t, map[string]string{"a.sh": "f() { :; }"})

			if got, err := symbols(t, h, "a.sh"); err != nil || names(got) != "f" {
				t.Fatalf("%+v, %v", got, err)
			}

			if len(h.x.entries) != 1 {
				t.Fatal("the facts are not in the cache, so this shows nothing")
			}

			// A tick of the clock of the file system.
			time.Sleep(20 * time.Millisecond)
			c.change(t, h)

			if got, err := symbols(t, h, "a.sh"); err != nil || names(got) != "f" {
				t.Errorf("the same handle: %q, %v; want its first state", names(got), err)
			}

			if got, err := symbols(t, h.x.Open(h.git, h.root, nil), "a.sh"); err != nil || names(got) != "g" {
				t.Errorf("the next handle: %q, %v; want g", names(got), err)
			}
		})
	}
}

// Within two seconds of the open a second change can have the same stamp.
func TestWhatChangedJustNowIsReadAgain(t *testing.T) {
	old := now
	t.Cleanup(func() { now = old })

	for name, c := range map[string]struct {
		clock  time.Duration // of the index, against that of the file system
		parses int64
	}{
		"just now":                {0, 2},
		"a second ago":            {time.Second, 2},
		"a second in the future":  {-time.Second, 2},
		"an hour ago":             {time.Hour, 1},
		"the clock was set back":  {-time.Hour, 1},
	} {
		now = func() time.Time { return time.Now().Add(c.clock) }

		parses := countParses(t)
		h := openHandle(t, map[string]string{"a.sh": "a"})

		// A modification time in the future changes nothing.
		if err := os.Chtimes(filepath.Join(h.root, "a.sh"), time.Now(), time.Now().Add(24*time.Hour)); err != nil {
			t.Fatal(err)
		}

		for range 2 {
			if _, err := symbols(t, h.x.Open(h.git, h.root, nil), "a.sh"); err != nil {
				t.Fatal(err)
			}
		}

		if n := parses.Load(); n != c.parses {
			t.Errorf("%s: %d parses, want %d", name, n, c.parses)
		}
	}
}

// The stamp is older than what is read, so the next handle reads the file again.
func TestAFileThatIsWrittenBeforeItsReadIsReadAgain(t *testing.T) {
	settled(t)

	h := openHandle(t, map[string]string{"a.sh": "f() { :; }"})

	time.Sleep(20 * time.Millisecond)

	clock, asked := now, 0
	now = func() time.Time {
		if asked++; asked == 2 { // between Fstat and the read
			put(t, h.root, "a.sh", "g() { :; }")
		}

		return clock()
	}

	if got, err := symbols(t, h, "a.sh"); err != nil || names(got) != "g" {
		t.Fatalf("%q, %v", names(got), err)
	}

	parses := countParses(t)

	if got, err := symbols(t, h.x.Open(h.git, h.root, nil), "a.sh"); err != nil || names(got) != "g" || parses.Load() != 1 {
		t.Errorf("%q, %v after %d parses; want g after one", names(got), err, parses.Load())
	}
}

func TestTheLongestUnusedFactsGoFirst(t *testing.T) {
	settled(t)

	h := openHandle(t, map[string]string{"a.sh": "a", "b.sh": "b", "c.sh": "c"})
	read := func(rel string) {
		if _, err := symbols(t, h.x.Open(h.git, h.root, nil), rel); err != nil {
			t.Fatal(err)
		}
	}

	read("a.sh")
	lower(t, &cacheLimit, 2*h.x.cost)

	read("b.sh")
	read("a.sh")
	read("c.sh")

	parses := countParses(t)

	read("a.sh")
	read("c.sh")

	if n := parses.Load(); n != 0 || h.x.cost != cacheLimit || len(h.x.entries) != 2 || h.x.used.Len() != 2 {
		t.Errorf("%d parses for what was used last; %d bytes in %d entries", n, h.x.cost, len(h.x.entries))
	}

	read("b.sh")

	if n := parses.Load(); n != 1 {
		t.Errorf("%d parses, want one for b.sh", n)
	}
}

func TestUnusedFactsAreDropped(t *testing.T) {
	settled(t)

	old := idleTime
	idleTime = 200 * time.Millisecond

	t.Cleanup(func() { idleTime = old })

	files := map[string]string{"kept.sh": "a"}
	for i := range 2500 {
		files[fmt.Sprintf("%04d.sh", i)] = ""
	}

	h := openHandle(t, files)

	for rel := range files {
		if _, err := symbols(t, h.x.Open(h.git, h.root, nil), rel); err != nil {
			t.Fatal(err)
		}
	}

	count := func() int {
		h.x.mu.Lock()
		defer h.x.mu.Unlock()

		return len(h.x.entries)
	}

	for end := time.Now().Add(20 * time.Second); count() > 1; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d entries are still there", count())
		}

		if _, err := symbols(t, h.x.Open(h.git, h.root, nil), "kept.sh"); err != nil {
			t.Fatal(err)
		}
	}

	for end := time.Now().Add(20 * time.Second); count() > 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the last entry stays")
		}
	}

	h.x.mu.Lock()
	defer h.x.mu.Unlock()

	if h.x.cost != 0 || h.x.timer != nil {
		t.Errorf("an empty cache counts %d bytes and has the timer %v", h.x.cost, h.x.timer)
	}
}

func fill(t *testing.T, place chan struct{}) (empty func()) {
	t.Helper()

	for range cap(place) {
		place <- struct{}{}
	}

	return sync.OnceFunc(func() {
		for range cap(place) {
			<-place
		}
	})
}

func TestTheWaitForAPlaceEndsWithTheContext(t *testing.T) {
	big := strings.Repeat("a\n", largeFile/2+1)

	for name, c := range map[string]struct {
		place chan struct{}
		text  string
	}{"a place": {places, "a"}, "the large place": {large, big}} {
		h := openHandle(t, map[string]string{"a.sh": c.text})
		before := openHandles(t)
		empty := fill(t, c.place)

		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)

		if _, err := h.DocumentSymbols(ctx, filepath.Join(h.root, "a.sh")); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s: %v, want the deadline", name, err)
		}

		cancel()
		empty()

		if len(places)+len(large) != 0 || openHandles(t) != before {
			t.Errorf("%s: %d places are taken, %d handles are open, before %d", name, len(places)+len(large), openHandles(t), before)
		}

		if _, err := symbols(t, h, "a.sh"); err != nil {
			t.Errorf("%s: the next call: %v", name, err)
		}
	}
}

// Both find the file changed while no place is free; the second one takes what the first one parsed.
func TestAFileIsParsedOnceForTwoThatWait(t *testing.T) {
	settled(t)

	parses := countParses(t)
	h := openHandle(t, map[string]string{"a.sh": "f() { :; }"})
	empty := fill(t, places)

	t.Cleanup(empty)

	// The second place stays taken, so that they go one after the other.
	var wg sync.WaitGroup

	for range 2 {
		wg.Go(func() {
			if got, err := symbols(t, h.x.Open(h.git, h.root, nil), "a.sh"); err != nil || names(got) != "f" {
				t.Errorf("%q, %v", names(got), err)
			}
		})
	}

	time.Sleep(100 * time.Millisecond)

	<-places

	wg.Wait()

	places <- struct{}{}

	if n := parses.Load(); n != 1 {
		t.Errorf("%d parses, want 1", n)
	}
}

func TestAContextThatIsOverGivesItsErrorOnly(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": strings.Repeat("a=1; b\n", 700), "broken.sh": "if"})

	// Exclude says yes to everything once the context is over.
	h.exclude = func(ctx context.Context, _ string) bool { return ctx.Err() != nil }

	for looks := 0; ; looks++ {
		fresh := h.x.Open(h.git, h.root, h.exclude)

		got, err := fresh.DocumentSymbols(countdownFrom(looks), filepath.Join(h.root, "a.sh"))
		if err == nil {
			if len(got) != 1 || looks < 10 {
				t.Errorf("%d symbols after %d looks", len(got), looks)
			}

			break
		}

		var own *Error
		if got != nil || !errors.Is(err, context.Canceled) || errors.As(err, &own) {
			t.Fatalf("after %d looks: %d symbols, %v; want the error of the context only", looks, len(got), err)
		}
	}

	over, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := h.DocumentSymbols(over, filepath.Join(h.root, "broken.sh")); !errors.Is(err, context.Canceled) {
		t.Errorf("a broken file: %v, want the error of the context", err)
	}
}

func TestNoHandleLeftIsNamed(t *testing.T) {
	h := openHandle(t, map[string]string{"d/a.sh": "a"})
	before := openHandles(t)

	open := nofollow.Openat
	t.Cleanup(func() { nofollow.Openat = open })

	for failing := range 2 {
		n := 0
		nofollow.Openat = func(at int, name string, flags int, mode uint32) (int, error) {
			if n++; n == failing+1 {
				return -1, syscall.EMFILE
			}

			return open(at, name, flags, mode)
		}

		_, err := symbols(t, h, "d/a.sh")
		wantError(t, err, syscall.EMFILE.Error())

		if after := openHandles(t); after != before {
			t.Errorf("%d open handles, before %d", after, before)
		}
	}
}

// logged returns what the log holds at the end of the test function f.
func logged(t *testing.T, f func()) string {
	t.Helper()

	var out bytes.Buffer

	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)

	f()

	return out.String()
}

type badReader struct{}

func (badReader) Read([]byte) (int, error) { panic("the source text") }

func TestAPanicFailsTheOutlineAndNothingElse(t *testing.T) {
	settled(t)

	h := openHandle(t, map[string]string{"a.sh": "f() { :; }"})
	before := openHandles(t)

	old := reading
	t.Cleanup(func() { reading = old })

	for name, bad := range map[string]func() *Handle{
		"exclude": func() *Handle { return h.x.Open(h.git, h.root, func(context.Context, string) bool { panic("the source text") }) },
		"reader": func() *Handle {
			reading = func(context.Context, []byte) io.Reader { return badReader{} }

			return h.x.Open(h.git, h.root, nil)
		},
	} {
		text := logged(t, func() {
			_, err := symbols(t, bad(), "a.sh")
			wantError(t, err, "internal error of the shell index")
		})

		reading = old

		if !strings.Contains(text, "goroutine ") || strings.Contains(text, "the source text") {
			t.Errorf("%s: the log is %q; want the stack and not the value", name, text)
		}

		if len(places) != 0 || openHandles(t) != before || len(h.x.entries) != 0 {
			t.Errorf("%s: %d places taken, %d handles open, before %d; %d entries stored", name, len(places), openHandles(t), before, len(h.x.entries))
		}
	}

	if got, err := symbols(t, h, "a.sh"); err != nil || names(got) != "f" {
		t.Errorf("the next outline: %q, %v", names(got), err)
	}
}

// A path has up to 4,096 bytes, four times what the estimate has for an empty file.
func TestThePathOfAFileCounts(t *testing.T) {
	settled(t)

	long := strings.Repeat(strings.Repeat("d", 200)+"/", 10) + "a.sh"
	h := openHandle(t, map[string]string{"a.sh": "", long: "", "broken.sh": "if"})

	for rel, want := range map[string]int{"a.sh": fileCost + 4, long: fileCost + len(long), "broken.sh": fileCost + 9} {
		before := h.x.cost
		_, _ = symbols(t, h, rel)

		if got := h.x.cost - before; got != want {
			t.Errorf("%.20s counts %d bytes, want %d", rel, got, want)
		}
	}
}
```

The case "a.sh" of `TestTheOutlineIsBounded` asks for a.sh again with `symbolLimit` 2, so it still fails with the symbols; what counts there is that the facts are not counted twice.

**Step 2.** Run `go test ./internal/backend/shell`. Expected: it does not compile, `undefined: NewIndex`.

**Step 3.** `internal/backend/shell/index.go` becomes:

```go
// Package shell is the index of shell files: it reads them in the process with a parser and answers what a
// language server would, callers and callees included. It returns places in files, never source text.
package shell

import (
	lru "container/list"
	"context"
	"fmt"
	"log"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sync"
	"time"

	"MOD/internal/nofollow"
)

// The bounds of memory. Only tests change them.
var (
	// factsLimit bounds the facts that one handle uses, by their estimate; one file is checked while it is read.
	factsLimit = 64 << 20
	// cacheLimit bounds the facts in the cache over all roots, by the same estimate.
	cacheLimit = 128 << 20
	// idleTime is how long facts that nobody uses stay in the cache.
	idleTime = 10 * time.Minute
)

const (
	// sweepSize is how many entries are dropped in one hold of the mutex.
	sweepSize = 1000
	// tick is the time around a change in which a second one can get the same stamp.
	tick = 2 * time.Second
)

// now is the clock that a change time is compared with. Only tests change it.
var now = time.Now

// errFacts is the error above factsLimit.
var errFacts = &Error{"the shell index needs more than 64 MiB"}

// Error says why the index has no answer. Its text holds no source text.
type Error struct{ text string }

func (e *Error) Error() string { return e.text }

// panicked logs a recovered panic with its stack and returns the error of the request. The value of a panic
// can quote the source; that of the runtime cannot.
func panicked(v any) error {
	what := fmt.Sprintf("%T", v)
	if err, ok := v.(runtime.Error); ok {
		what = err.Error()
	}

	log.Printf("shell index: panic: %s\n%s", what, debug.Stack())

	return &Error{"internal error of the shell index"}
}

// done ends a method in a defer: a panic becomes an error, the context is looked at once more, and an error
// leaves no part of an answer.
func done[T any](ctx context.Context, out *[]T, err *error) {
	if v := recover(); v != nil {
		*err = panicked(v)
	}

	if ended := ctx.Err(); ended != nil {
		*err = ended
	}

	if *err != nil {
		*out = nil
	}
}

// Git lists the files of a working tree; projcfg.ExecGit implements it.
type Git interface {
	Listing(ctx context.Context, dir string) (files, repos []string, err error)
}

// Exclude names the files that are never opened. When ctx is over it may say yes to every file; the
// index then answers with the error of ctx.
type Exclude func(ctx context.Context, rel string) bool

// key names a file over all roots.
type key struct{ root, rel string }

// entry holds the facts of a file in the state of the stamp.
type entry struct {
	key

	facts *facts
	stamp nofollow.Stamp
	last  time.Time // its last use
}

// Index keeps the facts of the shell files of all roots. It is safe for concurrent use.
type Index struct {
	mu      sync.Mutex // only for the fields below, never held during an open, a read, a parse or an answer
	entries map[key]*lru.Element
	used    *lru.List // of *entry, the last used one first
	cost    int
	timer   *time.Timer // armed while there are entries
}

// NewIndex returns an empty index.
func NewIndex() *Index { return &Index{entries: map[key]*lru.Element{}, used: lru.New()} }

// Open returns the server of one lens. It opens nothing yet and needs no release.
func (x *Index) Open(git Git, root string, exclude Exclude) *Handle {
	return &Handle{x: x, git: git, root: root, exclude: exclude, own: map[string]*facts{}}
}

// cached returns the facts of a file in this state, nil when there are none.
func (x *Index) cached(k key, stamp nofollow.Stamp) *facts {
	x.mu.Lock()
	defer x.mu.Unlock()

	at, ok := x.entries[k]
	if !ok {
		return nil
	}

	e, _ := at.Value.(*entry)
	if e.stamp != stamp {
		return nil
	}

	e.last = time.Now()
	x.used.MoveToFront(at)

	return e.facts
}

// store replaces the facts of a file. The longest unused ones go when there is no room.
func (x *Index) store(k key, stamp nofollow.Stamp, f *facts) {
	x.mu.Lock()
	defer x.mu.Unlock()

	if at, ok := x.entries[k]; ok {
		x.remove(at)
	}

	x.entries[k] = x.used.PushFront(&entry{key: k, facts: f, stamp: stamp, last: time.Now()})
	x.cost += f.cost

	for x.cost > cacheLimit {
		x.remove(x.used.Back())
	}

	if x.timer == nil && x.used.Len() > 0 {
		x.timer = time.AfterFunc(idleTime, x.sweep)
	}
}

// remove drops an entry. x.mu is held.
func (x *Index) remove(at *lru.Element) {
	e, _ := x.used.Remove(at).(*entry)
	delete(x.entries, e.key)
	x.cost -= e.facts.cost
}

// sweep drops what nobody used for idleTime. Between two portions others get the mutex.
func (x *Index) sweep() {
	for x.dropUnused() {
	}
}

// dropUnused drops one portion and reports whether there can be more. At the end it arms the timer for the
// next entry.
func (x *Index) dropUnused() bool {
	x.mu.Lock()
	defer x.mu.Unlock()

	for range sweepSize {
		oldest := x.used.Back()
		if oldest == nil {
			x.timer = nil

			return false
		}

		e, _ := oldest.Value.(*entry)
		if left := idleTime - time.Since(e.last); left > 0 {
			x.timer = time.AfterFunc(left, x.sweep)

			return false
		}

		x.remove(oldest)
	}

	return true
}

// Handle implements lens.Server. Its methods can run at the same time.
type Handle struct {
	x       *Index
	git     Git
	root    string
	exclude Exclude

	mu   sync.Mutex        // only for the fields below
	own  map[string]*facts // of the files that were read one by one
	cost int               // of all facts this handle uses
}

// excluded asks exclude for a file. It comes before every open and every use of cached facts.
func (h *Handle) excluded(ctx context.Context, rel string) bool {
	return h.exclude != nil && h.exclude(ctx, rel)
}

// held returns the facts that the handle has of a file, nil for none.
func (h *Handle) held(rel string) *facts {
	h.mu.Lock()
	defer h.mu.Unlock()

	return h.own[rel]
}

// keep adds the facts of one file to those the handle uses. Another request can have been faster: then its
// facts count, so that the handle has one state of a file.
func (h *Handle) keep(rel string, f *facts) (*facts, error) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if first := h.own[rel]; first != nil {
		return first, nil
	}

	if h.cost+f.cost > factsLimit {
		return nil, errFacts
	}

	h.own[rel] = f
	h.cost += f.cost

	return f, nil
}

// relative returns a path of a request relative to the root, for the errors too.
func (h *Handle) relative(name string) (rel string, ok bool) {
	rel, err := filepath.Rel(h.root, name)
	if err != nil {
		return filepath.Base(name), false
	}

	clean, ok := nofollow.Clean(rel)
	if !ok {
		return rel, false
	}

	return clean, true
}
```

**Step 4.** Write `internal/backend/shell/load.go`:

```go
package shell

import (
	"context"
	"errors"
	"os"
	"runtime"
	"syscall"
	"time"

	"MOD/internal/nofollow"
)

// largeFile is the size above which only one file at a time is parsed in the whole process.
const largeFile = 256 << 10

// places bounds the parses over the whole process, large those of large files. Nobody waits for a file
// while it holds one.
var (
	places = make(chan struct{}, min(max(runtime.GOMAXPROCS(0), 2), 4))
	large  = make(chan struct{}, 1)
)

// fatal returns an error of the index when the system has no handle or no memory left. Any other error of an
// open or a read says something about that file only: nil.
func fatal(err error) error {
	if errno, ok := errors.AsType[syscall.Errno](err); ok && nofollow.Exhausted(errno) {
		return &Error{errno.Error()}
	}

	return nil
}

// openRoot opens the root of a handle.
func openRoot(name string) (*os.File, error) {
	root, err := nofollow.Root(name)
	if err == nil {
		return root, nil
	}

	if err := fatal(err); err != nil {
		return nil, err
	}

	return nil, &Error{"cannot open the root for the shell index"}
}

// fetched is a file before its parse: its facts from the cache, or its text.
type fetched struct {
	stamp nofollow.Stamp
	keep  bool // the change is old enough for the cache
	facts *facts
	text  []byte
}

// fetch opens a file and reads it, unless the cache holds its facts. It takes no place: a file system that
// hangs then holds up nobody else.
func (x *Index) fetch(o *nofollow.Opener, k key) (got fetched, err error) {
	before := now()

	file, err := o.Open(k.rel)
	if err != nil {
		return fetched{}, err
	}
	defer file.Close()

	got.stamp = file.Stamp()
	changed := time.Unix(got.stamp.Changed.Unix())
	got.keep = changed.After(now().Add(tick)) || changed.Before(before.Add(-tick))

	if got.facts = x.cached(k, got.stamp); got.facts != nil {
		return got, nil
	}

	got.text, err = file.Read(nil)

	return got, err
}

// parse returns the facts of a file. share holds the places of the load, nil for a single file.
func (x *Index) parse(ctx context.Context, k key, got fetched, share chan struct{}) (*facts, error) {
	if got.facts != nil {
		return got.facts, nil
	}

	wanted := []chan struct{}{share, places}
	if len(got.text) > largeFile {
		wanted = []chan struct{}{large, share, places}
	}

	var held []chan struct{}

	defer func() {
		for _, place := range held {
			<-place
		}
	}()

	for _, place := range wanted {
		if place == nil {
			continue
		}

		select {
		case place <- struct{}{}:
			held = append(held, place)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	// Another lens can have parsed the same file meanwhile.
	if f := x.cached(k, got.stamp); f != nil {
		return f, nil
	}

	f, err := extract(ctx, got.text)
	if err != nil {
		return nil, err
	}

	f.cost += len(k.rel) // nobody else has the facts yet

	if got.keep {
		x.store(k, got.stamp, f)
	}

	return f, nil
}

// one returns the facts of a file that a request names.
func (h *Handle) one(ctx context.Context, rel string) (*facts, error) {
	unread := &Error{"cannot read " + rel + " for the shell index"}

	if h.excluded(ctx, rel) {
		return nil, unread
	}

	f := h.held(rel)

	if f == nil {
		root, err := openRoot(h.root)
		if err != nil {
			return nil, err
		}
		defer root.Close()

		o := nofollow.NewOpener(root)
		defer o.Close()

		k := key{h.root, rel}

		got, err := h.x.fetch(o, k)
		if err != nil {
			if err := fatal(err); err != nil {
				return nil, err
			}

			return nil, unread
		}

		if f, err = h.x.parse(ctx, k, got, nil); err != nil {
			return nil, err
		}

		if f, err = h.keep(rel, f); err != nil {
			return nil, err
		}
	}

	if f.broken {
		return nil, &Error{"shell syntax error in " + rel}
	}

	return f, nil
}
```

`done` replaces every error by that of the context when it is over, so `one` need not tell an `exclude` that says yes for that reason.

**Step 5.** Write `internal/backend/shell/answer.go`:

```go
package shell

import (
	"context"

	"MOD/internal/backend/lsp"
)

// symbolLimit bounds the symbols of one outline. Only tests change it.
var symbolLimit = 20_000

// Symbol kinds of the language server protocol.
const (
	kindFunction = 12
	kindVariable = 13
)

// DocumentSymbols returns the outline of a file: its functions and global declarations, parents before
// children.
func (h *Handle) DocumentSymbols(ctx context.Context, path string) (out []lsp.Symbol, err error) {
	defer done(ctx, &out, &err)

	rel, ok := h.relative(path)
	if !ok {
		return nil, &Error{"cannot read " + rel + " for the shell index"}
	}

	f, err := h.one(ctx, rel)
	if err != nil {
		return nil, err
	}

	if len(f.symbols) > symbolLimit {
		return nil, &Error{"more than 20000 symbols in " + rel}
	}

	out = make([]lsp.Symbol, 0, len(f.symbols))
	work := steps{ctx: ctx}

	for _, s := range f.symbols {
		if work.over() {
			return nil, work.err
		}

		k := kindFunction
		if s.fn == none {
			k = kindVariable
		}

		out = append(out, lsp.Symbol{
			Name: f.names[s.name], Kind: k, Line: int(s.first), EndLine: int(s.last),
			SelLine: int(s.line), SelChar: int(s.char), Depth: int(s.depth),
		})
	}

	return out, nil
}
```

**Step 6.** Run `go test -race ./internal/backend/shell`. Expected: `ok`. Run it once more with `-count=3`.

**Step 7.** Checks: `go vet ./... && golangci-lint run`; `go list -f '{{.Imports}}' ./internal/backend/shell` prints neither `os/exec` nor `internal/projcfg` nor `internal/backend/search`. Commit with the message `Shell index: outlines from a cache of facts over all roots, not in use yet`.

### Task 7: Loading the files of a root

Files: change `internal/backend/shell/index.go`, `internal/backend/shell/load.go`; create `internal/backend/shell/load_test.go`.

Consumes: `NewIndex`, `Index.Open`, `Handle`, `Index.fetch`, `Index.parse`, `Handle.one`, `places`, `now`, `order`, `steps`, `put`, `fakeGit`, `openHandle`, `settled`, `countParses`. Produces: `state`, `file`, `newState`, `Handle.files`, `loader`, and for tests `wantFiles`.

The rules:

1. The names come from one call of `Git.Listing` for the root; `repos` are not used and no directory is walked. A name stays when `lsp.LanguageOf` says `lsp.Shell` and `nofollow.Clean` accepts it. Duplicates go. Then `exclude` is asked: a file for which it says yes does not exist for this handle.
2. Four workers take the files in order. A link, no regular file, one above 2 MiB, a missing, unreadable or broken one is left out without a hint and without a log line.
3. One load uses at most half of the places of the process.
4. The facts of a file are in the cache as soon as they are complete, also when the load fails later. The next load then goes on where this one ended.
5. A handle keeps one state of the root until it ends. Requests at the same time wait for one load, each with its own context. A failed load is not kept. A request that waited for a load that failed for another reason than a context gets that error; when the context of the loading request was over, the waiting one loads itself.
6. Bounds: `more than 20000 shell files`; the bytes of the files that could be opened, `the shell files hold more than 64 MiB`; `the shell index needs more than 64 MiB`. An error of `Listing` becomes an `Error` with its text, but when the context is over its error is returned. The first error ends all workers.
7. The state knows which files define a function or a global variable of a name: two lists, sorted by name and file. They are part of the estimate.

**Step 1.** Write `internal/backend/shell/load_test.go`:

```go
package shell

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"MOD/internal/nofollow"
)

func paths(s *state) []string {
	out := []string{}
	for _, f := range s.files {
		out = append(out, f.rel)
	}

	return out
}

func wantFiles(t *testing.T, h *Handle, want ...string) {
	t.Helper()

	s, err := h.files(context.Background())
	if err != nil || !slices.Equal(paths(s), want) {
		t.Fatalf("files = %v, %v; want %q", s, err, want)
	}
}

func TestWhichFilesAreInTheIndex(t *testing.T) {
	h := openHandle(t, map[string]string{
		"b.sh": "b", "a.BASH": "a", ".hid/.x.sh": "x", "d/c.sh": "c", "e.bats": "e", "f": "f", "g.sh.txt": "g",
		"broken.sh": "if", "last.sh": "a\nb(", "utf.sh": "\xff", "empty.sh": "", "secret/k.sh": "k",
		"large.sh": strings.Repeat("#", nofollow.MaxSize+1), "limit.sh": strings.Repeat("#", nofollow.MaxSize),
	})
	git, _ := h.git.(*fakeGit)

	// Duplicates of an unmerged file, and names that are not below the root.
	git.files = append(git.files, "b.sh", "./b.sh", "../out.sh", ".git/hooks/x.sh", "/abs.sh", "none.sh", "link.sh", "way/c.sh", "pipe.sh", "bad\xff.sh")

	for link, to := range map[string]string{"link.sh": "b.sh", "way": "d"} {
		if err := os.Symlink(to, filepath.Join(h.root, link)); err != nil {
			t.Fatal(err)
		}
	}

	if err := syscall.Mkfifo(filepath.Join(h.root, "pipe.sh"), 0o600); err != nil {
		t.Fatal(err)
	}

	var asked sync.Map

	h.exclude = func(_ context.Context, rel string) bool {
		if _, twice := asked.LoadOrStore(rel, true); twice {
			t.Errorf("exclude was asked twice for %s", rel)
		}

		return strings.HasPrefix(rel, "secret/")
	}

	text := logged(t, func() { wantFiles(t, h, ".hid/.x.sh", "a.BASH", "b.sh", "d/c.sh", "empty.sh", "limit.sh") })
	if text != "" {
		t.Errorf("the log is %q", text)
	}

	wantFiles(t, h, ".hid/.x.sh", "a.BASH", "b.sh", "d/c.sh", "empty.sh", "limit.sh")

	if n := git.calls.Load(); n != 1 {
		t.Errorf("%d git calls, want 1", n)
	}
}

func TestWhoDefinesAName(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": "f() { :; }; f() { :; }; X=1", "b.sh": "g() { :; }; f", "c.sh": "f() { X=2; }; export X"})

	s, err := h.files(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	wantFuncs, wantVars := []def{{"f", 0}, {"f", 2}, {"g", 1}}, []def{{"X", 0}, {"X", 2}}
	if !slices.Equal(s.funcs, wantFuncs) || !slices.Equal(s.vars, wantVars) {
		t.Errorf("functions %v, variables %v; want %v and %v", s.funcs, s.vars, wantFuncs, wantVars)
	}
}

func TestErrorsOfALoad(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": "a"})
	git, _ := h.git.(*fakeGit)

	git.err = errors.New("git ls-files: exit status 128: fatal: broken")
	_, err := h.files(context.Background())
	wantError(t, err, "git ls-files: exit status 128: fatal: broken")

	git.err = nil
	root := h.root

	for _, bad := range []string{filepath.Join(root, "none"), filepath.Join(root, "a.sh")} {
		h.root = bad
		_, err = h.files(context.Background())
		wantError(t, err, "cannot open the root for the shell index")
	}

	h.root = root
	wantFiles(t, h, "a.sh")
}

func TestTheBoundsOfARoot(t *testing.T) {
	settled(t)

	files := map[string]string{"a.sh": "aaaa", "b.sh": "bbbb", "c.sh": "cccc", "broken.sh": "if"}
	first := openHandle(t, files)

	if _, err := first.files(context.Background()); err != nil {
		t.Fatal(err)
	}

	size, cost := 4*3+2, first.cost
	if s := first.state; cost != s.cost || s.cost != s.files[0].facts.cost+s.files[1].facts.cost+s.files[2].facts.cost {
		t.Errorf("the handle uses %d bytes, the state %d", cost, s.cost)
	}

	for name, c := range map[string]struct {
		limit *int
		at    int
		text  string
	}{
		"files": {&fileLimit, 4, "more than 20000 shell files"},
		"bytes": {&byteLimit, size, "the shell files hold more than 64 MiB"},
		"facts": {&factsLimit, cost, "the shell index needs more than 64 MiB"},
	} {
		// With the facts in the cache and without.
		for how, x := range map[string]*Index{"cached": first.x, "read": NewIndex()} {
			t.Run(name+" "+how, func(t *testing.T) {
				h := x.Open(first.git, first.root, nil)

				lower(t, c.limit, c.at)
				wantFiles(t, h, "a.sh", "b.sh", "c.sh")

				h = x.Open(first.git, first.root, nil)
				*c.limit--

				_, err := h.files(context.Background())
				wantError(t, err, c.text)

				// The outline of one file still works.
				if _, err := symbols(t, h, "a.sh"); err != nil {
					t.Errorf("an outline: %v", err)
				}
			})
		}
	}
}

// Facts of files that are not listed any more count for no handle, and a full cache fails no load.
func TestALoadCountsOnlyItsFiles(t *testing.T) {
	settled(t)

	h := openHandle(t, map[string]string{"a.sh": "a", "b.sh": "b", "c.sh": "c"})
	if _, err := h.files(context.Background()); err != nil {
		t.Fatal(err)
	}

	git, _ := h.git.(*fakeGit)
	slices.Sort(git.files)
	git.files = git.files[:2]

	lower(t, &factsLimit, h.cost*2/3)
	wantFiles(t, h.x.Open(git, h.root, nil), "a.sh", "b.sh")

	lower(t, &cacheLimit, 1)
	put(t, h.root, "a.sh", "x")

	wantFiles(t, h.x.Open(git, h.root, nil), "a.sh", "b.sh")

	if h.x.cost != 0 || len(h.x.entries) != 0 {
		t.Errorf("%d bytes in %d entries above the bound", h.x.cost, len(h.x.entries))
	}
}

func TestALoadThatWasCutOffIsContinued(t *testing.T) {
	settled(t)

	files := map[string]string{}
	for i := range 40 {
		files[fmt.Sprintf("%02d.sh", i)] = "a"
	}

	h := openHandle(t, files)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	old, parses := reading, atomic.Int64{}
	t.Cleanup(func() { reading = old })

	reading = func(ctx context.Context, text []byte) io.Reader {
		if parses.Add(1) == 20 {
			cancel()
		}

		return old(ctx, text)
	}

	if s, err := h.files(ctx); s != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("%v, %v; want the error of the context", s, err)
	}

	stored := int64(len(h.x.entries))
	parses.Store(0)

	s, err := h.files(context.Background())
	if err != nil || len(s.files) != 40 || stored < 15 || parses.Load() != 40-stored {
		t.Errorf("%v, %v: %d files were stored, then %d parsed", s, err, stored, parses.Load())
	}
}

func TestRequestsShareOneLoad(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": "a"})
	git, _ := h.git.(*fakeGit)
	empty := fill(t, places)

	t.Cleanup(empty)

	var wg sync.WaitGroup

	for range 8 {
		wg.Go(func() {
			if s, err := h.files(context.Background()); err != nil || len(s.files) != 1 {
				t.Errorf("%v, %v", s, err)
			}
		})
	}

	// One with a shorter time ends alone.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	if _, err := h.files(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want the deadline", err)
	}

	empty()
	wg.Wait()

	// Two when the one with the shorter time came first and another one had to load again.
	if n := git.calls.Load(); n > 2 {
		t.Errorf("%d loads for one handle", n)
	}
}

// The parses of one root stand still. A lens on another root and an outline still get a place.
func TestALoadLeavesPlacesForOthers(t *testing.T) {
	files := map[string]string{}
	for i := range 8 {
		files[fmt.Sprintf("%d.sh", i)] = "stop"
	}

	slow, quick := openHandle(t, files), openHandle(t, map[string]string{"a.sh": "a"})

	old, stop, waiting := reading, make(chan struct{}), atomic.Int64{}
	t.Cleanup(func() { reading = old })

	reading = func(ctx context.Context, text []byte) io.Reader {
		if string(text) == "stop" {
			waiting.Add(1)
			<-stop
		}

		return old(ctx, text)
	}

	finished := make(chan error, 1)

	go func() {
		_, err := slow.files(context.Background())
		finished <- err
	}()

	for int(waiting.Load()) < cap(places)/2 {
		time.Sleep(time.Millisecond)
	}

	time.Sleep(20 * time.Millisecond)

	if n := int(waiting.Load()); n != cap(places)/2 || len(places) != n {
		t.Errorf("one load parses %d files at once and holds %d of %d places", n, len(places), cap(places))
	}

	wantFiles(t, quick, "a.sh")
	put(t, slow.root, "new.sh", "f() { :; }")

	if got, err := symbols(t, slow, "new.sh"); err != nil || names(got) != "f" {
		t.Errorf("an outline in the slow root: %q, %v", names(got), err)
	}

	close(stop)

	if err := <-finished; err != nil {
		t.Error(err)
	}
}

// A file system that hangs holds up its own load only.
func TestAnOpenThatHangsTakesNoPlace(t *testing.T) {
	slow := openHandle(t, map[string]string{"stop.sh": "a", "stop/b.sh": "b"})
	quick := openHandle(t, map[string]string{"a.sh": "a"})

	open, stop, waiting := nofollow.Openat, make(chan struct{}), atomic.Int64{}
	t.Cleanup(func() { nofollow.Openat = open })

	nofollow.Openat = func(at int, name string, flags int, mode uint32) (int, error) {
		if strings.HasPrefix(name, "stop") {
			waiting.Add(1)
			<-stop
		}

		return open(at, name, flags, mode)
	}

	finished := make(chan error, 1)

	go func() {
		_, err := slow.files(context.Background())
		finished <- err
	}()

	for waiting.Load() < 2 {
		time.Sleep(time.Millisecond)
	}

	if len(places) != 0 {
		t.Errorf("%d places are taken", len(places))
	}

	wantFiles(t, quick, "a.sh")
	close(stop)

	if err := <-finished; err != nil {
		t.Error(err)
	}
}

func TestAnErrorEndsTheLoad(t *testing.T) {
	files := map[string]string{}
	for i := range 200 {
		files[fmt.Sprintf("d%d/a.sh", i)] = "a"
	}

	h := openHandle(t, files)
	before := openHandles(t)

	open, opens := nofollow.Openat, atomic.Int64{}
	t.Cleanup(func() { nofollow.Openat = open })

	nofollow.Openat = func(at int, name string, flags int, mode uint32) (int, error) {
		if opens.Add(1) == 10 {
			return -1, syscall.ENFILE
		}

		return open(at, name, flags, mode)
	}

	_, err := h.files(context.Background())
	wantError(t, err, syscall.ENFILE.Error())

	if n := opens.Load(); n > 50 || openHandles(t) != before || len(places) != 0 {
		t.Errorf("%d opens, %d handles, before %d, %d places taken", n, openHandles(t), before, len(places))
	}
}

func TestAPanicInAWorkerFailsTheLoadAndNothingElse(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": "a", "b.sh": "b", "c.sh": "c"})
	before := openHandles(t)

	old := reading
	t.Cleanup(func() { reading = old })

	reading = func(ctx context.Context, text []byte) io.Reader {
		if string(text) == "b" {
			return badReader{}
		}

		return old(ctx, text)
	}

	text := logged(t, func() {
		_, err := h.files(context.Background())
		wantError(t, err, "internal error of the shell index")
	})
	if !strings.Contains(text, "goroutine ") || strings.Contains(text, "the source text") {
		t.Errorf("the log is %q", text)
	}

	h.exclude = func(context.Context, string) bool { panic("boom") }

	logged(t, func() {
		_, err := h.files(context.Background())
		wantError(t, err, "internal error of the shell index")
	})

	h.exclude, reading = nil, old

	if len(places) != 0 || openHandles(t) != before {
		t.Errorf("%d places taken, %d handles open, before %d", len(places), openHandles(t), before)
	}

	wantFiles(t, h, "a.sh", "b.sh", "c.sh")
}

func TestTheFilterOfNamesEndsWithTheContext(t *testing.T) {
	h := openHandle(t, nil)
	listed := make([]string, 0, 6000)

	for i := range 6000 {
		listed = append(listed, fmt.Sprintf("%06d.sh", i*7919%6000))
	}

	for looks := 0; ; looks++ {
		got, err := h.names(countdownFrom(looks), listed)
		if err == nil {
			if len(got) != 6000 || !slices.IsSorted(got) || looks < 40 {
				t.Errorf("%d names after %d looks", len(got), looks)
			}

			break
		}

		if got != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("after %d looks: %d names, %v", looks, len(got), err)
		}
	}
}
```

**Step 2.** Run `go test ./internal/backend/shell`. Expected: it does not compile, `undefined: state`.

**Step 3.** Change `internal/backend/shell/index.go`: the bounds get

```go
// fileLimit and byteLimit bound the shell files of one root and their bytes together.
fileLimit, byteLimit = 20_000, 64 << 20
```

and `Handle` with `held` and `keep` become:

```go
// Handle implements lens.Server. Its methods can run at the same time.
type Handle struct {
	x       *Index
	git     Git
	root    string
	exclude Exclude

	mu      sync.Mutex        // only for the fields below
	state   *state            // the files of the root, once they are loaded
	loading *loading          // the load that runs, nil for none
	own     map[string]*facts // of the files that were read one by one and are not in state
	cost    int               // of all facts this handle uses
}

// held returns the facts that the handle has of a file, nil for none.
func (h *Handle) held(rel string) *facts {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.state != nil {
		if i, ok := h.state.index[rel]; ok {
			return h.state.files[i].facts
		}
	}

	return h.own[rel]
}

// keep adds the facts of one file to those the handle uses. Another request can have been faster: then its
// facts count, so that the handle has one state of a file.
func (h *Handle) keep(rel string, f *facts) (*facts, error) {
	if first := h.held(rel); first != nil {
		return first, nil
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	if first := h.own[rel]; first != nil {
		return first, nil
	}

	if h.cost+f.cost > factsLimit {
		return nil, errFacts
	}

	h.own[rel] = f
	h.cost += f.cost

	return f, nil
}

// settle makes s the state of the root for the rest of the handle.
func (h *Handle) settle(s *state) error {
	h.mu.Lock()
	defer h.mu.Unlock()

	cost := s.cost

	for rel, f := range h.own {
		if _, ok := s.index[rel]; !ok {
			cost += f.cost
		}
	}

	if cost > factsLimit {
		return errFacts
	}

	for rel := range h.own {
		if _, ok := s.index[rel]; ok {
			delete(h.own, rel)
		}
	}

	h.state, h.cost = s, cost

	return nil
}
```

**Step 4.** Add to `internal/backend/shell/load.go` (the imports `cmp`, `slices`, `strings`, `sync` and `MOD/internal/backend/lsp` come):

```go
// workers is how many files one load opens and reads at once.
const workers = 4

// file is a file of the index and its path relative to the root.
type file struct {
	rel   string
	facts *facts
}

// def says that a file defines a name.
type def struct {
	name string
	file int32
}

// state holds the files that one handle works with, by path. It does not change.
type state struct {
	root  string
	files []file
	index map[string]int32
	cost  int

	// Which files define a function or a global variable of a name, sorted by name and file.
	funcs, vars []def
}

// newState makes the lists of the files, which are sorted by path.
func newState(ctx context.Context, root string, files []file) (*state, error) {
	s, work := &state{root: root, files: files, index: make(map[string]int32, len(files))}, steps{ctx: ctx}

	for i, f := range files {
		if work.over() {
			return nil, work.err
		}

		s.index[f.rel] = i32(i)
		s.cost += f.facts.cost

		for id, name := range f.facts.names {
			if work.over() {
				return nil, work.err
			}

			if len(f.facts.defsOf(i32(id))) > 0 {
				s.funcs = append(s.funcs, def{name: name, file: i32(i)})
			}

			if f.facts.global[id] != none {
				s.vars = append(s.vars, def{name: name, file: i32(i)})
			}
		}
	}

	byName := func(a, b def) int { return cmp.Or(strings.Compare(a.name, b.name), cmp.Compare(a.file, b.file)) }

	if !order(&work, s.funcs, byName) || !order(&work, s.vars, byName) {
		return nil, work.err
	}

	return s, nil
}

// loading is a load that others can wait for. The fields are set before done is closed.
type loading struct {
	done  chan struct{}
	state *state
	err   error
}

// files returns the files of the root. The first request loads them; those that come meanwhile wait for it
// with their own context.
func (h *Handle) files(ctx context.Context) (*state, error) {
	for {
		h.mu.Lock()

		if s := h.state; s != nil {
			h.mu.Unlock()

			return s, nil
		}

		l := h.loading
		first := l == nil

		if first {
			l = &loading{done: make(chan struct{})}
			h.loading = l
		}

		h.mu.Unlock()

		if first {
			l.state, l.err = h.load(ctx)

			h.mu.Lock()
			h.loading = nil
			h.mu.Unlock()

			close(l.done)

			return l.state, l.err
		}

		select {
		case <-l.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}

		// The time of the other request says nothing about this one.
		if !errors.Is(l.err, context.Canceled) && !errors.Is(l.err, context.DeadlineExceeded) {
			return l.state, l.err
		}
	}
}

// load lists and reads the files of the root and keeps them in the handle.
func (h *Handle) load(ctx context.Context) (s *state, err error) {
	defer func() {
		if v := recover(); v != nil {
			s, err = nil, panicked(v)
		}
	}()

	listed, _, err := h.git.Listing(ctx, h.root)
	if err != nil {
		if ended := ctx.Err(); ended != nil {
			return nil, ended
		}

		return nil, &Error{err.Error()}
	}

	names, err := h.names(ctx, listed)
	if err != nil {
		return nil, err
	}

	root, err := openRoot(h.root)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	files, err := h.read(ctx, root, names)
	if err != nil {
		return nil, err
	}

	if s, err = newState(ctx, h.root, files); err != nil {
		return nil, err
	}

	if err := h.settle(s); err != nil {
		return nil, err
	}

	return s, nil
}

// names returns the shell files of a listing in the order of their paths.
func (h *Handle) names(ctx context.Context, listed []string) ([]string, error) {
	work, seen := steps{ctx: ctx}, map[string]bool{}

	var out []string

	for _, name := range listed {
		if work.over() {
			return nil, work.err
		}

		if lang, _ := lsp.LanguageOf(name); lang != lsp.Shell {
			continue
		}

		rel, ok := nofollow.Clean(name)
		if !ok || seen[rel] {
			continue
		}

		seen[rel] = true

		if h.excluded(ctx, rel) {
			// It says yes to every file when the context is over.
			if err := ctx.Err(); err != nil {
				return nil, err
			}

			continue
		}

		if len(out) == fileLimit {
			return nil, &Error{"more than 20000 shell files"}
		}

		out = append(out, rel)
	}

	if !order(&work, out, strings.Compare) {
		return nil, work.err
	}

	return out, nil
}

// loader reads the files of one root with some workers. The first error ends all of them.
type loader struct {
	h      *Handle
	ctx    context.Context
	cancel context.CancelFunc
	root   *os.File
	names  []string
	found  []*facts      // for every name, nil for a file that is left out
	share  chan struct{} // the places that this load may use at once

	mu    sync.Mutex
	next  int
	bytes int64
	cost  int
	err   error
}

// read returns the files that can be read and parsed.
func (h *Handle) read(ctx context.Context, root *os.File, names []string) ([]file, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	l := &loader{h: h, ctx: ctx, cancel: cancel, root: root, names: names, found: make([]*facts, len(names)), share: make(chan struct{}, cap(places)/2)}

	var wg sync.WaitGroup

	for range min(workers, len(names)) {
		wg.Go(l.work)
	}

	wg.Wait()

	if err := cmp.Or(l.err, ctx.Err()); err != nil {
		return nil, err
	}

	files := make([]file, 0, len(names))

	for i, f := range l.found {
		if f != nil {
			files = append(files, file{rel: names[i], facts: f})
		}
	}

	return files, nil
}

// work reads files until none is left. A panic ends the load, not the daemon.
func (l *loader) work() {
	o := nofollow.NewOpener(l.root)
	defer o.Close()

	defer func() {
		if v := recover(); v != nil {
			l.fail(panicked(v))
		}
	}()

	for {
		i, ok := l.take()
		if !ok {
			return
		}

		if err := l.file(o, i); err != nil {
			l.fail(err)

			return
		}
	}
}

func (l *loader) take() (i int, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.next == len(l.names) || l.ctx.Err() != nil {
		return 0, false
	}

	l.next++

	return l.next - 1, true
}

func (l *loader) fail(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.err == nil {
		l.err = err
	}

	l.cancel()
}

// count adds a file to the bounds of the root.
func (l *loader) count(bytes int64, cost int) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.bytes += bytes
	l.cost += cost

	switch {
	case l.bytes > int64(byteLimit):
		return &Error{"the shell files hold more than 64 MiB"}
	case l.cost > factsLimit:
		return errFacts
	}

	return nil
}

// file reads the file number i. One that cannot be read or does not parse is left out.
func (l *loader) file(o *nofollow.Opener, i int) error {
	k := key{l.h.root, l.names[i]}

	f := l.h.held(k.rel)
	if f != nil {
		if err := l.count(f.size, 0); err != nil {
			return err
		}
	} else {
		got, err := l.h.x.fetch(o, k)
		if err != nil {
			return fatal(err)
		}

		if err := l.count(got.stamp.Size, 0); err != nil {
			return err
		}

		if f, err = l.h.x.parse(l.ctx, k, got, l.share); err != nil {
			return err
		}
	}

	if f.broken {
		return nil
	}

	l.found[i] = f

	return l.count(0, f.cost)
}
```

When a worker gets the error of the context that `fail` ended, the first error is already there; when the context of the request is over, `l.err` is its error.

**Step 5.** Run `go test -race -count=3 ./internal/backend/shell`. Expected: `ok`.

**Step 6.** Checks: `go vet ./... && golangci-lint run`; the command of task 6, step 7, for the imports. Commit with the message `Shell index: load the shell files of a root with workers and bounds, not in use yet`.

### Task 8: The definitions of a use

Files: change `internal/backend/shell/index.go`, `internal/backend/shell/load.go`, `internal/backend/shell/answer.go`; create `internal/backend/shell/answer_test.go`.

Consumes: `state`, `file`, `newState`, `Handle.files`, `Handle.one`, `facts`, `steps`, `order`, `done`, `openHandle`, `fakeGit`, `put`. Produces: `target`, `results`, `state.defs`, `state.which`, `state.aim`, `Handle.named`, `Handle.Definition`, `resultLimit`, and for tests `cursor`, `locations`, `defined`.

For a call of a function `f` in file A:

1. **Level 1:** all functions `f` in A.
2. **Level 2:** otherwise step 1 are the files that A reads with `source`, step 2 those that these read, and so on, each file once and without A. The first step that holds a function `f` answers with all functions `f` in the files of that step.
3. **Level 3:** otherwise all functions `f` in every other file. It is kept as "every other file", never as a list per use.

A path in `source` is looked up relative to the directory of the file that holds it, then relative to the root; the first file the handle has counts. An absolute path counts when it lies below the root. It never opens a file. A step that would bring the files of level 2 above 64 is left out with all later steps, and level 3 answers.

For a variable `x`: when the use names a local variable, the first local declaration of `x` in that function. Otherwise the three levels, with global declarations in place of functions. Otherwise the first assignment of `x` in A that names no local variable. When there is none, the use has no definition.

**The name at a position:** the use or definition on that line with start column ≤ position < end column. Otherwise the first function or global declaration whose first line is that line. Otherwise there is no name, and the answer is empty without an error.

`Definition` gives for a definition of a function all functions of that name in the file, for a definition of a variable that one.

A file that a request names is read although the list does not hold it. The answer covers that file and the files of the index.

**Step 1.** Write `internal/backend/shell/answer_test.go`:

```go
package shell

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"MOD/internal/backend/lsp"
)

// cursor returns the position of the mark "|" in text, which stands in the file rel without it. The text is ASCII.
func cursor(t *testing.T, h *Handle, rel, text string) lsp.Position {
	t.Helper()

	path := filepath.Join(h.root, rel)

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	before, after, _ := strings.Cut(text, "|")

	at := strings.Index(string(content), before+after)
	if at < 0 {
		t.Fatalf("%s does not hold %q", rel, before+after)
	}

	front := string(content)[:at+len(before)]

	return lsp.Position{Path: path, Line: strings.Count(front, "\n"), Char: len(front) - strings.LastIndex(front, "\n") - 1}
}

// locations returns places as "a.sh:1 b.sh:3", with lines from 1.
func locations(t *testing.T, h *Handle, locs []lsp.Location) string {
	t.Helper()

	var out []string

	for _, l := range locs {
		rel, err := filepath.Rel(h.root, l.Path)
		if err != nil || l.Line != l.EndLine {
			t.Errorf("location %+v: %v", l, err)
		}

		out = append(out, fmt.Sprintf("%s:%d", rel, l.Line+1))
	}

	return strings.Join(out, " ")
}

func wantDefinition(t *testing.T, h *Handle, rel, text, want string) {
	t.Helper()

	locs, err := h.Definition(context.Background(), cursor(t, h, rel, text))
	if got := locations(t, h, locs); err != nil || got != want {
		t.Errorf("the definition of %q in %s is %q, %v; want %q", text, rel, got, err, want)
	}
}

const defined = "f() { :; }\n"

func TestDefinitionsOfACall(t *testing.T) {
	for name, c := range map[string]struct {
		files          map[string]string
		rel, text, want string
	}{
		"the same file":   {map[string]string{"a.sh": defined + "f", "b.sh": defined}, "a.sh", "\n|f", "a.sh:1"},
		"twice in a file": {map[string]string{"a.sh": defined + defined + "x; f"}, "a.sh", "x; |f", "a.sh:1 a.sh:2"},
		"on a definition": {map[string]string{"a.sh": defined + defined, "b.sh": defined}, "a.sh", "|f()", "a.sh:1 a.sh:2"},
		"other files":     {map[string]string{"a.sh": defined, "b.sh": defined, "c.sh": "f"}, "c.sh", "|f", "a.sh:1 b.sh:1"},
		"none":            {map[string]string{"a.sh": "jq", "b.sh": defined}, "a.sh", "|jq", ""},
		"source":          {map[string]string{"a.sh": defined, "b.sh": defined, "c.sh": ". ./b.sh\nf"}, "c.sh", "\n|f", "b.sh:1"},
		"source over two files": {
			map[string]string{"a.sh": defined, "c.sh": ". d/l.sh\nf", "d/l.sh": "source m.sh", "d/m.sh": defined}, "c.sh", "\n|f", "d/m.sh:1"},
		"the nearest step": {
			map[string]string{"a.sh": defined, "b.sh": ". a.sh", "c.sh": ". b.sh\n. d.sh\n. e.sh\nf", "d.sh": defined, "e.sh": defined}, "c.sh", "\n|f", "d.sh:1 e.sh:1"},
		"relative to the root": {
			map[string]string{"a.sh": defined, "d/c.sh": ". lib/b.sh\nf", "lib/b.sh": defined}, "d/c.sh", "\n|f", "lib/b.sh:1"},
		"relative to the file first": {
			map[string]string{"d/c.sh": ". lib/b.sh\nf", "d/lib/b.sh": defined, "lib/b.sh": defined}, "d/c.sh", "\n|f", "d/lib/b.sh:1"},
		"with ..":         {map[string]string{"a.sh": defined, "b.sh": defined, "d/c.sh": ". ../b.sh\nf"}, "d/c.sh", "\n|f", "b.sh:1"},
		"out of the root": {map[string]string{"a.sh": defined, "b.sh": defined, "c.sh": ". ../b.sh/../../b.sh\n. /etc/x.sh\nf"}, "c.sh", "\n|f", "a.sh:1 b.sh:1"},
		"a cycle":         {map[string]string{"a.sh": ". b.sh\nf", "b.sh": ". a.sh\n. b.sh", "c.sh": defined}, "a.sh", "\n|f", "c.sh:1"},
	} {
		t.Run(name, func(t *testing.T) { wantDefinition(t, openHandle(t, c.files), c.rel, c.text, c.want) })
	}
}

func TestAnAbsoluteSourcePath(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": defined, "b.sh": defined, "c.sh": ""})
	put(t, h.root, "c.sh", ". "+h.root+"/b.sh\nf")
	wantDefinition(t, h, "c.sh", "\n|f", "b.sh:1")
}

func TestLevelTwoIsBounded(t *testing.T) {
	for n, want := range map[int]string{64: "l63.sh:1", 65: "l63.sh:1 z.sh:1"} {
		files, script := map[string]string{"z.sh": defined, "l63.sh": defined}, strings.Builder{}

		for i := range n {
			rel := fmt.Sprintf("l%02d.sh", i)
			if i != 63 {
				files[rel] = "a"
			}

			// Paths that lead to no file, to the file itself or to the same one again do not count.
			fmt.Fprintf(&script, ". %s\n. ./%s\n. none.sh\n. c.sh\n", rel, rel)
		}

		files["c.sh"] = script.String() + "f"
		wantDefinition(t, openHandle(t, files), "c.sh", "\n|f", want)
	}

	// The first step fits, the second does not: the first one still counts.
	files, script := map[string]string{"b.sh": defined, "c.sh": ". b.sh\n. d.sh\nf\ng", "z.sh": defined + "g() { :; }"}, strings.Builder{}

	for i := range 70 {
		rel := fmt.Sprintf("l%02d.sh", i)
		files[rel] = "g() { :; }"
		script.WriteString(". " + rel + "\n")
	}

	files["d.sh"] = "g() { :; }\n" + script.String()
	h := openHandle(t, files)
	wantDefinition(t, h, "c.sh", "\n|f", "b.sh:1")
	wantDefinition(t, h, "c.sh", "\n|g", "d.sh:1")
}

func TestDefinitionsOfAVariable(t *testing.T) {
	for name, c := range map[string]struct {
		files          map[string]string
		rel, text, want string
	}{
		"global":               {map[string]string{"a.sh": "X=1\nX=2\n: $X", "b.sh": "X=1"}, "a.sh", "$|X", "a.sh:1"},
		"on the definition":    {map[string]string{"a.sh": "X=1", "b.sh": "X=1"}, "a.sh", "|X", "a.sh:1"},
		"another file":         {map[string]string{"a.sh": ": $X", "b.sh": "f() { export X; }", "c.sh": "readonly X"}, "a.sh", "$|X", "b.sh:1 c.sh:1"},
		"source":               {map[string]string{"a.sh": ". c.sh\n: $X", "b.sh": "X=1", "c.sh": "X=1"}, "a.sh", "$|X", "c.sh:1"},
		"local":                {map[string]string{"a.sh": "x=0\nf() {\nlocal x\n: $x\n}\necho $x"}, "a.sh", ": $|x", "a.sh:3"},
		"local, on it":         {map[string]string{"a.sh": "x=0\nf() {\nlocal x\n: $x\n}\necho $x"}, "a.sh", "local |x", "a.sh:3"},
		"global next to local": {map[string]string{"a.sh": "x=0\nf() {\nlocal x\n: $x\n}\necho $x"}, "a.sh", "echo $|x", "a.sh:1"},
		"local of another one": {map[string]string{"a.sh": "f(){ local x; x=1; }\ng(){ echo $x; }"}, "a.sh", "echo $|x", ""},
		"the first assignment": {map[string]string{"a.sh": "f() {\nx=1\nx=2\n}\n: $x", "b.sh": "f() { x=1; }"}, "a.sh", "$|x", "a.sh:2"},
		"not when a file declares it": {
			map[string]string{"a.sh": "f() { x=1; }\n: $x", "b.sh": "x=1"}, "a.sh", "$|x", "b.sh:1"},
		"a loop":               {map[string]string{"a.sh": "for i in 1; do\n: $i\ndone"}, "a.sh", "$|i", "a.sh:1"},
		"none":                 {map[string]string{"a.sh": "read x; echo $x"}, "a.sh", "$|x", ""},
		"a function and a variable of one name": {
			map[string]string{"a.sh": "x=1\nx() { :; }\necho $x\ny; x"}, "a.sh", "y; |x", "a.sh:2"},
	} {
		t.Run(name, func(t *testing.T) { wantDefinition(t, openHandle(t, c.files), c.rel, c.text, c.want) })
	}
}

func TestTheNameAtAPosition(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": "function f { :; }\nreadonly A=1 B=2\n export C=1\ndeclare D=1; typeset E\n# f\nfoo; bar\nfoo() { bar() { :; }; }\n"})

	for text, want := range map[string]string{
		"|function f": "a.sh:1", "function| f": "a.sh:1", "|readonly A": "a.sh:2", "readonly A=1 |B": "a.sh:2", "| export C": "a.sh:3", "|declare D": "a.sh:4",
		"# |f": "", "|foo;": "a.sh:7", "fo|o;": "a.sh:7", "foo|;": "", "foo; |bar": "a.sh:7", "| bar() {": "a.sh:7",
	} {
		wantDefinition(t, h, "a.sh", text, want)
	}

	for _, pos := range []lsp.Position{{Line: 100}, {Line: -1}, {Char: 1 << 40, Line: 4}} {
		pos.Path = filepath.Join(h.root, "a.sh")

		if locs, err := h.Definition(context.Background(), pos); err != nil || len(locs) != 0 {
			t.Errorf("%+v: %+v, %v; want nothing", pos, locs, err)
		}
	}
}

// An ignored script is read when a request names it, and only then.
func TestAFileThatIsNotListed(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": defined + "g", "x.sh": "g() { :; }\nf"})
	git, _ := h.git.(*fakeGit)
	git.files = []string{"a.sh"}

	wantDefinition(t, h, "a.sh", "|g", "")
	wantDefinition(t, h, "x.sh", "\n|f", "a.sh:1")
	wantDefinition(t, h, "x.sh", "|g", "x.sh:1")
	wantDefinition(t, h, "a.sh", "|g", "")

	if n := git.calls.Load(); n != 1 {
		t.Errorf("%d git calls, want 1", n)
	}

	put(t, h.root, "broken.sh", "if")
	_, err := h.Definition(context.Background(), lsp.Position{Path: filepath.Join(h.root, "broken.sh")})
	wantError(t, err, "shell syntax error in broken.sh")

	_, err = h.Definition(context.Background(), lsp.Position{Path: filepath.Join(h.root, "none.sh")})
	wantError(t, err, "cannot read none.sh for the shell index")

	// A root above a bound has no definitions, whatever file is named.
	lower(t, &fileLimit, 0)
	_, err = h.x.Open(git, h.root, nil).Definition(context.Background(), cursor(t, h, "x.sh", "\n|f"))
	wantError(t, err, "more than 20000 shell files")
}

func TestTheResultsAreBounded(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": defined + defined + defined, "b.sh": "f"})

	lower(t, &resultLimit, 3)
	wantDefinition(t, h, "b.sh", "|f", "a.sh:1 a.sh:2 a.sh:3")

	resultLimit = 2
	_, err := h.Definition(context.Background(), cursor(t, h, "b.sh", "|f"))
	wantError(t, err, "more than 50000 places")
}

func TestADefinitionEndsWithTheContext(t *testing.T) {
	files, script := map[string]string{}, strings.Builder{}

	for i := range 60 {
		files[fmt.Sprintf("l%02d.sh", i)] = strings.Repeat(". l00.sh; f\n", 100)
		fmt.Fprintf(&script, ". l%02d.sh\n", i)
	}

	files["c.sh"], files["z.sh"] = script.String()+"f", strings.Repeat(defined, 2000)
	h := openHandle(t, files)
	pos := cursor(t, h, "c.sh", "\n|f")

	for looks := 0; ; looks++ {
		if _, err := h.files(context.Background()); err != nil {
			t.Fatal(err)
		}

		// Nothing is computed twice, so every round gets a state of its own.
		fresh, err := newState(context.Background(), h.root, h.state.files)
		if err != nil {
			t.Fatal(err)
		}

		h.state = fresh

		locs, err := h.Definition(countdownFrom(looks), pos)
		if err == nil {
			if len(locs) != 2000 || looks < 3 {
				t.Errorf("%d places after %d looks", len(locs), looks)
			}

			break
		}

		if locs != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("after %d looks: %d places, %v", looks, len(locs), err)
		}
	}
}
```

**Step 2.** Run `go test ./internal/backend/shell`. Expected: it does not compile, `h.Definition undefined`.

**Step 3.** `internal/backend/shell/load.go` (the import `sync/atomic` comes): `state` gets the fields

```go
// For every file what its source paths lead to, computed at the first use. Two requests at once can both
// compute it, with the same result.
sources []atomic.Pointer[[]int32]
near    []atomic.Pointer[near]
// The absolute paths, made at the first use: all places of an answer in one file share a string.
paths []atomic.Pointer[string]
```

and the first line of `newState` becomes

```go
s, work := &state{
	root: root, files: files, index: make(map[string]int32, len(files)),
	sources: make([]atomic.Pointer[[]int32], len(files)), near: make([]atomic.Pointer[near], len(files)),
	paths: make([]atomic.Pointer[string], len(files)),
}, steps{ctx: ctx}
```

At the end of the file add:

```go
// with returns the files of the root and one more that a request names. The handle keeps the last one.
func (h *Handle) with(ctx context.Context, s *state, rel string, f *facts) (*state, error) {
	h.mu.Lock()
	more := h.more
	h.mu.Unlock()

	if more != nil {
		if i, ok := more.index[rel]; ok && more.files[i].facts == f {
			return more, nil
		}
	}

	at, _ := slices.BinarySearchFunc(s.files, rel, func(f file, rel string) int { return strings.Compare(f.rel, rel) })

	more, err := newState(ctx, h.root, slices.Insert(slices.Clone(s.files), at, file{rel: rel, facts: f}))
	if err != nil {
		return nil, err
	}

	h.mu.Lock()
	h.more = more
	h.mu.Unlock()

	return more, nil
}
```

`internal/backend/shell/index.go`: `Handle` gets the field `more *state // state and the last named file that is not in it, nil before one was named` behind `state`.

**Step 4.** `internal/backend/shell/answer.go` (the imports `cmp`, `path`, `path/filepath`, `slices` and `sort` come). Behind `symbolLimit` add:

```go
// resultLimit bounds the places of one answer. Only tests change it.
var resultLimit = 50_000

// nearLimit bounds the files of level 2 for one file.
const nearLimit = 64
```

At the end of the file add:

```go
// results collects an answer up to resultLimit. An error of the work leaves it unfinished.
type results[T any] struct {
	work *steps
	list []T
}

// add returns false when the work is over.
func (r *results[T]) add(v T) bool {
	if len(r.list) >= resultLimit && r.work.err == nil {
		r.work.err = &Error{"more than 50000 places"}
	}

	if r.work.over() {
		return false
	}

	r.list = append(r.list, v)

	return true
}

// at returns the mark that a position names.
func (f *facts) at(line, char int) (mark, bool) {
	i := sort.Search(len(f.marks), func(i int) bool {
		m := &f.marks[i]

		return int(m.line) > line || int(m.line) == line && int(m.char) > char
	})

	if i > 0 {
		if m := f.marks[i-1]; int(m.line) == line && char < int(m.char)+width(f.names[m.name]) {
			return m, true
		}
	}

	i = sort.Search(len(f.symbols), func(i int) bool { return int(f.symbols[i].first) >= line })
	if i == len(f.symbols) || int(f.symbols[i].first) != line {
		return mark{}, false
	}

	s := f.symbols[i]
	if s.fn == none {
		return mark{name: s.name, in: none, kind: globalDef}, true
	}

	return mark{name: s.name, in: s.fn, kind: funcDef}, true
}

// near are the files that a file reads with source, over several files.
type near struct {
	files []int32
	ends  []int32 // where each step ends in files
}

// source returns the file that a path behind source leads to. It opens nothing.
func (s *state) source(from int32, name string) (to int32, ok bool) {
	if filepath.IsAbs(name) {
		rel, err := filepath.Rel(s.root, name)
		if err != nil {
			return 0, false
		}

		to, ok = s.index[rel]

		return to, ok
	}

	if to, ok = s.index[path.Join(path.Dir(s.files[from].rel), name)]; ok {
		return to, true
	}

	to, ok = s.index[path.Clean(name)]

	return to, ok
}

// sourced returns the files that a file reads itself, each once and without the file. More than what
// around can use are not looked up: at most nearLimit of them are known already, and one more ends it.
func (s *state) sourced(work *steps, from int32) []int32 {
	if known := s.sources[from].Load(); known != nil {
		return *known
	}

	out, seen := []int32{}, map[int32]bool{from: true}

	for _, name := range s.files[from].facts.paths {
		if work.over() {
			return nil
		}

		if to, ok := s.source(from, name); ok && !seen[to] {
			seen[to] = true
			out = append(out, to)
		}

		if len(out) > 2*nearLimit+1 {
			break
		}
	}

	s.sources[from].Store(&out)

	return out
}

// around returns the files of level 2 of a file.
func (s *state) around(work *steps, from int32) *near {
	if known := s.near[from].Load(); known != nil {
		return known
	}

	n := &near{}

	if len(s.files[from].facts.paths) > 0 {
		seen, step := make([]bool, len(s.files)), []int32{from}
		seen[from] = true

		for len(step) > 0 {
			step = s.step(work, step, seen, nearLimit-len(n.files))
			if len(step) > 0 {
				n.files = append(n.files, step...)
				n.ends = append(n.ends, i32(len(n.files)))
			}
		}
	}

	if work.err == nil {
		s.near[from].Store(n)
	}

	return n
}

// step returns what the files of the last step read and nobody before, nothing when that is more than room.
func (s *state) step(work *steps, last []int32, seen []bool, room int) []int32 {
	var next []int32

	for _, from := range last {
		for _, to := range s.sourced(work, from) {
			if work.over() {
				return nil
			}

			if seen[to] {
				continue
			}

			if len(next) == room {
				return nil
			}

			seen[to] = true
			next = append(next, to)
		}
	}

	return next
}

// defs returns the files that define a name.
func (s *state) defs(name string, variable bool) []def {
	list := s.funcs
	if variable {
		list = s.vars
	}

	from := sort.Search(len(list), func(i int) bool { return list[i].name >= name })
	to := from + sort.Search(len(list)-from, func(i int) bool { return list[from+i].name > name })

	return list[from:to]
}

// which returns the files of defs whose definitions count in a file: its own, or those of the nearest step.
// every is true when these are all others; there is no list of them.
func (s *state) which(work *steps, from int32, defs []def) (files []int32, every bool) {
	defines := func(file int32) bool {
		_, ok := slices.BinarySearchFunc(defs, file, func(d def, file int32) int { return cmp.Compare(d.file, file) })

		return ok
	}

	if len(defs) == 0 {
		return nil, false
	}

	if defines(from) {
		return []int32{from}, false
	}

	near, start := s.around(work, from), int32(0)

	for _, end := range near.ends {
		for _, file := range near.files[start:end] {
			if work.over() {
				return nil, false
			}

			if defines(file) {
				files = append(files, file)
			}
		}

		if len(files) > 0 {
			slices.Sort(files)

			return files, false
		}

		start = end
	}

	return nil, true
}

// target is what a position names: all definitions of the name in files, else one variable of file, else a
// name without a definition.
type target struct {
	name     string
	variable bool
	files    []int32 // sorted
	file     int32
	local    int32 // the function that declares the variable, none for one that is not local
	first    bool  // the first assignment in file stands for a definition
}

// aim returns what a mark of a file names.
func (s *state) aim(work *steps, file int32, m mark) target {
	f := s.files[file].facts
	t := target{name: f.names[m.name], variable: m.kind != call && m.kind != funcDef, file: file, local: none}

	switch {
	case m.kind == funcDef, m.kind == globalDef:
		t.files = []int32{file}
	case m.in != none:
		t.local = m.in
	default:
		defs := s.defs(t.name, t.variable)

		files, every := s.which(work, file, defs)
		if every {
			for _, d := range defs {
				if work.over() {
					break
				}

				files = append(files, d.file)
			}
		}

		t.files = files
		t.first = t.variable && len(files) == 0 && f.first[m.name] != none
	}

	return t
}

// named returns the files of an answer and what a position names in them. ok is false when it names nothing.
func (h *Handle) named(work *steps, pos lsp.Position) (s *state, t target, ok bool, err error) {
	rel, ok := h.relative(pos.Path)
	if !ok {
		return nil, target{}, false, &Error{"cannot read " + rel + " for the shell index"}
	}

	if s, err = h.files(work.ctx); err != nil {
		return nil, target{}, false, err
	}

	if _, listed := s.index[rel]; !listed {
		f, err := h.one(work.ctx, rel)
		if err != nil {
			return nil, target{}, false, err
		}

		if s, err = h.with(work.ctx, s, rel, f); err != nil {
			return nil, target{}, false, err
		}
	}

	file := s.index[rel]

	m, ok := s.files[file].facts.at(pos.Line, pos.Char)
	if !ok {
		return nil, target{}, false, nil
	}

	return s, s.aim(work, file, m), true, work.err
}

// definitions returns the functions or the global variable of a name in a file, as symbols.
func (f *facts) definitions(name string, variable bool) []int32 {
	id, ok := f.id(name)

	switch {
	case !ok, variable && f.global[id] == none:
		return nil
	case variable:
		return f.global[id : id+1]
	}

	return f.defsOf(id)
}

// path returns the absolute path of a file. An answer has up to 50,000 places and a path up to 4,096 bytes,
// so the places in one file share it.
func (s *state) path(file int32) string {
	if known := s.paths[file].Load(); known != nil {
		return *known
	}

	name := filepath.Join(s.root, s.files[file].rel)
	s.paths[file].Store(&name)

	return name
}

// location is the place of a name.
func (s *state) location(file, line int32) lsp.Location {
	return lsp.Location{Path: s.path(file), Line: int(line), EndLine: int(line)}
}

// Definition returns where the name at pos is defined.
func (h *Handle) Definition(ctx context.Context, pos lsp.Position) (out []lsp.Location, err error) {
	defer done(ctx, &out, &err)

	work := steps{ctx: ctx}

	s, t, ok, err := h.named(&work, pos)
	if err != nil || !ok {
		return nil, err
	}

	found := results[lsp.Location]{work: &work}
	f := s.files[t.file].facts

	switch {
	case t.local != none:
		for _, m := range f.marks {
			if work.over() {
				break
			}

			if m.kind == localDef && m.in == t.local && f.names[m.name] == t.name {
				found.add(s.location(t.file, m.line))

				break
			}
		}
	case t.first:
		id, _ := f.id(t.name)
		found.add(s.location(t.file, f.marks[f.first[id]].line))
	}

	for _, file := range t.files {
		f := s.files[file].facts

		for _, i := range f.definitions(t.name, t.variable) {
			if !found.add(s.location(file, f.symbols[i].line)) {
				return nil, work.err
			}
		}
	}

	return found.list, work.err
}
```

The files of a state are sorted by path and the symbols of a file by line, so the answer is sorted.

**Step 5.** Run `go test -race ./internal/backend/shell`. Expected: `ok`.

**Step 6.** Checks: `go vet ./... && golangci-lint run`. Commit with the message `Shell index: the definitions of a call and of a variable, not in use yet`.

### Task 9: References, callers and callees

Files: change `internal/backend/shell/answer.go`, `internal/backend/shell/answer_test.go`, `internal/backend/shell/facts_test.go`.

Consumes: `target`, `results`, `state.defs`, `state.which`, `state.aim`, `Handle.named`, `Handle.Definition`, `cursor`, `locations`, `defined`, `openHandle`, `settled`, `installer`, `order`, `done`. Produces: `Handle.References`, `Handle.Incoming`, `Handle.Outgoing`, `Handle.Implementation`, `state.uses`, and for tests `calls`, `methods`.

| Method           | Answer                                                                                                                                                                                                                                                                 |
| ---------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `References`     | for a function its calls, for a variable its expansions, assignments and further declarations, whose definitions include one of those that `Definition` gives. Definitions are left out. When `Definition` gives none, all such uses of the name that have none either |
| `Incoming`       | for each call that `References` gives, the innermost function around it, once: its name, path and line of the name. For a call outside of functions the script: `Name` is the base name of the file, `Line` is 0. For the name of a variable the answer is empty       |
| `Outgoing`       | for each call whose innermost function is one of the functions that `Definition` gives, the definitions of that call, each once. Calls without a definition are left out. For the name of a variable the answer is empty                                               |
| `Implementation` | an error                                                                                                                                                                                                                                                               |

The answers are sorted by path and line, then by name. A use is in `References` of a definition exactly when that definition is in `Definition` of the use, except for the places that are definitions themselves. For each file one yes or no is needed, never a list per use:

- level 1 says yes when the file is one of the target, level 2 when the step that answers holds a file of the target, level 3 always;
- for a local variable, and when the first assignment stands for a definition, only the file of the position can say yes;
- without a definition no file defines the name at all: then all calls count, and of a variable the uses in files without an assignment.

In `Outgoing` each name is looked up once per file, and the definitions of level 3 once per name.

**Step 1.** Add to `internal/backend/shell/answer_test.go`:

```go
func wantReferences(t *testing.T, h *Handle, rel, text, want string) {
	t.Helper()

	locs, err := h.References(context.Background(), cursor(t, h, rel, text))
	if got := locations(t, h, locs); err != nil || got != want {
		t.Errorf("the references of %q in %s are %q, %v; want %q", text, rel, got, err, want)
	}
}

// calls returns callers or callees as "f a.sh:1", with the lines of the answer.
func calls(t *testing.T, h *Handle, list []lsp.Call) string {
	t.Helper()

	var out []string

	for _, c := range list {
		rel, err := filepath.Rel(h.root, c.Path)
		if err != nil {
			t.Error(err)
		}

		out = append(out, fmt.Sprintf("%s %s:%d", c.Name, rel, c.Line))
	}

	return strings.Join(out, ", ")
}

func wantCalls(t *testing.T, h *Handle, rel, text, callers, callees string) {
	t.Helper()

	pos := cursor(t, h, rel, text)

	in, err := h.Incoming(context.Background(), pos)
	if got := calls(t, h, in); err != nil || got != callers {
		t.Errorf("the callers of %q in %s are %q, %v; want %q", text, rel, got, err, callers)
	}

	out, err := h.Outgoing(context.Background(), pos)
	if got := calls(t, h, out); err != nil || got != callees {
		t.Errorf("the callees of %q in %s are %q, %v; want %q", text, rel, got, err, callees)
	}
}

func TestReferences(t *testing.T) {
	functions := map[string]string{
		"a.sh": "f() { f; }\nf; f\n", "b.sh": "f\n", "c.sh": defined + "f\n", "d.sh": ". c.sh\nf\n", "e.sh": ". b.sh\nf\n",
	}

	for name, c := range map[string]struct {
		files           map[string]string
		rel, text, want string
	}{
		"a function":            {functions, "a.sh", "|f()", "a.sh:1 a.sh:2 a.sh:2 b.sh:1 e.sh:2"},
		"one behind source":     {functions, "c.sh", "|f()", "b.sh:1 c.sh:2 d.sh:2 e.sh:2"},
		"a call of two":         {functions, "b.sh", "|f", "a.sh:1 a.sh:2 a.sh:2 b.sh:1 c.sh:2 d.sh:2 e.sh:2"},
		"a global variable":     {map[string]string{"a.sh": "X=1\nX=2\necho $X\nexport X\nf() { local X; X=3; }", "b.sh": ": $X", "c.sh": "X=1; : $X"}, "a.sh", "|X=1", "a.sh:2 a.sh:3 a.sh:4 b.sh:1"},
		"a local variable":      {map[string]string{"a.sh": "f() {\nlocal x=1\nx=2\n: $x\nlocal x\n}\necho $x", "b.sh": "f() { local x; x=1; }"}, "a.sh", "local |x=", "a.sh:3 a.sh:4 a.sh:5"},
		"next to a local one":   {map[string]string{"a.sh": "f() {\nlocal x=1\nx=2\n: $x\n}\necho $x\n: $x"}, "a.sh", "echo $|x", "a.sh:6 a.sh:7"},
		"a first assignment":    {map[string]string{"a.sh": "f() {\nx=1\nx=2\n}\n: $x", "b.sh": ": $x"}, "a.sh", "$|x", "a.sh:3 a.sh:5"},
		"a call without one":    {map[string]string{"a.sh": "jq; X=1", "b.sh": "jq $X\nx() { jq; }"}, "a.sh", "|jq", "a.sh:1 b.sh:1 b.sh:2"},
		"a variable without one": {map[string]string{"a.sh": "jq $HOME", "b.sh": ": $HOME\nf() { HOME=1; }", "c.sh": "f() { local HOME; : $HOME; }", "d.sh": ": $HOME"}, "a.sh", "$|HOME", "a.sh:1 d.sh:1"},
		"nothing at the place":  {functions, "a.sh", "f() { f; |}", "a.sh:1 a.sh:2 a.sh:2 b.sh:1 e.sh:2"},
		"a function, not the variable of its name": {map[string]string{"a.sh": "x() { x=1; : $x; }\nx"}, "a.sh", "|x()", "a.sh:2"},
	} {
		t.Run(name, func(t *testing.T) { wantReferences(t, openHandle(t, c.files), c.rel, c.text, c.want) })
	}
}

func TestCallersAndCallees(t *testing.T) {
	h := openHandle(t, map[string]string{
		"a.sh": "f() { :; }\nmain() { f; f; jq; g; h; }\nf\ng() { h() { f; }; h; }\nr() { r; }\nX=1; : $X",
		"b.sh": "x() { f; }\nf",
		"c.sh": "g() { :; }",
		"d.sh": "g; k",
		"e.sh": "k() { :; }\ntrapped() { trap k EXIT; g; }",
	})

	// b.sh has a function on line 1 next to a call outside of functions: both have line 0.
	wantCalls(t, h, "a.sh", "|f()", "a.sh a.sh:0, main a.sh:1, h a.sh:3, b.sh b.sh:0, x b.sh:0", "")
	wantCalls(t, h, "a.sh", "|main", "", "f a.sh:0, g a.sh:3, h a.sh:3")
	wantCalls(t, h, "a.sh", "|r()", "r a.sh:4", "r a.sh:4")
	wantCalls(t, h, "a.sh", "; |g", "main a.sh:1, d.sh d.sh:0, trapped e.sh:1", "h a.sh:3")
	wantCalls(t, h, "a.sh", "|h()", "main a.sh:1, g a.sh:3", "f a.sh:0")
	wantCalls(t, h, "a.sh", "|X", "", "")
	wantCalls(t, h, "a.sh", "$|X", "", "")
	wantCalls(t, h, "a.sh", "|jq", "main a.sh:1", "")
	wantCalls(t, h, "e.sh", "|k()", "d.sh d.sh:0, trapped e.sh:1", "")
	wantCalls(t, h, "e.sh", "|trapped", "", "g a.sh:3, g c.sh:0, k e.sh:0")
}

func TestAFunctionThatIsDefinedTwice(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": "if x; then\nf() { a; }\nelse\nf() { b; a; }\nfi\na() { :; }\nb() { :; }\nmain() { f; }"})

	wantDefinition(t, h, "a.sh", "main() { |f", "a.sh:2 a.sh:4")
	wantCalls(t, h, "a.sh", "main() { |f", "main a.sh:7", "a a.sh:5, b a.sh:6")
}

func TestImplementationIsAnError(t *testing.T) {
	_, err := openHandle(t, nil).Implementation(context.Background(), lsp.Position{})
	wantError(t, err, "the shell index has no implementations")
}

func TestEveryAnswerIsBounded(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": "main() { f; g; }\nf() { :; }\ng() { :; }", "b.sh": "f\nx() { f; }"})

	lower(t, &resultLimit, 3)
	wantReferences(t, h, "a.sh", "|f()", "a.sh:1 b.sh:1 b.sh:2")
	wantCalls(t, h, "a.sh", "|f()", "main a.sh:0, b.sh b.sh:0, x b.sh:1", "")

	resultLimit = 1

	for name, text := range map[string]string{"References": "|f()", "Incoming": "|f()", "Outgoing": "|main"} {
		_, err := methods(h)[name](context.Background(), cursor(t, h, "a.sh", text))
		wantError(t, err, "more than 50000 places")
	}
}

// methods returns the four methods that need the whole root, with the number of their results.
func methods(h *Handle) map[string]func(context.Context, lsp.Position) (int, error) {
	places := func(ask func(context.Context, lsp.Position) ([]lsp.Location, error)) func(context.Context, lsp.Position) (int, error) {
		return func(ctx context.Context, pos lsp.Position) (int, error) {
			got, err := ask(ctx, pos)

			return len(got), err
		}
	}
	ends := func(ask func(context.Context, lsp.Position) ([]lsp.Call, error)) func(context.Context, lsp.Position) (int, error) {
		return func(ctx context.Context, pos lsp.Position) (int, error) {
			got, err := ask(ctx, pos)

			return len(got), err
		}
	}

	return map[string]func(context.Context, lsp.Position) (int, error){
		"Definition": places(h.Definition), "References": places(h.References), "Incoming": ends(h.Incoming), "Outgoing": ends(h.Outgoing),
	}
}

func TestEveryAnswerEndsWithTheContext(t *testing.T) {
	files := map[string]string{"main.sh": "f() {\n" + strings.Repeat("f; g $x\n", 1500) + "}\ng() { :; }"}
	for i := range 1500 {
		files[fmt.Sprintf("%04d.sh", i)] = fmt.Sprintf("x%d() { f; }", i)
	}

	h := openHandle(t, files)
	if _, err := h.files(context.Background()); err != nil {
		t.Fatal(err)
	}

	pos := cursor(t, h, "main.sh", "|f()")

	for name, ask := range methods(h) {
		for looks := 0; ; looks++ {
			n, err := ask(countdownFrom(looks), pos)
			if err == nil {
				if n == 0 || looks < 2 && name != "Definition" {
					t.Errorf("%s: %d results after %d looks", name, n, looks)
				}

				break
			}

			if n != 0 || !errors.Is(err, context.Canceled) {
				t.Fatalf("%s after %d looks: %d results, %v", name, looks, n, err)
			}
		}
	}
}

// An answer has up to 50,000 places and a path up to 4,096 bytes.
func TestThePlacesInOneFileShareItsPath(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": defined + "f\nf\n"})

	locs, err := h.References(context.Background(), cursor(t, h, "a.sh", "|f()"))
	if err != nil || len(locs) != 2 || unsafe.StringData(locs[0].Path) != unsafe.StringData(locs[1].Path) {
		t.Errorf("%+v, %v; want two places with one string", locs, err)
	}
}
```

The import `unsafe` comes. In `internal/backend/shell/facts_test.go` add at the end of `TestTheEstimateIsNotFarBelowTheHeap`, behind the loop over the table:

```go
	// The lists that a handle makes are a part of the estimate too. References makes all of them, because
	// every file but one uses f without defining it.
	settled(t)

	var sources strings.Builder
	for i := range 65 {
		fmt.Fprintf(&sources, ". %d.sh\n", i)
	}

	roots := map[string]map[string]string{"files that read each other": {}, "small files": {}, "a script and a small file": {"a.sh": installer(t)}}

	for i := range 1300 {
		roots["files that read each other"][fmt.Sprintf("%02d/%d.sh", i/65, i%65)] = sources.String() + "f\n"
		roots["small files"][fmt.Sprintf("%04d.sh", i)] = "f\n"
	}

	for name, files := range roots {
		files["z.sh"] = defined

		h := openHandle(t, files)
		pos := cursor(t, h, "z.sh", "|f()")

		var before, after runtime.MemStats

		runtime.GC()
		runtime.ReadMemStats(&before)

		if _, err := h.References(context.Background(), pos); err != nil {
			t.Fatal(err)
		}

		runtime.GC()
		runtime.ReadMemStats(&after)

		if heap := int(after.HeapAlloc) - int(before.HeapAlloc); 2*h.cost < heap {
			t.Errorf("%s: %d bytes on the heap, estimated %d", name, heap, h.cost)
		}

		runtime.KeepAlive(h)
	}

	runtime.KeepAlive(roots)
```

**Step 2.** Run `go test ./internal/backend/shell`. Expected: it does not compile, `h.References undefined`.

**Step 3.** Add to `internal/backend/shell/answer.go` (the import `strings` comes):

```go
// concerned reports whether the uses of a name in a file have a definition of the target. id is the name in
// that file, defs are the files that define it.
func (s *state) concerned(work *steps, t *target, file, id int32, defs []def) bool {
	switch {
	case t.local != none, t.first:
		return file == t.file
	case len(t.files) == 0:
		// No file defines the name. A variable that the file assigns has its first assignment.
		return !t.variable || s.files[file].facts.first[id] == none
	}

	files, every := s.which(work, file, defs)

	return every || slices.ContainsFunc(files, func(file int32) bool {
		_, ok := slices.BinarySearch(t.files, file)

		return ok
	})
}

// uses hands out the uses of a target in the order of the files, until do returns false.
func (s *state) uses(work *steps, t target, do func(file int32, m *mark) bool) {
	defs := s.defs(t.name, t.variable)

	for i := range s.files {
		if work.over() {
			return
		}

		f := s.files[i].facts

		id, ok := f.id(t.name)
		if !ok || !s.concerned(work, &t, i32(i), id, defs) {
			continue
		}

		for _, at := range f.usesOf(id) {
			if work.over() {
				return
			}

			m := &f.marks[at]
			if t.variable == (m.kind == call) || m.in != t.local || t.first && at == f.first[id] {
				continue
			}

			if !do(i32(i), m) {
				return
			}
		}
	}
}

// References returns the uses of the name at pos, without its definitions.
func (h *Handle) References(ctx context.Context, pos lsp.Position) (out []lsp.Location, err error) {
	defer done(ctx, &out, &err)

	work := steps{ctx: ctx}

	s, t, ok, err := h.named(&work, pos)
	if err != nil || !ok {
		return nil, err
	}

	found := results[lsp.Location]{work: &work}

	s.uses(&work, t, func(file int32, m *mark) bool { return found.add(s.location(file, m.line)) })

	return found.list, work.err
}

// call returns one end of a call relation: a function, or the script for a call outside of functions, which
// has the name of its file and the line 0.
func (s *state) call(file, fn int32) lsp.Call {
	f := s.files[file]
	c := lsp.Call{Name: path.Base(f.rel), Path: s.path(file)}

	if fn != none {
		symbol := f.facts.symbols[f.facts.funcs[fn]]
		c.Name, c.Line = f.facts.names[symbol.name], int(symbol.line)
	}

	return c
}

// sortCalls orders an answer by path, line and name.
func sortCalls(work *steps, list []lsp.Call) ([]lsp.Call, error) {
	order(work, list, func(a, b lsp.Call) int {
		return cmp.Or(strings.Compare(a.Path, b.Path), cmp.Compare(a.Line, b.Line), strings.Compare(a.Name, b.Name))
	})

	return list, work.err
}

// Incoming returns the callers of the function at pos.
func (h *Handle) Incoming(ctx context.Context, pos lsp.Position) (out []lsp.Call, err error) {
	defer done(ctx, &out, &err)

	work := steps{ctx: ctx}

	s, t, ok, err := h.named(&work, pos)
	if err != nil || !ok || t.variable {
		return nil, err
	}

	type caller struct{ file, fn int32 }

	found, seen := results[lsp.Call]{work: &work}, map[caller]bool{}

	s.uses(&work, t, func(file int32, m *mark) bool {
		c := caller{file, m.fn}
		if seen[c] {
			return true
		}

		seen[c] = true

		return found.add(s.call(file, m.fn))
	})

	return sortCalls(&work, found.list)
}

// Outgoing returns the functions that the one at pos calls.
func (h *Handle) Outgoing(ctx context.Context, pos lsp.Position) (out []lsp.Call, err error) {
	defer done(ctx, &out, &err)

	work := steps{ctx: ctx}

	s, t, ok, err := h.named(&work, pos)
	if err != nil || !ok || t.variable {
		return nil, err
	}

	c := callees{s: s, found: results[lsp.Call]{work: &work}, all: map[string]bool{}, seen: map[def]bool{}}

	for _, file := range t.files {
		if !c.of(file, t.name) {
			break
		}
	}

	return sortCalls(&work, c.found.list)
}

// Implementation has no answer; the lenses do not ask for one.
func (h *Handle) Implementation(context.Context, lsp.Position) ([]lsp.Location, error) {
	return nil, &Error{"the shell index has no implementations"}
}

// callees collects the definitions of calls, each once.
type callees struct {
	s     *state
	found results[lsp.Call]
	all   map[string]bool // the names whose definitions of level 3 are in the answer
	seen  map[def]bool    // the names and files whose definitions are
}

// of adds the callees of the functions of a name in a file. It returns false when the work is over.
func (c *callees) of(file int32, name string) bool {
	f, asked := c.s.files[file].facts, map[int32]bool{}

	for _, i := range f.definitions(name, false) {
		for _, at := range f.callsOf(f.symbols[i].fn) {
			if c.found.work.over() {
				return false
			}

			if callee := f.marks[at].name; !asked[callee] {
				asked[callee] = true

				if !c.add(file, f.names[callee]) {
					return false
				}
			}
		}
	}

	return true
}

// add adds the definitions of a name that count in a file.
func (c *callees) add(from int32, name string) bool {
	defs := c.s.defs(name, false)

	files, every := c.s.which(c.found.work, from, defs)
	for _, file := range files {
		if !c.in(def{name: name, file: file}) {
			return false
		}
	}

	if !every || c.all[name] {
		return c.found.work.err == nil
	}

	c.all[name] = true

	for _, d := range defs {
		if !c.in(d) {
			return false
		}
	}

	return true
}

// in adds the functions of a name in a file, once.
func (c *callees) in(d def) bool {
	if c.found.work.over() {
		return false
	}

	if c.seen[d] {
		return true
	}

	c.seen[d] = true
	f := c.s.files[d.file].facts

	for _, i := range f.definitions(d.name, false) {
		if !c.found.add(c.s.call(d.file, f.symbols[i].fn)) {
			return false
		}
	}

	return true
}
```

**Step 4.** Run `go test -race ./internal/backend/shell`. Expected: `ok`.

**Step 5.** Checks: `go vet ./... && golangci-lint run`. Commit with the message `Shell index: references, callers and callees, not in use yet`.

### Task 10: A reference implementation and the scripts of this repository

Files: create `internal/backend/shell/reference_test.go`.

Consumes: `Handle.Definition`, `Handle.References`, `Handle.Incoming`, `Handle.Outgoing`, `facts`, `state`, `openHandle`, `calls`, `locations`, `installer`, `defined`. Produces: `verified answers`.

This task adds tests only. They compare the answers with a second implementation that is written from the rules, slow and plain: it builds the list of definitions for every use. When they fail, the code of the tasks 8 and 9 is wrong, or the plain one is: decide by the rules in these tasks, fix the wrong side and say so in the commit message.

**Step 1.** Write `internal/backend/shell/reference_test.go`:

```go
package shell

import (
	"context"
	"fmt"
	"math/rand/v2"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"MOD/internal/backend/lsp"
)

// spotOf is a mark of a file.
type spotOf struct{ file, mark int }

// plainIndex answers by the rules alone. It uses the marks of the facts and none of their lists.
type plainIndex struct{ files []file }

func (p plainIndex) mark(s spotOf) mark   { return p.files[s.file].facts.marks[s.mark] }
func (p plainIndex) name(s spotOf) string { return p.files[s.file].facts.names[p.mark(s).name] }

// in returns the marks of a kind and a name in some files.
func (p plainIndex) in(files []int, k kind, name string) []spotOf {
	var out []spotOf

	for _, file := range files {
		for i, m := range p.files[file].facts.marks {
			if m.kind == k && p.files[file].facts.names[m.name] == name {
				out = append(out, spotOf{file, i})
			}
		}
	}

	return out
}

func (p plainIndex) find(rel string) int {
	return slices.IndexFunc(p.files, func(f file) bool { return f.rel == rel })
}

// step returns the files that some files read with source and that are not known yet.
func (p plainIndex) step(from, known []int) []int {
	var out []int

	for _, file := range from {
		for _, source := range p.files[file].facts.paths {
			to := p.find(path.Join(path.Dir(p.files[file].rel), source))
			if to < 0 {
				to = p.find(path.Clean(source))
			}

			if to >= 0 && !slices.Contains(known, to) && !slices.Contains(out, to) {
				out = append(out, to)
			}
		}
	}

	return out
}

// definitions returns the definitions of a use, or for a definition what Definition gives for it.
func (p plainIndex) definitions(s spotOf) []spotOf {
	m, k := p.mark(s), globalDef

	switch m.kind {
	case funcDef:
		return p.in([]int{s.file}, funcDef, p.name(s))
	case localDef, globalDef:
		return []spotOf{s}
	case call:
		k = funcDef
	}

	if m.in != none {
		for _, d := range p.in([]int{s.file}, localDef, p.name(s)) {
			if p.mark(d).in == m.in {
				return []spotOf{d}
			}
		}
	}

	known := []int{s.file}

	for step := known; len(step) > 0 && len(known) <= 65; step = p.step(step, known) {
		if len(step) > 1 || step[0] != s.file {
			known = append(known, step...)
		}

		if len(known) > 65 {
			break
		}

		if found := p.in(step, k, p.name(s)); len(found) > 0 {
			return found
		}
	}

	all := make([]int, len(p.files))
	for i := range all {
		all[i] = i
	}

	if found := p.in(all, k, p.name(s)); len(found) > 0 || m.kind == call {
		return found
	}

	for _, a := range p.in([]int{s.file}, assignment, p.name(s)) {
		if p.mark(a).in == none {
			return []spotOf{a}
		}
	}

	return nil
}

// references returns the uses that share a definition with s, or that have none like s.
func (p plainIndex) references(s spotOf) []spotOf {
	var out []spotOf

	wanted, calls := p.definitions(s), p.mark(s).kind == call || p.mark(s).kind == funcDef

	for file := range p.files {
		for i, m := range p.files[file].facts.marks {
			u := spotOf{file, i}
			if m.kind >= funcDef || (m.kind == call) != calls || p.name(u) != p.name(s) || slices.Contains(wanted, u) {
				continue
			}

			own := p.definitions(u)
			if len(wanted) == 0 && len(own) == 0 || slices.ContainsFunc(own, func(d spotOf) bool { return slices.Contains(wanted, d) }) {
				out = append(out, u)
			}
		}
	}

	return out
}

// around returns the function around a use, or the script.
func (p plainIndex) around(u spotOf) string {
	f, fn := p.files[u.file], p.mark(u).fn
	for _, m := range f.facts.marks {
		if m.kind == funcDef && m.in == fn {
			return fmt.Sprintf("%s:%06d %s", f.rel, m.line, f.facts.names[m.name])
		}
	}

	return fmt.Sprintf("%s:%06d %s", f.rel, 0, path.Base(f.rel))
}

func (p plainIndex) callers(s spotOf) []string {
	var out []string
	for _, u := range p.references(s) {
		out = append(out, p.around(u))
	}

	return sorted(out)
}

func (p plainIndex) callees(s spotOf) []string {
	var out []string

	for _, d := range p.definitions(s) {
		for i, m := range p.files[d.file].facts.marks {
			if m.kind != call || m.fn != p.mark(d).in {
				continue
			}

			for _, target := range p.definitions(spotOf{d.file, i}) {
				t := p.mark(target)
				out = append(out, fmt.Sprintf("%s:%06d %s", p.files[target.file].rel, t.line, p.name(target)))
			}
		}
	}

	return sorted(out)
}

func sorted(list []string) []string {
	slices.Sort(list)

	return slices.Compact(list)
}

func (p plainIndex) lines(list []spotOf) []string {
	var out []string
	for _, s := range list {
		out = append(out, fmt.Sprintf("%s:%06d", p.files[s.file].rel, p.mark(s).line))
	}

	slices.Sort(out)

	return out
}

// script writes a random script with few names, so that they meet.
func script(r *rand.Rand, b *strings.Builder, depth int) {
	name := func() string { return string(rune('a' + r.IntN(4))) }
	sources := []string{"x.sh", "./y.sh", "d/x.sh", "../x.sh", "d/z.sh", "z.sh", "none.sh"}

	for range 1 + r.IntN(6) {
		switch r.IntN(12) {
		case 0, 1:
			b.WriteString(name() + "\n")
		case 2:
			b.WriteString("trap " + name() + " EXIT\n")
		case 3:
			b.WriteString(name() + "=1\n")
		case 4, 5:
			b.WriteString(": $" + name() + "\n")
		case 6:
			b.WriteString("local " + name() + "\n")
		case 7:
			b.WriteString("export " + name() + "\n")
		case 8:
			b.WriteString(". " + sources[r.IntN(len(sources))] + "\n")
		case 9:
			b.WriteString("cat <<E; " + name() + "\n$(" + name() + ") $" + name() + "\nE\n")
		default:
			if depth < 3 {
				b.WriteString(name() + "() { :\n")
				script(r, b, depth+1)
				b.WriteString("}\n")
			}
		}
	}
}

func TestEveryAnswerEqualsThatOfThePlainIndex(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))

	for round := range 150 {
		files := map[string]string{}

		for _, rel := range []string{"x.sh", "y.sh", "z.sh", "d/x.sh", "d/z.sh"} {
			var b strings.Builder

			script(r, &b, 0)

			files[rel] = b.String()
		}

		h := openHandle(t, files)

		s, err := h.files(context.Background())
		if err != nil || len(s.files) != len(files) {
			t.Fatalf("round %d: %v, %v", round, s, err)
		}

		p := plainIndex{files: s.files}

		for file, f := range s.files {
			for i, m := range f.facts.marks {
				at := spotOf{file, i}
				compare(t, h, p, at, lsp.Position{Path: filepath.Join(h.root, f.rel), Line: int(m.line), Char: int(m.char)})
			}
		}

		if t.Failed() {
			t.Fatalf("round %d: %q", round, files)
		}
	}
}

func compare(t *testing.T, h *Handle, p plainIndex, at spotOf, pos lsp.Position) {
	t.Helper()

	ctx := context.Background()
	where := fmt.Sprintf("%s %s in %s:%d", kindNames[p.mark(at).kind], p.name(at), p.files[at.file].rel, pos.Line+1)

	for name, c := range map[string]struct {
		ask  func(context.Context, lsp.Position) ([]lsp.Location, error)
		want []string
	}{"definition": {h.Definition, p.lines(p.definitions(at))}, "references": {h.References, p.lines(p.references(at))}} {
		locs, err := c.ask(ctx, pos)

		var got []string
		for _, l := range locs {
			got = append(got, fmt.Sprintf("%s:%06d", strings.TrimPrefix(l.Path, h.root+"/"), l.Line))
		}

		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s of %s: %q, %v; want %q", name, where, got, err, c.want)
		}
	}

	var callers, callees []string
	if k := p.mark(at).kind; k == call || k == funcDef {
		callers, callees = p.callers(at), p.callees(at)
	}

	for name, c := range map[string]struct {
		ask  func(context.Context, lsp.Position) ([]lsp.Call, error)
		want []string
	}{"callers": {h.Incoming, callers}, "callees": {h.Outgoing, callees}} {
		list, err := c.ask(ctx, pos)

		var got []string
		for _, l := range list {
			got = append(got, fmt.Sprintf("%s:%06d %s", strings.TrimPrefix(l.Path, h.root+"/"), l.Line, l.Name))
		}

		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s of %s: %q, %v; want %q", name, where, got, err, c.want)
		}
	}
}

// repository returns a handle on the shell files of this repository.
func repository(t *testing.T) *Handle {
	t.Helper()

	root, err := filepath.Abs("../../../../..")
	if err != nil {
		t.Fatal(err)
	}

	git := &fakeGit{}

	for _, dir := range []string{".github/scripts", "development/scripts/test/support", "install"} {
		found, err := filepath.Glob(filepath.Join(root, dir, "*.sh"))
		if err != nil || len(found) == 0 {
			t.Fatalf("%s: %v, %v", dir, found, err)
		}

		for _, name := range found {
			git.files = append(git.files, strings.TrimPrefix(name, root+"/"))
		}
	}

	return NewIndex().Open(git, root, nil)
}

func TestTheScriptsOfThisRepository(t *testing.T) {
	h := repository(t)
	git, _ := h.git.(*fakeGit)

	s, err := h.files(context.Background())
	if err != nil || len(s.files) != len(git.files) {
		t.Fatalf("%d of %d files parse, %v", len(s.files), len(git.files), err)
	}

	for name, want := range map[string]string{
		"cleanup": "fetch_release", "config_check": "configure_missing configure_repair",
	} {
		list, err := h.Incoming(context.Background(), cursor(t, h, "install/install.sh", "\n|"+name+"() {"))

		var got []string
		for _, c := range list {
			got = append(got, c.Name)
		}

		slices.Sort(got)

		if err != nil || strings.Join(got, " ") != want {
			t.Errorf("the callers of %s are %q, %v; want %q", name, got, err, want)
		}
	}
}

// A call is in the references of a definition exactly when that definition is in the definition of the call.
func TestReferencesAreTheInverseOfDefinitions(t *testing.T) {
	h := repository(t)

	s, err := h.files(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	ask := func(method func(context.Context, lsp.Position) ([]lsp.Location, error), f file, line, char int32) map[string]int {
		locs, err := method(context.Background(), lsp.Position{Path: filepath.Join(h.root, f.rel), Line: int(line), Char: int(char)})
		if err != nil {
			t.Fatal(err)
		}

		out := map[string]int{}
		for _, l := range locs {
			out[fmt.Sprintf("%s:%d", l.Path, l.Line)]++
		}

		return out
	}

	type pair struct{ definition, call string }

	forward, backward := map[pair]int{}, map[pair]int{}

	for _, f := range s.files {
		asked := map[string]map[string]int{}

		for _, m := range f.facts.marks {
			if m.kind != call {
				continue
			}

			// All calls of a name in a file have the same definitions.
			name := f.facts.names[m.name]
			if asked[name] == nil {
				asked[name] = ask(h.Definition, f, m.line, m.char)
			}

			for d := range asked[name] {
				forward[pair{d, fmt.Sprintf("%s:%d", filepath.Join(h.root, f.rel), m.line)}]++
			}
		}

		for _, d := range f.facts.symbols {
			if d.fn == none {
				continue
			}

			for c, n := range ask(h.References, f, d.line, d.char) {
				backward[pair{fmt.Sprintf("%s:%d", filepath.Join(h.root, f.rel), d.line), c}] += n
			}
		}
	}

	if len(forward) < 100 {
		t.Errorf("only %d calls with a definition", len(forward))
	}

	for p, n := range forward {
		if backward[p] != n {
			t.Errorf("%s defines %d calls at %s, References gives %d", p.definition, n, p.call, backward[p])
		}

		delete(backward, p)
	}

	for p := range backward {
		t.Errorf("References gives %s for %s, Definition does not", p.call, p.definition)
	}
}
```

**Step 2.** Run `go test ./internal/backend/shell`. Expected: `ok`.

**Step 3.** Show that the comparison bites: in `state.which` change `return nil, true` to `return nil, false`, see `TestEveryAnswerEqualsThatOfThePlainIndex` fail, and restore it; the same with `t.first && at == f.first[id]` in `state.uses` removed.

**Step 4.** Checks: `go vet ./... && golangci-lint run`, `go test -race ./internal/backend/shell`. Commit with the message `Shell index: compare every answer with a plain implementation`.

### Task 11: Hostile files and roots

Files: create `internal/backend/shell/hostile_test.go`, `internal/backend/shell/race_test.go`, `internal/backend/shell/norace_test.go`; change `internal/backend/shell/answer_test.go`.

Consumes: `verified answers`, `extract`, `newState`, `Handle`, `methods`, `cursor`, `places`, `openHandle`. Produces: `raced`, `hostile tests`.

A repository chooses the content of its scripts, and the index runs in the process that serves every session. These tests show that the time grows with the size of the input and not faster, also for the worst inputs of 2 MiB. They compare the time for an input with that for one four times as large: linear work takes about four times as long, quadratic work sixteen times. Under the race detector the inputs are smaller and no times are compared, only the deadline counts.

When a test fails, find the loop that is quadratic and fix it in the code; never raise a limit. The usual causes: a call of `End()` or `Pos()` of a node with children, a walk through the functions around a use, a list of definitions per use, a path that is looked up again for every file.

**Step 1.** Write `internal/backend/shell/race_test.go` and `norace_test.go`:

```go
//go:build race

package shell

// raced says that the race detector runs, which makes everything about ten times slower.
const raced = true
```

```go
//go:build !race

package shell

// raced says that the race detector runs, which makes everything about ten times slower.
const raced = false
```

**Step 2.** Write `internal/backend/shell/hostile_test.go`:

```go
package shell

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// deadline ends the whole run when a test takes too long: work that does not end cannot be stopped.
func deadline(t *testing.T) {
	t.Helper()

	timer := time.AfterFunc(120*time.Second, func() { panic(t.Name() + " takes too long") })
	t.Cleanup(func() { timer.Stop() })
}

// scaled makes an input smaller for the race detector.
func scaled(n int) int {
	if raced {
		return n / 16
	}

	return n
}

// wantLinear runs work for a size and for four times that size. Short times say nothing.
func wantLinear(t *testing.T, size int, work func(size int)) {
	t.Helper()

	took := func(size int) time.Duration {
		start := time.Now()

		work(size)

		return time.Since(start)
	}

	small, large := took(size/4), took(size)
	if raced || large < time.Second {
		return
	}

	if large > 10*small || large > 20*time.Second {
		t.Errorf("%s for the whole input, %s for a quarter of it", large, small)
	}
}

// chained is how many links a chain has: the parser refuses more than 10,000 levels.
const chained = 4900

func chain(front, link, end string) func(size int) string {
	line := front + strings.Repeat(link, chained) + end + "\n"

	return func(size int) string { return strings.Repeat(line, max(size/len(line), 1)) }
}

func repeated(part string) func(size int) string {
	return func(size int) string { return strings.Repeat(part, max(size/len(part), 1)) }
}

func numbered(format string, n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, format, i)
	}

	return b.String()
}

// deepFunctions is a script of functions inside each other; the parser accepts 4,999.
func deepFunctions(depth int, outermost, innermost string) string {
	return "f(){ " + outermost + strings.Repeat("f(){ ", depth-1) + innermost + strings.Repeat("} ", depth) + "\n"
}

func TestHostileFiles(t *testing.T) {
	deadline(t)

	for name, script := range map[string]func(size int) string{
		"subshells":     repeated(strings.Repeat("( ", 3000) + "a" + strings.Repeat(" )", 3000) + "\n"),
		"blocks":        repeated(strings.Repeat("{ ", 3000) + "a; " + strings.Repeat("} ", 3000) + "\n"),
		"substitutions": repeated(strings.Repeat("$(", 3000) + "a" + strings.Repeat(")", 3000) + "\n"),
		"pipes":         chain("", "a|", "a"),
		"lists":         chain("", "a&&", "a"),
		"sums":          chain("echo $((", "1+", "1))"),
		"assignments in a chain": chain("((", "a=", "1))"),
		"signs":         chain("((", "- ", "a))"),
		"time":          chain("", "time ", "a"),
		"negations":     chain("[[ ", "! ", "$a ]]"),
		"functions as bodies": chain("", "f() ", "{ a; }"),
		"one line of calls":   repeated("a;"),
		"one line of names":   func(size int) string { return numbered("a%d;", size/8) },
		"one line of expansions": repeated("$a "),
		"assignments":   repeated("a=1;"),
		"here-documents on one line": func(size int) string {
			return strings.Repeat("a<<E;", size/7) + "\n" + strings.Repeat("E\n", size/7)
		},
		"here-documents inside each other": repeated(strings.Repeat("cat <<E; $(", 1000) + "a" + strings.Repeat(")", 1000) + "\n" + strings.Repeat("E\n", 1000)),
		"wide characters": repeated(": 😀 é $a;"),
		"source":          func(size int) string { return numbered(". d/%d.sh;", size/12) },
		"local variables of the outermost function, declared in the innermost": func(size int) string {
			n := size * 77_000 / (2 << 20)

			return deepFunctions(min(n, scaled(4999)), numbered("local a%d;", n), numbered("export a%d;", n))
		},
		"local variables of the outermost function, used in the innermost": func(size int) string {
			n := size * 77_000 / (2 << 20)

			return deepFunctions(min(n, scaled(4999)), numbered("local a%d;", n), ": "+numbered("$a%d ", n)+"; ")
		},
	} {
		t.Run(name, func(t *testing.T) {
			wantLinear(t, scaled(2<<20), func(size int) {
				f, err := extract(context.Background(), []byte(script(size)))
				if err != nil {
					t.Fatal(err)
				}

				if f.broken || len(f.marks) == 0 {
					t.Error("the file does not parse, so this shows nothing")
				}
			})
		})
	}
}

// The parser itself refuses what is nested deeper, without a stack that overflows.
func TestTooDeepIsBroken(t *testing.T) {
	deadline(t)

	for _, text := range []string{strings.Repeat("(", 1<<20), strings.Repeat("a|", 1<<20) + "a", deepFunctions(5001, "", "a; ")} {
		if f, err := extract(context.Background(), []byte(text)); err != nil || !f.broken {
			t.Errorf("%.20q: %+v, %v; want a broken file", text, f, err)
		}
	}
}

// endReader calls end when the parser has read everything.
type endReader struct {
	io.Reader

	end func()
}

func (r endReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if errors.Is(err, io.EOF) {
		r.end()
	}

	return n, err
}

func TestTheWorkBehindTheParseEndsWithTheContext(t *testing.T) {
	deadline(t)

	h := openHandle(t, map[string]string{"a.sh": deepFunctions(scaled(4999), numbered("local a%d;", scaled(70_000)), numbered("export a%d;", scaled(70_000)))})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	old := reading
	t.Cleanup(func() { reading = old })

	reading = func(ctx context.Context, text []byte) io.Reader { return endReader{old(ctx, text), cancel} }

	if _, err := h.DocumentSymbols(ctx, filepath.Join(h.root, "a.sh")); !errors.Is(err, context.Canceled) || len(places)+len(large) != 0 {
		t.Errorf("%v, %d places taken; want the error of the context", err, len(places)+len(large))
	}

	reading = old

	if got, err := symbols(t, h, "a.sh"); err != nil || len(got) == 0 {
		t.Errorf("the next call: %d symbols, %v", len(got), err)
	}
}

// loaded returns a handle whose files are these, without a file system.
func loaded(t *testing.T, texts map[string]string) *Handle {
	t.Helper()

	var files []file

	for _, rel := range slices.Sorted(maps.Keys(texts)) {
		f, err := extract(context.Background(), []byte(texts[rel]))
		if err != nil || f.broken {
			t.Fatalf("%s is not in the index: %v", rel, err)
		}

		files = append(files, file{rel: rel, facts: f})
	}

	h := NewIndex().Open(&fakeGit{}, "/root", nil)

	s, err := newState(context.Background(), h.root, files)
	if err != nil {
		t.Fatal(err)
	}

	h.state = s

	return h
}

func TestHostileRoots(t *testing.T) {
	deadline(t)

	// Each root names the file and the place where all four methods are asked.
	for name, c := range map[string]struct {
		size  int
		files func(size int) map[string]string
		rel   string
		names []string // marks of the file whose places are asked
	}{
		"one name that every file defines and uses": {8000, func(size int) map[string]string {
			files := map[string]string{}
			for i := range size {
				files[fmt.Sprintf("%05d.sh", i)] = "f() { f; : $X; }\nX=1\nf\n: $X\n"
			}

			return files
		}, "00000.sh", []string{"f", "X"}},
		"files that all read each other": {8000, func(size int) map[string]string {
			files, all := map[string]string{"z.sh": "f() { :; }\nX=1"}, numbered(". %d.sh\n", 65)
			for i := range size {
				files[fmt.Sprintf("%04d/%d.sh", i/65, i%65)] = all + "g() { f; }\n: $X"
			}

			return files
		}, "0000/0.sh", []string{"f", "X", "g"}},
		"functions inside each other": {4999, func(size int) map[string]string {
			return map[string]string{"a.sh": "f() { local x; " + strings.Repeat("f() { : $x; f; ", size-1) + strings.Repeat("} ", size)}
		}, "a.sh", []string{"f", "x"}},
		"a function with calls to 100,000 names": {100_000, func(size int) map[string]string {
			return map[string]string{"a.sh": "main() {\n" + numbered("c%d\n", size) + "}\n", "b.sh": numbered("c%d() { :; }\n", size*2/5)}
		}, "a.sh", []string{"main", "c0"}},
	} {
		t.Run(name, func(t *testing.T) {
			wantLinear(t, scaled(c.size), func(size int) {
				h := loaded(t, c.files(size))
				f := h.state.files[h.state.index[c.rel]].facts

				for _, wanted := range c.names {
					id, _ := f.id(wanted)
					at := slices.IndexFunc(f.marks, func(m mark) bool { return m.name == id })
					pos := position(h, c.rel, f.marks[at])

					for method, ask := range methods(h) {
						if _, err := ask(context.Background(), pos); err != nil {
							t.Errorf("%s of %s: %v", method, wanted, err)
						}
					}
				}
			})
		})
	}
}

// The end of the context ends an answer soon, whatever the root.
func TestAnAnswerOverAHostileRootEndsWithTheContext(t *testing.T) {
	deadline(t)

	files, all := map[string]string{"z.sh": "f() { :; }"}, numbered(". %d.sh\n", 65)
	for i := range scaled(8000) {
		files[fmt.Sprintf("%04d/%d.sh", i/65, i%65)] = all + "f"
	}

	h := loaded(t, files)
	pos := position(h, "z.sh", h.state.files[h.state.index["z.sh"]].facts.marks[0])

	for _, looks := range []int{0, 1, 2, 5} {
		for name, ask := range methods(h) {
			ctx := countdownFrom(looks)
			if n, err := ask(ctx, pos); err == nil && looks == 0 || err != nil && (n != 0 || !errors.Is(err, context.Canceled)) {
				t.Errorf("%s after %d looks: %d results, %v", name, looks, n, err)
			}
		}
	}
}
```

`position` is a helper in `answer_test.go`, in front of `TestThePlacesInOneFileShareItsPath` and its comment:

```go
// position returns the place of a mark.
func position(h *Handle, rel string, m mark) lsp.Position {
	return lsp.Position{Path: filepath.Join(h.root, rel), Line: int(m.line), Char: int(m.char)}
}
```

A row of `TestHostileFiles` that reports a file that does not parse needs less nesting for the parser; lower its depth until it parses, not below 1,000.

**Step 3.** Run `go test -v ./internal/backend/shell -run 'Hostile|TooDeep|BehindTheParse'` and look at the times. Expected: `ok`. The time that `go test -v` prints for a row covers both sizes together, the whole input and a quarter of it, and making them; no row takes more than about four seconds.

**Step 4.** Show that the tests bite: write `_ = node.End()` for a moment in front of the `switch` in `visit`, run `go test ./internal/backend/shell -run TestHostileFiles`, see rows about chains fail (`functions as bodies` and `time` first; end the run when it takes longer than two minutes), and remove the line.

**Step 5.** Checks: `go vet ./... && golangci-lint run`, `go test ./internal/backend/shell`, `go test -race ./internal/backend/shell`; the run with the race detector must stay below five minutes: when it does not, raise the divisor in `scaled`. Commit with the message `Shell index: tests with hostile files and roots`.

### Task 12: Real repositories and a watch on C3 files

Files: create `internal/backend/shell/repo_test.go`.

Consumes: `hostile tests`, `Handle.Definition`, `Handle.References`, `put`, `cursor`, `locations`, `wantFiles`, `symbols`, `settled`. Produces: `verified index`.

**Step 1.** Write `internal/backend/shell/repo_test.go`:

```go
package shell

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"MOD/internal/dataclass"
	"MOD/internal/gittest"
	"MOD/internal/projcfg"
)

func repo(t *testing.T, files map[string]string) *Handle {
	t.Helper()
	gittest.Isolate(t)

	dir := gittest.Repo(t)
	for name, content := range files {
		put(t, dir, name, content)
	}

	return NewIndex().Open(projcfg.ExecGit{Bin: "git"}, dir, nil)
}

func TestWhichFilesOfARepositoryAreInTheIndex(t *testing.T) {
	h := repo(t, map[string]string{
		".gitignore": "ignored.sh\nout/\n", ".ignore": "hidden-by-ignore.sh\n", ".rgignore": "hidden-by-rg.sh\n",
		"a.sh": "a", "ignored.sh": "a", "out/x.sh": "a", "hidden-by-ignore.sh": "a", "hidden-by-rg.sh": "a", ".github/ci.sh": "a", ".env.sh": "a",
		"f.sh": "base", "gone.sh": "a",
	})
	root := h.root
	git := func(args ...string) { gittest.Run(t, root, args...) }

	// A submodule and a nested repository belong to another project.
	for _, sub := range []string{"sub", "nested"} {
		git("init", "-q", filepath.Join(root, sub))
		put(t, root, sub+"/s.sh", "a")
		gittest.CommitAll(t, filepath.Join(root, sub), "x")

		if sub == "sub" {
			gittest.CommitAll(t, root, "base")
		}
	}

	git("tag", "base")
	git("checkout", "-q", "-b", "other")
	put(t, root, "f.sh", "theirs")
	git("commit", "-q", "-a", "-m", "theirs")
	git("checkout", "-q", "main")
	put(t, root, "f.sh", "ours")
	git("commit", "-q", "-a", "-m", "ours")
	git("read-tree", "-m", "base", "main", "other")
	put(t, root, "new.sh", "a")

	if err := os.Remove(filepath.Join(root, "gone.sh")); err != nil {
		t.Fatal(err)
	}

	wantFiles(t, h, ".env.sh", ".github/ci.sh", "a.sh", "f.sh", "hidden-by-ignore.sh", "hidden-by-rg.sh", "new.sh")

	// Named files are read although the list does not hold them.
	for _, rel := range []string{"ignored.sh", "sub/s.sh"} {
		if _, err := symbols(t, h, rel); err != nil {
			t.Errorf("%s: %v", rel, err)
		}
	}
}

// watchOpens reports which of the files were opened since its last call.
func watchOpens(t *testing.T, files ...string) (opened func() []string) {
	t.Helper()

	fd, err := syscall.InotifyInit1(syscall.IN_NONBLOCK | syscall.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = syscall.Close(fd) })

	watched := map[uint32]string{}

	for _, file := range files {
		watch, err := syscall.InotifyAddWatch(fd, file, syscall.IN_OPEN)
		if err != nil {
			t.Fatal(err)
		}

		watched[uint32(watch)] = filepath.Base(file)
	}

	return func() []string {
		t.Helper()

		out, buf := []string{}, make([]byte, 64<<10)

		for {
			n, err := syscall.Read(fd, buf)

			switch {
			case errors.Is(err, syscall.EINTR):
				continue
			case errors.Is(err, syscall.EAGAIN):
				slices.Sort(out)

				return slices.Compact(out)
			case err != nil:
				t.Fatal(err)
			}

			// An event is four numbers of 4 bytes (watch, mask, cookie, length of the name) and the name.
			for at := 0; at < n; at += 16 + int(binary.NativeEndian.Uint32(buf[at+12:])) {
				out = append(out, watched[binary.NativeEndian.Uint32(buf[at:])])
			}
		}
	}
}

// secrets is what the lenses set for a C3 pattern.
func secrets(pattern string) Exclude {
	return func(ctx context.Context, rel string) bool {
		class, _ := dataclass.Rules{C3: []string{pattern}}.OfUntil(rel, func() bool { return ctx.Err() != nil })

		return class == dataclass.C3
	}
}

func TestNoC3FileIsOpened(t *testing.T) {
	h := repo(t, map[string]string{
		"a.sh": ". secrets/key.sh\n. ./link.sh\n. dir/key.sh\nf\n", "b.sh": "f() { :; }", "secrets/key.sh": "f() { :; }\na", "d/key.sh": "f() { :; }",
	})

	for link, to := range map[string]string{"link.sh": "secrets/key.sh", "dir": "secrets"} {
		if err := os.Symlink(to, filepath.Join(h.root, link)); err != nil {
			t.Fatal(err)
		}
	}

	gittest.CommitAll(t, h.root, "init")

	// git still lists d/key.sh, whose directory leads to the C3 one now.
	if err := errors.Join(os.RemoveAll(filepath.Join(h.root, "d")), os.Symlink("secrets", filepath.Join(h.root, "d"))); err != nil {
		t.Fatal(err)
	}

	opened := watchOpens(t, filepath.Join(h.root, "a.sh"), filepath.Join(h.root, "secrets", "key.sh"))
	h.exclude = secrets("**/secrets")

	wantDefinition(t, h, "a.sh", "\n|f", "b.sh:1")

	if got := opened(); !slices.Equal(got, []string{"a.sh"}) {
		t.Errorf("opened %q, want a.sh only", got)
	}

	for _, rel := range []string{"secrets/key.sh", "link.sh", "dir/key.sh", "d/key.sh"} {
		_, err := symbols(t, h, rel)
		wantError(t, err, "cannot read "+rel+" for the shell index")
	}

	if got := opened(); len(got) != 0 {
		t.Errorf("opened %q", got)
	}
}

// Two sessions can have different patterns for one root.
func TestFactsOfOneSessionDoNotReachAnother(t *testing.T) {
	settled(t)

	h := repo(t, map[string]string{"a.sh": "f", "b.sh": "f() { :; }", "secrets/key.sh": "f() { :; }\nf"})

	wantDefinition(t, h, "a.sh", "|f", "b.sh:1 secrets/key.sh:1")

	opened := watchOpens(t, filepath.Join(h.root, "secrets", "key.sh"))
	other := h.x.Open(h.git, h.root, secrets("secrets"))

	wantDefinition(t, other, "a.sh", "|f", "b.sh:1")
	wantReferences(t, other, "b.sh", "|f", "a.sh:1")

	if got := opened(); len(got) != 0 {
		t.Errorf("opened %q", got)
	}
}

func TestADeletedAndANewFile(t *testing.T) {
	settled(t)

	h := repo(t, map[string]string{"a.sh": "f", "b.sh": "f() { :; }"})
	wantDefinition(t, h, "a.sh", "|f", "b.sh:1")

	if err := os.Remove(filepath.Join(h.root, "b.sh")); err != nil {
		t.Fatal(err)
	}

	put(t, h.root, "c.sh", "f() { :; }")

	wantDefinition(t, h, "a.sh", "|f", "b.sh:1") // one state for the whole handle
	wantDefinition(t, h.x.Open(h.git, h.root, nil), "a.sh", "|f", "c.sh:1")
}

func TestGitErrorsAreNamed(t *testing.T) {
	h := repo(t, map[string]string{"a.sh": "f"})
	h.git = projcfg.ExecGit{Bin: "/nonexistent/git"}

	_, err := h.Definition(context.Background(), cursor(t, h, "a.sh", "|f"))

	var own *Error
	if !errors.As(err, &own) || !strings.HasPrefix(own.Error(), "git ls-files: ") {
		t.Errorf("err = %v, want the text of the listing", err)
	}
}
```

**Step 2.** Run `go test -race ./internal/backend/shell -run 'Repository|C3|Session|Deleted|GitErrors'`. Expected: `ok`. These tests check code that exists; when one fails, the code is wrong.

**Step 3.** Show that the watch bites: remove `syscall.O_NOFOLLOW` from `dirFlags` and `fileFlags` in `internal/nofollow/nofollow.go`, run `go test ./internal/backend/shell -run NoC3File`, see it fail, and restore the lines.

**Step 4.** Checks: `go vet ./... && golangci-lint run`, `go test -race ./internal/backend/shell`. Commit with the message `Shell index: tests with real repositories and a watch on C3 files`.

### Task 13: The lenses use the index

Files: change `internal/lens/lang.go`, `internal/lens/languages.go`, `internal/lens/diff.go`, `internal/lens/lang_test.go`, `internal/anchor/anchor.go`, `internal/anchor/anchor_test.go`, `internal/daemon/server.go`, `internal/daemon/server_test.go`; create `internal/daemon/explore_shell_test.go`.

Consumes: `verified index`, `NewIndex`, `Index.Open`, `Handle`, `Exclude`, `Git`, `Error`, `Handle.Definition`, `Handle.References`, `Handle.Incoming`, `Handle.Outgoing`, `Handle.Implementation`, `Handle.DocumentSymbols`. Produces: `lens.Servers`, `Provider.Acquire with exclude`, `secretFiles`, `toFallback`.

**Step 1.** Tests first.

- `internal/lens/lang_test.go`: import `MOD/internal/backend/shell`. The three fakes take the fourth parameter: `fakeProvider.Acquire(_ context.Context, lang lsp.Language, _ string, exclude shell.Exclude)`, `lateProvider.Acquire(context.Context, lsp.Language, string, shell.Exclude)` and `slowProvider.Acquire(ctx context.Context, _ lsp.Language, _ string, _ shell.Exclude)`. `fakeProvider` gets the field `exclude shell.Exclude // of the last request` and sets it. `TestShellHasNoCallHierarchy` becomes

  ```go
  func TestShellHasNoImplementations(t *testing.T) {
  	root := t.TempDir()
  	if err := os.WriteFile(filepath.Join(root, "a.sh"), []byte("run\n"), 0o600); err != nil {
  		t.Fatal(err)
  	}

  	got, _ := langEnv(&fakeSearch{}, &fakeProvider{lang: &fakeLanguage{}}).Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindImplementations, Query: "q", At: &api.Pos{Path: "a.sh", Line: 1}})
  	if got.Status != api.LensError || !slices.Equal(got.Gaps, []string{"language server unavailable: the shell index cannot answer implementations"}) {
  		t.Errorf("result %+v", got)
  	}
  }

  // shellGit lists the files of a test.
  type shellGit struct{ files []string }

  func (g shellGit) Listing(context.Context, string) (files, repos []string, err error) {
  	return g.files, nil, nil
  }

  // shellEnv returns an Env with the real index and no pool, and a root with the files.
  func shellEnv(t *testing.T, search *fakeSearch, files map[string]string) (*Env, string) {
  	t.Helper()

  	root, git := t.TempDir(), shellGit{}

  	for name, content := range files {
  		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
  			t.Fatal(err)
  		}

  		git.files = append(git.files, name)
  	}

  	return langEnv(search, Servers{Shell: shell.NewIndex(), Git: git}), root
  }

  func TestShellFilesAreAnsweredByTheIndex(t *testing.T) {
  	env, root := shellEnv(t, &fakeSearch{}, map[string]string{"a.sh": "f() { :; }\nmain() { f; }\nf\n", "b.sh": "x=1\n"})
  	at := &api.Pos{Path: "a.sh", Line: 1}

  	for kind, want := range map[api.Kind][]string{
  		api.KindOutline:    {"f a.sh:1 symbol", "main a.sh:2 symbol"},
  		api.KindDefinition: {" a.sh:1 definition"},
  		api.KindReferences: {" a.sh:2 reference", " a.sh:3 reference"},
  		api.KindCallers:    {"a.sh a.sh:1 caller", "main a.sh:2 caller"},
  	} {
  		got, st := env.Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: kind, Query: "q", At: at})

  		var places []string
  		for _, ev := range got.Evidence {
  			places = append(places, fmt.Sprintf("%s %s:%d %s", ev.Symbol, ev.Path, ev.Line, ev.Role))

  			if ev.Via != "lsp" {
  				t.Errorf("%s: %+v, want it via lsp", kind, ev)
  			}
  		}

  		if got.Status != api.LensResolved || !slices.Equal(places, want) || !slices.Equal(got.Backends, []string{"lsp"}) || !st.LSP || st.Cold {
  			t.Errorf("%s: %q, result %+v, stats %+v; want %q and a warm server", kind, places, got, st, want)
  		}
  	}

  	got, _ := env.Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindCallees, Query: "q", At: &api.Pos{Path: "a.sh", Line: 2}})
  	if got.Status != api.LensResolved || len(got.Evidence) != 1 || got.Evidence[0].Symbol != "f" || got.Evidence[0].Role != "callee" {
  		t.Errorf("callees: %+v", got)
  	}
  }

  // An error of the index says that it has no answer: something else answers. Any other error stays one.
  func TestAnErrorOfTheIndexLeadsToTheFallback(t *testing.T) {
  	files := map[string]string{"a.sh": "f() {\n  :\n}\nif\n"}
  	env, root := shellEnv(t, &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "a.sh", Line: 1}}, Total: 1}}, files)

  	const gap = "language server unavailable: shell syntax error in a.sh; showing "

  	for kind, showing := range map[api.Kind]string{api.KindDefinition: "text matches", api.KindReferences: "text matches", api.KindOutline: "declaration lines"} {
  		got, _ := env.Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: kind, Query: "q", Symbol: "f", At: &api.Pos{Path: "a.sh", Line: 1}})

  		if got.Status != api.LensPartial || len(got.Evidence) != 1 || got.Evidence[0].Line != 1 || !slices.Equal(got.Gaps, []string{gap + showing}) || slices.Contains(got.Backends, "lsp") {
  			t.Errorf("%s: %+v, want the gap %q", kind, got, gap+showing)
  		}
  	}

  	// Callers go on to the code graph.
  	graph := &fakeGraph{res: cbm.Result{Total: 1, Hits: []cbm.Hit{{Name: "main", Path: abs(root, "a.sh"), Line: 7, Hop: 1}}}}
  	env.Graph = graph

  	got, _ := env.Run(context.Background(), langParams(root), api.Lens{ID: "l", Kind: api.KindCallers, Query: "q", Symbol: "f", At: &api.Pos{Path: "a.sh", Line: 1}})
  	if len(graph.reqs) != 1 || len(got.Evidence) != 1 || got.Evidence[0].Via != "cbm" || !strings.Contains(strings.Join(got.Gaps, " "), "shell syntax error in a.sh") {
  		t.Errorf("callers: %+v after %d questions to the graph", got, len(graph.reqs))
  	}
  }

  func TestTheC3PatternsReachTheProvider(t *testing.T) {
  	root := t.TempDir()
  	if err := os.WriteFile(filepath.Join(root, "a.sh"), []byte("run\n"), 0o600); err != nil {
  		t.Fatal(err)
  	}

  	l := api.Lens{ID: "l", Kind: api.KindOutline, At: &api.Pos{Path: "a.sh", Line: 1}}
  	prov := &fakeProvider{lang: &fakeLanguage{}}

  	langEnv(&fakeSearch{}, prov).Run(context.Background(), langParams(root), l)

  	if prov.exclude != nil {
  		t.Error("exclude is set without a pattern")
  	}

  	over, cancel := context.WithCancel(context.Background())
  	cancel()

  	check := func(ctx context.Context, how string) {
  		t.Helper()

  		if prov.exclude == nil {
  			t.Fatalf("%s: no exclude", how)
  		}

  		for rel, want := range map[string]bool{"secrets/a.sh": true, "x/key.pem": true, "a.sh": false} {
  			if got := prov.exclude(ctx, rel); got != want {
  				t.Errorf("%s: exclude(%s) = %v", how, rel, got)
  			}
  		}

  		if !prov.exclude(over, "a.sh") {
  			t.Errorf("%s: a file is allowed although the context is over", how)
  		}
  	}

  	langEnv(&fakeSearch{}, prov).Run(context.Background(), classParams(root), l)
  	check(context.Background(), "a lens")

  	prov.exclude = nil
  	res, st := emptyResult("l", api.KindImpact), Stats{}
  	langEnv(&fakeSearch{}, prov).changedSymbols(context.Background(), classParams(root), []projcfg.ChangedFile{whole("a.sh")}, &res, &st)
  	check(context.Background(), "changed symbols")
  }
  ```

  The imports `MOD/internal/backend/cbm` and `MOD/internal/projcfg` come.
- `internal/anchor/anchor_test.go`:

  ```go
  // In a shell file the dollar in front of a name is no part of it; in TypeScript it is.
  func TestADollarInFrontOfAName(t *testing.T) {
  	root := repo(t, map[string]string{"a.sh": "echo \"$MY_VERSION $VERSION\"\n", "a.ts": "f($VERSION);\n"})

  	for file, want := range map[string]int{"a.sh": 19, "a.ts": 0} {
  		got, _, err := (&Resolver{}).Resolve(context.Background(), root, api.Lens{Kind: api.KindDefinition, Symbol: "VERSION", At: &api.Pos{Path: file, Line: 1}})
  		if err != nil || got.Char != want {
  			t.Errorf("%s: %+v, %v; want column %d", file, got, err, want)
  		}
  	}

  	// The same for a hit of the text search.
  	for file, found := range map[string]bool{"a.sh": true, "a.ts": false} {
  		hits := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: file, Line: 1}}, Total: 1}}

  		got, _, err := (&Resolver{Search: hits}).Resolve(context.Background(), root, api.Lens{Kind: api.KindDefinition, Symbol: "VERSION"})
  		if (err == nil) != found || found && got.Char != 19 {
  			t.Errorf("%s: %+v, %v; want it found: %v", file, got, err, found)
  		}
  	}
  }
  ```

- `internal/daemon/explore_shell_test.go`:

  ```go
  package daemon

  import (
  	"path/filepath"
  	"reflect"
  	"testing"

  	"MOD/internal/api"
  	"MOD/internal/gittest"
  )

  // Shell files need no server process: npx is missing here.
  func TestShellFilesAreAnsweredWithoutAServer(t *testing.T) {
  	repo := repoWithCommit(t)
  	writeFile(t, filepath.Join(repo, "lib.sh"), "check() { :; }\n")
  	writeFile(t, filepath.Join(repo, "main.sh"), ". ./lib.sh\nrun() {\n  check\n}\nrun\n")
  	gittest.CommitAll(t, repo, "shell")

  	in := start(t, "[explore.bin]\nnpx = \"/nonexistent/npx\"\n")
  	at := &api.Pos{Path: "main.sh", Line: 3}

  	out := exploreOK(t, in, request(repo, "",
  		api.Lens{ID: "outline", Kind: api.KindOutline, Query: "q", At: &api.Pos{Path: "main.sh", Line: 1}},
  		api.Lens{ID: "definition", Kind: api.KindDefinition, Query: "q", At: at},
  		api.Lens{ID: "callers", Kind: api.KindCallers, Query: "q", At: at}))

  	want := []api.Evidence{
  		{Path: "main.sh", Line: 2, EndLine: 4, Symbol: "run", Role: "symbol", Via: "lsp"},
  		{Path: "lib.sh", Line: 1, Role: "definition", Via: "lsp"},
  		{Path: "main.sh", Line: 2, Symbol: "run", Role: "caller", Via: "lsp", Hop: 1},
  	}

  	for i, l := range out.Lenses {
  		if l.Status != api.LensResolved || !reflect.DeepEqual(l.Evidence, want[i:i+1]) {
  			t.Errorf("%s: %+v, want %+v", l.ID, l, want[i])
  		}
  	}

  	if !out.Daemon.Warm {
  		t.Error("the first call is not warm")
  	}

  	var status api.Status

  	in.get(t, "/v1/status", nil, &status)

  	if status.LSPStarts != 0 || len(status.LSP) != 0 {
  		t.Errorf("%d starts, servers %+v; want none", status.LSPStarts, status.LSP)
  	}
  }
  ```

- `internal/daemon/server_test.go`: at the end of `TestReloadKeepsTheSearchSlots` add

  ```go
  old, _ := before.lenses.LSP.(lens.Servers)
  if servers, ok := after.lenses.LSP.(lens.Servers); !ok || servers.Shell == nil || servers.Shell != old.Shell || servers.Shell != d.shell {
  	t.Errorf("the reload did not keep the shell index: %+v, before %+v", servers, old)
  }
  ```

  and import `MOD/internal/lens` when it is missing.

**Step 2.** Run `go vet ./internal/lens ./internal/daemon` and `go test ./internal/anchor`. Expected: `undefined: Servers`, and `TestADollarInFrontOfAName` fails for `a.sh`: column 0 instead of 19, and the symbol is not found.

**Step 3.** `internal/lens/lang.go`: import `MOD/internal/backend/shell`. From the comment of `Provider` to the end of the method of `PoolProvider` the text becomes

```go
// Provider hands out the language server of a language and root. release must be called when the lens is done;
// warm is false if the server had to be started for this request. exclude names the files that must not be
// opened, nil for none: the shell index keeps to it, a server process reads the project itself.
type Provider interface {
	Acquire(ctx context.Context, lang lsp.Language, root string, exclude shell.Exclude) (srv Server, release func(), warm bool, err error)
}

// Servers hands out the shell index for shell files and a server of the pool for the others.
type Servers struct {
	Pool  *lsp.Pool
	Shell *shell.Index
	Git   shell.Git
}

// Acquire implements Provider.
func (s Servers) Acquire(ctx context.Context, lang lsp.Language, root string, exclude shell.Exclude) (Server, func(), bool, error) {
	if lang == lsp.Shell {
		return s.Shell.Open(s.Git, root, exclude), func() {}, true, nil
	}

	l, warm, err := s.Pool.Acquire(ctx, lang, root)
	if err != nil {
		return nil, nil, false, err
	}

	return l.Client, l.Release, warm, nil
}
```

In `runLanguage` the first line becomes `langs := &languages{prov: e.LSP, root: p.Root, exclude: secretFiles(p.Classes)}`. In `runLanguage` and in `outline` the condition `errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil` becomes `toFallback(ctx, err)`. Behind `fresh` add

```go
// toFallback reports whether something else answers after an error of a server: its time was up and the lens
// still has some, or it is the shell index, which says so when it has no answer.
func toFallback(ctx context.Context, err error) bool {
	if _, ok := errors.AsType[*shell.Error](err); ok {
		return true
	}

	return errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil
}
```

**Step 4.** `internal/lens/languages.go`: `languages` gets the field `exclude shell.Exclude // of the C3 patterns of the call, nil without one` behind `root`, and `server` calls `m.prov.Acquire(ctx, lang, m.root, m.exclude)`. The body and comment of `unsupported` become

```go
// unsupported says why no server of path can answer kind, nil when one can.
func unsupported(path string, kind api.Kind) error {
	if lang, _ := lsp.LanguageOf(path); lang == lsp.Shell && kind == api.KindImplementations {
		return fmt.Errorf("the shell index cannot answer %s", kind)
	}

	return nil
}
```

and behind it comes

```go
// secretFiles names the C3 files of a call, nil without a pattern. A project can add patterns without trust:
// once the context is over, every file counts as C3.
func secretFiles(classes dataclass.Rules) shell.Exclude {
	if len(classes.C3) == 0 {
		return nil
	}

	rules := dataclass.Rules{C3: classes.C3}

	return func(ctx context.Context, rel string) bool {
		class, _ := rules.OfUntil(rel, func() bool { return ctx.Err() != nil })

		return class == dataclass.C3
	}
}
```

with the imports `MOD/internal/backend/shell` and `MOD/internal/dataclass`.

**Step 5.** `internal/lens/diff.go`: in `changedSymbols` the first line becomes `langs := &languages{prov: e.LSP, root: p.Root, exclude: secretFiles(p.Classes)}`. In the comment of `enclosing` `The first containing symbol\n// of depth 0 wins, because the shell server lists local variables at depth 0 too. From there it` becomes `The first containing symbol\n// of depth 0 wins, because a server can list local variables at depth 0 too. From there it`.

**Step 6.** `internal/anchor/anchor.go`: `wordIndex` and `isWordByte` become

```go
// wordIndex returns the byte offset of name as a whole word in a line of the file rel, or -1. In a shell file
// the dollar in front of a name is no part of it.
func wordIndex(rel, line, name string) int {
	lang, _ := lsp.LanguageOf(rel)
	inWord := func(b byte) bool { return isWordByte(b) || b == '$' && lang != lsp.Shell }

	for from := 0; ; {
		i := strings.Index(line[from:], name)
		if i < 0 {
			return -1
		}

		i += from
		end := i + len(name)

		if (i == 0 || !inWord(line[i-1])) && (end == len(line) || !inWord(line[end])) {
			return i
		}

		from = i + 1
	}
}

func isWordByte(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= 0x80
}
```

Its callers pass the file first: in `fromPosition` `wordIndex(at.Path, line, name)` twice, in `fromSymbol` `wordIndex(h.Path, text, name)` and `wordIndex(c.rel, c.text, name)`.

**Step 7.** `internal/daemon/server.go`: import `MOD/internal/backend/shell`. `Daemon` gets behind `pool` the field

```go
// shell answers for shell files; it lives here so that a reload keeps its facts.
shell *shell.Index
```

`newLoadedConfig` takes `index *shell.Index` behind `pool *lsp.Pool`, both calls pass `d.shell` there, and `LSP: lens.PoolProvider{Pool: pool},` becomes `LSP: lens.Servers{Pool: pool, Shell: index, Git: git},`. In `New` the literal of `Daemon` gets `shell: shell.NewIndex()`.

**Step 8.** Run `go test ./internal/lens ./internal/anchor ./internal/daemon`. Expected: `ok` three times.

**Step 9.** Checks: `go vet ./... && golangci-lint run`, `go test ./...`, `go test -race -skip TestMapRangesIsLinearInTheLines ./internal/lens ./internal/anchor ./internal/daemon`; at the top of the checkout `git grep -n PoolProvider -- services` prints nothing. Commit with the message `Explore: shell files are answered by the index in the daemon, with callers and callees`.

### Task 14: The shell server and its key are gone

Files: change `internal/config/schema.go`, `internal/config/config_test.go`, `internal/backend/lsp/language.go`, `internal/backend/lsp/language_test.go`, `internal/backend/lsp/client.go`, `internal/backend/lsp/watch.go`, `internal/backend/lsp/watch_test.go`, `internal/backend/lsp/unsent_test.go`, `internal/daemon/langserver.go`, `internal/daemon/langserver_test.go`, `internal/doctor/doctor_test.go`, `internal/api/api.go`, `cmd/aidevassist/lsp_test.go`, and `install/test/install.bats` at the top of the checkout.

Consumes: `lens.Servers`. Produces: `no shell server`.

**Step 1.** Tests first.

- `internal/config/config_test.go`:

  ```go
  // The shell index replaced the server that this key named.
  func TestTheKeyOfTheShellServerIsUnknown(t *testing.T) {
  	if _, ok := Lookup("explore.lsp.shell.package"); ok {
  		t.Error("explore.lsp.shell.package is still a key")
  	}

  	path := filepath.Join(t.TempDir(), "config.toml")
  	if err := os.WriteFile(path, []byte("[explore.lsp.shell]\npackage = \"x\"\n"), 0o600); err != nil {
  		t.Fatal(err)
  	}

  	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "unknown key") {
  		t.Errorf("Load = %v, want an unknown key", err)
  	}
  }
  ```

- `internal/backend/lsp/language_test.go`:

  ```go
  // Shell files have a language but no server process.
  func TestLanguagesWithAServer(t *testing.T) {
  	if got := Languages(); !slices.Equal(got, []Language{TypeScript, Go}) {
  		t.Errorf("Languages = %v", got)
  	}
  }
  ```

  (the import `slices` comes).
- `internal/backend/lsp/watch_test.go`: `TestChangedFilesAreOpenedForAServerWithoutFileEvents` with its comment goes. `changedTree` loses the parameter `mutate` and the `if` that calls it; its call becomes `changedTree(t)`.
- `internal/backend/lsp/unsent_test.go`: `TestAChangedFileThatWasNotOpenedIsOpenedByTheNextRefresh` with its comment goes. `watchedClient` loses the parameter `openChanged` and the entry `OpenChanged: openChanged,`; its call becomes `watchedClient(t, "a.ts", "b.ts", "gone.ts")`.
- `internal/daemon/langserver_test.go`: the two rows `shell` and `shell version` go, and in `custom` the end `\n[explore.lsp.shell]\npackage = \"bash-language-server@4\"\n"` becomes `\n"`.
- `internal/doctor/doctor_test.go`: in `TestRunWithoutDaemon` the line `find(t, r, "lsp.shell")` goes, and the last condition gets `|| c.Name == "lsp.shell"`; in `TestLanguageServerCache` `lsp.Shell`, `"lsp.shell"` and `--package=bash-language-server@5 ` become `lsp.TypeScript`, `"lsp.typescript"` and `--package=typescript@7 `; in `TestLanguageServerCacheDetails` the cold case takes `lsp.TypeScript` and `Check{"lsp.typescript", Warn, coldNPX}`; in `TestServerCacheChecksShareOneLimit` the list becomes `[]string{"lsp.typescript", "lsp.go"}`; in `TestBareBinaryNameIsAWarning` `lsp.Shell` becomes `lsp.TypeScript`.
- `cmd/aidevassist/lsp_test.go`: in `TestLSPWarmRunsTheLanguageServerThroughNPX` `want` becomes `[]string{"--yes", "--package=typescript@7", "--", "tsc", "--version"}`, and behind the check of the arguments comes

  ```go
  if strings.HasPrefix(stdout, "shell") || strings.Contains(stdout, "\nshell") {
  	t.Errorf("stdout = %q, want no line for shell", stdout)
  }
  ```

  In `TestLSPWarmBuildsTheGoServerAndGoesOnAfterAFailure` the count of `failed` becomes `1` and the text `want both npx servers failed` becomes `want the npx server failed`.
- `install/test/install.bats`: behind the test about the keys of the former `rg` process add

  ```bash
  @test "repair: an upgrade removes the key of the former shell language server" {
    seed_invalid explore.lsp.shell.package 'unknown key'
    install
    [ "$status" -eq 3 ]
    [[ "$output" == *"invalid configuration keys: explore.lsp.shell.package (run the installer"* ]]
    [ "$(calls_of '^config unset')" -eq 0 ]
    install --yes
    [ "$status" -eq 0 ]
    grep -qxF '  removed explore.lsp.shell.package' <<<"$output"
    step config updated
  }
  ```

**Step 2.** Run `go vet ./internal/backend/lsp` and `go test ./internal/config ./internal/backend/lsp ./internal/doctor ./cmd/aidevassist`. Expected: `TestTheKeyOfTheShellServerIsUnknown`, `TestLanguagesWithAServer`, `TestRunWithoutDaemon`, `TestServerCacheChecksShareOneLimit` and the two tests of `lsp warm` fail. `bats install/test -f 'former shell language server'` passes already: the installer needs no change.

**Step 3.** Implement.

- `internal/config/schema.go`: the line of `explore.lsp.shell.package` goes.
- `internal/backend/lsp/language.go`: the comment and body of `Languages` become

  ```go
  // Languages lists the languages with a server process, in the order `aidevassist lsp warm` prepares them.
  // Shell files are answered by the index in internal/backend/shell.
  func Languages() []Language { return []Language{TypeScript, Go} }
  ```

  The comment of `Language` becomes `// Language names what reads a file: a language server the daemon can run, or for Shell the index in the\n// daemon. A server reads every file it is given as its own language and answers nonsense for others, so a\n// file only goes to the server of its language.`
- `internal/backend/lsp/client.go`: the field `OpenChanged` of `Spec` and its comment go.
- `internal/backend/lsp/watch.go`: in `report` `case c.spec.OpenChanged || c.isOpen(path):` becomes `case c.isOpen(path):`, the block `if c.spec.OpenChanged { return told }` goes, and the comment becomes `// report brings open documents up to date and sends the events. It reports whether the server was told all\n// of it: false after a notification that was not sent (see unsent).`
- `internal/daemon/langserver.go`: `case lsp.Shell:` goes in `LanguageServer` and in `languageServerSpec`, with all lines that belong to it.
- `internal/api/api.go`: `// Language is typescript, go or shell.` becomes `// Language is typescript or go.`

**Step 4.** Run the commands of step 2 again, `go test ./internal/daemon` and `bats install/test -f 'repair'`. Expected: every test passes.

**Step 5.** Check with the real binary. At the top of the checkout:

```bash
dir=$(mktemp -d)
(cd services/aidevassist && CGO_ENABLED=0 go build -o "$dir/aidevassist" ./cmd/aidevassist)
export XDG_CONFIG_HOME="$dir/config" XDG_STATE_HOME="$dir/state"
"$dir/aidevassist" config set explore.lsp.shell.package x; echo "exit $?"
"$dir/aidevassist" doctor --socket "$dir/none.sock" | grep -c 'lsp\.shell'
unset XDG_CONFIG_HOME XDG_STATE_HOME
rm -r "$dir"
```

Expected: `unknown key` and an exit code other than 0; `0`.

**Step 6.** Checks: `go vet ./... && golangci-lint run`, `go test ./...`; at the top of the checkout:

```bash
git grep -n 'bash-language-server' -- services install .github units
git grep -nE 'lsp\.shell' -- services install .github units
git grep -nE 'OpenChanged|PoolProvider' -- services
git diff --stat "$(git merge-base origin/main HEAD)" -- plugins install/install.sh units .github
```

Expected: nothing; only `internal/config/config_test.go`, `internal/doctor/doctor_test.go` and `install/test/install.bats`; nothing; nothing. Commit with the message `Configuration: explore.lsp.shell.package and the shell language server are gone`.

### Task 15: Documentation and the acceptance checks

Files: change `docs/specs/shell-index.md`, `docs/specs/call-graph.md`, `docs/external-programs.md`, `docs/handover.md`, `docs/explore.md`, `docs/daemon.md`.

Consumes: `no shell server`, `lens.Servers`, `verified index`. Produces: `documentation`.

No numbers are measured in this task and none are invented. The caller adds them at two places that this task prepares and names below.

**Step 1.** Replace `docs/specs/shell-index.md` as a whole. The numbers in brackets mark where the implementation corrected the first version of the page.

```markdown
# Spec: shell index

As of: 2026-12-28 · Status: implemented · Kind: internal (`services/aidevassist/internal/backend/shell`) · Step 3 of [external-programs.md](../external-programs.md)

Answers the language lenses for `.sh` and `.bash` files from the parser `mvdan.cc/sh/v3` (BSD-3-Clause, v3.15.0) instead of `bash-language-server`. It adds callers and callees, which that server does not have; step 4 needs them.

## Interface

The package implements `lens.Server`. `lens.Servers` hands it out for shell files; the pool of language servers does not know it, and it takes no place in `explore.limits.lsp_instances`. `warm` is always true. Evidence and `backends` carry `lsp`, as for every language.

| Method            | Answer                                                                                                                                                                                                                                                         |
| ----------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `DocumentSymbols` | functions and global declarations, each with its lines; a function in another one is a member                                                                                                                                                                  |
| `Definition`      | the definitions of the name, see "Which definition"                                                                                                                                                                                                            |
| `References`      | every place that calls the function, or that expands, assigns or declares the variable again, **without the definitions** (4). A name without a definition, such as `jq` or `$HOME`, gives all its uses that have none                                         |
| `Incoming`        | the functions that call it; a call outside of any function belongs to the script, which has the base name of its file and line 0                                                                                                                               |
| `Outgoing`        | the functions it calls that are defined in the repository                                                                                                                                                                                                      |
| `Implementation`  | unsupported; the lens says so                                                                                                                                                                                                                                  |

## What counts

- **A name** is one literal without a backslash, or one quoted string that holds only such a literal, up to 256 bytes (6). Names built at run time, the text of `eval`, and names that are arguments of other commands (`read x`, `unset x`, `export -f f`) are not resolved.
- **A call** is the first word of a command. Of `trap` only the action counts (5). `command` and `builtin` run a command and skip functions, so a name behind them is no call; `command trap f EXIT` is read as `trap`.
- **A use of a variable** is an expansion, a bare name where the shell calculates, an assignment, or a further `export X`. A bare word in an array index is none, because it can be a key.
- **A local variable** comes from `local`, or from `declare` and `typeset` without `-g` in a function (7). It counts in the whole function and in the functions inside of it. `export x` and `readonly x` there name the local one.
- **A global declaration** is the first assignment outside of functions by a command that only assigns, or the name in `readonly`, `export`, `declare` or `typeset`, wherever that makes it global.
- **Here-documents** count like the text around them, also when their body stands behind later commands.

## Which definition

1. All definitions in the same file (10).
2. Otherwise those in the nearest file that this file reads with `source` or `.` and a literal path, over several files, up to 64. The path is looked up relative to the file, then to the root. It never opens a file.
3. Otherwise those in every other file of the root, so several places are possible.

A variable that no file declares has its first assignment in the same file as its definition. References, callers and callees are exactly the inverse of this rule.

## Files

- What `git ls-files` lists for the root, tracked or not, without ignored files. Hidden files are in the index, and so are those that `.ignore` hides: a relation with callers missing is wrong. Submodules and nested repositories are not.
- C3 files are never opened, also not through a link or because of a `source` (3). Links are not followed; files above 2 MiB are left out.
- **A file that does not parse** is left out. It is read as Bash and, when that fails, as POSIX; extension and first line decide nothing (8, 9). A lens that names it is answered by the text search with the gap `language server unavailable: shell syntax error in <file>; showing text matches` (2), an outline by the declaration lines, callers and callees by the code graph. No text of the source and no text of the parser goes into a gap or the log.
- A file that a lens names is read although the list does not hold it.

## Cache and bounds

The facts of a file (names and places, no source text) stay in the daemon, over all sessions and roots, at most 128 MiB, and go when no lens used them for ten minutes (12). They are current as long as device, inode, size, modification time and change time of the file are the same (11). Facts whose change time lies within two seconds of the read are read again.

| What                                      | Bound                                           | Above it                               |
| ----------------------------------------- | ----------------------------------------------- | -------------------------------------- |
| shell files of a root                     | 20,000                                          | no answer from the index               |
| their bytes, and the facts one lens uses  | 64 MiB each                                     | no answer from the index               |
| symbols of an outline, places of an answer | 20,000 and 50,000                              | no answer from the index               |
| files read at once by one lens            | 4                                               | the others wait                        |
| files parsed at once in the daemon        | 2 to 4, one above 256 KiB; a lens takes half    | the others wait with their own time    |

"No answer from the index" leads to the fallback above; outlines work whatever the size of the root. An answer is never a part of one. Every loop looks at the time of the lens after at most 1,024 steps.

## Corrections

What the implementation found to be different from the first version of this page:

1. The lenses do change: callers and callees are no longer refused for shell files.
2. An error of the index leads to the fallback; the error of another server stays an error.
3. The provider gets the C3 patterns of the call.
4. References leave the definitions out, as for every other language.
5. Not every argument of `trap`, `command` and `builtin` is a call.
6. Quoted names count.
7. `declare` in a function makes a local variable.
8. In POSIX mode the parser reads `((`, `let`, `time` and `coproc` as something else without an error, so Bash comes first.
9. The first line is not looked at.
10. A function can be defined twice in a file; both count.
11. The inode and the change time belong to the state of a file.
12. There is an idle limit for the facts. Nobody sees it.
13. The parser gives no lines behind line 262,143 and no columns behind 16,383; the index counts them itself.
14. In a line of a shell file, `symbol = "VERSION"` finds `$VERSION`.
15. The callers of the previous release came from the code graph; the comparison is with that answer.

## Measurements

The measurements of the plan are in [external-programs.md](../external-programs.md#measurements).

## Known limits

- A name that many scripts define and that do not read each other has several definitions.
- A `source` with a path built at run time, or of a file without `.sh` or `.bash`, is not followed.
- A function with the name of a command can get callers in other files that mean the command.
- A file that does not parse, or is too large, is missing in the answers without a hint, unless the lens names it. The parser refuses some files that bash accepts.
- A hostile file of 2 MiB can hold a place for a parse for some seconds.
- A file system that hangs blocks the workers of its lens, but takes no place for a parse.
- A network file system that answers `fstat` from its cache, or whose clock is off by more than two seconds, can hide a change for a while.
- A function that has the name of its file and stands on line 1 is taken for the script in a list of callers.
- `.bats` files and scripts without an extension are not covered. The parser knows the dialect of bats; adding it is a line in the table of languages once somebody asks.
```

**Step 2.** `docs/external-programs.md`:

- `Status: steps 1 and 2 implemented, the others planned` becomes `Status: steps 1 to 3 implemented, the others planned`.
- `since the steps 1 and 2 it no longer starts `gitleaks`and`rg`` becomes `since the steps 1 to 3 it no longer starts `gitleaks`, `rg` and `bash-language-server``.
- Row 3 of the first table: `` an own index on the shell parser `mvdan.cc/sh/v3` `` becomes ``an own index on the shell parser `mvdan.cc/sh/v3` (done)``.
- The table of measurements stays; the caller adds a row.

**Step 3.** `docs/handover.md`:

- Behind the last bullet of "Since then, by release" add: "- After `v0.6.0`: shell files are answered by an index in the daemon instead of `bash-language-server`, with callers and callees, and without npx. The key `explore.lsp.shell.package` is gone: a configuration that has it is refused until the installer or `aidevassist config unset` removes it ([spec](specs/shell-index.md))."
- Row 3: the cell "Done when" becomes "done: [shell-index](specs/shell-index.md) is implemented, and shell files have callers and callees".

**Step 4.** `docs/specs/call-graph.md`, step 3 of "The walk": `A symbol is identified by path and line, counted once and keeps its smallest hop. Cycles end by themselves.` becomes `A symbol is identified by path, line and name, counted once and keeps its smallest hop. Cycles end by themselves. The shell index names a script as caller, for a call outside of functions: its name is the base name of the file and its line is 0 in the answer of the server, where a function can stand too. A script ends the walk: nothing calls it, and its place must not be asked.`

**Step 5.** `docs/explore.md`:

| Place                                                   | Old fragment                                                                                                                                                         | New text                                                                                                                                                                      |
| ------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| "Not implemented yet"                                   | the row "step 3"                                                                                                                                                     | the row goes                                                                                                                                                                  |
| §3, row "Upstream LSP"                                  | `` the native `tsc --lsp --stdio` of TypeScript 7, `bash-language-server` and `gopls`, as child processes of the daemon; the npm packages are found through `npx` `` | `` the native `tsc --lsp --stdio` of TypeScript 7 and `gopls`, as child processes of the daemon; the npm package is found through `npx` ``                                    |
| below that table                                        | ``third-party processes (`npx`, `bash-language-server`) and the plugin``                                                                                             | ``a third-party process (`npx`) and the plugin``                                                                                                                              |
| §4, diagram, behind the line `lsp`                      | –                                                                                                                                                                    | a new line `                   │   ├─ shell index of shell files, parsed in the process`                                                                                      |
| §4.1                                                    | `` `internal/backend/{cbm,claudep,d1,embed,lsp,search}` `` and `language servers, text search`                                                                       | `` `internal/backend/{cbm,claudep,d1,embed,lsp,search,shell}` `` and `language servers, text search, shell index`                                                             |
| §4.1, behind that row                                   | –                                                                                                                                                                    | a new row: `` `internal/nofollow` `` with the content `opens files below a root without following a link`, `–`, `present`                                                     |
| §7.4, row "Languages"                                   | `` `.sh .bash` shell (no implementations, callers or callees). A server never gets a file of another language. ``                                                    | `` `.sh .bash` shell, answered by an index in the daemon ([shell-index](specs/shell-index.md); no implementations). A server never gets a file of another language. ``        |
| §7.7, line "State"                                      | `State: in the repository (M3, M4);`                                                                                                                                 | `State: in the repository (M3, M4, and the shell index);`                                                                                                                     |
| §7.7, table, behind "LSP documents"                     | –                                                                                                                                                                    | a new row: `Facts of shell files`, `root, path`, `device, inode, size, modification or change time; at most 128 MiB, dropped after 10 minutes without a use`                  |
| §8.1, routing, row `callers`/`callees` with `depth` > 1 | `(no TypeScript project, a language without call hierarchy, no server)`                                                                                              | `(no TypeScript project, no server, a shell file that does not parse)`                                                                                                        |
| §8.2, first paragraph                                   | `(routing). Spec v1 §9.2`                                                                                                                                            | `(routing); shell files are answered by `internal/backend/shell` ([shell-index](specs/shell-index.md)), and the rows about processes do not hold for them. Spec v1 §9.2`      |
| §8.2, row "Changed files"                               | `` `bash-language-server` has no such events, so changed files are opened there. ``                                                                                  | the sentence goes                                                                                                                                                             |
| §8.2, row "Fallback"                                    | `no server (another file type, busy, still starting or loading, start error):`                                                                                       | `no server (another file type, busy, still starting or loading, start error) or an error of the shell index, such as a file that does not parse:`                             |
| §8.2, row "Binaries"                                    | ``with `--lsp --stdio`; the same for `bash-language-server start` from `explore.lsp.shell.package`. npx itself``                                                     | ``with `--lsp --stdio`. npx itself``                                                                                                                                          |
| the same row                                            | `the major versions of the npm packages`                                                                                                                             | `the major version of the npm package`                                                                                                                                        |
| §10.1, sample configuration                             | the two lines `[explore.lsp.shell]` and `package = "bash-language-server@5"` with their comments, and one blank line next to them                                    | they go                                                                                                                                                                       |
| §13, `aidevassist doctor`                               | `` `lsp.typescript`, `lsp.go` and `lsp.shell` (whether the server is in the npx or Go cache, asked without downloading anything, all three within 5 seconds; ``      | `` `lsp.typescript` and `lsp.go` (whether the server is in the npx or Go cache, asked without downloading anything, both within 5 seconds; ``                                 |
| the same bullet                                         | `with a warm cache TypeScript and shell start without the network, gopls does not`                                                                                   | `with a warm cache TypeScript starts without the network, gopls does not`                                                                                                     |
| §14, row "Adapter"                                      | `LSP against the real server on a fixture;`                                                                                                                          | `LSP against the real server on a fixture; the shell index on fixtures, on the scripts of this repository, on hostile input and against a plain implementation of its rules;` |

**Step 6.** `docs/daemon.md`:

- Step 5 of the explore call: ``the native server of TypeScript 7 (`tsc --lsp`) for TypeScript and JavaScript and `bash-language-server` for `.sh` and `.bash`, both found through `npx` (`explore.bin.npx`, packages under `explore.lsp.typescript` and `explore.lsp.shell`) and then started directly, so that no `npx` stays in memory, and `gopls` for Go, started through `go run` (`explore.bin.go`, `explore.lsp.go.package`).`` becomes ``the native server of TypeScript 7 (`tsc --lsp`) for TypeScript and JavaScript, found through `npx` (`explore.bin.npx`, `explore.lsp.typescript.package`) and then started directly, so that no `npx` stays in memory, and `gopls` for Go, started through `go run` (`explore.bin.go`, `explore.lsp.go.package`). `.sh` and `.bash` files are answered by an index in the daemon itself, without a process ([shell-index](specs/shell-index.md)).``
- The same step: `so TypeScript and shell work without network once the cache is warm` becomes `so TypeScript works without network once the cache is warm`; `Without a server (another file type, no `go`, still starting)` becomes `Without a server (another file type, no `go`, still starting), and for a shell file that does not parse,`.
- "Data classes": `- Language servers and the code graph run on this machine and read the project themselves, C3 files included. The daemon withholds what they say about C3 files.` becomes `- Language servers and the code graph run on this machine and read the project themselves, C3 files included. The daemon withholds what they say about C3 files. The text search and the shell index are the daemon itself: they never open a C3 file.`

**Step 7.** Format the changed pages: `dprint fmt docs/specs/shell-index.md docs/specs/call-graph.md docs/external-programs.md docs/handover.md docs/explore.md docs/daemon.md --excludes-override '**/node_modules' '**/pnpm-lock.yaml' '**/*.mjs' '**/*.bats' 'plugins/*/plugin/**'`. Then run the same with `check`. Expected: no output about a file.

**Step 8.** Acceptance checks. Run each at the top of the checkout and compare:

```bash
grep -nE 'bash-language-server|explore\.lsp\.shell|lsp\.shell' docs/explore.md docs/daemon.md
git grep -n 'bash-language-server' -- services install .github units
git grep -nE 'lsp\.shell' -- services install .github units | cut -d: -f1 | sort -u
git grep -nE 'OpenChanged|PoolProvider' -- services
git grep -n 'mvdan.cc/sh' -- services THIRD_PARTY_NOTICES.md | cut -d: -f1 | sort -u
grep -n 'mvdan.cc/sh/v3 v3.15.0$' services/aidevassist/go.mod
grep -c 'Copyright (c) 2016, Daniel Martí' THIRD_PARTY_NOTICES.md
git diff --stat "$(git merge-base origin/main HEAD)" -- plugins install/install.sh units .github docs/build development/explore-training/results
(cd services/aidevassist && go list -f '{{.Imports}}' ./internal/backend/shell)
```

Expected: nothing; nothing; `install/test/install.bats`, `services/aidevassist/internal/config/config_test.go` and `services/aidevassist/internal/doctor/doctor_test.go`; nothing; `THIRD_PARTY_NOTICES.md`, `services/aidevassist/.golangci.yml`, `go.mod`, `go.sum` and files below `services/aidevassist/internal/backend/shell/`; one line; `1`; nothing (the caller commits the plan below `docs/build` itself, so a line about `docs/build/shell-index-in-process` is no finding); a list without `os/exec`, `internal/projcfg` and `internal/backend/search`.

**Step 9.** Run the commands `Test` and `Lint` of the toolchain. Commit with the message `Docs: shell files are answered by an index in the process`.

## Left to the caller

These criteria of the spec need a running daemon, a network, a container, a push or a comparison with the previous release, so no task covers them. The caller does them after task 15 and before the pull request, and commits the numbers as a commit of its own:

- The live test: a foreground daemon with an empty npx cache, without network and without `codebase-memory-mcp`, and a real stdio MCP session on this repository. The outline of `install/install.sh`, the definition, the references and the callers of `config_check` carry `via: "lsp"`; the callers are exactly `configure_repair` and `configure_missing`, with status `resolved`. A file with a syntax error gives the fallback with its gap. `aidevassist lsp warm` prints no line that starts with `shell`.
- The comparison with the installed release: outline, definition and references with its shell server, callers with its code graph. Each difference is explained in the pull request.
- The measurements: the first and the second lens on this repository and on one with at least 500 shell files, and the growth of the binary. Places for the numbers: in `docs/specs/shell-index.md`, section "Measurements", one sentence behind the existing one ("The first lens needed … on this repository and … on one with … shell files, the second … and …; the binary grew by … MB."); in `docs/external-programs.md`, section "Measurements", a row behind "parsing `install/install.sh` (83 functions)" ("first lens on a shell file of this repository"), and the date of the sentence above the table.
- The new installer in a container over an installation of the previous release that has `explore.lsp.shell.package` in its configuration.
- The time of `go test -race ./internal/backend/shell` in CI, whose limit per package is ten minutes.
- The pull request: the live test, the comparison, the numbers, every version of `go.mod` that changed, and the sentence that a configured `explore.lsp.shell.package` is refused until the installer or `aidevassist config unset` removes it.

## Machine-readable tasks

```json
[
  {
    "id": 1,
    "title": "The functions that open files move to a package of their own",
    "files": [
      "services/aidevassist/internal/nofollow/nofollow.go",
      "services/aidevassist/internal/nofollow/nofollow_test.go",
      "services/aidevassist/internal/backend/search/open.go",
      "services/aidevassist/internal/backend/search/open_test.go",
      "services/aidevassist/internal/backend/search/helper_test.go",
      "services/aidevassist/internal/backend/search/files.go",
      "services/aidevassist/internal/backend/search/walk.go",
      "services/aidevassist/internal/backend/search/search.go",
      "services/aidevassist/internal/backend/search/bounds_test.go",
      "services/aidevassist/internal/backend/search/files_test.go",
      "services/aidevassist/internal/backend/search/live_test.go",
      "services/aidevassist/internal/backend/search/repo_test.go"
    ],
    "consumes": [],
    "produces": [
      "nofollow.Clean",
      "nofollow.Root",
      "nofollow.Dir",
      "nofollow.Open",
      "nofollow.File",
      "nofollow.Stamp",
      "nofollow.Opener",
      "nofollow.Exhausted",
      "nofollow.Openat",
      "nofollow.MaxSize"
    ],
    "complexity": "standard"
  },
  {
    "id": 2,
    "title": "Reading a file: calls, uses and functions",
    "files": [
      "services/aidevassist/internal/backend/shell/index.go",
      "services/aidevassist/internal/backend/shell/facts.go",
      "services/aidevassist/internal/backend/shell/facts_test.go",
      "services/aidevassist/go.mod",
      "services/aidevassist/go.sum",
      "services/aidevassist/.golangci.yml",
      "THIRD_PARTY_NOTICES.md"
    ],
    "consumes": ["nofollow.Clean"],
    "produces": ["walker", "walk", "parse", "steps", "mark", "frame", "operand", "plain", "Error", "factsLimit", "scan", "list", "countdownFrom"],
    "complexity": "complex"
  },
  {
    "id": 3,
    "title": "Declarations, scopes and the definition of a name in a file",
    "files": ["services/aidevassist/internal/backend/shell/facts.go", "services/aidevassist/internal/backend/shell/facts_test.go"],
    "consumes": ["walker", "walk", "parse", "steps", "mark", "frame", "operand", "plain", "scan", "list", "countdownFrom"],
    "produces": ["walker.settle", "order", "declaring", "furtherUse", "localDef", "globalDef"],
    "complexity": "complex"
  },
  {
    "id": 4,
    "title": "Positions, last lines and the finished facts of a file",
    "files": ["services/aidevassist/internal/backend/shell/facts.go", "services/aidevassist/internal/backend/shell/facts_test.go"],
    "consumes": ["walker.settle", "order", "walk", "parse", "steps", "mark", "frame", "scan", "countdownFrom"],
    "produces": ["facts", "symbol", "extract", "closing", "facts.id", "facts.usesOf", "facts.callsOf", "facts.defsOf", "fileCost", "factsOf", "installer"],
    "complexity": "complex"
  },
  {
    "id": 5,
    "title": "Here-documents that arrive after their statement",
    "files": ["services/aidevassist/internal/backend/shell/facts.go", "services/aidevassist/internal/backend/shell/facts_test.go"],
    "consumes": ["extract", "walk", "frame", "scan", "list", "factsOf", "closing"],
    "produces": ["body", "walker.drain"],
    "complexity": "complex"
  },
  {
    "id": 6,
    "title": "The cache and the outline of one file",
    "files": [
      "services/aidevassist/internal/backend/shell/index.go",
      "services/aidevassist/internal/backend/shell/load.go",
      "services/aidevassist/internal/backend/shell/answer.go",
      "services/aidevassist/internal/backend/shell/index_test.go"
    ],
    "consumes": [
      "walker.drain",
      "extract",
      "facts",
      "symbol",
      "Error",
      "factsLimit",
      "steps",
      "countdownFrom",
      "nofollow.Clean",
      "nofollow.Root",
      "nofollow.Opener",
      "nofollow.Stamp",
      "nofollow.Exhausted"
    ],
    "produces": [
      "NewIndex",
      "Index",
      "Index.Open",
      "Handle",
      "Exclude",
      "Git",
      "Handle.DocumentSymbols",
      "Index.fetch",
      "Index.parse",
      "Handle.one",
      "done",
      "places",
      "now",
      "put",
      "fakeGit",
      "openHandle",
      "settled",
      "countParses",
      "symbols"
    ],
    "complexity": "complex"
  },
  {
    "id": 7,
    "title": "Loading the files of a root",
    "files": [
      "services/aidevassist/internal/backend/shell/index.go",
      "services/aidevassist/internal/backend/shell/load.go",
      "services/aidevassist/internal/backend/shell/load_test.go"
    ],
    "consumes": [
      "NewIndex",
      "Index.Open",
      "Handle",
      "Index.fetch",
      "Index.parse",
      "Handle.one",
      "places",
      "now",
      "order",
      "steps",
      "put",
      "fakeGit",
      "openHandle",
      "settled",
      "countParses"
    ],
    "produces": ["state", "file", "newState", "Handle.files", "loader", "wantFiles"],
    "complexity": "complex"
  },
  {
    "id": 8,
    "title": "The definitions of a use",
    "files": [
      "services/aidevassist/internal/backend/shell/index.go",
      "services/aidevassist/internal/backend/shell/load.go",
      "services/aidevassist/internal/backend/shell/answer.go",
      "services/aidevassist/internal/backend/shell/answer_test.go"
    ],
    "consumes": ["state", "file", "newState", "Handle.files", "Handle.one", "facts", "steps", "order", "done", "openHandle", "fakeGit", "put"],
    "produces": [
      "target",
      "results",
      "state.defs",
      "state.which",
      "state.aim",
      "Handle.named",
      "Handle.Definition",
      "resultLimit",
      "cursor",
      "locations",
      "defined"
    ],
    "complexity": "complex"
  },
  {
    "id": 9,
    "title": "References, callers and callees",
    "files": [
      "services/aidevassist/internal/backend/shell/answer.go",
      "services/aidevassist/internal/backend/shell/answer_test.go",
      "services/aidevassist/internal/backend/shell/facts_test.go"
    ],
    "consumes": [
      "target",
      "results",
      "state.defs",
      "state.which",
      "state.aim",
      "Handle.named",
      "Handle.Definition",
      "cursor",
      "locations",
      "defined",
      "openHandle",
      "settled",
      "installer",
      "order",
      "done"
    ],
    "produces": ["Handle.References", "Handle.Incoming", "Handle.Outgoing", "Handle.Implementation", "state.uses", "calls", "methods"],
    "complexity": "complex"
  },
  {
    "id": 10,
    "title": "A reference implementation and the scripts of this repository",
    "files": ["services/aidevassist/internal/backend/shell/reference_test.go"],
    "consumes": [
      "Handle.Definition",
      "Handle.References",
      "Handle.Incoming",
      "Handle.Outgoing",
      "facts",
      "state",
      "openHandle",
      "calls",
      "locations",
      "installer",
      "defined"
    ],
    "produces": ["verified answers"],
    "complexity": "standard"
  },
  {
    "id": 11,
    "title": "Hostile files and roots",
    "files": [
      "services/aidevassist/internal/backend/shell/hostile_test.go",
      "services/aidevassist/internal/backend/shell/race_test.go",
      "services/aidevassist/internal/backend/shell/norace_test.go",
      "services/aidevassist/internal/backend/shell/answer_test.go"
    ],
    "consumes": ["verified answers", "extract", "newState", "Handle", "methods", "cursor", "places", "openHandle"],
    "produces": ["raced", "hostile tests"],
    "complexity": "complex"
  },
  {
    "id": 12,
    "title": "Real repositories and a watch on C3 files",
    "files": ["services/aidevassist/internal/backend/shell/repo_test.go"],
    "consumes": ["hostile tests", "Handle.Definition", "Handle.References", "put", "cursor", "locations", "wantFiles", "symbols", "settled"],
    "produces": ["verified index"],
    "complexity": "standard"
  },
  {
    "id": 13,
    "title": "The lenses use the index",
    "files": [
      "services/aidevassist/internal/lens/lang.go",
      "services/aidevassist/internal/lens/languages.go",
      "services/aidevassist/internal/lens/diff.go",
      "services/aidevassist/internal/lens/lang_test.go",
      "services/aidevassist/internal/anchor/anchor.go",
      "services/aidevassist/internal/anchor/anchor_test.go",
      "services/aidevassist/internal/daemon/server.go",
      "services/aidevassist/internal/daemon/server_test.go",
      "services/aidevassist/internal/daemon/explore_shell_test.go"
    ],
    "consumes": [
      "verified index",
      "NewIndex",
      "Index.Open",
      "Handle",
      "Exclude",
      "Git",
      "Error",
      "Handle.Definition",
      "Handle.References",
      "Handle.Incoming",
      "Handle.Outgoing",
      "Handle.Implementation",
      "Handle.DocumentSymbols"
    ],
    "produces": ["lens.Servers", "Provider.Acquire with exclude", "secretFiles", "toFallback"],
    "complexity": "standard"
  },
  {
    "id": 14,
    "title": "The shell server and its key are gone",
    "files": [
      "services/aidevassist/internal/config/schema.go",
      "services/aidevassist/internal/config/config_test.go",
      "services/aidevassist/internal/backend/lsp/language.go",
      "services/aidevassist/internal/backend/lsp/language_test.go",
      "services/aidevassist/internal/backend/lsp/client.go",
      "services/aidevassist/internal/backend/lsp/watch.go",
      "services/aidevassist/internal/backend/lsp/watch_test.go",
      "services/aidevassist/internal/backend/lsp/unsent_test.go",
      "services/aidevassist/internal/daemon/langserver.go",
      "services/aidevassist/internal/daemon/langserver_test.go",
      "services/aidevassist/internal/doctor/doctor_test.go",
      "services/aidevassist/internal/api/api.go",
      "services/aidevassist/cmd/aidevassist/lsp_test.go",
      "install/test/install.bats"
    ],
    "consumes": ["lens.Servers"],
    "produces": ["no shell server"],
    "complexity": "standard"
  },
  {
    "id": 15,
    "title": "Documentation and the acceptance checks",
    "files": [
      "docs/specs/shell-index.md",
      "docs/specs/call-graph.md",
      "docs/external-programs.md",
      "docs/handover.md",
      "docs/explore.md",
      "docs/daemon.md"
    ],
    "consumes": ["no shell server", "lens.Servers", "verified index"],
    "produces": ["documentation"],
    "complexity": "standard"
  }
]
```
