package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// peer is the server's end of a client's connection. It reads a message only when the test asks, so
// that a write of the client blocks, as it does with a server that stopped reading.
type peer struct{ r *bufio.Reader }

// deafClient returns a client over a pipe, without a process, and the server's end of the pipe.
func deafClient(t *testing.T, spec Spec) (*Client, *peer) {
	t.Helper()

	a, b := net.Pipe()
	c := &Client{spec: spec, conn: NewConn(a, nil), exited: make(chan struct{}), docs: map[string]*doc{}, progress: map[string]bool{}}

	t.Cleanup(func() { _ = c.conn.Close(); _ = b.Close() })

	return c, &peer{r: bufio.NewReader(b)}
}

// next reads the next message of the client, which must be method, and returns its params.
func (p *peer) next(t *testing.T, method string) string {
	t.Helper()

	type frame struct {
		data []byte
		err  error
	}

	got := make(chan frame, 1)

	go func() {
		data, err := readFrame(p.r)
		got <- frame{data, err}
	}()

	select {
	case f := <-got:
		var m message
		if f.err != nil || json.Unmarshal(f.data, &m) != nil || m.Method != method {
			t.Fatalf("message = %s, %v; want %s", f.data, f.err, method)
		}

		return string(m.Params)
	case <-time.After(2 * time.Second):
		t.Fatalf("no %s reached the server", method)

		return ""
	}
}

// start runs fn next to the test, which reads what fn sends.
func start(fn func() error) <-chan error {
	done := make(chan error, 1)

	go func() { done <- fn() }()

	return done
}

// refreshing runs a refresh next to the test, which reads what it sends.
func refreshing(c *Client) <-chan struct{} {
	done := make(chan struct{})

	go func() {
		c.refresh(context.Background())
		close(done)
	}()

	return done
}

// jam leaves a message half written: the peer does not read it, so it holds the write lock, and a
// message behind it cannot begin.
func jam(t *testing.T, c *Client) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := start(func() error { return c.conn.Notify(ctx, "jam", nil) })

	for deadline := time.Now().Add(2 * time.Second); len(c.conn.wlock) == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the write lock was not taken")
		}
	}

	cancel()

	if err := <-done; !errors.Is(err, context.Canceled) || unsent(err) {
		t.Fatalf("jam: %v, unsent: %v; want the cancellation of a message that still arrives", err, unsent(err))
	}
}

// ended is a context that has ended: a message that has to wait for the write lock is not sent.
func ended() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	return ctx
}

func put(t *testing.T, path, text string) {
	t.Helper()

	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// open opens path in the server.
func open(t *testing.T, c *Client, p *peer, path string) {
	t.Helper()

	done := start(func() error { return c.sync(context.Background(), path) })

	p.next(t, "textDocument/didOpen")

	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// A notification tells whether the peer still gets it: one whose write has begun arrives once the
// peer reads again, one that had to wait behind it or could not be encoded never does.
func TestNotifyTellsWhetherTheMessageWasSent(t *testing.T) {
	c, p := deafClient(t, Spec{})

	jam(t, c)

	if err := c.conn.Notify(ended(), "behind", nil); !errors.Is(err, context.Canceled) || !unsent(err) {
		t.Errorf("a message behind a blocked one: %v, unsent: %v; want the cancellation of a message that was not sent", err, unsent(err))
	}

	if err := c.conn.Notify(context.Background(), "broken", make(chan int)); !unsent(err) {
		t.Errorf("a message that cannot be encoded: %v, want it marked as not sent", err)
	}

	p.next(t, "jam")

	done := start(func() error { return c.conn.Notify(context.Background(), "after", nil) })

	// Neither of the two in between arrives.
	p.next(t, "after")

	if err := <-done; err != nil || unsent(err) {
		t.Errorf("a message that was read: %v", err)
	}
}

// A document whose didOpen was not sent is not open: the next request opens it.
func TestADocumentWhoseDidOpenWasNotSentIsOpenedByTheNextSync(t *testing.T) {
	c, p := deafClient(t, Spec{MaxOpenDocs: 8})
	path := filepath.Join(t.TempDir(), "a.ts")
	put(t, path, "one")

	jam(t, c)

	if err := c.sync(ended(), path); !errors.Is(err, context.Canceled) {
		t.Fatalf("sync = %v, want the cancellation", err)
	}

	if n := c.OpenDocuments(); n != 0 {
		t.Errorf("%d documents open after a didOpen that was not sent, want 0", n)
	}

	p.next(t, "jam")

	done := start(func() error { return c.sync(context.Background(), path) })

	if params := p.next(t, "textDocument/didOpen"); !strings.Contains(params, `"version":1`) || !strings.Contains(params, `"text":"one"`) {
		t.Errorf("didOpen params = %s", params)
	}

	if err := <-done; err != nil || c.OpenDocuments() != 1 {
		t.Errorf("sync = %v, %d documents open; want the document open", err, c.OpenDocuments())
	}
}

// A change whose didChange was not sent is still to be sent, with the version that follows the one
// the server has.
func TestAChangeWhoseDidChangeWasNotSentIsSentByTheNextSync(t *testing.T) {
	c, p := deafClient(t, Spec{MaxOpenDocs: 8})
	path := filepath.Join(t.TempDir(), "a.ts")
	put(t, path, "one")
	open(t, c, p, path)

	put(t, path, "two, and longer")
	jam(t, c)

	if err := c.sync(ended(), path); !errors.Is(err, context.Canceled) {
		t.Fatalf("sync = %v, want the cancellation", err)
	}

	p.next(t, "jam")

	done := start(func() error { return c.sync(context.Background(), path) })

	if params := p.next(t, "textDocument/didChange"); !strings.Contains(params, `"version":2`) || !strings.Contains(params, `"text":"two, and longer"`) {
		t.Errorf("didChange params = %s, want version 2 and the new text", params)
	}

	if err := <-done; err != nil {
		t.Error(err)
	}
}

// A document whose didClose was not sent stays open, and no other one is opened beyond the cap; the
// next request closes it.
func TestADocumentWhoseDidCloseWasNotSentStaysOpenUntilTheNextSync(t *testing.T) {
	c, p := deafClient(t, Spec{MaxOpenDocs: 1})
	dir := t.TempDir()
	first, second := filepath.Join(dir, "a.ts"), filepath.Join(dir, "b.ts")
	put(t, first, "a")
	put(t, second, "b")
	open(t, c, p, first)

	jam(t, c)

	if err := c.sync(ended(), second); !errors.Is(err, context.Canceled) {
		t.Fatalf("sync = %v, want the cancellation", err)
	}

	if !c.isOpen(first) || c.isOpen(second) {
		t.Errorf("a.ts open: %v, b.ts open: %v; want what the server knows: a.ts only", c.isOpen(first), c.isOpen(second))
	}

	p.next(t, "jam")

	done := start(func() error { return c.sync(context.Background(), second) })

	if params := p.next(t, "textDocument/didClose"); !strings.Contains(params, "/a.ts") {
		t.Errorf("didClose params = %s, want a.ts", params)
	}

	if params := p.next(t, "textDocument/didOpen"); !strings.Contains(params, "/b.ts") {
		t.Errorf("didOpen params = %s, want b.ts", params)
	}

	if err := <-done; err != nil || c.isOpen(first) || !c.isOpen(second) {
		t.Errorf("sync = %v, a.ts open: %v, b.ts open: %v; want b.ts only", err, c.isOpen(first), c.isOpen(second))
	}
}

// watchedClient returns a client that watches the files of a fresh root, with the names in it as
// the state the server knows.
func watchedClient(t *testing.T, openChanged bool, names ...string) (*Client, *peer, string) {
	t.Helper()

	root := t.TempDir()
	for _, name := range names {
		put(t, filepath.Join(root, name), name)
	}

	spec := Spec{Root: root, MaxOpenDocs: 8, OpenChanged: openChanged, Files: func(context.Context) ([]string, error) {
		paths, err := filepath.Glob(filepath.Join(root, "*.ts"))
		for i := range paths {
			paths[i] = filepath.Base(paths[i])
		}

		return paths, err
	}}

	c, p := deafClient(t, spec)

	files, err := spec.scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	c.tree = tree{files: files}

	return c, p, root
}

// File events that were not sent are still to be sent, and so are the changes to open documents
// that go with them.
func TestFileEventsThatWereNotSentAreSentByTheNextRefresh(t *testing.T) {
	c, p, root := watchedClient(t, false, "a.ts", "b.ts", "gone.ts")
	open(t, c, p, filepath.Join(root, "a.ts"))
	open(t, c, p, filepath.Join(root, "gone.ts"))

	put(t, filepath.Join(root, "a.ts"), "a changed")
	put(t, filepath.Join(root, "b.ts"), "b changed")

	if err := os.Remove(filepath.Join(root, "gone.ts")); err != nil {
		t.Fatal(err)
	}

	jam(t, c)
	c.refresh(ended())

	if !c.isOpen(filepath.Join(root, "gone.ts")) {
		t.Error("gone.ts counts as closed after a didClose that was not sent")
	}

	p.next(t, "jam")

	// Also after the window in which a look at the files counts as current.
	time.Sleep(ScanWindow)

	done := refreshing(c)

	if params := p.next(t, "textDocument/didChange"); !strings.Contains(params, "/a.ts") || !strings.Contains(params, `"text":"a changed"`) {
		t.Errorf("didChange params = %s, want the new text of a.ts", params)
	}

	if params := p.next(t, "textDocument/didClose"); !strings.Contains(params, "/gone.ts") {
		t.Errorf("didClose params = %s, want gone.ts", params)
	}

	params := p.next(t, "workspace/didChangeWatchedFiles")
	for _, want := range []string{`{"type":2,"uri":"file://` + root + `/a.ts"}`, `{"type":2,"uri":"file://` + root + `/b.ts"}`, `{"type":3,"uri":"file://` + root + `/gone.ts"}`} {
		if !strings.Contains(params, want) {
			t.Errorf("didChangeWatchedFiles params = %s, want %s", params, want)
		}
	}

	<-done

	if c.isOpen(filepath.Join(root, "gone.ts")) {
		t.Error("gone.ts is still open")
	}
}

// A server without file events hears of a change through the opened file: one that was not opened
// is still to be opened.
func TestAChangedFileThatWasNotOpenedIsOpenedByTheNextRefresh(t *testing.T) {
	c, p, root := watchedClient(t, true, "a.ts")
	put(t, filepath.Join(root, "a.ts"), "a changed")

	jam(t, c)
	c.refresh(ended())
	p.next(t, "jam")

	time.Sleep(ScanWindow)

	done := refreshing(c)

	if params := p.next(t, "textDocument/didOpen"); !strings.Contains(params, "/a.ts") {
		t.Errorf("didOpen params = %s, want a.ts", params)
	}

	<-done
}
