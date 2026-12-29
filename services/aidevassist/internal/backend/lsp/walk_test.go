package lsp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
)

const (
	prepareMethod  = "textDocument/prepareCallHierarchy"
	incomingMethod = "callHierarchy/incomingCalls"
	outgoingMethod = "callHierarchy/outgoingCalls"
)

// chain is a script with the start f0, its callers f1, f2 and f3, each of the one before, and its callee g1.
func chain(extra map[string]any) map[string]any {
	script := map[string]any{
		"results": map[string]any{prepareMethod: []any{item("f0", 1, 10)}},
		"itemResults": map[string]any{
			incomingMethod: map[string]any{
				"f0": relations("from", item("f1", 2, 3)), "f1": relations("from", item("f2", 4, 5)), "f2": relations("from", item("f3", 0, 7)),
			},
			outgoingMethod: map[string]any{"f0": relations("to", item("g1", 8, 1))},
		},
	}
	maps.Copy(script, extra)

	return script
}

// places writes entries as "name path:line:column/kind".
func places(calls []lsp.Call) string {
	var out []string
	for _, c := range calls {
		out = append(out, fmt.Sprintf("%s %s:%d:%d/%d", c.Name, c.Path, c.Line, c.Char, c.Kind))
	}

	return strings.Join(out, ", ")
}

func wantGone(t *testing.T, err error, reason string) {
	t.Helper()

	if !errors.Is(err, lsp.ErrGone) || err.Error() != lsp.ErrGone.Error()+": "+reason {
		t.Errorf("err = %v, want ErrGone: %s", err, reason)
	}
}

func TestAWalkOverAChain(t *testing.T) {
	c, dir, _ := startFake(t, chain(nil), nil)
	pos := lsp.Position{Path: filepath.Join(dir, "a.ts"), Line: 1}

	start := answer(t, c.Prepare, pos)
	if got := places(start); got != "f0 /r/f0.ts:1:10/12" {
		t.Fatalf("Prepare = %s", got)
	}

	if got := places(answer(t, c.Incoming, pos)); got != "f1 /r/f1.ts:2:3/12" {
		t.Errorf("Incoming = %s", got)
	}

	if got := places(answer(t, c.Callees, start[0])); got != "g1 /r/g1.ts:8:1/12" {
		t.Errorf("Callees = %s", got)
	}

	at := start[0]

	for _, want := range []string{"f1 /r/f1.ts:2:3/12", "f2 /r/f2.ts:4:5/12", "f3 /r/f3.ts:0:7/12"} {
		got := answer(t, c.Callers, at)
		if places(got) != want {
			t.Fatalf("the callers of %s are %q, want %q", at.Name, places(got), want)
		}

		at = got[0]
	}

	if got := answer(t, c.Callers, at); len(got) != 0 {
		t.Errorf("the callers of f3 are %q, want none", places(got))
	}
}

func TestPrepareReturnsEveryItem(t *testing.T) {
	for want, items := range map[string][]any{
		"": {}, "f0 /r/f0.ts:1:10/12, g0 /r/g0.ts:2:0/12": {item("f0", 1, 10), item("g0", 2, 0)},
	} {
		c, dir, _ := startFake(t, map[string]any{"results": map[string]any{prepareMethod: items}}, nil)

		if got := places(answer(t, c.Prepare, lsp.Position{Path: filepath.Join(dir, "a.ts")})); got != want {
			t.Errorf("Prepare = %q, want %q", got, want)
		}
	}
}

func TestAQuestionAboutAnEntryIsOneMessage(t *testing.T) {
	elsewhere := t.TempDir()
	if err := errors.Join(os.Symlink("/etc/hosts", filepath.Join(elsewhere, "link")), syscall.Mkfifo(filepath.Join(elsewhere, "pipe"), 0o600)); err != nil {
		t.Fatal(err)
	}

	var odd []map[string]any

	for _, name := range []string{"missing", "link", "pipe"} {
		it := item(name, 0, 0)
		it["uri"] = "file://" + filepath.Join(elsewhere, name)
		odd = append(odd, it)
	}

	c, dir, logPath := startFake(t, map[string]any{
		"results":     map[string]any{prepareMethod: []any{item("f0", 1, 10)}},
		"itemResults": map[string]any{incomingMethod: map[string]any{"f0": relations("from", odd...)}},
	}, func(s *lsp.Spec) { s.Files = listTS(s.Root) })

	start := answer(t, c.Prepare, lsp.Position{Path: filepath.Join(dir, "a.ts")})
	before := len(readLog(t, logPath))

	// A change that nobody asks about is not looked for.
	write(t, filepath.Join(dir, "new.ts"), "new")
	time.Sleep(lsp.ScanWindow)

	callers := answer(t, c.Callers, start[0])
	if len(callers) != 3 {
		t.Fatalf("callers = %s", places(callers))
	}

	for _, of := range callers {
		answer(t, c.Callers, of)
	}

	answer(t, c.Callees, start[0])

	log := readLog(t, logPath)[before:]
	if want := []string{incomingMethod, incomingMethod, incomingMethod, incomingMethod, outgoingMethod}; !slices.Equal(methods(log), want) {
		t.Fatalf("messages = %v, want %v", methods(log), want)
	}

	var got, want any

	at := `{"start": {"line": 1, "character": 10}, "end": {"line": 1, "character": 10}}`
	text := `{"item": {"name": "f0", "kind": 12, "uri": "file:///r/f0.ts", "range": ` + at + `, "selectionRange": ` + at + `}}`

	if err := errors.Join(json.Unmarshal(log[0].Params, &got), json.Unmarshal([]byte(text), &want)); err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(got, want) {
		t.Errorf("params = %s, want %s", log[0].Params, text)
	}
}

func TestAnEntryThatCannotBeRead(t *testing.T) {
	for name, bad := range map[string]any{
		"no uri": map[string]any{"from": map[string]any{"name": "x"}}, "a number": map[string]any{"from": 7}, "no end": map[string]any{},
		"a path that no file has": map[string]any{"from": map[string]any{"name": "x", "uri": "file:///" + strings.Repeat("d", 4096)}},
	} {
		c, dir, _ := startFake(t, map[string]any{"results": map[string]any{
			prepareMethod: []any{item("f0", 1, 10)}, incomingMethod: append(relations("from", item("f1", 2, 3)), bad),
		}}, nil)
		pos := lsp.Position{Path: filepath.Join(dir, "a.ts")}

		if got := places(answer(t, c.Incoming, pos)); got != "f1 /r/f1.ts:2:3/12" {
			t.Errorf("%s: Incoming = %q, want the other entry", name, got)
		}

		got, err := c.Callers(context.Background(), answer(t, c.Prepare, pos)[0])
		if got != nil || err == nil || err.Error() != incomingMethod+": an entry of the answer cannot be read" {
			t.Errorf("%s: Callers = %q, %v; want an error", name, places(got), err)
		}
	}
}

func TestAnEntryWithoutAState(t *testing.T) {
	c, dir, logPath := startFake(t, chain(nil), nil)
	pos := lsp.Position{Path: filepath.Join(dir, "a.ts")}

	answer(t, c.Prepare, pos)

	built := lsp.Call{Name: "f0", Path: "/r/f0.ts", Line: 1, Char: 10, Kind: lsp.KindFunction}
	_, err := c.Callers(context.Background(), built)
	wantGone(t, err, "the entry comes from no answer")

	if n := count(readLog(t, logPath), incomingMethod); n != 0 {
		t.Errorf("%d questions for an entry without a state", n)
	}

	_, err = c.Callees(context.Background(), answer(t, c.Incoming, pos)[0])
	wantGone(t, err, "the entry comes from no answer")
}

func TestTheFileOfTheStartIsClosedForRoom(t *testing.T) {
	release := filepath.Join(t.TempDir(), "release")
	c, dir, logPath := startFake(t, chain(map[string]any{"holds": map[string]string{incomingMethod: release}}), func(s *lsp.Spec) { s.MaxOpenDocs = 1 })
	write(t, filepath.Join(dir, "b.ts"), "b")

	start := answer(t, c.Prepare, lsp.Position{Path: filepath.Join(dir, "a.ts")})
	done := asking(c.Callers, start[0])

	waitLogged(t, logPath, incomingMethod, 1)
	answer(t, c.Definition, lsp.Position{Path: filepath.Join(dir, "b.ts")})
	write(t, release, "")
	wantGone(t, <-done, "the file of the start was closed")

	_, err := c.Callers(context.Background(), start[0])
	wantGone(t, err, "the file of the start was closed")

	if n := count(readLog(t, logPath), incomingMethod); n != 1 {
		t.Errorf("%d questions, want none behind the first one", n)
	}
}

// The state is looked at behind the wait as well, before anything is sent.
func TestNothingIsSentWhenTheStartIsClosedInTheWait(t *testing.T) {
	reports := filepath.Join(t.TempDir(), "progress")
	c, dir, logPath := startFake(t, chain(map[string]any{"progress": reports}), func(s *lsp.Spec) { s.MaxOpenDocs = 1 })
	a, b := lsp.Position{Path: filepath.Join(dir, "a.ts")}, filepath.Join(dir, "b.ts")
	write(t, b, "b")

	start := answer(t, c.Prepare, a)

	report(t, reports, "begin", "Loading packages")
	seen(t, c, logPath, a.Path, 1)

	callers := asking(c.Callers, start[0])
	wantWaiting(t, callers)
	answer(t, c.DocumentSymbols, b)

	again := asking(c.Prepare, a)

	waitLogged(t, logPath, "textDocument/didOpen", 3)
	wantWaiting(t, again)
	answer(t, c.DocumentSymbols, b)
	report(t, reports, "end", "")

	wantGone(t, <-callers, "the file of the start was closed")
	wantGone(t, <-again, "the file of the start was closed")

	log := readLog(t, logPath)
	if n, m := count(log, prepareMethod), count(log, incomingMethod); n != 1 || m != 0 {
		t.Errorf("%d and %d questions, want the first one only", n, m)
	}
}

func TestTheEndOfTheContextGoesBeforeTheState(t *testing.T) {
	for _, held := range []string{incomingMethod, prepareMethod} {
		release := filepath.Join(t.TempDir(), "release")
		c, dir, logPath := startFake(t, chain(map[string]any{"holds": map[string]string{held: release}}), nil)
		a, b := lsp.Position{Path: filepath.Join(dir, "a.ts")}, filepath.Join(dir, "b.ts")
		write(t, b, "b")
		answer(t, c.DocumentSymbols, b)

		ctx, cancel := context.WithCancel(context.Background())
		done := aside(func() error {
			start, err := c.Prepare(ctx, a)
			if err == nil {
				_, err = c.Callers(ctx, start[0])
			}

			return err
		})

		waitLogged(t, logPath, held, 1)
		write(t, b, "changed and longer")
		answer(t, c.DocumentSymbols, b)
		cancel()

		if err := <-done; !errors.Is(err, context.Canceled) || errors.Is(err, lsp.ErrGone) {
			t.Errorf("%s: %v, want the error of the context", held, err)
		}
	}
}

// Every question uses the file of the start, so another one is closed first.
func TestAQuestionKeepsTheFileOfTheStartOpen(t *testing.T) {
	others := []string{"b.ts", "c.ts", "d.ts"}
	c, dir, _ := startFake(t, chain(nil), func(s *lsp.Spec) {
		for _, name := range others {
			write(t, filepath.Join(s.Root, name), name)
		}

		s.MaxOpenDocs, s.Files = 2, listTS(s.Root)
	})
	start := answer(t, c.Prepare, lsp.Position{Path: filepath.Join(dir, "a.ts")})

	for _, name := range others {
		answer(t, c.Definition, lsp.Position{Path: filepath.Join(dir, name)})
		answer(t, c.Callers, start[0])
	}
}

func TestTheFileOfTheStartIsDeleted(t *testing.T) {
	c, dir, _ := startFake(t, chain(nil), func(s *lsp.Spec) {
		write(t, filepath.Join(s.Root, "b.ts"), "b")

		s.Files = listTS(s.Root)
	})
	a := filepath.Join(dir, "a.ts")
	start := answer(t, c.Prepare, lsp.Position{Path: a})

	if err := os.Remove(a); err != nil {
		t.Fatal(err)
	}

	time.Sleep(lsp.ScanWindow)
	answer(t, c.Definition, lsp.Position{Path: filepath.Join(dir, "b.ts")})

	_, err := c.Callers(context.Background(), start[0])
	wantGone(t, err, "the file of the start was closed")

	if _, err := c.Prepare(context.Background(), lsp.Position{Path: a}); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Prepare in a file that is gone = %v", err)
	}
}

func TestAStoppedServerEndsAWalk(t *testing.T) {
	c, dir, _ := startFake(t, chain(nil), nil)
	start := answer(t, c.Prepare, lsp.Position{Path: filepath.Join(dir, "a.ts")})

	c.Stop()

	_, err := c.Callers(context.Background(), start[0])
	wantGone(t, err, "the language server ended")
}

func TestTheServerEndsDuringAQuestion(t *testing.T) {
	for _, held := range []string{prepareMethod, incomingMethod} {
		c, dir, logPath := startFake(t, chain(map[string]any{"holds": map[string]string{held: filepath.Join(t.TempDir(), "never")}}), nil)
		pos := lsp.Position{Path: filepath.Join(dir, "a.ts")}

		done := aside(func() error {
			start, err := c.Prepare(context.Background(), pos)
			if err == nil {
				_, err = c.Callers(context.Background(), start[0])
			}

			return err
		})

		waitLogged(t, logPath, held, 1)

		if err := syscall.Kill(c.PID(), syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}

		wantGone(t, <-done, "the language server ended")
	}
}

func TestAChangeThatIsToldEndsAWalk(t *testing.T) {
	for name, listed := range map[string]bool{"a new file": true, "an open file": false} {
		for _, held := range []string{"", incomingMethod, prepareMethod} {
			t.Run(name+" "+held, func(t *testing.T) {
				release, extra := filepath.Join(t.TempDir(), "release"), map[string]any{}
				if held != "" {
					extra["holds"] = map[string]string{held: release}
				}

				c, dir, logPath := startFake(t, chain(extra), func(s *lsp.Spec) {
					write(t, filepath.Join(s.Root, "b.ts"), "b")

					if listed {
						s.Files = listTS(s.Root)
					}
				})
				a, b := lsp.Position{Path: filepath.Join(dir, "a.ts")}, lsp.Position{Path: filepath.Join(dir, "b.ts")}
				answer(t, c.Definition, b)

				// change lets another question tell the server of a change.
				change := func() {
					file := "b.ts"
					if listed {
						file = "new.ts"
					}

					write(t, filepath.Join(dir, file), "changed and longer")
					time.Sleep(lsp.ScanWindow)
					answer(t, c.Definition, b)
				}

				if held == prepareMethod {
					done := asking(c.Prepare, a)

					waitLogged(t, logPath, held, 1)
					change()
					write(t, release, "")
					wantGone(t, <-done, "files changed")

					return
				}

				start := answer(t, c.Prepare, a)

				if held == "" {
					change()

					_, err := c.Callers(context.Background(), start[0])
					wantGone(t, err, "files changed")

					return
				}

				done := asking(c.Callers, start[0])

				waitLogged(t, logPath, held, 1)
				change()
				write(t, release, "")
				wantGone(t, <-done, "files changed")
			})
		}
	}
}

// A server reads a file from the disk while it is not open, so an opening and a closing can tell it a new text.
func TestAnOpenedFileThatChangedEndsAWalk(t *testing.T) {
	const changed = "changed and longer"

	for name, tc := range map[string]struct {
		unlisted bool
		// before happens in front of the start, behind it another session asks for the outline of file.
		before, behind func(t *testing.T, c *lsp.Client, dir string)
		file           string
		gone           bool
	}{
		"unchanged": {file: "b.ts"},
		"changed": {file: "b.ts", gone: true, behind: func(t *testing.T, _ *lsp.Client, dir string) {
			t.Helper()
			write(t, filepath.Join(dir, "b.ts"), changed)
		}},
		"new": {file: "new.ts", gone: true, behind: func(t *testing.T, _ *lsp.Client, dir string) {
			t.Helper()
			write(t, filepath.Join(dir, "new.ts"), "new")
		}},
		"without a list":      {file: "b.ts", gone: true, unlisted: true},
		"for room, unchanged": {file: "c.ts", before: outlineOfB},
		"for room, the closed one changed": {file: "c.ts", gone: true, before: outlineOfB, behind: func(t *testing.T, _ *lsp.Client, dir string) {
			t.Helper()
			write(t, filepath.Join(dir, "b.ts"), changed)
		}},
		"for room, the closed one is deleted": {file: "c.ts", gone: true, before: outlineOfB, behind: func(t *testing.T, _ *lsp.Client, dir string) {
			t.Helper()

			if err := os.Remove(filepath.Join(dir, "b.ts")); err != nil {
				t.Fatal(err)
			}
		}},
		// The start opens its own file.
		"the start changed": {file: "b.ts", before: func(t *testing.T, _ *lsp.Client, dir string) {
			t.Helper()
			write(t, filepath.Join(dir, "a.ts"), changed)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			c, dir, _ := startFake(t, chain(nil), func(s *lsp.Spec) {
				write(t, filepath.Join(s.Root, "b.ts"), "b")
				write(t, filepath.Join(s.Root, "c.ts"), "c")

				s.MaxOpenDocs = 2
				if !tc.unlisted {
					s.Files = listTS(s.Root)
				}
			})

			if tc.before != nil {
				tc.before(t, c, dir)
			}

			start := answer(t, c.Prepare, lsp.Position{Path: filepath.Join(dir, "a.ts")})
			answer(t, c.Callers, start[0])

			if tc.behind != nil {
				tc.behind(t, c, dir)
			}

			answer(t, c.DocumentSymbols, filepath.Join(dir, tc.file))

			_, err := c.Callers(context.Background(), start[0])

			switch {
			case tc.gone:
				wantGone(t, err, "files changed")
			case err != nil:
				t.Errorf("Callers = %v, want an answer", err)
			}
		})
	}
}

func outlineOfB(t *testing.T, c *lsp.Client, dir string) {
	t.Helper()
	answer(t, c.DocumentSymbols, filepath.Join(dir, "b.ts"))
}

func TestPrepareWaitsAgainWhenAChangeIsTold(t *testing.T) {
	reports := filepath.Join(t.TempDir(), "progress")
	c, dir, logPath := startFake(t, chain(map[string]any{"progress": reports}), nil)
	a, b := lsp.Position{Path: filepath.Join(dir, "a.ts")}, lsp.Position{Path: filepath.Join(dir, "b.ts")}
	write(t, b.Path, "b")

	answer(t, c.Definition, b)
	report(t, reports, "begin", "Loading packages")
	seen(t, c, logPath, b.Path, 1)

	var start []lsp.Call

	done := aside(func() (err error) {
		start, err = c.Prepare(context.Background(), a)

		return err
	})

	waitLogged(t, logPath, "textDocument/didOpen", 2)
	time.Sleep(50 * time.Millisecond)

	// An outline tells the change of its file and waits for nothing.
	before := clock()

	write(t, b.Path, "changed and longer")
	answer(t, c.DocumentSymbols, b.Path)
	report(t, reports, "end", "")

	if err := <-done; err != nil {
		t.Fatal(err)
	}

	if early := before.Add(settle).Sub(sentAt(t, logPath, prepareMethod)); early > 0 {
		t.Errorf("Prepare asked %v before the server had its time for the change", early)
	}

	answer(t, c.Callers, start[0])
}

func TestAFailingFileListIsAnErrorOfPrepareOnly(t *testing.T) {
	cause := errors.New("no git")
	c, dir, logPath := startFake(t, chain(nil), func(s *lsp.Spec) {
		s.Files = func(context.Context) ([]string, error) { return nil, cause }
	})
	pos := lsp.Position{Path: filepath.Join(dir, "a.ts")}

	time.Sleep(lsp.ScanWindow)

	if _, err := c.Prepare(context.Background(), pos); !errors.Is(err, cause) || err.Error() != "the files of the project cannot be listed: no git" {
		t.Errorf("Prepare = %v, want the error of the listing", err)
	}

	if n := count(readLog(t, logPath), prepareMethod); n != 0 {
		t.Errorf("%d questions behind the error", n)
	}

	if got := answer(t, c.Incoming, pos); len(got) != 1 {
		t.Errorf("Incoming = %q, want its answer", places(got))
	}
}

func TestCallersWaitForReportedWork(t *testing.T) {
	reports := filepath.Join(t.TempDir(), "progress")
	c, dir, logPath := startFake(t, chain(map[string]any{"progress": reports}), nil)
	pos := lsp.Position{Path: filepath.Join(dir, "a.ts")}
	start := answer(t, c.Prepare, pos)

	report(t, reports, "begin", "Loading packages")
	seen(t, c, logPath, pos.Path, 1)

	for range 10 {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		if _, err := c.Callers(ctx, start[0]); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Callers = %v, want the deadline", err)
		}

		cancel()
	}

	done := asking(c.Callers, start[0])

	time.Sleep(200 * time.Millisecond)

	if n := count(readLog(t, logPath), incomingMethod); n != 0 {
		t.Errorf("%d questions reached the server while it works", n)
	}

	report(t, reports, "end", "")

	if err := <-done; err != nil {
		t.Error(err)
	}
}

const cannotLoad = "the language server cannot load the workspace"

func TestNoWalkInAWorkspaceThatDoesNotLoad(t *testing.T) {
	reports := filepath.Join(t.TempDir(), "progress")
	c, dir, logPath := startFake(t, chain(map[string]any{"progress": reports}), nil)
	pos := lsp.Position{Path: filepath.Join(dir, "a.ts")}
	start := answer(t, c.Prepare, pos)

	report(t, reports, "begin", "Error loading workspace")
	seen(t, c, logPath, pos.Path, 1)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, err := c.Prepare(ctx, pos); err == nil || err.Error() != cannotLoad {
		t.Errorf("Prepare = %v, want %q", err, cannotLoad)
	}

	_, err := c.Callers(ctx, start[0])
	wantGone(t, err, "the workspace does not load")

	if n := count(readLog(t, logPath), prepareMethod); n != 1 {
		t.Errorf("%d times asked for a start, want the first time only", n)
	}

	report(t, reports, "end", "")
	seen(t, c, logPath, pos.Path, 2)

	answer(t, c.Callers, start[0])
	answer(t, c.Prepare, pos)
}

func TestTheWorkspaceStopsLoadingDuringAQuestion(t *testing.T) {
	for _, held := range []string{prepareMethod, incomingMethod} {
		dir := t.TempDir()
		reports, release := filepath.Join(dir, "progress"), filepath.Join(dir, "release")
		c, root, logPath := startFake(t, chain(map[string]any{"progress": reports, "holds": map[string]string{held: release}}), nil)
		pos := lsp.Position{Path: filepath.Join(root, "a.ts")}

		done := aside(func() error {
			start, err := c.Prepare(context.Background(), pos)
			if err == nil {
				_, err = c.Callers(context.Background(), start[0])
			}

			return err
		})

		waitLogged(t, logPath, held, 1)
		report(t, reports, "begin", "Error loading workspace")
		seen(t, c, logPath, pos.Path, 1)
		write(t, release, "")

		err := <-done
		if held == incomingMethod {
			wantGone(t, err, "the workspace does not load")
		} else if err == nil || err.Error() != cannotLoad {
			t.Errorf("Prepare = %v, want %q", err, cannotLoad)
		}
	}
}
