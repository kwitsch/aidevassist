package obs

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestWriteAppendsOneJSONLinePerEntry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "explore.jsonl")
	l := Open(path)

	for i := range 3 {
		if err := l.Write(map[string]int{"n": i}); err != nil {
			t.Fatal(err)
		}
	}

	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	n := 0

	for sc := bufio.NewScanner(f); sc.Scan(); n++ {
		var e map[string]int
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil || e["n"] != n {
			t.Errorf("line %d = %q (%v)", n, sc.Text(), err)
		}
	}

	if n != 3 {
		t.Errorf("%d lines, want 3", n)
	}
}

func TestFileAndDirectoryArePrivate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	path := filepath.Join(dir, "explore.jsonl")

	if err := Open(path).Write("x"); err != nil {
		t.Fatal(err)
	}

	for p, want := range map[string]os.FileMode{dir: 0o700, path: 0o600} {
		if info, err := os.Stat(p); err != nil || info.Mode().Perm() != want {
			t.Errorf("%s: %v, %v; want %v", p, info, err, want)
		}
	}
}

func TestConcurrentWritersNeverInterleave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "explore.jsonl")
	l := Open(path)

	var wg sync.WaitGroup

	for range 20 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			if err := l.Write(map[string]string{"pad": string(make([]byte, 0)) + "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"}); err != nil {
				t.Error(err)
			}
		}()
	}

	wg.Wait()

	f, _ := os.Open(path)
	defer f.Close()

	n := 0

	for sc := bufio.NewScanner(f); sc.Scan(); n++ {
		if !json.Valid(sc.Bytes()) {
			t.Fatalf("line %d is not JSON: %q", n, sc.Text())
		}
	}

	if n != 20 {
		t.Errorf("%d lines, want 20", n)
	}
}

func TestEmptyPathDisablesTheLog(t *testing.T) {
	if err := Open("").Write("x"); err != nil {
		t.Errorf("disabled log returned %v", err)
	}
}

func TestWriteReportsUnwritablePaths(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := Open(filepath.Join(blocker, "sub", "x.jsonl")).Write("x"); err == nil {
		t.Error("want an error when the directory cannot be created")
	}

	if err := Open(t.TempDir()).Write(make(chan int)); err == nil {
		t.Error("want an error for an entry that is not JSON")
	}
}
