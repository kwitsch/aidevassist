// Package llm is the client of the external LLM endpoint (an OpenAI-compatible
// `/v1/chat/completions` route with a bearer token). It is the only way out of the machine for
// language models; only internal/loop may import it (depguard).
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/secret"
)

const maxAnswer = 4 << 20

// defaultReasoningEffort applies to every chat call that does not set its own.
const defaultReasoningEffort = "low"

// Errors of an answer that is not a finished text. Such an answer is never returned as a reply.
var (
	// ErrTruncated is an answer cut at the token limit (finish_reason "length").
	ErrTruncated = errors.New("llm: the answer was cut at the token limit")
	// ErrFiltered is an answer the endpoint withheld or cut (finish_reason "content_filter").
	ErrFiltered = errors.New("llm: the endpoint filtered the answer")
)

// defaultBackoff are the waits before the second and third attempt of a chat call.
var defaultBackoff = []time.Duration{2 * time.Second, 10 * time.Second}

// statusError is a non-200 answer. retryAfter is the wait the endpoint asked for, 0 for none.
type statusError struct {
	code       int
	text       string
	retryAfter time.Duration
}

func (e *statusError) Error() string { return e.text }

// transient reports whether the same request may succeed a moment later: the endpoint is busy, or
// a gateway could not reach a provider.
func (e *statusError) transient() bool {
	switch e.code {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}

	return false
}

// Class names the kind of a failed call without any text of the endpoint: "status <code>",
// "truncated", "filtered", or "" for everything else.
func Class(err error) string {
	var se *statusError

	switch {
	case errors.As(err, &se):
		return fmt.Sprintf("status %d", se.code)
	case errors.Is(err, ErrTruncated):
		return "truncated"
	case errors.Is(err, ErrFiltered):
		return "filtered"
	}

	return ""
}

// Message is one chat message.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Request is one chat call. Model is an alias of the endpoint, for example "auto".
type Request struct {
	Model     string    `json:"model"`
	Messages  []Message `json:"messages"`
	MaxTokens int       `json:"max_tokens,omitempty"`
	// ReasoningEffort is sent as reasoning_effort.
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

// Reply is the answer of a chat call; Model names the model that actually answered.
type Reply struct {
	Model   string
	Content string
}

// Client talks to one endpoint.
type Client struct {
	// URL is the base URL (`llm.url`) without a trailing slash and without /v1.
	URL string
	// TokenFile is `llm.token_file`. The bearer token is read from it on every request, so a rotated
	// token applies at once; empty means the endpoint needs none and no Authorization header is sent.
	TokenFile string
	// Timeout bounds one call, retries and waits included.
	Timeout time.Duration
	// Backoff are the waits between the attempts of a chat call; nil means defaultBackoff.
	Backoff []time.Duration
	// MaxTokens is the max_tokens of requests that set none (`llm.max_tokens`); 0 sends none.
	MaxTokens int
	HTTP      *http.Client
}

// New builds a client of baseURL (`llm.url`, with or without a trailing /v1) whose token lives in tokenFile (`llm.token_file`,
// empty for none). It reads nothing; see secret.Read for the rules the file must meet per request.
func New(baseURL, tokenFile string) (*Client, error) {
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("llm.url must be an http or https URL, got %q", baseURL)
	}

	if u.Host == "" {
		return nil, fmt.Errorf("llm.url %q has no host", baseURL)
	}

	return &Client{URL: strings.TrimSuffix(strings.TrimRight(baseURL, "/"), "/v1"), TokenFile: tokenFile}, nil
}

// Chat sends one chat completion request. An unset MaxTokens becomes the client's, an unset
// ReasoningEffort becomes "low". A transient status (429, 502, 503, 504) is retried with the same
// bytes. An answer that is not finished is an error (ErrTruncated, ErrFiltered).
func (c *Client) Chat(ctx context.Context, req Request) (*Reply, error) {
	if req.MaxTokens == 0 {
		req.MaxTokens = c.MaxTokens
	}

	if req.ReasoningEffort == "" {
		req.ReasoningEffort = defaultReasoningEffort
	}

	var out struct {
		Model   string `json:"model"`
		Choices []struct {
			FinishReason string  `json:"finish_reason"`
			Message      Message `json:"message"`
		} `json:"choices"`
	}

	if c.Timeout > 0 {
		var cancel context.CancelFunc

		ctx, cancel = context.WithTimeout(ctx, c.Timeout)
		defer cancel()
	}

	if err := c.retry(ctx, func() error { return c.do(ctx, http.MethodPost, "/v1/chat/completions", req, &out) }); err != nil {
		return nil, err
	}

	if len(out.Choices) > 0 {
		switch out.Choices[0].FinishReason {
		case "length":
			return nil, ErrTruncated
		case "content_filter":
			return nil, ErrFiltered
		}
	}

	if len(out.Choices) == 0 || out.Choices[0].Message.Content == "" {
		return nil, errors.New("llm: the answer has no content")
	}

	return &Reply{Model: out.Model, Content: out.Choices[0].Message.Content}, nil
}

// retry runs attempt until it succeeds, fails for good or the waits are used up. It never starts a
// wait that does not fit into the time left.
func (c *Client) retry(ctx context.Context, attempt func() error) error {
	waits := c.Backoff
	if waits == nil {
		waits = defaultBackoff
	}

	for _, wait := range waits {
		err := attempt()

		var se *statusError
		if !errors.As(err, &se) || !se.transient() {
			return err
		}

		wait = max(wait, se.retryAfter)
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= wait {
			return err
		}

		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	return attempt()
}

// Models lists the model ids the endpoint offers.
func (c *Client) Models(ctx context.Context) ([]string, error) {
	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}

	if err := c.do(ctx, http.MethodGet, "/v1/models", nil, &out); err != nil {
		return nil, err
	}

	ids := make([]string, 0, len(out.Data))
	for _, m := range out.Data {
		ids = append(ids, m.ID)
	}

	return ids, nil
}

// do sends the request with the token read from TokenFile now. Errors carry the status and the
// endpoint's own error text, never the token and never the request body (it holds prompts).
func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	if c.Timeout > 0 {
		var cancel context.CancelFunc

		ctx, cancel = context.WithTimeout(ctx, c.Timeout)
		defer cancel()
	}

	token, err := secret.Read(c.TokenFile)
	if err != nil {
		return fmt.Errorf("llm: token file: %w", err)
	}

	var body io.Reader

	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("llm: encode request: %w", err)
		}

		body = bytes.NewReader(data)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.URL+path, body) //nolint:gosec // the URL is llm.url from the configuration plus a fixed path
	if err != nil {
		return fmt.Errorf("llm: build request: %w", err)
	}

	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.client().Do(req) //nolint:gosec // the request goes to llm.url from the configuration
	if err != nil {
		return fmt.Errorf("llm: %s %s: %w", method, path, scrub(err, token))
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if err != nil {
		return fmt.Errorf("llm: read answer: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		seconds, _ := strconv.Atoi(resp.Header.Get("Retry-After")) // a date or no header counts as 0

		return &statusError{
			code:       resp.StatusCode,
			text:       fmt.Sprintf("llm: %s %s: status %d%s", method, path, resp.StatusCode, reason(data, token)),
			retryAfter: time.Duration(max(seconds, 0)) * time.Second,
		}
	}

	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("llm: malformed answer: %w", err)
	}

	return nil
}

// client never follows a redirect: it would carry the credential to another host.
func (c *Client) client() *http.Client {
	base := c.HTTP
	if base == nil {
		base = http.DefaultClient
	}

	cp := *base
	cp.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	return &cp
}

// reason extracts the endpoint's error message, without the token, cut to 200 bytes.
func reason(data []byte, token string) string {
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}

	if json.Unmarshal(data, &e) != nil || e.Error.Message == "" {
		return ""
	}

	msg := e.Error.Message
	if token != "" {
		msg = strings.ReplaceAll(msg, token, "<token>")
	}
	if len(msg) > 200 {
		msg = strings.ToValidUTF8(msg[:200], "")
	}

	return ": " + msg
}

func scrub(err error, token string) error {
	if token == "" {
		return err
	}

	return errors.New(strings.ReplaceAll(err.Error(), token, "<token>"))
}
