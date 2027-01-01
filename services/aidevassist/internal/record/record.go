// Package record collects the calls of the daemon as JSON lines (debug.collect): what was asked,
// what was answered and the steps in between. A record is scanned for secrets before it is cut and
// written; what does not pass is written without its content.
package record

import (
	"context"
	"encoding/json"
	"log"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"
)

// MaxCaptured bounds the values of one call before the scan, in bytes.
const MaxCaptured = 16 << 20

const formatVersion = 1

// Gates are the thresholds of the daemon at the time of a call.
type Gates struct {
	Accept float64 `json:"accept"`
	Reject float64 `json:"reject"`
}

// Entry is one record: one line of a segment. In an entry that is submitted, Request and Response
// are the raw bytes of the bodies, which need not be valid JSON; V, Seq, Code, Steps and Withheld
// are set by this package.
type Entry struct {
	V           int               `json:"v"`
	Time        time.Time         `json:"ts"`
	Version     string            `json:"version"`
	Commit      string            `json:"commit"`
	Session     string            `json:"session,omitempty"`
	PID         int               `json:"pid,omitempty"`
	Depth       int               `json:"depth,omitempty"`
	Client      string            `json:"client,omitempty"`
	DecideChild bool              `json:"decideChild,omitempty"`
	Seq         int64             `json:"seq"`
	Tool        string            `json:"tool"`
	Rejected    bool              `json:"rejected,omitempty"`
	Status      int               `json:"status,omitempty"`
	Code        string            `json:"code,omitempty"`
	Ms          int64             `json:"ms"`
	Gates       Gates             `json:"gates"`
	Request     json.RawMessage   `json:"request,omitempty"`
	Response    json.RawMessage   `json:"response,omitempty"`
	Steps       []json.RawMessage `json:"steps,omitempty"`
	Truncated   bool              `json:"truncated,omitempty"`
	Withheld    string            `json:"withheld,omitempty"`
}

// The names a header may hold. The package imports no other package of the daemon, so they stand
// here a second time; a test of internal/daemon compares them with internal/api.
var (
	tools   = []string{"explore", "gate", "rank", "judge", "size", "triage", "summarize", "draft", "run_task", "advise", "decide"}
	clients = []string{"mcp", "cli"}
	codes   = []string{"bad_request", "config", "protocol", "scope", "internal", "upstream"}
	// sessionForm is the id of a Claude Code session (a UUID) or of an opencode session.
	sessionForm = regexp.MustCompile(`^(?:[0-9A-Fa-f]{8}(?:-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12}|ses_[0-9A-Za-z]{1,64})$`)
)

// restrict leaves no free text of the caller in the header: a withheld record keeps the header.
func (e *Entry) restrict() {
	if !slices.Contains(tools, e.Tool) {
		e.Tool = "unknown"
	}

	if !slices.Contains(clients, e.Client) {
		e.Client = ""
	}

	if !sessionForm.MatchString(e.Session) {
		e.Session = ""
	}

	if !slices.Contains(codes, e.Code) {
		e.Code = ""
	}
}

// Omitted stands in a step for a value that was left out.
type Omitted struct {
	Bytes int64 `json:"omittedBytes"`
}

// Marker is the JSON of Omitted, for a request or response that was left out.
func Marker(n int64) json.RawMessage {
	return json.RawMessage(`{"omittedBytes":` + strconv.FormatInt(n, 10) + `}`)
}

var markerForm = regexp.MustCompile(`^\{"omittedBytes":[0-9]+\}$`)

// step is one captured step. data is nil when the value did not fit; omitted is its size then.
type step struct {
	kind    string
	ms      int64
	data    []byte
	omitted int64
}

// Call collects the values of one call. It is safe for concurrent use.
type Call struct {
	mu         sync.Mutex
	done       bool
	used       int64
	truncated  bool
	unscanned  bool // a guarded text did not fit, so the record cannot be cleared
	hasRequest bool
	request    []byte
	steps      []step
	guards     []string
}

// NewCall returns an empty call.
func NewCall() *Call { return &Call{} }

type callKey struct{}

// WithCall returns a context whose steps and guarded texts go to c.
func WithCall(ctx context.Context, c *Call) context.Context {
	return context.WithValue(ctx, callKey{}, c)
}

func callOf(ctx context.Context) *Call {
	c, _ := ctx.Value(callKey{}).(*Call)

	return c
}

// fits takes n bytes of the cap. It needs mu.
func (c *Call) fits(n int) bool {
	if c.used+int64(n) > MaxCaptured {
		return false
	}

	c.used += int64(n)

	return true
}

// hold returns raw, or a marker when raw does not fit. It needs mu.
func (c *Call) hold(raw []byte) []byte {
	if c.fits(len(raw)) {
		return raw
	}

	c.truncated = true

	return Marker(int64(len(raw)))
}

// SetRequest captures the request. The first value counts; without a call the request of the
// submitted entry is taken.
func (c *Call) SetRequest(body []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.done || c.hasRequest {
		return
	}

	c.request, c.hasRequest = c.hold(body), true
}

// Step captures one step of the call in ctx. data encodes as a JSON object and is encoded at once.
// Without a call, and after the call was submitted, it does nothing.
func Step(ctx context.Context, kind string, data any) {
	c := callOf(ctx)
	if c == nil {
		return
	}

	var fields map[string]json.RawMessage

	raw, err := json.Marshal(data)
	if err == nil {
		err = json.Unmarshal(raw, &fields)
	}

	if err != nil || fields == nil {
		// The error can quote the value.
		log.Printf("debug records: a step %s could not be encoded", kind)

		return
	}

	s := step{kind: kind, data: raw}
	if ms, ok := fields["ms"]; ok && json.Unmarshal(ms, &s.ms) != nil {
		s.ms = 0
	}

	marked := false
	for _, v := range fields {
		marked = marked || markerForm.Match(v)
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.done {
		return
	}

	c.truncated = c.truncated || marked

	if !c.fits(len(raw)) {
		s.data, s.omitted, c.truncated = nil, int64(len(raw)), true
	}

	c.steps = append(c.steps, s)
}

// Guard adds a text to the scan of the record that is never written: the uncut form of something
// the record holds only cut.
func Guard(ctx context.Context, text string) {
	c := callOf(ctx)
	if c == nil {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	switch {
	case c.done:
	case c.fits(len(text)):
		c.guards = append(c.guards, text)
	default:
		c.unscanned = true
	}
}

// finish ends the capture and returns what the writer needs, or false when the call was finished
// before.
func (c *Call) finish(e Entry) (*job, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.done {
		return nil, false
	}

	c.done = true

	if !c.hasRequest {
		c.request = c.hold(e.Request)
	}

	e.Code = ""
	if e.Status >= 400 {
		e.Code = errorCode(e.Response)
	}

	response := c.hold(e.Response)

	e.V, e.Time, e.Truncated = formatVersion, e.Time.UTC(), e.Truncated || c.truncated
	e.Request, e.Response, e.Steps, e.Withheld = nil, nil, nil, ""
	e.restrict()

	j := &job{entry: e, request: c.request, response: response, steps: c.steps, guards: c.guards, unscanned: c.unscanned, size: c.used}
	c.request, c.steps, c.guards = nil, nil, nil

	return j, true
}

func errorCode(body []byte) string {
	var b struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}

	if json.Unmarshal(body, &b) != nil {
		return ""
	}

	return b.Error.Code
}
