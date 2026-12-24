package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

// pair returns a client connection and a server connection joined by a pipe.
func pair(t *testing.T, serverHandler Handler, clientHandler Handler) (client, server *Conn) {
	t.Helper()

	a, b := net.Pipe()
	client, server = NewConn(a, clientHandler), NewConn(b, serverHandler)

	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })

	return client, server
}

func echo(method string, params json.RawMessage) (any, error) {
	switch method {
	case "echo":
		return params, nil
	case "fail":
		return nil, &RPCError{Code: -32000, Message: "failed on purpose"}
	}

	return nil, &RPCError{Code: -32601, Message: "method not found: " + method}
}

func TestCallRoundTrip(t *testing.T) {
	c, _ := pair(t, echo, nil)

	var out struct{ N int }
	if err := c.Call(context.Background(), "echo", map[string]int{"N": 7}, &out); err != nil || out.N != 7 {
		t.Errorf("out %+v, err %v", out, err)
	}
}

func TestErrorsComeBackAsRPCError(t *testing.T) {
	c, _ := pair(t, echo, nil)

	var rpcErr *RPCError
	if err := c.Call(context.Background(), "fail", nil, nil); !errors.As(err, &rpcErr) || rpcErr.Code != -32000 || !strings.Contains(err.Error(), "failed on purpose") {
		t.Errorf("err = %v", err)
	}
}

func TestConcurrentCallsAreMatchedByID(t *testing.T) {
	c, _ := pair(t, echo, nil)

	errs := make(chan error, 20)

	for i := range 20 {
		go func() {
			var out int

			err := c.Call(context.Background(), "echo", i, &out)
			if err == nil && out != i {
				err = errors.New("answer for another call")
			}

			errs <- err
		}()
	}

	for range 20 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
}

func TestServerRequestsAreAnsweredByTheHandler(t *testing.T) {
	var got string

	clientHandler := func(method string, _ json.RawMessage) (any, error) {
		got = method

		return []any{nil}, nil
	}

	_, server := pair(t, nil, clientHandler)

	var out []any
	if err := server.Call(context.Background(), "workspace/configuration", nil, &out); err != nil || got != "workspace/configuration" || len(out) != 1 {
		t.Errorf("got %q, out %v, err %v", got, out, err)
	}
}

func TestUnknownServerRequestGetsMethodNotFound(t *testing.T) {
	_, server := pair(t, nil, nil)

	var rpcErr *RPCError
	if err := server.Call(context.Background(), "nope", nil, nil); !errors.As(err, &rpcErr) || rpcErr.Code != -32601 {
		t.Errorf("err = %v, want method not found", err)
	}
}

func TestCancelledCallReturnsAndSendsCancelRequest(t *testing.T) {
	cancelled := make(chan json.RawMessage, 1)
	block := make(chan struct{})

	handler := func(method string, params json.RawMessage) (any, error) {
		if method == "$/cancelRequest" {
			cancelled <- params
			close(block)

			return nil, nil
		}

		<-block

		return nil, nil
	}

	c, _ := pair(t, handler, nil)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)

	go func() { done <- c.Call(ctx, "slow", nil, nil) }()

	time.Sleep(20 * time.Millisecond)
	cancel()

	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want canceled", err)
	}

	select {
	case p := <-cancelled:
		if !strings.Contains(string(p), `"id"`) {
			t.Errorf("cancel params = %s", p)
		}
	case <-time.After(2 * time.Second):
		t.Error("no $/cancelRequest was sent")
	}
}

func TestNotificationsReachTheHandlerWithoutAnAnswer(t *testing.T) {
	seen := make(chan string, 1)

	c, _ := pair(t, func(method string, _ json.RawMessage) (any, error) {
		seen <- method

		return nil, nil
	}, nil)

	if err := c.Notify(context.Background(), "initialized", struct{}{}); err != nil {
		t.Fatal(err)
	}

	select {
	case m := <-seen:
		if m != "initialized" {
			t.Errorf("method = %s", m)
		}
	case <-time.After(2 * time.Second):
		t.Error("notification not delivered")
	}
}

func TestClosedConnectionFailsPendingAndFutureCalls(t *testing.T) {
	c, server := pair(t, func(string, json.RawMessage) (any, error) { select {} }, nil)

	done := make(chan error, 1)

	go func() { done <- c.Call(context.Background(), "hang", nil, nil) }()

	time.Sleep(20 * time.Millisecond)

	_ = server.Close()

	select {
	case err := <-done:
		if err == nil {
			t.Error("pending call returned no error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("pending call was not released")
	}

	select {
	case <-c.Done():
	case <-time.After(2 * time.Second):
		t.Error("Done() not closed")
	}

	if err := c.Call(context.Background(), "echo", nil, nil); err == nil {
		t.Error("call on a closed connection succeeded")
	}
}

func TestFramingRejectsGarbage(t *testing.T) {
	a, b := net.Pipe()
	c := NewConn(a, nil)

	defer func() { _ = c.Close() }()

	go func() { _, _ = b.Write([]byte("Content-Length: nope\r\n\r\n")) }()

	select {
	case <-c.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("a broken header did not end the connection")
	}

	if c.Err() == nil {
		t.Error("Err() is nil after a framing error")
	}
}

// Params that cannot be encoded must not go out as a request without params.
func TestParamsThatCannotBeEncodedAreAnError(t *testing.T) {
	c, _ := pair(t, echo, nil)

	if err := c.Call(context.Background(), "echo", make(chan int), nil); err == nil || !strings.Contains(err.Error(), "unsupported type") {
		t.Errorf("Call: err = %v, want the encoding error", err)
	}

	if err := c.Notify(context.Background(), "echo", make(chan int)); err == nil || !strings.Contains(err.Error(), "unsupported type") {
		t.Errorf("Notify: err = %v, want the encoding error", err)
	}
}

// A peer that stopped reading must not hold a sender beyond its context, and the message that was
// being written must still arrive whole.
func TestSendGivesUpWithItsContextWhenThePeerDoesNotRead(t *testing.T) {
	a, b := net.Pipe()
	c := NewConn(a, nil)

	t.Cleanup(func() { _ = c.Close(); _ = b.Close() })

	send := func(what string, fn func(ctx context.Context) error) {
		t.Helper()

		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()

		done := make(chan error, 1)

		go func() { done <- fn(ctx) }()

		select {
		case err := <-done:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("%s: err = %v, want the deadline", what, err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s is held by a peer that does not read", what)
		}
	}

	send("a call", func(ctx context.Context) error { return c.Call(ctx, "first", nil, nil) })
	send("a notification behind it", func(ctx context.Context) error { return c.Notify(ctx, "second", nil) })

	data, err := readFrame(bufio.NewReader(b))
	if err != nil || !strings.Contains(string(data), `"method":"first"`) {
		t.Errorf("frame = %s, err = %v; want the whole first message", data, err)
	}
}
