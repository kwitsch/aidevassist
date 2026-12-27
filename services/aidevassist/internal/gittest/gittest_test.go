package gittest

import (
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, path, content string) {
	t.Helper()

	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRepoIsEmptyOnMainWithAResolvedPath(t *testing.T) {
	dir := Repo(t)

	if got := Run(t, dir, "rev-parse", "--show-toplevel"); got != dir {
		t.Errorf("toplevel = %q, want %q", got, dir)
	}

	if got := Run(t, dir, "symbolic-ref", "HEAD"); got != "refs/heads/main" {
		t.Errorf("HEAD = %q, want the branch main", got)
	}

	if got := Run(t, dir, "rev-list", "--all"); got != "" {
		t.Errorf("commits = %q, want none", got)
	}
}

func TestCommitAllTakesNewChangedAndDeletedFiles(t *testing.T) {
	dir := Repo(t)
	write(t, filepath.Join(dir, "a"), "1\n")
	write(t, filepath.Join(dir, "b"), "1\n")
	CommitAll(t, dir, "one")

	write(t, filepath.Join(dir, "a"), "2\n")
	write(t, filepath.Join(dir, "c"), "3\n")

	if err := os.Remove(filepath.Join(dir, "b")); err != nil {
		t.Fatal(err)
	}

	CommitAll(t, dir, "two")

	if got := Run(t, dir, "show", "--format=%s", "--name-status", "HEAD"); got != "two\n\nM\ta\nD\tb\nA\tc" {
		t.Errorf("commit = %q", got)
	}
}

// A test started from a git hook has GIT_DIR set: a git that followed it would commit the files of
// the test into the repository of the developer.
func TestRunFollowsNeitherTheVariablesNorTheSettingsOfTheDeveloper(t *testing.T) {
	own, home := Repo(t), t.TempDir()

	write(t, filepath.Join(home, ".gitconfig"), "[user]\n\tname = developer\n[core]\n\thooksPath = "+home+"\n")

	if err := os.WriteFile(filepath.Join(home, "pre-commit"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", home)
	t.Setenv("GIT_DIR", filepath.Join(own, ".git"))
	t.Setenv("GIT_AUTHOR_NAME", "developer")

	dir := Repo(t)
	write(t, filepath.Join(dir, "a"), "1\n")
	CommitAll(t, dir, "one")

	if got := Run(t, dir, "log", "--format=%an <%ae> %s"); got != "t <t@example.com> one" {
		t.Errorf("log = %q", got)
	}

	if got := Run(t, own, "rev-list", "--all"); got != "" {
		t.Errorf("the repository behind GIT_DIR got commits: %q", got)
	}
}

func TestIsolateHidesTheDeveloperUntilTheTestEnds(t *testing.T) {
	t.Setenv("HOME", "/developer")
	t.Setenv("XDG_CONFIG_HOME", "/developer/xdg")
	t.Setenv("GIT_DIR", "/developer/.git")

	t.Run("isolated", func(t *testing.T) {
		Isolate(t)

		if v, ok := os.LookupEnv("GIT_DIR"); ok {
			t.Errorf("GIT_DIR = %q, want it unset", v)
		}

		for _, name := range []string{"HOME", "XDG_CONFIG_HOME"} {
			if entries, err := os.ReadDir(os.Getenv(name)); err != nil || len(entries) > 0 {
				t.Errorf("%s holds %v, %v; want an empty directory", name, entries, err)
			}
		}
	})

	if os.Getenv("HOME") != "/developer" || os.Getenv("XDG_CONFIG_HOME") != "/developer/xdg" || os.Getenv("GIT_DIR") != "/developer/.git" {
		t.Error("the environment was not restored")
	}
}
