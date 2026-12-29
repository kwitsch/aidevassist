package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/nofollow"
)

// put writes a file below root and makes its directories.
func put(t *testing.T, root, name, content string) {
	t.Helper()

	file := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// fakeGit lists what a test says and counts the calls.
type fakeGit struct {
	files []string
	err   error
	calls atomic.Int64
}

func (g *fakeGit) Listing(ctx context.Context, _ string) (files, repos []string, err error) {
	g.calls.Add(1)

	if err := ctx.Err(); err != nil {
		return nil, nil, fmt.Errorf("git ls-files: %w", err)
	}

	return g.files, nil, g.err
}

// openHandle writes files into a new root and returns a handle on a new index that lists all of them.
func openHandle(t *testing.T, files map[string]string) *Handle {
	t.Helper()

	root, git := t.TempDir(), &fakeGit{}

	for name, content := range files {
		put(t, root, name, content)

		git.files = append(git.files, name)
	}

	return NewIndex().Open(git, root, nil)
}

// settled moves the clock of the index so far that the files a test wrote just now are old enough for the cache.
func settled(t *testing.T) {
	t.Helper()

	old := now
	now = func() time.Time { return time.Now().Add(time.Hour) }

	t.Cleanup(func() { now = old })
}

// countParses counts the texts that the parser reads.
func countParses(t *testing.T) *atomic.Int64 {
	t.Helper()

	old, n := reading, &atomic.Int64{}
	reading = func(ctx context.Context, text []byte) io.Reader {
		n.Add(1)

		return old(ctx, text)
	}

	t.Cleanup(func() { reading = old })

	return n
}

func openHandles(t *testing.T) int {
	t.Helper()

	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}

	return len(entries)
}

func symbols(t *testing.T, h *Handle, rel string) ([]lsp.Symbol, error) {
	t.Helper()

	return h.DocumentSymbols(context.Background(), filepath.Join(h.root, rel))
}

func names(syms []lsp.Symbol) string {
	var out []string
	for _, s := range syms {
		out = append(out, s.Name)
	}

	return strings.Join(out, " ")
}

func wantError(t *testing.T, err error, text string) {
	t.Helper()

	var own *Error
	if !errors.As(err, &own) || own.Error() != text {
		t.Errorf("err = %v, want the error %q of the index", err, text)
	}
}

func TestOutline(t *testing.T) {
	h := openHandle(t, map[string]string{"d/a.sh": "readonly V=1\nf() {\n  g() { :; }\n}\n"})

	got, err := symbols(t, h, "d/a.sh")

	want := []lsp.Symbol{
		{Name: "V", Kind: 13, SelChar: 9},
		{Name: "f", Kind: 12, Line: 1, EndLine: 3, SelLine: 1},
		{Name: "g", Kind: 12, Line: 2, EndLine: 2, SelLine: 2, SelChar: 2, Depth: 1},
	}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("symbols = %+v, %v; want %+v", got, err, want)
	}

	if git, _ := h.git.(*fakeGit); git.calls.Load() != 0 {
		t.Error("an outline asked git")
	}
}

func TestFilesThatHaveNoOutline(t *testing.T) {
	h := openHandle(t, map[string]string{
		"a.sh": "a", "broken.sh": "a\nif", "dir/x.sh": "a", "secret/x.sh": "a", "utf.sh": "a \xff", "empty.sh": "",
		"limit.sh": "f() { :; }\n" + strings.Repeat("#", nofollow.MaxSize-11), "large.sh": strings.Repeat("#", nofollow.MaxSize+1),
	})
	h.exclude = func(_ context.Context, rel string) bool { return strings.HasPrefix(rel, "secret/") }

	for link, to := range map[string]string{"link.sh": "a.sh", "way": "dir", "out.sh": "/etc/hosts", "gone.sh": "nowhere"} {
		if err := os.Symlink(to, filepath.Join(h.root, link)); err != nil {
			t.Fatal(err)
		}
	}

	if err := syscall.Mkfifo(filepath.Join(h.root, "pipe.sh"), 0o600); err != nil {
		t.Fatal(err)
	}

	for rel, text := range map[string]string{
		"broken.sh": "shell syntax error in broken.sh", "utf.sh": "shell syntax error in utf.sh",
		"link.sh": "", "way/x.sh": "", "out.sh": "", "gone.sh": "", "none.sh": "", "secret/x.sh": "", "large.sh": "", "pipe.sh": "", "../x.sh": "", "dir": "",
	} {
		if text == "" {
			text = "cannot read " + rel + " for the shell index"
		}

		finished := make(chan error, 1)

		go func() {
			_, err := symbols(t, h, rel)
			finished <- err
		}()

		select {
		case err := <-finished:
			wantError(t, err, text)
		case <-time.After(20 * time.Second):
			t.Fatalf("%s: no answer", rel)
		}
	}

	for rel, want := range map[string]string{"limit.sh": "f", "empty.sh": "", "a.sh": ""} {
		if got, err := symbols(t, h, rel); err != nil || names(got) != want {
			t.Errorf("%s: %q, %v; want %q", rel, names(got), err, want)
		}
	}

	for _, bad := range []string{filepath.Join(h.root, "none"), filepath.Join(h.root, "a.sh")} {
		_, err := symbols(t, h.x.Open(h.git, bad, nil), "a.sh")
		wantError(t, err, "cannot open the root for the shell index")
	}
}

func TestTheOutlineIsBounded(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": "a=1; b=1; c=1", "b.sh": "a"})

	lower(t, &symbolLimit, 3)

	if got, err := symbols(t, h, "a.sh"); err != nil || len(got) != 3 {
		t.Errorf("at the bound: %+v, %v", got, err)
	}

	symbolLimit = 2
	_, err := symbols(t, h, "a.sh")
	wantError(t, err, "more than 20000 symbols in a.sh")

	// Two files of one handle count together, the same one only once.
	lower(t, &factsLimit, h.cost)

	if _, err := symbols(t, h, "a.sh"); err == nil || h.cost != factsLimit {
		t.Errorf("the second outline: %v, the handle uses %d bytes, want %d", err, h.cost, factsLimit)
	}

	_, err = symbols(t, h, "b.sh")
	wantError(t, err, "the shell index needs more than 64 MiB")
}

func TestAnUnchangedFileIsReadOnce(t *testing.T) {
	settled(t)

	parses := countParses(t)
	first := openHandle(t, map[string]string{"a.sh": "f() { :; }", "broken.sh": "if"})
	x, git, root := first.x, first.git, first.root

	for range 3 {
		h := x.Open(git, root, nil)

		if got, err := symbols(t, h, "a.sh"); err != nil || names(got) != "f" {
			t.Fatalf("%+v, %v", got, err)
		}
	}

	if n := parses.Load(); n != 1 {
		t.Errorf("%d parses, want 1", n)
	}

	// A broken file is tried as Bash and as POSIX, once.
	for range 3 {
		_, err := symbols(t, x.Open(git, root, nil), "broken.sh")
		wantError(t, err, "shell syntax error in broken.sh")
	}

	if n := parses.Load(); n != 3 {
		t.Errorf("%d parses, want 3", n)
	}

	// What one handle may see says nothing about another one.
	secret := x.Open(git, root, func(_ context.Context, rel string) bool { return rel == "a.sh" })
	_, err := symbols(t, secret, "a.sh")
	wantError(t, err, "cannot read a.sh for the shell index")
}

func TestEveryChangeIsNoticed(t *testing.T) {
	path := func(h *Handle) string { return filepath.Join(h.root, "a.sh") }

	equalSize := func(t *testing.T, h *Handle) { t.Helper(); put(t, h.root, "a.sh", "g() { :; }") }

	for name, c := range map[string]struct {
		clock  time.Duration // of the index, against that of the file system
		change func(t *testing.T, h *Handle)
	}{
		"equal size": {time.Hour, equalSize},
		// The first change lies in the future of the index, and its facts are in the cache all the same.
		"the clock was set back": {-time.Hour, equalSize},
		"another file": {time.Hour, func(t *testing.T, h *Handle) {
			t.Helper()

			info, err := os.Stat(path(h))
			if err != nil {
				t.Fatal(err)
			}

			put(t, h.root, "b.sh", "g() { :; }")

			if err := errors.Join(os.Chtimes(filepath.Join(h.root, "b.sh"), info.ModTime(), info.ModTime()), os.Rename(filepath.Join(h.root, "b.sh"), path(h))); err != nil {
				t.Fatal(err)
			}
		}},
		"the old modification time": {time.Hour, func(t *testing.T, h *Handle) {
			t.Helper()

			info, err := os.Stat(path(h))
			if err != nil {
				t.Fatal(err)
			}

			put(t, h.root, "a.sh", "g() { :; }")

			if err := os.Chtimes(path(h), info.ModTime(), info.ModTime()); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			settled(t) // puts the clock back at the end

			now = func() time.Time { return time.Now().Add(c.clock) }

			h := openHandle(t, map[string]string{"a.sh": "f() { :; }"})

			if got, err := symbols(t, h, "a.sh"); err != nil || names(got) != "f" {
				t.Fatalf("%+v, %v", got, err)
			}

			if len(h.x.entries) != 1 {
				t.Fatal("the facts are not in the cache, so this shows nothing")
			}

			// A tick of the clock of the file system.
			time.Sleep(20 * time.Millisecond)
			c.change(t, h)

			if got, err := symbols(t, h, "a.sh"); err != nil || names(got) != "f" {
				t.Errorf("the same handle: %q, %v; want its first state", names(got), err)
			}

			if got, err := symbols(t, h.x.Open(h.git, h.root, nil), "a.sh"); err != nil || names(got) != "g" {
				t.Errorf("the next handle: %q, %v; want g", names(got), err)
			}

			// The new facts are in the place of the old ones.
			if e, _ := h.x.used.Front().Value.(*entry); len(h.x.entries) != 1 || h.x.used.Len() != 1 || h.x.cost != e.facts.cost {
				t.Errorf("%d and %d entries of %d bytes, the first one has %d; want one", len(h.x.entries), h.x.used.Len(), h.x.cost, e.facts.cost)
			}
		})
	}
}

// Within two seconds of the open a second change can have the same stamp. The clock of the index stands still at a
// time measured from the change, so a test that is held up sees the same.
func TestWhatChangedJustNowIsReadAgain(t *testing.T) {
	old := now
	t.Cleanup(func() { now = old })

	for name, c := range map[string]struct {
		clock  time.Duration // of the index, against the change of the file
		parses int64
	}{
		"just now":                  {0, 2},
		"a second ago":              {time.Second, 2},
		"two seconds ago":           {2 * time.Second, 2},
		"more than two seconds ago": {2*time.Second + 1, 1},
		"a second in the future":    {-time.Second, 2},
		"two seconds in the future": {-2 * time.Second, 2},
		"the clock was set back":    {-2*time.Second - 1, 1},
	} {
		parses := countParses(t)
		h := openHandle(t, map[string]string{"a.sh": "a"})
		path := filepath.Join(h.root, "a.sh")

		// A modification time in the future changes nothing.
		if err := os.Chtimes(path, time.Now(), time.Now().Add(24*time.Hour)); err != nil {
			t.Fatal(err)
		}

		var st syscall.Stat_t
		if err := syscall.Stat(path, &st); err != nil {
			t.Fatal(err)
		}

		now = func() time.Time { return time.Unix(st.Ctim.Unix()).Add(c.clock) }

		for range 2 {
			if _, err := symbols(t, h.x.Open(h.git, h.root, nil), "a.sh"); err != nil {
				t.Fatal(err)
			}
		}

		if n := parses.Load(); n != c.parses {
			t.Errorf("%s: %d parses, want %d", name, n, c.parses)
		}
	}
}

// The stamp is older than what is read, so the next handle reads the file again.
func TestAFileThatIsWrittenBeforeItsReadIsReadAgain(t *testing.T) {
	settled(t)

	h := openHandle(t, map[string]string{"a.sh": "f() { :; }"})

	time.Sleep(20 * time.Millisecond)

	clock, asked := now, 0
	now = func() time.Time {
		if asked++; asked == 2 { // between Fstat and the read
			put(t, h.root, "a.sh", "g() { :; }")
		}

		return clock()
	}

	if got, err := symbols(t, h, "a.sh"); err != nil || names(got) != "g" {
		t.Fatalf("%q, %v", names(got), err)
	}

	parses := countParses(t)

	if got, err := symbols(t, h.x.Open(h.git, h.root, nil), "a.sh"); err != nil || names(got) != "g" || parses.Load() != 1 {
		t.Errorf("%q, %v after %d parses; want g after one", names(got), err, parses.Load())
	}
}

func TestTheLongestUnusedFactsGoFirst(t *testing.T) {
	settled(t)

	h := openHandle(t, map[string]string{"a.sh": "a", "b.sh": "b", "c.sh": "c"})
	read := func(rel string) {
		if _, err := symbols(t, h.x.Open(h.git, h.root, nil), rel); err != nil {
			t.Fatal(err)
		}
	}

	read("a.sh")
	lower(t, &cacheLimit, 2*h.x.cost)

	read("b.sh")
	read("a.sh")
	read("c.sh")

	parses := countParses(t)

	read("a.sh")
	read("c.sh")

	if n := parses.Load(); n != 0 || h.x.cost != cacheLimit || len(h.x.entries) != 2 || h.x.used.Len() != 2 {
		t.Errorf("%d parses for what was used last; %d bytes in %d entries", n, h.x.cost, len(h.x.entries))
	}

	read("b.sh")

	if n := parses.Load(); n != 1 {
		t.Errorf("%d parses, want one for b.sh", n)
	}
}

// held returns how many facts the cache holds.
func (x *Index) held() int {
	x.mu.Lock()
	defer x.mu.Unlock()

	return len(x.entries)
}

// forget lets the last use of all facts lie as long ago as an unused one may stay.
func (x *Index) forget() {
	x.mu.Lock()
	defer x.mu.Unlock()

	for at := x.used.Front(); at != nil; at = at.Next() {
		at.Value.(*entry).last = time.Now().Add(-idleTime)
	}
}

func TestUnusedFactsAreDropped(t *testing.T) {
	settled(t)

	files := map[string]string{"kept.sh": "a"}
	for i := range 2500 {
		files[fmt.Sprintf("%04d.sh", i)] = ""
	}

	h := openHandle(t, files)
	read := func(rel string) {
		if _, err := symbols(t, h.x.Open(h.git, h.root, nil), rel); err != nil {
			t.Fatal(err)
		}
	}

	for rel := range files {
		read(rel)
	}

	parses := countParses(t)

	// Only its use keeps kept.sh.
	h.x.forget()
	read("kept.sh")
	h.x.sweep()

	if n := h.x.held(); n != 1 || h.x.timer == nil {
		t.Errorf("%d entries are left, the timer is %v; want one, and a timer for it", n, h.x.timer)
	}

	read("kept.sh")

	if n := parses.Load(); n != 0 {
		t.Errorf("a file in use was dropped: %d parses", n)
	}

	h.x.forget()
	h.x.sweep()

	if h.x.held() != 0 || h.x.cost != 0 || h.x.timer != nil {
		t.Errorf("an empty cache has %d entries, counts %d bytes and has the timer %v", h.x.held(), h.x.cost, h.x.timer)
	}
}

// Nobody calls sweep but the timer, which the first facts arm and which arms itself for the next ones. However
// long the test is held up, that only makes it easier.
func TestTheTimerDropsUnusedFacts(t *testing.T) {
	settled(t)

	old := idleTime
	idleTime = 50 * time.Millisecond

	t.Cleanup(func() { idleTime = old })

	h := openHandle(t, map[string]string{"a.sh": "a", "b.sh": "b"})

	// The second round needs a timer again after the cache was empty.
	for range 2 {
		for _, rel := range []string{"a.sh", "b.sh"} {
			if _, err := symbols(t, h.x.Open(h.git, h.root, nil), rel); err != nil {
				t.Fatal(err)
			}

			time.Sleep(20 * time.Millisecond) // so that the timer comes for a.sh and finds b.sh in use
		}

		for end := time.Now().Add(20 * time.Second); h.x.held() > 0; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%d entries stay", h.x.held())
			}
		}
	}
}

func fill(t *testing.T, place chan struct{}) (empty func()) {
	t.Helper()

	for range cap(place) {
		place <- struct{}{}
	}

	return sync.OnceFunc(func() {
		for range cap(place) {
			<-place
		}
	})
}

func TestTheWaitForAPlaceEndsWithTheContext(t *testing.T) {
	big := strings.Repeat("a\n", largeFile/2+1)

	for name, c := range map[string]struct {
		place chan struct{}
		text  string
	}{"a place": {places, "a"}, "the large place": {large, big}} {
		h := openHandle(t, map[string]string{"a.sh": c.text})
		before := openHandles(t)
		empty := fill(t, c.place)

		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)

		if _, err := h.DocumentSymbols(ctx, filepath.Join(h.root, "a.sh")); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s: %v, want the deadline", name, err)
		}

		cancel()
		empty()

		if len(places)+len(large) != 0 || openHandles(t) != before {
			t.Errorf("%s: %d places are taken, %d handles are open, before %d", name, len(places)+len(large), openHandles(t), before)
		}

		if _, err := symbols(t, h, "a.sh"); err != nil {
			t.Errorf("%s: the next call: %v", name, err)
		}
	}
}

// Both find the file changed while no place is free; the second one takes what the first one parsed.
func TestAFileIsParsedOnceForTwoThatWait(t *testing.T) {
	settled(t)

	parses := countParses(t)
	h := openHandle(t, map[string]string{"a.sh": "f() { :; }"})
	empty := fill(t, places)

	t.Cleanup(empty)

	// The second place stays taken, so that they go one after the other.
	var wg sync.WaitGroup

	for range 2 {
		wg.Go(func() {
			if got, err := symbols(t, h.x.Open(h.git, h.root, nil), "a.sh"); err != nil || names(got) != "f" {
				t.Errorf("%q, %v", names(got), err)
			}
		})
	}

	time.Sleep(100 * time.Millisecond)

	<-places

	wg.Wait()

	places <- struct{}{}

	if n := parses.Load(); n != 1 {
		t.Errorf("%d parses, want 1", n)
	}
}

func TestAContextThatIsOverGivesItsErrorOnly(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": strings.Repeat("a=1; b\n", 700), "broken.sh": "if"})

	// Exclude says yes to everything once the context is over.
	h.exclude = func(ctx context.Context, _ string) bool { return ctx.Err() != nil }

	for looks := 0; ; looks++ {
		fresh := h.x.Open(h.git, h.root, h.exclude)

		got, err := fresh.DocumentSymbols(countdownFrom(looks), filepath.Join(h.root, "a.sh"))
		if err == nil {
			if len(got) != 1 || looks < 10 {
				t.Errorf("%d symbols after %d looks", len(got), looks)
			}

			break
		}

		var own *Error
		if got != nil || !errors.Is(err, context.Canceled) || errors.As(err, &own) {
			t.Fatalf("after %d looks: %d symbols, %v; want the error of the context only", looks, len(got), err)
		}
	}

	over, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := h.DocumentSymbols(over, filepath.Join(h.root, "broken.sh")); !errors.Is(err, context.Canceled) {
		t.Errorf("a broken file: %v, want the error of the context", err)
	}
}

func TestNoHandleLeftIsNamed(t *testing.T) {
	h := openHandle(t, map[string]string{"d/a.sh": "a"})
	before := openHandles(t)

	open := nofollow.Openat
	t.Cleanup(func() { nofollow.Openat = open })

	for failing := range 2 {
		n := 0
		nofollow.Openat = func(at int, name string, flags int, mode uint32) (int, error) {
			if n++; n == failing+1 {
				return -1, syscall.EMFILE
			}

			return open(at, name, flags, mode)
		}

		_, err := symbols(t, h, "d/a.sh")
		wantError(t, err, syscall.EMFILE.Error())

		if after := openHandles(t); after != before {
			t.Errorf("%d open handles, before %d", after, before)
		}
	}
}

// logged returns what the log holds at the end of the test function f.
func logged(t *testing.T, f func()) string {
	t.Helper()

	var out bytes.Buffer

	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)

	f()

	return out.String()
}

type badReader struct{}

func (badReader) Read([]byte) (int, error) { panic("the source text") }

func TestAPanicFailsTheOutlineAndNothingElse(t *testing.T) {
	settled(t)

	h := openHandle(t, map[string]string{"a.sh": "f() { :; }"})
	before := openHandles(t)

	old := reading
	t.Cleanup(func() { reading = old })

	for name, bad := range map[string]func() *Handle{
		"exclude": func() *Handle {
			return h.x.Open(h.git, h.root, func(context.Context, string) bool { panic("the source text") })
		},
		"reader": func() *Handle {
			reading = func(context.Context, []byte) io.Reader { return badReader{} }

			return h.x.Open(h.git, h.root, nil)
		},
	} {
		text := logged(t, func() {
			_, err := symbols(t, bad(), "a.sh")
			wantError(t, err, "internal error of the shell index")
		})

		reading = old

		if !strings.Contains(text, "goroutine ") || strings.Contains(text, "the source text") {
			t.Errorf("%s: the log is %q; want the stack and not the value", name, text)
		}

		if len(places) != 0 || openHandles(t) != before || len(h.x.entries) != 0 {
			t.Errorf("%s: %d places taken, %d handles open, before %d; %d entries stored", name, len(places), openHandles(t), before, len(h.x.entries))
		}
	}

	if got, err := symbols(t, h, "a.sh"); err != nil || names(got) != "f" {
		t.Errorf("the next outline: %q, %v", names(got), err)
	}
}

// A path has up to 4,096 bytes, four times what the estimate has for an empty file.
func TestThePathOfAFileCounts(t *testing.T) {
	settled(t)

	long := strings.Repeat(strings.Repeat("d", 200)+"/", 10) + "a.sh"
	h := openHandle(t, map[string]string{"a.sh": "", long: "", "broken.sh": "if"})

	for rel, want := range map[string]int{"a.sh": fileCost + 4, long: fileCost + len(long), "broken.sh": fileCost + 9} {
		before := h.x.cost
		_, _ = symbols(t, h, rel)

		if got := h.x.cost - before; got != want {
			t.Errorf("%.20s counts %d bytes, want %d", rel, got, want)
		}
	}
}
