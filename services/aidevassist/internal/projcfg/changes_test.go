package projcfg

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gittest"
)

// commitAll commits everything in dir and tags the commit when tag is set.
func commitAll(t *testing.T, dir, tag string) {
	t.Helper()

	gittest.CommitAll(t, dir, "change")

	if tag != "" {
		gittest.Run(t, dir, "tag", tag)
	}
}

func wantChanges(t *testing.T, dir, base string, want []ChangedFile) {
	t.Helper()

	got, _, err := ExecGit{Bin: "git"}.ChangedLines(context.Background(), dir, base)
	if err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(got, want) {
		t.Errorf("ChangedLines = %+v\nwant %+v", got, want)
	}
}

func TestChangedLinesCoversCommittedStagedUnstagedAndUntracked(t *testing.T) {
	dir := repo(t, "")
	file := func(name string) string { return filepath.Join(dir, name) }

	writeFile(t, file(".gitignore"), "ignored.go\n")
	writeFile(t, file("committed.go"), "one\ntwo\nthree\n")
	writeFile(t, file("staged.go"), "one\n")
	writeFile(t, file("unstaged.go"), "one\n")
	commitAll(t, dir, "base")

	writeFile(t, file("committed.go"), "one\n2\nthree\n")
	commitAll(t, dir, "")

	writeFile(t, file("staged.go"), "one\ntwo\nthree\n")
	gittest.Run(t, dir, "add", "staged.go")
	writeFile(t, file("unstaged.go"), "1\n")
	writeFile(t, file("untracked.go"), "new\n")
	writeFile(t, file("ignored.go"), "new\n")

	// A nested repository is listed by git as a directory and belongs to somebody else.
	if err := os.Mkdir(file("nested"), 0o755); err != nil {
		t.Fatal(err)
	}

	gittest.Run(t, file("nested"), "init", "-q")
	writeFile(t, file("nested/x.go"), "x\n")
	commitAll(t, file("nested"), "")

	wantChanges(t, dir, "base", []ChangedFile{
		{Path: "committed.go", Lines: []LineRange{{2, 2}}},
		{Path: "staged.go", Lines: []LineRange{{2, 3}}},
		{Path: "unstaged.go", Lines: []LineRange{{1, 1}}},
		{Path: "untracked.go", Lines: []LineRange{{1, math.MaxInt}}},
	})
}

func TestChangedLinesListsAFileThatOnlyLeftTheIndexOnce(t *testing.T) {
	dir := repo(t, "")

	writeFile(t, filepath.Join(dir, "a.go"), "a\n")
	commitAll(t, dir, "base")
	gittest.Run(t, dir, "rm", "-q", "--cached", "a.go")

	wantChanges(t, dir, "base", []ChangedFile{{Path: "a.go", Lines: []LineRange{{1, math.MaxInt}}}})
}

// forked returns a repository whose branch upstream changed b.go after the checked-out branch left
// it, and whose checked-out branch changed a.go since.
func forked(t *testing.T) string {
	t.Helper()

	dir := repo(t, "")

	writeFile(t, filepath.Join(dir, "a.go"), "a\n")
	writeFile(t, filepath.Join(dir, "b.go"), "b\n")
	commitAll(t, dir, "")

	gittest.Run(t, dir, "checkout", "-q", "-b", "upstream")
	writeFile(t, filepath.Join(dir, "b.go"), "changed upstream\n")
	commitAll(t, dir, "")

	gittest.Run(t, dir, "checkout", "-q", "-")
	writeFile(t, filepath.Join(dir, "a.go"), "changed here\n")
	commitAll(t, dir, "")

	return dir
}

func TestChangedLinesStartsAtTheMergeBase(t *testing.T) {
	wantChanges(t, forked(t), "upstream", []ChangedFile{{Path: "a.go", Lines: []LineRange{{1, 1}}}})
}

func TestChangedLinesRemovalDeletionRenameAndBinary(t *testing.T) {
	dir := repo(t, "")
	file := func(name string) string { return filepath.Join(dir, name) }

	writeFile(t, file("bin.dat"), "a\x00b\n")
	writeFile(t, file("gone.go"), "this file\nis removed\n")
	writeFile(t, file("old.go"), "l1\nl2\nl3\nl4\nl5\nl6\nl7\nl8\nl9\nl10\n")
	writeFile(t, file("short.go"), "a\nb\nc\nd\n")
	commitAll(t, dir, "base")

	writeFile(t, file("bin.dat"), "a\x00c\n")
	writeFile(t, file("short.go"), "a\nb\nd\n")
	writeFile(t, file("moved.go"), "l1\nl2\nl3\nl4\nfive\nl6\nl7\nl8\nl9\nl10\n")

	for _, name := range []string{"gone.go", "old.go"} {
		if err := os.Remove(file(name)); err != nil {
			t.Fatal(err)
		}
	}

	commitAll(t, dir, "")

	wantChanges(t, dir, "base", []ChangedFile{
		{Path: "gone.go", Deleted: true},
		{Path: "moved.go", Lines: []LineRange{{5, 5}}},
		{Path: "short.go", Lines: []LineRange{{First: 3, Last: 2}}},
	})

	// The binary file has no changed lines.
	if _, bare, err := (ExecGit{Bin: "git"}).ChangedLines(context.Background(), dir, "base"); err != nil || bare != 1 {
		t.Errorf("files without lines = %d, %v; want 1", bare, err)
	}
}

func TestChangedLinesReadsUnusualNamesAndIgnoresPrefixConfiguration(t *testing.T) {
	dir := repo(t, "")
	names := []string{`qu"ote.go`, "with space.go", "ü.go"}

	for _, name := range names {
		writeFile(t, filepath.Join(dir, name), "x\n")
	}

	commitAll(t, dir, "base")

	// The added lines look like the headers of a diff.
	writeFile(t, filepath.Join(dir, names[0]), "y\n")
	writeFile(t, filepath.Join(dir, names[1]), "x\n++ b/x\n-- a/y\nz\n")
	writeFile(t, filepath.Join(dir, names[2]), "y\n")

	want := []ChangedFile{
		{Path: names[0], Lines: []LineRange{{1, 1}}},
		{Path: names[1], Lines: []LineRange{{2, 4}}},
		{Path: names[2], Lines: []LineRange{{1, 1}}},
	}

	wantChanges(t, dir, "base", want)

	// The configuration of the temporary repository, never the user's.
	gittest.Run(t, dir, "config", "--local", "diff.noprefix", "true")
	wantChanges(t, dir, "base", want)
}

func TestChangedLinesRefusesABaseThatNamesNoCommit(t *testing.T) {
	g := ExecGit{Bin: "git"}
	empty := repo(t, "")

	if _, _, err := g.ChangedLines(context.Background(), empty, "HEAD"); !errors.Is(err, ErrNoCommit) {
		t.Errorf("repository without commits: %v, want ErrNoCommit", err)
	}

	dir := repo(t, "")
	writeFile(t, filepath.Join(dir, "a.go"), "a\n")
	commitAll(t, dir, "")

	leak := filepath.Join(dir, "leak")

	for _, base := range []string{"unknown", "--output=" + leak} {
		if _, _, err := g.ChangedLines(context.Background(), dir, base); !errors.Is(err, ErrNoCommit) {
			t.Errorf("%s: %v, want ErrNoCommit", base, err)
		}
	}

	if _, err := os.Stat(leak); !os.IsNotExist(err) {
		t.Errorf("a base created a file (%v)", err)
	}
}

// wantNoMergeBase asks for the lines since the tag base on a branch that shares no history with it:
// first unborn, then with a commit of its own.
func wantNoMergeBase(t *testing.T, lines func(dir string) error) {
	t.Helper()

	dir := repo(t, "")

	writeFile(t, filepath.Join(dir, "a.go"), "a\n")
	commitAll(t, dir, "base")

	gittest.Run(t, dir, "checkout", "-q", "--orphan", "other")

	if err := lines(dir); !errors.Is(err, ErrNoMergeBase) {
		t.Errorf("unborn branch: %v, want ErrNoMergeBase", err)
	}

	// Other content: the same tree committed in the same second would be the same commit.
	writeFile(t, filepath.Join(dir, "a.go"), "unrelated\n")
	commitAll(t, dir, "")

	if err := lines(dir); !errors.Is(err, ErrNoMergeBase) {
		t.Errorf("unrelated history: %v, want ErrNoMergeBase", err)
	}
}

func TestChangedLinesNeedsACommonHistory(t *testing.T) {
	wantNoMergeBase(t, func(dir string) error {
		_, _, err := ExecGit{Bin: "git"}.ChangedLines(context.Background(), dir, "base")

		return err
	})
}

func TestChangedLinesReportsAnEndedContextAsSuch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, _, err := (ExecGit{Bin: "git"}).ChangedLines(ctx, t.TempDir(), "main"); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v, want context.Canceled", err)
	}

	// The time runs out while git looks whether HEAD is unborn: that is no missing merge base.
	bin := filepath.Join(t.TempDir(), "git")
	script := "#!/bin/sh\ncase \"$*\" in\n*merge-base*) exit 128 ;;\n*\"--quiet HEAD\") exec sleep 5 ;;\nesac\necho abc\n"

	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	ctx, cancel = context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	if _, _, err := (ExecGit{Bin: bin}).ChangedLines(ctx, t.TempDir(), "main"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("timeout: %v, want context.DeadlineExceeded", err)
	}

	// A git that is killed while it looks whether HEAD is unborn has not said so either.
	killed := fakeGit(t, "case \"$*\" in\n*merge-base*) exit 128 ;;\n*\"--quiet HEAD\") kill -KILL $$ ;;\nesac\necho abc")

	if _, _, err := killed.ChangedLines(context.Background(), t.TempDir(), "main"); err == nil || errors.Is(err, ErrNoMergeBase) {
		t.Errorf("killed: %v, want an error other than ErrNoMergeBase", err)
	}
}

func wantCommitted(t *testing.T, dir, base string, want map[string][]LineRange) {
	t.Helper()

	g := ExecGit{Bin: "git"}

	id, err := g.Head(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}

	head, got, err := g.CommittedLines(context.Background(), dir, base)
	if err != nil {
		t.Fatal(err)
	}

	if head != id || head == "" {
		t.Errorf("head = %q, want %q", head, id)
	}

	if !reflect.DeepEqual(got, want) {
		t.Errorf("CommittedLines = %+v\nwant %+v", got, want)
	}
}

func TestCommittedLinesCountsCommitsOnly(t *testing.T) {
	dir := repo(t, "")
	file := func(name string) string { return filepath.Join(dir, name) }

	writeFile(t, file("edited.go"), "one\ntwo\nthree\n")
	writeFile(t, file("removed.go"), "a\nb\nc\nd\n")
	writeFile(t, file("staged.go"), "one\n")
	writeFile(t, file("unstaged.go"), "one\n")
	commitAll(t, dir, "base")

	writeFile(t, file("edited.go"), "one\n2\nthree\n")
	writeFile(t, file("removed.go"), "a\nb\nd\n")
	writeFile(t, file("added.go"), "x\ny\n")
	commitAll(t, dir, "")

	writeFile(t, file("staged.go"), "staged\n")
	gittest.Run(t, dir, "add", "staged.go")
	writeFile(t, file("unstaged.go"), "unstaged\n")
	writeFile(t, file("edited.go"), "1\n2\n3\n")
	writeFile(t, file("untracked.go"), "new\n")

	wantCommitted(t, dir, "base", map[string][]LineRange{
		"added.go":   {{1, 2}},
		"edited.go":  {{2, 2}},
		"removed.go": {{First: 3, Last: 2}},
	})
}

func TestCommittedLinesStartsAtTheMergeBase(t *testing.T) {
	wantCommitted(t, forked(t), "upstream", map[string][]LineRange{"a.go": {{1, 1}}})
}

// A path that changed without lines at HEAD must be there: its absence would say that it did not change.
func TestCommittedLinesNamesPathsWithoutLines(t *testing.T) {
	dir := repo(t, "")
	file := func(name string) string { return filepath.Join(dir, name) }
	sub := file("sub")

	writeFile(t, file("bin.dat"), "a\x00b\n")
	writeFile(t, file("gone.go"), "this file\nis removed\n")
	writeFile(t, file("run.sh"), "echo run\n")
	writeFile(t, file("old.go"), "pure\nrename\n")
	writeFile(t, file("before.go"), "l1\nl2\nl3\nl4\nl5\nl6\nl7\nl8\nl9\nl10\n")
	commitAll(t, dir, "base")

	writeFile(t, file("bin.dat"), "a\x00c\n")
	writeFile(t, file("empty.go"), "")
	writeFile(t, file("after.go"), "l1\nl2\nl3\nl4\nfive\nl6\nl7\nl8\nl9\nl10\n")

	for _, name := range []string{"gone.go", "before.go"} {
		if err := os.Remove(file(name)); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.Rename(file("old.go"), file("new.go")); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(file("run.sh"), 0o700); err != nil {
		t.Fatal(err)
	}

	gittest.Run(t, dir, "init", "-q", sub)
	writeFile(t, filepath.Join(sub, "x.go"), "x\n")
	commitAll(t, sub, "")
	commitAll(t, dir, "")

	wantCommitted(t, dir, "base", map[string][]LineRange{
		"after.go":  {{5, 5}},
		"before.go": nil,
		"bin.dat":   nil,
		"empty.go":  nil,
		"gone.go":   nil,
		"new.go":    nil,
		"old.go":    nil,
		"run.sh":    nil,
		"sub":       nil,
	})
}

// The names come from one git call and the lines from another: both must give the same key.
func TestCommittedLinesReadsUnusualNames(t *testing.T) {
	dir := repo(t, "")
	names := []string{`qu"ote.go`, "with space.go", "ü.go"}
	want := map[string][]LineRange{}

	for _, name := range names {
		writeFile(t, filepath.Join(dir, name), "x\n")
	}

	commitAll(t, dir, "base")

	for _, name := range names {
		writeFile(t, filepath.Join(dir, name), "y\n")
		want[name] = []LineRange{{1, 1}}
	}

	commitAll(t, dir, "")
	wantCommitted(t, dir, "base", want)
}

func TestCommittedLinesRefusesABaseThatNamesNoCommit(t *testing.T) {
	dir := repo(t, "")
	writeFile(t, filepath.Join(dir, "a.go"), "a\n")
	commitAll(t, dir, "")

	leak := filepath.Join(dir, "leak")

	for _, base := range []string{"unknown", "--output=" + leak} {
		if _, _, err := (ExecGit{Bin: "git"}).CommittedLines(context.Background(), dir, base); !errors.Is(err, ErrNoCommit) {
			t.Errorf("%s: %v, want ErrNoCommit", base, err)
		}
	}

	if _, err := os.Stat(leak); !os.IsNotExist(err) {
		t.Errorf("a base created a file (%v)", err)
	}
}

func TestCommittedLinesNeedsACommonHistory(t *testing.T) {
	wantNoMergeBase(t, func(dir string) error {
		_, _, err := ExecGit{Bin: "git"}.CommittedLines(context.Background(), dir, "base")

		return err
	})
}

func TestCommittedLinesReportsACanceledContextAsSuch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, _, err := (ExecGit{Bin: "git"}).CommittedLines(ctx, repo(t, ""), "main"); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

func TestParseDiff(t *testing.T) {
	long := strings.Repeat("x", 200_000)

	got, bare, err := ParseDiff(strings.NewReader("diff --git a/m b/n\nsimilarity index 100%\nrename from m\nrename to n\ndiff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -0,0 +1 @@\n+" + long + "\n\\ No newline at end of file\n" +
		"--- a/y\n+++ b/y\n@@ -1 +1 @@ func a()\n-a\n\\ No newline at end of file\n+b\n@@ -9,2 +8,0 @@\n-c\n-d\n"))

	want := []ChangedFile{{Path: "x", Lines: []LineRange{{1, 1}}}, {Path: "y", Lines: []LineRange{{1, 1}, {First: 9, Last: 8}}}}
	if err != nil || bare != 1 || !reflect.DeepEqual(got, want) {
		t.Errorf("ParseDiff = %+v, %v; want %+v", got, err, want)
	}

	for _, bad := range []string{
		"--- a/x\n+++ b/../x\n",
		"--- a//etc/passwd\n+++ /dev/null\n",
		"--- a/x\n+++ \"b/x\n",
		"@@ -1 +1 @@\n",
		"@@ -1 +1 @@\n-a\n+b\n",
		"--- a/x\n+++ b/x\n@@ nonsense\n",
		"+++ b/a\n@@ nonsense\n",
		"+++ \"b/a\n",
		// The hunk announces more lines than follow.
		"--- a/x\n+++ b/x\n@@ -1 +1,2 @@\n-a\n+b\n",
		"--- a/x\n+++ b/x\n@@ -1 +1,2 @@\n-a\n+b\ndiff --git a/y b/y\n",
		// A diff without context has no line that is neither removed nor added.
		"--- a/x\n+++ b/x\n@@ -1 +1 @@\n a\n",
	} {
		if files, _, err := ParseDiff(strings.NewReader(bad)); err == nil {
			t.Errorf("%q: %+v, want an error", bad, files)
		}
	}
}

// A git that the context stopped fails with its own error: the caller gets the context's.
func TestEndedPrefersTheErrorOfTheContext(t *testing.T) {
	failed := errors.New("git failed")

	if err := ended(context.Background(), failed); !errors.Is(err, failed) {
		t.Errorf("live context: %v, want the error itself", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := ended(ctx, failed); !errors.Is(err, context.Canceled) || errors.Is(err, failed) {
		t.Errorf("ended context: %v, want context.Canceled alone", err)
	}
}
