package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/egress"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/record"
)

const (
	// recordFlush bounds the write of queued records when the daemon stops.
	recordFlush = 2 * time.Second
	// rejectedPath takes the reports of calls that a wrapper refused itself.
	rejectedPath = "/v1/debug/rejected"
)

// configureRecorder applies the debug keys. The limits apply with the option off too.
func (d *Daemon) configureRecorder(cfg *config.Config) {
	if d.recorder == nil {
		return
	}

	limits := record.Limits{MaxBytes: cfg.Int("debug.max_mb") << 20, Keep: time.Duration(cfg.Int("debug.keep_days")) * 24 * time.Hour}
	d.recorder.Configure(limits, recordScan(cfg.String("explore.bin.gitleaks")))

	if cfg.Bool("debug.collect") {
		log.Printf("debug.collect is on: every call is recorded in %s", d.opts.DebugPath)
	}
}

// recordScan is the secret scan of the records. It does not depend on egress.gitleaks, which is about
// data that leaves the machine.
func recordScan(gitleaks string) record.ScanFunc {
	gate := &egress.Gate{Gitleaks: gitleaks}

	return func(ctx context.Context, text string) error {
		err := gate.Scan(ctx, text)
		if errors.Is(err, egress.ErrSecret) {
			return fmt.Errorf("%w: %w", record.ErrSecret, err)
		}

		return err
	}
}

// closeRecorder writes the queued records. ctx is usually done by then; the flush has its own limit.
func (d *Daemon) closeRecorder(ctx context.Context) {
	if d.recorder == nil {
		return
	}

	flush, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordFlush)
	defer cancel()

	d.recorder.Close(flush)
}

// handleRejected answers POST /v1/debug/rejected. The record itself is written by recorded.
func (d *Daemon) handleRejected(w http.ResponseWriter, r *http.Request) {
	if _, ok := decodeBody[api.RejectedCall](w, r); ok {
		w.WriteHeader(http.StatusNoContent)
	}
}

// recorded writes a debug record of every POST request to one of posts while debug.collect is on. It
// changes neither status nor body of an answer. With the option off next gets the request as it is.
func (d *Daemon) recorded(posts map[string]post, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cfg := d.config()

		p, known := posts[r.URL.Path]
		if !known || r.Method != http.MethodPost || d.recorder == nil || !cfg.Bool("debug.collect") {
			next.ServeHTTP(w, r)

			return
		}

		start := time.Now()

		// On w itself, not on the copying writer: the reader closes the connection of a request that is
		// too large through it.
		body, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBody))

		e := record.Entry{
			Time: start, Version: api.Version, Commit: api.Commit, Tool: p.tool,
			Gates: record.Gates{Accept: cfg.Float("gates.accept"), Reject: cfg.Float("gates.reject")},
		}
		call := record.NewCall()

		if _, tooLarge := errors.AsType[*http.MaxBytesError](readErr); tooLarge {
			size := r.ContentLength
			if size < 0 {
				size = int64(len(body))
			}

			e.Truncated = true

			call.SetRequest(record.Marker(size))
		} else {
			call.SetRequest(body)
			readHeader(&e, body)
		}

		inner := r.WithContext(record.WithCall(r.Context(), call))
		inner.Body = &replay{data: bytes.NewReader(body), err: readErr}

		out := &copied{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(out, inner)

		if r.URL.Path == rejectedPath {
			if out.status == http.StatusNoContent {
				d.submitRefusal(e, body)
			}

			return
		}

		e.Ms, e.Status, e.Response = time.Since(start).Milliseconds(), out.status, out.body.Bytes()
		if out.left {
			e.Response, e.Truncated = record.Marker(out.size), true
		}

		d.recorder.Submit(e, call)
	})
}

// readHeader fills the header from the scope of a request body. A body that does not parse leaves it
// empty.
func readHeader(e *record.Entry, body []byte) {
	var head struct {
		Scope api.Scope       `json:"scope"`
		Input json.RawMessage `json:"input"`
	}

	if json.Unmarshal(body, &head) != nil {
		return
	}

	e.Session, e.Client, e.PID, e.Depth, e.DecideChild = head.Scope.SessionID, head.Scope.Client, head.Scope.PID, head.Scope.Depth, head.Scope.DecideChild

	// The session the plugin's hook names is newer than that of the wrapper.
	var in struct {
		SessionID string `json:"session_id"`
	}

	if e.Tool == "advise" && json.Unmarshal(head.Input, &in) == nil && in.SessionID != "" {
		e.Session = in.SessionID
	}
}

// submitRefusal records a call that a wrapper refused. body is a valid api.RejectedCall; its scope is
// in the header already.
func (d *Daemon) submitRefusal(e record.Entry, body []byte) {
	var in api.RejectedCall
	if json.Unmarshal(body, &in) != nil {
		return
	}

	tool, toolErr := json.Marshal(in.Tool)
	text, textErr := json.Marshal(in.Error)

	if errors.Join(toolErr, textErr) != nil {
		return
	}

	// Put together by hand: the scan gets the arguments byte for byte as they came.
	request := append([]byte(`{"tool":`), tool...)
	if len(in.Arguments) > 0 {
		request = append(append(request, `,"arguments":`...), in.Arguments...)
	}

	request = append(request, '}')

	e.Tool, e.Rejected, e.Truncated = in.Tool, true, in.Truncated
	e.Request, e.Response = request, text

	d.recorder.Submit(e, nil)
}

// replay is a body that was read before: the bytes, then the error the read ended with.
type replay struct {
	data *bytes.Reader
	err  error
}

func (b *replay) Read(p []byte) (int, error) {
	if b.data.Len() == 0 && b.err != nil {
		return 0, b.err
	}

	return b.data.Read(p)
}

func (b *replay) Close() error { return nil }

// copied copies status and body of an answer. A successful body over record.MaxCaptured is only
// counted; that of an error is kept, because the record needs its code.
type copied struct {
	http.ResponseWriter

	status int
	wrote  bool
	body   bytes.Buffer
	size   int64
	left   bool
}

func (c *copied) WriteHeader(status int) {
	if !c.wrote {
		c.status, c.wrote = status, true
	}

	c.ResponseWriter.WriteHeader(status)
}

func (c *copied) Write(p []byte) (int, error) {
	c.wrote = true
	c.size += int64(len(p))

	if c.status < http.StatusBadRequest && c.size > record.MaxCaptured {
		c.left, c.body = true, bytes.Buffer{}
	} else {
		c.body.Write(p)
	}

	return c.ResponseWriter.Write(p)
}

// Unwrap lets http.ResponseController find the writer of the server.
func (c *copied) Unwrap() http.ResponseWriter { return c.ResponseWriter }
