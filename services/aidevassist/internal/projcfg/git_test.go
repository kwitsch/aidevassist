package projcfg

import (
	"context"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestExecGitTrackedReturnsExactNames(t *testing.T) {
	dir := repo(t, "")

	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}

	writeFile(t, filepath.Join(dir, "committed.go"), "package a\n")
	writeFile(t, filepath.Join(dir, "sub", "x.go"), "package sub\n")
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "init")

	writeFile(t, filepath.Join(dir, "staged.go"), "package a\n")
	writeFile(t, filepath.Join(dir, "with space ü.txt"), "x\n")
	git(t, dir, "add", "staged.go", "with space ü.txt")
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

	git(t, dir, "remote", "add", "origin", "https://example.com/x.git")

	names, err = g.Remotes(context.Background(), dir)
	if err != nil || !slices.Equal(names, []string{"origin"}) {
		t.Fatalf("Remotes = %q, %v; want [origin]", names, err)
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
	dir := t.TempDir()
	for name, text := range map[string]string{"a.go": "", ".gitignore": "ignored.go\n", "ignored.go": "", "new file.go": ""} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	for _, args := range [][]string{{"init", "-q"}, {"add", "a.go"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}

	got, err := ExecGit{Bin: "git"}.Worktree(context.Background(), dir)
	slices.Sort(got)

	if err != nil || !slices.Equal(got, []string{".gitignore", "a.go", "new file.go"}) {
		t.Errorf("Worktree = %q, %v", got, err)
	}
}
