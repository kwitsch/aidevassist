package shell

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/nofollow"
)

func paths(s *state) []string {
	out := []string{}
	for _, f := range s.files {
		out = append(out, f.rel)
	}

	return out
}

func wantFiles(t *testing.T, h *Handle, want ...string) {
	t.Helper()

	s, err := h.files(context.Background())
	if err != nil || !slices.Equal(paths(s), want) {
		t.Fatalf("files = %v, %v; want %q", s, err, want)
	}
}

func TestWhichFilesAreInTheIndex(t *testing.T) {
	h := openHandle(t, map[string]string{
		"b.sh": "b", "a.BASH": "a", ".hid/.x.sh": "x", "d/c.sh": "c", "e.bats": "e", "f": "f", "g.sh.txt": "g",
		"broken.sh": "if", "last.sh": "a\nb(", "utf.sh": "\xff", "empty.sh": "", "secret/k.sh": "k",
		"large.sh": strings.Repeat("#", nofollow.MaxSize+1), "limit.sh": strings.Repeat("#", nofollow.MaxSize),
	})
	git, _ := h.git.(*fakeGit)

	// Duplicates of an unmerged file, and names that are not below the root.
	git.files = append(git.files, "b.sh", "./b.sh", "../out.sh", ".git/hooks/x.sh", "/abs.sh", "none.sh", "link.sh", "way/c.sh", "pipe.sh", "bad\xff.sh")

	for link, to := range map[string]string{"link.sh": "b.sh", "way": "d"} {
		if err := os.Symlink(to, filepath.Join(h.root, link)); err != nil {
			t.Fatal(err)
		}
	}

	if err := syscall.Mkfifo(filepath.Join(h.root, "pipe.sh"), 0o600); err != nil {
		t.Fatal(err)
	}

	var asked sync.Map

	h.exclude = func(_ context.Context, rel string) bool {
		if _, twice := asked.LoadOrStore(rel, true); twice {
			t.Errorf("exclude was asked twice for %s", rel)
		}

		return strings.HasPrefix(rel, "secret/")
	}

	text := logged(t, func() { wantFiles(t, h, ".hid/.x.sh", "a.BASH", "b.sh", "d/c.sh", "empty.sh", "limit.sh") })
	if text != "" {
		t.Errorf("the log is %q", text)
	}

	wantFiles(t, h, ".hid/.x.sh", "a.BASH", "b.sh", "d/c.sh", "empty.sh", "limit.sh")

	if n := git.calls.Load(); n != 1 {
		t.Errorf("%d git calls, want 1", n)
	}
}

func TestWhoDefinesAName(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": "f() { :; }; f() { :; }; X=1", "b.sh": "g() { :; }; f", "c.sh": "f() { X=2; }; export X"})

	s, err := h.files(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	wantFuncs, wantVars := []def{{"f", 0}, {"f", 2}, {"g", 1}}, []def{{"X", 0}, {"X", 2}}
	if !slices.Equal(s.funcs, wantFuncs) || !slices.Equal(s.vars, wantVars) {
		t.Errorf("functions %v, variables %v; want %v and %v", s.funcs, s.vars, wantFuncs, wantVars)
	}
}

func TestErrorsOfALoad(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": "a"})
	git, _ := h.git.(*fakeGit)

	git.err = errors.New("git ls-files: exit status 128: fatal: broken")
	_, err := h.files(context.Background())
	wantError(t, err, "git ls-files: exit status 128: fatal: broken")

	git.err = nil
	root := h.root

	for _, bad := range []string{filepath.Join(root, "none"), filepath.Join(root, "a.sh")} {
		h.root = bad
		_, err = h.files(context.Background())
		wantError(t, err, "cannot open the root for the shell index")
	}

	h.root = root
	wantFiles(t, h, "a.sh")
}

func TestTheBoundsOfARoot(t *testing.T) {
	settled(t)

	files := map[string]string{"a.sh": "aaaa", "b.sh": "bbbb", "c.sh": "cccc", "broken.sh": "if"}
	first := openHandle(t, files)

	if _, err := first.files(context.Background()); err != nil {
		t.Fatal(err)
	}

	size, cost := 4*3+2, first.cost
	if s := first.state; cost != s.cost || s.cost != s.files[0].facts.cost+s.files[1].facts.cost+s.files[2].facts.cost {
		t.Errorf("the handle uses %d bytes, the state %d", cost, s.cost)
	}

	for name, c := range map[string]struct {
		limit *int
		at    int
		text  string
	}{
		"files": {&fileLimit, 4, "more than 20000 shell files"},
		"bytes": {&byteLimit, size, "the shell files hold more than 64 MiB"},
		"facts": {&factsLimit, cost, "the shell index needs more than 64 MiB"},
	} {
		// With the facts in the cache and without.
		for how, x := range map[string]*Index{"cached": first.x, "read": NewIndex()} {
			t.Run(name+" "+how, func(t *testing.T) {
				h := x.Open(first.git, first.root, nil)

				lower(t, c.limit, c.at)
				wantFiles(t, h, "a.sh", "b.sh", "c.sh")

				h = x.Open(first.git, first.root, nil)
				*c.limit--

				_, err := h.files(context.Background())
				wantError(t, err, c.text)

				// The outline of one file still works.
				if _, err := symbols(t, h, "a.sh"); err != nil {
					t.Errorf("an outline: %v", err)
				}
			})
		}
	}
}

// Facts of files that are not listed any more count for no handle, and a full cache fails no load.
func TestALoadCountsOnlyItsFiles(t *testing.T) {
	settled(t)

	h := openHandle(t, map[string]string{"a.sh": "a", "b.sh": "b", "c.sh": "c"})
	if _, err := h.files(context.Background()); err != nil {
		t.Fatal(err)
	}

	git, _ := h.git.(*fakeGit)
	slices.Sort(git.files)
	git.files = git.files[:2]

	lower(t, &factsLimit, h.cost*2/3)
	wantFiles(t, h.x.Open(git, h.root, nil), "a.sh", "b.sh")

	lower(t, &cacheLimit, 1)
	put(t, h.root, "a.sh", "x")

	wantFiles(t, h.x.Open(git, h.root, nil), "a.sh", "b.sh")

	if h.x.cost != 0 || len(h.x.entries) != 0 {
		t.Errorf("%d bytes in %d entries above the bound", h.x.cost, len(h.x.entries))
	}
}

func TestALoadThatWasCutOffIsContinued(t *testing.T) {
	settled(t)

	files := map[string]string{}
	for i := range 40 {
		files[fmt.Sprintf("%02d.sh", i)] = "a"
	}

	h := openHandle(t, files)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	old, parses := reading, atomic.Int64{}
	t.Cleanup(func() { reading = old })

	reading = func(ctx context.Context, text []byte) io.Reader {
		if parses.Add(1) == 20 {
			cancel()
		}

		return old(ctx, text)
	}

	if s, err := h.files(ctx); s != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("%v, %v; want the error of the context", s, err)
	}

	stored := int64(len(h.x.entries))
	parses.Store(0)

	s, err := h.files(context.Background())
	if err != nil || len(s.files) != 40 || stored < 15 || parses.Load() != 40-stored {
		t.Errorf("%v, %v: %d files were stored, then %d parsed", s, err, stored, parses.Load())
	}
}

func TestRequestsShareOneLoad(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": "a"})
	git, _ := h.git.(*fakeGit)
	empty := fill(t, places)

	t.Cleanup(empty)

	var wg sync.WaitGroup

	for range 8 {
		wg.Go(func() {
			if s, err := h.files(context.Background()); err != nil || len(s.files) != 1 {
				t.Errorf("%v, %v", s, err)
			}
		})
	}

	// One with a shorter time ends alone.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	if _, err := h.files(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want the deadline", err)
	}

	empty()
	wg.Wait()

	// Two when the one with the shorter time came first and another one had to load again.
	if n := git.calls.Load(); n > 2 {
		t.Errorf("%d loads for one handle", n)
	}
}

// The parses of one root stand still. A lens on another root and an outline still get a place.
func TestALoadLeavesPlacesForOthers(t *testing.T) {
	files := map[string]string{}
	for i := range 8 {
		files[fmt.Sprintf("%d.sh", i)] = "stop"
	}

	slow, quick := openHandle(t, files), openHandle(t, map[string]string{"a.sh": "a"})

	old, stop, waiting := reading, make(chan struct{}), atomic.Int64{}
	t.Cleanup(func() { reading = old })

	reading = func(ctx context.Context, text []byte) io.Reader {
		if string(text) == "stop" {
			waiting.Add(1)
			<-stop
		}

		return old(ctx, text)
	}

	finished := make(chan error, 1)

	go func() {
		_, err := slow.files(context.Background())
		finished <- err
	}()

	for int(waiting.Load()) < cap(places)/2 {
		time.Sleep(time.Millisecond)
	}

	time.Sleep(20 * time.Millisecond)

	if n := int(waiting.Load()); n != cap(places)/2 || len(places) != n {
		t.Errorf("one load parses %d files at once and holds %d of %d places", n, len(places), cap(places))
	}

	wantFiles(t, quick, "a.sh")
	put(t, slow.root, "new.sh", "f() { :; }")

	if got, err := symbols(t, slow, "new.sh"); err != nil || names(got) != "f" {
		t.Errorf("an outline in the slow root: %q, %v", names(got), err)
	}

	close(stop)

	if err := <-finished; err != nil {
		t.Error(err)
	}
}

// A file system that hangs holds up its own load only.
func TestAnOpenThatHangsTakesNoPlace(t *testing.T) {
	slow := openHandle(t, map[string]string{"stop.sh": "a", "stop/b.sh": "b"})
	quick := openHandle(t, map[string]string{"a.sh": "a"})

	open, stop, waiting := nofollow.Openat, make(chan struct{}), atomic.Int64{}
	t.Cleanup(func() { nofollow.Openat = open })

	nofollow.Openat = func(at int, name string, flags int, mode uint32) (int, error) {
		if strings.HasPrefix(name, "stop") {
			waiting.Add(1)
			<-stop
		}

		return open(at, name, flags, mode)
	}

	finished := make(chan error, 1)

	go func() {
		_, err := slow.files(context.Background())
		finished <- err
	}()

	for waiting.Load() < 2 {
		time.Sleep(time.Millisecond)
	}

	if len(places) != 0 {
		t.Errorf("%d places are taken", len(places))
	}

	wantFiles(t, quick, "a.sh")
	close(stop)

	if err := <-finished; err != nil {
		t.Error(err)
	}
}

func TestAnErrorEndsTheLoad(t *testing.T) {
	files := map[string]string{}
	for i := range 200 {
		files[fmt.Sprintf("d%d/a.sh", i)] = "a"
	}

	h := openHandle(t, files)
	before := openHandles(t)

	open, opens := nofollow.Openat, atomic.Int64{}
	t.Cleanup(func() { nofollow.Openat = open })

	nofollow.Openat = func(at int, name string, flags int, mode uint32) (int, error) {
		if opens.Add(1) == 10 {
			return -1, syscall.ENFILE
		}

		return open(at, name, flags, mode)
	}

	_, err := h.files(context.Background())
	wantError(t, err, syscall.ENFILE.Error())

	if n := opens.Load(); n > 50 || openHandles(t) != before || len(places) != 0 {
		t.Errorf("%d opens, %d handles, before %d, %d places taken", n, openHandles(t), before, len(places))
	}
}

func TestAPanicInAWorkerFailsTheLoadAndNothingElse(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": "a", "b.sh": "b", "c.sh": "c"})
	before := openHandles(t)

	old := reading
	t.Cleanup(func() { reading = old })

	reading = func(ctx context.Context, text []byte) io.Reader {
		if string(text) == "b" {
			return badReader{}
		}

		return old(ctx, text)
	}

	text := logged(t, func() {
		_, err := h.files(context.Background())
		wantError(t, err, "internal error of the shell index")
	})
	if !strings.Contains(text, "goroutine ") || strings.Contains(text, "the source text") {
		t.Errorf("the log is %q", text)
	}

	h.exclude = func(context.Context, string) bool { panic("boom") }

	logged(t, func() {
		_, err := h.files(context.Background())
		wantError(t, err, "internal error of the shell index")
	})

	h.exclude, reading = nil, old

	if len(places) != 0 || openHandles(t) != before {
		t.Errorf("%d places taken, %d handles open, before %d", len(places), openHandles(t), before)
	}

	wantFiles(t, h, "a.sh", "b.sh", "c.sh")
}

func TestTheFilterOfNamesEndsWithTheContext(t *testing.T) {
	h := openHandle(t, nil)
	listed := make([]string, 0, 6000)

	for i := range 6000 {
		listed = append(listed, fmt.Sprintf("%06d.sh", i*7919%6000))
	}

	for looks := 0; ; looks++ {
		got, err := h.names(countdownFrom(looks), listed)
		if err == nil {
			if len(got) != 6000 || !slices.IsSorted(got) || looks < 40 {
				t.Errorf("%d names after %d looks", len(got), looks)
			}

			break
		}

		if got != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("after %d looks: %d names, %v", looks, len(got), err)
		}
	}
}
