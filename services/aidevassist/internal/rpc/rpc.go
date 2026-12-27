// Package rpc is the client side of the wrapper-to-daemon protocol: HTTP with JSON bodies over the
// daemon's unix socket. It holds no domain logic.
package rpc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

// EnvSocket overrides the socket path, for tests and for containers without systemd.
const EnvSocket = "AIDEVASSIST_SOCKET"

// maxResponseBody bounds what the client reads from the daemon.
const maxResponseBody = 8 << 20

// ErrUnavailable means the daemon's socket cannot be reached. The client never starts a daemon;
// systemd does, when the socket unit is active.
var ErrUnavailable = errors.New("daemon not reachable")

// Error is an error answer of the daemon.
type Error struct {
	Status  int
	Code    string
	Message string
}

func (e *Error) Error() string { return fmt.Sprintf("%s: %s", e.Code, e.Message) }

// DefaultSocket returns the socket path: $AIDEVASSIST_SOCKET, else the path of the systemd socket unit.
func DefaultSocket() (string, error) {
	if path := os.Getenv(EnvSocket); path != "" {
		return path, nil
	}

	dir := os.Getenv("XDG_RUNTIME_DIR")
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("XDG_RUNTIME_DIR is not set: run inside a user session or set %s", EnvSocket)
	}

	return filepath.Join(dir, "aidevassist", "daemon.sock"), nil
}

// Client talks to the daemon behind one socket.
type Client struct {
	socket string
	http   *http.Client
}

// New returns a client for the daemon at the given socket path.
func New(socket string) *Client {
	return &Client{socket: socket, http: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}}}
}

// Close releases idle connections. An open connection keeps the daemon from its idle exit.
func (c *Client) Close() { c.http.CloseIdleConnections() }

// Health returns the daemon's health.
func (c *Client) Health(ctx context.Context) (*api.Health, error) {
	return call[api.Health](ctx, c, http.MethodGet, "/v1/health", nil)
}

// Status returns the daemon's status.
func (c *Client) Status(ctx context.Context) (*api.Status, error) {
	return call[api.Status](ctx, c, http.MethodGet, "/v1/status", nil)
}

// Explore runs one explore call. Cancelling ctx cancels the call in the daemon.
func (c *Client) Explore(ctx context.Context, req api.ExploreRequest) (*api.ExploreOutput, error) {
	return call[api.ExploreOutput](ctx, c, http.MethodPost, "/v1/explore", req)
}

// Gate runs the gate tool: POST /v1/delegate/gate.
func (c *Client) Gate(ctx context.Context, req api.DelegateRequest[api.GateInput]) (*api.GateOutput, error) {
	return call[api.GateOutput](ctx, c, http.MethodPost, "/v1/delegate/gate", req)
}

// Rank runs the rank tool: POST /v1/delegate/rank.
func (c *Client) Rank(ctx context.Context, req api.DelegateRequest[api.RankInput]) (*api.RankOutput, error) {
	return call[api.RankOutput](ctx, c, http.MethodPost, "/v1/delegate/rank", req)
}

// Judge runs the judge tool: POST /v1/delegate/judge.
func (c *Client) Judge(ctx context.Context, req api.DelegateRequest[api.JudgeInput]) (*api.JudgeOutput, error) {
	return call[api.JudgeOutput](ctx, c, http.MethodPost, "/v1/delegate/judge", req)
}

// Size runs the size tool: POST /v1/delegate/size.
func (c *Client) Size(ctx context.Context, req api.DelegateRequest[api.SizeInput]) (*api.SizeOutput, error) {
	return call[api.SizeOutput](ctx, c, http.MethodPost, "/v1/delegate/size", req)
}

// Triage runs the triage tool: POST /v1/delegate/triage.
func (c *Client) Triage(ctx context.Context, req api.DelegateRequest[api.TriageInput]) (*api.TriageOutput, error) {
	return call[api.TriageOutput](ctx, c, http.MethodPost, "/v1/delegate/triage", req)
}

// Decide asks one System One question: POST /v1/decide.
func (c *Client) Decide(ctx context.Context, req api.DelegateRequest[api.DecideInput]) (*api.DecideOutput, error) {
	return call[api.DecideOutput](ctx, c, http.MethodPost, "/v1/decide", req)
}

// Summarize runs the summarize tool: POST /v1/delegate/summarize.
func (c *Client) Summarize(ctx context.Context, req api.DelegateRequest[api.LoopInput]) (*api.LoopOutput, error) {
	return call[api.LoopOutput](ctx, c, http.MethodPost, "/v1/delegate/summarize", req)
}

// Draft runs the draft tool: POST /v1/delegate/draft.
func (c *Client) Draft(ctx context.Context, req api.DelegateRequest[api.LoopInput]) (*api.LoopOutput, error) {
	return call[api.LoopOutput](ctx, c, http.MethodPost, "/v1/delegate/draft", req)
}

// RunTask runs the run_task tool: POST /v1/delegate/run_task.
func (c *Client) RunTask(ctx context.Context, req api.DelegateRequest[api.LoopInput]) (*api.LoopOutput, error) {
	return call[api.LoopOutput](ctx, c, http.MethodPost, "/v1/delegate/run_task", req)
}

// Advise asks for a second opinion: POST /v1/delegate/advise.
func (c *Client) Advise(ctx context.Context, req api.DelegateRequest[api.AdviseInput]) (*api.AdviseOutput, error) {
	return call[api.AdviseOutput](ctx, c, http.MethodPost, "/v1/delegate/advise", req)
}

// Rejected reports a call the wrapper refused: POST /v1/debug/rejected. The answer has no body.
func (c *Client) Rejected(ctx context.Context, req api.RejectedCall) error {
	return c.do(ctx, http.MethodPost, "/v1/debug/rejected", req, nil)
}

// Config returns the configuration of the daemon, without a project.
func (c *Client) Config(ctx context.Context) (*api.EffectiveConfig, error) {
	return call[api.EffectiveConfig](ctx, c, http.MethodGet, "/v1/config", nil)
}

// call sends in, if any, to path and decodes the answer into a new O.
func call[O any](ctx context.Context, c *Client, method, path string, in any) (*O, error) {
	var out O

	return &out, c.do(ctx, method, path, in, &out)
}

// do sends in, if any, and decodes the answer into out; a nil out expects no body.
func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader

	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("encode request: %w", err)
		}

		body = bytes.NewReader(data)
	}

	// The host is a placeholder; the transport always dials the socket.
	req, err := http.NewRequestWithContext(ctx, method, "http://daemon"+path, body)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}

	req.Header.Set(api.HeaderProtocol, strconv.Itoa(api.Protocol))
	req.Header.Set(api.HeaderBuild, api.Commit)

	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		var opErr *net.OpError
		if errors.As(err, &opErr) && opErr.Op == "dial" {
			return fmt.Errorf("%w at %s: %w; check `systemctl --user status aidevassist.socket`", ErrUnavailable, c.socket, opErr.Err)
		}

		return fmt.Errorf("%s %s: %w; see `journalctl --user-unit aidevassist`", method, path, err)
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody))
	if err != nil {
		return fmt.Errorf("%s %s: read response: %w", method, path, err)
	}

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var failed api.ErrorBody
		if err := json.Unmarshal(data, &failed); err != nil || failed.Error.Code == "" {
			return &Error{Status: resp.StatusCode, Code: api.CodeInternal, Message: fmt.Sprintf("unexpected answer with status %d", resp.StatusCode)}
		}

		return &Error{Status: resp.StatusCode, Code: failed.Error.Code, Message: failed.Error.Message}
	}

	if out == nil {
		return nil
	}

	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%s %s: decode response: %w", method, path, err)
	}

	return nil
}
