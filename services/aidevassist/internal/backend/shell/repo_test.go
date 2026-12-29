package shell

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gittest"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
)

func repo(t *testing.T, files map[string]string) *Handle {
	t.Helper()
	gittest.Isolate(t)

	dir := gittest.Repo(t)
	for name, content := range files {
		put(t, dir, name, content)
	}

	return NewIndex().Open(projcfg.ExecGit{Bin: "git"}, dir, nil)
}

func TestWhichFilesOfARepositoryAreInTheIndex(t *testing.T) {
	h := repo(t, map[string]string{
		".gitignore": "ignored.sh\nout/\n", ".ignore": "hidden-by-ignore.sh\n", ".rgignore": "hidden-by-rg.sh\n",
		"a.sh": "a", "ignored.sh": "a", "out/x.sh": "a", ".github/ci.sh": "a", ".env.sh": "a",
		"f.sh": "base", "gone.sh": "a",
	})
	root := h.root
	git := func(args ...string) { gittest.Run(t, root, args...) }

	// A submodule and a nested repository belong to another project.
	for _, sub := range []string{"sub", "nested"} {
		git("init", "-q", filepath.Join(root, sub))
		put(t, root, sub+"/s.sh", "a")
		gittest.CommitAll(t, filepath.Join(root, sub), "x")

		if sub == "sub" {
			gittest.CommitAll(t, root, "base")
		}
	}

	git("tag", "base")
	git("checkout", "-q", "-b", "other")
	put(t, root, "f.sh", "theirs")
	git("commit", "-q", "-a", "-m", "theirs")
	git("checkout", "-q", "main")
	put(t, root, "f.sh", "ours")
	git("commit", "-q", "-a", "-m", "ours")
	git("read-tree", "-m", "base", "main", "other")

	// Untracked, as a tracked file is listed whatever hides it.
	for _, rel := range []string{"new.sh", "hidden-by-ignore.sh", "hidden-by-rg.sh"} {
		put(t, root, rel, "a")
	}

	if err := os.Remove(filepath.Join(root, "gone.sh")); err != nil {
		t.Fatal(err)
	}

	wantFiles(t, h, ".env.sh", ".github/ci.sh", "a.sh", "f.sh", "hidden-by-ignore.sh", "hidden-by-rg.sh", "new.sh")

	// Named files are read although the list does not hold them.
	for _, rel := range []string{"ignored.sh", "sub/s.sh"} {
		if _, err := symbols(t, h, rel); err != nil {
			t.Errorf("%s: %v", rel, err)
		}
	}
}

// watchOpens reports which of the files were opened since its last call.
func watchOpens(t *testing.T, files ...string) (opened func() []string) {
	t.Helper()

	fd, err := syscall.InotifyInit1(syscall.IN_NONBLOCK | syscall.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = syscall.Close(fd) })

	watched := map[uint32]string{}

	for _, file := range files {
		watch, err := syscall.InotifyAddWatch(fd, file, syscall.IN_OPEN)
		if err != nil {
			t.Fatal(err)
		}

		watched[uint32(watch)] = filepath.Base(file)
	}

	return func() []string {
		t.Helper()

		out, buf := []string{}, make([]byte, 64<<10)

		for {
			n, err := syscall.Read(fd, buf)

			switch {
			case errors.Is(err, syscall.EINTR):
				continue
			case errors.Is(err, syscall.EAGAIN):
				slices.Sort(out)

				return slices.Compact(out)
			case err != nil:
				t.Fatal(err)
			}

			// An event is four numbers of 4 bytes (watch, mask, cookie, length of the name) and the name.
			for at := 0; at < n; at += 16 + int(binary.NativeEndian.Uint32(buf[at+12:])) {
				out = append(out, watched[binary.NativeEndian.Uint32(buf[at:])])
			}
		}
	}
}

// secrets is what the lenses set for a C3 pattern.
func secrets(pattern string) Exclude {
	return func(ctx context.Context, rel string) bool {
		class, _ := dataclass.Rules{C3: []string{pattern}}.OfUntil(rel, func() bool { return ctx.Err() != nil })

		return class == dataclass.C3
	}
}

func TestNoC3FileIsOpened(t *testing.T) {
	h := repo(t, map[string]string{
		"a.sh": ". secrets/key.sh\n. ./link.sh\n. dir/key.sh\nf\n", "b.sh": "f() { :; }", "secrets/key.sh": "f() { :; }\na", "d/key.sh": "f() { :; }",
	})

	for link, to := range map[string]string{"link.sh": "secrets/key.sh", "dir": "secrets"} {
		if err := os.Symlink(to, filepath.Join(h.root, link)); err != nil {
			t.Fatal(err)
		}
	}

	gittest.CommitAll(t, h.root, "init")

	// git still lists d/key.sh, whose directory leads to the C3 one now.
	if err := errors.Join(os.RemoveAll(filepath.Join(h.root, "d")), os.Symlink("secrets", filepath.Join(h.root, "d"))); err != nil {
		t.Fatal(err)
	}

	// The watch is on the file, not on its directory: that secrets itself is not opened is no part of this.
	opened := watchOpens(t, filepath.Join(h.root, "a.sh"), filepath.Join(h.root, "secrets", "key.sh"))
	h.exclude = secrets("**/secrets")

	wantDefinition(t, h, "a.sh", "\n|f", "b.sh:1")

	if got := opened(); !slices.Equal(got, []string{"a.sh"}) {
		t.Errorf("opened %q, want a.sh only", got)
	}

	for _, rel := range []string{"secrets/key.sh", "link.sh", "dir/key.sh", "d/key.sh"} {
		_, err := symbols(t, h, rel)
		wantError(t, err, "cannot read "+rel+" for the shell index")
	}

	if got := opened(); len(got) != 0 {
		t.Errorf("opened %q", got)
	}
}

// Two sessions can have different patterns for one root.
func TestFactsOfOneSessionDoNotReachAnother(t *testing.T) {
	settled(t)

	h := repo(t, map[string]string{"a.sh": "f", "b.sh": "f() { :; }", "secrets/key.sh": "f() { :; }\nf"})

	wantDefinition(t, h, "a.sh", "|f", "b.sh:1 secrets/key.sh:1")

	opened := watchOpens(t, filepath.Join(h.root, "secrets", "key.sh"))

	// The watch sees an open, else the end of this test shows nothing.
	if _, err := os.ReadFile(filepath.Join(h.root, "secrets", "key.sh")); err != nil {
		t.Fatal(err)
	}

	if got := opened(); !slices.Equal(got, []string{"key.sh"}) {
		t.Fatalf("the watch saw %q, want key.sh", got)
	}

	other := h.x.Open(h.git, h.root, secrets("secrets"))

	wantDefinition(t, other, "a.sh", "|f", "b.sh:1")
	wantReferences(t, other, "b.sh", "|f", "a.sh:1")

	if got := opened(); len(got) != 0 {
		t.Errorf("opened %q", got)
	}
}

func TestADeletedAndANewFile(t *testing.T) {
	settled(t)

	h := repo(t, map[string]string{"a.sh": "f", "b.sh": "f() { :; }"})
	wantDefinition(t, h, "a.sh", "|f", "b.sh:1")

	if err := os.Remove(filepath.Join(h.root, "b.sh")); err != nil {
		t.Fatal(err)
	}

	put(t, h.root, "c.sh", "f() { :; }")

	wantDefinition(t, h, "a.sh", "|f", "b.sh:1") // one state for the whole handle
	wantDefinition(t, h.x.Open(h.git, h.root, nil), "a.sh", "|f", "c.sh:1")
}

func TestGitErrorsAreNamed(t *testing.T) {
	h := repo(t, map[string]string{"a.sh": "f"})
	h.git = projcfg.ExecGit{Bin: "/nonexistent/git"}

	_, err := h.Definition(context.Background(), cursor(t, h, "a.sh", "|f"))

	var own *Error
	if !errors.As(err, &own) || !strings.HasPrefix(own.Error(), "git ls-files: ") {
		t.Errorf("err = %v, want the text of the listing", err)
	}
}
