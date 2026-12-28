package search

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gittest"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/nofollow"
)

const needle = "needle\n"

// found returns the files of root with a hit for needle, in the order of the result.
func found(t *testing.T, root string, globs ...string) []string {
	t.Helper()

	res, err := s.Search(context.Background(), Query{Root: root, Pattern: "needle", Globs: globs, Limit: maxScan})
	if err != nil {
		t.Fatal(err)
	}

	out := []string{}
	for _, hit := range res.Hits {
		out = append(out, hit.Path)
	}

	return slices.Compact(out)
}

func wantFound(t *testing.T, root string, globs []string, want ...string) {
	t.Helper()

	if got := found(t, root, globs...); !slices.Equal(got, want) {
		t.Errorf("%q finds %q, want %q", globs, got, want)
	}
}

// nest makes a repository with one commit in parent/rel. After a commit of the parent it is a submodule.
func nest(t *testing.T, parent, rel string, files map[string]string) {
	t.Helper()

	dir := filepath.Join(parent, rel)
	gittest.Run(t, parent, "init", "-q", dir)

	for name, content := range files {
		put(t, dir, name, content)
	}

	gittest.CommitAll(t, dir, "nested")
}

func remove(t *testing.T, name string) {
	t.Helper()

	if err := os.RemoveAll(name); err != nil {
		t.Fatal(err)
	}
}

func TestWhichFilesOfARepositoryAreSearched(t *testing.T) {
	root := fixture(t, map[string]string{
		".gitignore": "*.log\nout/\n.ignore\n", ".ignore": "gen.go\n",
		"a.txt": needle, "tracked.log": needle, "local.log": needle, "out/x.txt": needle, "gen.go": needle,
		".hidden": needle, ".github/w.yml": needle, "deleted.txt": needle,
	})
	gittest.Run(t, root, "add", "-f", "tracked.log")
	gittest.CommitAll(t, root, "init")
	remove(t, filepath.Join(root, "deleted.txt"))
	put(t, root, "new.txt", needle)

	wantFound(t, root, nil, "a.txt", "new.txt", "tracked.log")
	wantFound(t, root, []string{"*.log"}, "tracked.log")
	wantFound(t, root, []string{"out/**"})
	wantFound(t, root, []string{"**/gen.go"})
	wantFound(t, root, []string{".github/**"}, ".github/w.yml")
	wantFound(t, root, []string{"**/*.yml"}, ".github/w.yml")
	wantFound(t, root, []string{"**"}, ".github/w.yml", ".hidden", "a.txt", "new.txt", "tracked.log")

	res, err := s.Search(context.Background(), Query{Root: root, Pattern: "repositoryformatversion", Globs: []string{"**", ".git/config"}, Limit: 1})
	if err != nil || res.Total != 0 {
		t.Errorf(".git/config: %+v, %v; want nothing", res, err)
	}
}

func TestSpecialFiles(t *testing.T) {
	root := fixture(t, map[string]string{
		"above.txt":     needle + strings.Repeat("x", nofollow.MaxSize+1-len(needle)),
		"bad\xff.txt":   needle,
		"limit.txt":     needle + strings.Repeat("x", nofollow.MaxSize-len(needle)),
		"nul-first.bin": "\x00" + needle,
		"nul-last.bin":  needle + strings.Repeat("x", 1<<20) + "\x00",
		"utf16.txt":     "\xff\xfen\x00e\x00e\x00d\x00l\x00e\x00\n\x00",
	})

	wantFound(t, root, nil, "limit.txt")
}

func TestTrackedFilesThatWereReplaced(t *testing.T) {
	root := fixture(t, map[string]string{"d/x.txt": needle, "other/x.txt": needle, "pipe.txt": needle, "s.txt": needle})
	link(t, "other/x.txt", filepath.Join(root, "waslink"))
	gittest.CommitAll(t, root, "init")

	// A link in place of a directory, a file in place of a link and a named pipe in place of a file.
	for _, name := range []string{"d", "waslink", "pipe.txt"} {
		remove(t, filepath.Join(root, name))
	}

	link(t, "other", filepath.Join(root, "d"))
	put(t, root, "waslink", needle)

	if err := syscall.Mkfifo(filepath.Join(root, "pipe.txt"), 0o600); err != nil {
		t.Fatal(err)
	}

	type answer struct {
		res Result
		err error
	}

	done := make(chan answer, 1)

	go func() {
		res, err := s.Search(context.Background(), Query{Root: root, Pattern: "needle", Limit: 10})
		done <- answer{res, err}
	}()

	select {
	case got := <-done:
		if want := []string{"other/x.txt:1", "s.txt:1", "waslink:1"}; got.err != nil || !slices.Equal(paths(got.res.Hits), want) {
			t.Errorf("hits = %q, %v; want %q", paths(got.res.Hits), got.err, want)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the search waits for a writer of the named pipe")
	}
}

func TestAnUnmergedFileCountsOnce(t *testing.T) {
	root := fixture(t, map[string]string{"f.txt": "base\n"})
	gittest.CommitAll(t, root, "base")
	gittest.Run(t, root, "tag", "base")
	gittest.Run(t, root, "checkout", "-q", "-b", "other")
	put(t, root, "f.txt", "theirs\n")
	gittest.CommitAll(t, root, "theirs")
	gittest.Run(t, root, "checkout", "-q", "main")
	put(t, root, "f.txt", needle)
	gittest.CommitAll(t, root, "ours")
	gittest.Run(t, root, "read-tree", "-m", "base", "main", "other")

	res, err := s.Search(context.Background(), Query{Root: root, Pattern: "needle", Limit: 10})
	if err != nil || res.Total != 1 {
		t.Errorf("%+v, %v; want one hit", res, err)
	}
}

func TestSubmodulesAndNestedRepositories(t *testing.T) {
	outside := t.TempDir()
	put(t, outside, "secret.txt", needle)

	root := fixture(t, map[string]string{"a.go": needle, "sub-b/x.txt": needle, "sub.go": needle})

	nest(t, root, "sub", map[string]string{".gitignore": "*.log\n", "x.txt": needle})
	put(t, root, "sub/tracked.log", needle)
	gittest.Run(t, filepath.Join(root, "sub"), "add", "-f", "tracked.log")
	gittest.Run(t, filepath.Join(root, "sub"), "commit", "-q", "-m", "tracked although ignored")

	nest(t, root, "empty", map[string]string{"x.txt": needle})
	nest(t, root, "moved", map[string]string{"x.txt": needle})
	nest(t, root, ".hid", map[string]string{"x.txt": needle})
	gittest.CommitAll(t, root, "init")

	// One submodule is not checked out, one was replaced by a link out of the root.
	remove(t, filepath.Join(root, "empty"))

	if err := os.Mkdir(filepath.Join(root, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}

	remove(t, filepath.Join(root, "moved"))
	link(t, outside, filepath.Join(root, "moved"))

	// Not known to the parent; its info/exclude is not read.
	nest(t, root, "nested", map[string]string{"y.txt": "x\n"})
	put(t, root, "nested/.git/info/exclude", "x.txt\n")
	put(t, root, "nested/x.txt", needle)

	want := []string{"a.go", "nested/x.txt", "sub/x.txt", "sub-b/x.txt", "sub.go"}

	wantFound(t, root, nil, want...)
	wantFound(t, root, []string{"**"}, want...)
	wantFound(t, root, []string{".hid/**"})

	put(t, root, ".ignore", "!.hid\n/nested/\n")
	wantFound(t, root, nil, ".hid/x.txt", "a.go", "sub/x.txt", "sub-b/x.txt", "sub.go")
}

// watchOpens reports which of the files were opened since its last call.
func watchOpens(t *testing.T, files ...string) (opened func() []string) {
	t.Helper()

	fd, err := syscall.InotifyInit1(syscall.IN_NONBLOCK | syscall.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = syscall.Close(fd) })

	names := map[uint32]string{}

	for _, file := range files {
		watch, err := syscall.InotifyAddWatch(fd, file, syscall.IN_OPEN)
		if err != nil {
			t.Fatal(err)
		}

		names[uint32(watch)] = file
	}

	return func() []string {
		t.Helper()

		var out []string

		buf := make([]byte, 64<<10)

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
				out = append(out, names[binary.NativeEndian.Uint32(buf[at:])])
			}
		}
	}
}

// excludeSecrets is what the lenses set for the C3 pattern **/secrets.
func excludeSecrets(rel string) bool {
	class, _ := dataclass.Rules{C3: []string{"**/secrets"}}.Of(rel)

	return class == dataclass.C3
}

func TestNoC3FileIsOpened(t *testing.T) {
	root := fixture(t, map[string]string{"a.txt": needle, "d/key.txt": needle, "secrets/key.txt": needle, "secrets/.ignore": "x\n"})
	link(t, "secrets/key.txt", filepath.Join(root, "open.txt"))
	link(t, "secrets", filepath.Join(root, "dir"))
	nest(t, root, "sub", map[string]string{"b.txt": needle, "secrets/key.txt": needle})
	gittest.CommitAll(t, root, "init")

	// git still lists d/key.txt, whose directory now leads to the C3 one; the path alone does not tell.
	remove(t, filepath.Join(root, "d"))
	link(t, "secrets", filepath.Join(root, "d"))

	normal := filepath.Join(root, "a.txt")
	opened := watchOpens(t, normal,
		filepath.Join(root, "secrets", "key.txt"), filepath.Join(root, "secrets", ".ignore"), filepath.Join(root, "sub", "secrets", "key.txt"))

	for _, c := range []struct {
		globs, want []string
		opens       bool // of the normal file
	}{
		{nil, []string{"a.txt:1", "sub/b.txt:1"}, true},
		{[]string{"**"}, []string{"a.txt:1", "sub/b.txt:1"}, true},
		{[]string{"**/key.txt"}, nil, false},
		{[]string{"**", "secrets/key.txt", "sub/secrets/key.txt"}, []string{"a.txt:1", "sub/b.txt:1"}, true},
		{[]string{"open.txt", "dir/**"}, nil, false},
		{[]string{"d/**"}, nil, false},
	} {
		opened()

		res, err := s.Search(context.Background(), Query{Root: root, Pattern: "needle", Globs: c.globs, Limit: 10, Exclude: excludeSecrets})
		if err != nil || !slices.Equal(paths(res.Hits), c.want) || res.Total != len(c.want) {
			t.Errorf("%q: hits %q, total %d, %v; want %q", c.globs, paths(res.Hits), res.Total, err, c.want)
		}

		var want []string
		if c.opens {
			want = []string{normal}
		}

		if got := opened(); !slices.Equal(got, want) {
			t.Errorf("%q opened %q, want %q", c.globs, got, want)
		}
	}
}

// A file that becomes a link to a C3 file while searches run never leads to it.
func TestASwappedFileNeverOpensAC3File(t *testing.T) {
	root := t.TempDir()
	put(t, root, "swap.txt", needle)
	put(t, root, "secrets/key.txt", needle)

	opened := watchOpens(t, filepath.Join(root, "secrets", "key.txt"))
	stop := make(chan struct{})

	var wg sync.WaitGroup

	wg.Go(func() {
		next := filepath.Join(root, "next")

		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}

			err := os.Symlink("secrets/key.txt", next)
			if i%2 == 1 {
				err = errors.Join(os.Remove(next), os.WriteFile(next, []byte(needle), 0o600))
			}

			if err = errors.Join(err, os.Rename(next, filepath.Join(root, "swap.txt"))); err != nil {
				t.Error(err)

				return
			}
		}
	})

	searcher, hits := Searcher{Git: &fakeGit{files: []string{"secrets/key.txt", "swap.txt"}}}, 0

	for range 2000 {
		res, err := searcher.Search(context.Background(), Query{Root: root, Pattern: "needle", Limit: 10, Exclude: excludeSecrets})
		if err != nil {
			t.Error(err)

			break
		}

		hits += res.Total
	}

	close(stop)
	wg.Wait()

	if got := opened(); len(got) != 0 {
		t.Errorf("opened %q", got)
	}

	if hits == 0 || hits == 2000 {
		t.Errorf("%d of 2000 searches found the file; the swap did not meet them", hits)
	}
}
