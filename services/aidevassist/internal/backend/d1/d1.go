// Package d1 is the client of the decision model (`/v1/systemone`). It scores how relevant a hit is
// for a task. Verdicts are cached, concurrency is bounded, and a failing endpoint is left alone for
// a cooldown so that a missing model costs one failed request, not one per call.
package d1

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxAnswer   = 1 << 20
	defaultTTL  = 30 * time.Minute
	defaultKeep = 2048
)

// ErrCoolingDown is returned while a recent failure keeps the client from calling the endpoint.
var ErrCoolingDown = errors.New("decision model unavailable (cooling down after an error)")

// Client talks to the decision model. The zero value of the optional fields picks the defaults.
type Client struct {
	// URL is the base URL (`s1.url`).
	URL     string
	Timeout time.Duration
	// Limit bounds concurrent requests over all calls; 0 means 1.
	Limit int
	// Cooldown is how long a failure keeps the endpoint closed; 0 means 15 s.
	Cooldown time.Duration
	// TTL and Keep bound the verdict cache; 0 means 30 min and 2048 entries.
	TTL  time.Duration
	Keep int
	HTTP *http.Client

	once sync.Once
	sem  chan struct{}

	mu       sync.Mutex
	verdicts map[string]*list.Element
	lru      *list.List
	model    string
	downTill time.Time
	stats    Stats
}

// Stats are counters for the daemon's status and KPIs.
type Stats struct {
	Requests, Failures, Hits, Misses int64
}

type verdict struct {
	key   string
	score float64
	until time.Time
}

type wireItem struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

type wireRequest struct {
	Task  string     `json:"task"`
	Query string     `json:"query"`
	Items []wireItem `json:"items"`
}

type wireScore struct {
	ID    string  `json:"id"`
	Score float64 `json:"score"`
}

type wireResponse struct {
	Model  string      `json:"model"`
	Scores []wireScore `json:"scores"`
}

func (c *Client) init() {
	c.once.Do(func() {
		c.sem = make(chan struct{}, max(c.Limit, 1))
		c.verdicts = map[string]*list.Element{}
		c.lru = list.New()
	})
}

// Stats returns the counters.
func (c *Client) Stats() Stats {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.stats
}

// Score returns one relevance score in [0,1] for each item, in order. Items with a cached verdict
// are not sent again.
func (c *Client) Score(ctx context.Context, task, query string, items []string) ([]float64, error) {
	c.init()

	scores := make([]float64, len(items))
	keys := make([]string, len(items))

	var ask []wireItem

	c.mu.Lock()
	model := c.model

	for i, text := range items {
		keys[i] = cacheKey(task, query, text, model)

		if v, ok := c.cached(keys[i]); ok {
			scores[i] = v
			c.stats.Hits++

			continue
		}

		c.stats.Misses++
		ask = append(ask, wireItem{ID: strconv.Itoa(i), Text: text})
	}

	c.mu.Unlock()

	if len(ask) == 0 {
		return scores, nil
	}

	resp, err := c.request(ctx, wireRequest{Task: task, Query: query, Items: ask})
	if err != nil {
		return nil, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.model = resp.Model

	for _, s := range resp.Scores {
		i, _ := strconv.Atoi(s.ID)
		scores[i] = s.Score
		// Keyed with the model that answered, so a model change starts a new set of verdicts.
		c.store(cacheKey(task, query, items[i], resp.Model), s.Score)
	}

	return scores, nil
}

func (c *Client) request(ctx context.Context, body wireRequest) (*wireResponse, error) {
	c.mu.Lock()
	if time.Now().Before(c.downTill) {
		c.mu.Unlock()

		return nil, ErrCoolingDown
	}

	c.stats.Requests++
	c.mu.Unlock()

	select {
	case c.sem <- struct{}{}:
		defer func() { <-c.sem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	resp, err := c.post(ctx, body)
	if err != nil {
		// A caller that gave up says nothing about the endpoint.
		if ctx.Err() == nil {
			c.fail()
		}

		return nil, err
	}

	return resp, nil
}

func (c *Client) fail() {
	cool := c.Cooldown
	if cool == 0 {
		cool = 15 * time.Second
	}

	c.mu.Lock()
	c.stats.Failures++
	c.downTill = time.Now().Add(cool)
	c.mu.Unlock()
}

func (c *Client) post(ctx context.Context, body wireRequest) (*wireResponse, error) {
	if c.Timeout > 0 {
		var cancel context.CancelFunc

		ctx, cancel = context.WithTimeout(ctx, c.Timeout)
		defer cancel()
	}

	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.URL, "/")+"/v1/systemone", bytes.NewReader(data))
	if err != nil {
		return nil, err
	}

	req.Header.Set("Content-Type", "application/json")

	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}

	res, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("decision model: %w", err)
	}

	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("decision model: status %d", res.StatusCode)
	}

	var out wireResponse
	if err := json.NewDecoder(io.LimitReader(res.Body, maxAnswer)).Decode(&out); err != nil {
		return nil, fmt.Errorf("decision model: malformed answer: %w", err)
	}

	return validate(&out, body)
}

// validate checks that the answer scores exactly the items that were sent.
func validate(out *wireResponse, body wireRequest) (*wireResponse, error) {
	if out.Model == "" {
		return nil, errors.New("decision model: answer names no model")
	}

	asked := make(map[string]bool, len(body.Items))
	for _, it := range body.Items {
		asked[it.ID] = true
	}

	for _, s := range out.Scores {
		if !asked[s.ID] {
			return nil, fmt.Errorf("decision model: score for unknown item %q", s.ID)
		}

		if s.Score < 0 || s.Score > 1 {
			return nil, errors.New("decision model: score outside 0..1")
		}

		delete(asked, s.ID)
	}

	if len(asked) > 0 {
		return nil, errors.New("decision model: answer misses items")
	}

	return out, nil
}

func cacheKey(task, query, item, model string) string {
	h := sha256.New()

	for _, s := range []string{task, query, item, model} {
		fmt.Fprintf(h, "%d:%s", len(s), s)
	}

	return hex.EncodeToString(h.Sum(nil))
}

// cached and store need mu.
func (c *Client) cached(key string) (float64, bool) {
	el, ok := c.verdicts[key]
	if !ok {
		return 0, false
	}

	v := el.Value.(*verdict)
	if time.Now().After(v.until) {
		c.lru.Remove(el)
		delete(c.verdicts, key)

		return 0, false
	}

	c.lru.MoveToFront(el)

	return v.score, true
}

func (c *Client) store(key string, score float64) {
	ttl := c.TTL
	if ttl == 0 {
		ttl = defaultTTL
	}

	keep := c.Keep
	if keep == 0 {
		keep = defaultKeep
	}

	if el, ok := c.verdicts[key]; ok {
		c.lru.Remove(el)
	}

	c.verdicts[key] = c.lru.PushFront(&verdict{key: key, score: score, until: time.Now().Add(ttl)})

	for c.lru.Len() > keep {
		el := c.lru.Back()
		c.lru.Remove(el)
		delete(c.verdicts, el.Value.(*verdict).key)
	}
}
