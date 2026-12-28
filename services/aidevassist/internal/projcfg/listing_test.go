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

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gittest"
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
