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
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/child"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/record"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/secret"
)

const (
	maxAnswer       = 1 << 20
	maxReason       = 200
	defaultTTL      = 30 * time.Minute
	defaultKeep     = 2048
	defaultCooldown = 15 * time.Second
)

// ErrCoolingDown is returned while a recent failure keeps the client from calling the endpoint.
var ErrCoolingDown = errors.New("decision model unavailable (cooling down after an error)")

// StateTooLongError is returned when a child (claude_p or opencode_run) is asked about a state longer
// than MaxStateRunes. Nothing was asked, so it counts as no request and opens no cooldown.
type StateTooLongError struct{ Backend string }

func (e *StateTooLongError) Error() string {
	return fmt.Sprintf("decision model (%s): the text is longer than %d characters", e.Backend, MaxStateRunes)
}

// Decision backends (decide.backend).
const (
	BackendTypesafe = "typesafe"
	BackendClaudeP  = "claude_p"
	BackendOpencode = "opencode_run"
)

// Child answers a prompt without tools in the shape of a JSON schema; *claudep.Runner and
// *opencoderun.Runner implement it.
type Child interface {
	Structured(ctx context.Context, system, user string, schema []byte) (json.RawMessage, error)
}

// StatusError is a non-200 answer of the endpoint. Message is the endpoint's own reason, without
// the token and cut to maxReason bytes; it may quote the request.
type StatusError struct {
	Code    int
	Message string
}

func (e *StatusError) Error() string {
	if e.Message == "" {
		return e.Status()
	}

	return e.Status() + ": " + e.Message
}

// Status is the error without the endpoint's text, for logs that must not hold input.
func (e *StatusError) Status() string { return fmt.Sprintf("decision model: status %d", e.Code) }

// refused reports whether the endpoint turned down this one request (its shape or size). That says
// nothing about the next request, so it opens no cooldown.
func (e *StatusError) refused() bool {
	return e.Code == http.StatusBadRequest || e.Code == http.StatusRequestEntityTooLarge || e.Code == http.StatusUnprocessableEntity
}

// Client talks to the decision model. The zero value of the optional fields picks the defaults.
type Client struct {
	// URL is the base URL (`decide.url`), with or without a trailing /v1.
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
	// TokenFile (`decide.token_file`) holds an optional bearer token, read on every request so that a
	// rotated token applies without a reload. Empty means no Authorization header.
	TokenFile string
	// Model is the model alias sent with each request (`decide.model`).
	Model string
	// Backend is decide.backend: "" or BackendTypesafe asks the endpoint, BackendClaudeP and
	// BackendOpencode send every decision to a child.
	Backend string
	// Fallback (decide.fallback is claude_p or opencode_run) answers an HTTP 4xx/5xx of the endpoint
	// through the child. It is not used for a state over MaxStateRunes.
	Fallback bool
	// Claude runs the decision children: that of Backend, or that of the fallback of the endpoint.
	Claude Child
	// ChildModel is the model of the children, the model that answers name.
	ChildModel string
	// ChildBackend says what Claude is: BackendClaudeP (also when empty) or BackendOpencode.
	ChildBackend string
	// ChildCheck clears everything an opencode child gets. Without it no opencode child starts. It is
	// not used for claude_p. Like the error of Check its error ends the decision and opens no cooldown.
	ChildCheck func(ctx context.Context, text string) error
	// Check clears the text of a request before it goes to the endpoint; nil sends unchecked. It is
	// not used when a child answers every decision. Its error ends the decision: no request, no
	// cooldown, no fallback.
	Check func(ctx context.Context, text string) error
	// Counters hold the numbers of Stats; nil means the client's own.
	Counters *Counters

	once sync.Once
	sem  chan struct{}

	mu       sync.Mutex
	verdicts map[string]*list.Element
	lru      *list.List
	model    string
	downTill time.Time
	// downStatus is true when the open cooldown was caused by an HTTP 4xx/5xx.
	downStatus bool
	// fallbackDownTill closes the fallback child after it failed, apart from the endpoint's cooldown.
	fallbackDownTill time.Time
}

// Stats are counters for the daemon's status and KPIs.
type Stats struct {
	Requests, Failures, Hits, Misses int64
}

// Counters hold the numbers of Stats. The daemon shares one between the clients of successive
// configurations, so that a reload does not reset them.
type Counters struct{ requests, failures, hits, misses atomic.Int64 }

type verdict struct {
	key   string
	score float64
	until time.Time
}

// The wire format is the one of the System One route (`POST /v1/systemone`): a model alias, one
// state text and a set of `noul` (yes/no) questions keyed q0, q1, ...; the answer holds the
// probability of "yes" per key.
type wireRequest struct {
	Model     string                  `json:"model"`
	State     string                  `json:"state"`
	Questions map[string]wireQuestion `json:"questions"`
}

type wireQuestion struct {
	Type         string `json:"type"`
	Instructions string `json:"instructions"`
	// Criteria is optional for noul (map[string]string with "true" and "false"), the options of a
	// choice (map[string]string option -> description, 1..255) and the levels of a score
	// ([]string, 2..10, lowest first). Noul questions of the typesafe path carry none, so their
	// wire bytes are unchanged.
	Criteria any `json:"criteria,omitempty"`
}

// Question is one System One question. Options are the choices of a "choice" question (name ->
// description, 1..255), Levels the levels of a "score" question (2..10, lowest first).
type Question struct {
	Type         string // "noul" | "choice" | "score"
	Instructions string
	Options      map[string]string
	Levels       []string
}

// Answer is one checked System One answer: Noul for a noul question; Choice, Confidence and
// Probabilities for a choice; Score, Confidence, Probabilities and Legend (level index -> level)
// for a score.
type Answer struct {
	Type          string             `json:"type"`
	Noul          *float64           `json:"noul"`
	Choice        *string            `json:"choice,omitempty"`
	Confidence    *float64           `json:"confidence,omitempty"`
	Probabilities map[string]float64 `json:"probabilities,omitempty"`
	Score         *float64           `json:"score,omitempty"`
	Legend        map[string]string  `json:"legend,omitempty"`
}

type wireResponse struct {
	Model   string            `json:"model"`
	Answers map[string]Answer `json:"answers"`
}

// buildRequest states task and query once and asks one question per hit.
func buildRequest(model, task, query string, hits map[int]string) wireRequest {
	var state strings.Builder

	state.WriteString("Task: " + task + "\nQuery: " + query + "\n\nHits:\n")

	qs := make(map[string]wireQuestion, len(hits))

	for _, i := range slices.Sorted(maps.Keys(hits)) {
		fmt.Fprintf(&state, "h%d: %s\n", i, hits[i])

		qs["q"+strconv.Itoa(i)] = wireQuestion{
			Type:         "noul",
			Instructions: fmt.Sprintf("Is hit h%d relevant to the task, given the query?", i),
		}
	}

	return wireRequest{Model: model, State: state.String(), Questions: qs}
}

func (c *Client) init() {
	c.once.Do(func() {
		c.sem = make(chan struct{}, max(c.Limit, 1))
		c.verdicts = map[string]*list.Element{}
		c.lru = list.New()

		if c.Counters == nil {
			c.Counters = &Counters{}
		}
	})
}

// Stats returns the counters.
func (c *Client) Stats() Stats {
	c.init()

	return Stats{
		Requests: c.Counters.requests.Load(),
		Failures: c.Counters.failures.Load(),
		Hits:     c.Counters.hits.Load(),
		Misses:   c.Counters.misses.Load(),
	}
}

// Score returns one relevance score in [0,1] for each item, in order, and how many of them came from
// the verdict cache; hits is valid with an error too. Items with a cached verdict are not sent again.
func (c *Client) Score(ctx context.Context, task, query string, items []string) (scores []float64, hits int, err error) {
	c.init()

	scores = make([]float64, len(items))
	keys := make([]string, len(items))

	ask := map[int]string{}

	c.mu.Lock()
	answered := c.model

	for i, text := range items {
		keys[i] = cacheKey(task, query, text, answered)

		if v, ok := c.cached(keys[i]); ok {
			scores[i] = v
			hits++

			c.Counters.hits.Add(1)

			continue
		}

		c.Counters.misses.Add(1)
		ask[i] = text
	}

	c.mu.Unlock()

	if len(ask) == 0 {
		return scores, hits, nil
	}

	resp, err := c.request(ctx, buildRequest(c.Model, task, query, ask))
	if err != nil {
		return nil, hits, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.model = resp.Model

	for id, a := range resp.Answers {
		i, _ := strconv.Atoi(strings.TrimPrefix(id, "q"))
		scores[i] = *a.Noul
		// Keyed with the model that answered, so a model change starts a new set of verdicts.
		c.store(cacheKey(task, query, items[i], resp.Model), *a.Noul)
	}

	return scores, hits, nil
}

// The backend a decision step names.
const (
	askedEndpoint = "endpoint"
	askedFallback = "fallback"
)

// decisionStep is what a debug record holds of one request.
type decisionStep struct {
	State     string                  `json:"state"`
	Questions map[string]wireQuestion `json:"questions"`
	Answers   map[string]Answer       `json:"answers,omitempty"`
	Model     string                  `json:"model,omitempty"`
	// Backend is endpoint, claude_p, opencode_run or fallback, empty when none was asked.
	Backend string `json:"backend,omitempty"`
	Error   string `json:"error,omitempty"`
	Ms      int64  `json:"ms"`
}

// request answers body, see answer, and adds the step to the debug record of the call.
func (c *Client) request(ctx context.Context, body wireRequest) (*wireResponse, error) {
	start := time.Now()
	resp, backend, err := c.answer(ctx, body)

	step := decisionStep{State: body.State, Questions: body.Questions, Model: body.Model, Backend: backend, Ms: time.Since(start).Milliseconds()}
	if err != nil {
		step.Error = err.Error()
	} else {
		step.Answers, step.Model = resp.Answers, resp.Model
	}

	record.Step(ctx, "decision", step)

	return resp, err
}

// answer answers body through the configured backend; backend names who was asked, "" when nobody
// was. With the typesafe backend and Fallback, an HTTP 4xx/5xx (and the cooldown it opens) is
// answered by a child within the time left of Timeout. Check runs first, before the cooldown
// fallback too: a blocked text must not reach a child only because the endpoint is down. An opencode
// child starts only after ChildCheck cleared its text; that scan takes no time from the child. A
// child never gets a shortened state: as backend it refuses one over MaxStateRunes with a
// StateTooLongError, cooldown or not, and the fallback does not step in for it.
func (c *Client) answer(ctx context.Context, body wireRequest) (resp *wireResponse, backend string, err error) {
	tooLong := utf8.RuneCountInString(body.State) > MaxStateRunes
	if tooLong && c.byChild() {
		return nil, "", &StateTooLongError{Backend: c.Backend}
	}

	// Whether a child may answer for the endpoint.
	stepIn := c.Fallback && !c.byChild() && !tooLong

	c.mu.Lock()
	closed := c.closed(stepIn)
	c.mu.Unlock()

	if closed {
		return nil, "", ErrCoolingDown
	}

	if err := c.clearFirst(ctx, body); err != nil {
		return nil, "", err
	}

	c.mu.Lock()
	// The cooldown may have changed during the check.
	if c.closed(stepIn) {
		c.mu.Unlock()

		return nil, "", ErrCoolingDown
	}

	c.Counters.requests.Add(1)
	viaChild := time.Now().Before(c.downTill)
	c.mu.Unlock()

	if viaChild {
		return c.fallback(ctx, body, time.Now().Add(c.Timeout), "")
	}

	if c.byChild() {
		resp, err = c.ask(ctx, body, time.Now().Add(c.Timeout))
		if errors.Is(err, child.ErrSlotWait) {
			// No child ran before the deadline: that says nothing about the backend.
			return nil, "", err
		}

		// Neither does a caller that gave up.
		if err != nil && ctx.Err() == nil {
			c.fail(false)
		}

		return resp, c.Backend, err
	}

	select {
	case c.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, "", ctx.Err()
	}

	start := time.Now()
	resp, err = c.post(ctx, body)
	<-c.sem

	if err == nil {
		return resp, askedEndpoint, nil
	}

	var se *StatusError

	isStatus := errors.As(err, &se) && se.Code >= 400 && se.Code <= 599

	// A caller that gave up says nothing about the endpoint.
	if ctx.Err() == nil {
		if isStatus && se.refused() {
			// Counted, but the backend stays open.
			c.Counters.failures.Add(1)
		} else {
			c.fail(isStatus)
		}
	}

	if stepIn && isStatus {
		return c.fallback(ctx, body, start.Add(c.Timeout), askedEndpoint)
	}

	return nil, askedEndpoint, err
}

// closed reports whether a cooldown keeps the client from answering at all: the backend failed
// recently and no child answers for it. stepIn says whether a child may; it does so only in a
// cooldown that a status opened. It needs mu.
func (c *Client) closed(stepIn bool) bool {
	return time.Now().Before(c.downTill) && (!stepIn || !c.downStatus)
}

// Clear runs the checks on a text that the caller cuts before it asks. What is cut away must not hide
// a secret that reaches across the cut, so the caller has the whole text checked first: for the
// endpoint when requests to it are checked, then for an opencode child that answers or may step in.
// With claude_p as backend it does nothing.
func (c *Client) Clear(ctx context.Context, text string) error {
	c.init()

	if !c.byChild() && c.Check != nil {
		if err := c.clearText(ctx, c.Check, text); err != nil {
			return err
		}
	}

	if c.byChild() || c.Fallback {
		return c.clearChild(ctx, text)
	}

	return nil
}

// byChild reports whether every decision goes to a child.
func (c *Client) byChild() bool { return c.Backend == BackendClaudeP || c.Backend == BackendOpencode }

// childName is the backend value of the child, for texts.
func (c *Client) childName() string {
	if c.Backend == BackendOpencode || (c.Backend != BackendClaudeP && c.ChildBackend == BackendOpencode) {
		return BackendOpencode
	}

	return BackendClaudeP
}

// clearFirst runs the check of whoever is asked first.
func (c *Client) clearFirst(ctx context.Context, body wireRequest) error {
	switch {
	case c.byChild():
		return c.clearChild(ctx, childText(body))
	case c.Check != nil:
		return c.clearText(ctx, c.Check, payload(body))
	}

	return nil
}

// childText is every caller-controlled string a child gets: its stdin holds the questions as JSON,
// whose escapes could hide a secret, so the raw strings are checked, and the ids with them.
func childText(body wireRequest) string {
	var b strings.Builder

	b.WriteString(payload(body))

	for _, id := range slices.Sorted(maps.Keys(body.Questions)) {
		b.WriteString(id + "\n")
	}

	return b.String()
}

// clearChild runs ChildCheck before an opencode child starts.
func (c *Client) clearChild(ctx context.Context, text string) error {
	if c.childName() != BackendOpencode {
		return nil
	}

	if c.ChildCheck == nil {
		return errors.New("decision model (" + BackendOpencode + "): no secret scan is set")
	}

	return c.clearText(ctx, c.ChildCheck, text)
}

// clearText runs check within a Timeout of its own, so that a slow check neither uses up the time of
// the request nor opens the cooldown. A caller that gave up gets its own error instead of a block.
func (c *Client) clearText(ctx context.Context, check func(context.Context, string) error, text string) error {
	limited := ctx

	if c.Timeout > 0 {
		var cancel context.CancelFunc

		limited, cancel = context.WithTimeout(ctx, c.Timeout)
		defer cancel()
	}

	err := check(limited, text)
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}

	return err
}

// payload is every caller-controlled string of a request, one per line: the state, then for each
// question its instructions and criteria. These are the raw strings, because the escapes of the JSON
// body could hide a match from a scanner. An option name stands alone and again joined with its
// description: the token rules need a space, a quote, a semicolon or the end of the line after a
// token, the generic rules need a keyword such as password next to its value.
func payload(body wireRequest) string {
	var b strings.Builder

	line := func(s string) {
		b.WriteString(s)
		b.WriteByte('\n')
	}

	line(body.State)

	for _, id := range slices.Sorted(maps.Keys(body.Questions)) {
		q := body.Questions[id]
		line(q.Instructions)

		switch criteria := q.Criteria.(type) {
		case map[string]string:
			for _, name := range slices.Sorted(maps.Keys(criteria)) {
				line(name)
				line(name + ": " + criteria[name])
			}
		case []string:
			for _, level := range criteria {
				line(level)
			}
		}
	}

	return b.String()
}

// fallback answers through the child after the endpoint failed with a status. A failed answer counts
// as a failure and closes the fallback for its own cooldown; the endpoint's cooldown stays as it is.
// asked is the backend that was asked before; it stays the result when no child runs here.
func (c *Client) fallback(ctx context.Context, body wireRequest, deadline time.Time, asked string) (resp *wireResponse, backend string, err error) {
	c.mu.Lock()
	open := time.Now().Before(c.fallbackDownTill)
	c.mu.Unlock()

	if open {
		return nil, asked, ErrCoolingDown
	}

	began := time.Now()
	if err := c.clearChild(ctx, childText(body)); err != nil {
		// A block says nothing about the child: no failure, no cooldown.
		return nil, asked, err
	}

	// The scan takes no time from the child.
	resp, err = c.ask(ctx, body, deadline.Add(time.Since(began)))

	// As for the backend: a call that got no child slot says nothing about the child.
	if errors.Is(err, child.ErrSlotWait) {
		return nil, asked, err
	}

	if err != nil && ctx.Err() == nil {
		c.Counters.failures.Add(1)

		c.mu.Lock()
		c.fallbackDownTill = time.Now().Add(c.cooldown())
		c.mu.Unlock()
	}

	return resp, askedFallback, err
}

// fail counts a failure and closes the backend for the cooldown; status says whether an HTTP
// 4xx/5xx caused it.
func (c *Client) fail(status bool) {
	c.Counters.failures.Add(1)

	c.mu.Lock()
	c.downTill = time.Now().Add(c.cooldown())
	c.downStatus = status
	c.mu.Unlock()
}

// cooldown is how long a failure keeps a backend closed.
func (c *Client) cooldown() time.Duration {
	if c.Cooldown == 0 {
		return defaultCooldown
	}

	return c.Cooldown
}

func (c *Client) post(ctx context.Context, body wireRequest) (*wireResponse, error) {
	if c.Timeout > 0 {
		var cancel context.CancelFunc

		ctx, cancel = context.WithTimeout(ctx, c.Timeout)
		defer cancel()
	}

	token, err := secret.Read(c.TokenFile)
	if err != nil {
		return nil, fmt.Errorf("decision model: %w", err)
	}

	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(strings.TrimRight(c.URL, "/"), "/v1")+"/v1/systemone", bytes.NewReader(data))
	if err != nil {
		return nil, err
	}

	req.Header.Set("Content-Type", "application/json")

	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	res, err := c.client().Do(req)
	if err != nil {
		return nil, fmt.Errorf("decision model: %w", err)
	}

	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return nil, &StatusError{Code: res.StatusCode, Message: statusReason(res.Body, token)}
	}

	var out wireResponse
	if err := json.NewDecoder(io.LimitReader(res.Body, maxAnswer)).Decode(&out); err != nil {
		return nil, fmt.Errorf("decision model: malformed answer: %w", err)
	}

	return validate(&out, body)
}

// client never follows a redirect: it would send the request to a host that the egress check did
// not look at.
func (c *Client) client() *http.Client {
	base := c.HTTP
	if base == nil {
		base = http.DefaultClient
	}

	cp := *base
	cp.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	return &cp
}

// statusReason reads the endpoint's error message, {"error":{"message"}}, without the token.
func statusReason(body io.Reader, token string) string {
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}

	if json.NewDecoder(io.LimitReader(body, maxAnswer)).Decode(&e) != nil {
		return ""
	}

	msg := e.Error.Message
	if token != "" {
		msg = strings.ReplaceAll(msg, token, "<token>")
	}

	if len(msg) > maxReason {
		msg = strings.ToValidUTF8(msg[:maxReason], "")
	}

	return msg
}

// validate checks that the answer holds exactly one valid answer per question that was sent. A
// score answer without a legend gets one from the levels.
func validate(out *wireResponse, body wireRequest) (*wireResponse, error) {
	if out.Model == "" {
		return nil, errors.New("decision model: answer names no model")
	}

	asked := make(map[string]bool, len(body.Questions))
	for id := range body.Questions {
		asked[id] = true
	}

	for id, a := range out.Answers {
		if !asked[id] {
			return nil, fmt.Errorf("decision model: answer to unknown question %q", id)
		}

		checked, err := checkTypesafe(id, body.Questions[id], a)
		if err != nil {
			return nil, err
		}

		out.Answers[id] = checked

		delete(asked, id)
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

	// The list holds verdicts only; anything else is dropped like a verdict that ran out.
	v, ok := el.Value.(*verdict)
	if !ok || time.Now().After(v.until) {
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

		if v, ok := el.Value.(*verdict); ok {
			delete(c.verdicts, v.key)
		}
	}
}
