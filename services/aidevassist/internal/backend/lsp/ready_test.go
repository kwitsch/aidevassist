package lsp_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
)

// settle is the time that a server gets to begin its work after an opening or a change.
const settle = 150 * time.Millisecond

// clock is the time now, as the log of the server writes it.
func clock() time.Time { return time.Now().Truncate(time.Microsecond) }

// sentAt returns when the first message of a method reached the server.
func sentAt(t *testing.T, logPath, method string) time.Time {
	t.Helper()

	for _, e := range readLog(t, logPath) {
		if e.Method == method {
			return time.UnixMicro(e.Time)
		}
	}

	t.Fatalf("no %s in the log", method)

	return time.Time{}
}

// seen waits until the client has read n reports of the server. It reads messages in order, and an outline waits for
// no work. The file must be open.
func seen(t *testing.T, c *lsp.Client, logPath, path string, n int) {
	t.Helper()
	waitLogged(t, logPath, "$/progress", n)
	answer(t, c.DocumentSymbols, path)
}

// The end of the wait for one file must not end the wait for another one. A check of the second question alone would
// show nothing: it waits because it opened the file itself.
func TestAQuestionWaitsForAnOpeningNextToAnother(t *testing.T) {
	c, dir, logPath := startFake(t, map[string]any{}, nil)
	a, b := lsp.Position{Path: filepath.Join(dir, "a.ts")}, lsp.Position{Path: filepath.Join(dir, "b.ts")}
	write(t, b.Path, "b")

	first := asking(c.References, a)

	time.Sleep(100 * time.Millisecond)

	before := clock()
	second := asking(c.Definition, b)

	if err := <-first; err != nil {
		t.Fatal(err)
	}

	answer(t, c.Implementation, b)

	if err := <-second; err != nil {
		t.Fatal(err)
	}

	if early := before.Add(settle).Sub(sentAt(t, logPath, "textDocument/implementation")); early > 0 {
		t.Errorf("the third question was sent %v before the server had its time for b.ts", early)
	}
}

func TestAQuestionWaitsForWorkThatIsReportedLater(t *testing.T) {
	reports := filepath.Join(t.TempDir(), "progress")
	c, dir, logPath := startFake(t, map[string]any{"progress": reports}, nil)
	pos := lsp.Position{Path: filepath.Join(dir, "a.ts")}

	answer(t, c.References, pos)
	report(t, reports, "begin", "Loading packages")
	seen(t, c, logPath, pos.Path, 1)

	done := asking(c.References, pos)

	time.Sleep(200 * time.Millisecond)

	if n := count(readLog(t, logPath), "textDocument/references"); n != 1 {
		t.Errorf("%d questions reached the server while it works, want the first one only", n)
	}

	report(t, reports, "end", "")

	if err := <-done; err != nil {
		t.Error(err)
	}
}

func TestAQuestionThatTellsAChangeWaits(t *testing.T) {
	for name, listed := range map[string]bool{"a file that is not open": true, "an open file without a list": false} {
		t.Run(name, func(t *testing.T) {
			c, dir, _ := startFake(t, map[string]any{}, func(s *lsp.Spec) {
				if listed {
					write(t, filepath.Join(s.Root, "b.ts"), "b")

					s.Files = listTS(s.Root)
				}
			})
			pos, changed := lsp.Position{Path: filepath.Join(dir, "a.ts")}, "a.ts"

			if listed {
				changed = "b.ts"
			}

			answer(t, c.References, pos)
			write(t, filepath.Join(dir, changed), "changed, and longer than it was before: 0123456789")
			time.Sleep(lsp.ScanWindow)

			started := time.Now()

			answer(t, c.References, pos)

			if took := time.Since(started); took < settle {
				t.Errorf("the question took %v, want at least %v behind the change", took, settle)
			}
		})
	}
}

func TestNothingIsSentWhenTheContextEndsInTheWait(t *testing.T) {
	c, dir, logPath := startFake(t, map[string]any{"progressMs": 20_000}, nil)
	pos := lsp.Position{Path: filepath.Join(dir, "a.ts")}

	// Whether a message with an ended context goes out is chance, so once would show little.
	for range 10 {
		for name, ask := range map[string]func(context.Context) error{
			"References": func(ctx context.Context) error {
				_, err := c.References(ctx, pos)

				return err
			},
			"Incoming": func(ctx context.Context) error {
				_, err := c.Incoming(ctx, pos)

				return err
			},
		} {
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)

			if err := ask(ctx); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("%s = %v, want the deadline", name, err)
			}

			cancel()
		}
	}

	answer(t, c.DocumentSymbols, pos.Path)

	log := readLog(t, logPath)
	if count(log, "textDocument/references")+count(log, "textDocument/prepareCallHierarchy") != 0 {
		t.Errorf("messages = %v, want no question", methods(log))
	}
}

// gopls reports a workspace that it cannot load as work that ends when the error is repaired.
func TestNoQuestionWaitsForAWorkspaceThatDoesNotLoad(t *testing.T) {
	reports := filepath.Join(t.TempDir(), "progress")
	c, dir, logPath := startFake(t, map[string]any{"progress": reports}, nil)
	a, b := lsp.Position{Path: filepath.Join(dir, "a.ts")}, lsp.Position{Path: filepath.Join(dir, "b.ts")}
	write(t, b.Path, "b")

	answer(t, c.References, a)
	report(t, reports, "begin", "Error loading workspace")
	seen(t, c, logPath, a.Path, 1)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, err := c.References(ctx, b); err != nil {
		t.Errorf("a question about a workspace that does not load: %v", err)
	}

	report(t, reports, "end", "")
	seen(t, c, logPath, a.Path, 2)
	answer(t, c.References, a)
}
