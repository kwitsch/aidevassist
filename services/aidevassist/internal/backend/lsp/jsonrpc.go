package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
)

// maxMessage bounds one message from a server.
const maxMessage = 64 << 20

// Handler answers requests and receives notifications from the peer. For a notification the results
// are ignored.
type Handler func(method string, params json.RawMessage) (any, error)

// RPCError is an error answer.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string { return fmt.Sprintf("rpc error %d: %s", e.Code, e.Message) }

type message struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      *json.RawMessage `json:"id,omitempty"`
	Method  string           `json:"method,omitempty"`
	Params  json.RawMessage  `json:"params,omitempty"`
	Result  json.RawMessage  `json:"result,omitempty"`
	Error   *RPCError        `json:"error,omitempty"`
}

type reply struct {
	result json.RawMessage
	err    error
}

// Conn is a JSON-RPC 2.0 connection with Content-Length framing.
type Conn struct {
	rwc     io.ReadWriteCloser
	r       *bufio.Reader
	handler Handler

	// wlock is held by the one writer: a channel with one slot, so that waiting for it can end.
	wlock chan struct{}

	mu      sync.Mutex
	next    int64
	pending map[int64]chan reply
	err     error
	done    chan struct{}
}

// NewConn starts reading from rwc. handler may be nil: every request is then answered with "method
// not found" and notifications are dropped.
func NewConn(rwc io.ReadWriteCloser, handler Handler) *Conn {
	c := &Conn{rwc: rwc, r: bufio.NewReader(rwc), handler: handler, wlock: make(chan struct{}, 1), pending: map[int64]chan reply{}, done: make(chan struct{})}

	go c.readLoop()

	return c
}

// Done is closed when the connection ends.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Err is the reason the connection ended, nil while it is open.
func (c *Conn) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.err
}

// Close ends the connection.
func (c *Conn) Close() error {
	c.fail(errors.New("connection closed"))

	return c.rwc.Close()
}

func (c *Conn) fail(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.err != nil {
		return
	}

	c.err = err
	close(c.done)

	for id, ch := range c.pending {
		ch <- reply{err: err}

		delete(c.pending, id)
	}
}

// Call sends a request and waits for the answer. Cancelling ctx returns at once and tells the peer.
func (c *Conn) Call(ctx context.Context, method string, params, result any) error {
	raw, err := marshal(params)
	if err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}

	ch := make(chan reply, 1)

	c.mu.Lock()
	if c.err != nil {
		err := c.err
		c.mu.Unlock()

		return fmt.Errorf("%s: %w", method, err)
	}

	c.next++
	id := c.next
	c.pending[id] = ch
	c.mu.Unlock()

	if _, err := c.send(ctx, message{ID: rawID(id), Method: method, Params: raw}); err != nil {
		c.forget(id)

		return fmt.Errorf("%s: %w", method, err)
	}

	select {
	case r := <-ch:
		if r.err != nil {
			return fmt.Errorf("%s: %w", method, r.err)
		}

		if result != nil && len(r.result) > 0 {
			if err := json.Unmarshal(r.result, result); err != nil {
				return fmt.Errorf("%s: decode result: %w", method, err)
			}
		}

		return nil
	case <-ctx.Done():
		c.forget(id)

		// Not waited for: the caller returns at once, also when the peer has stopped reading.
		go func() { _ = c.Notify(context.WithoutCancel(ctx), "$/cancelRequest", map[string]int64{"id": id}) }()

		return fmt.Errorf("%s: %w", method, ctx.Err())
	}
}

func (c *Conn) forget(id int64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

// Notify sends a notification. It gives up when ctx ends before the peer has read it; unsent tells
// whether the peer will still get it.
func (c *Conn) Notify(ctx context.Context, method string, params any) error {
	raw, err := marshal(params)
	if err != nil {
		return unsentError{fmt.Errorf("%s: %w", method, err)}
	}

	begun, err := c.send(ctx, message{Method: method, Params: raw})
	if err != nil && !begun {
		return unsentError{err}
	}

	return err
}

// unsentError is the error of a notification whose write had not begun: the peer never gets it. Any
// other error leaves that open, and the message may still arrive (see write).
type unsentError struct{ error }

func (e unsentError) Unwrap() error { return e.error }

// unsent reports whether err says that a notification was not sent and will not be.
func unsent(err error) bool {
	var u unsentError

	return errors.As(err, &u)
}

func rawID(id int64) *json.RawMessage {
	raw := json.RawMessage(strconv.FormatInt(id, 10))

	return &raw
}

// marshal encodes params; nil stays absent.
func marshal(v any) (json.RawMessage, error) {
	if v == nil {
		return nil, nil
	}

	data, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encode params: %w", err)
	}

	return data, nil
}

// errGaveUp is what write answers when its wait was called off.
var errGaveUp = errors.New("gave up writing")

// send writes one message and gives up when ctx ends; see write.
func (c *Conn) send(ctx context.Context, m message) (begun bool, err error) {
	if begun, err = c.write(ctx.Done(), m); !errors.Is(err, errGaveUp) {
		return begun, err
	}

	return begun, ctx.Err()
}

// write writes one message. A peer that does not read blocks the write, so the wait for it ends
// when giveUp is closed or the connection ends. A message whose write has begun is still written
// whole, in the background and with the lock held: the stream stays in step once the peer reads
// again, and the senders behind it wait no longer than they are willing to. begun says whether the
// write has begun: without it the peer gets nothing of the message.
func (c *Conn) write(giveUp <-chan struct{}, m message) (begun bool, err error) {
	m.JSONRPC = "2.0"

	data, err := json.Marshal(m)
	if err != nil {
		return false, err
	}

	frame := append(fmt.Appendf(nil, "Content-Length: %d\r\n\r\n", len(data)), data...)

	select {
	case c.wlock <- struct{}{}:
	case <-giveUp:
		return false, errGaveUp
	case <-c.done:
		return false, c.Err()
	}

	written := make(chan error, 1)

	go func() {
		_, err := c.rwc.Write(frame)

		<-c.wlock

		written <- err
	}()

	select {
	case err := <-written:
		return true, err
	case <-giveUp:
		return true, errGaveUp
	}
}

func (c *Conn) readLoop() {
	for {
		data, err := readFrame(c.r)
		if err != nil {
			c.fail(err)

			return
		}

		var m message
		if err := json.Unmarshal(data, &m); err != nil {
			continue
		}

		switch {
		case m.Method != "" && m.ID != nil:
			go c.serve(m)
		case m.Method != "":
			// In order and before the next message: a progress report that ends must not overtake its
			// begin. A handler of notifications must therefore not block.
			if c.handler != nil {
				_, _ = c.handler(m.Method, m.Params)
			}
		case m.ID != nil:
			c.deliver(m)
		}
	}
}

func (c *Conn) deliver(m message) {
	id, err := strconv.ParseInt(string(*m.ID), 10, 64)
	if err != nil {
		return
	}

	c.mu.Lock()
	ch, ok := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()

	if !ok {
		return
	}

	if m.Error != nil {
		ch <- reply{err: m.Error}

		return
	}

	ch <- reply{result: m.Result}
}

// serve answers a request of the peer.
func (c *Conn) serve(m message) {
	out := message{ID: m.ID}

	var (
		res any
		err error
	)

	if c.handler == nil {
		err = &RPCError{Code: -32601, Message: "method not found: " + m.Method}
	} else {
		res, err = c.handler(m.Method, m.Params)
	}

	if err != nil {
		var rpcErr *RPCError
		if !errors.As(err, &rpcErr) {
			rpcErr = &RPCError{Code: -32603, Message: err.Error()}
		}

		out.Error = rpcErr
	} else if data, mErr := json.Marshal(res); mErr == nil {
		out.Result = data
	}

	if out.Error == nil && out.Result == nil {
		out.Result = json.RawMessage("null")
	}

	// Not bound to any caller: only the end of the connection ends the wait.
	_, _ = c.write(nil, out)
}

func readFrame(r *bufio.Reader) ([]byte, error) {
	length := -1

	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}

		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}

		if name, value, ok := strings.Cut(line, ":"); ok && strings.EqualFold(name, "Content-Length") {
			n, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil || n < 0 || n > maxMessage {
				return nil, fmt.Errorf("invalid Content-Length %q", value)
			}

			length = n
		}
	}

	if length < 0 {
		return nil, errors.New("message without Content-Length")
	}

	data := make([]byte, length)
	if _, err := io.ReadFull(r, data); err != nil {
		return nil, err
	}

	return data, nil
}
