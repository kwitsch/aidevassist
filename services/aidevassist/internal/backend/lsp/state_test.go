package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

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

// answeredClient returns a client over a pipe, without a process, whose requests answer answers, and a place in a file.
func answeredClient(t *testing.T, answer Handler) (*Client, Position) {
	t.Helper()

	conn, _ := pair(t, answer, nil)
	c := &Client{spec: Spec{MaxOpenDocs: 8}, conn: conn, exited: make(chan struct{}), docs: map[string]*doc{}, progress: map[string]bool{}, broken: map[string]bool{}}
	pos := Position{Path: filepath.Join(t.TempDir(), "a.ts")}

	put(t, pos.Path, "a")

	return c, pos
}

// calledBy answers for one function that has n callers.
func calledBy(n int) Handler {
	entry := func(name string) map[string]any {
		return map[string]any{"name": name, "kind": KindFunction, "uri": "file:///r/a.ts"}
	}
	callers := make([]any, n)

	for i := range callers {
		callers[i] = map[string]any{"from": entry(fmt.Sprintf("f%d", i))}
	}

	return func(method string, _ json.RawMessage) (any, error) {
		switch method {
		case "textDocument/prepareCallHierarchy":
			return []any{entry("f")}, nil
		case "callHierarchy/incomingCalls":
			return callers, nil
		}

		return nil, nil
	}
}

// prepared returns the only entry at a place.
func prepared(t *testing.T, c *Client, pos Position) Call {
	t.Helper()

	got, err := c.Prepare(context.Background(), pos)
	if err != nil || len(got) != 1 {
		t.Fatalf("Prepare = %+v, %v; want one entry", got, err)
	}

	return got[0]
}

func TestReadingAnAnswerEndsWithTheContext(t *testing.T) {
	const n = 3 * lookEvery

	c, pos := answeredClient(t, calledBy(n))
	first := prepared(t, c, pos)

	for name, ask := range map[string]func(context.Context) ([]Call, error){
		"a position": func(ctx context.Context) ([]Call, error) { return c.Incoming(ctx, pos) },
		"an entry":   func(ctx context.Context) ([]Call, error) { return c.Callers(ctx, first) },
	} {
		for looks := 0; ; looks++ {
			got, err := ask(countdownFrom(looks))
			if err == nil {
				// One look in ready, and one for every 1,024 entries.
				if len(got) != n || looks < 4 {
					t.Errorf("the callers of %s: %d after %d looks, want %d after 4 or more", name, len(got), looks, n)
				}

				break
			}

			if got != nil || !errors.Is(err, context.Canceled) {
				t.Fatalf("the callers of %s after %d looks: %d, %v; want the error of the context only", name, looks, len(got), err)
			}
		}
	}
}

// startsAt answers the question for a start with these entries.
func startsAt(items []map[string]any) Handler {
	return func(string, json.RawMessage) (any, error) { return items, nil }
}

func TestPrepareEndsWithTheContext(t *testing.T) {
	entry := map[string]any{"name": "f", "kind": KindFunction, "uri": "file:///r/a.ts"}
	c, pos := answeredClient(t, startsAt([]map[string]any{entry, entry}))

	for looks := 0; ; looks++ {
		got, err := c.Prepare(countdownFrom(looks), pos)
		if err == nil {
			// One look in ready, and one behind the answer.
			if len(got) != 2 || looks < 2 {
				t.Errorf("%d entries after %d looks, want 2 after 2 or more", len(got), looks)
			}

			break
		}

		if got != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("after %d looks: %d entries, %v; want the error of the context only", looks, len(got), err)
		}
	}
}

func TestTheStartsAreBounded(t *testing.T) {
	const method = "textDocument/prepareCallHierarchy"

	entry := map[string]any{"name": "f", "kind": KindFunction, "uri": "file:///r/a.ts"}

	for name, tc := range map[string]struct {
		items []map[string]any
		want  string
	}{
		"as many as the bound": {slices.Repeat([]map[string]any{entry}, 100), ""},
		"one more":             {slices.Repeat([]map[string]any{entry}, 101), method + ": an answer with 101 entries"},
		"no uri":               {[]map[string]any{entry, {"name": "f"}}, method + ": an entry of the answer cannot be read"},
		"a path that no file has": {
			[]map[string]any{{"name": "f", "uri": "file:///" + strings.Repeat("d", maxPath)}}, method + ": an entry of the answer cannot be read",
		},
	} {
		c, pos := answeredClient(t, startsAt(tc.items))
		got, err := c.Prepare(context.Background(), pos)

		switch {
		case tc.want == "" && (err != nil || len(got) != len(tc.items)):
			t.Errorf("%s: %d entries, %v; want %d", name, len(got), err, len(tc.items))
		case tc.want != "" && (got != nil || err == nil || err.Error() != tc.want):
			t.Errorf("%s: %d entries, %v; want %q", name, len(got), err, tc.want)
		}
	}
}

// A walk holds up to 5,000 entries: none may keep the message that it came with.
func TestAnEntryDoesNotKeepTheRestOfItsURI(t *testing.T) {
	const fragment = 8 << 20

	heap := func() int64 {
		var m runtime.MemStats

		runtime.GC()
		runtime.ReadMemStats(&m)

		return int64(m.HeapAlloc)
	}
	read := func() []Call {
		text := `{"name": "f", "uri": "file:///r/a.ts#` + strings.Repeat("x", fragment) + `"}`

		got, skipped, err := entries(context.Background(), []map[string]json.RawMessage{{"from": json.RawMessage(text)}}, "from", state{})
		if err != nil || skipped || len(got) != 1 || got[0].Path != "/r/a.ts" {
			t.Fatalf("%d entries, skipped: %v, %v", len(got), skipped, err)
		}

		return got
	}

	before := heap()
	got := read()

	if kept := heap() - before; kept > fragment/2 {
		t.Errorf("an entry with a path of %d bytes keeps %d bytes", len(got[0].Path), kept)
	}

	runtime.KeepAlive(got)
}

// Another request holds the lock of the documents while it sends, for as long as the server does not read.
func TestAnEndedContextWaitsForNoOtherRequest(t *testing.T) {
	for method, ask := range map[string]func(context.Context, *Client, Position) error{
		"textDocument/prepareCallHierarchy": func(ctx context.Context, c *Client, pos Position) error {
			_, err := c.Prepare(ctx, pos)

			return err
		},
		"callHierarchy/incomingCalls": func(ctx context.Context, c *Client, pos Position) error {
			first, err := c.Prepare(ctx, pos)
			if err == nil {
				_, err = c.Callers(ctx, first[0])
			}

			return err
		},
	} {
		ctx, cancel := context.WithCancel(context.Background())
		called := calledBy(1)

		var c *Client

		locked := make(chan struct{})
		c, pos := answeredClient(t, func(asked string, params json.RawMessage) (any, error) {
			if asked == method {
				c.mu.Lock()
				close(locked)
				cancel()
			}

			return called(asked, params)
		})

		done := start(func() error { return ask(ctx, c, pos) })
		<-locked

		// The time only bounds a failure: without the look at the context the question waits for the lock.
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("%s: %v, want the error of the context", method, err)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("%s: the question waits for the lock behind the end of its context", method)
		}

		c.mu.Unlock()
	}
}

// A state from before a change does not hold when it is told, and one that was read meanwhile not behind it.
func TestATellingCountsAtBothEnds(t *testing.T) {
	c, _ := answeredClient(t, nil)
	before := state{doc: &doc{}, told: c.told.Load()}
	end := c.tell()
	during := state{doc: &doc{}, told: c.told.Load()}

	if before.told == during.told {
		t.Error("the beginning of a telling does not count")
	}

	end()

	if err := c.same(during, false); !errors.Is(err, ErrGone) {
		t.Errorf("same = %v, want ErrGone", err)
	}
}

// A question that lies wholly inside of a telling sees it.
func TestATellingUnderWayIsAChange(t *testing.T) {
	var asked atomic.Int64

	called := calledBy(1)
	c, pos := answeredClient(t, func(method string, params json.RawMessage) (any, error) {
		if method == "textDocument/prepareCallHierarchy" {
			asked.Add(1)
		}

		return called(method, params)
	})
	first := prepared(t, c, pos)

	c.telling.Add(1)

	if _, err := c.Callers(context.Background(), first); !errors.Is(err, ErrGone) {
		t.Errorf("Callers during a telling = %v, want ErrGone", err)
	}

	done := start(func() error {
		_, err := c.Prepare(context.Background(), pos)

		return err
	})

	select {
	case err := <-done:
		t.Fatalf("Prepare did not wait for the end of the telling: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	if n := asked.Load(); n != 1 {
		t.Errorf("%d questions, want none during the telling", n)
	}

	c.telling.Add(-1)

	if err := <-done; err != nil {
		t.Error(err)
	}

	if got, err := c.Callers(context.Background(), first); err != nil || len(got) != 1 {
		t.Errorf("Callers behind it = %+v, %v; want one", got, err)
	}
}

func TestAnErrorOfTheServerIsNotTheEndOfAWalk(t *testing.T) {
	called := calledBy(1)
	c, pos := answeredClient(t, func(method string, params json.RawMessage) (any, error) {
		if method == "callHierarchy/incomingCalls" {
			return nil, &RPCError{Code: -32000, Message: "no package"}
		}

		return called(method, params)
	})

	_, err := c.Callers(context.Background(), prepared(t, c, pos))

	var rpcErr *RPCError
	if !errors.As(err, &rpcErr) || errors.Is(err, ErrGone) {
		t.Errorf("Callers = %v, want the error of the server", err)
	}
}

// The file is a pipe that the test fills: sync has read its stamp when it opens it, and does not get on before the
// test has put another file in its place.
func TestAFileThatChangesWhileItIsOpened(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(t *testing.T, path string)
		tells  bool
	}{
		"unchanged": {change: func(*testing.T, string) {}},
		"changed": {tells: true, change: func(t *testing.T, path string) {
			t.Helper()
			put(t, path+".new", "the new text")

			if err := os.Rename(path+".new", path); err != nil {
				t.Fatal(err)
			}
		}},
		"deleted": {tells: true, change: func(t *testing.T, path string) {
			t.Helper()

			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			c, p, root := watchedClient(t)
			path := filepath.Join(root, "a.ts")

			if err := syscall.Mkfifo(path, 0o600); err != nil {
				t.Fatal(err)
			}

			files, err := c.spec.scan(context.Background())
			if err != nil {
				t.Fatal(err)
			}

			c.know(tree{at: time.Now(), files: files})

			done := start(func() error { return c.sync(context.Background(), path) })

			// It opens when sync opens the other end, and sync reads until it is closed.
			w, err := os.OpenFile(path, os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}

			tc.change(t, path)

			if err := w.Close(); err != nil {
				t.Fatal(err)
			}

			p.next(t, "textDocument/didOpen")

			if err := <-done; err != nil {
				t.Fatal(err)
			}

			if told := c.told.Load() != 0; told != tc.tells {
				t.Errorf("the opening is a telling: %v, want %v", told, tc.tells)
			}

			if name != "changed" {
				return
			}

			// The server got the text from before the change.
			done = start(func() error { return c.sync(context.Background(), path) })

			if params := p.next(t, "textDocument/didChange"); !strings.Contains(params, "the new text") {
				t.Errorf("didChange with %s, want the new text", params)
			}

			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}
