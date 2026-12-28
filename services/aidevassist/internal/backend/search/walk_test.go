package search

import (
	"context"
	"errors"
	"fmt"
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

// A directory is read in portions, and all of them count.
func TestTheWalkReadsADirectoryOfSeveralPortions(t *testing.T) {
	dir := t.TempDir()
	want := make([]string, portion+6)

	for i := range want {
		want[i] = fmt.Sprintf("sub/many/f%04d", i)
		put(t, dir, want[i], "x")
	}

	got, err := walkTree(context.Background(), t, dir, nil, nil, nil, []string{"sub"})
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("%d files, %v; want %d", len(got), err, len(want))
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
