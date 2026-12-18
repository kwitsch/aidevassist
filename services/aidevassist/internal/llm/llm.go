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
	"os"
	"strings"
	"time"
)

const maxAnswer = 4 << 20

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
}

// Reply is the answer of a chat call; Model names the model that actually answered.
type Reply struct {
	Model   string
	Content string
}

// Client talks to one endpoint.
type Client struct {
	// URL is the base URL (`llm.url`) without a trailing slash.
	URL     string
	Token   string
	Timeout time.Duration
	HTTP    *http.Client
}

// FromFile builds a client with the token read from path (`llm.token_file`). The file must not be
// accessible to group or others, like an ssh key; the token itself never appears in an error.
func FromFile(baseURL, path string) (*Client, error) {
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("llm.url must be an http or https URL, got %q", baseURL)
	}

	if u.Host == "" {
		return nil, fmt.Errorf("llm.url %q has no host", baseURL)
	}

	if path == "" {
		return nil, errors.New("llm.token_file is not set: the endpoint needs an access token in a private file")
	}

	fi, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("read the token file: %w", err)
	}

	if m := fi.Mode().Perm(); m&0o077 != 0 {
		return nil, fmt.Errorf("token file %s has mode %04o; it must not be accessible to group or others (chmod 600)", path, m)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the token file: %w", err)
	}

	token := strings.TrimSpace(string(data))
	if token == "" {
		return nil, fmt.Errorf("token file %s is empty", path)
	}

	return &Client{URL: strings.TrimRight(baseURL, "/"), Token: token}, nil
}

// Chat sends one chat completion request.
func (c *Client) Chat(ctx context.Context, req Request) (*Reply, error) {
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

	req.Header.Set("Authorization", "Bearer "+c.Token)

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

	msg := strings.ReplaceAll(e.Error.Message, token, "<token>")
	if len(msg) > 200 {
		msg = msg[:200]
	}

	return ": " + msg
}

func scrub(err error, token string) error {
	return errors.New(strings.ReplaceAll(err.Error(), token, "<token>"))
}
