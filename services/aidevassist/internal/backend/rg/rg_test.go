package rg

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fixture builds a git repository with a few files and returns its path.
func fixture(t *testing.T, files map[string]string) string {
	t.Helper()

	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("rg is not installed")
	}

	dir := t.TempDir()
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}

	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	return dir
}

var s = Searcher{Bin: "rg"}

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

func TestMissingBinaryAndEmptyPattern(t *testing.T) {
	root := t.TempDir()

	if _, err := (Searcher{Bin: "/nonexistent/rg"}).Search(context.Background(), Query{Root: root, Pattern: "x", Limit: 1}); err == nil {
		t.Error("want an error for a missing binary")
	}

	if _, err := s.Search(context.Background(), Query{Root: root, Limit: 1}); err == nil {
		t.Error("want an error for an empty pattern")
	}

	if _, err := s.Search(context.Background(), Query{Root: "relative", Pattern: "x", Limit: 1}); err == nil {
		t.Error("want an error for a relative root")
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

// Regex is an explicit opt-in for the daemon's own patterns; callers' queries stay literal.
func TestRegexQueryMatchesAsRegex(t *testing.T) {
	root := fixture(t, map[string]string{"a.txt": "a.b*\naxbbb\nzzz\n"})

	res, err := s.Search(context.Background(), Query{Root: root, Pattern: "^a.b+", Regex: true, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}

	if got := paths(res.Hits); !slices.Equal(got, []string{"a.txt:1", "a.txt:2"}) {
		t.Errorf("hits = %v", got)
	}
}

// Stopping at the scan limit may hit a process that has already exited successfully; Wait then
// reports the cancellation of our own context, which is not a failure.
func TestScanLimitAfterRgExitedIsNotAnError(t *testing.T) {
	dir := t.TempDir()

	match := `{"type":"match","data":{"path":{"text":"a.txt"},"line_number":1}}` + "\n"
	output := filepath.Join(dir, "output.json")

	if err := os.WriteFile(output, []byte(strings.Repeat(match, maxScan+1)), 0o600); err != nil {
		t.Fatal(err)
	}

	// The fake exits at once; a background child writes the matches afterwards and holds the pipe
	// open, so the cancellation reaches the exited process before Wait reaps it.
	bin := filepath.Join(dir, "rg")
	script := "#!/bin/sh\n(sleep 0.2; cat '" + output + "'; sleep 0.2) &\n"

	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	res, err := (Searcher{Bin: bin}).Search(context.Background(), Query{Root: dir, Pattern: "x", Limit: 3})
	if err != nil {
		t.Fatal(err)
	}

	if len(res.Hits) != 3 || res.Total != maxScan || !res.Truncated {
		t.Errorf("hits %d total %d truncated %v; want 3, %d, true", len(res.Hits), res.Total, res.Truncated, maxScan)
	}
}

// rg exits with 2 when it could not read a file, although it searched the others to the end.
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

// A search that rg did not finish is no result, with or without matches so far.
func TestSearchThatRgDidNotFinishIsAnError(t *testing.T) {
	match := `{"type":"match","data":{"path":{"text":"a.txt"},"line_number":1}}`

	for name, tc := range map[string]struct{ script, want string }{
		"killed after a match":    {"echo '" + match + "'; kill -KILL $$", "signal: killed"},
		"killed without a match":  {"kill -KILL $$", "signal: killed"},
		"failed with a message":   {"echo 'regex parse error' >&2; exit 2", "exit status 2: regex parse error"},
		"ended without a summary": {"echo '" + match + "'", "summary"},
	} {
		dir := t.TempDir()
		bin := filepath.Join(dir, "rg")

		if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+tc.script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}

		res, err := (Searcher{Bin: bin}).Search(context.Background(), Query{Root: dir, Pattern: "x", Limit: 3})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: res = %+v, err = %v; want an error with %q", name, res, err, tc.want)
		}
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
