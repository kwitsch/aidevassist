// Package gittest makes the git repositories of the tests.
package gittest

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Identity holds the options that let git commit without any configuration, for the shell scripts
// of a test. Run sets them itself.
const Identity = "-c user.name=t -c user.email=t@example.com -c commit.gpgsign=false"

// Run runs git in dir and returns its trimmed standard output. An error ends the test. The settings
// and the git variables of the developer do not reach it: with GIT_DIR set, as in a git hook, a test
// would write to the repository of the developer.
func Run(t *testing.T, dir string, args ...string) string {
	t.Helper()

	var stderr strings.Builder

	cmd := exec.CommandContext(t.Context(), "git", slices.Concat([]string{"-C", dir}, strings.Fields(Identity), args)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=/nonexistent", "GIT_CONFIG_NOSYSTEM=1"}
	cmd.Stderr = &stderr

	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s: %v\n%s%s", strings.Join(args, " "), err, out, stderr.String())
	}

	return strings.TrimSpace(string(out))
}

// Repo returns the resolved path of a new repository on the branch main without a commit.
func Repo(t *testing.T) string {
	t.Helper()

	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	Run(t, dir, "init", "-q", "-b", "main")

	return dir
}

// CommitAll commits everything in the working tree of dir.
func CommitAll(t *testing.T, dir, message string) {
	t.Helper()

	Run(t, dir, "add", "-A")
	Run(t, dir, "commit", "-q", "-m", message)
}

// Isolate keeps the git settings and variables of the developer out of the code under test, which
// inherits the environment of the test. Run needs no Isolate.
func Isolate(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	for _, v := range os.Environ() {
		name, _, _ := strings.Cut(v, "=")
		if !strings.HasPrefix(name, "GIT_") {
			continue
		}

		t.Setenv(name, "") // restores the old value after the test

		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
}
