package search

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gittest"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
)

var s = Searcher{Git: projcfg.ExecGit{Bin: "git"}}

// fixture builds a git repository with a few files and returns its path.
func fixture(t *testing.T, files map[string]string) string {
	t.Helper()
	gittest.Isolate(t)

	dir := gittest.Repo(t)
	for name, content := range files {
		put(t, dir, name, content)
	}

	return dir
}

func paths(hits []Hit) []string {
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = h.Path + ":" + strconv.Itoa(h.Line)
	}

	return out
}

func TestLiteralSearchReturnsSortedRelativeHits(t *testing.T) {
	root := fixture(t, map[string]string{
		"b.go":     "package b\nfunc Run() {}\n",
		"a.go":     "package a\n\nfunc Run() {}\nvar x = Run\n",
		"sub/c.go": "// Run (not a regex: a.b*)\n",
	})

	res, err := s.Search(context.Background(), Query{Root: root, Pattern: "Run", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}

	want := []string{"a.go:3", "a.go:4", "b.go:2", "sub/c.go:1"}
	if got := paths(res.Hits); !slices.Equal(got, want) || res.Total != 4 || res.Truncated {
		t.Errorf("hits %v total %d truncated %v; want %v, 4, false", got, res.Total, res.Truncated, want)
	}
}

func TestPatternIsLiteralNotRegex(t *testing.T) {
	root := fixture(t, map[string]string{"a.txt": "a.b*\naxbbb\n"})

	res, err := s.Search(context.Background(), Query{Root: root, Pattern: "a.b*", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}

	if got := paths(res.Hits); !slices.Equal(got, []string{"a.txt:1"}) {
		t.Errorf("hits = %v, want only the literal line", got)
	}
}

func TestWordMatchSkipsSubstrings(t *testing.T) {
	root := fixture(t, map[string]string{"a.go": "Run()\nRunner()\nre.Run\nprerun\n"})

	res, err := s.Search(context.Background(), Query{Root: root, Pattern: "Run", Word: true, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}

	if got := paths(res.Hits); !slices.Equal(got, []string{"a.go:1", "a.go:3"}) {
		t.Errorf("hits = %v", got)
	}
}

func TestSmartCase(t *testing.T) {
	root := fixture(t, map[string]string{"a.txt": "Foo\nfoo\n"})

	lower, _ := s.Search(context.Background(), Query{Root: root, Pattern: "foo", Limit: 10})
	if lower.Total != 2 {
		t.Errorf("lowercase pattern matched %d lines, want 2", lower.Total)
	}

	upper, _ := s.Search(context.Background(), Query{Root: root, Pattern: "Foo", Limit: 10})
	if upper.Total != 1 {
		t.Errorf("mixed-case pattern matched %d lines, want 1", upper.Total)
	}
}

func TestGlobsNarrowTheSearch(t *testing.T) {
	root := fixture(t, map[string]string{"a.go": "x\n", "a.ts": "x\n", "pkg/b.go": "x\n"})

	res, err := s.Search(context.Background(), Query{Root: root, Pattern: "x", Globs: []string{"*.go"}, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}

	if got := paths(res.Hits); !slices.Equal(got, []string{"a.go:1", "pkg/b.go:1"}) {
		t.Errorf("hits = %v", got)
	}

	res, _ = s.Search(context.Background(), Query{Root: root, Pattern: "x", Globs: []string{"pkg/**"}, Limit: 10})
	if got := paths(res.Hits); !slices.Equal(got, []string{"pkg/b.go:1"}) {
		t.Errorf("directory glob: hits = %v", got)
	}
}

func TestLimitTruncatesButCountsAll(t *testing.T) {
	root := fixture(t, map[string]string{"a.txt": "x\nx\nx\nx\nx\n"})

	res, err := s.Search(context.Background(), Query{Root: root, Pattern: "x", Limit: 2})
	if err != nil {
		t.Fatal(err)
	}

	if len(res.Hits) != 2 || res.Total != 5 || !res.Truncated {
		t.Errorf("hits %d total %d truncated %v; want 2, 5, true", len(res.Hits), res.Total, res.Truncated)
	}
}

func TestNoMatchIsNotAnError(t *testing.T) {
	root := fixture(t, map[string]string{"a.txt": "hello\n"})

	res, err := s.Search(context.Background(), Query{Root: root, Pattern: "absent", Limit: 10})
	if err != nil || len(res.Hits) != 0 || res.Total != 0 {
		t.Errorf("result %+v, error %v; want empty and no error", res, err)
	}
}

func TestGitignoreAndSymlinksStayInside(t *testing.T) {
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("needle\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	root := fixture(t, map[string]string{".gitignore": "ignored.txt\n", "ignored.txt": "needle\n", "kept.txt": "needle\n"})

	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}

	res, err := s.Search(context.Background(), Query{Root: root, Pattern: "needle", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}

	if got := paths(res.Hits); !slices.Equal(got, []string{"kept.txt:1"}) {
		t.Errorf("hits = %v, want only kept.txt:1 (no ignored file, nothing behind the symlink)", got)
	}
}

func TestPatternBeginningWithADashIsNotAFlag(t *testing.T) {
	root := fixture(t, map[string]string{"a.txt": "--version\n"})

	res, err := s.Search(context.Background(), Query{Root: root, Pattern: "--version", Limit: 10})
	if err != nil || res.Total != 1 {
		t.Errorf("result %+v, error %v; want one hit", res, err)
	}
}

func TestCancelledContextIsAnError(t *testing.T) {
	root := fixture(t, map[string]string{"a.txt": "x\n"})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := s.Search(ctx, Query{Root: root, Pattern: "x", Limit: 1}); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

func TestDeadlineIsReported(t *testing.T) {
	root := fixture(t, map[string]string{"a.txt": "x\n"})

	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()

	time.Sleep(time.Millisecond)

	if _, err := s.Search(ctx, Query{Root: root, Pattern: "x", Limit: 1}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want context.DeadlineExceeded", err)
	}
}

func TestScanStopsAtTheLimit(t *testing.T) {
	root := fixture(t, map[string]string{"big.txt": strings.Repeat("x\n", maxScan+1000)})

	res, err := s.Search(context.Background(), Query{Root: root, Pattern: "x", Limit: 3})
	if err != nil {
		t.Fatal(err)
	}

	if len(res.Hits) != 3 || res.Total != maxScan || !res.Truncated {
		t.Errorf("hits %d total %d truncated %v; want 3, %d, true", len(res.Hits), res.Total, res.Truncated, maxScan)
	}
}

// A file that cannot be read is skipped, the others count.
func TestUnreadableFileDoesNotFailASearch(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}

	root := fixture(t, map[string]string{"a.txt": "hello\n", "b.txt": "secret\n"})
	if err := os.Chmod(filepath.Join(root, "b.txt"), 0); err != nil {
		t.Fatal(err)
	}

	res, err := s.Search(context.Background(), Query{Root: root, Pattern: "nowhere", Limit: 10})
	if err != nil || res.Total != 0 {
		t.Errorf("no match: res = %+v, err = %v; want an empty result", res, err)
	}

	res, err = s.Search(context.Background(), Query{Root: root, Pattern: "hello", Limit: 10})
	if err != nil || !slices.Equal(paths(res.Hits), []string{"a.txt:1"}) {
		t.Errorf("match: res = %+v, err = %v; want a.txt:1", res, err)
	}
}

func TestSkippedFilesTakeNoPlaceOfTheLimit(t *testing.T) {
	root := fixture(t, map[string]string{"a_test.go": "Run\nRun\nRun\n", "z.go": "Run\n"})

	got, err := s.Search(context.Background(), Query{Root: root, Pattern: "Run", Limit: 1, Skip: func(rel string) bool { return rel == "a_test.go" }})
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(paths(got.Hits), []string{"z.go:1"}) || got.Total != 4 || got.Skipped != 3 || got.Truncated {
		t.Errorf("result = %+v", got)
	}
}

// fakeGit lists what a test says and counts the calls.
type fakeGit struct {
	files, repos []string
	err          error
	wait         bool // until the context is over
	dirs         []string
}

func (f *fakeGit) Listing(ctx context.Context, dir string) (files, repos []string, err error) {
	f.dirs = append(f.dirs, dir)

	if f.wait {
		<-ctx.Done()

		return nil, nil, ctx.Err()
	}

	return f.files, f.repos, f.err
}

// manyFiles writes n files with the given number of matching lines and returns a Searcher that lists them.
func manyFiles(t *testing.T, n, lines int) (root string, searcher Searcher) {
	t.Helper()

	root = t.TempDir()
	git := &fakeGit{}

	for i := range n {
		name := fmt.Sprintf("f%04d.txt", i)
		put(t, root, name, strings.Repeat("needle\n", lines))
		git.files = append(git.files, name)
	}

	return root, Searcher{Git: git}
}

func TestRefusedQueries(t *testing.T) {
	root := t.TempDir()
	searcher := Searcher{Git: &fakeGit{}}

	for name, q := range map[string]Query{
		"empty pattern": {Root: root},
		"line break":    {Root: root, Pattern: "a\nb"},
		"NUL byte":      {Root: root, Pattern: "a\x00b"},
		"relative root": {Root: "relative", Pattern: "x"},
		"missing root":  {Root: filepath.Join(root, "none"), Pattern: "x"},
		"invalid glob":  {Root: root, Pattern: "x", Globs: []string{"src/{a"}},
	} {
		q.Limit = 1

		if res, err := searcher.Search(context.Background(), q); err == nil || !reflect.DeepEqual(res, Result{}) {
			t.Errorf("%s: %+v, %v; want an error and an empty result", name, res, err)
		} else if name == "invalid glob" && !strings.Contains(err.Error(), `"src/{a"`) {
			t.Errorf("%s: %v, want the glob in it", name, err)
		}
	}
}

func TestOneGitCallForTheRoot(t *testing.T) {
	root := t.TempDir()
	put(t, root, "a.txt", "needle\n")
	put(t, root, "sub/.git", "gitdir: x\n")
	put(t, root, "sub/b.txt", "needle\n")
	put(t, root, "sub/inner/.git", "gitdir: x\n")
	put(t, root, "sub/inner/c.txt", "needle\n")

	git := &fakeGit{files: []string{"a.txt"}, repos: []string{"sub"}}

	res, err := Searcher{Git: git}.Search(context.Background(), Query{Root: root, Pattern: "needle", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}

	if want := []string{"a.txt:1", "sub/b.txt:1", "sub/inner/c.txt:1"}; !slices.Equal(paths(res.Hits), want) || !slices.Equal(git.dirs, []string{root}) {
		t.Errorf("hits %q after the calls %q; want %q and one call for the root", paths(res.Hits), git.dirs, want)
	}
}

func TestAFailingGitFailsTheSearch(t *testing.T) {
	broken := errors.New("git ls-files: exit status 128: fatal: broken")

	res, err := Searcher{Git: &fakeGit{files: []string{"a"}, err: broken}}.Search(context.Background(), Query{Root: t.TempDir(), Pattern: "x", Limit: 1})
	if err == nil || err.Error() != broken.Error() || !reflect.DeepEqual(res, Result{}) {
		t.Errorf("%+v, %v; want the error of git as it is", res, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	if _, err := (Searcher{Git: &fakeGit{wait: true}}).Search(ctx, Query{Root: t.TempDir(), Pattern: "x", Limit: 1}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want the deadline", err)
	}
}

// Other searches may hold every place; the wait for one must end with the context.
func TestTheWaitForAPlaceEndsWithTheContext(t *testing.T) {
	root, searcher := manyFiles(t, 1, 1)

	for range cap(places) {
		places <- struct{}{}
	}

	defer func() {
		for range cap(places) {
			<-places
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	done := make(chan error, 1)

	go func() {
		_, err := searcher.Search(ctx, Query{Root: root, Pattern: "needle", Limit: 1})
		done <- err
	}()

	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err = %v, want the deadline", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the search waits for a place although its context is over")
	}
}

func TestAContextThatEndsDuringTheScanGivesNoPartOfAResult(t *testing.T) {
	root, searcher := manyFiles(t, 100, 1)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var calls atomic.Int32

	res, err := searcher.Search(ctx, Query{Root: root, Pattern: "needle", Limit: 1000, Exclude: func(string) bool {
		if calls.Add(1) == 40 {
			cancel()
		}

		return false
	}})
	if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(res, Result{}) {
		t.Errorf("%+v, %v; want the error of the context and nothing else", res, err)
	}

	if n := calls.Load(); n >= 100 {
		t.Errorf("the scan went on to the end: %d calls of Exclude", n)
	}
}

// openHandles counts the open file descriptors of this process.
func openHandles(t *testing.T) int {
	t.Helper()

	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}

	return len(entries)
}

func TestAPanicFailsTheSearchAndNothingElse(t *testing.T) {
	var logged bytes.Buffer

	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	root := t.TempDir()
	put(t, root, "a.txt", "needle\n")
	put(t, root, "d/b.txt", "needle\n")
	put(t, root, "sub/c.txt", "needle\n")

	searcher := Searcher{Git: &fakeGit{files: []string{"a.txt", "d/b.txt"}, repos: []string{"sub"}}}
	q := Query{Root: root, Pattern: "needle", Limit: 10}

	search := func() []string {
		res, err := searcher.Search(context.Background(), q)
		if err != nil {
			t.Fatalf("a search without a panic: %v", err)
		}

		return paths(res.Hits)
	}

	want := []string{"a.txt:1", "d/b.txt:1", "sub/c.txt:1"}
	if got := search(); !slices.Equal(got, want) {
		t.Fatalf("hits = %q, want %q", got, want)
	}

	handles := openHandles(t)

	// "sub" is asked in the walk, "a.txt" and the directory "d" in a worker.
	for _, name := range []string{"sub", "a.txt", "d"} {
		logged.Reset()

		bad := q
		bad.Exclude = func(rel string) bool {
			if rel == name {
				panic("boom")
			}

			return false
		}

		res, err := searcher.Search(context.Background(), bad)
		if err == nil || !reflect.DeepEqual(res, Result{}) {
			t.Errorf("%s: %+v, %v; want an error", name, res, err)
		}

		if text := logged.String(); !strings.Contains(text, "boom") || !strings.Contains(text, "goroutine ") {
			t.Errorf("%s: the log has no panic with its stack: %q", name, text)
		}

		if n := openHandles(t); n != handles || len(places) != 0 {
			t.Errorf("%s: %d open handles, before %d; %d places taken", name, n, handles, len(places))
		}

		if got := search(); !slices.Equal(got, want) {
			t.Errorf("%s: the next search finds %q, want %q", name, got, want)
		}
	}
}

func TestEveryHandleIsClosed(t *testing.T) {
	root := t.TempDir()
	git := &fakeGit{repos: []string{"sub"}}

	for i := range 40 {
		name := fmt.Sprintf("d%02d/deep/a.txt", i)
		put(t, root, name, "needle\n")
		put(t, root, "sub/"+name, "needle\n")

		git.files = append(git.files, name, fmt.Sprintf("d%02d/missing.txt", i))
	}

	q := Query{Root: root, Pattern: "needle", Limit: 100}

	before := openHandles(t)

	res, err := Searcher{Git: git}.Search(context.Background(), q)
	if err != nil || res.Total != 80 {
		t.Fatalf("%+v, %v; want 80 hits", res, err)
	}

	if after := openHandles(t); after != before {
		t.Errorf("%d open handles, before the search %d", after, before)
	}
}

func TestTheNumberOfWorkersChangesNothing(t *testing.T) {
	root, searcher := manyFiles(t, 400, 20) // 8000 matches
	q := Query{Root: root, Pattern: "needle", Limit: 30, Skip: func(rel string) bool { return rel < "f0002" }}

	old := runtime.GOMAXPROCS(1)
	one, err := searcher.Search(context.Background(), q)

	runtime.GOMAXPROCS(max(old, 8))
	defer runtime.GOMAXPROCS(old)

	if err != nil {
		t.Fatal(err)
	}

	if one.Total != maxScan || len(one.Hits) != 30 || one.Skipped != 40 || one.Hits[0] != (Hit{Path: "f0002.txt", Line: 1}) {
		t.Fatalf("one worker: total %d, %d hits, skipped %d, first %+v", one.Total, len(one.Hits), one.Skipped, one.Hits[0])
	}

	for range 20 {
		if many, err := searcher.Search(context.Background(), q); err != nil || !reflect.DeepEqual(many, one) {
			t.Fatalf("many workers: total %d, skipped %d, %v; want the result of one", many.Total, many.Skipped, err)
		}
	}
}

func TestTheScanLimitInTheMiddleOfAGroup(t *testing.T) {
	root, searcher := manyFiles(t, 40, 300) // the 5000th match is line 200 of the 17th file

	res, err := searcher.Search(context.Background(), Query{Root: root, Pattern: "needle", Limit: 10_000})
	if err != nil {
		t.Fatal(err)
	}

	if last := res.Hits[len(res.Hits)-1]; res.Total != 5000 || len(res.Hits) != 5000 || last != (Hit{Path: "f0016.txt", Line: 200}) || res.Truncated {
		t.Errorf("total %d, %d hits, last %+v, truncated %v", res.Total, len(res.Hits), last, res.Truncated)
	}
}

func TestLimitSkipAndTruncated(t *testing.T) {
	root, searcher := manyFiles(t, 4, 3)
	first := func(rel string) bool { return rel == "f0000.txt" }
	all := func(string) bool { return true }

	for name, c := range map[string]struct {
		limit     int
		skip      func(string) bool
		hits      int
		skipped   int
		truncated bool
	}{
		"room for all":         {12, nil, 12, 0, false},
		"one too many":         {11, nil, 11, 0, true},
		"skipped take no room": {9, first, 9, 3, false},
		"skipped and too many": {8, first, 8, 3, true},
		"everything skipped":   {1, all, 0, 12, false},
	} {
		res, err := searcher.Search(context.Background(), Query{Root: root, Pattern: "needle", Limit: c.limit, Skip: c.skip})
		if err != nil || res.Total != 12 || len(res.Hits) != c.hits || res.Skipped != c.skipped || res.Truncated != c.truncated {
			t.Errorf("%s: total %d, %d hits, skipped %d, truncated %v, %v", name, res.Total, len(res.Hits), res.Skipped, res.Truncated, err)
		}
	}

	// Behind skipped matches there may be hits that were never read. The limit is above the total, so
	// only the skipped matches can set Truncated.
	root, searcher = manyFiles(t, 2, maxScan)

	res, err := searcher.Search(context.Background(), Query{Root: root, Pattern: "needle", Limit: 10_000, Skip: first})
	if err != nil || res.Total != maxScan || res.Skipped != maxScan || len(res.Hits) != 0 || !res.Truncated {
		t.Errorf("at the scan limit: total %d, skipped %d, truncated %v, %v", res.Total, res.Skipped, res.Truncated, err)
	}
}

func TestNoGroupIsHandedOutBehindTheScanLimit(t *testing.T) {
	root, searcher := manyFiles(t, 64, maxScan)

	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))

	var asked atomic.Int32

	res, err := searcher.Search(context.Background(), Query{Root: root, Pattern: "needle", Limit: 1, Exclude: func(string) bool {
		asked.Add(1)

		return false
	}})

	// The first file, which ends its group too, and the ignore files of the root.
	if n := asked.Load(); err != nil || res.Total != maxScan || n != 1+2 {
		t.Errorf("total %d, %v; Exclude was asked %d times, want 3", res.Total, err, n)
	}
}
