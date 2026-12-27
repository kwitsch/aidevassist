package projcfg

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gittest"
)

func TestExecGitTrackedReturnsExactNames(t *testing.T) {
	dir := repo(t, "")

	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}

	writeFile(t, filepath.Join(dir, "committed.go"), "package a\n")
	writeFile(t, filepath.Join(dir, "sub", "x.go"), "package sub\n")
	gittest.CommitAll(t, dir, "init")

	writeFile(t, filepath.Join(dir, "staged.go"), "package a\n")
	writeFile(t, filepath.Join(dir, "with space ü.txt"), "x\n")
	gittest.Run(t, dir, "add", "staged.go", "with space ü.txt")
	writeFile(t, filepath.Join(dir, "untracked.go"), "package a\n")

	got, err := ExecGit{Bin: "git"}.Tracked(context.Background(), dir,
		[]string{"committed.go", "staged.go", "with space ü.txt", "untracked.go", "sub", "*.go"})
	if err != nil {
		t.Fatal(err)
	}

	// "sub" lists the file below it, never itself; "*.go" is a literal name that matches nothing.
	want := map[string]bool{"committed.go": true, "staged.go": true, "with space ü.txt": true, "sub/x.go": true}
	if !maps.Equal(got, want) {
		t.Errorf("Tracked = %v, want %v", got, want)
	}
}

func TestExecGitTrackedWithoutPathsRunsNoGit(t *testing.T) {
	got, err := ExecGit{Bin: "/nonexistent/git"}.Tracked(context.Background(), t.TempDir(), nil)
	if err != nil || len(got) != 0 {
		t.Fatalf("Tracked(nil) = %v, %v; want an empty set without running git", got, err)
	}
}

func TestExecGitTrackedFailsForAMissingBinary(t *testing.T) {
	if _, err := (ExecGit{Bin: "/nonexistent/git"}).Tracked(context.Background(), t.TempDir(), []string{"a"}); err == nil {
		t.Error("want an error for a missing git binary")
	}
}

func TestExecGitRemotes(t *testing.T) {
	dir := repo(t, "")
	g := ExecGit{Bin: "git"}

	names, err := g.Remotes(context.Background(), dir)
	if err != nil || len(names) != 0 {
		t.Fatalf("Remotes without a remote = %q, %v", names, err)
	}

	gittest.Run(t, dir, "remote", "add", "origin", "https://example.com/x.git")

	names, err = g.Remotes(context.Background(), dir)
	if err != nil || !slices.Equal(names, []string{"origin"}) {
		t.Fatalf("Remotes = %q, %v; want [origin]", names, err)
	}
}

func TestExecGitRepoReturnsTheToplevelAndTheCommonDir(t *testing.T) {
	dir := repo(t, "")
	writeAll(t, dir, "package b\n", []string{"a/b/x.go"})
	commitAll(t, dir, "")

	worktree := filepath.Join(t.TempDir(), "wt")
	gittest.Run(t, dir, "worktree", "add", "-q", worktree)

	worktree, err := filepath.EvalSymlinks(worktree)
	if err != nil {
		t.Fatal(err)
	}

	g := ExecGit{Bin: "git"}
	ctx := context.Background()

	for name, c := range map[string]struct{ dir, top string }{
		"root":         {dir, dir},
		"subdirectory": {filepath.Join(dir, "a", "b"), dir},
		"worktree":     {filepath.Join(worktree, "a"), worktree},
	} {
		top, common, err := g.Repo(ctx, c.dir)
		if err != nil || top != c.top || common != filepath.Join(dir, ".git") {
			t.Errorf("%s: Repo = %q, %q, %v; want %q and the .git of %q", name, top, common, err, c.top, dir)
		}

		// The single calls answer the same.
		wantTop, topErr := g.Toplevel(ctx, c.dir)
		wantCommon, commonErr := g.CommonDir(ctx, c.dir)

		if topErr != nil || commonErr != nil || top != wantTop || common != wantCommon {
			t.Errorf("%s: Toplevel = %q, %v; CommonDir = %q, %v", name, wantTop, topErr, wantCommon, commonErr)
		}
	}
}

func TestExecGitRepoOutsideARepository(t *testing.T) {
	dir := t.TempDir()

	_, _, err := ExecGit{Bin: "git"}.Repo(context.Background(), dir)
	if !errors.Is(err, ErrNotRepo) || !strings.Contains(err.Error(), dir) {
		t.Errorf("err = %v, want ErrNotRepo that names the directory", err)
	}

	if _, _, err := (ExecGit{Bin: "/nonexistent/git"}).Repo(context.Background(), dir); err == nil || errors.Is(err, ErrNotRepo) {
		t.Errorf("missing binary: %v, want an error other than ErrNotRepo", err)
	}
}

// Two paths come back as two lines. Any other number cannot be told apart, so it is refused.
func TestExecGitRepoFailsClosedOnAnUnexpectedNumberOfLines(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()

	fake := func(lines ...string) ExecGit {
		bin := filepath.Join(t.TempDir(), "git")

		var script strings.Builder

		script.WriteString("#!/bin/sh\n")

		for _, line := range lines {
			script.WriteString("echo '" + line + "'\n")
		}

		if err := os.WriteFile(bin, []byte(script.String()), 0o700); err != nil {
			t.Fatal(err)
		}

		return ExecGit{Bin: bin}
	}

	if top, common, err := fake(a, b).Repo(context.Background(), a); err != nil || filepath.Base(top) != filepath.Base(a) || filepath.Base(common) != filepath.Base(b) {
		t.Fatalf("two lines: %q, %q, %v; want both paths", top, common, err)
	}

	for name, g := range map[string]ExecGit{"no line": fake(), "one line": fake(a), "three lines": fake(a, b, a), "a blank line between": fake(a, "", b)} {
		top, common, err := g.Repo(context.Background(), a)
		if err == nil || errors.Is(err, ErrNotRepo) || top != "" || common != "" {
			t.Errorf("%s: Repo = %q, %q, %v; want an error other than ErrNotRepo and no path", name, top, common, err)
		}
	}

	// A line that names no existing path is refused too.
	if _, _, err := fake(a, filepath.Join(b, "missing")).Repo(context.Background(), a); err == nil {
		t.Error("an unresolvable common directory was accepted")
	}
}

// fakeGit writes a git stand-in that runs script.
func fakeGit(t *testing.T, script string) ExecGit {
	t.Helper()

	bin := filepath.Join(t.TempDir(), "git")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	return ExecGit{Bin: bin}
}

// A git that was stopped or killed has said nothing about the repository: the answer is neither
// "not a git repository" nor "a repository without commits".
func TestExecGitAStoppedGitIsNeitherNoRepositoryNorNoCommit(t *testing.T) {
	dir := t.TempDir()

	calls := map[string]func(context.Context, ExecGit) error{
		"Repo": func(ctx context.Context, g ExecGit) error {
			_, _, err := g.Repo(ctx, dir)

			return err
		},
		"Toplevel": func(ctx context.Context, g ExecGit) error {
			_, err := g.Toplevel(ctx, dir)

			return err
		},
		"CommonDir": func(ctx context.Context, g ExecGit) error {
			_, err := g.CommonDir(ctx, dir)

			return err
		},
		"Head": func(ctx context.Context, g ExecGit) error {
			_, err := g.Head(ctx, dir)

			return err
		},
	}

	for name, call := range calls {
		t.Run(name+" past the deadline", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()

			if err := call(ctx, fakeGit(t, "exec sleep 30")); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrNotRepo) {
				t.Errorf("err = %v, want the deadline of the context", err)
			}
		})

		t.Run(name+" canceled", func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer time.AfterFunc(100*time.Millisecond, cancel).Stop()
			defer cancel()

			if err := call(ctx, fakeGit(t, "exec sleep 30")); !errors.Is(err, context.Canceled) || errors.Is(err, ErrNotRepo) {
				t.Errorf("err = %v, want the cancellation of the context", err)
			}
		})

		t.Run(name+" killed", func(t *testing.T) {
			if err := call(context.Background(), fakeGit(t, "kill -KILL $$")); err == nil || errors.Is(err, ErrNotRepo) {
				t.Errorf("err = %v, want an error other than ErrNotRepo", err)
			}
		})
	}

	// An exit status is an answer of git.
	if _, _, err := fakeGit(t, "exit 128").Repo(context.Background(), dir); !errors.Is(err, ErrNotRepo) {
		t.Errorf("exit 128: %v, want ErrNotRepo", err)
	}

	if head, err := fakeGit(t, "exit 1").Head(context.Background(), dir); head != "" || err != nil {
		t.Errorf("exit 1: Head = %q, %v; want no commit and no error", head, err)
	}
}

// The limit of a single git call ends it like the deadline of a caller.
func TestExecGitRunNamesItsOwnTimeout(t *testing.T) {
	_, err := fakeGit(t, "exec sleep 30").runFor(context.Background(), 100*time.Millisecond, t.TempDir(), "rev-parse", "--show-toplevel")
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "rev-parse --show-toplevel") {
		t.Errorf("err = %v, want a deadline error that names the call", err)
	}
}

func TestSplitNUL(t *testing.T) {
	for out, want := range map[string][]string{
		"":                       {},
		"a.go\x00":               {"a.go"},
		"a.go\x00with space\x00": {"a.go", "with space"},
		"a.go\x00\x00b\nc":       {"a.go", "b\nc"},
	} {
		if got := splitNUL(out); got == nil || !slices.Equal(got, want) {
			t.Errorf("splitNUL(%q) = %#v, want %q", out, got, want)
		}
	}
}

func TestTrackedAndGitTimeouts(t *testing.T) {
	if gitTimeout != 5*time.Second || trackedTimeout != 30*time.Second {
		t.Errorf("gitTimeout = %v, trackedTimeout = %v", gitTimeout, trackedTimeout)
	}
}

// The daemon logs these errors, and file names of a caller stay out of the log.
func TestExecGitTrackedErrorNamesNoFile(t *testing.T) {
	for name, g := range map[string]ExecGit{"missing binary": {Bin: "/nonexistent/git"}, "not a repository": {Bin: "git"}} {
		_, err := g.Tracked(context.Background(), t.TempDir(), []string{"private-name.go"})
		if err == nil || strings.Contains(err.Error(), "private-name") || !strings.Contains(err.Error(), "ls-files") {
			t.Errorf("%s: error %v, want one that names ls-files and no file", name, err)
		}
	}
}

func TestExecGitWorktreeListsUntrackedButNotIgnoredFiles(t *testing.T) {
	dir := repo(t, "")
	writeAll(t, dir, "", []string{"a.go", "ignored.go", "new file.go"})
	writeAll(t, dir, "ignored.go\n", []string{".gitignore"})
	gittest.Run(t, dir, "add", "a.go")

	got, err := ExecGit{Bin: "git"}.Worktree(context.Background(), dir)
	slices.Sort(got)

	if err != nil || !slices.Equal(got, []string{".gitignore", "a.go", "new file.go"}) {
		t.Errorf("Worktree = %q, %v", got, err)
	}
}

// writeAll writes content to every name below dir.
func writeAll(t *testing.T, dir, content string, names []string) {
	t.Helper()

	for _, name := range names {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}

		writeFile(t, path, content)
	}
}

// diffed returns the sorted files of a diff whose files have one line each.
func diffed(t *testing.T, diff string) []string {
	t.Helper()

	files, _, err := ParseDiff(strings.NewReader(diff))
	if err != nil {
		t.Fatalf("diff: %v\n%s", err, diff)
	}

	out := []string{}
	for _, f := range files {
		out = append(out, f.Path)
	}

	slices.Sort(out)

	return out
}

func TestChangesLeavesOutExcludedFiles(t *testing.T) {
	dir := repo(t, "")
	names := []string{"keep.txt", "keys/a.pem", "secrets/deep/a.txt", "secrets/gone.txt"}

	writeAll(t, dir, "old\n", names)
	commitAll(t, dir, "")
	writeAll(t, dir, "new\n", names[:3])

	if err := os.Remove(filepath.Join(dir, names[3])); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct{ exclude, want []string }{
		{nil, names},
		{[]string{"**/*.pem", "secrets"}, names[:1]},
	} {
		status, diff, err := ExecGit{Bin: "git"}.Changes(context.Background(), dir, c.exclude)
		if err != nil {
			t.Fatal(err)
		}

		if got := diffed(t, diff); !slices.Equal(got, c.want) {
			t.Errorf("without %q the diff has %q, want %q", c.exclude, got, c.want)
		}

		// A path is no content: the status stays complete.
		for _, name := range names {
			if !strings.Contains(status, name) {
				t.Errorf("status lacks %s:\n%s", name, status)
			}
		}
	}
}

// The exclude patterns do not reach into a submodule, so its diff must never be inlined.
func TestChangesNeverInlinesASubmodule(t *testing.T) {
	dir := repo(t, "")
	sub := filepath.Join(dir, "sub")

	gittest.Run(t, dir, "init", "-q", sub)
	writeAll(t, sub, "old-secret\n", []string{".env"})
	commitAll(t, sub, "")
	commitAll(t, dir, "")
	gittest.Run(t, dir, "config", "diff.submodule", "diff")

	// Once as a change in the submodule's working tree, once as a new commit of it.
	for _, commit := range []bool{false, true} {
		writeAll(t, sub, "new-secret\n", []string{".env"})

		if commit {
			commitAll(t, sub, "")
		}

		_, diff, err := ExecGit{Bin: "git"}.Changes(context.Background(), dir, []string{"**/.env*"})
		if err != nil {
			t.Fatal(err)
		}

		if strings.Contains(diff, "secret") || !strings.Contains(diff, "+Subproject commit ") {
			t.Errorf("committed %v: want only the submodule's commits, got\n%s", commit, diff)
		}
	}
}

// The matcher, git and ripgrep interpret the patterns themselves; they must select the same files.
func TestThePatternEnginesAgree(t *testing.T) {
	files := []string{
		".env", "app/.env.local", "app/env.txt", "deploy/prod.tfvars", "deploy/sub/x.tfvars", "dir.key/inner.txt",
		"docs/a/b/c.md", "docs/a/d.md", "docs/c.md", "keys/a.PEM", "keys/a.pem", "keys/é.pem", "notes", "plain.txt",
		"secrets/a/b.txt", "secrets/c.txt", "x/secrets/c.txt",
	}

	dir := repo(t, "")
	writeAll(t, dir, "old\n", files)
	commitAll(t, dir, "")
	writeAll(t, dir, "new\n", files)

	rg, noRG := exec.LookPath("rg")

	for _, pattern := range []string{
		"**/.env*", "secrets", "secrets/a", "**/secrets", "deploy/*.tfvars", "deploy/**/*.tfvars", "**/*.pem", "keys/*.pem", "keys/é.*",
		"**/*.key", "docs/**", "docs/**/c.md", "docs/*/*", "*.txt", "*/c.*", "**/c.*", "notes/**", "**/c.txt/**",
	} {
		if err := dataclass.Check(pattern); err != nil {
			t.Fatalf("%s: %v", pattern, err)
		}

		rules, want := dataclass.Rules{C3: []string{pattern}}, []string{}
		for _, name := range files {
			if class, _ := rules.Of(name); class == dataclass.C1 {
				want = append(want, name)
			}
		}

		if len(want) == len(files) {
			t.Errorf("%s matches no file of the test", pattern)
		}

		_, diff, err := ExecGit{Bin: "git"}.Changes(context.Background(), dir, []string{pattern})
		if err != nil {
			t.Fatal(err)
		}

		if got := diffed(t, diff); !slices.Equal(got, want) {
			t.Errorf("%s: git keeps %q, the matcher %q", pattern, got, want)
		}

		if noRG != nil {
			continue
		}

		args := []string{"--no-config", "--hidden", "--files", "--glob", "!/.git"}
		for _, glob := range dataclass.Expand([]string{pattern}) {
			args = append(args, "--glob", "!/"+glob)
		}

		cmd := exec.Command(rg, args...)
		cmd.Dir = dir

		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("%s: rg: %v", pattern, err)
		}

		got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
		slices.Sort(got)

		if !slices.Equal(got, want) {
			t.Errorf("%s: rg keeps %q, the matcher %q", pattern, got, want)
		}
	}
}

func wantTree(t *testing.T, dir string, clean bool, branch string) {
	t.Helper()

	gotClean, gotBranch, err := ExecGit{Bin: "git"}.TreeState(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}

	if gotClean != clean || gotBranch != branch {
		t.Errorf("TreeState = %v, %q; want %v, %q", gotClean, gotBranch, clean, branch)
	}
}

func TestTreeState(t *testing.T) {
	// tree returns a clean checkout of the branch work with the tracked files a.go and .gitignore.
	tree := func(t *testing.T) string {
		t.Helper()

		dir := repo(t, "")
		writeAll(t, dir, "ignored.go\n", []string{".gitignore", "a.go"})
		commitAll(t, dir, "")
		gittest.Run(t, dir, "checkout", "-q", "-b", "work")

		return dir
	}

	t.Run("clean", func(t *testing.T) {
		dir := tree(t)
		wantTree(t, dir, true, "work")

		writeAll(t, dir, "x\n", []string{"ignored.go"})
		wantTree(t, dir, true, "work")
	})

	t.Run("edited file", func(t *testing.T) {
		dir := tree(t)
		writeAll(t, dir, "edited\n", []string{"a.go"})
		wantTree(t, dir, false, "work")
	})

	t.Run("untracked file", func(t *testing.T) {
		dir := tree(t)
		writeAll(t, dir, "new\n", []string{"new/b.go"})
		wantTree(t, dir, false, "work")

		gittest.Run(t, dir, "config", "status.showUntrackedFiles", "no")
		wantTree(t, dir, false, "work")
	})

	t.Run("detached HEAD", func(t *testing.T) {
		dir := tree(t)
		gittest.Run(t, dir, "checkout", "-q", "--detach")
		wantTree(t, dir, true, "")
	})

	t.Run("changed submodule", func(t *testing.T) {
		dir := tree(t)
		sub := filepath.Join(dir, "sub")

		gittest.Run(t, dir, "init", "-q", sub)
		writeAll(t, sub, "old\n", []string{"x.go"})
		commitAll(t, sub, "")
		commitAll(t, dir, "")
		gittest.Run(t, dir, "config", "diff.ignoreSubmodules", "all")
		wantTree(t, dir, true, "work")

		writeAll(t, sub, "new\n", []string{"x.go"})
		wantTree(t, dir, false, "work")
	})

	t.Run("index is not rewritten", func(t *testing.T) {
		dir := tree(t)
		index := filepath.Join(dir, ".git", "index")

		// The cached file times are stale now: a plain git status would refresh and rewrite the index.
		old := time.Now().Add(-time.Hour)
		if err := os.Chtimes(filepath.Join(dir, "a.go"), old, old); err != nil {
			t.Fatal(err)
		}

		before, err := os.ReadFile(index)
		if err != nil {
			t.Fatal(err)
		}

		wantTree(t, dir, true, "work")

		after, err := os.ReadFile(index)
		if err != nil {
			t.Fatal(err)
		}

		if !bytes.Equal(before, after) {
			t.Error("TreeState rewrote the index")
		}
	})

	t.Run("missing git", func(t *testing.T) {
		if _, _, err := (ExecGit{Bin: "/nonexistent/git"}).TreeState(context.Background(), tree(t)); err == nil {
			t.Error("want an error, not a state")
		}
	})
}
