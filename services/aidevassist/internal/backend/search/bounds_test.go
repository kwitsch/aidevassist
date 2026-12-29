package search

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/nofollow"
)

// The search runs in the daemon, where nothing ends it from outside: the content of a repository must
// neither hold it beyond its context nor fill the memory.

const tooManyRules = "the ignore files hold too many rules"

// countdown is a context that is over after a number of looks at it.
type countdown struct {
	context.Context

	left atomic.Int64
}

func countdownFrom(looks int) *countdown {
	c := &countdown{Context: context.Background()}
	c.left.Store(int64(looks))

	return c
}

func (c *countdown) Err() error {
	if c.left.Add(-1) < 0 {
		return context.Canceled
	}

	return nil
}

// endingTree is a tree that knows the state of its root and whose context is over after some looks at it.
func endingTree(t *testing.T, root *os.File, looks int) *tree {
	t.Helper()

	tr := testTree(t, root, scope{}, nil)
	if root != nil {
		tr.folder(".")
	}

	tr.ctx = countdownFrom(looks)

	return tr
}

// deadline ends the whole run when the test takes too long: a search that does not end cannot be stopped.
func deadline(t *testing.T) {
	t.Helper()

	timer := time.AfterFunc(20*time.Second, func() { panic(t.Name() + " takes too long") })
	t.Cleanup(func() { timer.Stop() })
}

func lower(t *testing.T, limit *int, to int) {
	t.Helper()

	old := *limit
	*limit = to

	t.Cleanup(func() { *limit = old })
}

// rules returns n different rules of 4 bytes.
func rules(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "r%03d\n", i)
	}

	return b.String()
}

func TestTheRulesOfASearchAreBounded(t *testing.T) {
	deadline(t)

	lower(t, &ruleLimit, 100)
	lower(t, &ruleBytes, 1000)

	// ignored puts an ignore file with rules and a file beside it into every directory.
	ignored := func(text string, dirs ...string) map[string]string {
		files := map[string]string{}
		for _, dir := range dirs {
			files[path.Join(dir, ".ignore")] = text
			files[path.Join(dir, "a.txt")] = needle
		}

		return files
	}

	chain, siblings := []string{"sub"}, []string{}
	for i := range 4 {
		chain = append(chain, path.Join(chain[i], "d"))
	}

	for i := range 5 {
		siblings = append(siblings, fmt.Sprintf("sub/d%d", i))
	}

	line := strings.Repeat("x", 100) + "\n"

	for name, c := range map[string]struct {
		files map[string]string
		fits  bool
	}{
		"one file":                {ignored(rules(101), "sub"), false},
		"one file, at the bound":  {ignored("# comment\n\n!\n"+rules(100)+"  \n", "sub"), true},
		"bytes":                   {ignored(strings.Repeat(line, 10)+"x\n", "sub"), false},
		"bytes, at the bound":     {ignored(strings.Repeat(line, 10), "sub"), true},
		"a chain":                 {ignored(rules(21), chain...), false},
		"a chain, at the bound":   {ignored(rules(20), chain...), true},
		"siblings":                {ignored(rules(21), siblings...), false},
		"siblings, at the bound":  {ignored(rules(20), siblings...), true},
		"invalid lines count too": {ignored(strings.Repeat("{x\n", 101), "sub"), false},
	} {
		root, listed := t.TempDir(), &fakeGit{}

		for file, content := range c.files {
			put(t, root, file, content)
			listed.files = append(listed.files, file)
		}

		for how, git := range map[string]*fakeGit{"listed": listed, "walked": {repos: []string{"sub"}}} {
			res, err := Searcher{Git: git}.Search(context.Background(), Query{Root: root, Pattern: "needle", Limit: 10})

			switch {
			case c.fits && (err != nil || res.Total != len(c.files)/2):
				t.Errorf("%s, %s: %d hits, %v; want %d", name, how, res.Total, err, len(c.files)/2)
			case !c.fits && (err == nil || err.Error() != tooManyRules || !reflect.DeepEqual(res, Result{})):
				t.Errorf("%s, %s: %+v, %v; want %q", name, how, res, err, tooManyRules)
			}
		}
	}
}

func TestNothingIsCompiledBeyondTheBound(t *testing.T) {
	deadline(t)

	tr := testTree(t, nil, scope{}, nil)

	if globs := tr.parseIgnore([]byte(strings.Repeat("a\n", 60_000))); len(globs) != 0 {
		t.Errorf("%d rules, want none", len(globs))
	}

	if err := tr.failure(); err == nil || err.Error() != tooManyRules || tr.rules != 20_000 {
		t.Errorf("%d rules compiled, %v; want 20000 and %q", tr.rules, err, tooManyRules)
	}

	// The next ignore file does not start again.
	if globs := tr.parseIgnore([]byte("a\n")); len(globs) != 0 {
		t.Errorf("%d rules after the end of the search", len(globs))
	}
}

func TestReadingRulesEndsWithTheContext(t *testing.T) {
	deadline(t)

	for name, text := range map[string]string{
		"rules": strings.Repeat("a\n", 2000), "comments": strings.Repeat("#\n", 2000) + "a\n", "empty lines": strings.Repeat("\n", 2000) + "a\n",
	} {
		tr := endingTree(t, nil, 5)

		if globs := tr.parseIgnore([]byte(text)); len(globs) != 0 || !errors.Is(tr.failure(), context.Canceled) {
			t.Errorf("%s: %d rules, %v; want none and the error of the context", name, len(globs), tr.failure())
		}
	}
}

func TestMatchingEndsWithTheContext(t *testing.T) {
	deadline(t)

	text := "a.txt\n" + rules(10) // the first rule decides and is looked at last

	globs := ignoreGlobs(t, text)
	if g := last(context.Background(), globs, "a.txt", false); g == nil {
		t.Fatal("no rule for a.txt")
	}

	if g := last(countdownFrom(5), globs, "a.txt", false); g != nil {
		t.Error("the rules were matched to the end although the context is over")
	}

	// Rules that were not matched to the end never allow a file or a directory.
	dir := t.TempDir()
	put(t, dir, ".ignore", text)

	root := mustRoot(t, dir)

	for looks := range 40 {
		if endingTree(t, root, looks).selects("a.txt") {
			t.Fatalf("the file is selected when the context ends after %d looks", looks)
		}

		if !endingTree(t, root, looks).folder("a.txt").out {
			t.Fatalf("the directory is not out when the context ends after %d looks", looks)
		}
	}
}

func TestTheListOfNamesEndsWithTheContext(t *testing.T) {
	deadline(t)

	names := make([]string, 50_000)
	for i := range names {
		names[i] = fmt.Sprintf("%06d", i*7919%len(names))
	}

	if got := cleanNames(countdownFrom(3), names); got != nil {
		t.Errorf("cleanNames: %d names, want none", len(got))
	}

	if _, err := inOrder(countdownFrom(3), slices.Clone(names)); !errors.Is(err, context.Canceled) {
		t.Errorf("inOrder: %v, want the error of the context", err)
	}

	// One look for each name, then the sort.
	if got, err := endingTree(t, nil, len(names)+6).names(names, nil); !errors.Is(err, context.Canceled) || got != nil {
		t.Errorf("names: %d, %v; want none and the error of the context", len(got), err)
	}
}

func TestTheBytesOfNamesAreBounded(t *testing.T) {
	deadline(t)

	dir := t.TempDir()
	for _, name := range []string{"one/a", "one/b", "two/a", "two/d/b"} {
		put(t, dir, name, "x") // with two/d 27 bytes
	}

	repos := []string{"one", "two"}

	lower(t, &nameLimit, 27)
	wantWalked(t, dir, nil, repos, "one/a", "one/b", "two/a", "two/d/b")

	lower(t, &nameLimit, 26)

	_, err := walkTree(context.Background(), t, dir, nil, nil, nil, repos)
	if want := "nested repositories hold more than 500000 entries; hide them with .ignore"; err == nil || err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
}

// A file of git's list with a very long name must not reach the rules: a match cannot be interrupted.
func TestALongNameOfGitIsNotMatched(t *testing.T) {
	deadline(t)

	root := t.TempDir()
	put(t, root, "a.txt", needle)

	long, asked := strings.Repeat("x", 300_000), false

	res, err := Searcher{Git: &fakeGit{files: []string{"a.txt", long}, repos: []string{long}}}.Search(context.Background(),
		Query{Root: root, Pattern: "needle", Limit: 10, Exclude: func(rel string) bool {
			asked = asked || rel == long

			return false
		}})
	if err != nil || res.Total != 1 || asked {
		t.Errorf("%d hits, %v, the long name was looked at: %v; want one hit and false", res.Total, err, asked)
	}
}

// The slow ways through a file look at the context, and nothing found before counts then.
func TestAFileIsLeftWhenTheContextIsOver(t *testing.T) {
	deadline(t)

	for name, c := range map[string]struct {
		pattern, text string
		word          bool
	}{
		"letters outside ASCII":    {strings.Repeat("ä", 200) + "b", strings.Repeat("ä", 5000), false},
		"a pattern with an s":      {strings.Repeat("=", 80) + "s", strings.Repeat("=", 20_000) + "\u017f", false},
		"words that are rejected":  {"foo", strings.Repeat("foox", 5000), true},
		"rejected, one by one":     {"ä", strings.Repeat("äx", 5000), true},
		"hits in front, then none": {"ä", "ä\n" + strings.Repeat("ö", 5000) + "ä", false},
	} {
		m, err := newMatcher(c.pattern, c.word)
		if err != nil {
			t.Fatal(err)
		}

		ctx := countdownFrom(2)
		if got := m.lines(ctx, []byte(c.text), maxScan); got != nil || ctx.left.Load() >= 0 {
			t.Errorf("%s: lines %v after %d looks, want none after the context is over", name, got, 2-ctx.left.Load())
		}
	}

	// The same in a search: the only file ends it with the error of the context.
	root := t.TempDir()
	put(t, root, "a.txt", "ä\n"+strings.Repeat("ö", 100_000)+"ä")

	tr := testTree(t, mustRoot(t, root), scope{}, nil)
	tr.folder(".")
	tr.ctx = countdownFrom(20)

	m, err := newMatcher("ä", false)
	if err != nil {
		t.Fatal(err)
	}

	if err := newScan(tr, m, []string{"a.txt"}).wait(); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want the error of the context", err)
	}
}

// A worker uses one buffer for all of its files. One that cannot be read must not cost it.
func TestAFileThatIsNotReadLeavesTheBuffer(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "a.txt", "text")
	put(t, dir, "large.txt", strings.Repeat("x", nofollow.MaxSize+1))
	link(t, "a.txt", filepath.Join(dir, "link.txt"))

	root := mustRoot(t, dir)
	s := newScan(testTree(t, root, scope{}, nil), nil, nil)

	o := nofollow.NewOpener(root)
	defer o.Close()

	buf := make([]byte, 0, 4096)

	for _, rel := range []string{"missing.txt", "none/a.txt", "large.txt", "link.txt", "a.txt"} {
		data, ok := s.read(o, rel, buf)
		if ok != (rel == "a.txt") || cap(data) != cap(buf) || unsafe.SliceData(data) != unsafe.SliceData(buf) {
			t.Errorf("%s: read %v, a buffer of %d bytes; want the one it got, of %d", rel, ok, cap(data), cap(buf))
		}
	}
}

// useWorkers lets every search of the test have n workers, and all of them together some places.
func useWorkers(t *testing.T, n, together int) {
	t.Helper()

	procs, old := runtime.GOMAXPROCS(n), places
	places = make(chan struct{}, together)

	t.Cleanup(func() {
		runtime.GOMAXPROCS(procs)

		places = old
	})
}

func TestNoGroupIsHandedOutFarBehindTheFirstUnfinishedOne(t *testing.T) {
	deadline(t)

	for how, end := range map[string]struct {
		do   func(s *scan)
		want int
		ok   bool
	}{
		"the first group is finished": {func(s *scan) { s.finish(0, &groupHits{}) }, 65, true},
		"the context is over":         {func(s *scan) { s.tree.cancel() }, 0, false},
		"another worker fails":        {func(s *scan) { s.tree.fail(errors.New("broken")) }, 0, false},
	} {
		s := newScan(testTree(t, nil, scope{}, nil), nil, make([]string, 100*groupSize))

		for want := range 65 {
			if n, ok := s.next(); n != want || !ok {
				t.Fatalf("group %d: %d, %v", want, n, ok)
			}
		}

		// Only the first group counts.
		s.finish(1, &groupHits{})
		s.finish(64, &groupHits{})

		type answer struct {
			n  int
			ok bool
		}

		got := make(chan answer)

		go func() {
			n, ok := s.next()
			got <- answer{n, ok}
		}()

		select {
		case early := <-got:
			t.Errorf("%s: %+v before that", how, early)

			continue
		case <-time.After(20 * time.Millisecond):
		}

		end.do(s)

		if late := <-got; late != (answer{end.want, end.ok}) {
			t.Errorf("%s: %+v, want %d, %v", how, late, end.want, end.ok)
		}
	}
}

// The first file blocks its group until the other workers have gone as far as they can.
func TestASlowFirstGroupHoldsTheOthers(t *testing.T) {
	deadline(t)
	useWorkers(t, 4, 2)

	const others = aheadLimit * groupSize

	root, searcher := manyFiles(t, others+5*groupSize, 1)

	for how, c := range map[string]struct {
		end  func(cancel context.CancelFunc)
		want error
	}{
		"goes on": {func(context.CancelFunc) {}, nil},
		"context": {func(cancel context.CancelFunc) { cancel() }, context.Canceled},
		"panic":   {func(context.CancelFunc) { panic("boom") }, errors.New("the text search failed with an internal error")},
	} {
		ctx, cancel := context.WithCancel(context.Background())

		var asked atomic.Int64

		res, err := searcher.Search(ctx, Query{Root: root, Pattern: "needle", Limit: others * 2, Exclude: func(rel string) bool {
			switch {
			case strings.HasPrefix(rel, "."):
			case rel != "f0000.txt":
				if rel >= "f0016.txt" {
					asked.Add(1)
				}
			default:
				// The workers that wait hold no place, so other searches can go on.
				for asked.Load() < others || len(places) > 1 {
					time.Sleep(time.Millisecond)
				}

				if n := asked.Load(); n != others {
					t.Errorf("%s: %d files behind the first group were read, want %d", how, n, others)
				}

				c.end(cancel)
			}

			return false
		}})

		cancel()

		switch {
		case c.want == nil:
			if err != nil || res.Total != others+5*groupSize || !slices.IsSortedFunc(res.Hits, func(a, b Hit) int { return strings.Compare(a.Path, b.Path) }) {
				t.Errorf("%s: %d hits, %v; want all in order", how, res.Total, err)
			}
		case err == nil || !errors.Is(err, c.want) && err.Error() != c.want.Error() || !reflect.DeepEqual(res, Result{}):
			t.Errorf("%s: %d hits, %v; want %v", how, res.Total, err, c.want)
		}

		if len(places) != 0 {
			t.Errorf("%s: %d places are still taken", how, len(places))
		}
	}
}

func TestTheGlobsOfAScopeAreBounded(t *testing.T) {
	deadline(t)
	lower(t, &ruleLimit, 10)
	lower(t, &ruleBytes, 100)

	root := t.TempDir()
	put(t, root, "a.txt", needle)
	put(t, root, ".ignore", "x\ny\n")

	const tooManyGlobs = "the scope holds too many globs"

	for name, c := range map[string]struct {
		globs []string
		want  string
	}{
		"few":                          {slices.Repeat([]string{"*.txt"}, 8), ""},
		"blanks and comments are none": {append(slices.Repeat([]string{"#x", " "}, 50), "*.txt"), ""},
		"too many":                     {slices.Repeat([]string{"*.txt"}, 11), tooManyGlobs},
		"too long":                     {slices.Repeat([]string{strings.Repeat("a", 34)}, 3), tooManyGlobs},
		"with the ignore files":        {slices.Repeat([]string{"*.txt"}, 9), tooManyRules},
		"with their bytes":             {[]string{"**", strings.Repeat("a", 97)}, tooManyRules},
	} {
		res, err := Searcher{Git: &fakeGit{files: []string{"a.txt"}}}.Search(context.Background(),
			Query{Root: root, Pattern: "needle", Globs: c.globs, Limit: 10})

		if c.want == "" && (err != nil || res.Total != 1) || c.want != "" && (err == nil || err.Error() != c.want) {
			t.Errorf("%s: %d hits, %v; want %q", name, res.Total, err, c.want)
		}
	}
}

func TestReadingAScopeEndsWithTheContext(t *testing.T) {
	deadline(t)

	for name, globs := range map[string][]string{"globs": {"a", "b", "c", "d"}, "comments": {"#", "#", "#", "#"}} {
		if got, err := parseScope(countdownFrom(2), globs); !errors.Is(err, context.Canceled) || len(got.globs) != 0 {
			t.Errorf("%s: %d globs, %v; want none and the error of the context", name, len(got.globs), err)
		}
	}
}

// putDeep writes a file whose path is too long for one call of the system.
func putDeep(t *testing.T, root, name string) {
	t.Helper()

	at := int(mustRoot(t, root).Fd())
	parts := strings.Split(name, "/")

	for _, part := range parts[:len(parts)-1] {
		if err := syscall.Mkdirat(at, part, 0o755); err != nil && !errors.Is(err, syscall.EEXIST) {
			t.Fatal(err)
		}

		next, err := syscall.Openat(at, part, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}

		defer func() { _ = syscall.Close(next) }()

		at = next
	}

	fd, err := syscall.Openat(at, parts[len(parts)-1], syscall.O_CREAT|syscall.O_WRONLY|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	_ = syscall.Close(fd)
}

func TestLongPathsAreLeftOut(t *testing.T) {
	deadline(t)

	dir := t.TempDir()
	deep := "sub" + strings.Repeat("/"+strings.Repeat("x", 254), 16) + "/abcdef" // 4,090 bytes
	fits := deep + "/12345"

	putDeep(t, dir, fits)
	putDeep(t, dir, deep+"/123456")
	putDeep(t, dir, deep+"/abcdef/1")

	// The 17 directories above, and the three entries of the last one. One more would be an error.
	lowerEntryLimit(t, 20)
	wantWalked(t, dir, nil, []string{"sub"}, fits)

	// git can name a file and a repository with such a path too.
	if got, err := walkTree(context.Background(), t, dir, nil, nil, []string{fits, deep + "/123456"}, nil); err != nil || !slices.Equal(got, []string{fits}) {
		t.Errorf("%d names, %v; want only the one that fits", len(got), err)
	}

	lowerEntryLimit(t, 0)
	wantWalked(t, dir, nil, []string{deep + "/abcdef"})
}

// Without a free handle a file cannot be opened although it could be searched. Every open of a search
// fails once, and only that one.
func TestNoHandleLeftFailsTheSearch(t *testing.T) {
	deadline(t)

	root := t.TempDir()
	for _, name := range []string{"a.txt", "d/e/b.txt", "sub/c.txt", "sub/e/f.txt"} {
		put(t, root, name, needle)
	}

	put(t, root, "d/.ignore", "x\n")
	put(t, root, "sub/.gitignore", "x\n")

	open := nofollow.Openat

	t.Cleanup(func() { nofollow.Openat = open })

	var opens, failing atomic.Int64

	nofollow.Openat = func(at int, name string, flags int, mode uint32) (int, error) {
		if opens.Add(1) == failing.Load() {
			return -1, syscall.EMFILE
		}

		return open(at, name, flags, mode)
	}

	searcher := Searcher{Git: &fakeGit{files: []string{"a.txt", "d/e/b.txt"}, repos: []string{"sub"}}}
	search := func() (Result, error) {
		return searcher.Search(context.Background(), Query{Root: root, Pattern: "needle", Limit: 10})
	}

	want, err := search()
	if err != nil || want.Total != 4 {
		t.Fatalf("%+v, %v; want 4 hits", want, err)
	}

	all, handles := opens.Load(), openHandles(t)

	for n := range all {
		opens.Store(0)
		failing.Store(n + 1)

		if res, err := search(); !errors.Is(err, syscall.EMFILE) || !reflect.DeepEqual(res, Result{}) {
			t.Errorf("open %d of %d fails: %+v, %v; want EMFILE and an empty result", n+1, all, res, err)
		}

		if now := openHandles(t); now != handles {
			t.Fatalf("open %d of %d fails: %d open handles, before %d", n+1, all, now, handles)
		}
	}

	failing.Store(0)

	if res, err := search(); err != nil || !reflect.DeepEqual(res, want) {
		t.Errorf("the next search: %+v, %v; want %+v", res, err, want)
	}
}
