package cbm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeGit writes a git stand-in that logs its arguments and answers `log` with the lines of the
// file head, after the lines a signature check prints; `status` reports a clean tree.
func fakeGit(t *testing.T) (bin, head, args string) {
	t.Helper()

	dir := t.TempDir()
	bin, head, args = filepath.Join(dir, "git"), filepath.Join(dir, "head"), filepath.Join(dir, "args")

	script := "#!/bin/sh\necho \"$*\" >> " + args + "\ncase \" $* \" in\n" +
		"*' log '*) echo 'No signature'; cat " + head + ";;\nesac\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	return bin, head, args
}

// With log.showSignature git prints the signature check before the format line.
func TestGitStampReadsTheCommitBehindSignatureOutput(t *testing.T) {
	bin, head, args := fakeGit(t)
	g := GitStamper{Bin: bin}

	stamp := func(commit string) Stamp {
		t.Helper()

		if err := os.WriteFile(head, []byte(commit+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		st, err := g.Stamp(context.Background(), t.TempDir())
		if err != nil {
			t.Fatal(err)
		}

		return st
	}

	one, two := stamp("1111111111111111 1700000000"), stamp("2222222222222222 1700000000")

	if !one.Newest.Equal(time.Unix(1700000000, 0)) {
		t.Errorf("Newest = %v, want the commit time behind the signature lines", one.Newest)
	}

	if one.Key == two.Key {
		t.Error("another HEAD commit must change the key")
	}

	logged, err := os.ReadFile(args)
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{"log -1 --no-show-signature", "--no-optional-locks status", "--untracked-files=all"} {
		if !strings.Contains(string(logged), want) {
			t.Errorf("git was called without %q:\n%s", want, logged)
		}
	}
}

func commitOne(t *testing.T, dir string) {
	t.Helper()
	git(t, dir, "init", "-q")

	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "one")
}

func stampOf(t *testing.T, dir string) Stamp {
	t.Helper()

	st, err := (GitStamper{Bin: "git"}).Stamp(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}

	return st
}

// git reports a new directory as one entry, whose mtime does not change with the files inside.
func TestGitStampTracksFilesOfAnUntrackedDirectory(t *testing.T) {
	dir := t.TempDir()
	commitOne(t, dir)

	file := filepath.Join(dir, "new", "b.go")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(file, []byte("package b\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	before := stampOf(t, dir)

	later := time.Now().Add(time.Hour).Truncate(time.Second)
	if err := os.Chtimes(file, later, later); err != nil {
		t.Fatal(err)
	}

	after := stampOf(t, dir)
	if after.Key == before.Key || !after.Newest.Equal(later) {
		t.Errorf("a rewritten file of an untracked directory: key %s -> %s, Newest %v; want a new key and %v", before.Key, after.Key, after.Newest, later)
	}
}

func TestGitStampOfARepositoryWithoutCommitsTracksItsFiles(t *testing.T) {
	dir := t.TempDir()
	git(t, dir, "init", "-q")

	empty := stampOf(t, dir)

	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if with := stampOf(t, dir); with.Key == empty.Key || with.Newest.IsZero() {
		t.Errorf("key %s -> %s, Newest %v; a new file must change the stamp before the first commit", empty.Key, with.Key, with.Newest)
	}
}

// A stamp that could not be read must not pass for the constant stamp of a root without git.
func TestGitStampReportsWhenGitDidNotRun(t *testing.T) {
	dir := t.TempDir()
	commitOne(t, dir)

	if st, err := (GitStamper{Bin: filepath.Join(dir, "no-git")}).Stamp(context.Background(), dir); err == nil {
		t.Errorf("missing binary: stamp %+v, want an error", st)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if st, err := (GitStamper{Bin: "git"}).Stamp(ctx, dir); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled context: stamp %+v, err %v; want context.Canceled", st, err)
	}
}

// The daemon's environment must not redirect git to another repository.
func TestGitStampIgnoresGitVariablesOfTheEnvironment(t *testing.T) {
	dir, other := t.TempDir(), t.TempDir()
	commitOne(t, dir)
	git(t, other, "init", "-q")

	want := stampOf(t, dir)

	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))

	if got := stampOf(t, dir); got.Key != want.Key {
		t.Errorf("key with GIT_DIR set = %s, want %s", got.Key, want.Key)
	}
}
