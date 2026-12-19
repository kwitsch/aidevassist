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
	"strings"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/secret"
)

const maxAnswer = 4 << 20

// defaultReasoningEffort applies to every chat call that does not set its own.
const defaultReasoningEffort = "low"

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
	// URL is the base URL (`llm.url`) without a trailing slash.
	URL string
	// Token is sent as a bearer token; empty means none.
	Token   string
	Timeout time.Duration
	// MaxTokens is the max_tokens of requests that set none (`llm.max_tokens`); 0 sends none.
	MaxTokens int
	HTTP      *http.Client
}

// FromFile builds a client. The token is read from path (`llm.token_file`); an empty path means
// the endpoint needs none and no Authorization header is sent. See secret.Read for the file rules.
func FromFile(baseURL, path string) (*Client, error) {
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("llm.url must be an http or https URL, got %q", baseURL)
	}

	if u.Host == "" {
		return nil, fmt.Errorf("llm.url %q has no host", baseURL)
	}

	token, err := secret.Read(path)
	if err != nil {
		return nil, err
	}

	return &Client{URL: strings.TrimRight(baseURL, "/"), Token: token}, nil
}

// Chat sends one chat completion request. An unset MaxTokens becomes the client's, an unset
// ReasoningEffort becomes "low".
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
			Message Message `json:"message"`
		} `json:"choices"`
	}

	if err := c.do(ctx, http.MethodPost, "/v1/chat/completions", req, &out); err != nil {
		return nil, err
	}

	if len(out.Choices) == 0 || out.Choices[0].Message.Content == "" {
		return nil, errors.New("llm: the answer has no content")
	}

	return &Reply{Model: out.Model, Content: out.Choices[0].Message.Content}, nil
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

// do sends the request. Errors carry the status and the endpoint's own error text, never the token
// and never the request body (it holds prompts).
func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	if c.Timeout > 0 {
		var cancel context.CancelFunc

		ctx, cancel = context.WithTimeout(ctx, c.Timeout)
		defer cancel()
	}

	var body io.Reader

	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("llm: encode request: %w", err)
		}

		body = bytes.NewReader(data)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.URL+path, body)
	if err != nil {
		return fmt.Errorf("llm: build request: %w", err)
	}

	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}

	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.client().Do(req)
	if err != nil {
		return fmt.Errorf("llm: %s %s: %w", method, path, scrub(err, c.Token))
	}
	defer resp.Body.Close()

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if err != nil {
		return fmt.Errorf("llm: read answer: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("llm: %s %s: status %d%s", method, path, resp.StatusCode, reason(data, c.Token))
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
		msg = msg[:200]
	}

	return ": " + msg
}

func scrub(err error, token string) error {
	if token == "" {
		return err
	}

	return errors.New(strings.ReplaceAll(err.Error(), token, "<token>"))
}
