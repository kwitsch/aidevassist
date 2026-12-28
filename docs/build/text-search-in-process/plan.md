# Plan: text search in the process

Goal: the text search of `explore` runs in the daemon, in a new package `internal/backend/search`, instead of an `rg` process per search. The files come from one git call for the root; submodules and nested repositories are walked in the process. `rg` leaves the configuration, the installer, the pins, `doctor`, CI, the tests and the documentation.

Spec: `spec.md` (decided; this plan repeats what an implementer needs).

Conventions for every task:

- Go paths without a prefix are below `services/aidevassist/`; `go` and `golangci-lint` run in that directory. Everything else runs at the top of the checkout. The module path of the repository is `github.com/kwitsch/aidevassist/services/aidevassist`, written `MOD` in import lists below: replace it.
- "The package" is `internal/backend/search`. Its tests are in the same package (`package search`).
- Write the test first, see it fail for the stated reason, then implement. While you work run only the tests of the package you touch; before the commit run the checks that the task names.
- The tasks run one after the other in one checkout. Every task ends with exactly one commit on a tree that builds and whose tests pass.
- Go code of this plan was not compiled. Before each commit run `golangci-lint fmt`, which repairs the alignment and the import order, and fix what `go vet` and `golangci-lint run` find; keep names, signatures, texts and the order of the checks. A `//nolint` names its linter and gives the reason.
- Until task 10 no other package uses the package. golangci-lint analyses it together with its tests, so a function, field or constant that a test of the same task uses is not unused. Every task therefore adds only what its own code or its own tests use; do not add something for a later task.
- In a table or a paragraph of a Markdown file the text to replace is given as a fragment of a long line: replace the fragment, keep the rest of the line.
- `dprint` leaves out `.claude/worktrees`, where this checkout may lie. Its command therefore always gets the option `--excludes-override` with the list of the toolchain section below. To repair formatting run the same command with `fmt` instead of `check`.

## Global Constraints

- New package: `internal/backend/search`. Removed package: `internal/backend/rg`.
- New dependencies: none. `go.mod` and `go.sum` do not change.
- Processes a search starts: exactly one `git ls-files`, for the root. None for a submodule or a nested repository.
- Value of `via` and of the entry in `backends` for the text search: `text`.
- Configuration key: `explore.limits.search`, class `Strict`, int, default `4`, range `1` to `32`.
- Removed configuration keys: `explore.bin.rg`, `explore.limits.rg`. No alias, no migration.
- Scan limit (`maxScan`): `5000` matches.
- Largest file that is searched: `2097152` bytes.
- Entries read in walked directories, per search: at most `500000`.
- Entries of a directory read in one portion: `1024`.
- Files in one group of work: `16`.
- Workers per search: at most `runtime.GOMAXPROCS(0)`. Places for working on a group, over all searches of the process: `runtime.GOMAXPROCS(0)`.
- Flags of every open of a file: `O_RDONLY|O_NOFOLLOW|O_NONBLOCK|O_CLOEXEC`.
- Flags of every open of a directory below the root: `O_RDONLY|O_DIRECTORY|O_NOFOLLOW|O_CLOEXEC`; of the root: `O_RDONLY|O_DIRECTORY|O_CLOEXEC`.
- A C3 file is never opened and never counted.
- A search returns a complete result or an error, never a part of a result. What cannot be read is skipped without a hint.
- No cache of the file list or of results.
- Tests are written before the logic they test.
- All text, code and commits are in English.
- One pull request. No file below `plugins/` changes.
- Steps 3 to 5 of `docs/external-programs.md` are not implemented.
- `docs/build/**` of earlier tasks and `development/explore-training/results/**` are not changed.
- Every commit is made with `git -c user.name=Kwitsch -c user.email=10324063+kwitsch@users.noreply.github.com commit`. Messages have no `Co-authored-by:` trailer, no `Generated with` footer and no `Claude-Session:` line.
- Only the caller pushes, opens pull requests, switches the branch, runs the comparison with a real `rg` and the live test, and takes measurements with a daemon. No task does that.

## Verification toolchain

- Setup: `pnpm install --frozen-lockfile`, `cd services/aidevassist && go mod download` (two commands in this order)
- Test: `(cd services/aidevassist && go test -count=1 -p 3 ./... && go test -race -count=1 -p 3 -skip TestMapRangesIsLinearInTheLines $(go list ./... | grep -E '/internal/(backend/search|projcfg|lens|anchor|daemon|doctor|config|configui|dataclass)$')) & go=$!; bats install/test; bats=$?; pnpm --filter build-scripts --filter explore-training test; pnpm=$?; wait "$go" && [ "$bats" = 0 ] && [ "$pnpm" = 0 ]` (the package list comes from go list, because the package search exists only from task 2 on. The Go tests run next to the script and workspace tests. TMPDIR must lie outside every checkout)
- Lint: `(cd services/aidevassist && go vet ./... && golangci-lint run) && shellcheck install/install.sh .github/scripts/*.sh` (golangci-lint 2.16.0 type-checks and also reports gofmt and goimports)
- Format check: `dprint check --allow-no-files <files> --excludes-override '**/node_modules' '**/pnpm-lock.yaml' '**/*.mjs' '**/*.bats' 'plugins/*/plugin/**'` (Markdown, YAML, JSON, TypeScript and shell; Go formatting is part of Lint)
- Coverage: none

The machine of this run has a processor without AVX2, on which the published binaries of rolldown and oxlint end with an illegal instruction. The build and the tests of the plugin and `pnpm lint` therefore run only in CI, before the merge; no file of the plugin changes. It is also too slow for the fixed time limits of `TestMapRangesIsLinearInTheLines` (`internal/lens`) and `TestTheQueueIsBoundedInBytes` (`internal/record`) under the race detector, on `main` too. The race detector therefore runs here for the packages this plan changes, without the first of these tests, and in CI for all; `internal/record` does not change.

### Task 1: Listing names the files and the nested repositories in one git call

Files: change `internal/projcfg/git.go`; create `internal/projcfg/listing_test.go`.

Consumes: nothing. Produces: `ExecGit.Listing`.

`Listing` is exported, so it is not unused although no package calls it yet. The other methods of `ExecGit` stay as they are. Do not use `runFor`: it adds a limit of its own, puts the command line into the error and has another environment.

**Step 1.** Write `internal/projcfg/listing_test.go`. The helpers `repo`, `writeAll`, `commitAll` and `fakeGit` exist in the test files of this package.

```go
package projcfg

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"MOD/internal/gittest"
)

func wantListing(t *testing.T, dir string, files, repos []string) {
	t.Helper()

	gotFiles, gotRepos, err := ExecGit{Bin: "git"}.Listing(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}

	slices.Sort(gotFiles)
	slices.Sort(gotRepos)

	if !slices.Equal(gotFiles, files) || !slices.Equal(gotRepos, repos) {
		t.Errorf("Listing = %q, %q; want %q, %q", gotFiles, gotRepos, files, repos)
	}
}

// nestRepo makes a repository with one commit in dir/name.
func nestRepo(t *testing.T, dir, name string) {
	t.Helper()

	gittest.Run(t, dir, "init", "-q", filepath.Join(dir, name))
	writeAll(t, filepath.Join(dir, name), "x\n", []string{"inner.txt"})
	commitAll(t, filepath.Join(dir, name), "")
}

func TestListingTellsRepositoriesFromFiles(t *testing.T) {
	gittest.Isolate(t)

	dir := repo(t, "")
	writeAll(t, dir, "x\n", []string{"tracked.txt", "gone.txt", "sub dir/with space.txt", "ignored.log"})
	writeAll(t, dir, "*.log\n", []string{".gitignore"})

	if err := os.Symlink("tracked.txt", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}

	nestRepo(t, dir, "sub")
	commitAll(t, dir, "")

	if err := os.Remove(filepath.Join(dir, "gone.txt")); err != nil {
		t.Fatal(err)
	}

	// Untracked: a file, one with a tab in its name, and a repository.
	writeAll(t, dir, "x\n", []string{"new.txt", "a\tb.txt"})
	nestRepo(t, dir, "nested")

	wantListing(t, dir,
		[]string{".gitignore", "a\tb.txt", "gone.txt", "link", "new.txt", "sub dir/with space.txt", "tracked.txt"},
		[]string{"nested", "sub"})
}

func TestListingNamesAnUnmergedFileOncePerStage(t *testing.T) {
	gittest.Isolate(t)

	dir := repo(t, "")
	writeAll(t, dir, "base\n", []string{"f.txt"})
	commitAll(t, dir, "base")
	gittest.Run(t, dir, "checkout", "-q", "-b", "other")
	writeAll(t, dir, "theirs\n", []string{"f.txt"})
	commitAll(t, dir, "theirs")
	gittest.Run(t, dir, "checkout", "-q", "main")
	writeAll(t, dir, "ours\n", []string{"f.txt"})
	commitAll(t, dir, "ours")
	gittest.Run(t, dir, "read-tree", "-m", "base", "ours", "theirs")

	wantListing(t, dir, []string{"f.txt", "f.txt", "f.txt"}, nil)
}

func TestListingInClones(t *testing.T) {
	gittest.Isolate(t)

	src := repo(t, "")
	writeAll(t, src, "x\n", []string{"a.go", "deep/b.go"})
	writeAll(t, src, "*.log\n", []string{".gitignore"})
	writeAll(t, src, "*.tmp\n", []string{"deep/.gitignore"})
	commitAll(t, src, "")
	writeAll(t, src, "y\n", []string{"a.go", "deep/b.go"})
	commitAll(t, src, "")
	gittest.Run(t, src, "config", "uploadpack.allowFilter", "true")

	for name, flags := range map[string][]string{
		"normal":             nil,
		"shallow":            {"--depth", "1"},
		"partial and sparse": {"--filter=blob:none", "--sparse"},
	} {
		t.Run(name, func(t *testing.T) {
			clone := filepath.Join(t.TempDir(), "clone")
			gittest.Run(t, src, slices.Concat([]string{"clone", "-q"}, flags, []string{"file://" + src, clone})...)
			writeAll(t, clone, "x\n", []string{"new.go", "local.log"})

			before := gittest.Run(t, clone, "count-objects", "-v")

			wantListing(t, clone, []string{".gitignore", "a.go", "deep/.gitignore", "deep/b.go", "new.go"}, nil)

			if after := gittest.Run(t, clone, "count-objects", "-v"); after != before {
				t.Errorf("the listing fetched objects:\n%s\nbefore:\n%s", after, before)
			}
		})
	}
}

// A repository can name a program in core.fsmonitor. A listing must not start it.
func TestListingRunsNoFsmonitor(t *testing.T) {
	gittest.Isolate(t)

	dir := repo(t, "")
	writeAll(t, dir, "x\n", []string{"a.txt"})
	commitAll(t, dir, "")

	marker := filepath.Join(t.TempDir(), "ran")
	script := filepath.Join(t.TempDir(), "monitor")

	if err := os.WriteFile(script, []byte("#!/bin/sh\necho x >'"+marker+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	gittest.Run(t, dir, "config", "core.fsmonitor", script)
	gittest.Run(t, dir, "status")

	if err := os.Remove(marker); err != nil {
		t.Fatalf("git status did not run the script, so this test shows nothing: %v", err)
	}

	wantListing(t, dir, []string{"a.txt"}, nil)

	if _, err := os.Stat(marker); err == nil {
		t.Error("the listing ran the program of core.fsmonitor")
	}
}

func TestListingArgumentsAndEnvironment(t *testing.T) {
	t.Setenv("GIT_DIR", "/nonexistent")

	dir, out := t.TempDir(), t.TempDir()
	g := fakeGit(t, "printf '%s\\n' \"$@\" >'"+out+"/args'\ntr '\\0' '\\n' </proc/$$/environ >'"+out+"/env'")

	if _, _, err := g.Listing(context.Background(), dir); err != nil {
		t.Fatal(err)
	}

	for name, want := range map[string][]string{
		"args": {"-C", dir, "-c", "core.fsmonitor=false", "ls-files", "-z", "--stage", "--cached", "--others", "--exclude-standard"},
		"env":  {"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "LC_ALL=C", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL="},
	} {
		raw, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}

		if got := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n"); !slices.Equal(got, want) {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

func TestListingErrors(t *testing.T) {
	for script, want := range map[string]string{
		"echo 'fatal: first' >&2; echo second >&2; exit 128": "git ls-files: exit status 128: fatal: first",
		"exit 3": "git ls-files: exit status 3",
	} {
		if _, _, err := fakeGit(t, script).Listing(context.Background(), t.TempDir()); err == nil || err.Error() != want {
			t.Errorf("%s: %v, want %q", script, err, want)
		}
	}

	_, _, err := ExecGit{Bin: "/nonexistent/git"}.Listing(context.Background(), t.TempDir())
	if err == nil || !strings.HasPrefix(err.Error(), "git ls-files: ") || strings.Contains(err.Error(), "--stage") {
		t.Errorf("missing binary: %v", err)
	}
}

func TestListingEndsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	_, _, err := fakeGit(t, "exec sleep 30").Listing(ctx, t.TempDir())
	if !errors.Is(err, context.DeadlineExceeded) || err.Error() != "git ls-files: context deadline exceeded" {
		t.Errorf("err = %v, want the deadline of the context", err)
	}
}
```

**Step 2.** Run `go test ./internal/projcfg -run Listing`. Expected: it does not compile, `ExecGit{…}.Listing undefined`.

**Step 3.** Add to `internal/projcfg/git.go`, behind `Worktree`:

```go
// gitlink is the mode of a submodule in the index.
const gitlink = "160000"

// Listing returns the files below dir that git does not ignore, tracked or not, and the directories
// of submodules and nested repositories, all relative to dir. A symbolic link and a tracked file
// that was deleted are among the files, and an unmerged file is there once per stage. Only ctx
// limits the call.
func (g ExecGit) Listing(ctx context.Context, dir string) (files, repos []string, err error) {
	cmd := exec.CommandContext(ctx, g.Bin, "-C", dir, "-c", "core.fsmonitor=false", "ls-files", "-z", "--stage", "--cached", "--others", "--exclude-standard")
	// A listing starts nothing: no fetch of a missing object, no transport and no program of core.fsmonitor.
	cmd.Env = proc.Env("LC_ALL=C", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=")

	out, err := cmd.Output()
	if err != nil {
		return nil, nil, listingError(ctx, err)
	}

	for _, entry := range splitNUL(string(out)) {
		if mode, name, ok := stageEntry(entry); ok {
			if mode == gitlink {
				repos = append(repos, name)
			} else {
				files = append(files, name)
			}
		} else if name, ok := strings.CutSuffix(entry, "/"); ok {
			repos = append(repos, name)
		} else {
			files = append(files, entry)
		}
	}

	return files, repos, nil
}

// listingError is short, because a gap has little room: the cause and the first line of stderr, not the
// command line.
func listingError(ctx context.Context, err error) error {
	if stopped := ctx.Err(); stopped != nil {
		return fmt.Errorf("git ls-files: %w", stopped)
	}

	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		if line, _, _ := strings.Cut(strings.TrimSpace(string(exit.Stderr)), "\n"); line != "" {
			return fmt.Errorf("git ls-files: %w: %s", err, line)
		}
	}

	return fmt.Errorf("git ls-files: %w", err)
}

// stageEntry reads "<mode> <hash> <stage>\t<name>", the form of a tracked entry; ok is false for any
// other one, which is the name of something untracked.
func stageEntry(entry string) (mode, name string, ok bool) {
	info, name, ok := strings.Cut(entry, "\t")
	mode, rest, _ := strings.Cut(info, " ")
	hash, stage, _ := strings.Cut(rest, " ")

	ok = ok && len(mode) == 6 && strings.Trim(mode, "01234567") == "" &&
		(len(hash) == 40 || len(hash) == 64) && strings.Trim(hash, "0123456789abcdef") == "" &&
		len(stage) == 1 && strings.Trim(stage, "0123") == ""

	return mode, name, ok
}
```

**Step 4.** Run `go test ./internal/projcfg`. Expected: `ok`.

**Step 5.** Checks: `go vet ./... && golangci-lint run`, `go test -race ./internal/projcfg`. Commit with the message `Projcfg: Listing names files and nested repositories in one git call`.

### Task 2: The matcher for scopes and ignore files

Files: create `internal/backend/search/search.go`, `internal/backend/search/glob.go`, `internal/backend/search/glob_test.go`.

Consumes: `ExecGit.Listing` (only for the order of the tasks). Produces: `glob`, `parseGlob`, `scope`, `parseScope`, `parseIgnore`, `last`.

**Step 1.** Create `internal/backend/search/search.go` with the package comment only; task 7 adds the rest:

```go
// Package search is the text search backend: it searches the files that git lists in the process and
// returns places in files, never source text.
package search
```

**Step 2.** Write `internal/backend/search/glob_test.go`:

```go
package search

import (
	"slices"
	"strings"
	"testing"
)

func TestGlobMatches(t *testing.T) {
	const file, dir = false, true

	for _, c := range []struct {
		glob, rel string
		dir, want bool
	}{
		// Without a slash at any depth, and only the path itself.
		{"*.go", "a.go", file, true},
		{"*.go", "pkg/a.go", file, true},
		{"*.go", "a.go.txt", file, false},
		{"a", "a", file, true},
		{"a", "a", dir, true},
		{"a", "x/a", file, true},
		{"a", "a/one.txt", file, false},
		{"A", "a", file, false},
		// A slash at the end: directories only.
		{"a/", "a", dir, true},
		{"a/", "x/a", dir, true},
		{"a/", "a", file, false},
		{"a/", "a/one.txt", file, false},
		// A slash in front or inside anchors.
		{"/a", "a", file, true},
		{"/a", "x/a", file, false},
		{"a/b", "a/b", file, true},
		{"a/b", "x/a/b", file, false},
		{"./a/**", "a/one.txt", file, false},
		{"/*", "a", file, true},
		{"/*", "a/b", file, false},
		// Two stars as a component.
		{"a/**", "a", dir, false},
		{"a/**", "a/one.txt", file, true},
		{"a/**", "a/b/c", file, true},
		{"a/**", "x/a/b", file, false},
		{"**", "a", file, true},
		{"**", ".git/config", file, true},
		{"**/a", "a", file, true},
		{"**/a", "x/y/a", file, true},
		{"**/a", "xa", file, false},
		{"a/**/b", "a/b", file, true},
		{"a/**/b", "a/x/y/b", file, true},
		{"a/**/b", "a/xb", file, false},
		{"a/**/", "a/b", dir, true},
		{"a/**/", "a/b", file, false},
		// Two stars inside a component are one.
		{"a**", "abc", file, true},
		{"a**", "x/abc", file, true},
		{"a**", "a/b", file, false},
		{"a/x**", "a/xy", file, true},
		{"a/x**", "a/x/y", file, false},
		// One character, never a slash.
		{"?.go", "é.go", file, true},
		{"?.go", "ab.go", file, false},
		{"/a?b", "a/b", file, false},
		{"[ab].go", "a.go", file, true},
		{"[ab].go", "c.go", file, false},
		{"[a-c]", "b", file, true},
		{"[!a]", "b", file, true},
		{"[!a]", "a", file, false},
		{"[^a]", "a", file, false},
		{"[é]", "é", file, true},
		{"[]a]", "]", file, true},
		{"[]a]", "a", file, true},
		{"[]a]", "b", file, false},
		{"[a-]", "-", file, true},
		{"/x[!a]y", "x/y", file, false},
		{"/x[+-9]y", "x/y", file, false},
		{"/x[+-9]y", "x5y", file, true},
		{"/x[+-9]y", "x-y", file, true},
		// Alternatives.
		{"{a,b}.go", "b.go", file, true},
		{"{a,b}.go", "c.go", file, false},
		{"{a,{b,c}d}", "cd", file, true},
		{"{a,{b,c}d}", "b", file, false},
		{"{a/b,c}", "a/b", file, true},
		{"{**/x,y}", "p/q/x", file, true},
		{"a,b", "a,b", file, true},
		// A backslash takes the next character as it is.
		{`\*`, "*", file, true},
		{`\*`, "a", file, false},
		{`\!a`, "!a", file, true},
		{`\#a`, "#a", file, true},
		{`\[a]`, "[a]", file, true},
		// White space at the end.
		{"tail  ", "tail", file, true},
		{`tail\ `, "tail ", file, true},
		{`tail\ `, "tail", file, false},
		{`tail\\ `, `tail\`, file, true},
		{"tail\r", "tail", file, true},
	} {
		g, ok, err := parseGlob(c.glob)
		if err != nil || !ok || g.not {
			t.Errorf("parseGlob(%q) = %+v, %v, %v", c.glob, g, ok, err)

			continue
		}

		if got := g.matches(c.rel, c.dir); got != c.want {
			t.Errorf("%q matches %q (directory %v) = %v, want %v", c.glob, c.rel, c.dir, got, c.want)
		}
	}
}

func TestGlobsThatCountAsNone(t *testing.T) {
	for _, text := range []string{"", "  ", "#foo", "!", "! "} {
		if _, ok, err := parseGlob(text); ok || err != nil {
			t.Errorf("parseGlob(%q) = %v, %v; want no glob and no error", text, ok, err)
		}
	}

	got, err := parseScope([]string{"#foo", "!", ""})
	if err != nil || len(got.globs) != 0 || got.positive {
		t.Errorf("a scope of nothing = %+v, %v", got, err)
	}
}

func TestInvalidGlobs(t *testing.T) {
	for _, text := range []string{"{a", "{a,{b}", "a}", "a}b", "[a", "[a-", `a\`, `[a\`, "[z-a]", "[!]", "[]"} {
		if _, err := parseScope([]string{"*.go", text}); err == nil || !strings.Contains(err.Error(), "invalid glob ") {
			t.Errorf("scope %q: %v, want an error", text, err)
		}

		// In an ignore file only the line is left out.
		if globs := parseIgnore([]byte("one\n" + text + "\ntwo\n")); len(globs) != 2 {
			t.Errorf("ignore line %q: %d globs, want 2", text, len(globs))
		}
	}

	if _, err := parseScope([]string{"src/{a"}); err == nil || !strings.Contains(err.Error(), `"src/{a"`) {
		t.Errorf("err = %v, want one that names the glob", err)
	}
}

func TestTheLastMatchDecides(t *testing.T) {
	s, err := parseScope([]string{"*.go", "!a.go", "#x", "sub/a.go"})
	if err != nil || !s.positive || len(s.globs) != 3 {
		t.Fatalf("scope = %+v, %v", s, err)
	}

	for rel, want := range map[string]string{"b.go": "in", "a.go": "out", "sub/a.go": "in", "x/a.go": "out", "a.ts": "none"} {
		got := "none"
		if g := last(s.globs, rel, false); g != nil {
			got = map[bool]string{true: "out", false: "in"}[g.not]
		}

		if got != want {
			t.Errorf("%s: %s, want %s", rel, got, want)
		}
	}

	if s, err := parseScope([]string{"!a"}); err != nil || s.positive {
		t.Errorf("a scope of exclusions = %+v, %v", s, err)
	}
}

func TestIgnoreLines(t *testing.T) {
	globs := parseIgnore([]byte("# a comment\n\n*.log   \r\n!keep.log\ntail\\ \n!\n{one,two}.tmp\nd/"))

	var ignored []string

	for _, rel := range []string{"a.log", "keep.log", "tail ", "tail", "one.tmp", "three.tmp", "# a comment"} {
		if g := last(globs, rel, false); g != nil && !g.not {
			ignored = append(ignored, rel)
		}
	}

	if want := []string{"a.log", "tail ", "one.tmp"}; len(globs) != 5 || !slices.Equal(ignored, want) {
		t.Errorf("%d rules ignore %q, want 5 and %q", len(globs), ignored, want)
	}

	if g := last(globs, "d", true); g == nil || g.not {
		t.Error("d/ does not ignore the directory d")
	}
}
```

**Step 3.** Run `go test ./internal/backend/search`. Expected: it does not compile, `undefined: parseGlob`.

**Step 4.** Write `internal/backend/search/glob.go`:

```go
package search

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// glob is one pattern of a scope or one line of an ignore file, in the syntax of gitignore with braces.
type glob struct {
	re  *regexp.Regexp
	not bool // starts with !: excludes in a scope, re-includes in an ignore file
	dir bool // ends with /: matches directories only
}

// matches reports whether g matches the path itself, not one below it. rel is relative to the root or
// to the directory of the ignore file.
func (g glob) matches(rel string, dir bool) bool { return (dir || !g.dir) && g.re.MatchString(rel) }

// scope holds the globs of a query that count.
type scope struct {
	globs    []glob
	positive bool // one of them has no !
}

// parseScope reads the globs of a query. One that is no valid pattern is an error.
func parseScope(texts []string) (scope, error) {
	var s scope

	for _, text := range texts {
		g, ok, err := parseGlob(text)
		if err != nil {
			return scope{}, err
		}

		if ok {
			s.globs = append(s.globs, g)
			s.positive = s.positive || !g.not
		}
	}

	return s, nil
}

// parseIgnore reads an ignore file. A line that is no valid pattern is left out.
func parseIgnore(data []byte) []glob {
	var globs []glob

	for line := range strings.SplitSeq(string(data), "\n") {
		if g, ok, err := parseGlob(line); err == nil && ok {
			globs = append(globs, g)
		}
	}

	return globs
}

// last returns the last glob that matches the path, nil for none.
func last(globs []glob, rel string, dir bool) *glob {
	for i := range slices.Backward(globs) {
		if globs[i].matches(rel, dir) {
			return &globs[i]
		}
	}

	return nil
}

// parseGlob reads one pattern. ok is false for a text that counts as none: an empty one, a comment and a
// lone "!". A pattern becomes one regular expression, whose time is linear in the path.
func parseGlob(text string) (g glob, ok bool, err error) {
	s := trimBlank(text)
	if s == "" || s == "!" || s[0] == '#' {
		return glob{}, false, nil
	}

	s, g.not = strings.CutPrefix(s, "!")

	s, g.dir = strings.CutSuffix(s, "/")
	if g.dir && escapes(s) {
		s = s[:len(s)-1]
	}

	prefix := "(?:[^/]+/)*"
	if strings.Contains(s, "/") {
		prefix = "" // anchored
		s = strings.TrimPrefix(s, "/")
	}

	expr, err := translate(s)
	if err == nil {
		g.re, err = regexp.Compile("(?s)^" + prefix + expr + "$")
	}

	if err != nil {
		return glob{}, false, fmt.Errorf("invalid glob %q: %w", text, err)
	}

	return g, true, nil
}

// trimBlank removes the white space at the end, except for a character that a backslash escapes.
func trimBlank(s string) string {
	short := strings.TrimRightFunc(s, unicode.IsSpace)
	if len(short) == len(s) || !escapes(short) {
		return short
	}

	_, size := utf8.DecodeRuneInString(s[len(short):])

	return s[:len(short)+size]
}

// escapes reports whether s ends with a backslash that escapes the character behind s.
func escapes(s string) bool { return (len(s)-len(strings.TrimRight(s, `\`)))%2 == 1 }

// translate turns a pattern without its "!" and without the slashes at its ends into an expression.
func translate(s string) (string, error) {
	var (
		b      strings.Builder
		braces []bool // for every open brace whether it stands at the start of a component
		start  = true // the next character starts a component
	)

	for s != "" {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]

		switch r {
		case '\\':
			if s == "" {
				return "", errors.New("a backslash at the end")
			}

			r, size = utf8.DecodeRuneInString(s)
			s, start = s[size:], r == '/'

			b.WriteString(regexp.QuoteMeta(string(r)))
		case '*':
			rest := strings.TrimLeft(s, "*")
			component := len(s)-len(rest) == 1 && start && endsComponent(rest, len(braces) > 0)
			s = rest

			switch {
			case !component:
				b.WriteString("[^/]*")
			case strings.HasPrefix(s, "/"):
				b.WriteString("(?:[^/]+/)*")

				s = s[1:]

				continue // still at the start of a component
			default:
				b.WriteString(".+")
			}

			start = false
		case '?':
			b.WriteString("[^/]")

			start = false
		case '[':
			class, rest, err := translateClass(s)
			if err != nil {
				return "", err
			}

			b.WriteString(class)

			s, start = rest, false
		case '{':
			b.WriteString("(?:")

			braces = append(braces, start)
		case '}':
			if len(braces) == 0 {
				return "", errors.New("} without its {")
			}

			b.WriteString(")")

			braces, start = braces[:len(braces)-1], false
		case ',':
			if len(braces) == 0 {
				b.WriteString(",")

				start = false

				break
			}

			b.WriteString("|")

			start = braces[len(braces)-1]
		default:
			b.WriteString(regexp.QuoteMeta(string(r)))

			start = r == '/'
		}
	}

	if len(braces) > 0 {
		return "", errors.New("{ without its }")
	}

	return b.String(), nil
}

// endsComponent reports whether a component ends in front of rest.
func endsComponent(rest string, inBraces bool) bool {
	return rest == "" || rest[0] == '/' || inBraces && (rest[0] == ',' || rest[0] == '}')
}

// translateClass translates the class whose "[" stands in front of s and returns what follows its "]".
func translateClass(s string) (class, rest string, err error) {
	var b strings.Builder

	if strings.HasPrefix(s, "!") || strings.HasPrefix(s, "^") {
		s = s[1:]

		b.WriteString("[^/")
	} else {
		b.WriteString("[")
	}

	// A "]" in the first place is a character of the class.
	for first := true; first || s[0] != ']'; first = false {
		low, after := member(s)
		high := low

		if next, ok := strings.CutPrefix(after, "-"); ok && next != "" && next[0] != ']' {
			high, after = member(next)
		}

		if after == "" {
			return "", "", errors.New("[ without its ]")
		}

		if high < low {
			return "", "", errors.New("a reversed range")
		}

		writeRange(&b, low, high)

		s = after
	}

	if b.Len() == 1 {
		return `[^\x00-\x{10FFFF}]`, s[1:], nil // [/] matches nothing
	}

	b.WriteString("]")

	return b.String(), s[1:], nil
}

// member reads one character of a class; a backslash takes the next one as it is.
func member(s string) (r rune, rest string) {
	s = strings.TrimPrefix(s, `\`)
	r, size := utf8.DecodeRuneInString(s)

	return r, s[size:]
}

// writeRange writes the characters from low to high without the slash, which no class matches.
func writeRange(b *strings.Builder, low, high rune) {
	for _, part := range [][2]rune{{low, min(high, '/'-1)}, {max(low, '/'+1), high}} {
		if part[0] <= part[1] {
			fmt.Fprintf(b, `\x{%x}-\x{%x}`, part[0], part[1])
		}
	}
}
```

In the loop of `translateClass` `s` is never empty when `s[0]` is read: `after == ""` ends the function before.

**Step 5.** Run `go test ./internal/backend/search`. Expected: `ok`.

**Step 6.** Checks: `go vet ./... && golangci-lint run`, `go test -race ./internal/backend/search`, and `git diff --stat -- go.mod go.sum` prints nothing. Commit with the message `Search: matcher for scopes and ignore files, not in use yet`.

### Task 3: Finding a literal in a text

Files: create `internal/backend/search/match.go`, `internal/backend/search/match_test.go`.

Consumes: `glob` (only for the order of the tasks). Produces: `matcher`, `newMatcher`.

**Step 1.** Write `internal/backend/search/match_test.go`:

```go
package search

import (
	"bytes"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// linesOf returns the matching lines of text.
func linesOf(t *testing.T, pattern string, word bool, text string, limit int) []int {
	t.Helper()

	m, err := newMatcher(pattern, word)
	if err != nil {
		t.Fatalf("newMatcher(%q): %v", pattern, err)
	}

	return m.lines([]byte(text), limit)
}

func TestRefusedPatterns(t *testing.T) {
	for pattern, want := range map[string]string{"": "empty", "a\nb": "line break", "a\x00b": "NUL"} {
		if _, err := newMatcher(pattern, false); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("newMatcher(%q) = %v, want an error with %q", pattern, err, want)
		}
	}
}

func TestCase(t *testing.T) {
	for _, c := range []struct {
		pattern, text string
		want          bool
	}{
		{"foo", "a FOO b", true},
		{"Foo", "a foo b", false},
		{"Foo", "a Foo b", true},
		{"k", "K", true},
		{"k", "\u212a", true}, // the Kelvin sign
		{"K", "\u212a", false},
		{"s", "\u017f", true}, // the long s
		{"ks", "K\u017f", true},
		{"kelvin", "\u212aELVIN", true},
		{"ä", "Ä", true},
		{"Ä", "ä", false},
		{"ß", "\u1e9e", true},
		{"ß", "ss", false},
		{"ss", "ß", false},
		{"ı", "I", false}, // the dotless i has no other case
		{"ı", "i", false},
		{"ı", "ı", true},
		{"i", "ı", false},
		{"σ", "ς", true},
		{"größe 1", "GRÖẞE 1", true},
		{"=>", "a => b", true},
		// An invalid byte equals no character.
		{"ä", "\xc3", false},
		{"ä", "\xc3\xc3\xa4", true},
		{"ä\ufffd", "ä\xff", false},
		{"ä\ufffd", "ä\ufffd", true},
	} {
		if got := len(linesOf(t, c.pattern, false, c.text, 10)) == 1; got != c.want {
			t.Errorf("%q in %q = %v, want %v", c.pattern, c.text, got, c.want)
		}
	}
}

func TestWord(t *testing.T) {
	for _, c := range []struct {
		pattern, text string
		want          bool
	}{
		{"foo", "foo", true},
		{"foo", "foo.bar", true},
		{"foo", "foo\u2013", true},
		{"foo", "foox foo", true},
		{"foo", "foo1", false},
		{"foo", "_foo", false},
		{"foo", "éfoo", false},
		{"foo", "foo\u0301", false}, // a mark
		{"foo", "foo\u203f", false}, // Pc
		{"foo", "foo\u2160", false}, // Nl
		{"foo", "foo\u24b6", false}, // Other_Alphabetic
		{"foo", "foo\u200d", false}, // Join_Control
		{"foo", "\xfffoo", false},
		{"foo", "foo\xff", false},
		{"foo", "foo\ufffd", true},
		{"-z", "needle-z", false},
		{"-z", "needle -z", true},
		{"$foo", "a$foo", false},
		{"$foo", "x $foo", true},
		{"foo(", "foo(x", false},
		{"foo(", "foo( x", true},
		{"aa", "aaa aa", true},
		{"aa", "aaa", false},
		{"--", "a---", true}, // after a rejected place the search goes on one character later
		{"ää", "äää ÄÄ", true},
	} {
		if got := len(linesOf(t, c.pattern, true, c.text, 10)) == 1; got != c.want {
			t.Errorf("the word %q in %q = %v, want %v", c.pattern, c.text, got, c.want)
		}
	}
}

func TestLines(t *testing.T) {
	for _, c := range []struct {
		pattern, text string
		limit         int
		want          []int
	}{
		{"x", "x x\n\nx", 10, []int{1, 3}},
		{"x", "a\r\nx\r\nx\r\n", 10, []int{2, 3}},
		{"x", "a\rx\nx\n", 10, []int{1, 2}},
		{"x", "x\nx\nx\n", 2, []int{1, 2}},
		{"x", "", 10, nil},
		// U+0130 gets longer when it is lowered; the lines must not move.
		{"ä", "\u0130\u0130\nÄ\n", 10, []int{2}},
		// A NUL byte anywhere makes a file binary.
		{"x", "\x00\nx\n", 10, nil},
		{"x", "x\nx\n\x00", 10, nil},
	} {
		if got := linesOf(t, c.pattern, false, c.text, c.limit); !slices.Equal(got, c.want) {
			t.Errorf("%q in %q: lines %v, want %v", c.pattern, c.text, got, c.want)
		}
	}
}

func FuzzFoldingAgreesWithRegexp(f *testing.F) {
	for _, seed := range [][2]string{
		{"k", "K\n\u212a\nx"}, {"s", "\u017fS"}, {"ä", "Ä\nä"}, {"ß", "\u1e9e\nss"}, {"ı", "I\ni\nı"},
		{"foo", "FOO\nfOo\nbar"}, {"Foo", "foo\nFoo"}, {"a.b", "axb\na.b"}, {"å", "\u212b\nÅ"}, {"σ", "ς\nΣ"},
	} {
		f.Add(seed[0], seed[1])
	}

	f.Fuzz(func(t *testing.T, pattern, text string) {
		m, err := newMatcher(pattern, false)
		if err != nil || !utf8.ValidString(pattern) || !utf8.ValidString(text) || strings.Contains(text, "\x00") {
			t.Skip()
		}

		flag := "(?i)"
		if strings.ContainsFunc(pattern, isUpper) {
			flag = ""
		}

		re := regexp.MustCompile(flag + regexp.QuoteMeta(pattern))

		var want []int

		for i, line := range strings.Split(text, "\n") {
			if re.MatchString(line) {
				want = append(want, i+1)
			}
		}

		if got := m.lines([]byte(text), len(text)+1); !slices.Equal(got, want) {
			t.Errorf("%q in %q: lines %v, regexp %v", pattern, text, got, want)
		}
	})
}

// hitAt returns the end of pattern when it stands at the start of text, comparing character by
// character, and -1 otherwise.
func hitAt(text []byte, pattern string, exact bool) int {
	end := 0

	for _, want := range pattern {
		got, size := utf8.DecodeRune(text[end:])
		same := got == want

		for r := unicode.SimpleFold(want); !exact && !same && r != want; r = unicode.SimpleFold(r) {
			same = got == r
		}

		if !same || got == utf8.RuneError && size <= 1 {
			return -1
		}

		end += size
	}

	return end
}

// wordAt reports whether a word character or an invalid byte stands at the given end of text.
func wordAt(r rune, size int) bool {
	return size > 0 && (isWord(r) || r == utf8.RuneError && size == 1)
}

func FuzzWordAgreesWithEveryPosition(f *testing.F) {
	for _, seed := range [][2]string{
		{"aa", "aaa aa\naaa"}, {"-z", "needle-z\n-z"}, {"$foo", "a$foo\nx $foo"}, {"foo", "\xfffoo\nfoo\xff\nfoo"},
		{"k", "\u212a k\n\u212ax"}, {"ä", "Ä1\nÄ"}, {"foo(", "foo(x\nfoo( x"}, {"Aa", "aa Aa"}, {"--", "a---"},
	} {
		f.Add(seed[0], []byte(seed[1]))
	}

	f.Fuzz(func(t *testing.T, pattern string, text []byte) {
		m, err := newMatcher(pattern, true)
		if err != nil || !utf8.ValidString(pattern) || bytes.Contains(text, []byte{0}) {
			t.Skip()
		}

		exact := strings.ContainsFunc(pattern, isUpper)

		var want []int

		for i, line := range bytes.Split(text, []byte("\n")) {
			for at := range line {
				end := hitAt(line[at:], pattern, exact)
				if end >= 0 && !wordAt(utf8.DecodeLastRune(line[:at])) && !wordAt(utf8.DecodeRune(line[at+end:])) {
					want = append(want, i+1)

					break
				}
			}
		}

		if got := m.lines(bytes.Clone(text), len(text)+1); !slices.Equal(got, want) {
			t.Errorf("the word %q in %q: lines %v, want %v", pattern, text, got, want)
		}
	})
}
```

**Step 2.** Run `go test ./internal/backend/search`. Expected: it does not compile, `undefined: newMatcher`.

**Step 3.** Write `internal/backend/search/match.go`:

```go
package search

import (
	"bytes"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The only characters outside ASCII that equal an ASCII letter when case is ignored: k and s.
var kelvin, longS = []byte("\u212a"), []byte("\u017f")

// matcher finds the lines of a text that hold a literal. It does not change after newMatcher, so
// several goroutines can use it.
type matcher struct {
	pattern []byte
	word    bool
	// folded holds the characters of the pattern when case is ignored, each as canon returns it. Nil
	// means that the bytes of the pattern are compared.
	folded []rune
	ascii  bool // the pattern is ASCII only
	wide   bool // the pattern has a letter that a character outside ASCII equals
}

// newMatcher prepares a pattern. Case counts when the pattern has an upper-case character.
func newMatcher(pattern string, word bool) (*matcher, error) {
	switch {
	case pattern == "":
		return nil, errors.New("empty pattern")
	case strings.Contains(pattern, "\n"):
		return nil, errors.New("the pattern holds a line break")
	case strings.Contains(pattern, "\x00"):
		return nil, errors.New("the pattern holds a NUL byte")
	}

	m := &matcher{pattern: []byte(pattern), word: word}

	if strings.ContainsFunc(pattern, isUpper) || !strings.ContainsFunc(pattern, hasOtherCase) {
		return m, nil
	}

	m.ascii = true

	for _, r := range pattern {
		m.folded = append(m.folded, canon(r))
		m.ascii = m.ascii && r < utf8.RuneSelf
		m.wide = m.wide || r == 'k' || r == 's'
	}

	return m, nil
}

// lines returns the numbers of the first lines, at most limit, that hold the pattern. A line counts once.
// A text with a NUL byte is binary and has no line. data is changed when case is ignored: its ASCII
// letters are lowered in place, which moves nothing.
func (m *matcher) lines(data []byte, limit int) []int {
	if bytes.IndexByte(data, 0) >= 0 {
		return nil
	}

	index := m.exact

	if m.folded != nil {
		if m.ascii && (!m.wide || !bytes.Contains(data, kelvin) && !bytes.Contains(data, longS)) {
			lowerASCII(data)
		} else {
			index = m.similar
		}
	}

	var found []int

	line, counted := 1, 0 // line is the number of the line at the offset counted

	for from := 0; len(found) < limit; {
		start, end := index(data, from)
		if start < 0 {
			break
		}

		if m.word && !standsAlone(data, start, end) {
			_, size := utf8.DecodeRune(data[start:])
			from = start + size

			continue
		}

		line += bytes.Count(data[counted:start], []byte{'\n'})
		counted = start
		found = append(found, line)

		next := bytes.IndexByte(data[end:], '\n')
		if next < 0 {
			break
		}

		from = end + next + 1
	}

	return found
}

// exact returns the first place of the bytes of the pattern from from on, -1 for none.
func (m *matcher) exact(data []byte, from int) (start, end int) {
	i := bytes.Index(data[from:], m.pattern)
	if i < 0 {
		return -1, -1
	}

	return from + i, from + i + len(m.pattern)
}

// similar is exact with the characters compared one by one and without case. A hit can have another
// length than the pattern.
func (m *matcher) similar(data []byte, from int) (start, end int) {
	for start = from; start < len(data); {
		if end := m.similarAt(data, start); end >= 0 {
			return start, end
		}

		_, size := utf8.DecodeRune(data[start:])
		start += size
	}

	return -1, -1
}

// similarAt returns the end of the pattern when it stands at start, -1 otherwise. An invalid byte equals
// no character.
func (m *matcher) similarAt(data []byte, start int) int {
	at := start

	for _, want := range m.folded {
		r, size := utf8.DecodeRune(data[at:])
		if r == utf8.RuneError && size <= 1 || canon(r) != want {
			return -1
		}

		at += size
	}

	return at
}

func lowerASCII(data []byte) {
	for i, c := range data {
		if 'A' <= c && c <= 'Z' {
			data[i] = c + 'a' - 'A'
		}
	}
}

// canon returns the smallest of the characters that equal r when case is ignored.
func canon(r rune) rune {
	low := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		low = min(low, f)
	}

	return low
}

func hasOtherCase(r rune) bool { return unicode.SimpleFold(r) != r }

func isUpper(r rune) bool { return unicode.In(r, unicode.Lu, unicode.Other_Uppercase) }

// standsAlone reports whether no word character and no invalid byte touches the hit from start to end.
func standsAlone(data []byte, start, end int) bool {
	return !joins(utf8.DecodeLastRune(data[:start])) && !joins(utf8.DecodeRune(data[end:]))
}

// joins says whether a decoded character next to a hit makes it a part of a word. An invalid byte does,
// the end of the text (size 0) does not.
func joins(r rune, size int) bool {
	if r == utf8.RuneError && size <= 1 {
		return size == 1
	}

	return isWord(r)
}

func isWord(r rune) bool {
	if r < utf8.RuneSelf {
		return r == '_' || '0' <= r && r <= '9' || 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z'
	}

	return unicode.In(r, unicode.L, unicode.M, unicode.Nl, unicode.Nd, unicode.Pc, unicode.Other_Alphabetic, unicode.Join_Control)
}
```

**Step 4.** Run `go test ./internal/backend/search`. Expected: `ok`; the seeds of the fuzz tests run with it.

**Step 5.** Fuzz each for a short time: `go test ./internal/backend/search -run '^$' -fuzz FuzzFoldingAgreesWithRegexp -fuzztime 30s` and the same with `FuzzWordAgreesWithEveryPosition`. Expected: no failure. A failure writes a file below `testdata/fuzz`: fix the code, keep the input as a further seed in the test, and delete the file.

**Step 6.** Checks: `go vet ./... && golangci-lint run`, `go test -race ./internal/backend/search`. Commit with the message `Search: literal search with smart case and the word rule, not in use yet`.

### Task 4: Opening files without following a link

Files: create `internal/backend/search/open.go`, `internal/backend/search/open_test.go`.

Consumes: `matcher` (only for the order of the tasks). Produces: `maxFileSize`, `openRoot`, `openDir`, `readFile`, and for tests `put`.

This is a security boundary: the kernel refuses a link at every component at the moment of the open, so no name can lead to a C3 file or out of the root. Take the code below as it is. `syscall.Open` and `syscall.Openat` do not set `O_CLOEXEC` themselves. Do not use `os.Root`, `os.Open` or `golang.org/x/sys` (the latter would change `go.mod`).

**Step 1.** Write `internal/backend/search/open_test.go`:

```go
package search

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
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

func link(t *testing.T, target, name string) {
	t.Helper()

	if err := os.Symlink(target, name); err != nil {
		t.Fatal(err)
	}
}

func mustRoot(t *testing.T, dir string) *os.File {
	t.Helper()

	root, err := openRoot(dir)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { root.Close() })

	return root
}

// content reads dir/name below root; ok is false when the directory or the file is refused.
func content(t *testing.T, root *os.File, dir, name string) (text string, ok bool) {
	t.Helper()

	d := openDir(root, dir)
	if d == nil {
		return "", false
	}
	defer d.Close()

	data, ok := readFile(d, name, nil)

	return string(data), ok
}

func TestLinksAreRefusedAtEveryComponent(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "real/sub/a.txt", "text")
	link(t, "real", filepath.Join(dir, "dirlink"))
	link(t, "sub", filepath.Join(dir, "real", "sublink"))
	link(t, "a.txt", filepath.Join(dir, "real", "sub", "filelink"))
	link(t, "nowhere", filepath.Join(dir, "real", "sub", "dangling"))

	root := mustRoot(t, dir)

	if text, ok := content(t, root, "real/sub", "a.txt"); !ok || text != "text" {
		t.Errorf("a plain file: %q, %v", text, ok)
	}

	for _, c := range [][2]string{
		{"dirlink/sub", "a.txt"}, {"real/sublink", "a.txt"}, {"real/sub", "filelink"}, {"real/sub", "dangling"},
		{"real/none", "a.txt"}, {"real/sub", "none"}, {"real/sub/a.txt", "x"}, {"real", "sub"},
	} {
		if text, ok := content(t, root, c[0], c[1]); ok {
			t.Errorf("%s/%s was read: %q", c[0], c[1], text)
		}
	}

	if _, err := openRoot(filepath.Join(dir, "none")); err == nil {
		t.Error("a missing root was opened")
	}
}

func TestTheRootMayBeALink(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "sub/a.txt", "text")

	name := filepath.Join(t.TempDir(), "root")
	link(t, dir, name)

	if text, ok := content(t, mustRoot(t, name), "sub", "a.txt"); !ok || text != "text" {
		t.Errorf("content = %q, %v", text, ok)
	}
}

func TestOnlyRegularFilesUpToTheLimitAreRead(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "d/limit", strings.Repeat("x", 2_097_152))
	put(t, dir, "d/above", strings.Repeat("x", 2_097_153))
	put(t, dir, "d/secret", "x")

	if err := os.Chmod(filepath.Join(dir, "d", "secret"), 0); err != nil {
		t.Fatal(err)
	}

	if err := syscall.Mkfifo(filepath.Join(dir, "d", "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}

	root := mustRoot(t, dir)
	done := make(chan map[string]int, 1)

	go func() {
		sizes := map[string]int{}

		for _, name := range []string{"limit", "above", "secret", "pipe"} {
			d := openDir(root, "d")
			if data, ok := readFile(d, name, nil); ok {
				sizes[name] = len(data)
			}

			d.Close()
		}

		done <- sizes
	}()

	select {
	case sizes := <-done:
		if os.Geteuid() == 0 {
			delete(sizes, "secret") // root reads every file
		}

		if len(sizes) != 1 || sizes["limit"] != 2_097_152 {
			t.Errorf("sizes = %v, want only the file at the limit", sizes)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("opening a named pipe waits for a writer")
	}
}

// Without O_DIRECTORY the open would wait for a writer.
func TestAPipeInPlaceOfADirectoryIsRefused(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}

	root := mustRoot(t, dir)
	done := make(chan bool, 1)

	go func() {
		d := openDir(root, "pipe")
		done <- d == nil

		if d != nil {
			d.Close()
		}
	}()

	select {
	case refused := <-done:
		if !refused {
			t.Error("a named pipe was opened as a directory")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("opening a named pipe as a directory waits for a writer")
	}
}

func TestReadFileUsesTheBuffer(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "a", "first text")
	put(t, dir, "b", "second")

	root := mustRoot(t, dir)

	data, ok := readFile(root, "a", make([]byte, 0, 4096))
	if !ok || string(data) != "first text" {
		t.Fatalf("a = %q, %v", data, ok)
	}

	again, ok := readFile(root, "b", data)
	if !ok || string(again) != "second" || &again[0] != &data[0] {
		t.Errorf("b = %q, %v; want it in the same buffer", again, ok)
	}

	// The buffer comes back from a failed read too.
	if failed, ok := readFile(root, "none", again); ok || cap(failed) != cap(again) {
		t.Errorf("a failed read: %v, capacity %d", ok, cap(failed))
	}

	// A file can be longer than its size says: those of /proc have the size 0.
	if status, ok := readFile(mustRoot(t, "/proc/self"), "status", nil); !ok || !strings.Contains(string(status), "Name:") {
		t.Errorf("status = %q, %v", status, ok)
	}
}

func closesOnExec(t *testing.T, fd uintptr) bool {
	t.Helper()

	flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_GETFD, 0)
	if errno != 0 {
		t.Fatal(errno)
	}

	return flags&syscall.FD_CLOEXEC != 0
}

// git and the language servers start while a search runs; they must not inherit its handles.
func TestHandlesCloseOnExec(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "a/b/c.txt", "x")

	root := mustRoot(t, dir)

	sub := openDir(root, "a/b")
	if sub == nil {
		t.Fatal("a/b cannot be opened")
	}
	defer sub.Close()

	file, err := openAt(int(sub.Fd()), "c.txt", fileFlags)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = syscall.Close(file) }()

	for name, fd := range map[string]uintptr{"root": root.Fd(), "directory": sub.Fd(), "file": uintptr(file)} {
		if !closesOnExec(t, fd) {
			t.Errorf("the handle of the %s has no FD_CLOEXEC", name)
		}
	}
}
```

**Step 2.** Run `go test ./internal/backend/search`. Expected: it does not compile, `undefined: openRoot`.

**Step 3.** Write `internal/backend/search/open.go`:

```go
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

// openAt opens name in the directory at. The caller closes the handle.
func openAt(at int, name string, flags int) (int, error) {
	for {
		fd, err := syscall.Openat(at, name, flags, 0)
		if !errors.Is(err, syscall.EINTR) {
			return fd, err
		}
	}
}

// openDir opens the directory rel below root, one component per call. The kernel refuses a link at every
// one of them, at the moment of the open, so no check before it can be outrun. It returns nil for
// everything that is no readable directory; os.Root would follow a link that stays inside.
func openDir(root *os.File, rel string) *os.File {
	at, own := int(root.Fd()), false

	for name := range strings.SplitSeq(rel, "/") {
		fd, err := openAt(at, name, dirFlags)

		if own {
			_ = syscall.Close(at)
		}

		if err != nil {
			return nil
		}

		at, own = fd, true
	}

	return os.NewFile(uintptr(at), filepath.Join(root.Name(), rel))
}

// readFile reads the file name of dir into buf, which grows when it is too small. ok is false for
// everything but a readable regular file of at most maxFileSize bytes. data is the buffer in both cases.
func readFile(dir *os.File, name string, buf []byte) (data []byte, ok bool) {
	buf = buf[:0]

	fd, err := openAt(int(dir.Fd()), name, fileFlags)
	if err != nil {
		return buf, false
	}

	defer func() { _ = syscall.Close(fd) }()

	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil || st.Mode&syscall.S_IFMT != syscall.S_IFREG || st.Size > maxFileSize {
		return buf, false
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
			return buf, false
		case n == 0:
			return buf, true
		}

		buf = buf[:len(buf)+n]
	}

	return buf, false
}
```

Every handle has one owner: `openDir` closes each directory on the way once and gives the last one to its caller, `readFile` closes the file in every case.

**Step 4.** Run `go test ./internal/backend/search`. Expected: `ok`.

**Step 5.** Show that the tests bite: remove `syscall.O_NOFOLLOW` from `fileFlags`, run the tests, see `TestLinksAreRefusedAtEveryComponent` fail, restore it; the same with `syscall.O_CLOEXEC` in `dirFlags` and `TestHandlesCloseOnExec`. `git diff` then shows no change to these lines.

**Step 6.** Checks: `go vet ./... && golangci-lint run`, `go test -race ./internal/backend/search`, `GOARCH=arm64 go vet ./internal/backend/search`. Commit with the message `Search: open files component by component without following a link, not in use yet`.

### Task 5: The rules that select a file

Files: create `internal/backend/search/files.go`, `internal/backend/search/files_test.go`.

Consumes: `scope`, `parseScope`, `parseIgnore`, `last`, `openRoot`, `openDir`, `readFile`, `put`. Produces: `cleanNames`, `inOrder`, `comparePaths`, `gitKind`, `folder`, `tree`, `newTree`.

Already in the package: `type glob struct{ re *regexp.Regexp; not, dir bool }`, `type scope struct{ globs []glob; positive bool }`, `parseScope(texts []string) (scope, error)`, `parseIgnore(data []byte) []glob`, `last(globs []glob, rel string, dir bool) *glob`, `maxFileSize`, `openDir(root *os.File, rel string) *os.File` (nil when it cannot be opened), `readFile(dir *os.File, name string, buf []byte) (data []byte, ok bool)`; in `open_test.go` `put(t, root, name, content)`, `link(t, target, name)` and `mustRoot(t, dir) *os.File`.

The rules, applied in this order; the first one that takes a file out decides. All paths are relative to the root.

1. **Exclude** is true for the file or for a directory above it: out. Nothing in an excluded directory is opened, its ignore files neither.
2. For a directory above the file the last glob of the scope that matches that directory starts with `!`: out.
3. The last glob that matches the file starts with `!`: out. No glob matches the file and the scope has a glob without `!`: out.
4. An ignore rule ignores the file or a directory above it: out, with and without a scope.
5. A component of the path starts with `.`, no ignore rule re-includes that component, and no glob without `!` decided in step 3: out.

Ignore files are `.rgignore` and `.ignore` in the root and in every directory between the root and the path, and `.gitignore` only inside a walked repository. All `.rgignore` files come before all `.ignore` files, those before all `.gitignore` files, within one kind the nearest file first, within a file the last matching line.

**Step 1.** Write `internal/backend/search/files_test.go`:

```go
package search

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// selected returns those of names that the rules select in the directory dir.
func selected(t *testing.T, dir string, exclude func(string) bool, globs []string, names ...string) []string {
	t.Helper()

	s, err := parseScope(globs)
	if err != nil {
		t.Fatal(err)
	}

	tr, out := newTree(mustRoot(t, dir), s, exclude), []string{}

	for _, name := range names {
		if tr.selects(name) {
			out = append(out, name)
		}
	}

	return out
}

func wantSelected(t *testing.T, got []string, want ...string) {
	t.Helper()

	if !slices.Equal(got, want) {
		t.Errorf("selected %q, want %q", got, want)
	}
}

func TestCleanNames(t *testing.T) {
	names := []string{
		"a", "a//b", "./c", "x/../d", ".gitignore", "sub/.gitattributes", // kept
		"../x", "/abs", ".", "", ".git", ".git/config", "sub/.git/hooks/x", "bad\xff.txt",
	}

	if got, want := cleanNames(names), []string{"a", "a/b", "c", "d", ".gitignore", "sub/.gitattributes"}; !slices.Equal(got, want) {
		t.Errorf("cleanNames = %q, want %q", got, want)
	}
}

func TestOrderIsByComponent(t *testing.T) {
	want := []string{"a", "a/x", "a/x y", "a-b/x", "a.go", "z/1", "z-1.txt", "é"}
	names := []string{"é", "z-1.txt", "a.go", "a/x y", "z/1", "a-b/x", "a", "a/x", "a.go", "a"}

	if got := inOrder(names); !slices.Equal(got, want) {
		t.Errorf("inOrder = %q, want %q", got, want)
	}
}

func TestScopeSelects(t *testing.T) {
	names := []string{"a/one.txt", "b.txt"}

	for _, c := range []struct{ globs, want []string }{
		{nil, names},
		{[]string{"*.txt"}, names},
		{[]string{"a"}, nil},
		{[]string{"a/"}, nil},
		{[]string{"/a"}, nil},
		{[]string{"./a/**"}, nil},
		{[]string{"a/**"}, names[:1]},
		{[]string{"!a"}, names[1:]},
		{[]string{"!a/**"}, names[1:]},
		// The directory itself is excluded, so nothing below it comes back.
		{[]string{"!a", "a/one.txt"}, nil},
		// Here only what lies below was excluded.
		{[]string{"!a/**", "a/one.txt"}, names[:1]},
		{[]string{"*.txt", "!b.txt"}, names[:1]},
		{[]string{"!b.txt", "*.txt"}, names},
		// Comments and blanks are no globs.
		{[]string{"#x", "!", "  "}, names},
	} {
		if got := selected(t, t.TempDir(), nil, c.globs, names...); !slices.Equal(got, c.want) {
			t.Errorf("%q selects %q, want %q", c.globs, got, c.want)
		}
	}
}

func TestHiddenFilesNeedAPositiveGlob(t *testing.T) {
	names := []string{".github/w.yml", ".hidden", "a/.b/c.yml", "a.txt"}

	for _, c := range []struct{ globs, want []string }{
		{nil, names[3:]},
		{[]string{"!*.txt"}, nil},
		{[]string{".github/**"}, names[:1]},
		{[]string{"**/*.yml"}, []string{names[0], names[2]}},
		{[]string{"**"}, names},
	} {
		if got := selected(t, t.TempDir(), nil, c.globs, names...); !slices.Equal(got, c.want) {
			t.Errorf("%q selects %q, want %q", c.globs, got, c.want)
		}
	}
}

func TestIgnoreFiles(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, ".ignore", "# generated\ngen.go\n!.sample\n/out/\n{broken\n!.h\n")

	names := []string{".h/.y", ".h/x", ".sample", "a.go", "gen.go", "out/deep/y", "out/x", "sub/gen.go", "sub/out/x"}

	wantSelected(t, selected(t, dir, nil, nil, names...), ".h/x", ".sample", "a.go", "sub/out/x")
	// A scope lifts no ignore rule.
	wantSelected(t, selected(t, dir, nil, []string{"**/gen.go"}, names...))
	wantSelected(t, selected(t, dir, nil, []string{"**"}, names...), ".h/.y", ".h/x", ".sample", "a.go", "sub/out/x")
}

func TestPrecedenceOfIgnoreFiles(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, ".ignore", "a.txt\nb.txt\nc.txt\nlast.txt\n!last.txt\nshut/\n")
	put(t, dir, ".rgignore", "sub/b.txt\n!c.txt\n")
	put(t, dir, "sub/.ignore", "!a.txt\n!b.txt\n")
	put(t, dir, "shut/.ignore", "!x.txt\n")
	put(t, dir, "shut/.rgignore", "!x.txt\n")

	wantSelected(t, selected(t, dir, nil, nil, "a.txt", "c.txt", "last.txt", "shut/x.txt", "sub/a.txt", "sub/b.txt"),
		"c.txt",     // .rgignore comes before .ignore
		"last.txt",  // the last matching line of a file
		"sub/a.txt", // the nearest file of one kind; sub/b.txt loses to the .rgignore above
	)
}

func TestIgnoreFilesThatAreNotRead(t *testing.T) {
	outer := t.TempDir()
	put(t, outer, ".ignore", "above.txt\n")

	dir := filepath.Join(outer, "root")
	put(t, dir, ".gitignore", "git.txt\n") // git reads this one for the root
	put(t, dir, "rules", "linked.txt\n")
	put(t, dir, "big/.ignore", "big.txt\n"+strings.Repeat("#", maxFileSize))
	put(t, dir, "excluded/.ignore", "x.txt\n")
	put(t, dir, "directory/.ignore/x", "")
	link(t, "rules", filepath.Join(dir, ".ignore"))

	names := []string{"above.txt", "big/big.txt", "directory/x.txt", "excluded/x.txt", "git.txt", "linked.txt"}
	exclude := func(rel string) bool { return rel == "excluded/.ignore" }

	wantSelected(t, selected(t, dir, exclude, nil, names...), names...)
}

func TestExcludeComesBeforeEveryOtherRule(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, ".ignore", "!secrets\n!key.pem\n")

	names := []string{"a.txt", "key.pem", "secrets/deep/x.txt", "secrets/x.txt"}
	exclude := func(rel string) bool { return rel == "secrets" || strings.HasSuffix(rel, ".pem") }

	for _, globs := range [][]string{nil, {"**"}, {"**", "key.pem", "secrets/x.txt"}} {
		if got := selected(t, dir, exclude, globs, names...); !slices.Equal(got, names[:1]) {
			t.Errorf("%q selects %q, want %q", globs, got, names[:1])
		}
	}
}

// An Exclude that panics must not leave a directory behind that counts as allowed.
func TestAPanicOfExcludeAllowsNothing(t *testing.T) {
	tr := newTree(mustRoot(t, t.TempDir()), scope{}, func(rel string) bool {
		if rel == "d" {
			panic("boom")
		}

		return false
	})

	for i := range 2 {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("call %d: no panic", i)
				}
			}()

			if tr.selects("d/x.txt") {
				t.Errorf("call %d: d/x.txt is selected", i)
			}
		}()
	}
}

func TestGitignoreCountsInAWalkedRepository(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, ".gitignore", "*.log\n!a.log\n")
	put(t, dir, ".ignore", "a.log\n")

	root := mustRoot(t, dir)
	tr := newTree(root, scope{}, nil)

	for _, walked := range []bool{false, true} {
		f := &folder{walked: walked}
		tr.readRules(f, ".", root)

		if got := len(f.ignores[gitKind]) == 1; got != walked {
			t.Errorf("walked %v: .gitignore was read = %v", walked, got)
		}

		if rule := f.rule("b.log", false); (rule != nil && !rule.not) != walked {
			t.Errorf("walked %v: rule for b.log = %+v", walked, rule)
		}

		// .ignore comes first.
		if rule := f.rule("a.log", false); rule == nil || rule.not {
			t.Errorf("walked %v: rule for a.log = %+v", walked, rule)
		}
	}
}
```

**Step 2.** Run `go test ./internal/backend/search`. Expected: it does not compile, `undefined: newTree`.

**Step 3.** Write `internal/backend/search/files.go`:

```go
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
```

**Step 4.** Run `go test -race ./internal/backend/search`. Expected: `ok`.

**Step 5.** Checks: `go vet ./... && golangci-lint run`. Commit with the message `Search: the rules for scope, ignore files and hidden files, not in use yet`.

### Task 6: The walk of nested repositories

Files: create `internal/backend/search/walk.go`, `internal/backend/search/walk_test.go`.

Consumes: `cleanNames`, `inOrder`, `gitKind`, `folder`, `tree`, `newTree`, `openDir`, `readFile`, `parseScope`, `put`. Produces: `tree.names`, `entryLimit`.

Already in the package: `cleanNames(names []string) []string`, `inOrder(names []string) []string`, `type folder struct{ out, hidden, walked bool; ignores [3][]ignoreFile }`, `type tree` with the fields `root`, `scope`, `mu` and `folders map[string]func() *folder` and the methods `judge(rel string) *folder`, `readRules(f *folder, rel string, dir *os.File)` and `selects(rel string) bool`; in the tests `put`, `link`, `mustRoot` and `content(t, root *os.File, dir, name string) (text string, ok bool)`.

git never runs in a submodule or a nested repository, because its configuration can start programs. The walk reads the directories itself, in the goroutine of the search, one repository after the other:

1. A directory is entered only when steps 1, 2 and 4 of task 5 do not take it out.
2. A directory is a repository of its own when git reported it or when it has an entry `.git`. With a hidden component in its path that no ignore rule re-includes it is not entered; a scope does not lift this.
3. Another directory with such a hidden component is entered only when the scope has a glob without `!`.
4. An entry `.git`, file or directory, is never entered or read. Links and entries that are neither directory nor regular file are left out.
5. In a repository of its own the `.gitignore` files above it do not apply.
6. Between two portions of 1,024 entries the walk looks at the context. More than 500,000 entries in one search are an error.
7. A directory that cannot be read is skipped.

**Step 1.** Write `internal/backend/search/walk_test.go`:

```go
package search

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// walkTree lists files and repos of dir and returns the names that are selected and can be read.
func walkTree(ctx context.Context, t *testing.T, dir string, exclude func(string) bool, globs, files, repos []string) ([]string, error) {
	t.Helper()

	s, err := parseScope(globs)
	if err != nil {
		t.Fatal(err)
	}

	root := mustRoot(t, dir)
	tr := newTree(root, s, exclude)

	names, err := tr.names(ctx, files, repos)

	out := []string{}

	for _, name := range names {
		if !tr.selects(name) {
			continue
		}

		if _, ok := content(t, root, path.Dir(name), path.Base(name)); ok {
			out = append(out, name)
		}
	}

	return out, err
}

func wantWalked(t *testing.T, dir string, globs, repos []string, want ...string) {
	t.Helper()

	got, err := walkTree(context.Background(), t, dir, nil, globs, nil, repos)
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("%q in %q: %q, %v; want %q", globs, repos, got, err, want)
	}
}

// lowerEntryLimit sets the bound of entries for one test.
func lowerEntryLimit(t *testing.T, limit int) {
	t.Helper()

	old := entryLimit
	entryLimit = limit

	t.Cleanup(func() { entryLimit = old })
}

func TestWalkOfARepositoryInARepository(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "sub/.git/config", "x")
	put(t, dir, "sub/.gitignore", "# logs\n*.log\n{one,two}.tmp\nd/\n!d/\n")
	put(t, dir, "sub/a.go", "x")
	put(t, dir, "sub/a.log", "x")
	put(t, dir, "sub/one.tmp", "x")
	put(t, dir, "sub/three.tmp", "x")
	put(t, dir, "sub/d/x", "x")
	put(t, dir, "sub/inner/.git", "gitdir: elsewhere")
	put(t, dir, "sub/inner/.gitignore", "b.go\n")
	put(t, dir, "sub/inner/b.log", "x")
	put(t, dir, "sub/inner/b.go", "x")
	put(t, dir, "sub/bad\xff.txt", "x") // a name that is not UTF-8 is in no result

	repos := []string{"sub"}

	wantWalked(t, dir, nil, repos, "sub/a.go", "sub/d/x", "sub/inner/b.log", "sub/three.tmp")
	// Nothing in a .git is ever listed, and no scope lifts an ignore rule.
	wantWalked(t, dir, []string{"**"}, repos,
		"sub/.gitignore", "sub/a.go", "sub/d/x", "sub/inner/.gitignore", "sub/inner/b.log", "sub/three.tmp")
	wantWalked(t, dir, []string{"*.log"}, repos, "sub/inner/b.log")
	wantWalked(t, dir, []string{"!sub/inner"}, repos, "sub/a.go", "sub/d/x", "sub/three.tmp")
}

func TestPrecedenceInAWalkedRepository(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "sub/.gitignore", "a.log\nb.log\n")
	put(t, dir, "sub/deep/.gitignore", "!a.log\n")
	put(t, dir, "sub/.ignore", "!b.log\n!c.log\n")
	put(t, dir, ".rgignore", "sub/c.log\n")

	for _, name := range []string{"a.log", "b.log", "c.log", "deep/a.log"} {
		put(t, dir, "sub/"+name, "x")
	}

	wantWalked(t, dir, nil, []string{"sub"}, "sub/b.log", "sub/deep/a.log")

	// An ignored repository is not walked, whatever the scope says.
	put(t, dir, ".ignore", "/sub/\n")
	wantWalked(t, dir, []string{"**"}, []string{"sub"})
}

func TestHiddenRepositories(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, ".wt/x/a.go", "x")
	put(t, dir, "sub/.h/.git/HEAD", "x")
	put(t, dir, "sub/.h/a.go", "x")
	put(t, dir, "sub/.p/a.go", "x")

	repos := []string{".wt/x", "sub"}

	// A directory without a .git is entered for a positive glob, a repository of its own never.
	wantWalked(t, dir, nil, repos)
	wantWalked(t, dir, []string{"**"}, repos, "sub/.p/a.go")
	wantWalked(t, dir, []string{".wt/**", "sub/.h/a.go"}, repos)

	put(t, dir, ".ignore", "!.wt\n!.h\n")
	wantWalked(t, dir, nil, repos, ".wt/x/a.go", "sub/.h/a.go")
}

// The bound of entries shows which directories are read: only those count.
func TestHiddenDirectoriesAreNotEvenRead(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"sub/a", "sub/.h/x", "sub/.h/y", ".wt/x/a", ".wt/x/b", ".wt/x/c", ".wt/x/d"} {
		put(t, dir, name, "x")
	}

	lowerEntryLimit(t, 2)
	wantWalked(t, dir, nil, []string{".wt/x", "sub"}, "sub/a")

	lowerEntryLimit(t, 3)
	wantWalked(t, dir, []string{"**/a"}, []string{".wt/x"})
}

func TestWhatGitReportsAsARepositoryCanBeSomethingElse(t *testing.T) {
	outside := t.TempDir()
	put(t, outside, "secret.txt", "x")

	dir := t.TempDir()
	put(t, dir, "file", "x")
	put(t, dir, "sub/a.txt", "x")
	link(t, outside, filepath.Join(dir, "link"))
	link(t, outside, filepath.Join(dir, "sub", "dirlink"))
	link(t, filepath.Join(outside, "secret.txt"), filepath.Join(dir, "sub", "filelink"))

	wantWalked(t, dir, nil, []string{"file", "gone", "link", "sub"}, "file", "sub/a.txt")
}

func TestTheStateOfAGitDirectoryMakesNoDifference(t *testing.T) {
	for name, file := range map[string][2]string{
		"empty directory": {".git/", ""},
		"broken file":     {".git", "garbage"},
		"core.worktree":   {".git/config", "[core]\n\tworktree = ../..\n"},
		"info/exclude":    {".git/info/exclude", "a.txt\n"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			put(t, dir, "outside.txt", "x")
			put(t, dir, "sub/a.txt", "x")

			if file[0] == ".git/" {
				if err := os.Mkdir(filepath.Join(dir, "sub", ".git"), 0o755); err != nil {
					t.Fatal(err)
				}
			} else {
				put(t, dir, "sub/"+file[0], file[1])
			}

			wantWalked(t, dir, nil, []string{"sub"}, "sub/a.txt")
		})
	}
}

func TestNamesAreInOrderAndUnique(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a/x.txt", "a/y.txt", "a-b/x.txt", "a.go"} {
		put(t, dir, name, "x")
	}

	got, err := walkTree(context.Background(), t, dir, nil, nil, []string{"a.go", "a-b/x.txt", "a/y.txt", "a.go"}, []string{"a", "a"})
	if want := []string{"a/x.txt", "a/y.txt", "a-b/x.txt", "a.go"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("names = %q, %v; want %q", got, err, want)
	}
}

func TestTheWalkSkipsAnUnreadableDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every directory")
	}

	dir := t.TempDir()
	put(t, dir, "sub/a.txt", "x")
	put(t, dir, "sub/shut/b.txt", "x")

	shut := filepath.Join(dir, "sub", "shut")
	if err := os.Chmod(shut, 0); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.Chmod(shut, 0o700) })

	wantWalked(t, dir, nil, []string{"sub"}, "sub/a.txt")
}

func TestTheWalkIsBounded(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"one/a", "one/b", "two/a", "two/d/b"} {
		put(t, dir, name, "x") // 2 entries in one, 3 in two
	}

	repos := []string{"one", "two"}

	lowerEntryLimit(t, 5)
	wantWalked(t, dir, nil, repos, "one/a", "one/b", "two/a", "two/d/b")

	lowerEntryLimit(t, 4)

	_, err := walkTree(context.Background(), t, dir, nil, nil, nil, repos)
	if want := "nested repositories hold more than 4 entries; hide them with .ignore"; err == nil || err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}

	put(t, dir, ".ignore", "two/\n")
	wantWalked(t, dir, nil, repos, "one/a", "one/b")
}

func TestTheWalkEndsWithItsContext(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "sub/a.txt", "x")
	put(t, dir, "sub/d/b.txt", "x")

	ctx, cancel := context.WithCancel(context.Background())

	exclude := func(rel string) bool {
		if strings.HasPrefix(rel, "sub/d") {
			cancel()
		}

		return false
	}

	if _, err := walkTree(ctx, t, dir, exclude, nil, nil, []string{"sub"}); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want the error of the context", err)
	}
}
```

**Step 2.** Run `go test ./internal/backend/search`. Expected: it does not compile, `undefined: entryLimit`.

**Step 3.** Write `internal/backend/search/walk.go`:

```go
package search

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"unicode/utf8"
)

// portion is how many entries of a directory are read at once.
const portion = 1024

// entryLimit bounds the entries that one search reads in walked directories; their names are in memory.
// Only tests change it.
var entryLimit = 500_000

// walker lists the files of the submodules and nested repositories of one search. git never runs in
// them: their configuration can start programs.
type walker struct {
	*tree

	reported map[string]bool // what git calls a repository
	left     int             // the entries that may still be read
	found    []string
	err      error // the first error; it ends the walk
}

// names returns the paths that may be searched, in the order of the result and each one once: files, and
// what the walk of repos finds.
func (t *tree) names(ctx context.Context, files, repos []string) ([]string, error) {
	w := &walker{tree: t, reported: map[string]bool{}, left: entryLimit, found: cleanNames(files)}

	repos = inOrder(cleanNames(repos))
	for _, rel := range repos {
		w.reported[rel] = true
	}

	for _, rel := range repos {
		// A submodule can have become a file, so its name is a file name too. Everything else that is no
		// regular file is skipped when it is opened.
		w.found = append(w.found, rel)
		w.walk(ctx, rel)
	}

	if w.err != nil {
		return nil, w.err
	}

	return inOrder(w.found), nil
}

// walk adds the files below the directory rel. It follows no link, so it ends.
func (w *walker) walk(ctx context.Context, rel string) {
	if w.err != nil {
		return
	}

	f := w.judge(rel)
	if f.out || f.hidden && (w.reported[rel] || !w.scope.positive) {
		return
	}

	for _, entry := range w.enter(ctx, rel, f) {
		name := path.Join(rel, entry.Name())

		switch {
		case isGit(entry) || !utf8.ValidString(name):
		case entry.IsDir():
			w.walk(ctx, name)
		case entry.Type().IsRegular():
			w.found = append(w.found, name)
		}
	}
}

// enter reads a directory and its ignore files and stores its state for the files below it. It returns
// the entries, none when the directory cannot be read or is a hidden repository of its own.
func (w *walker) enter(ctx context.Context, rel string, f *folder) []fs.DirEntry {
	dir := openDir(w.root, rel)
	if dir == nil {
		return nil
	}
	defer dir.Close()

	entries := w.entries(ctx, dir)
	repo := w.reported[rel] || slices.ContainsFunc(entries, isGit)

	if w.err != nil || repo && f.hidden {
		return nil
	}

	if repo {
		f.ignores[gitKind] = nil // the .gitignore files above belong to another repository
	}

	f.walked = true
	w.readRules(f, rel, dir)

	w.mu.Lock()
	w.folders[rel] = func() *folder { return f }
	w.mu.Unlock()

	return entries
}

// entries reads a directory in portions. One that cannot be read has none. Too many entries and a
// context that is over set w.err.
func (w *walker) entries(ctx context.Context, dir *os.File) []fs.DirEntry {
	var all []fs.DirEntry

	for {
		part, err := dir.ReadDir(portion)
		all = append(all, part...)
		w.left -= len(part)

		switch {
		case w.left < 0:
			w.err = fmt.Errorf("nested repositories hold more than %d entries; hide them with .ignore", entryLimit)

			return nil
		case ctx.Err() != nil:
			w.err = ctx.Err()

			return nil
		case errors.Is(err, io.EOF):
			return all
		case err != nil:
			return nil
		}
	}
}

// isGit reports whether an entry marks its directory as a repository. It is never entered or read.
func isGit(entry fs.DirEntry) bool { return entry.Name() == ".git" }
```

**Step 4.** Run `go test -race ./internal/backend/search`. Expected: `ok`.

**Step 5.** Checks: `go vet ./... && golangci-lint run`. Commit with the message `Search: walk submodules and nested repositories without git, not in use yet`.

### Task 7: The search with its workers

Files: change `internal/backend/search/search.go`; create `internal/backend/search/search_test.go`.

Consumes: `ExecGit.Listing`, `newMatcher`, `matcher`, `parseScope`, `openRoot`, `openDir`, `readFile`, `newTree`, `tree`, `tree.names`, `put`. Produces: `Git`, `Searcher`, `Query`, `Hit`, `Result`, `Searcher.Search`, `maxScan`, `places`, and for tests `s`, `fixture`, `paths`.

Already in the package: `newMatcher(pattern string, word bool) (*matcher, error)`, `(*matcher).lines(data []byte, limit int) []int`, `parseScope(texts []string) (scope, error)`, `openRoot(name string) (*os.File, error)`, `openDir(root *os.File, rel string) *os.File` (nil when it cannot be opened), `readFile(dir *os.File, name string, buf []byte) (data []byte, ok bool)` (data is the buffer also when ok is false), `newTree(root *os.File, globs scope, exclude func(string) bool) *tree`, `(*tree).names(ctx, files, repos []string) ([]string, error)`, `(*tree).selects(rel string) bool`; in the tests `put(t, root, name, content)`. `projcfg.ExecGit` has `Listing`.

The tests of `internal/backend/rg/rg_test.go` move here, without the skip for a missing binary and without the four that are about the process or a regular expression (`TestScanLimitAfterRgExitedIsNotAnError`, `TestSearchThatRgDidNotFinishIsAnError`, `TestRegexQueryMatchesAsRegex`, the missing binary). The old package and its tests stay until task 11.

**Step 1.** Write `internal/backend/search/search_test.go`. Copy these tests unchanged from `internal/backend/rg/rg_test.go`: `TestLiteralSearchReturnsSortedRelativeHits`, `TestPatternIsLiteralNotRegex`, `TestWordMatchSkipsSubstrings`, `TestSmartCase`, `TestGlobsNarrowTheSearch`, `TestLimitTruncatesButCountsAll`, `TestNoMatchIsNotAnError`, `TestGitignoreAndSymlinksStayInside`, `TestPatternBeginningWithADashIsNotAFlag`, `TestCancelledContextIsAnError`, `TestDeadlineIsReported`, `TestScanStopsAtTheLimit`, `TestUnreadableFileDoesNotFailASearch` (its comment becomes `// A file that cannot be read is skipped, the others count.`) and `TestSkippedFilesTakeNoPlaceOfTheLimit`. In front of them stand the helpers, behind them the new tests:

```go
package search

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"MOD/internal/gittest"
	"MOD/internal/projcfg"
)

var s = Searcher{Git: projcfg.ExecGit{Bin: "git"}}

// fixture builds a git repository with a few files and returns its path.
func fixture(t *testing.T, files map[string]string) string {
	t.Helper()
	gittest.Isolate(t)

	dir := gittest.Repo(t)
	for name, content := range files {
		put(t, dir, name, content)
	}

	return dir
}

func paths(hits []Hit) []string {
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = h.Path + ":" + strconv.Itoa(h.Line)
	}

	return out
}

// The moved tests stand here.

// fakeGit lists what a test says and counts the calls.
type fakeGit struct {
	files, repos []string
	err          error
	wait         bool // until the context is over
	dirs         []string
}

func (f *fakeGit) Listing(ctx context.Context, dir string) (files, repos []string, err error) {
	f.dirs = append(f.dirs, dir)

	if f.wait {
		<-ctx.Done()

		return nil, nil, ctx.Err()
	}

	return f.files, f.repos, f.err
}

// manyFiles writes n files with the given number of matching lines and returns a Searcher that lists them.
func manyFiles(t *testing.T, n, lines int) (root string, searcher Searcher) {
	t.Helper()

	root = t.TempDir()
	git := &fakeGit{}

	for i := range n {
		name := fmt.Sprintf("f%04d.txt", i)
		put(t, root, name, strings.Repeat("needle\n", lines))
		git.files = append(git.files, name)
	}

	return root, Searcher{Git: git}
}

func TestRefusedQueries(t *testing.T) {
	root := t.TempDir()
	searcher := Searcher{Git: &fakeGit{}}

	for name, q := range map[string]Query{
		"empty pattern": {Root: root},
		"line break":    {Root: root, Pattern: "a\nb"},
		"NUL byte":      {Root: root, Pattern: "a\x00b"},
		"relative root": {Root: "relative", Pattern: "x"},
		"missing root":  {Root: filepath.Join(root, "none"), Pattern: "x"},
		"invalid glob":  {Root: root, Pattern: "x", Globs: []string{"src/{a"}},
	} {
		q.Limit = 1

		if res, err := searcher.Search(context.Background(), q); err == nil || !reflect.DeepEqual(res, Result{}) {
			t.Errorf("%s: %+v, %v; want an error and an empty result", name, res, err)
		} else if name == "invalid glob" && !strings.Contains(err.Error(), `"src/{a"`) {
			t.Errorf("%s: %v, want the glob in it", name, err)
		}
	}
}

func TestOneGitCallForTheRoot(t *testing.T) {
	root := t.TempDir()
	put(t, root, "a.txt", "needle\n")
	put(t, root, "sub/.git", "gitdir: x\n")
	put(t, root, "sub/b.txt", "needle\n")
	put(t, root, "sub/inner/.git", "gitdir: x\n")
	put(t, root, "sub/inner/c.txt", "needle\n")

	git := &fakeGit{files: []string{"a.txt"}, repos: []string{"sub"}}

	res, err := Searcher{Git: git}.Search(context.Background(), Query{Root: root, Pattern: "needle", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}

	if want := []string{"a.txt:1", "sub/b.txt:1", "sub/inner/c.txt:1"}; !slices.Equal(paths(res.Hits), want) || !slices.Equal(git.dirs, []string{root}) {
		t.Errorf("hits %q after the calls %q; want %q and one call for the root", paths(res.Hits), git.dirs, want)
	}
}

func TestAFailingGitFailsTheSearch(t *testing.T) {
	broken := errors.New("git ls-files: exit status 128: fatal: broken")

	res, err := Searcher{Git: &fakeGit{files: []string{"a"}, err: broken}}.Search(context.Background(), Query{Root: t.TempDir(), Pattern: "x", Limit: 1})
	if err == nil || err.Error() != broken.Error() || !reflect.DeepEqual(res, Result{}) {
		t.Errorf("%+v, %v; want the error of git as it is", res, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	if _, err := (Searcher{Git: &fakeGit{wait: true}}).Search(ctx, Query{Root: t.TempDir(), Pattern: "x", Limit: 1}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want the deadline", err)
	}
}

// Other searches may hold every place; the wait for one must end with the context.
func TestTheWaitForAPlaceEndsWithTheContext(t *testing.T) {
	root, searcher := manyFiles(t, 1, 1)

	for range cap(places) {
		places <- struct{}{}
	}

	defer func() {
		for range cap(places) {
			<-places
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	done := make(chan error, 1)

	go func() {
		_, err := searcher.Search(ctx, Query{Root: root, Pattern: "needle", Limit: 1})
		done <- err
	}()

	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err = %v, want the deadline", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the search waits for a place although its context is over")
	}
}

func TestAContextThatEndsDuringTheScanGivesNoPartOfAResult(t *testing.T) {
	root, searcher := manyFiles(t, 100, 1)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var calls atomic.Int32

	res, err := searcher.Search(ctx, Query{Root: root, Pattern: "needle", Limit: 1000, Exclude: func(string) bool {
		if calls.Add(1) == 40 {
			cancel()
		}

		return false
	}})
	if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(res, Result{}) {
		t.Errorf("%+v, %v; want the error of the context and nothing else", res, err)
	}

	if n := calls.Load(); n >= 100 {
		t.Errorf("the scan went on to the end: %d calls of Exclude", n)
	}
}

// openHandles counts the open file descriptors of this process.
func openHandles(t *testing.T) int {
	t.Helper()

	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}

	return len(entries)
}

func TestAPanicFailsTheSearchAndNothingElse(t *testing.T) {
	var logged bytes.Buffer

	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	root := t.TempDir()
	put(t, root, "a.txt", "needle\n")
	put(t, root, "d/b.txt", "needle\n")
	put(t, root, "sub/c.txt", "needle\n")

	searcher := Searcher{Git: &fakeGit{files: []string{"a.txt", "d/b.txt"}, repos: []string{"sub"}}}
	q := Query{Root: root, Pattern: "needle", Limit: 10}

	search := func() []string {
		res, err := searcher.Search(context.Background(), q)
		if err != nil {
			t.Fatalf("a search without a panic: %v", err)
		}

		return paths(res.Hits)
	}

	want := []string{"a.txt:1", "d/b.txt:1", "sub/c.txt:1"}
	if got := search(); !slices.Equal(got, want) {
		t.Fatalf("hits = %q, want %q", got, want)
	}

	handles := openHandles(t)

	// "sub" is asked in the walk, "a.txt" and the directory "d" in a worker.
	for _, name := range []string{"sub", "a.txt", "d"} {
		logged.Reset()

		bad := q
		bad.Exclude = func(rel string) bool {
			if rel == name {
				panic("boom")
			}

			return false
		}

		res, err := searcher.Search(context.Background(), bad)
		if err == nil || !reflect.DeepEqual(res, Result{}) {
			t.Errorf("%s: %+v, %v; want an error", name, res, err)
		}

		if text := logged.String(); !strings.Contains(text, "boom") || !strings.Contains(text, "goroutine ") {
			t.Errorf("%s: the log has no panic with its stack: %q", name, text)
		}

		if n := openHandles(t); n != handles || len(places) != 0 {
			t.Errorf("%s: %d open handles, before %d; %d places taken", name, n, handles, len(places))
		}

		if got := search(); !slices.Equal(got, want) {
			t.Errorf("%s: the next search finds %q, want %q", name, got, want)
		}
	}
}

func TestEveryHandleIsClosed(t *testing.T) {
	root := t.TempDir()
	git := &fakeGit{repos: []string{"sub"}}

	for i := range 40 {
		name := fmt.Sprintf("d%02d/deep/a.txt", i)
		put(t, root, name, "needle\n")
		put(t, root, "sub/"+name, "needle\n")

		git.files = append(git.files, name, fmt.Sprintf("d%02d/missing.txt", i))
	}

	q := Query{Root: root, Pattern: "needle", Limit: 100}

	before := openHandles(t)

	res, err := Searcher{Git: git}.Search(context.Background(), q)
	if err != nil || res.Total != 80 {
		t.Fatalf("%+v, %v; want 80 hits", res, err)
	}

	if after := openHandles(t); after != before {
		t.Errorf("%d open handles, before the search %d", after, before)
	}
}

func TestTheNumberOfWorkersChangesNothing(t *testing.T) {
	root, searcher := manyFiles(t, 400, 20) // 8000 matches
	q := Query{Root: root, Pattern: "needle", Limit: 30, Skip: func(rel string) bool { return rel < "f0002" }}

	old := runtime.GOMAXPROCS(1)
	one, err := searcher.Search(context.Background(), q)

	runtime.GOMAXPROCS(max(old, 8))
	defer runtime.GOMAXPROCS(old)

	if err != nil {
		t.Fatal(err)
	}

	if one.Total != maxScan || len(one.Hits) != 30 || one.Skipped != 40 || one.Hits[0] != (Hit{Path: "f0002.txt", Line: 1}) {
		t.Fatalf("one worker: total %d, %d hits, skipped %d, first %+v", one.Total, len(one.Hits), one.Skipped, one.Hits[0])
	}

	for range 20 {
		if many, err := searcher.Search(context.Background(), q); err != nil || !reflect.DeepEqual(many, one) {
			t.Fatalf("many workers: total %d, skipped %d, %v; want the result of one", many.Total, many.Skipped, err)
		}
	}
}

func TestTheScanLimitInTheMiddleOfAGroup(t *testing.T) {
	root, searcher := manyFiles(t, 40, 300) // the 5000th match is line 200 of the 17th file

	res, err := searcher.Search(context.Background(), Query{Root: root, Pattern: "needle", Limit: 10_000})
	if err != nil {
		t.Fatal(err)
	}

	if last := res.Hits[len(res.Hits)-1]; res.Total != 5000 || len(res.Hits) != 5000 || last != (Hit{Path: "f0016.txt", Line: 200}) || res.Truncated {
		t.Errorf("total %d, %d hits, last %+v, truncated %v", res.Total, len(res.Hits), last, res.Truncated)
	}
}

func TestLimitSkipAndTruncated(t *testing.T) {
	root, searcher := manyFiles(t, 4, 3)
	first := func(rel string) bool { return rel == "f0000.txt" }
	all := func(string) bool { return true }

	for name, c := range map[string]struct {
		limit     int
		skip      func(string) bool
		hits      int
		skipped   int
		truncated bool
	}{
		"room for all":         {12, nil, 12, 0, false},
		"one too many":         {11, nil, 11, 0, true},
		"skipped take no room": {9, first, 9, 3, false},
		"skipped and too many": {8, first, 8, 3, true},
		"everything skipped":   {1, all, 0, 12, false},
	} {
		res, err := searcher.Search(context.Background(), Query{Root: root, Pattern: "needle", Limit: c.limit, Skip: c.skip})
		if err != nil || res.Total != 12 || len(res.Hits) != c.hits || res.Skipped != c.skipped || res.Truncated != c.truncated {
			t.Errorf("%s: total %d, %d hits, skipped %d, truncated %v, %v", name, res.Total, len(res.Hits), res.Skipped, res.Truncated, err)
		}
	}

	// Behind skipped matches there may be hits that were never read. The limit is above the total, so
	// only the skipped matches can set Truncated.
	root, searcher = manyFiles(t, 2, maxScan)

	res, err := searcher.Search(context.Background(), Query{Root: root, Pattern: "needle", Limit: 10_000, Skip: first})
	if err != nil || res.Total != maxScan || res.Skipped != maxScan || len(res.Hits) != 0 || !res.Truncated {
		t.Errorf("at the scan limit: total %d, skipped %d, truncated %v, %v", res.Total, res.Skipped, res.Truncated, err)
	}
}

func TestNoGroupIsHandedOutBehindTheScanLimit(t *testing.T) {
	root, searcher := manyFiles(t, 64, maxScan)

	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))

	var asked atomic.Int32

	res, err := searcher.Search(context.Background(), Query{Root: root, Pattern: "needle", Limit: 1, Exclude: func(string) bool {
		asked.Add(1)

		return false
	}})

	// The first group of 16 files, and the ignore files of the root.
	if n := asked.Load(); err != nil || res.Total != maxScan || n != 16+2 {
		t.Errorf("total %d, %v; Exclude was asked %d times, want 18", res.Total, err, n)
	}
}
```

**Step 2.** Run `go test ./internal/backend/search`. Expected: it does not compile, `undefined: Searcher`.

**Step 3.** `internal/backend/search/search.go` becomes:

```go
// Package search is the text search backend: it searches the files that git lists in the process and
// returns places in files, never source text.
package search

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sync"
)

const (
	// maxScan bounds how many matches one search counts. Beyond it the search stops and Total is a lower
	// bound.
	maxScan = 5000
	// groupSize is how many files of the list a worker takes at once.
	groupSize = 16
)

// places bounds the groups that are worked on at once over all searches of the process, and with them the
// files in memory.
var places = make(chan struct{}, runtime.GOMAXPROCS(0))

// buffers hold one file each. A worker has one only while it has a place.
var buffers = sync.Pool{New: func() any { return new([]byte) }}

// Git lists the files of a working tree; projcfg.ExecGit implements it.
type Git interface {
	Listing(ctx context.Context, dir string) (files, repos []string, err error)
}

// Searcher searches the working trees that Git lists.
type Searcher struct{ Git Git }

// Query is one search.
type Query struct {
	Root    string // absolute; paths of hits are relative to it
	Pattern string // always a literal
	// Word only accepts matches that are whole words.
	Word bool
	// Globs narrow the search to files that match one of them: gitignore syntax relative to Root, with
	// braces. A leading ! excludes, and the last match wins.
	Globs []string
	// Limit is the number of hits to return; further hits are only counted.
	Limit int
	// Exclude names the files and directories that are never opened and never counted. It decides
	// before every other rule and is called from several goroutines. Nil excludes nothing.
	Exclude func(rel string) bool
	// Skip names the files whose matches are counted in Result.Skipped and are no hits. Nil keeps all.
	Skip func(rel string) bool
}

// Hit is one matching line.
type Hit struct {
	Path string
	Line int
}

// Result of a search. Hits are ordered by path, component by component, and line.
type Result struct {
	Hits []Hit
	// Total counts all matches seen; it is a lower bound when Truncated and the scan limit was reached.
	Total     int
	Truncated bool
	// Skipped counts the matches of Total that Query.Skip left out.
	Skipped int
}

// Search runs q. A search without matches is a result, not an error. A file or directory that cannot be
// read is skipped; everything else that keeps the search from covering what q selects is an error, and
// then the result is empty.
func (s Searcher) Search(ctx context.Context, q Query) (res Result, err error) {
	defer func() {
		if v := recover(); v != nil {
			res, err = Result{}, panicked(v)
		}
	}()

	if !filepath.IsAbs(q.Root) {
		return Result{}, fmt.Errorf("text search: root %q is not absolute", q.Root)
	}

	m, err := newMatcher(q.Pattern, q.Word)
	if err != nil {
		return Result{}, fmt.Errorf("text search: %w", err)
	}

	globs, err := parseScope(q.Globs)
	if err != nil {
		return Result{}, fmt.Errorf("text search: %w", err)
	}

	files, repos, err := s.Git.Listing(ctx, q.Root)
	if err != nil {
		return Result{}, err
	}

	root, err := openRoot(q.Root)
	if err != nil {
		return Result{}, fmt.Errorf("text search: %w", err)
	}
	defer root.Close()

	t := newTree(root, globs, q.Exclude)

	names, err := t.names(ctx, files, repos)
	if err != nil {
		return Result{}, err
	}

	run := &scan{tree: t, matcher: m, names: names, groups: make([]*groupHits, (len(names)+groupSize-1)/groupSize)}
	if err := run.wait(ctx); err != nil {
		return Result{}, err
	}

	return run.merge(q), nil
}

// panicked logs a recovered panic with its stack and returns the error of the search. The daemon goes on.
func panicked(v any) error {
	log.Printf("text search: panic: %v\n%s", v, debug.Stack())

	return errors.New("the text search failed with an internal error")
}

// fileHits are the matching lines of one file.
type fileHits struct {
	rel   string
	lines []int
}

// groupHits is the result of one group of files.
type groupHits struct {
	files []fileHits
	total int
}

// scan hands the list out in groups. Its fields above mu do not change while the workers run.
type scan struct {
	tree    *tree
	matcher *matcher
	names   []string

	mu     sync.Mutex
	groups []*groupHits // the finished groups, in the order of the list; nil for the others
	handed int          // the groups handed out: always the first ones
	front  int          // the finished groups at the front
	total  int          // the matches in these
	err    error        // of a worker that panicked
}

// wait runs the workers to their end. A context that is over then is an error, whatever was found.
func (s *scan) wait(ctx context.Context) error {
	var wg sync.WaitGroup

	for range min(runtime.GOMAXPROCS(0), len(s.groups)) {
		wg.Go(func() { s.work(ctx) })
	}

	wg.Wait()

	if s.err != nil {
		return s.err
	}

	return ctx.Err()
}

// work searches groups until none is left. A panic ends this worker and the search, not the daemon.
func (s *scan) work(ctx context.Context) {
	o := &opener{root: s.tree.root}
	defer o.close()

	defer func() {
		if v := recover(); v != nil {
			err := panicked(v)

			s.mu.Lock()
			s.err = err
			s.mu.Unlock()
		}
	}()

	for s.group(ctx, o) {
	}
}

// group takes a place, searches the next group and gives the place back. It returns false when there is
// no group left or the context is over.
func (s *scan) group(ctx context.Context, o *opener) bool {
	select {
	case places <- struct{}{}:
	case <-ctx.Done():
		return false
	}

	defer func() { <-places }()

	n, ok := s.next()
	if !ok {
		return false
	}

	buf, _ := buffers.Get().(*[]byte)
	defer buffers.Put(buf)

	found := &groupHits{}

	for _, rel := range s.names[n*groupSize : min((n+1)*groupSize, len(s.names))] {
		if ctx.Err() != nil {
			return false
		}

		if !s.tree.selects(rel) {
			continue
		}

		data, ok := o.read(rel, *buf)
		*buf = data

		if !ok {
			continue
		}

		if lines := s.matcher.lines(data, maxScan); len(lines) > 0 {
			found.files = append(found.files, fileHits{rel: rel, lines: lines})
			found.total += len(lines)
		}
	}

	s.finish(n, found)

	return true
}

// next hands out a group. There is none after a panic, and none when the finished groups at the front
// already hold as many matches as the merge reads.
func (s *scan) next() (n int, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.err != nil || s.total >= maxScan || s.handed == len(s.groups) {
		return 0, false
	}

	s.handed++

	return s.handed - 1, true
}

// finish stores the result of a group.
func (s *scan) finish(n int, found *groupHits) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.groups[n] = found

	for s.front < len(s.groups) && s.groups[s.front] != nil {
		s.total += s.groups[s.front].total
		s.front++
	}
}

// merge counts the matches in the order of the list, so that the result does not depend on which worker
// was faster. It runs in one goroutine, and so does q.Skip.
func (s *scan) merge(q Query) (res Result) {
	for _, group := range s.groups[:s.front] {
		for _, file := range group.files {
			skip := q.Skip != nil && q.Skip(file.rel)

			for _, line := range file.lines {
				res.Total++

				switch {
				case skip:
					res.Skipped++
				case len(res.Hits) < q.Limit:
					res.Hits = append(res.Hits, Hit{Path: file.rel, Line: line})
				default:
					res.Truncated = true
				}

				if res.Total >= maxScan {
					// Behind skipped matches there may be hits that were never read.
					res.Truncated = res.Truncated || res.Total > q.Limit || res.Skipped > 0

					return res
				}
			}
		}
	}

	return res
}

// opener reads the files of one worker. It keeps the handle of the last directory, because the next files
// of the list mostly lie in the same one.
type opener struct {
	root *os.File
	rel  string
	dir  *os.File // nil when rel cannot be opened
}

func (o *opener) read(rel string, buf []byte) (data []byte, ok bool) {
	dir := o.directory(path.Dir(rel))
	if dir == nil {
		return buf, false
	}

	return readFile(dir, path.Base(rel), buf)
}

func (o *opener) directory(rel string) *os.File {
	if rel == "." {
		return o.root
	}

	if rel != o.rel {
		o.close()
		o.rel, o.dir = rel, openDir(o.root, rel)
	}

	return o.dir
}

// close closes the directory; the root belongs to Search.
func (o *opener) close() {
	if o.dir != nil {
		o.dir.Close()
	}

	o.rel, o.dir = "", nil
}
```

**Step 4.** Run `go test -race ./internal/backend/search`. Expected: `ok`. Run it once more with `-count=5`.

**Step 5.** Checks: `go vet ./... && golangci-lint run`; `go list -f '{{.Imports}}' ./internal/backend/search` prints neither `os/exec` nor `internal/projcfg`. Commit with the message `Search: search the listed files with workers, not in use yet`.

### Task 8: Tests with real repositories and a watch on C3 files

Files: create `internal/backend/search/repo_test.go`.

Consumes: `Searcher.Search`, `maxScan`, `s`, `fixture`, `put`, `ExecGit.Listing`. Produces: `found`, `nest`, `verified search`.

Already in the tests of the package: `s` (a `Searcher` over the real git), `fixture(t, files map[string]string) string` (a new repository, nothing committed), `paths(hits []Hit) []string` (path:line), `fakeGit` with the field `files`, `put(t, root, name, content)`, `link(t, target, name)`.

This task changes no behavior. Its tests describe the finished search on repositories that git made, so they pass at the first run. One that fails shows a defect of the tasks 1 to 7: fix it in the file it belongs to, in this commit, and name it in the report of the task. Do not change an expectation.

**Step 1.** Write `internal/backend/search/repo_test.go`:

```go
package search

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"MOD/internal/dataclass"
	"MOD/internal/gittest"
)

const needle = "needle\n"

// found returns the files of root with a hit for needle, in the order of the result.
func found(t *testing.T, root string, globs ...string) []string {
	t.Helper()

	res, err := s.Search(context.Background(), Query{Root: root, Pattern: "needle", Globs: globs, Limit: maxScan})
	if err != nil {
		t.Fatal(err)
	}

	out := []string{}
	for _, hit := range res.Hits {
		out = append(out, hit.Path)
	}

	return slices.Compact(out)
}

func wantFound(t *testing.T, root string, globs []string, want ...string) {
	t.Helper()

	if got := found(t, root, globs...); !slices.Equal(got, want) {
		t.Errorf("%q finds %q, want %q", globs, got, want)
	}
}

// nest makes a repository with one commit in parent/rel. After a commit of the parent it is a submodule.
func nest(t *testing.T, parent, rel string, files map[string]string) {
	t.Helper()

	dir := filepath.Join(parent, rel)
	gittest.Run(t, parent, "init", "-q", dir)

	for name, content := range files {
		put(t, dir, name, content)
	}

	gittest.CommitAll(t, dir, "nested")
}

func remove(t *testing.T, name string) {
	t.Helper()

	if err := os.RemoveAll(name); err != nil {
		t.Fatal(err)
	}
}

func TestWhichFilesOfARepositoryAreSearched(t *testing.T) {
	root := fixture(t, map[string]string{
		".gitignore": "*.log\nout/\n.ignore\n", ".ignore": "gen.go\n",
		"a.txt": needle, "tracked.log": needle, "local.log": needle, "out/x.txt": needle, "gen.go": needle,
		".hidden": needle, ".github/w.yml": needle, "deleted.txt": needle,
	})
	gittest.Run(t, root, "add", "-f", "tracked.log")
	gittest.CommitAll(t, root, "init")
	remove(t, filepath.Join(root, "deleted.txt"))
	put(t, root, "new.txt", needle)

	wantFound(t, root, nil, "a.txt", "new.txt", "tracked.log")
	wantFound(t, root, []string{"*.log"}, "tracked.log")
	wantFound(t, root, []string{"out/**"})
	wantFound(t, root, []string{"**/gen.go"})
	wantFound(t, root, []string{".github/**"}, ".github/w.yml")
	wantFound(t, root, []string{"**/*.yml"}, ".github/w.yml")
	wantFound(t, root, []string{"**"}, ".github/w.yml", ".hidden", "a.txt", "new.txt", "tracked.log")

	res, err := s.Search(context.Background(), Query{Root: root, Pattern: "repositoryformatversion", Globs: []string{"**", ".git/config"}, Limit: 1})
	if err != nil || res.Total != 0 {
		t.Errorf(".git/config: %+v, %v; want nothing", res, err)
	}
}

func TestSpecialFiles(t *testing.T) {
	root := fixture(t, map[string]string{
		"above.txt":     needle + strings.Repeat("x", maxFileSize+1-len(needle)),
		"bad\xff.txt":   needle,
		"limit.txt":     needle + strings.Repeat("x", maxFileSize-len(needle)),
		"nul-first.bin": "\x00" + needle,
		"nul-last.bin":  needle + strings.Repeat("x", 1<<20) + "\x00",
		"utf16.txt":     "\xff\xfen\x00e\x00e\x00d\x00l\x00e\x00\n\x00",
	})

	wantFound(t, root, nil, "limit.txt")
}

func TestTrackedFilesThatWereReplaced(t *testing.T) {
	root := fixture(t, map[string]string{"d/x.txt": needle, "other/x.txt": needle, "pipe.txt": needle, "s.txt": needle})
	link(t, "other/x.txt", filepath.Join(root, "waslink"))
	gittest.CommitAll(t, root, "init")

	// A link in place of a directory, a file in place of a link and a named pipe in place of a file.
	for _, name := range []string{"d", "waslink", "pipe.txt"} {
		remove(t, filepath.Join(root, name))
	}

	link(t, "other", filepath.Join(root, "d"))
	put(t, root, "waslink", needle)

	if err := syscall.Mkfifo(filepath.Join(root, "pipe.txt"), 0o600); err != nil {
		t.Fatal(err)
	}

	type answer struct {
		res Result
		err error
	}

	done := make(chan answer, 1)

	go func() {
		res, err := s.Search(context.Background(), Query{Root: root, Pattern: "needle", Limit: 10})
		done <- answer{res, err}
	}()

	select {
	case got := <-done:
		if want := []string{"other/x.txt:1", "s.txt:1", "waslink:1"}; got.err != nil || !slices.Equal(paths(got.res.Hits), want) {
			t.Errorf("hits = %q, %v; want %q", paths(got.res.Hits), got.err, want)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the search waits for a writer of the named pipe")
	}
}

func TestAnUnmergedFileCountsOnce(t *testing.T) {
	root := fixture(t, map[string]string{"f.txt": "base\n"})
	gittest.CommitAll(t, root, "base")
	gittest.Run(t, root, "tag", "base")
	gittest.Run(t, root, "checkout", "-q", "-b", "other")
	put(t, root, "f.txt", "theirs\n")
	gittest.CommitAll(t, root, "theirs")
	gittest.Run(t, root, "checkout", "-q", "main")
	put(t, root, "f.txt", needle)
	gittest.CommitAll(t, root, "ours")
	gittest.Run(t, root, "read-tree", "-m", "base", "main", "other")

	res, err := s.Search(context.Background(), Query{Root: root, Pattern: "needle", Limit: 10})
	if err != nil || res.Total != 1 {
		t.Errorf("%+v, %v; want one hit", res, err)
	}
}

func TestSubmodulesAndNestedRepositories(t *testing.T) {
	outside := t.TempDir()
	put(t, outside, "secret.txt", needle)

	root := fixture(t, map[string]string{"a.go": needle, "sub-b/x.txt": needle, "sub.go": needle})

	nest(t, root, "sub", map[string]string{".gitignore": "*.log\n", "x.txt": needle})
	put(t, root, "sub/tracked.log", needle)
	gittest.Run(t, filepath.Join(root, "sub"), "add", "-f", "tracked.log")
	gittest.Run(t, filepath.Join(root, "sub"), "commit", "-q", "-m", "tracked although ignored")

	nest(t, root, "empty", map[string]string{"x.txt": needle})
	nest(t, root, "moved", map[string]string{"x.txt": needle})
	nest(t, root, ".hid", map[string]string{"x.txt": needle})
	gittest.CommitAll(t, root, "init")

	// One submodule is not checked out, one was replaced by a link out of the root.
	remove(t, filepath.Join(root, "empty"))

	if err := os.Mkdir(filepath.Join(root, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}

	remove(t, filepath.Join(root, "moved"))
	link(t, outside, filepath.Join(root, "moved"))

	// Not known to the parent; its info/exclude is not read.
	nest(t, root, "nested", map[string]string{"y.txt": "x\n"})
	put(t, root, "nested/.git/info/exclude", "x.txt\n")
	put(t, root, "nested/x.txt", needle)

	want := []string{"a.go", "nested/x.txt", "sub/x.txt", "sub-b/x.txt", "sub.go"}

	wantFound(t, root, nil, want...)
	wantFound(t, root, []string{"**"}, want...)
	wantFound(t, root, []string{".hid/**"})

	put(t, root, ".ignore", "!.hid\n/nested/\n")
	wantFound(t, root, nil, ".hid/x.txt", "a.go", "sub/x.txt", "sub-b/x.txt", "sub.go")
}

// watchOpens reports which of the files were opened since its last call.
func watchOpens(t *testing.T, files ...string) (opened func() []string) {
	t.Helper()

	fd, err := syscall.InotifyInit1(syscall.IN_NONBLOCK | syscall.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = syscall.Close(fd) })

	names := map[uint32]string{}

	for _, file := range files {
		watch, err := syscall.InotifyAddWatch(fd, file, syscall.IN_OPEN)
		if err != nil {
			t.Fatal(err)
		}

		names[uint32(watch)] = file
	}

	return func() []string {
		t.Helper()

		var out []string

		buf := make([]byte, 64<<10)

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
				out = append(out, names[binary.NativeEndian.Uint32(buf[at:])])
			}
		}
	}
}

// excludeSecrets is what the lenses set for the C3 pattern **/secrets.
func excludeSecrets(rel string) bool {
	class, _ := dataclass.Rules{C3: []string{"**/secrets"}}.Of(rel)

	return class == dataclass.C3
}

func TestNoC3FileIsOpened(t *testing.T) {
	root := fixture(t, map[string]string{"a.txt": needle, "secrets/key.txt": needle, "secrets/.ignore": "x\n"})
	link(t, "secrets/key.txt", filepath.Join(root, "open.txt"))
	link(t, "secrets", filepath.Join(root, "dir"))
	nest(t, root, "sub", map[string]string{"b.txt": needle, "secrets/key.txt": needle})
	gittest.CommitAll(t, root, "init")

	normal := filepath.Join(root, "a.txt")
	opened := watchOpens(t, normal,
		filepath.Join(root, "secrets", "key.txt"), filepath.Join(root, "secrets", ".ignore"), filepath.Join(root, "sub", "secrets", "key.txt"))

	for _, c := range []struct {
		globs, want []string
		opens       bool // of the normal file
	}{
		{nil, []string{"a.txt:1", "sub/b.txt:1"}, true},
		{[]string{"**"}, []string{"a.txt:1", "sub/b.txt:1"}, true},
		{[]string{"**/key.txt"}, nil, false},
		{[]string{"**", "secrets/key.txt", "sub/secrets/key.txt"}, []string{"a.txt:1", "sub/b.txt:1"}, true},
		{[]string{"open.txt", "dir/**"}, nil, false},
	} {
		opened()

		res, err := s.Search(context.Background(), Query{Root: root, Pattern: "needle", Globs: c.globs, Limit: 10, Exclude: excludeSecrets})
		if err != nil || !slices.Equal(paths(res.Hits), c.want) || res.Total != len(c.want) {
			t.Errorf("%q: hits %q, total %d, %v; want %q", c.globs, paths(res.Hits), res.Total, err, c.want)
		}

		var want []string
		if c.opens {
			want = []string{normal}
		}

		if got := opened(); !slices.Equal(got, want) {
			t.Errorf("%q opened %q, want %q", c.globs, got, want)
		}
	}
}

// A file that becomes a link to a C3 file while searches run never leads to it.
func TestASwappedFileNeverOpensAC3File(t *testing.T) {
	root := t.TempDir()
	put(t, root, "swap.txt", needle)
	put(t, root, "secrets/key.txt", needle)

	opened := watchOpens(t, filepath.Join(root, "secrets", "key.txt"))
	stop := make(chan struct{})

	var wg sync.WaitGroup

	wg.Go(func() {
		next := filepath.Join(root, "next")

		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}

			err := os.Symlink("secrets/key.txt", next)
			if i%2 == 1 {
				err = errors.Join(os.Remove(next), os.WriteFile(next, []byte(needle), 0o600))
			}

			if err = errors.Join(err, os.Rename(next, filepath.Join(root, "swap.txt"))); err != nil {
				t.Error(err)

				return
			}
		}
	})

	searcher, hits := Searcher{Git: &fakeGit{files: []string{"secrets/key.txt", "swap.txt"}}}, 0

	for range 2000 {
		res, err := searcher.Search(context.Background(), Query{Root: root, Pattern: "needle", Limit: 10, Exclude: excludeSecrets})
		if err != nil {
			t.Error(err)

			break
		}

		hits += res.Total
	}

	close(stop)
	wg.Wait()

	if got := opened(); len(got) != 0 {
		t.Errorf("opened %q", got)
	}

	if hits == 0 || hits == 2000 {
		t.Errorf("%d of 2000 searches found the file; the swap did not meet them", hits)
	}
}
```

In the swap the link is made in every round and replaced by a file in every second one, so the file name exists all the time.

**Step 2.** Run `go test -race ./internal/backend/search`. Expected: `ok`.

**Step 3.** Show that the watch bites: remove `syscall.O_NOFOLLOW` from `fileFlags` in `open.go`, run `go test ./internal/backend/search -run 'C3File'`, see both tests fail, and restore the line.

**Step 4.** Checks: `go vet ./... && golangci-lint run`, `go test -race -count=3 ./internal/backend/search`. Commit with the message `Search: tests with real repositories and a watch on C3 files`.

### Task 9: The comparison with a real ripgrep

Files: create `internal/backend/search/live_test.go`.

Consumes: `verified search`, `found`, `nest`, `put`, `s`, `maxScan`, `comparePaths`. Produces: `comparison test`.

The test runs only when `AIDEVASSIST_LIVE_RG` names a binary, and it is skipped otherwise, also in CI. The caller runs it with ripgrep 16.0.0 after the tasks. This task only writes it: with the variable unset it must compile, pass the linter and be skipped.

- On this repository 200 patterns, with and without `Word`, without globs and with a set of globs, give the same hits in the same order. Hits in files that git ignores are left out on both sides, and for a query with globs also those in a hidden file or below a hidden directory, because the spec differs there.
- In a synthetic repository the files for which the spec differs lie in the directory `differs`; its hits are left out of the comparison and checked one by one on both sides. All ignored and hidden files outside of it have names that no positive glob of the comparison matches.

**Step 1.** Write `internal/backend/search/live_test.go`:

```go
package search

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"MOD/internal/gittest"
	"MOD/internal/proc"
)

// liveRG returns the ripgrep binary to compare with.
func liveRG(t *testing.T) string {
	t.Helper()

	bin := os.Getenv("AIDEVASSIST_LIVE_RG")
	if bin == "" {
		t.Skip("AIDEVASSIST_LIVE_RG names no ripgrep binary")
	}

	return bin
}

// rgHits asks ripgrep with the flags that the daemon used before this package.
func rgHits(t *testing.T, bin string, q Query) []Hit {
	t.Helper()

	args := []string{"--json", "--no-config", "--sort", "path", "--smart-case", "--max-filesize", "2M", "--fixed-strings"}
	if q.Word {
		args = append(args, "--word-regexp")
	}

	for _, g := range q.Globs {
		args = append(args, "--glob", g)
	}

	cmd := exec.Command(bin, append(args, "--regexp", q.Pattern, "--", ".")...)
	cmd.Dir, cmd.Env = q.Root, proc.Env("LC_ALL=C")

	out, err := cmd.Output()

	// 1 says that nothing matched.
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() != 1 {
		t.Fatalf("%q, globs %q: %v: %s", q.Pattern, q.Globs, err, exit.Stderr)
	} else if err != nil && !ok {
		t.Fatal(err)
	}

	var hits []Hit

	for dec := json.NewDecoder(bytes.NewReader(out)); dec.More(); {
		var event struct {
			Type string `json:"type"`
			Data struct {
				Path struct {
					Text string `json:"text"`
				} `json:"path"`
				LineNumber int `json:"line_number"`
			} `json:"data"`
		}

		if err := dec.Decode(&event); err != nil {
			t.Fatal(err)
		}

		if event.Type == "match" && event.Data.Path.Text != "" {
			hits = append(hits, Hit{Path: filepath.Clean(event.Data.Path.Text), Line: event.Data.LineNumber})
		}
	}

	return hits
}

// agree compares the hits of both sides without those that leaveOut names.
func agree(t *testing.T, bin string, q Query, leaveOut func(Hit) bool) {
	t.Helper()

	q.Limit = maxScan

	res, err := s.Search(context.Background(), q)
	if err != nil {
		t.Fatalf("%q, globs %q: %v", q.Pattern, q.Globs, err)
	}

	ours, theirs := res.Hits, rgHits(t, bin, q)

	if res.Total == maxScan {
		end := ours[len(ours)-1]
		theirs = slices.DeleteFunc(theirs, func(h Hit) bool {
			order := comparePaths(h.Path, end.Path)

			return order > 0 || order == 0 && h.Line > end.Line
		})
	}

	ours, theirs = slices.DeleteFunc(ours, leaveOut), slices.DeleteFunc(theirs, leaveOut)
	if slices.Equal(ours, theirs) {
		return
	}

	first := 0
	for first < min(len(ours), len(theirs)) && ours[first] == theirs[first] {
		first++
	}

	t.Errorf("%q, word %v, globs %q: %d hits, ripgrep %d; from the first difference on: %v, ripgrep %v",
		q.Pattern, q.Word, q.Globs, len(ours), len(theirs), ours[first:min(first+3, len(ours))], theirs[first:min(first+3, len(theirs))])
}

// evenly picks at most n elements of list in equal steps.
func evenly(list []string, n int) []string {
	if len(list) <= n {
		return list
	}

	out := make([]string, n)
	for i := range out {
		out[i] = list[i*len(list)/n]
	}

	return out
}

// livePatterns draws 200 patterns from the texts: identifiers, lower-case words, punctuation and letters
// outside ASCII. The same texts give the same patterns.
func livePatterns(t *testing.T, texts []string) []string {
	t.Helper()

	var all, identifiers []string

	for i, kind := range []string{
		`[A-Za-z_][A-Za-z0-9_]{3,}`, `\b[a-z]{2,8}\b`, `\w?[^\w\s]{1,3}\w`, `[\w ]{0,6}[^\x00-\x7f]+\w{0,6}`,
	} {
		re, seen := regexp.MustCompile(kind), map[string]bool{}

		for _, text := range texts {
			for _, match := range re.FindAllString(text, -1) {
				seen[match] = true
			}
		}

		var unique []string
		for match := range seen {
			unique = append(unique, match)
		}

		slices.Sort(unique)

		if i == 0 {
			identifiers = unique
		}

		all = append(all, evenly(unique, 50)...)
	}

	// Kinds with fewer than 50 patterns are filled up with identifiers.
	for _, pattern := range identifiers {
		if len(all) == 200 {
			break
		}

		if !slices.Contains(all, pattern) {
			all = append(all, pattern)
		}
	}

	if len(all) != 200 {
		t.Fatalf("%d patterns, want 200", len(all))
	}

	return all
}

// repositoryTexts returns the root of this repository and the texts of its tracked files.
func repositoryTexts(t *testing.T) (root string, texts []string) {
	t.Helper()

	root = gittest.Run(t, ".", "rev-parse", "--show-toplevel")

	for name := range strings.SplitSeq(gittest.Run(t, root, "ls-files", "-z"), "\x00") {
		raw, err := os.ReadFile(filepath.Join(root, name))
		if err == nil && len(raw) <= maxFileSize && utf8.Valid(raw) && !bytes.Contains(raw, []byte{0}) {
			texts = append(texts, string(raw))
		}
	}

	return root, texts
}

func hiddenPath(rel string) bool { return strings.HasPrefix(rel, ".") || strings.Contains(rel, "/.") }

func TestAgreesWithRipgrepOnThisRepository(t *testing.T) {
	bin := liveRG(t)
	root, texts := repositoryTexts(t)

	gittest.Isolate(t)

	ignored := map[string]bool{}

	for _, kind := range []string{"--cached", "--others"} {
		for name := range strings.SplitSeq(gittest.Run(t, root, "ls-files", "-z", "--ignored", kind, "--exclude-standard"), "\x00") {
			ignored[name] = true
		}
	}

	globs := [][]string{
		{"*.go"}, {"!*.md"}, {"services/**"}, {"*.{ts,go}", "!**/*_test.go"}, {"docs/*"}, {"/install/**", "*.yml"},
		{"**/test/**"}, {"[a-m]*.go"}, {"!docs", "docs/explore.md"}, {"*.md", "!/docs/**"},
	}

	for i, pattern := range livePatterns(t, texts) {
		for _, word := range []bool{false, true} {
			agree(t, bin, Query{Root: root, Pattern: pattern, Word: word}, func(h Hit) bool { return ignored[h.Path] })
			agree(t, bin, Query{Root: root, Pattern: pattern, Word: word, Globs: globs[i%len(globs)]},
				func(h Hit) bool { return ignored[h.Path] || hiddenPath(h.Path) })
		}
	}
}

// synthetic builds a repository with every special case. Files outside differs behave as in ripgrep.
func synthetic(t *testing.T, texts []string) string {
	t.Helper()
	gittest.Isolate(t)

	outer, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	put(t, outer, ".ignore", "above.txt\n")

	root := filepath.Join(outer, "root")
	gittest.Run(t, outer, "init", "-q", "-b", "main", root)

	// Lines of this repository, so that the patterns drawn from it have hits, and hard ones for case and words.
	lines := evenly(strings.Split(strings.Join(texts, "\n"), "\n"), 3000)
	hard := "K k \u212a\nS s \u017f\nß \u1e9e ss SS\nı i I İ\nÄ ä Äpfel\nfoo\xff bar\n\xfffoo\nneedle-z -z\na$foo $foo\nfoo( foo(x\naaa aa\nfoo\u0301 foo\u203fx\nneedle\n"

	for i, name := range []string{
		"a/x.txt", "a/deep/er/y.go", "a-b/x.txt", "a.go", "crlf.txt", "é.txt", "m.txt", "with space.txt", "z/1.txt", "z-1.txt",
		"nest/keep.txt", "nest/three.tmp", "nest/sub/keep.go", "nest/inner/b.txt", "nest/inner/c.ig", "loose/keep.txt",
		// Ignored or hidden, with names that no positive glob of the comparison matches:
		".hidden.ig", ".dir/x.ig", "rule.skip", "both.skip2", "nest/a.ig", "nest/tail ", "nest/one.tmp", "nest/top.tmp", "nest/d/x.tmp", "loose/a.ig",
	} {
		text := strings.Join(lines[i*100:(i+1)*100], "\n") + "\n" + hard
		if name == "crlf.txt" {
			text = strings.ReplaceAll(text, "\n", "\r\n")
		}

		put(t, root, name, text)
	}

	put(t, root, "limit.txt", "needle\n"+strings.Repeat("x", maxFileSize-7))
	put(t, root, "large.txt", "needle\n"+strings.Repeat("x", maxFileSize-6))
	put(t, root, "binary.txt", "\x00needle\n")
	link(t, "a/x.txt", filepath.Join(root, "link.txt"))
	link(t, "a", filepath.Join(root, "dirlink"))

	put(t, root, ".ignore", "# comment\n*.skip\n!*.skip2\n")
	put(t, root, ".rgignore", "*.skip2\n")
	put(t, root, "nest/.gitignore", "# comment\n*.ig   \ntail\\ \n!\n{one,two}.tmp\n/top.tmp\nd/\n")
	put(t, root, "loose/.gitignore", "*.ig\n")
	put(t, root, "nest/inner/.gitignore", "nothing\n")

	put(t, root, "differs/.gitignore", "*.log\n!.shown.txt\nback.txt\n")
	put(t, root, "differs/.ignore", "gen.go\n!back.txt\n")

	for _, name := range []string{
		"tracked.log", "local.log", ".shown.txt", "back.txt", "gen.go", ".hid/w.yml", "above.txt", "é.go", "nested/a.txt", ".wt/a.txt",
	} {
		put(t, root, "differs/"+name, "needle\n")
	}

	put(t, root, "differs/late.txt", "needle\n"+strings.Repeat("filler\n", 200_000)+"\x00")
	put(t, root, "differs/utf16.txt", "\xff\xfen\x00e\x00e\x00d\x00l\x00e\x00\n\x00")

	for _, dir := range []string{"nest/inner", "nest", "loose", "differs/nested", "differs/.wt"} {
		gittest.Run(t, root, "init", "-q", filepath.Join(root, dir))
		gittest.CommitAll(t, filepath.Join(root, dir), "nested")
	}

	// loose stays unknown to the parent.
	gittest.Run(t, root, "add", "-f", "differs/tracked.log")
	gittest.Run(t, root, "add", "-A", "--", ".", ":(exclude)loose")
	gittest.Run(t, root, "commit", "-q", "-m", "init")

	put(t, root, "differs/nested/.git/info/exclude", "excluded.txt\n")
	put(t, root, "differs/nested/excluded.txt", "needle\n")

	return root
}

func TestAgreesWithRipgrepOnASyntheticRepository(t *testing.T) {
	bin := liveRG(t)
	_, texts := repositoryTexts(t)
	root := synthetic(t, texts)

	patterns := slices.Concat(livePatterns(t, texts), []string{
		"k", "s", "ß", "ss", "ı", "i", "ä", "Ä", "foo", "-z", "$foo", "foo(", "aa", "needle", "Needle",
	})
	globs := [][]string{
		{"*.txt"}, {"!*.txt"}, {"a/**"}, {"{a,a-b}/*"}, {"!a"}, {"nest/*.txt"}, {"[a-m]*.txt"}, {"**/*.go"}, {"#none", "!"}, {"*.txt  "},
	}

	for i, pattern := range patterns {
		for _, word := range []bool{false, true} {
			for _, set := range [][]string{nil, globs[i%len(globs)]} {
				agree(t, bin, Query{Root: root, Pattern: pattern, Word: word, Globs: set}, func(h Hit) bool { return strings.HasPrefix(h.Path, "differs/") })
			}
		}
	}
}

// Every difference that the spec names, on both sides. One that is not in this table is a defect or belongs
// into docs/specs/text-search.md.
func TestNamedDifferencesFromRipgrep(t *testing.T) {
	bin := liveRG(t)
	_, texts := repositoryTexts(t)
	root := synthetic(t, texts)

	for _, c := range []struct {
		name, file   string
		globs        []string
		ours, theirs bool
	}{
		{"tracked although ignored", "differs/tracked.log", nil, true, false},
		{"ignored, named by a scope", "differs/local.log", []string{"*.log"}, false, true},
		{"below a hidden directory", "differs/.hid/w.yml", []string{"differs/.hid/**"}, true, false},
		{"named in .ignore and by a scope", "differs/gen.go", []string{"**/gen.go"}, false, true},
		{"a late NUL byte", "differs/late.txt", nil, false, true},
		{"UTF-16", "differs/utf16.txt", nil, false, true},
		{"hidden, re-included by .gitignore", "differs/.shown.txt", nil, false, true},
		{"ignored by git, re-included by .ignore", "differs/back.txt", nil, false, true},
		{"an .ignore above the root", "differs/above.txt", nil, true, false},
		{"info/exclude of a nested repository", "differs/nested/excluded.txt", nil, true, false},
		{"a hidden nested repository", "differs/.wt/a.txt", []string{"**"}, false, true},
		{"? and a character outside ASCII", "differs/é.go", []string{"differs/?.go"}, true, false},
	} {
		q := Query{Root: root, Pattern: "needle", Globs: c.globs, Limit: maxScan}
		holds := func(hits []Hit) bool {
			return slices.ContainsFunc(hits, func(h Hit) bool { return h.Path == c.file })
		}

		res, err := s.Search(context.Background(), q)
		if err != nil {
			t.Fatal(err)
		}

		if got := holds(res.Hits); got != c.ours {
			t.Errorf("%s: found %v, want %v", c.name, got, c.ours)
		}

		if got := holds(rgHits(t, bin, q)); got != c.theirs {
			t.Errorf("%s: ripgrep found %v, want %v", c.name, got, c.theirs)
		}
	}

	// A scope reaches .git in ripgrep.
	q := Query{Root: root, Pattern: "repositoryformatversion", Globs: []string{"**"}, Limit: maxScan}
	if res, err := s.Search(context.Background(), q); err != nil || res.Total != 0 || len(rgHits(t, bin, q)) == 0 {
		t.Errorf(".git/config: %s, %v", fmt.Sprint(res.Hits), err)
	}
}
```

**Step 2.** Run `env -u AIDEVASSIST_LIVE_RG go test -v ./internal/backend/search -run Ripgrep`. Expected: three tests, each skipped with `AIDEVASSIST_LIVE_RG names no ripgrep binary`.

**Step 3.** `synthetic` can be tried without ripgrep. Add for a moment at the end of the file

```go
func TestSyntheticTrial(t *testing.T) {
	_, texts := repositoryTexts(t)
	root := synthetic(t, texts)
	t.Log(len(livePatterns(t, texts)), found(t, root), found(t, root, "**"))
}
```

and run `go test -v ./internal/backend/search -run SyntheticTrial`. Expected: 200 patterns, and in the first list `nest/keep.txt`, `nest/inner/c.ig`, `nest/three.tmp`, `loose/keep.txt`, `limit.txt`, `differs/tracked.log`, `differs/above.txt` and `differs/nested/excluded.txt`, but no name that ends with `.skip`, `.skip2`, none of `nest/a.ig`, `nest/tail `, `nest/one.tmp`, `nest/top.tmp`, `nest/d/x.tmp`, `loose/a.ig`, `large.txt`, `link.txt`, `binary.txt`, and nothing hidden. Remove the trial.

**Step 4.** Checks: `go vet ./... && golangci-lint run`, `go test ./internal/backend/search`. Commit with the message `Search: comparison with a real ripgrep, skipped without one`.

### Task 10: Lenses, anchor and daemon use the new search

Files: change `internal/lens/lens.go`, `internal/lens/class.go`, `internal/lens/lang.go`, `internal/lens/diff.go`, `internal/lens/companion.go`, `internal/lens/filter.go`, `internal/anchor/anchor.go`, `internal/daemon/server.go`, and the tests `internal/lens/lens_test.go`, `internal/lens/class_test.go`, `internal/lens/companion_test.go`, `internal/lens/diff_test.go`, `internal/lens/filter_test.go`, `internal/lens/graph_test.go`, `internal/lens/lang_test.go`, `internal/lens/step_test.go`, `internal/anchor/anchor_test.go`, `internal/daemon/explore_test.go`, `internal/daemon/explore_lsp_test.go`; rename `internal/daemon/explore_rg_test.go` to `internal/daemon/explore_search_test.go`.

Consumes: `comparison test`, `Searcher.Search`, `Query`, `Result`, `Hit`, `ExecGit.Listing`. Produces: `lenses on search`, `backendText`.

This is one unit, because `lens.Searcher`, `anchor.Searcher` and the field `Env.Search` name the types of the package across three packages. The configuration keys keep their names until task 11: the slots still come from `explore.limits.rg`, and nothing reads `explore.bin.rg` any more except `doctor`.

**Step 1.** Change the types in the tests. In `services/aidevassist`:

```bash
git mv internal/daemon/explore_rg_test.go internal/daemon/explore_search_test.go
tests=$(grep -lE '\brg\.(Query|Result|Hit)\b|backend/rg"|"rg"|"lsp,rg"' internal/lens/*_test.go internal/anchor/*_test.go internal/daemon/explore*_test.go)
sed -i -E 's/\brg\.(Query|Result|Hit)\b/search.\1/g; s#internal/backend/rg"#internal/backend/search"#; s/(Via: |Via != |Backends\[0\] != |"lsp", )"rg"/\1"text"/g; s/"lsp,rg"/"lsp,text"/; s/rg broke/the search broke/g; s/rg was called/the search was called/' $tests
```

Then by hand:

- In some test functions a local variable `search` now hides the package. Rename it to `fake`, with all its uses in the function, where the function names the package behind the declaration: `TestAHitWithoutTheNameIsNoCandidate` and `TestTheTextAnchorPrefersAFileALanguageServerReads` in `anchor_test.go`, `TestImpactOfADiffSearchesSymbolsTheGraphDoesNotKnow` in `diff_test.go`. `go vet` names any further one as `search.Result undefined`.
- Comments: in `lens_test.go` `as the rg backend does` becomes `as the text search does`; in `companion_test.go` `Hits come in rg's file order` becomes `Hits come in the order of the paths`; in `explore_test.go` `want l1 resolved through rg` becomes `want l1 resolved through the text search`.
- `class_test.go`: `TestEverySearchLeavesOutSecretFiles` loses the variable `exclusions`; the variable `search` is renamed to `fake`; the loop over the calls becomes

  ```go
  		for _, q := range fake.calls {
  			if !slices.Equal(q.Globs, scope) {
  				t.Errorf("%s: globs = %q, want the scope as it is", l.ID, q.Globs)
  			}

  			wantExcluded(t, q, map[string]bool{"secrets": true, "secrets/s.ts": true, "a.pem": true, "a.ts": false})
  		}
  ```

  and behind the function stands

  ```go
  // wantExcluded checks which paths a query keeps from being opened.
  func wantExcluded(t *testing.T, q search.Query, want map[string]bool) {
  	t.Helper()

  	if q.Exclude == nil {
  		t.Error("the query has no Exclude")

  		return
  	}

  	for rel, excluded := range want {
  		if got := q.Exclude(rel); got != excluded {
  			t.Errorf("Exclude(%q) = %v, want %v", rel, got, excluded)
  		}
  	}
  }
  ```

  In `TestSearchesLeaveOutThePlainFileOfATrailingGlobstar` `search` is renamed to `fake`, and the check of the globs becomes

  ```go
  	if len(fake.calls) != 1 || len(fake.calls[0].Globs) != 0 {
  		t.Fatalf("searches = %+v, want one without globs", fake.calls)
  	}

  	wantExcluded(t, fake.calls[0], map[string]bool{"private": true, "private/x": true, "a.ts": false})
  ```

- `lens_test.go`: add, with the imports `os`, `path/filepath` and `MOD/internal/projcfg`:

  ```go
  // The real search asks git first. A git that hangs costs the lens its own time limit and says so.
  func TestAHangingGitIsATimeoutOfTheLens(t *testing.T) {
  	bin := filepath.Join(t.TempDir(), "git")
  	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec sleep 30\n"), 0o700); err != nil {
  		t.Fatal(err)
  	}

  	env := &Env{Search: search.Searcher{Git: projcfg.ExecGit{Bin: bin}}, Slots: make(chan struct{}, 1)}

  	p := params
  	p.Root, p.Timeout = t.TempDir(), 100*time.Millisecond

  	got, _ := env.Run(context.Background(), p, api.Lens{ID: "l", Kind: api.KindText, Query: "q"})
  	if got.Status != api.LensError || !reflect.DeepEqual(got.Gaps, []string{"timeout after 100 ms"}) {
  		t.Errorf("result = %+v, want the time limit of the lens", got)
  	}
  }
  ```

- `explore_search_test.go`: `TestExploreSymbolAndTextLensesAnswerFromRg` becomes `TestExploreSymbolAndTextLensesAnswerFromTheTextSearch`, and `TestExploreMissingRgBinaryFailsTheLensNotTheCall` becomes the test below. The configuration text `[explore.limits]\nrg = 1` of `TestExploreConcurrentCalls` stays until task 11.

  ```go
  // git answers every question of the call but lists no files.
  func TestExploreAFailingListingFailsTheLensNotTheCall(t *testing.T) {
  	bin := filepath.Join(t.TempDir(), "git")
  	script := "#!/bin/sh\nfor arg in \"$@\"; do\n\tif [ \"$arg\" = ls-files ]; then\n\t\techo 'fatal: no list' >&2\n\t\texit 128\n\tfi\ndone\nexec git \"$@\"\n"

  	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
  		t.Fatal(err)
  	}

  	in := start(t, "[explore.bin]\ngit = \""+bin+"\"\n")
  	repo := repoWithCommit(t)

  	out := exploreOK(t, in, request(repo, "", api.Lens{ID: "a", Kind: api.KindText, Query: "a"}, api.Lens{ID: "b", Kind: api.KindDefinition, Query: "a"}))

  	if l := out.Lenses[0]; l.Status != api.LensError || len(l.Gaps) != 1 || l.Gaps[0] != "git ls-files: exit status 128: fatal: no list" {
  		t.Errorf("text lens = %+v, want an error with the failure of git as its gap", l)
  	}

  	if l := out.Lenses[1]; l.Status != api.LensUnresolved {
  		t.Errorf("definition lens = %+v, want unresolved", l)
  	}
  }

  // What git and the package search do is tested there; this is the way through the daemon.
  func TestExploreSearchesHiddenFilesOfAScopeAndSubmodulesButNoC3File(t *testing.T) {
  	in := start(t, "")
  	repo := repoWithCommit(t)

  	for _, dir := range []string{".github", "sub"} {
  		if err := os.Mkdir(filepath.Join(repo, dir), 0o700); err != nil {
  			t.Fatal(err)
  		}
  	}

  	gittest.Run(t, repo, "init", "-q", "sub")
  	writeFile(t, filepath.Join(repo, "sub", "s.txt"), "needle\n")
  	writeFile(t, filepath.Join(repo, "sub", "s.pem"), "needle\n")
  	gittest.CommitAll(t, filepath.Join(repo, "sub"), "sub")
  	writeFile(t, filepath.Join(repo, ".github", "w.yml"), "needle\n")
  	writeFile(t, filepath.Join(repo, "key.pem"), "needle\n")
  	gittest.CommitAll(t, repo, "files")

  	out := exploreOK(t, in, request(repo, "", textLensOf("all", "needle"),
  		api.Lens{ID: "hidden", Kind: api.KindText, Query: "needle", Scope: []string{".github/**", "*.pem"}}))

  	for i, want := range []string{"sub/s.txt", ".github/w.yml"} {
  		if l := out.Lenses[i]; l.Status != api.LensResolved || l.Total != 1 || len(l.Evidence) != 1 || l.Evidence[0].Path != want || l.Evidence[0].Via != "text" {
  			t.Errorf("lens %s = %+v, want only %s", l.ID, l, want)
  		}
  	}
  }
  ```

  `**/*.pem` is a default pattern of `data_classes.c3`.

**Step 2.** Run `go vet ./internal/lens ./internal/anchor ./internal/daemon`. Expected: errors about `rg.Query` and `search.Query` that do not fit, for example `*fakeSearch does not implement Searcher`.

**Step 3.** Change the code. In `services/aidevassist`:

```bash
code=$(grep -lE '\brg\.(Query|Result|Hit)\b|backend/rg"|backendRG' internal/lens/*.go internal/anchor/anchor.go)
sed -i -E 's/\brg\.(Query|Result|Hit)\b/search.\1/g; s#internal/backend/rg"#internal/backend/search"#; s/\bbackendRG\b/backendText/g' $code
```

Then by hand:

- `lens.go`: `const backendText = "text"`; in the package comment `With only the rg backend present` becomes `With only the text search present`.
- `diff.go`: in the comment of `maxScanned` `as for rg` becomes `as for the text search`.
- `anchor.go`: `(rg sorts by path)` becomes `(the search sorts by path)`.
- `class.go`: `openSearch` with its comment becomes the text below; the import `slices` goes.

  ```go
  // openSearch keeps a search away from C3 files: it never opens or counts one. The scope of the lens
  // cannot undo that.
  type openSearch struct {
  	Searcher
  	secret []string
  }

  // Search implements Searcher.
  func (s openSearch) Search(ctx context.Context, q search.Query) (search.Result, error) {
  	rules := dataclass.Rules{C3: s.secret}

  	q.Exclude = func(rel string) bool {
  		class, _ := rules.Of(rel)

  		return class == dataclass.C3
  	}

  	return s.Searcher.Search(ctx, q)
  }
  ```

  `withoutSecrets` and the second check `secret.drop` in `Env.run` stay.
- `internal/daemon/server.go`: the import `backend/rg` becomes `backend/search`; in `newLoadedConfig` `Search:  rg.Searcher{Bin: cfg.String("explore.bin.rg")},` becomes `Search:  search.Searcher{Git: git},`; in the comment of `searches` `one slot per ripgrep search at once` becomes `one slot per text search at once`.

**Step 4.** Run `go test ./internal/lens ./internal/anchor ./internal/daemon`. Expected: `ok` three times.

**Step 5.** Checks: `go vet ./... && golangci-lint run`, `go test ./...`, `go test -race -skip TestMapRangesIsLinearInTheLines ./internal/lens ./internal/anchor ./internal/daemon`, and `grep -rn 'backend/rg"' --include='*.go' .` prints nothing. Commit with the message `Explore: the text search runs in the daemon, hits carry via text`.

### Task 11: The old package, its keys and the check of doctor are gone

Files: delete `internal/backend/rg/rg.go`, `internal/backend/rg/rg_test.go`; change `internal/config/schema.go`, `internal/config/config_test.go`, `internal/config/paths_test.go`, `internal/configui/table_test.go`, `internal/daemon/server.go`, `internal/daemon/server_test.go`, `internal/daemon/explore_search_test.go`, `internal/doctor/doctor.go`, `internal/doctor/doctor_test.go`, `internal/projcfg/git_test.go`, `internal/dataclass/dataclass.go`, `internal/dataclass/dataclass_test.go`, `internal/lens/lang_test.go`.

Consumes: `lenses on search`. Produces: `explore.limits.search`, `no rg in the Go code`.

`config.Get` panics for an unknown key, so the schema and everything that reads a removed key change together. Outside of `internal/backend/search` and `internal/doctor/doctor_test.go` no file below `services` may hold the word `rg` or `ripgrep` afterwards, also not in a comment, a test name or a variable.

**Step 1.** Tests first.

- `internal/config/paths_test.go`, `TestStrictIntKeys`: the row `"explore.limits.rg"` becomes `"explore.limits.search"`, and the lines behind the loop become

  ```go
  limit, _ := Lookup("explore.limits.search")
  if err := InRange(limit, int64(0)); err == nil {
  	t.Error("explore.limits.search: 0 must be refused")
  }
  ```

- `internal/config/config_test.go`: in `TestBinaryKeysAreNamesOrAbsolutePaths` both `7` become `6`, because one key below `explore.bin` goes; in `TestSetCreatesAndUpdatesTheFile` the key `explore.bin.rg` becomes `explore.bin.cbm` and its value `/home/u/.local/bin/codebase-memory-mcp`, in the step and in the check; in `TestScalarInThePlaceOfATable` `"explore.bin.rg", "/usr/bin/rg"` becomes `"explore.bin.git", "/usr/bin/git"`.
- `internal/configui/table_test.go`, `TestTableStacked`: `explore.limits.rg` becomes `explore.limits.search` in all three places.
- `internal/daemon/server_test.go`: in the comment and in `TestReloadKeepsTheSearchSlots` `explore.limits.rg` becomes `explore.limits.search`, and `rg = 3` and `rg = 5` become `search = 3` and `search = 5`. `internal/daemon/explore_search_test.go`: `rg = 1` becomes `search = 1`.
- `internal/doctor/doctor_test.go`: in `runAgainstDaemon` the four lines that look for `rg` and skip go; in `TestRunWithoutDaemon` the last condition becomes `c.Name == "bin.tsls" || c.Name == "bin.gitleaks" || c.Name == "bin.rg"`. The import `os/exec` stays, other tests use it.
- `internal/projcfg/git_test.go`, `TestThePatternEnginesAgree`: the comment becomes `// The matcher and git interpret the patterns themselves; they must select the same files.`; the line with `exec.LookPath("rg")` goes, and so does everything from `if noRG != nil {` to the end of the loop body. The import `os/exec` goes.
- `internal/dataclass/dataclass_test.go`: the comment of `TestExpandAddsTheBareFormOfATrailingGlobstar` begins with `// git and Claude Code do not take`.
- `internal/lens/lang_test.go`, `TestOutlinePatterns`: `{"c.toml", "rg = \"rg\"", false}` becomes `{"c.toml", "git = \"git\"", false}`.

**Step 2.** Run `go test ./internal/config ./internal/configui ./internal/daemon ./internal/doctor`. Expected: `TestStrictIntKeys` fails, the daemon tests with `search = ` fail with an unknown key, and `TestRunWithoutDaemon` reports the unexpected check `bin.rg`.

**Step 3.** Implement.

- `git rm -r internal/backend/rg`.
- `internal/config/schema.go`: the line of `explore.limits.rg` becomes

  ```go
  {Name: "explore.limits.search", Class: Strict, Kind: KindInt, Default: int64(4), Min: 1, Max: 32},
  ```

  and the line of `explore.bin.rg` goes.
- `internal/daemon/server.go`: `cfg.Int("explore.limits.rg")` becomes `cfg.Int("explore.limits.search")`, and the comment of `searches` names `explore.limits.search`.
- `internal/doctor/doctor.go`: `var binaries = []string{"git", "cbm", "npx", "node", "claude"}`; in the comment of `checkExplore` `the whole path from socket to rg` becomes `the whole path from the socket to the search`.
- `internal/dataclass/dataclass.go`: in the package comment `the common part of the patterns of ripgrep,\n// git and Claude Code` becomes `the common part of the patterns of git\n// and Claude Code`; in the comment of `Expand` `the form for git, ripgrep and Claude Code` becomes `the form for git and Claude Code`.

**Step 4.** Run the command of step 2 again and `go test ./internal/projcfg ./internal/dataclass ./internal/lens`. Expected: `ok` for each.

**Step 5.** Check with the real binary. At the top of the checkout:

```bash
dir=$(mktemp -d)
(cd services/aidevassist && CGO_ENABLED=0 go build -o "$dir/aidevassist" ./cmd/aidevassist)
export XDG_CONFIG_HOME="$dir/config" XDG_STATE_HOME="$dir/state"
"$dir/aidevassist" config set explore.bin.rg x; echo "exit $?"
"$dir/aidevassist" config set explore.limits.rg 4; echo "exit $?"
"$dir/aidevassist" config show | grep 'explore\.limits\.search'
"$dir/aidevassist" doctor --socket "$dir/none.sock" | grep 'bin\.'
unset XDG_CONFIG_HOME XDG_STATE_HOME
rm -r "$dir"
```

Expected: `unknown key` and an exit code other than 0 twice, a line with `explore.limits.search` and `4`, and no line with `bin.rg`.

**Step 6.** Checks: `go vet ./... && golangci-lint run`, `go test ./...`; at the top of the checkout `git grep -niwE 'rg|ripgrep' -- services` lists only `services/aidevassist/internal/backend/search/` and `services/aidevassist/internal/doctor/doctor_test.go`; `git diff --stat -- services/aidevassist/go.mod services/aidevassist/go.sum` prints nothing. Commit with the message `Configuration: explore.limits.search replaces explore.limits.rg, explore.bin.rg and the rg backend are gone`.

### Task 12: The installer, the pins and CI without ripgrep

Files: change `install/install.sh`, `install/test/install.bats`, `.github/scripts/pin-update.sh`, `.github/scripts/pin-pr.sh`, `.github/scripts/install-e2e.sh`, `.github/workflows/pin-update.yml`, `.github/workflows/pr.yml`, `development/scripts/test/pin-update.test.ts`, `development/scripts/test/pin-pr.test.ts`, `development/scripts/test/pins.test.ts`, `development/scripts/test/support/curl.sh`.

Consumes: `explore.limits.search`, `no rg in the Go code`. Produces: `installer without rg`.

The tests of the pin scripts read the real `install/install.sh`, so the pins and their tooling change in one commit.

**Step 1.** Change `install/test/install.bats` first. "cbm" below is short for `codebase-memory-mcp`; write the full name in the file. Its archive is `codebase-memory-mcp-linux-amd64-portable.tar.gz`.

Helpers:

- `setup`: drop `rg` from the list of stubs.
- The comment of `fake_release` and the variable `schema` in it: drop `explore.bin.rg`.
- `fake_tool`: drop the case `rg) name=RG ;;`, the two alternatives `rg:amd64` and `rg:arm64`, and the case that builds the URL and the member of `rg`.

Tests that use `rg` as an example of an installable tool. In each replace `rm "$BIN/rg"` by `rm "$BIN/codebase-memory-mcp"`, `fake_tool rg` by `fake_tool codebase-memory-mcp`, `$HOME/.local/bin/rg` by `$HOME/.local/bin/codebase-memory-mcp`, `seed_log rg` and `row rg` by the same with the new name, `pin RG_VERSION` by `pin CBM_VERSION`, and besides:

| Test                                                                                     | Further change                                                                                                                                                                                                                                                                                                |
| ---------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `a missing required tool without a terminal exits 2 and names it`                        | `rm "$BIN/codebase-memory-mcp" "$BIN/node"`, expected `*"codebase-memory-mcp node"*`                                                                                                                                                                                                                          |
| `--no-tools never offers an installation`                                                | none                                                                                                                                                                                                                                                                                                          |
| `every tool has a pinned version, node stays on major 26`                                | `for name in NODE CBM; do`                                                                                                                                                                                                                                                                                    |
| `a tool recorded in the installed-tools log is ok even when ~/.local/bin is not in PATH` | the content `'logged rg'` becomes `'logged cbm'`                                                                                                                                                                                                                                                              |
| `XDG_STATE_HOME moves the installed-tools log`                                           | the same; the `printf` writes `codebase-memory-mcp\t%s\t%s\n`                                                                                                                                                                                                                                                 |
| `a logged tool whose file is gone is missing, even when another copy is in PATH`         | none                                                                                                                                                                                                                                                                                                          |
| `malformed log lines and unknown tools in the log are ignored`                           | the `printf` writes `codebase-memory-mcp\t%s\n`                                                                                                                                                                                                                                                               |
| `a foreign file at a required tool's target blocks ...`                                  | the content becomes `'foreign cbm'`; expected `... exists and was not installed by this script; remove it or install codebase-memory-mcp yourself`                                                                                                                                                            |
| `every pin is a plain readonly line: ...`                                                | `grep -cE '^readonly PIN_[A-Z]+_(VERSION\|SHA256_AMD64\|SHA256_ARM64)='` (without the backslashes of this table) is `6`; `for name in NODE CBM; do`                                                                                                                                                           |
| `a missing required tool without a terminal downloads nothing ...`                       | none                                                                                                                                                                                                                                                                                                          |
| `downloads use https with TLS 1.2 only ...`                                              | the URL is `https://github.com/DeusData/codebase-memory-mcp/releases/download/v$(pin CBM_VERSION)/codebase-memory-mcp-linux-amd64-portable.tar.gz`                                                                                                                                                            |
| `a tampered archive stops the run with a checksum mismatch before anything is written`   | expected `checksum mismatch for codebase-memory-mcp-linux-amd64-portable.tar.gz`                                                                                                                                                                                                                              |
| `a tampered archive stops the run before a verified tool is placed`                      | `rm "$BIN/codebase-memory-mcp" "$BIN/node"`, `fake_tool codebase-memory-mcp`, then `fake_tool node`, whose archive is tampered; expected `checksum mismatch for node-v$(pin NODE_VERSION)-linux-x64.tar.xz`                                                                                                   |
| `a failed download of a required tool exits 2 ...`                                       | expected `download of codebase-memory-mcp failed: https://github.com/DeusData/codebase-memory-mcp/releases/download/`                                                                                                                                                                                         |
| `a verified archive of a required tool that cannot be unpacked ...`                      | `unpackable CBM`; expected `error: cannot unpack codebase-memory-mcp-linux-amd64-portable.tar.gz`                                                                                                                                                                                                             |
| `a verified archive without the tool exits 2 naming it, ...`                             | `CBM_SHA256_AMD64`; expected `error: unexpected archive content for codebase-memory-mcp`                                                                                                                                                                                                                      |
| `aarch64 downloads the arm64 archives`                                                   | `fake_tool codebase-memory-mcp arm64`; the `grep` looks for `codebase-memory-mcp-linux-arm64-portable`                                                                                                                                                                                                        |
| `the plugin question is answered before the first download ...`                          | none                                                                                                                                                                                                                                                                                                          |
| `--yes installs a missing rg and codebase-memory-mcp into ~/.local/bin and logs them`    | the name becomes `--yes installs a missing codebase-memory-mcp into ~/.local/bin and logs it`; everything about `rg` goes; expected output `codebase-memory-mcp $(pin CBM_VERSION) installed`; `expected=$(printf 'codebase-memory-mcp\t%s\t%s' "$(pin CBM_VERSION)" "$HOME/.local/bin/codebase-memory-mcp")` |
| `a second run finds the installed tools ...`                                             | everything about `rg` goes; the expression is `'(DeusData\|nodejs\.org)'` (without the first backslash)                                                                                                                                                                                                       |
| `a binary that does not report the pinned version is not placed and not logged`          | `fake_tool codebase-memory-mcp amd64 0.0.0-wrong`; expected `codebase-memory-mcp --version does not report $(pin CBM_VERSION)`                                                                                                                                                                                |
| `the release is downloaded before the first tool archive`                                | the second pattern of `order_line` is `^curl .*codebase-memory-mcp-linux`                                                                                                                                                                                                                                     |
| `a tool checksum failure leaves HOME unchanged ...`                                      | expected `checksum mismatch for codebase-memory-mcp-`                                                                                                                                                                                                                                                         |
| `the units line holds the sha256 of both installed files ...`                            | the `printf` writes `codebase-memory-mcp\t%s\t%s`                                                                                                                                                                                                                                                             |
| `the summary names every step that ran with its state`                                   | `step codebase-memory-mcp installed`                                                                                                                                                                                                                                                                          |
| `configure writes the paths of the tools this script installed, ...`                     | everything about `rg` goes, `rm "$BIN/codebase-memory-mcp" "$BIN/node"`                                                                                                                                                                                                                                       |
| `tools that are not in the installed-tools log get the absolute path ...`                | drop `rg:rg` from the list                                                                                                                                                                                                                                                                                    |
| `a failing config set for a tool path exits 1 naming the key`                            | the key is `explore.bin.cbm`, in `fake.reject` and in the expected text                                                                                                                                                                                                                                       |
| `a key named by --set is not overwritten by the tool-path step`                          | `--set explore.bin.cbm=/custom/cbm`, both checks with this key and value                                                                                                                                                                                                                                      |
| `a second run makes no config set, no reload and no restart ...`                         | `[ "$first" -eq 5 ]`                                                                                                                                                                                                                                                                                          |
| `a full --yes run configures, ...`                                                       | everything about `rg` goes, `rm "$BIN/codebase-memory-mcp" "$BIN/node"`; `step codebase-memory-mcp installed` instead of `step rg installed`                                                                                                                                                                  |

The state `update` is only reached by `node` now. These tests become:

```bash
@test "a logged tool at another version is an update; a logged codebase-memory-mcp at another version is outdated" {
  rm "$BIN/node" "$BIN/codebase-memory-mcp"
  put_file "$HOME/.local/bin/node" 'old node'
  put_file "$HOME/.local/bin/codebase-memory-mcp" 'old cbm'
  seed_log node 0.0.1 "$HOME/.local/bin/node"
  seed_log codebase-memory-mcp 0.0.1 "$HOME/.local/bin/codebase-memory-mcp"
  install
  [ "$status" -eq 2 ]
  row node update
  row codebase-memory-mcp outdated
}
```

```bash
@test "a declined update keeps the logged tool and does not block" {
  rm "$BIN/node"
  put_file "$HOME/.local/bin/node" 'old node'
  seed_log node 0.0.1 "$HOME/.local/bin/node"
  install
  [ "$status" -eq 0 ]
  row node update
  [[ "$output" == *"keeping node 0.0.1"* ]]
}

@test "a required update whose target is foreign blocks instead of keeping the logged tool" {
  rm "$BIN/node"
  put_file "$HOME/elsewhere/node" 'old node'
  seed_log node 0.0.1 "$HOME/elsewhere/node"
  put_file "$HOME/.local/bin/node" 'foreign node'
  before=$(home_snapshot)
  install --yes
  [ "$status" -eq 2 ]
  row node update
  [[ "$output" == *"$HOME/.local/bin/node exists and was not installed by this script"* ]]
  [[ "$output" == *"required tools are missing or outdated: node"* ]]
  [[ "$output" != *"keeping node"* ]]
  [ "$(cat "$HOME/.local/bin/node")" = 'foreign node' ]
  [ "$(home_snapshot)" = "$before" ]
  [ ! -e "$BATS_TEST_TMPDIR/curl.log" ]
}
```

```bash
@test "a failed version check on an update keeps the existing tool and its log entry" {
  rm "$BIN/node"
  put_file "$HOME/.local/bin/node" 'old node'
  seed_log node 0.0.1 "$HOME/.local/bin/node"
  fake_tool node amd64 0.0.0-wrong
  patched_script
  install --yes
  [ "$status" -eq 1 ]
  [ "$(cat "$HOME/.local/bin/node")" = 'old node' ]
  [ ! -e "$HOME/.local/share/aidevassist/tools/.node-$(pin NODE_VERSION).new" ]
  [ "$(cat "$HOME/.local/state/aidevassist/installed-tools.tsv")" = "$(printf 'node\t0.0.1\t%s' "$HOME/.local/bin/node")" ]
}
```

- `an updated tool, an updated plugin and a skipped plugin are named in the summary`: `rm "$BIN/node"`, `put_file "$HOME/.local/bin/node" 'old node'`, `seed_log node 0.0.1 "$HOME/.local/bin/node"`, `fake_tool node`, `step node updated`.
- `an accepted update replaces the logged tool and logs the pin` goes: with `node` it repeats `a node update removes the old tree it installed`. That test gets its two further checks at the end:

  ```bash
  [[ "$output" == *"node $(pin NODE_VERSION) updated"* ]]
  tree="$HOME/.local/share/aidevassist/tools/node-$(pin NODE_VERSION)"
  [ "$(tool_lines)" = "$(printf 'node\t%s\t%s,%s,%s,%s' "$(pin NODE_VERSION)" "$tree" "$HOME/.local/bin/node" "$HOME/.local/bin/npm" "$HOME/.local/bin/npx")" ]
  ```

The tests below `# ---- uninstall ----` keep `rg`: there it is a tool that an earlier version installed. In the comment of `seed_installed` `a logged rg` becomes `a logged rg of an earlier version`. They already show that `--purge` removes a logged `rg` and leaves one that is not logged.

New, directly behind `repair: an upgrade removes the two keys of the former gitleaks process ...`:

```bash
@test "repair: an upgrade removes the two keys of the former rg process and keeps its logged copy" {
  local log="$HOME/.local/state/aidevassist/installed-tools.tsv"
  put_file "$HOME/.local/bin/rg" 'old rg'
  seed_log rg 16.0.0 "$HOME/.local/bin/rg"
  seed_invalid explore.bin.rg 'unknown key'
  seed_invalid explore.limits.rg 'unknown key'
  install
  [ "$status" -eq 3 ]
  [[ "$output" == *"invalid configuration keys: explore.bin.rg explore.limits.rg (run the installer"* ]]
  [ "$(calls_of '^config unset')" -eq 0 ]
  install --yes
  [ "$status" -eq 0 ]
  grep -qxF '  removed explore.bin.rg' <<<"$output"
  grep -qxF '  removed explore.limits.rg' <<<"$output"
  refute_grep '^config set .*rg( |$)' "$BATS_TEST_TMPDIR/aidevassist.calls"
  refute_grep 'BurntSushi' "$BATS_TEST_TMPDIR/curl.log"
  grep -qx 'old rg' "$HOME/.local/bin/rg"
  grep -qxF "$(printf 'rg\t16.0.0\t%s' "$HOME/.local/bin/rg")" "$log"
  step config updated
}
```

**Step 2.** Change the tests of the pin scripts.

- `development/scripts/test/pin-pr.test.ts`, at the top of the checkout:

  ```bash
  sed -i -e 's/rgAt/cbmAt/g' -e 's/"RG_VERSION"/"CBM_VERSION"/' -e 's/\[script, "rg"\]/[script, "codebase-memory-mcp"]/' \
    -e 's/the rg pin/the codebase-memory-mcp pin/g' -e 's#pins/rg-#pins/codebase-memory-mcp-#g' -e 's#pins\\/rg-#pins\\/codebase-memory-mcp-#g' \
    -e 's/::rg/::codebase-memory-mcp/g' -e 's/\^rg:/^codebase-memory-mcp:/' -e 's/`rg`/`codebase-memory-mcp`/' -e 's/PIN_RG_/PIN_CBM_/' \
    -e 's/release("10\./release("v10./g' -e 's#BurntSushi/ripgrep/releases/tag/10#DeusData/codebase-memory-mcp/releases/tag/v10#' \
    -e 's#BurntSushi\\/ripgrep#DeusData\\/codebase-memory-mcp#' -e 's/installable\.length, 3/installable.length, 2/' development/scripts/test/pin-pr.test.ts
  grep -niwE 'rg|ripgrep' development/scripts/test/pin-pr.test.ts
  ```

  Expected: the `grep` prints nothing.
- `development/scripts/test/pin-update.test.ts`: the constants `RG_DIR`, `RG_AMD64`, `RG_ARM64_FILE`, `RG_ARM64`, `rgAt` and `rg` go, and so does the entry with `tool: "rg"` of `UPDATED`. The constants of cbm become

  ```ts
  const CBM_AMD64 = `${CBM_DIR}/codebase-memory-mcp-linux-amd64-portable.tar.gz`;
  const CBM_ARM64_FILE = "codebase-memory-mcp-linux-arm64-portable.tar.gz";
  const CBM_ARM64 = `${CBM_DIR}/${CBM_ARM64_FILE}`;
  const CBM_SUMS = `${CBM_DIR}/checksums.txt`;

  const CBM = "codebase-memory-mcp";
  const cbmAt = (version: string) => setPin(real, "CBM_VERSION", version);
  ```

  `const cbm = update(CBM, { before: cbmAt("0.9.0"), releases: [release("v0.10.0")] });`, and `sums: [CBM_SUMS, CBM_SUMS]` in its entry. In `SELECTED` and `CURRENT` `update("rg", { before: rgAt(` becomes `update(CBM, { before: cbmAt(`, and every tag gets a `v` in front: `release("v10.1.0", { days: 6 })`, `release("v15.0.0-rc1")` and so on; `release("nightly")` stays, and so do the expected starts `9.0.0 10.0.0 `. Then

  ```ts
  const due = { before: cbmAt("0.9.0"), releases: [release("v0.10.0")] };
  ```

  and these rows of `REFUSED`; the rows of the failed node index and of the unknown tool `ripgrep` stay:

  ```ts
  ["a hash that differs from the upstream file", update(CBM, { ...due, wrong: [CBM_ARM64_FILE] }), `::error::${CBM}: arm64: sha256 of ${CBM_ARM64_FILE} is ${shaOf(CBM_ARM64)}, ${CBM_SUMS} says ${"0".repeat(64)}\n`],
  ["a checksum file without the entry", update(CBM, { ...due, missing: [CBM_ARM64_FILE] }), `::error::${CBM}: arm64: ${CBM_SUMS} has no entry for ${CBM_ARM64_FILE} (sha256 ${shaOf(CBM_ARM64)})\n`],
  ["a failed archive download", update(CBM, { ...due, fail: [CBM_AMD64] }), `::error::${CBM}: amd64: download of ${CBM_AMD64} failed\n`],
  ["a failed checksum download", update(CBM, { ...due, fail: [CBM_SUMS] }), `::error::${CBM}: amd64: download of ${CBM_SUMS} failed\n`],
  ["a failed release list", update(CBM, { ...due, fail: ["releases"] }), `::error::${CBM}: cannot load the releases of DeusData/codebase-memory-mcp\n`],
  ["no eligible release", update(CBM, { before: cbmAt("9.0.0"), releases: [release("v10.0.0", { days: 1 })] }), `::error::${CBM}: no eligible release found\n`],
  ["a wrong last line", update(CBM, { ...due, before: `${due.before}true\n` }), "last line is not main \"$@\"; refusing to source it\n"],
  ["a missing version line", update(CBM, { ...due, before: due.before.replace("readonly PIN_CBM_VERSION=", "PIN_CBM_VERSION=") }), "no line readonly PIN_CBM_VERSION=\"X.Y.Z\"\n"],
  ```

  The merge of neighbours takes node in place of `rg`:

  ```ts
  const NODE_AMD64 = `${NODE_DIR}/node-v26.10.0-linux-x64.tar.xz`;
  const NODE_ARM64 = `${NODE_DIR}/node-v26.10.0-linux-arm64.tar.xz`;
  ```

  (behind `NODE_DIR`, used in the entry of node in `UPDATED` too); in `mergeOfNeighbours` the base is `setPin(nodeAt("26.9.0"), "CBM_VERSION", "0.9.0")`, the file `node` is written with `withPins(base, "NODE", "26.10.0", NODE_AMD64, NODE_ARM64)`, the command is `["merge-file", "-p", "node", "base", "cbm"]`, and the expected text is `withPins(withPins(real, "NODE", "26.10.0", NODE_AMD64, NODE_ARM64), "CBM", "0.10.0", CBM_AMD64, CBM_ARM64)`.
- `development/scripts/test/pins.test.ts`, the last test: its name ends with `yields 4 distinct https URLs (2 tools x 2 arches)`, and both `6` become `4`.
- `development/scripts/test/support/curl.sh`: the case `*.sha256)` goes.

**Step 3.** Run `bats install/test` and `pnpm --filter build-scripts test`. Expected: failures. In bats every run reports the missing tool `rg`; the pins count 9 lines; in the workspace tests the matrix of `pin-update.yml` and the installable tools count 3, and `pins.test.ts` sees 6 URLs.

**Step 4.** Change `install/install.sh`: remove the three lines `PIN_RG_...` with one of the blank lines around them, the rows `rg|required|yes` in `TOOLS`, `rg|rg|explore.bin.rg` in `CONFIG_TOOL_KEYS` and `rg|explore.bin.rg` in `CONFIG_PATH_KEYS`, and the cases `rg)` in `pin_version` and in `tool_source`. Nothing else changes: the state `update` stays for `node`, and the repair of the configuration and `--uninstall --purge` read the file and the log whatever `TOOLS` holds.

**Step 5.** Change the scripts and the workflows:

- `.github/scripts/pin-update.sh`: the usage line names `<node|codebase-memory-mcp>`; the case `rg)` goes; the comment above the `case` becomes `# sums: name of the checksum file in the directory of the archive`; `sums_url="${url%/*}/${sums//@file@/"$file"}"` becomes `sums_url="${url%/*}/$sums"`.
- `.github/scripts/pin-pr.sh`: the usage line names `<node|codebase-memory-mcp>`.
- `.github/scripts/install-e2e.sh`: `for tool in node codebase-memory-mcp; do`; drop `"rg installed"` from `expect_rows install1` and `.local/bin/rg` from the list of files.
- `.github/workflows/pin-update.yml`: `tool: [codebase-memory-mcp, node]`.
- `.github/workflows/pr.yml`: the step `Install ripgrep` with its `run` line goes.

**Step 6.** Run the commands of step 3 again. Expected: every test passes.

**Step 7.** Checks: `shellcheck install/install.sh .github/scripts/*.sh`; the format check for the changed files except `install.bats`; `git grep -niwE 'rg|ripgrep' -- services install/install.sh .github development/scripts units` lists only `services/aidevassist/internal/backend/search/`, `services/aidevassist/internal/doctor/doctor_test.go` and the unknown tool in `development/scripts/test/pin-update.test.ts`; `git grep -nE 'explore\.(bin|limits)\.rg|PIN_RG' -- install` lists only the new test in `install/test/install.bats`. `pnpm lint` runs in CI only. Commit with the message `Installer: ripgrep is no longer installed, pinned or needed in CI`.

### Task 13: Documentation and the acceptance checks

Files: change `docs/specs/text-search.md`, `docs/external-programs.md`, `docs/handover.md`, `docs/explore.md`, `docs/daemon.md`.

Consumes: `installer without rg`, `explore.limits.search`, `backendText`, `comparison test`. Produces: `documentation`.

No behavior changes, so the checks are the commands at the end. Write no measured number that is not in this plan: the caller adds the numbers of this step afterwards, each at a place that the section "Left to the caller" names.

**Step 1.** Replace `docs/specs/text-search.md` as a whole. The numbers in brackets mark where the implementation corrected the first version of the page.

````markdown
# Spec: text search in the process

As of: 2026-12-28 · Status: implemented (`services/aidevassist/internal/backend/search`) · Kind: internal · Step 2 of [external-programs.md](../external-programs.md)

Replaces ripgrep with an own package. The interface stays: a query for a literal, and hits as path and line, ordered by both. The implementation corrected the first version of this page in 18 places; they are marked with (n). "Before" is the behavior of ripgrep 16.0.0 with the flags the daemon used.

## What it replaced

The daemon started `rg --json --sort path` per search and read its events. Four places use the search: the lenses `text` and `symbol`, the text fallback of the language lenses, the mentions of `impact` with `base`, and the anchor search. The hits carried `via: "rg"`; now they carry `via: "text"`, and `backends` says `text` too.

## Files

The list comes from one git call for the root (1), `ExecGit.Listing`:

```text
git -C <root> -c core.fsmonitor=false ls-files -z --stage --cached --others --exclude-standard
```

`--stage` marks a submodule by its mode; an unmerged file is listed once per stage, and the search removes duplicates. The environment holds `GIT_NO_LAZY_FETCH=1` and an empty `GIT_ALLOW_PROTOCOL`, so that a listing starts no fetch, no transport and no program of the configuration. A root is always the top level of a working tree, so no other source is needed. There is no cache: each search asks git once.

| Case                                              | Before                                                  | Now                                                                                                                                                       |
| ------------------------------------------------- | ------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------- |
| ignored and not tracked (2)                       | skipped, but found when a glob of the scope matched it  | never searched, whatever the scope says; `.git` neither                                                                                                   |
| tracked although an ignore rule matches           | skipped                                                 | **searched**: git treats such a file as part of the repository                                                                                            |
| hidden file, or below a hidden directory (3)      | skipped; a scope had to match the hidden directory too  | skipped, unless a glob of the scope without `!` matches the file: `.github/**` finds the workflows, and so does `**/*.yml`                                |
| `.ignore`, `.rgignore` (4)                        | respected, but lifted by a scope that matched the file  | always respected, with and without a scope, also for tracked files                                                                                        |
| a hidden name that an ignore file re-includes (7) | visible                                                 | the same for `.ignore` and `.rgignore`, and for `.gitignore` in a nested repository; not for the `.gitignore` files of the root, which only git reads      |
| `!name` in `.ignore` for a file git ignores (8)   | searched                                                | only in a nested repository; for the root git does not list the file                                                                                      |
| an `.ignore` above the root (9)                   | respected                                               | not read: a root gives the same answer wherever it lies                                                                                                   |
| submodule, nested repository (13)                 | searched                                                | searched; its directories are walked in the process, see below                                                                                            |
| symbolic link                                     | not followed                                            | the same, at every component of a path                                                                                                                    |
| larger than 2 MiB                                 | skipped                                                 | the same                                                                                                                                                  |
| binary: a NUL byte (5)                            | skipped, or cut at a NUL that came late                 | a NUL anywhere in the file: skipped                                                                                                                       |
| UTF-16 with a byte order mark (6)                 | searched                                                | binary, as for git                                                                                                                                        |
| deleted but still in the index                    | not seen                                                | skipped without an error                                                                                                                                  |
| cannot be read                                    | skipped, the rest counts                                | the same                                                                                                                                                  |

The hits come in the order of the paths, component by component (11): `a/x` before `a-b/x`, and both before `a.go`. The order decides which hits fall under the limit.

A file of the data class C3 is taken out **before** it is opened, by a function on the path (`Query.Exclude`) that comes before every other rule. No scope and no ignore file can undo it. Every component of a path is opened with `O_NOFOLLOW`, so a link never leads to such a file or out of the root, also when it appears while the search runs.

## Submodules and nested repositories

git does not run in them (13): their configuration can start programs, for example through `core.fsmonitor` or a promisor remote, and `core.worktree` moves a listing elsewhere. The search walks their directories itself.

- `.gitignore` counts from the directory of the repository down, behind `.rgignore` and `.ignore`. In a repository inside it the files above do not apply.
- What such a repository tracks is not known, so a tracked file that an ignore rule matches is skipped there (14).
- Its `.git/info/exclude` and the global excludes of the user are not read, so files that only they ignore are searched (15).
- One below a hidden directory is searched only when an ignore rule re-includes every hidden component, not for a scope (16): the worktrees below `.claude/` would repeat every hit.
- More than 500,000 entries in all walked directories of one search are an error that names `.ignore` as the remedy (17).

## Matching

- **Literal only.** The regular expressions of the old query had no caller and are gone.
- **Smart case:** a pattern without an upper-case letter ignores case, with the simple case folding of Unicode. An ASCII pattern is found by folding ASCII; when it has a `k` or an `s` and the file holds the Kelvin sign or the long s, or when it has another letter outside ASCII, the characters are compared one by one, which keeps the byte offsets (10).
- **Word:** the characters next to a hit are no word characters, by the rules of `rg --word-regexp`.
- **A line counts once.** Lines end at `\n`.
- **Globs** keep the meaning of `rg --glob`: gitignore syntax relative to the root, a leading `!` excludes, the last match wins, a pattern without `/` matches at any depth, and a pattern matches only the path itself: `src` finds no file below `src`, `src/**` does. `?` and a class match one character, not one byte (18). The same matcher reads the ignore files, so braces have a meaning in the `.gitignore` of a nested repository that git does not give them.

## Limits

- As many workers as there are processors read the files, bounded over all searches of the process. The hits are the first ones in path order, whatever the workers finish first.
- `maxScan` (5,000 matches) stays. `Total` is then a lower bound, as before.
- `explore.limits.search` searches run at once, with the range and the default of the former `explore.limits.rg`. One place covers a whole search, its git call included.
- A cancelled context ends a search between two files and returns an error, never a part of a result. Only the limit of the lens applies to the git call.
- A panic fails the search with an error and does not end the daemon (12).

## Configuration

`explore.bin.rg` is removed, and `explore.limits.rg` is renamed to `explore.limits.search`. Whoever had set the old limit gets the default back and sets the new key. `doctor` has no check `bin.rg`; its check `explore` still runs a text search.

## Tests

- **Comparison with `rg`**, a test that runs when `AIDEVASSIST_LIVE_RG` names a binary (CI has none): 200 patterns, with and without `Word` and with globs, on this repository and on a synthetic one. The differences of the table above are checked one by one on both sides.
- Fuzz tests for folding and for the word rule against a slow reference.
- No C3 file is opened: `inotify` watches one in the root, one in a submodule and the target of links, also while a file is swapped for a link.

## Measurements

A throwaway program with the same steps needed 236 ms for 151 MB of Go sources, the git call included, and `rg --sort path` 239 ms (four cores).

## Known limits

- A scope no longer reaches a file that git ignores. `Read` and `Grep` of the session still do.
- A repository that tracks generated files and hides them with an ignore rule gets hits in them, and they take places of the evidence limit. An `.ignore` hides them. If that turns out to be common, tracked and ignored files become a group that is searched last.
- In a partial clone with a sparse checkout, a `.gitignore` outside the checkout is not applied.
- A file under another name, renamed or with a second hard link, counts by that name for the data classes.
- git's search for untracked files is not parallel and can take most of the time on a very large repository.
````

**Step 2.** `docs/external-programs.md`:

- The line "As of": `As of: 2026-12-27` becomes `As of: 2026-12-28`, and `Status: step 1 implemented, the others planned` becomes `Status: steps 1 and 2 implemented, the others planned`.
- The end of the first sentence, "since step 1 it no longer starts `gitleaks`", becomes "since the steps 1 and 2 it no longer starts `gitleaks` and `rg`".
- Row 2 of the first table: `an own package that searches the files git lists` becomes `an own package that searches the files git lists (done)`.
- "Decisions to confirm": the first sentence `The owner has confirmed the second one; the first is open.` becomes `The owner has confirmed both.` In decision 1 `Proposed: accept it.` becomes `Confirmed by the owner on 2026-12-28: the loss is accepted.`, and the last sentence `The alternative keeps CBM as an optional backend.` becomes `The rejected alternative kept CBM as an optional backend.`

**Step 3.** `docs/handover.md`:

- Behind the last bullet of "Since then, by release" add: "- After `v0.6.0`: the text search runs in the daemon instead of an `rg` process, hits carry `via: "text"`, the key `explore.limits.search` replaces the one named after `rg`, and the installer no longer installs `rg`. Tracked files that an ignore rule matches and hidden files that a scope names are found now, ignored files no longer ([spec](specs/text-search.md))."
- The row "Unmerged branch": "Both apply cleanly to `main`." becomes "The first one changes the removed package `internal/backend/rg` and no longer applies; a scope reaches hidden files now."
- The row "Confirm a decision": "the owner has said yes or no to losing the graph for languages without a server" becomes "done on 2026-12-28: the owner accepts that languages without a server lose the graph with step 4b"; the link behind it stays.
- Row 2: the cell "Done when" becomes "done: [text-search](specs/text-search.md) is implemented and `rg` is gone from the installer, the pins, CI and `doctor`".
- Row 4b already needs only the numbers of 4a; it does not change.

**Step 4.** `docs/explore.md`:

| Place                                         | Old fragment                                                             | New text                                                                                                          |
| --------------------------------------------- | ------------------------------------------------------------------------ | ----------------------------------------------------------------------------------------------------------------- |
| "Not implemented yet", row "no milestone yet" | `the rg, scope, anchor and repository-state caches`                      | `the text search, scope, anchor and repository-state caches`                                                      |
| the same table                                | the row "step 2"                                                         | the row goes                                                                                                      |
| §1, bullet "Daemon"                           | `upstream connections (CBM, LSP, rg, d1)`                                | `upstream connections (CBM, LSP, d1), the text search`                                                            |
| §3, row "Text search"                         | `` `rg --json` ``                                                        | `in the process (`internal/backend/search`) over the files that git lists`                                        |
| §4, diagram                                   | `└─ rg    exec → ripgrep`                                                | `└─ search  files of git ls-files, read in the process`                                                           |
| §4.1                                          | `` `internal/backend/{cbm,claudep,d1,embed,lsp,rg}` ``                   | `` `internal/backend/{cbm,claudep,d1,embed,lsp,search}` ``                                                        |
| §7.4, row "Binaries"                          | `explore.bin.{git,rg,cbm,npx,node,claude}`                               | `explore.bin.{git,cbm,npx,node,claude}`                                                                           |
| §7.6, limits                                  | `rg processes globally` and `explore.limits.rg`                          | `Text searches globally` and `explore.limits.search`                                                              |
| §7.6, last bullet                             | `the number of rg slots`                                                 | `the number of search slots`                                                                                      |
| §7.7, line "State"                            | `the rg, scope, anchor and repository-state caches are open`             | `the text search, scope, anchor and repository-state caches are open`                                             |
| §8, line "State"                              | `State: rg, LSP, CBM, d1 and concept lenses`                             | `State: text search, LSP, CBM, d1 and concept lenses`                                                             |
| §8.2, row "Anchor"                            | `is searched as a whole word with rg, which ignores case`                | `is searched as a whole word with the text search, which ignores case`                                            |
| §8.4, row "Not filtered"                      | ``accepts only `rg` evidence``                                           | `accepts only evidence of the text search`                                                                        |
| §8.5, row "Which evidence"                    | `lenses that come from rg`                                               | `lenses that come from the text search`                                                                           |
| §10.1, sample, `[explore.limits]`             | `rg = 4                                  # strict`                       | `search = 4                              # strict`                                                                |
| §10.1, sample, `[explore.bin]`                | the line `rg = "rg"`                                                     | the line goes                                                                                                     |
| §10.1, "Of these keys"                        | `` `explore.bin.git`, `explore.bin.rg`, ``                               | `` `explore.bin.git`, ``                                                                                          |
| §11, row "LSP cap reached"                    | `fallback to rg and`                                                     | `fallback to the text search and`                                                                                 |
| §13, `aidevassist doctor`                     | `the whole path from socket to rg` and `for the six configured binaries` | `the whole path from the socket to the search` and `for the five configured binaries`                             |
| §14, row "Adapter"                            | `rg on a fixture`                                                        | `the text search on repositories that git made, on fixtures and, with `AIDEVASSIST_LIVE_RG`, against a real `rg`` |

The row "M1" of the milestones keeps `rg backend`: it says what was built then. The heading `### 8.3 rg` becomes `### 8.3 Text search`, and the paragraph and these rows below it become as follows; the rows "`text` lens", "Hits", "Companions", "Outside the root", "Timeout" and "Panic" stay:

```markdown
In `internal/backend/search`, in the daemon itself. The rules, their reasons and the differences to the `rg` process it replaced are in [text-search](specs/text-search.md).
```

| Row                 | New second cell                                                                                                                                                                                                                                                                                                                                                         |
| ------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `Pattern`           | `literal, smart case; never a regular expression`                                                                                                                                                                                                                                                                                                                       |
| `` `symbol` lens `` | the last sentence `rg cannot tell a definition from a use.` becomes `The search cannot tell a definition from a use.`                                                                                                                                                                                                                                                   |
| `` `scope` ``       | `globs in gitignore syntax relative to the root, with braces; a leading `!`excludes, the last match wins,`src`matches no file below`src`, `src/**`does. An invalid glob is an error of the lens.`at` is ignored`                                                                                                                                                        |
| `Output`            | `path and line, ordered by path (component by component) and line, so equal calls give equal answers`                                                                                                                                                                                                                                                                   |
| `Files`             | `what `git ls-files`lists for the root, tracked or not, without ignored files, and what lies in submodules and nested repositories, which the daemon walks without git.`.ignore`and`.rgignore` hide files, also from a scope. Hidden files only when a glob of the scope matches them. Links are not followed; files above 2 MiB and files with a NUL byte are skipped` |
| `Status`            | `rg failure, timeout, cancellation` becomes `a failed search, timeout, cancellation`                                                                                                                                                                                                                                                                                    |
| `Limits`            | `` `explore.limits.rg` searches `` becomes `` `explore.limits.search` searches ``                                                                                                                                                                                                                                                                                       |

**Step 5.** `docs/daemon.md`, step 5 of the explore call: `` `text` and `symbol` lenses are answered by ripgrep (`explore.bin.rg`, `explore.limits.rg` searches at once) `` becomes `` `text` and `symbol` lenses are answered by a search in the daemon over the files that git lists (`explore.limits.search` searches at once, see [text-search](specs/text-search.md)) ``. `internal/api/explore.go` does not change.

**Step 6.** Format the changed pages: `dprint fmt docs/specs/text-search.md docs/external-programs.md docs/handover.md docs/explore.md docs/daemon.md --excludes-override '**/node_modules' '**/pnpm-lock.yaml' '**/*.mjs' '**/*.bats' 'plugins/*/plugin/**'`. It aligns the tables. Then run the same with `check`. Expected: no output about a file.

**Step 7.** Acceptance checks. Run each at the top of the checkout and compare:

```bash
grep -nwE 'rg|ripgrep' docs/explore.md docs/daemon.md
```

Expected: only the paragraph of §8.3, the row "Adapter" and the row "M1" of `docs/explore.md`.

```bash
test ! -e services/aidevassist/internal/backend/rg && echo gone
git grep -n 'backend/rg"' -- '*.go'
git grep -niwE 'rg|ripgrep' -- services install/install.sh .github development/scripts units | cut -d: -f1 | sort -u
git grep -lE 'explore\.(bin|limits)\.rg|PIN_RG'
git diff --stat "$(git merge-base origin/main HEAD)" -- plugins services/aidevassist/go.mod services/aidevassist/go.sum
(cd services/aidevassist && go list -f '{{.Imports}}' ./internal/backend/search)
```

Expected: `gone`; nothing; only files below `services/aidevassist/internal/backend/search/`, `services/aidevassist/internal/doctor/doctor_test.go` and `development/scripts/test/pin-update.test.ts`; only `docs/specs/text-search.md`, `docs/external-programs.md`, files below `docs/build/` and `install/test/install.bats`; nothing; a list without `os/exec` and `internal/projcfg`.

**Step 8.** Run the commands `Test` and `Lint` of the toolchain. Commit with the message `Docs: the text search runs in the process`.

## Left to the caller

These criteria of the spec need a real `rg`, a running daemon, a push or a comparison with `main`, so no task covers them. The caller does them after task 13 and before the pull request, and commits the numbers and a further difference as a commit of its own:

- The comparison: `AIDEVASSIST_LIVE_RG=<ripgrep 16.0.0> go test -v -timeout 30m ./internal/backend/search -run Ripgrep`. A difference that no row of `TestNamedDifferencesFromRipgrep` names is a defect, or it gets a row there and one in `docs/specs/text-search.md`.
- The times of the search of `main` and of the new one, on this repository and on about 150 MB of sources, the git call included. Places for the numbers: in `docs/specs/text-search.md`, section "Measurements", one sentence behind the existing one ("The finished search needed ... on this repository and ... for ... of sources, `rg --sort path` ... and ..."); in `docs/external-programs.md`, section "Measurements", the last cell of the row "text search in this repository", which holds the number of the trial. When the new search takes more than a quarter longer than `rg --sort path` on the large one, the pull request is not merged before the cause is found.
- The live test: a foreground daemon without `rg` in its `PATH` and a real stdio MCP session (a `text` lens, a `symbol` lens and one with a scope answer with `via: "text"`; a name in a tracked file that an ignore rule matches is found, where the binary of `main` returns nothing; the scope `.github/**` finds a line of a workflow; a name in a submodule is found), and the new installer over an installation of the previous release that has `rg` in `installed-tools.tsv` and both removed keys in its configuration.
- The arm `replay` of `docs/explore-training.md` on equal plans with the binary of `main` and the new one: the total does not fall, or the pull request shows the cases.
- The pull request: the comparison with every difference, the live test, `replay`, the times, and the sentence that a configured `explore.limits.rg` falls back to the default and has to be set again as `explore.limits.search`.

## Machine-readable tasks

```json
[
  {
    "id": 1,
    "title": "Listing names the files and the nested repositories in one git call",
    "files": ["services/aidevassist/internal/projcfg/git.go", "services/aidevassist/internal/projcfg/listing_test.go"],
    "consumes": [],
    "produces": ["ExecGit.Listing"],
    "complexity": "standard"
  },
  {
    "id": 2,
    "title": "The matcher for scopes and ignore files",
    "files": [
      "services/aidevassist/internal/backend/search/search.go",
      "services/aidevassist/internal/backend/search/glob.go",
      "services/aidevassist/internal/backend/search/glob_test.go"
    ],
    "consumes": ["ExecGit.Listing"],
    "produces": ["glob", "parseGlob", "scope", "parseScope", "parseIgnore", "last"],
    "complexity": "standard"
  },
  {
    "id": 3,
    "title": "Finding a literal in a text",
    "files": ["services/aidevassist/internal/backend/search/match.go", "services/aidevassist/internal/backend/search/match_test.go"],
    "consumes": ["glob"],
    "produces": ["matcher", "newMatcher"],
    "complexity": "standard"
  },
  {
    "id": 4,
    "title": "Opening files without following a link",
    "files": ["services/aidevassist/internal/backend/search/open.go", "services/aidevassist/internal/backend/search/open_test.go"],
    "consumes": ["matcher"],
    "produces": ["maxFileSize", "openRoot", "openDir", "readFile", "put"],
    "complexity": "complex"
  },
  {
    "id": 5,
    "title": "The rules that select a file",
    "files": ["services/aidevassist/internal/backend/search/files.go", "services/aidevassist/internal/backend/search/files_test.go"],
    "consumes": ["scope", "parseScope", "parseIgnore", "last", "openRoot", "openDir", "readFile", "put"],
    "produces": ["cleanNames", "inOrder", "comparePaths", "gitKind", "folder", "tree", "newTree"],
    "complexity": "complex"
  },
  {
    "id": 6,
    "title": "The walk of nested repositories",
    "files": ["services/aidevassist/internal/backend/search/walk.go", "services/aidevassist/internal/backend/search/walk_test.go"],
    "consumes": ["cleanNames", "inOrder", "gitKind", "folder", "tree", "newTree", "openDir", "readFile", "parseScope", "put"],
    "produces": ["tree.names", "entryLimit"],
    "complexity": "complex"
  },
  {
    "id": 7,
    "title": "The search with its workers",
    "files": ["services/aidevassist/internal/backend/search/search.go", "services/aidevassist/internal/backend/search/search_test.go"],
    "consumes": ["ExecGit.Listing", "newMatcher", "matcher", "parseScope", "openRoot", "openDir", "readFile", "newTree", "tree", "tree.names", "put"],
    "produces": ["Git", "Searcher", "Query", "Hit", "Result", "Searcher.Search", "maxScan", "places", "s", "fixture", "paths"],
    "complexity": "complex"
  },
  {
    "id": 8,
    "title": "Tests with real repositories and a watch on C3 files",
    "files": ["services/aidevassist/internal/backend/search/repo_test.go"],
    "consumes": ["Searcher.Search", "maxScan", "s", "fixture", "put", "ExecGit.Listing"],
    "produces": ["found", "nest", "verified search"],
    "complexity": "complex"
  },
  {
    "id": 9,
    "title": "The comparison with a real ripgrep",
    "files": ["services/aidevassist/internal/backend/search/live_test.go"],
    "consumes": ["verified search", "found", "nest", "put", "s", "maxScan", "comparePaths"],
    "produces": ["comparison test"],
    "complexity": "standard"
  },
  {
    "id": 10,
    "title": "Lenses, anchor and daemon use the new search",
    "files": [
      "services/aidevassist/internal/lens/lens.go",
      "services/aidevassist/internal/lens/class.go",
      "services/aidevassist/internal/lens/lang.go",
      "services/aidevassist/internal/lens/diff.go",
      "services/aidevassist/internal/lens/companion.go",
      "services/aidevassist/internal/lens/filter.go",
      "services/aidevassist/internal/anchor/anchor.go",
      "services/aidevassist/internal/daemon/server.go",
      "services/aidevassist/internal/lens/lens_test.go",
      "services/aidevassist/internal/lens/class_test.go",
      "services/aidevassist/internal/lens/companion_test.go",
      "services/aidevassist/internal/lens/diff_test.go",
      "services/aidevassist/internal/lens/filter_test.go",
      "services/aidevassist/internal/lens/graph_test.go",
      "services/aidevassist/internal/lens/lang_test.go",
      "services/aidevassist/internal/lens/step_test.go",
      "services/aidevassist/internal/anchor/anchor_test.go",
      "services/aidevassist/internal/daemon/explore_test.go",
      "services/aidevassist/internal/daemon/explore_lsp_test.go",
      "services/aidevassist/internal/daemon/explore_rg_test.go",
      "services/aidevassist/internal/daemon/explore_search_test.go"
    ],
    "consumes": ["comparison test", "Searcher.Search", "Query", "Result", "Hit", "ExecGit.Listing"],
    "produces": ["lenses on search", "backendText"],
    "complexity": "standard"
  },
  {
    "id": 11,
    "title": "The old package, its keys and the check of doctor are gone",
    "files": [
      "services/aidevassist/internal/backend/rg/rg.go",
      "services/aidevassist/internal/backend/rg/rg_test.go",
      "services/aidevassist/internal/config/schema.go",
      "services/aidevassist/internal/config/config_test.go",
      "services/aidevassist/internal/config/paths_test.go",
      "services/aidevassist/internal/configui/table_test.go",
      "services/aidevassist/internal/daemon/server.go",
      "services/aidevassist/internal/daemon/server_test.go",
      "services/aidevassist/internal/daemon/explore_search_test.go",
      "services/aidevassist/internal/doctor/doctor.go",
      "services/aidevassist/internal/doctor/doctor_test.go",
      "services/aidevassist/internal/projcfg/git_test.go",
      "services/aidevassist/internal/dataclass/dataclass.go",
      "services/aidevassist/internal/dataclass/dataclass_test.go",
      "services/aidevassist/internal/lens/lang_test.go"
    ],
    "consumes": ["lenses on search"],
    "produces": ["explore.limits.search", "no rg in the Go code"],
    "complexity": "standard"
  },
  {
    "id": 12,
    "title": "The installer, the pins and CI without ripgrep",
    "files": [
      "install/install.sh",
      "install/test/install.bats",
      ".github/scripts/pin-update.sh",
      ".github/scripts/pin-pr.sh",
      ".github/scripts/install-e2e.sh",
      ".github/workflows/pin-update.yml",
      ".github/workflows/pr.yml",
      "development/scripts/test/pin-update.test.ts",
      "development/scripts/test/pin-pr.test.ts",
      "development/scripts/test/pins.test.ts",
      "development/scripts/test/support/curl.sh"
    ],
    "consumes": ["explore.limits.search", "no rg in the Go code"],
    "produces": ["installer without rg"],
    "complexity": "standard"
  },
  {
    "id": 13,
    "title": "Documentation and the acceptance checks",
    "files": [
      "docs/specs/text-search.md",
      "docs/external-programs.md",
      "docs/handover.md",
      "docs/explore.md",
      "docs/daemon.md"
    ],
    "consumes": ["installer without rg", "explore.limits.search", "backendText", "comparison test"],
    "produces": ["documentation"],
    "complexity": "standard"
  }
]
```
