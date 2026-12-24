package flow

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gittest"
)

// preparedRun is a merge call that has passed the checks and has merged nothing yet.
func preparedRun(t *testing.T, root string, in MergeInput) *mergeRun {
	t.Helper()

	r := newMergeRun(in)
	r.result.Root, r.tree.root = root, root

	if problem := r.prepare(context.Background()); problem != "" {
		t.Fatal(problem)
	}

	return r
}

func checkDetail(t *testing.T, res *MergeResult, want string) {
	t.Helper()

	if !strings.Contains(res.Detail, want) {
		t.Errorf("detail = %q, want it to contain %q", res.Detail, want)
	}
}

func TestDiffNames(t *testing.T) {
	root := newRepo(t, map[string]string{"a": "a\n", "old": "o\n", "same": "s\n"})
	shell(t, root, "echo x >> a; git mv old new; echo n > 'n l'; git add -A")

	// A renamed file has both names, and a setting of the user does not bring the rename back.
	gittest.Run(t, root, "config", "diff.renames", "true")

	names, err := diffNames(context.Background(), root, "--cached", "HEAD")
	if err != nil {
		t.Fatal(err)
	}

	checkList(t, "names", names, []string{"a", "n l", "new", "old"})

	names, err = diffNames(context.Background(), root, "--diff-filter=A", "--cached", "HEAD")
	if err != nil {
		t.Fatal(err)
	}

	checkList(t, "added names", names, []string{"n l", "new"})

	if names, err := diffNames(context.Background(), root, "missing"); err == nil || names != nil {
		t.Errorf("an unknown commit: names = %q, err = %v, want an error", names, err)
	}
}

func TestMergeKeepsIgnoredFiles(t *testing.T) {
	for _, c := range []struct {
		name  string
		files map[string]string // of the branch
		local string            // the ignored file of the checkout
		main  string            // what main writes to a afterwards
	}{
		{"clean", map[string]string{".env": "branch\n"}, ".env", ""},
		{"conflict", map[string]string{".env": "branch\n", "a": "two\n"}, ".env", "main\n"},
		{"a file where the branch needs a directory", map[string]string{"d/f": "f\n"}, "d", ""},
		{"a directory where the branch has a file", map[string]string{"d": "f\n"}, "d/secret", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := mergeRepo(t, map[string]string{"a": "a\n"})
			one := addTask(t, root, "one", c.files)

			if c.main != "" {
				shell(t, root, "echo main > a; "+gitCommit+"-a -m main")
			}

			writeFile(t, root, ".git/info/exclude", ".env\n/d\n")
			writeFile(t, root, c.local, "secret\n")

			res := mustMerge(context.Background(), t, root, mergeInput(mergeEntry(1, "one", one)))
			checkMerge(t, res, "failed: 1=failed")
			checkDetail(t, res, `"`+c.local+`"`)
			checkTask(t, root, "one", one, true)

			if got := readFile(t, root, c.local); got != "secret\n" {
				t.Errorf("%s = %q, want it untouched", c.local, got)
			}
		})
	}
}

// A file that the target has stopped tracking is not one that the branch adds, unless the branch
// changed it: the merge keeps the deletion and does not write the file.
func TestMergeWithAFileTheTargetUntracked(t *testing.T) {
	for _, c := range []struct {
		name  string
		files map[string]string // of the branch
		want  string
	}{
		{"unchanged on the branch", map[string]string{"one": "1\n"}, "merged: 1=merged"},
		{"changed on the branch", map[string]string{".env": "branch\n"}, "failed: 1=failed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := mergeRepo(t, map[string]string{"a": "a\n", ".env": "base\n"})
			one := addTask(t, root, "one", c.files)

			shell(t, root, "git rm -q --cached .env; echo .env > .gitignore; git add .gitignore; "+gitCommit+"-m untrack")
			writeFile(t, root, ".env", "secret\n")

			res := mustMerge(context.Background(), t, root, mergeInput(mergeEntry(1, "one", one)))
			checkMerge(t, res, c.want)

			if got := readFile(t, root, ".env"); got != "secret\n" {
				t.Errorf(".env = %q, want it untouched", got)
			}
		})
	}
}

func TestMergeKeepsAWorktreeWithANestedOne(t *testing.T) {
	root := mergeRepo(t, map[string]string{"a": "a\n"})
	one := addTask(t, root, "one", map[string]string{".gitignore": "nested/\n"})
	nested := filepath.Join(one, "nested", "sub")
	gittest.Run(t, root, "worktree", "add", "-q", "-b", "sub", nested)
	writeFile(t, nested, "precious", "p\n")

	res := mustMerge(context.Background(), t, root, mergeInput(mergeEntry(1, "one", one)))
	checkMerge(t, res, "merged: 1=merged")
	checkCleanup(t, res.Results[0], "the worktree stays: another worktree lies inside it")
	checkTask(t, root, "one", one, true)

	if got := readFile(t, nested, "precious"); got != "p\n" {
		t.Errorf("precious = %q, want it untouched", got)
	}
}

func TestMergeFromInsideATaskWorktree(t *testing.T) {
	root := mergeRepo(t, map[string]string{"a": "a\n"})
	one := addTask(t, root, "one", map[string]string{".gitignore": "nested/\n"})
	nested := filepath.Join(one, "nested")
	gittest.Run(t, root, "worktree", "add", "-q", "-b", "work", nested)

	in := mergeInput(mergeEntry(1, "one", one))
	in.Target = "work"

	res := mustMerge(context.Background(), t, nested, in)
	checkMerge(t, res, "blocked: 1=pending")
	checkDetail(t, res, "lies inside the worktree")
}

func TestMergeStopsWhenTheBranchIsSwitched(t *testing.T) {
	root := mergeRepo(t, map[string]string{"a": "a\n"})
	one := addTask(t, root, "one", map[string]string{"one": "1\n"})
	two := addTask(t, root, "two", map[string]string{"two": "2\n"})
	gittest.Run(t, root, "branch", "other")
	addHook(t, root, "post-merge", "git symbolic-ref HEAD refs/heads/other")

	res := mustMerge(context.Background(), t, root, mergeInput(mergeEntry(1, "one", one), mergeEntry(2, "two", two)))
	checkMerge(t, res, "failed: 1=merged 2=pending")
	checkCleanup(t, res.Results[0], "the worktree and the branch stay")
	checkDetail(t, res, `the branch "other" is checked out, not "main"`)
	checkTask(t, root, "one", one, true)
	checkTask(t, root, "two", two, true)

	if res.Results[0].Commit != "" || res.Head != gittest.Run(t, root, "rev-parse", "main") {
		t.Errorf("result = %+v, want no commit and the head of the target", res)
	}
}

func TestMergeEntryAfterASwitch(t *testing.T) {
	root := mergeRepo(t, map[string]string{"a": "a\n"})
	one := addTask(t, root, "one", map[string]string{"one": "1\n"})
	r := preparedRun(t, root, mergeInput(mergeEntry(1, "one", one)))
	gittest.Run(t, root, "switch", "-q", "-c", "other")

	if err := r.entry(context.Background(), r.in.Entries[0], &r.result.Results[0]); err != nil {
		t.Fatal(err)
	}

	checkMerge(t, r.result, "failed: 1=failed")
	checkDetail(t, r.result, `the branch "other" is checked out`)
	checkTask(t, root, "one", one, true)

	if exists(filepath.Join(root, "one")) {
		t.Error("the branch was merged into another one")
	}
}

func TestMergeLeavesAForeignMerge(t *testing.T) {
	setup := func(t *testing.T) (string, *mergeRun) {
		t.Helper()

		root := mergeRepo(t, map[string]string{"a": "a\n"})
		one := addTask(t, root, "one", map[string]string{"one": "1\n"})
		addTask(t, root, "foreign", map[string]string{"f": "f\n"})
		r := preparedRun(t, root, mergeInput(mergeEntry(1, "one", one)))
		gittest.Run(t, root, "merge", "-q", "--no-ff", "--no-commit", "foreign")

		return root, r
	}
	check := func(t *testing.T, root string, r *mergeRun) {
		t.Helper()
		checkMerge(t, r.result, "failed: 1=failed")

		if !exists(filepath.Join(root, ".git", "MERGE_HEAD")) || readFile(t, root, "f") != "f\n" {
			t.Error("the foreign merge is gone")
		}
	}

	t.Run("open before the merge", func(t *testing.T) {
		root, r := setup(t)
		if err := r.entry(context.Background(), r.in.Entries[0], &r.result.Results[0]); err != nil {
			t.Fatal(err)
		}

		check(t, root, r)
		checkDetail(t, r.result, "is open")
	})

	t.Run("started during the merge", func(t *testing.T) {
		root, r := setup(t)
		tip := gittest.Run(t, root, "rev-parse", "one")

		if _, err := r.takeBack(context.Background(), r.in.Entries[0], &r.result.Results[0], errors.New("refused"), tip); err != nil {
			t.Fatal(err)
		}

		check(t, root, r)
		checkDetail(t, r.result, "did not start")
	})
}

// A formatter in a hook that then refuses must not leave the merge open.
func TestMergeTakesBackAMergeWithChangedFiles(t *testing.T) {
	root := mergeRepo(t, map[string]string{"a": "a\n", "b": "b\n"})
	one := addTask(t, root, "one", map[string]string{"a": "one\n", "n": "n\n"})
	addHook(t, root, "pre-merge-commit", "echo x >> a; echo x >> n; echo x >> b; exit 1")

	res := mustMerge(context.Background(), t, root, mergeInput(mergeEntry(1, "one", one)))
	checkMerge(t, res, "failed: 1=failed")
	checkDetail(t, res, `1 entries are left, the first is "b"`)

	if exists(filepath.Join(root, ".git", "MERGE_HEAD")) {
		t.Error("the merge is still open")
	}

	if got := gittest.Run(t, root, "status", "--porcelain"); got != "M b" {
		t.Errorf("status = %q, want only the file outside the merge", got)
	}
}

func TestMergeHooksKeepTheLocaleOfTheSession(t *testing.T) {
	root := mergeRepo(t, map[string]string{"a": "a\n"})
	addTask(t, root, "one", map[string]string{"one": "1\n"})
	t.Setenv("LC_ALL", "C.UTF-8")
	addHook(t, root, "pre-merge-commit", `[ "$LC_ALL" = C.UTF-8 ]`)

	res := mustMerge(context.Background(), t, root, mergeInput(mergeEntry(1, "one", "")))
	checkMerge(t, res, "merged: 1=merged")
}
