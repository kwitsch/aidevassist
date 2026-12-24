// Package embed is the client of the embedding endpoint (OpenAI-compatible `/v1/embeddings`).
package embed

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	maxAnswer = 64 << 20
	// batch is the number of texts in one request.
	batch = 64
	// maxText keeps a text below the 2048 tokens a server commonly takes.
	maxText = 4000
)

// noRedirect follows no redirect: it would send the texts to a host that the egress decision did not
// look at. The redirect itself comes back as the answer, a status that is not 200.
var noRedirect = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// Client talks to one endpoint.
type Client struct {
	// URL is the base URL (`embed.url`), with or without a trailing /v1.
	URL     string
	Model   string
	Timeout time.Duration
}

// Embed returns one vector per text, in order. Long texts are cut.
func (c *Client) Embed(ctx context.Context, texts []string) ([][]float64, error) {
	if c.Timeout > 0 {
		var cancel context.CancelFunc

		ctx, cancel = context.WithTimeout(ctx, c.Timeout)
		defer cancel()
	}

	out := make([][]float64, 0, len(texts))

	for start := 0; start < len(texts); start += batch {
		part := make([]string, 0, batch)

		for _, t := range texts[start:min(start+batch, len(texts))] {
			if len(t) > maxText {
				t = strings.ToValidUTF8(t[:maxText], "")
			}

			part = append(part, t)
		}

		vectors, err := c.post(ctx, part)
		if err != nil {
			return nil, err
		}

		out = append(out, vectors...)
	}

	return out, nil
}

func (c *Client) post(ctx context.Context, texts []string) ([][]float64, error) {
	body, err := json.Marshal(map[string]any{"model": c.Model, "input": texts})
	if err != nil {
		return nil, err
	}

	url := strings.TrimSuffix(strings.TrimRight(c.URL, "/"), "/v1") + "/v1/embeddings"

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}

	req.Header.Set("Content-Type", "application/json")

	res, err := noRedirect.Do(req)
	if err != nil {
		return nil, fmt.Errorf("embedding endpoint: %w", err)
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("embedding endpoint: status %d", res.StatusCode)
	}

	var answer struct {
		Data []struct {
			Index     *int      `json:"index"`
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
	}

	if err := json.NewDecoder(io.LimitReader(res.Body, maxAnswer)).Decode(&answer); err != nil {
		return nil, fmt.Errorf("embedding endpoint: malformed answer: %w", err)
	}

	out := make([][]float64, len(texts))

	for i, d := range answer.Data {
		if d.Index != nil {
			i = *d.Index
		}

		if i < 0 || i >= len(out) {
			return nil, errors.New("embedding endpoint: answer to an unknown text")
		}

		out[i] = d.Embedding
	}

	for _, v := range out {
		if len(v) == 0 || len(v) != len(out[0]) {
			return nil, errors.New("embedding endpoint: the answer misses texts")
		}
	}

	return out, nil
}
