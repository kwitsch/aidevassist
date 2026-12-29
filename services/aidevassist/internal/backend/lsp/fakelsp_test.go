package lsp_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
)

// item is an entry of the call hierarchy: a function in a file of its own.
func item(name string, line, char int) map[string]any {
	at := map[string]int{"line": line, "character": char}
	place := map[string]any{"start": at, "end": at}

	return map[string]any{"name": name, "kind": 12, "uri": "file:///r/" + name + ".ts", "range": place, "selectionRange": place}
}

// relations is an answer about callers, with the end "from", or about callees, with "to".
func relations(end string, items ...map[string]any) []any {
	out := make([]any, 0, len(items))
	for _, it := range items {
		out = append(out, map[string]any{end: it, "fromRanges": []any{}})
	}

	return out
}

// aside runs something next to the test.
func aside(run func() error) <-chan error {
	done := make(chan error, 1)

	go func() { done <- run() }()

	return done
}

// asking asks a question next to the test.
func asking[A, T any](ask func(context.Context, A) ([]T, error), of A) <-chan error {
	return aside(func() error {
		_, err := ask(context.Background(), of)

		return err
	})
}

// answer asks a question that has an answer.
func answer[A, T any](t *testing.T, ask func(context.Context, A) ([]T, error), of A) []T {
	t.Helper()

	got, err := ask(context.Background(), of)
	if err != nil {
		t.Fatal(err)
	}

	return got
}

// wantWaiting fails when a question has its answer already.
func wantWaiting(t *testing.T, done <-chan error) {
	t.Helper()

	select {
	case err := <-done:
		t.Fatalf("the question has its answer (%v), want it to wait", err)
	case <-time.After(50 * time.Millisecond):
	}
}

// waitLogged waits until the server has n messages of a method in its log.
func waitLogged(t *testing.T, logPath, method string, n int) {
	t.Helper()
	waitUntil(t, func() bool { return count(readLog(t, logPath), method) >= n })
}

func appendTo(t *testing.T, path, text string) {
	t.Helper()

	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

// report lets the server report that a work begins or ends; path is what the script names as progress.
func report(t *testing.T, path, kind, title string) {
	t.Helper()

	line, err := json.Marshal(map[string]any{"token": "w", "value": map[string]string{"kind": kind, "title": title}})
	if err != nil {
		t.Fatal(err)
	}

	appendTo(t, path, string(line)+"\n")
}

func TestTheFakeServerAnswersByItem(t *testing.T) {
	c, dir, _ := startFake(t, map[string]any{
		"results": map[string]any{
			"textDocument/prepareCallHierarchy": []any{item("target", 1, 16)},
			"callHierarchy/incomingCalls":       relations("from", item("any", 3, 0)),
			"callHierarchy/outgoingCalls":       relations("to", item("any", 3, 0)),
		},
		"itemResults": map[string]any{
			"callHierarchy/incomingCalls": map[string]any{"target": relations("from", item("own", 5, 2))},
			"callHierarchy/outgoingCalls": map[string]any{"other": relations("to", item("own", 5, 2))},
		},
	}, nil)
	pos := lsp.Position{Path: filepath.Join(dir, "a.ts")}

	if in := answer(t, c.Incoming, pos); len(in) != 1 || in[0].Name != "own" {
		t.Errorf("incoming = %+v, want the result of the item", in)
	}

	if out := answer(t, c.Outgoing, pos); len(out) != 1 || out[0].Name != "any" {
		t.Errorf("outgoing = %+v, want the result of the method", out)
	}
}

func TestTheFakeServerHoldsAnAnswerBack(t *testing.T) {
	release := filepath.Join(t.TempDir(), "release")
	c, dir, logPath := startFake(t, map[string]any{"holds": map[string]string{"textDocument/references": release}}, nil)
	pos := lsp.Position{Path: filepath.Join(dir, "a.ts")}

	done := asking(c.References, pos)
	waitLogged(t, logPath, "textDocument/references", 1)

	// Other requests are answered meanwhile.
	answer(t, c.Definition, pos)
	wantWaiting(t, done)
	write(t, release, "")

	if err := <-done; err != nil {
		t.Error(err)
	}
}

func TestTheFakeServerReportsProgressOnDemand(t *testing.T) {
	reports := filepath.Join(t.TempDir(), "progress")
	c, dir, logPath := startFake(t, map[string]any{"progress": reports}, nil)

	appendTo(t, reports, `{"token":"w",`)
	time.Sleep(50 * time.Millisecond)

	if n := count(readLog(t, logPath), "$/progress"); n != 0 {
		t.Errorf("%d reports for a line that is not complete", n)
	}

	appendTo(t, reports, `"value":{"kind":"begin","title":"loading"}}`+"\n")
	waitLogged(t, logPath, "$/progress", 1)

	// The first question opens the file and waits for the work.
	done := asking(c.References, lsp.Position{Path: filepath.Join(dir, "a.ts")})

	time.Sleep(300 * time.Millisecond)
	wantWaiting(t, done)
	report(t, reports, "end", "")
	waitLogged(t, logPath, "$/progress", 2)

	if err := <-done; err != nil {
		t.Error(err)
	}
}

func TestTheFakeServerLogsWhenAMessageArrived(t *testing.T) {
	before := time.Now().UnixMicro()
	_, _, logPath := startFake(t, map[string]any{}, nil)

	waitLogged(t, logPath, "initialized", 1)

	for _, e := range readLog(t, logPath) {
		if e.Time < before {
			t.Errorf("%s arrived at %d, want a time from %d on", e.Method, e.Time, before)
		}
	}
}
