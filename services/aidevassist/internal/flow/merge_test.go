package flow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gittest"
)

// addTask creates a linked worktree with a new branch and one commit that writes files. It returns
// the resolved path of the worktree.
func addTask(t *testing.T, root, branch string, files map[string]string) string {
	t.Helper()

	path := filepath.Join(resolvePath(t.TempDir()), "wt")
	gittest.Run(t, root, "worktree", "add", "-q", "-b", branch, path)

	for name, content := range files {
		writeFile(t, path, name, content)
	}

	gittest.CommitAll(t, path, branch)

	return path
}

func mergeEntry(id int, branch, worktree string) MergeEntry {
	return MergeEntry{ID: new(id), Branch: branch, Worktree: worktree}
}

func mergeInput(entries ...MergeEntry) MergeInput {
	return MergeInput{Target: "main", Entries: entries}
}

// mustMerge runs merge and checks what holds for every result.
func mustMerge(ctx context.Context, t *testing.T, dir string, in MergeInput) *MergeResult {
	t.Helper()

	if err := in.Check(); err != nil {
		t.Fatal(err)
	}

	res, err := Merge(ctx, dir, in)
	if err != nil {
		t.Fatal(err)
	}

	out, err := EncodeJSON(res)
	if err != nil {
		t.Fatal(err)
	}

	if strings.Contains(string(out), "null") {
		t.Errorf("output = %s, want no null", out)
	}

	return res
}

func checkMerge(t *testing.T, res *MergeResult, want string) {
	t.Helper()

	var got strings.Builder

	got.WriteString(res.Status + ":")

	for _, e := range res.Results {
		fmt.Fprintf(&got, " %d=%s", e.ID, e.Status)
	}

	if got.String() != want {
		t.Fatalf("result = %q, want %q, detail = %q", got.String(), want, res.Detail)
	}
}

// checkTask checks whether the branch and the worktree of a task are both there or both gone.
func checkTask(t *testing.T, root, branch, worktree string, there bool) {
	t.Helper()

	branches, err := localBranches(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}

	if _, ok := branches[branch]; ok != there {
		t.Errorf("branch %s exists = %v, want %v", branch, ok, there)
	}

	if got := exists(worktree); got != there {
		t.Errorf("worktree of %s exists = %v, want %v", branch, got, there)
	}
}

func checkCleanup(t *testing.T, e MergedEntry, want string) {
	t.Helper()

	if e.Cleanup == nil || (want == "") != (*e.Cleanup == "") || !strings.Contains(*e.Cleanup, want) {
		got := "absent"
		if e.Cleanup != nil {
			got = *e.Cleanup
		}

		t.Errorf("cleanup of task %d = %q, want %q", e.ID, got, want)
	}
}

func addHook(t *testing.T, root, name, script string) {
	t.Helper()
	writeScript(t, filepath.Join(root, ".git", "hooks"), name, "#!/bin/sh\n"+script+"\n")
}

// endAt returns a context that ends once marker is written.
func endAt(t *testing.T, marker string) context.Context {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	go func() {
		waitForFile(marker)
		cancel()
	}()

	return ctx
}

func TestMergeInputCheck(t *testing.T) {
	many := func(n int) MergeInput {
		in := mergeInput()
		for i := range n {
			in.Entries = append(in.Entries, mergeEntry(i, fmt.Sprintf("b%d", i), ""))
		}

		return in
	}

	for _, c := range []struct {
		name string
		in   MergeInput
		want string // empty: valid
	}{
		{"one entry, id 0", many(1), ""},
		{"32 entries", many(32), ""},
		{"absolute worktree", mergeInput(mergeEntry(1, "x", "/abs/x")), ""},
		{"branch named twice is for the checks", mergeInput(mergeEntry(1, "x", ""), mergeEntry(2, "x", "")), ""},

		{"no target", MergeInput{Entries: many(1).Entries}, "target is required"},
		{"target with a dash", MergeInput{Target: "-x", Entries: many(1).Entries}, "target must not start"},
		{"no entries", many(0), "1 to 32"},
		{"33 entries", many(33), "1 to 32"},
		{"no id", mergeInput(mergeEntry(1, "x", ""), MergeEntry{Branch: "y"}), "entries[1].id is required"},
		{"duplicate id", mergeInput(mergeEntry(1, "x", ""), mergeEntry(1, "y", "")), "entries[1].id"},
		{"no branch", mergeInput(mergeEntry(1, "x", ""), mergeEntry(2, "", "")), "entries[1].branch is required"},
		{"branch with a dash", mergeInput(mergeEntry(1, "--abort", "")), "entries[0].branch must not start"},
		{"relative worktree", mergeInput(mergeEntry(1, "x", "wt")), "entries[0].worktree must be an absolute path"},
	} {
		err := c.in.Check()
		if (err == nil) != (c.want == "") || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: err = %v, want %q", c.name, err, c.want)
		}
	}
}

func TestMergeInOrder(t *testing.T) {
	root := mergeRepo(t, map[string]string{"a": "a\n", "sub/f": "f\n"})
	one := addTask(t, root, "x/one", map[string]string{"one": "1\n"})
	two := addTask(t, root, "x/two", map[string]string{"two": "2\n"})

	res := mustMerge(context.Background(), t, filepath.Join(root, "sub"), mergeInput(mergeEntry(7, "x/two", two), mergeEntry(3, "x/one", one)))
	checkMerge(t, res, "merged: 7=merged 3=merged")

	if res.Root != root || res.Detail != "" || res.Head != gittest.Run(t, root, "rev-parse", "main") || res.Head != res.Results[1].Commit {
		t.Errorf("result = %+v, want root %s and the last merge as head", res, root)
	}

	subjects := strings.Split(gittest.Run(t, root, "log", "--first-parent", "--format=%s"), "\n")
	if len(subjects) != 3 || !strings.HasPrefix(subjects[0], "Merge branch 'x/one'") || !strings.HasPrefix(subjects[1], "Merge branch 'x/two'") {
		t.Errorf("subjects = %q, want the merges in the given order", subjects)
	}

	for _, e := range res.Results {
		if got := strings.Fields(gittest.Run(t, root, "rev-list", "--parents", "-n", "1", e.Commit)); len(got) != 3 {
			t.Errorf("task %d: commit and parents = %q, want two parents", e.ID, got)
		}

		checkCleanup(t, e, "")
	}

	checkTask(t, root, "x/one", one, false)
	checkTask(t, root, "x/two", two, false)
	checkClean(t, root)
}

// The target may be checked out in a linked worktree.
func TestMergeIntoALinkedWorktree(t *testing.T) {
	root := mergeRepo(t, map[string]string{"a": "a\n"})
	work := addTask(t, root, "work", map[string]string{"w": "w\n"})
	one := addTask(t, root, "one", map[string]string{"one": "1\n"})

	in := mergeInput(mergeEntry(1, "one", one))
	in.Target = "work"

	res := mustMerge(context.Background(), t, work, in)
	checkMerge(t, res, "merged: 1=merged")
	checkCleanup(t, res.Results[0], "")
	checkTask(t, root, "one", one, false)

	if res.Root != work || readFile(t, work, "one") != "1\n" || exists(filepath.Join(root, "one")) {
		t.Errorf("root = %q, want the merge in %s only", res.Root, work)
	}
}

func TestMergeConflict(t *testing.T) {
	for name, recorded := range map[string]bool{"plain": false, "with a recorded resolution": true} {
		t.Run(name, func(t *testing.T) {
			root := mergeRepo(t, map[string]string{"a": "a\n"})
			one := addTask(t, root, "one", map[string]string{"one": "1\n"})
			two := addTask(t, root, "two", map[string]string{"a": "two\n", "n": "n\n"})
			three := addTask(t, root, "three", map[string]string{"three": "3\n"})
			shell(t, root, "echo main > a; "+gitCommit+"-a -m main")

			if recorded {
				gittest.Run(t, root, "config", "rerere.enabled", "true")
				gittest.Run(t, root, "config", "rerere.autoUpdate", "true")
				shell(t, root, "git "+gittest.Identity+" merge -q --no-ff --no-edit two || true; echo both > a; git add a; "+
					gitCommit+"-m resolved; git reset -q --hard HEAD~1")
			}

			res := mustMerge(context.Background(), t, root,
				mergeInput(mergeEntry(1, "one", one), mergeEntry(2, "two", two), mergeEntry(3, "three", three)))
			checkMerge(t, res, "conflict: 1=merged 2=conflict 3=pending")
			checkList(t, "paths", res.Results[1].Paths, []string{"a"})

			if res.Detail != "" || res.Head != res.Results[0].Commit || res.Head != gittest.Run(t, root, "rev-parse", "HEAD") {
				t.Errorf("result = %+v, want the first merge as head and no detail", res)
			}

			if res.Results[1].Cleanup != nil || res.Results[2].Cleanup != nil {
				t.Error("only a merged entry has the field cleanup")
			}

			if exists(filepath.Join(root, ".git", "MERGE_HEAD")) {
				t.Error("the merge is still open")
			}

			checkClean(t, root)
			checkTask(t, root, "one", one, false)
			checkTask(t, root, "two", two, true)
			checkTask(t, root, "three", three, true)
		})
	}
}

func TestMergeOfAMergedBranch(t *testing.T) {
	root := mergeRepo(t, map[string]string{"a": "a\n"})
	one := addTask(t, root, "one", map[string]string{"one": "1\n"})
	gittest.Run(t, root, "merge", "-q", "--no-ff", "--no-edit", "one")
	head := gittest.Run(t, root, "rev-parse", "HEAD")

	res := mustMerge(context.Background(), t, root, mergeInput(mergeEntry(1, "one", one)))
	checkMerge(t, res, "merged: 1=merged")
	checkCleanup(t, res.Results[0], "")
	checkTask(t, root, "one", one, false)

	if res.Results[0].Commit != "" || res.Head != head {
		t.Errorf("result = %+v, want no commit and the head %s", res, head)
	}
}

func TestMergeBlocked(t *testing.T) {
	hex := strings.Repeat("a", 40)

	for _, c := range []struct {
		name, detail string
		prepare      func(t *testing.T, root string, in *MergeInput)
	}{
		{"another branch", `the branch "main" is checked out, not "other"`, func(_ *testing.T, _ string, in *MergeInput) { in.Target = "other" }},
		{"detached HEAD", "no branch is checked out", func(t *testing.T, root string, _ *MergeInput) {
			t.Helper()
			gittest.Run(t, root, "switch", "-q", "--detach")
		}},
		{"no commit", "the repository has no commit", func(t *testing.T, root string, _ *MergeInput) {
			t.Helper()
			gittest.Run(t, root, "update-ref", "-d", "HEAD")
		}},
		{"modified file", `1 entries, the first is "a"`, func(t *testing.T, root string, _ *MergeInput) { t.Helper(); writeFile(t, root, "a", "x\n") }},
		{"untracked file", `1 entries, the first is "n"`, func(t *testing.T, root string, _ *MergeInput) { t.Helper(); writeFile(t, root, "n", "x\n") }},
		{"open merge with an empty status", "is open", func(t *testing.T, root string, _ *MergeInput) {
			t.Helper()

			shell(t, root, "git "+gittest.Identity+" merge -q -s ours --no-ff --no-commit two")
			checkClean(t, root)
		}},
		{"unknown branch", `the branch "nope" does not exist here`, func(_ *testing.T, _ string, in *MergeInput) { in.Entries[1].Branch = "nope" }},
		{"revision syntax", `the branch "two~0" does not exist here`, func(_ *testing.T, _ string, in *MergeInput) { in.Entries[1].Branch = "two~0" }},
		{"the target itself", "is the target", func(_ *testing.T, _ string, in *MergeInput) { in.Entries[1].Branch = "main" }},
		{"named twice", "is named twice", func(_ *testing.T, _ string, in *MergeInput) { in.Entries[1].Branch = "one" }},
		{"a tag of the same name", `the name of the branch "two" is ambiguous`, func(t *testing.T, root string, _ *MergeInput) { t.Helper(); gittest.Run(t, root, "tag", "two") }},
		{"the name of a commit", "is ambiguous", func(t *testing.T, root string, in *MergeInput) {
			t.Helper()

			gittest.Run(t, root, "update-ref", "refs/heads/"+hex, "HEAD")
			in.Entries[1] = mergeEntry(2, hex, "")
		}},
		{"worktree of another branch", `has the branch "one" checked out, not "two"`, func(_ *testing.T, _ string, in *MergeInput) {
			in.Entries[1].Worktree = in.Entries[0].Worktree
		}},
		{"a mere directory", "git lists no worktree", func(t *testing.T, _ string, in *MergeInput) { t.Helper(); in.Entries[1].Worktree = t.TempDir() }},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := mergeRepo(t, map[string]string{"a": "a\n"})
			one := addTask(t, root, "one", map[string]string{"one": "1\n"})
			two := addTask(t, root, "two", map[string]string{"two": "2\n"})
			in := mergeInput(mergeEntry(1, "one", one), mergeEntry(2, "two", two))
			c.prepare(t, root, &in)

			state := func() string {
				return fmt.Sprintln(gittest.Run(t, root, "for-each-ref"), readFile(t, root, ".git/HEAD"),
					gittest.Run(t, root, "status", "--porcelain"), exists(filepath.Join(root, ".git", "MERGE_HEAD")))
			}
			before := state()

			res := mustMerge(context.Background(), t, root, in)
			checkMerge(t, res, "blocked: 1=pending 2=pending")

			if !strings.Contains(res.Detail, c.detail) {
				t.Errorf("detail = %q, want it to contain %q", res.Detail, c.detail)
			}

			if after := state(); after != before {
				t.Errorf("state = %q, want it unchanged: %q", after, before)
			}

			if !exists(one) || !exists(two) {
				t.Error("a worktree is gone")
			}
		})
	}
}

func TestMergeKeepsADirtyWorktree(t *testing.T) {
	for file, content := range map[string]string{"one": "changed\n", "new": "precious\n"} {
		t.Run(file, func(t *testing.T) {
			root := mergeRepo(t, map[string]string{"a": "a\n"})
			one := addTask(t, root, "one", map[string]string{"one": "1\n"})
			two := addTask(t, root, "two", map[string]string{"two": "2\n"})

			// git itself would not see the untracked file and delete it.
			gittest.Run(t, root, "config", "status.showUntrackedFiles", "no")
			writeFile(t, one, file, content)

			res := mustMerge(context.Background(), t, root, mergeInput(mergeEntry(1, "one", one), mergeEntry(2, "two", two)))
			checkMerge(t, res, "merged: 1=merged 2=merged")
			checkCleanup(t, res.Results[0], fmt.Sprintf("the worktree stays: 1 uncommitted entries, the first is %q", file))
			checkCleanup(t, res.Results[1], "")
			checkTask(t, root, "one", one, true)
			checkTask(t, root, "two", two, false)

			if got := readFile(t, one, file); got != content {
				t.Errorf("%s = %q, want it untouched", file, got)
			}
		})
	}
}

// git branch -d compares a branch that has an upstream with the upstream, not with the target that
// contains it: a task branch that was created from a remote branch would stay for ever.
func TestMergeDeletesABranchWithAnUpstream(t *testing.T) {
	root := mergeRepo(t, map[string]string{"a": "a\n"})
	gittest.Run(t, root, "config", "remote.origin.url", filepath.Join(t.TempDir(), "missing"))
	gittest.Run(t, root, "config", "remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*")
	gittest.Run(t, root, "update-ref", "refs/remotes/origin/main", "HEAD")

	path := filepath.Join(resolvePath(t.TempDir()), "wt")
	gittest.Run(t, root, "worktree", "add", "-q", "-b", "x/one", path, "origin/main")
	writeFile(t, path, "one", "1\n")
	gittest.CommitAll(t, path, "one")

	if got := gittest.Run(t, root, "config", "branch.x/one.merge"); got != "refs/heads/main" {
		t.Fatalf("upstream of the task branch = %q, want one", got)
	}

	res := mustMerge(context.Background(), t, root, mergeInput(mergeEntry(1, "x/one", path)))
	checkMerge(t, res, "merged: 1=merged")
	checkCleanup(t, res.Results[0], "")
	checkTask(t, root, "x/one", path, false)

	if got := gittest.Run(t, root, "config", "--local", "--list"); strings.Contains(got, "branch.x/one.") {
		t.Errorf("configuration = %q, want none of the deleted branch", got)
	}

	if got := gittest.Run(t, root, "rev-parse", "refs/remotes/origin/main"); got == res.Head {
		t.Error("the upstream must stay where it was")
	}
}

// The section of a branch whose name starts with the name of the deleted one and a dot is not its own.
func TestMergeKeepsTheConfigurationOfOtherBranches(t *testing.T) {
	root := mergeRepo(t, map[string]string{"a": "a\n"})
	one := addTask(t, root, "one", map[string]string{"one": "1\n"})
	gittest.Run(t, root, "branch", "one.more")
	gittest.Run(t, root, "config", "branch.one.more.remote", "origin")

	res := mustMerge(context.Background(), t, root, mergeInput(mergeEntry(1, "one", one)))
	checkMerge(t, res, "merged: 1=merged")
	checkCleanup(t, res.Results[0], "")
	checkTask(t, root, "one", one, false)

	if got := gittest.Run(t, root, "config", "branch.one.more.remote"); got != "origin" {
		t.Errorf("configuration of the other branch = %q, want it kept", got)
	}
}

func TestMergeReportsABranchThatStays(t *testing.T) {
	t.Run("commits the target does not have", func(t *testing.T) {
		root := mergeRepo(t, map[string]string{"a": "a\n"})
		one := addTask(t, root, "one", map[string]string{"one": "1\n"})

		// The branch goes on after its merge; the worktree is clean, so it is removed.
		addHook(t, root, "post-merge", "env -u GIT_DIR -u GIT_INDEX_FILE -u GIT_WORK_TREE -u GIT_PREFIX git -C '"+one+"' commit -q --allow-empty -m late")

		res := mustMerge(context.Background(), t, root, mergeInput(mergeEntry(1, "one", one)))
		checkMerge(t, res, "merged: 1=merged")
		checkCleanup(t, res.Results[0], "the branch stays: it has commits that the target does not contain")

		if exists(one) || gittest.Run(t, root, "log", "-1", "--format=%s", "refs/heads/one") != "late" {
			t.Error("want the worktree gone and the branch kept with its last commit")
		}
	})

	t.Run("checked out in another worktree", func(t *testing.T) {
		root := mergeRepo(t, map[string]string{"a": "a\n"})
		one := addTask(t, root, "one", map[string]string{"one": "1\n"})

		second := filepath.Join(resolvePath(t.TempDir()), "second")
		gittest.Run(t, root, "worktree", "add", "-q", "--force", second, "one")

		res := mustMerge(context.Background(), t, root, mergeInput(mergeEntry(1, "one", one)))
		checkMerge(t, res, "merged: 1=merged")
		checkCleanup(t, res.Results[0], fmt.Sprintf("the branch stays: the worktree %q has it checked out", second))

		if exists(one) || gittest.Run(t, second, "rev-parse", "HEAD") != gittest.Run(t, root, "rev-parse", "one") {
			t.Error("want the named worktree gone and the branch kept for the other one")
		}
	})
}

func TestMergeWithoutAWorktree(t *testing.T) {
	root := mergeRepo(t, map[string]string{"a": "a\n"})
	one := addTask(t, root, "one", map[string]string{"one": "1\n"})

	res := mustMerge(context.Background(), t, root, mergeInput(mergeEntry(1, "one", "")))
	checkMerge(t, res, "merged: 1=merged")
	checkCleanup(t, res.Results[0], "")
	checkTask(t, root, "one", one, true)
}

func TestMergeFollowsALinkToTheWorktree(t *testing.T) {
	root := mergeRepo(t, map[string]string{"a": "a\n"})
	one := addTask(t, root, "one", map[string]string{"one": "1\n"})

	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(one, link); err != nil {
		t.Fatal(err)
	}

	res := mustMerge(context.Background(), t, root, mergeInput(mergeEntry(1, "one", link)))
	checkMerge(t, res, "merged: 1=merged")
	checkCleanup(t, res.Results[0], "")
	checkTask(t, root, "one", one, false)
}

func TestMergeFailed(t *testing.T) {
	for _, c := range []struct {
		name    string
		prepare func(t *testing.T, root string)
		details []string
		left    string // status afterwards
	}{
		{"a hook refuses", func(t *testing.T, root string) {
			t.Helper()

			addHook(t, root, "pre-merge-commit", "echo refused by the hook >&2; exit 1")
		}, []string{"refused by the hook"}, ""},
		{"a hook refuses and changes a file", func(t *testing.T, root string) {
			t.Helper()

			addHook(t, root, "pre-merge-commit", "echo x >> a; echo refused by the hook >&2; exit 1")
		}, []string{"refused by the hook", `1 entries are left, the first is "a"`}, "M a"},
		{"no identity", func(t *testing.T, root string) {
			t.Helper()

			gittest.Run(t, root, "config", "--unset", "user.name")
			gittest.Run(t, root, "config", "--unset", "user.email")
			gittest.Run(t, root, "config", "user.useConfigOnly", "true")
		}, []string{"git merge: "}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := mergeRepo(t, map[string]string{"a": "a\n"})
			one := addTask(t, root, "one", map[string]string{"one": "1\n"})
			two := addTask(t, root, "two", map[string]string{"two": "2\n"})
			head := gittest.Run(t, root, "rev-parse", "HEAD")
			c.prepare(t, root)

			res := mustMerge(context.Background(), t, root, mergeInput(mergeEntry(1, "one", one), mergeEntry(2, "two", two)))
			checkMerge(t, res, "failed: 1=failed 2=pending")

			for _, want := range append(c.details, "task 1: ") {
				if !strings.Contains(res.Detail, want) {
					t.Errorf("detail = %q, want it to contain %q", res.Detail, want)
				}
			}

			if got := gittest.Run(t, root, "status", "--porcelain"); got != c.left {
				t.Errorf("status = %q, want %q", got, c.left)
			}

			if res.Head != head || exists(filepath.Join(root, ".git", "MERGE_HEAD")) {
				t.Errorf("head = %s, want %s and no open merge", res.Head, head)
			}

			checkTask(t, root, "one", one, true)
			checkTask(t, root, "two", two, true)
		})
	}
}

func TestMergeCommitsDespiteTheBranchOptions(t *testing.T) {
	root := mergeRepo(t, map[string]string{"a": "a\n"})
	addTask(t, root, "one", map[string]string{"one": "1\n"})
	gittest.Run(t, root, "config", "branch.main.mergeOptions", "--squash")

	res := mustMerge(context.Background(), t, root, mergeInput(mergeEntry(1, "one", "")))
	checkMerge(t, res, "merged: 1=merged")

	if got := strings.Fields(gittest.Run(t, root, "rev-list", "--parents", "-n", "1", "HEAD")); len(got) != 3 || got[0] != res.Results[0].Commit {
		t.Errorf("commit and parents = %q, want a merge commit", got)
	}
}

// The options of the target branch must not resolve or drop what a task changes, also for a branch
// name with "=" or quoting characters and next to the configuration the session passes in the
// environment. git reads GIT_CONFIG_PARAMETERS last.
func TestMergeClearsTheOptionsOfTheTarget(t *testing.T) {
	for _, target := range []string{"main", "a=b", "a'b!c"} {
		for _, option := range []string{"-X theirs", "-s ours"} {
			for _, parameters := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s %s, parameters %v", target, option, parameters), func(t *testing.T) {
					root := mergeRepo(t, map[string]string{"a": "a\n"})
					gittest.Run(t, root, "branch", "-M", target)
					one := addTask(t, root, "one", map[string]string{"a": "one\n"})
					writeFile(t, root, "a", "target\n")
					gittest.Run(t, root, "commit", "-q", "-a", "-m", "target")

					key := "branch." + target + ".mergeOptions"
					gittest.Run(t, root, "config", key, option)
					t.Setenv("GIT_CONFIG_COUNT", "1")
					t.Setenv("GIT_CONFIG_KEY_0", key)
					t.Setenv("GIT_CONFIG_VALUE_0", option)

					if parameters { // as below "git -c key=value"
						quote := strings.NewReplacer("'", `'\''`, "!", `'\!'`)
						t.Setenv("GIT_CONFIG_PARAMETERS", "'"+quote.Replace(key)+"'='"+option+"'")
					}

					in := mergeInput(mergeEntry(1, "one", one))
					in.Target = target

					checkMerge(t, mustMerge(context.Background(), t, root, in), "conflict: 1=conflict")
				})
			}
		}
	}
}

// A Ctrl-C reaches the process group of the terminal. The git on PATH here ends like that when it
// reads HEAD after a merge inside the group of its caller.
func TestMergeReadsHeadOutsideTheTerminalGroup(t *testing.T) {
	root := mergeRepo(t, map[string]string{"a": "a\n"})
	one := addTask(t, root, "one", map[string]string{"one": "1\n"})

	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}

	bin := t.TempDir()
	writeScript(t, bin, "git", `#!/bin/sh
case "$*" in
*"rev-parse --verify"*HEAD)
	read -r _ _ _ _ group _ < /proc/$$/stat
	if [ "$group" != "$$" ] && [ -n "$('`+gitBin+`' -C '`+root+`' rev-list --merges HEAD)" ]; then
		kill -INT $$
	fi ;;
esac
exec '`+gitBin+`' "$@"
`)
	prependPath(t, bin)

	res := mustMerge(context.Background(), t, root, mergeInput(mergeEntry(1, "one", one)))
	checkMerge(t, res, "merged: 1=merged")

	if res.Results[0].Commit == "" || res.Head != res.Results[0].Commit {
		t.Errorf("head %q, commit %q, want the merge commit", res.Head, res.Results[0].Commit)
	}
}

func TestMergeInterrupted(t *testing.T) {
	for _, hook := range []string{"pre-merge-commit", "commit-msg"} {
		for _, second := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, second entry %v", hook, second), func(t *testing.T) {
				root := mergeRepo(t, map[string]string{"a": "a\n"})
				one := addTask(t, root, "one", map[string]string{"one": "1\n"})
				two := addTask(t, root, "two", map[string]string{"a": "two\n", "n": "n\n"})
				start := gittest.Run(t, root, "rev-parse", "HEAD")
				marker := filepath.Join(t.TempDir(), "marker")
				script := "echo > '" + marker + "'; sleep 60"
				in := mergeInput(mergeEntry(2, "two", two))

				if second {
					in = mergeInput(mergeEntry(1, "one", one), mergeEntry(2, "two", two))
					script = `[ "$(git rev-list --count --merges HEAD)" -gt 0 ] || exit 0; ` + script
				}

				addHook(t, root, hook, script)

				res, err := Merge(endAt(t, marker), root, in)
				if res != nil || !errors.Is(err, errInterrupted) {
					t.Fatalf("result = %+v, err = %v, want an interruption", res, err)
				}

				checkClean(t, root)
				checkTask(t, root, "two", two, true)
				checkTask(t, root, "one", one, !second)

				if exists(filepath.Join(root, ".git", "MERGE_HEAD")) {
					t.Error("the merge is still open")
				}

				// Without MERGE_HEAD the new file is moved, not deleted.
				stray := filepath.Join(root, ".git", "aidevassist", "out", "merge-stray-"+outName("main"))
				moved := hook == "pre-merge-commit"

				if got := exists(filepath.Join(stray, "n")); got != moved {
					t.Errorf("stray file exists = %v, want %v", got, moved)
				}

				// Files that left the checkout are named, also when nothing else is to be said.
				moves := ""
				if moved {
					moves = "; new files were moved to " + stray
				}

				base := "HEAD"

				if second {
					base = "HEAD~1"

					if err.Error() != "interrupted; already merged: task 1"+moves {
						t.Errorf("err = %v, want it to name task 1 only and the moved files: %q", err, moves)
					}
				} else if err.Error() != "interrupted"+moves {
					t.Errorf("err = %v, want only the interruption and the moved files: %q", err, moves)
				}

				if got := gittest.Run(t, root, "rev-parse", base); got != start {
					t.Errorf("%s = %s, want the start %s", base, got, start)
				}
			})
		}
	}
}

func TestMergeEndedBeforeTheStart(t *testing.T) {
	root := mergeRepo(t, map[string]string{"a": "a\n"})
	addTask(t, root, "one", map[string]string{"one": "1\n"})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if res, err := Merge(ctx, root, mergeInput(mergeEntry(1, "one", ""))); res != nil || !errors.Is(err, errInterrupted) {
		t.Errorf("result = %+v, err = %v, want an interruption", res, err)
	}
}

// The merge commit exists when the hook runs, so the branch is merged whatever the exit code says.
func TestMergeInterruptedAfterTheCommit(t *testing.T) {
	root := mergeRepo(t, map[string]string{"a": "a\n"})
	one := addTask(t, root, "one", map[string]string{"one": "1\n"})
	marker := filepath.Join(t.TempDir(), "marker")
	addHook(t, root, "post-merge", "echo > '"+marker+"'; sleep 60")

	res := mustMerge(endAt(t, marker), t, root, mergeInput(mergeEntry(1, "one", one)))
	checkMerge(t, res, "merged: 1=merged")
	checkCleanup(t, res.Results[0], "")
	checkTask(t, root, "one", one, false)
	checkClean(t, root)

	if res.Detail != "" || res.Results[0].Commit == "" || res.Head != res.Results[0].Commit {
		t.Errorf("result = %+v, want the merge commit as head and no detail", res)
	}
}

func TestMergeThatCannotBeTakenBack(t *testing.T) {
	root := mergeRepo(t, map[string]string{"a": "a\n"})
	two := addTask(t, root, "two", map[string]string{"a": "two\n", "n": "n\n"})
	gittest.Run(t, root, "branch", "other")

	marker := filepath.Join(t.TempDir(), "marker")
	addHook(t, root, "pre-merge-commit", "git symbolic-ref HEAD refs/heads/other; echo > '"+marker+"'; sleep 60")

	res, err := Merge(endAt(t, marker), root, mergeInput(mergeEntry(1, "two", two)))
	if res != nil || !errors.Is(err, errInterrupted) {
		t.Fatalf("result = %+v, err = %v, want an interruption", res, err)
	}

	for _, want := range []string{"has moved", `2 entries are left, the first is "a"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want it to contain %q", err, want)
		}
	}

	if readFile(t, root, "a") != "two\n" || !exists(filepath.Join(root, "n")) {
		t.Error("the tree must stay as it is")
	}

	checkTask(t, root, "two", two, true)
}

func TestMergeWhenHeadCannotBeRead(t *testing.T) {
	root := mergeRepo(t, map[string]string{"a": "a\n"})
	one := addTask(t, root, "one", map[string]string{"one": "1\n"})
	two := addTask(t, root, "two", map[string]string{"two": "2\n"})
	addHook(t, root, "post-merge", "git symbolic-ref HEAD refs/heads/missing")

	res := mustMerge(context.Background(), t, root, mergeInput(mergeEntry(1, "one", one), mergeEntry(2, "two", two)))
	checkMerge(t, res, "failed: 1=merged 2=pending")
	checkCleanup(t, res.Results[0], "HEAD could not be read")

	if res.Head != "" || res.Results[0].Commit != "" {
		t.Errorf("result = %+v, want neither head nor commit", res)
	}

	if strings.Count(res.Detail, "HEAD could not be read") != 1 || !strings.Contains(res.Detail, "task 1") {
		t.Errorf("detail = %q, want the reason once and with the task", res.Detail)
	}

	checkTask(t, root, "one", one, true)
	checkTask(t, root, "two", two, true)
}

func TestMergeNoCheckout(t *testing.T) {
	gittest.Isolate(t)

	// git stops at this file instead of finding a repository above the temp directory.
	dir := t.TempDir()
	writeFile(t, dir, ".git", "gitdir: /missing\n")

	in := mergeInput(mergeEntry(1, "one", ""))
	if res, err := Merge(context.Background(), dir, in); err == nil || res != nil {
		t.Errorf("no checkout: result = %+v, err = %v, want an error", res, err)
	}

	t.Setenv("PATH", t.TempDir())

	if res, err := Merge(context.Background(), dir, in); err == nil || res != nil {
		t.Errorf("no git: result = %+v, err = %v, want an error", res, err)
	}
}
