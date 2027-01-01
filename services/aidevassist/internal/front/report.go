package front

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

const (
	// maxReport is the largest body of a report: the body limit of the daemon.
	maxReport = 1 << 20
	// reportTimeout bounds one report, and the wait for all of them when the session ends.
	reportTimeout = time.Second
)

type askedKey struct{}

// markAsked notes in ctx that the daemon is asked: it records the call itself then.
func markAsked(ctx context.Context) {
	if asked, ok := ctx.Value(askedKey{}).(*atomic.Bool); ok {
		asked.Store(true)
	}
}

// reporter tells the daemon about calls that the server refused before the daemon was asked: an
// unknown tool, or an input that does not match the schema.
type reporter struct {
	send  func(context.Context, api.RejectedCall) error
	scope scopeFunc
	// opencode reports whether a call comes from an opencode session.
	opencode func(*mcp.CallToolRequest) (string, bool)

	mu     sync.Mutex
	closed bool
	wg     sync.WaitGroup
}

// middleware watches the tool calls. It changes neither result nor error.
func (r *reporter) middleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		call, ok := req.(*mcp.CallToolRequest)
		if !ok || call.Params == nil {
			return next(ctx, method, req)
		}

		asked := &atomic.Bool{}

		res, err := next(context.WithValue(ctx, askedKey{}, asked), method, req)
		if text, refused := refusal(res, err); refused && !asked.Load() {
			arguments := call.Params.Arguments
			if _, ok := r.opencode(call); ok && call.Params.Name == AdviseTool {
				arguments = withoutReferences(arguments)
			}

			r.report(ctx, api.RejectedCall{Scope: r.scope(ctx, call), Tool: call.Params.Name, Arguments: arguments, Error: text})
		}

		return res, err
	}
}

// refusal returns the error text of a failed call.
func refusal(res mcp.Result, err error) (string, bool) {
	if err != nil {
		return err.Error(), true
	}

	out, ok := res.(*mcp.CallToolResult)
	if !ok || out == nil || !out.IsError {
		return "", false
	}

	var texts []string

	for _, c := range out.Content {
		if text, ok := c.(*mcp.TextContent); ok {
			texts = append(texts, text.Text)
		}
	}

	return strings.Join(texts, "\n"), true
}

// references are the fields of an advise call that only the hook of the Claude Code plugin sets.
var references = []string{"session_id", "transcript_path", "agent_id", "caller_model", "tool_use_id"}

// withoutReferences returns the arguments without the reference fields; the rest stays byte for byte.
// Names are compared without regard to case, as encoding/json does. What is no object stays as it is.
func withoutReferences(arguments json.RawMessage) json.RawMessage {
	dec := json.NewDecoder(bytes.NewReader(arguments))

	if open, err := dec.Token(); err != nil || open != json.Delim('{') {
		return arguments
	}

	var kept [][]byte

	removed := false

	for dec.More() {
		from := dec.InputOffset()

		key, err := dec.Token()
		if err != nil {
			return nil
		}

		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil
		}

		name, _ := key.(string)
		if slices.ContainsFunc(references, func(field string) bool { return strings.EqualFold(field, name) }) {
			removed = true

			continue
		}

		kept = append(kept, bytes.TrimLeft(arguments[from:dec.InputOffset()], ", \t\r\n"))
	}

	if !removed {
		return arguments
	}

	return slices.Concat([]byte("{"), bytes.Join(kept, []byte(",")), []byte("}"))
}

// report sends the report in the background, with a limit of its own.
func (r *reporter) report(ctx context.Context, call api.RejectedCall) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.closed {
		return
	}

	r.wg.Go(func() {
		call, ok := fitted(call)
		if !ok {
			return
		}

		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), reportTimeout)
		defer cancel()

		// The report only helps debugging: that it failed is of no use to the caller of the tool.
		_ = r.send(ctx, call)
	})
}

// wait returns when the outstanding reports are finished, at the latest after reportTimeout. No
// report starts after it began.
func (r *reporter) wait() {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()

	done := make(chan struct{})

	go func() {
		r.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(reportTimeout):
	}
}

// fitted replaces the arguments, then the error by a size marker until the body is within the limit
// of the daemon. ok is false when even that is not enough.
func fitted(call api.RejectedCall) (out api.RejectedCall, ok bool) {
	fits := func() bool {
		body, err := json.Marshal(call)

		return err == nil && len(body) <= maxReport
	}

	marker := func(n int) string { return `{"omittedBytes":` + strconv.Itoa(n) + `}` }

	if fits() {
		return call, true
	}

	call.Truncated = true

	if len(call.Arguments) > 0 {
		call.Arguments = json.RawMessage(marker(len(call.Arguments)))
	}

	if fits() {
		return call, true
	}

	call.Error = marker(len(call.Error))

	return call, fits()
}
