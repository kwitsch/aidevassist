package lsp_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp/lsptest"
)

// listTS lists the .ts files at the top of root, as the daemon does with git.
func listTS(root string) func(context.Context) ([]string, error) {
	return func(context.Context) ([]string, error) {
		names, err := filepath.Glob(filepath.Join(root, "*.ts"))
		for i := range names {
			names[i] = filepath.Base(names[i])
		}

		return names, err
	}
}

func write(t *testing.T, path, text string) {
	t.Helper()

	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// watched returns the file events of every didChangeWatchedFiles message, by file name.
func watched(t *testing.T, logPath string) []map[string]int {
	t.Helper()

	var out []map[string]int

	for _, e := range readLog(t, logPath) {
		if e.Method != "workspace/didChangeWatchedFiles" {
			continue
		}

		var p struct {
			Changes []struct {
				URI  string `json:"uri"`
				Type int    `json:"type"`
			} `json:"changes"`
		}

		if err := json.Unmarshal(e.Params, &p); err != nil {
			t.Fatal(err)
		}

		m := map[string]int{}
		for _, c := range p.Changes {
			m[filepath.Base(c.URI)] = c.Type
		}

		out = append(out, m)
	}

	return out
}

// changedTree starts a server for a.ts, b.ts and gone.ts, asks once about a.ts, then edits a.ts and
// b.ts, adds new.ts, removes gone.ts and asks again.
func changedTree(t *testing.T, mutate func(*lsp.Spec)) (logPath string) {
	t.Helper()

	var root string

	c, _, logPath := startFake(t, map[string]any{}, func(s *lsp.Spec) {
		root = s.Root
		write(t, filepath.Join(root, "b.ts"), "b")
		write(t, filepath.Join(root, "gone.ts"), "gone")

		s.Files = listTS(root)
		if mutate != nil {
			mutate(s)
		}
	})

	ask := func() {
		if _, err := c.References(context.Background(), lsp.Position{Path: filepath.Join(root, "a.ts")}); err != nil {
			t.Fatal(err)
		}
	}

	ask()

	if got := watched(t, logPath); len(got) != 0 {
		t.Fatalf("events without a change: %v", got)
	}

	write(t, filepath.Join(root, "a.ts"), "a changed")
	write(t, filepath.Join(root, "b.ts"), "b changed")
	write(t, filepath.Join(root, "new.ts"), "new")

	if err := os.Remove(filepath.Join(root, "gone.ts")); err != nil {
		t.Fatal(err)
	}

	time.Sleep(lsp.ScanWindow)
	ask()
	time.Sleep(lsp.ScanWindow)
	ask()

	return logPath
}

func TestChangedFilesAreReportedOnceBeforeARequest(t *testing.T) {
	logPath := changedTree(t, nil)

	want := map[string]int{"a.ts": 2, "b.ts": 2, "new.ts": 1, "gone.ts": 3}
	if got := watched(t, logPath); len(got) != 1 || !maps.Equal(got[0], want) {
		t.Fatalf("events = %v, want once %v", got, want)
	}

	log := readLog(t, logPath)
	order := strings.Join(methods(log), " ")

	// The open document changes too, and all of it goes out before the request that needs it.
	if !strings.Contains(order, "textDocument/didChange workspace/didChangeWatchedFiles textDocument/references textDocument/references") {
		t.Errorf("messages = %s", order)
	}

	if !strings.Contains(string(log[0].Params), `"didChangeWatchedFiles":{"dynamicRegistration":true`) {
		t.Errorf("initialize params = %s, want the didChangeWatchedFiles capability", log[0].Params)
	}
}

// A server without file events learns of a change only from a document that is open.
func TestChangedFilesAreOpenedForAServerWithoutFileEvents(t *testing.T) {
	logPath := changedTree(t, func(s *lsp.Spec) { s.OpenChanged = true })

	if got := watched(t, logPath); len(got) != 0 {
		t.Errorf("events = %v, want none", got)
	}

	var opened []string

	for _, e := range readLog(t, logPath) {
		if e.Method == "textDocument/didOpen" {
			for _, n := range []string{"a.ts", "b.ts", "new.ts", "gone.ts"} {
				if strings.Contains(string(e.Params), "/"+n) {
					opened = append(opened, n)
				}
			}
		}
	}

	if strings.Join(opened, " ") != "a.ts b.ts new.ts" {
		t.Errorf("opened = %v", opened)
	}
}

func TestARemovedOpenDocumentIsClosed(t *testing.T) {
	var root string

	c, _, logPath := startFake(t, map[string]any{}, func(s *lsp.Spec) {
		root = s.Root
		write(t, filepath.Join(root, "b.ts"), "b")

		s.Files = listTS(root)
	})

	for _, n := range []string{"b.ts", "a.ts"} {
		if _, err := c.References(context.Background(), lsp.Position{Path: filepath.Join(root, n)}); err != nil {
			t.Fatal(err)
		}

		_ = os.Remove(filepath.Join(root, "b.ts"))

		time.Sleep(lsp.ScanWindow)
	}

	if c.OpenDocuments() != 1 || count(readLog(t, logPath), "textDocument/didClose") != 1 {
		t.Errorf("%d documents open, messages %v", c.OpenDocuments(), methods(readLog(t, logPath)))
	}
}

// Stale answers are better than none: a failing list does not fail the request.
func TestAFailingFileListKeepsTheRequestAlive(t *testing.T) {
	c, root, _ := startFake(t, map[string]any{}, func(s *lsp.Spec) {
		s.Files = func(context.Context) ([]string, error) { return nil, errors.New("no git") }
	})

	if _, err := c.References(context.Background(), lsp.Position{Path: filepath.Join(root, "a.ts")}); err != nil {
		t.Fatal(err)
	}
}

func TestLocationsInMissingFilesAreDropped(t *testing.T) {
	var root string

	c, _, _ := startFake(t, map[string]any{}, func(s *lsp.Spec) {
		root = s.Root
		env, _ := lsptest.Script(t, map[string]any{"results": map[string]any{"textDocument/references": []any{
			loc("file://"+root+"/a.ts", 0, 0), loc("file://"+root+"/gone.ts", 3, 3),
		}}})
		s.Env = env
	})

	got, err := c.References(context.Background(), lsp.Position{Path: filepath.Join(root, "a.ts")})
	if err != nil || len(got) != 1 || filepath.Base(got[0].Path) != "a.ts" {
		t.Errorf("locations = %+v, %v; want a.ts only", got, err)
	}
}

func TestWatchedNamesPerLanguage(t *testing.T) {
	cases := map[lsp.Language]string{
		lsp.TypeScript: "a.ts sub/b.jsx package.json x/tsconfig.base.json jsconfig.json",
		lsp.Go:         "a.go go.mod sub/go.sum go.work",
		lsp.Shell:      "a.sh b.bash",
	}
	all := strings.Fields(strings.Join([]string{cases[lsp.TypeScript], cases[lsp.Go], cases[lsp.Shell], "README.md data.json"}, " "))

	for lang, want := range cases {
		var got []string

		for _, n := range all {
			if lsp.Watched(lang, n) {
				got = append(got, n)
			}
		}

		if strings.Join(got, " ") != want {
			t.Errorf("%s: %v, want %s", lang, got, want)
		}
	}
}
