package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync/atomic"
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

func TestReadingManyStartsEndsWithTheContext(t *testing.T) {
	const n = 3 * lookEvery

	items := slices.Repeat([]map[string]any{{"name": "f", "kind": KindFunction, "uri": "file:///r/a.ts"}}, n)
	c, pos := answeredClient(t, func(string, json.RawMessage) (any, error) { return items, nil })

	for looks := 0; ; looks++ {
		got, err := c.Prepare(countdownFrom(looks), pos)
		if err == nil {
			// One look in ready, one behind the answer, and one for every 1,024 entries.
			if len(got) != n || looks < 5 {
				t.Errorf("%d entries after %d looks, want %d after 5 or more", len(got), looks, n)
			}

			break
		}

		if got != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("after %d looks: %d entries, %v; want the error of the context only", looks, len(got), err)
		}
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
