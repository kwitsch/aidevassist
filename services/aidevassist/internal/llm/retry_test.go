package llm

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const pong = `{"model":"m","choices":[{"finish_reason":"stop","message":{"content":"pong"}}]}`

// flaky answers the first len(codes) requests with these codes and every later one with pong.
func flaky(t *testing.T, hits *atomic.Int32, header http.Header, codes ...int) *Client {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if n := int(hits.Add(1)); n <= len(codes) {
			for k, v := range header {
				w.Header()[k] = v
			}

			w.WriteHeader(codes[n-1])

			return
		}

		_, _ = w.Write([]byte(pong))
	}))
	t.Cleanup(srv.Close)

	return &Client{URL: srv.URL, Backoff: []time.Duration{time.Millisecond, time.Millisecond}}
}

func TestChatRetriesTransientStatuses(t *testing.T) {
	cases := []struct {
		name  string
		codes []int
		hits  int32
		ok    bool
	}{
		{"busy once", []int{429}, 2, true},
		{"gateway errors twice", []int{502, 503}, 3, true},
		{"gateway timeout", []int{504}, 2, true},
		{"gives up after the last wait", []int{429, 429, 429, 429}, 3, false},
		{"internal error is final", []int{500}, 1, false},
		{"bad request is final", []int{400}, 1, false},
		{"unauthorized is final", []int{401}, 1, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32

			r, err := flaky(t, &hits, nil, tc.codes...).Chat(context.Background(), Request{Model: "m"})
			if (err == nil) != tc.ok || (tc.ok && r.Content != "pong") {
				t.Errorf("reply %+v, err %v; want ok %v", r, err, tc.ok)
			}

			if hits.Load() != tc.hits {
				t.Errorf("%d requests, want %d", hits.Load(), tc.hits)
			}
		})
	}
}

// A wait that does not fit into the time left ends the call at once with the endpoint's error.
func TestChatDoesNotWaitPastItsDeadline(t *testing.T) {
	cases := map[string]struct {
		header  http.Header
		backoff time.Duration
	}{
		"backoff":     {nil, time.Minute},
		"retry-after": {http.Header{"Retry-After": {"60"}}, time.Millisecond},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var hits atomic.Int32

			c := flaky(t, &hits, tc.header, 429)
			c.Timeout, c.Backoff = 5*time.Second, []time.Duration{tc.backoff}

			start := time.Now()

			_, err := c.Chat(context.Background(), Request{Model: "m"})
			if err == nil || !strings.Contains(err.Error(), "429") {
				t.Errorf("err = %v, want the status", err)
			}

			if hits.Load() != 1 || time.Since(start) > 2*time.Second {
				t.Errorf("%d requests in %v, want one and no wait", hits.Load(), time.Since(start))
			}
		})
	}
}

func TestChatStopsWaitingWhenTheCallerGivesUp(t *testing.T) {
	var hits atomic.Int32

	c := flaky(t, &hits, nil, 429)
	c.Backoff = []time.Duration{time.Minute}

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)

	if _, err := c.Chat(ctx, Request{Model: "m"}); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

// The timeout covers all attempts together.
func TestChatTimeoutSpansTheRetries(t *testing.T) {
	var hits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		time.Sleep(60 * time.Millisecond)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()

	c := &Client{URL: srv.URL, Timeout: 100 * time.Millisecond, Backoff: []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}}

	if _, err := c.Chat(context.Background(), Request{Model: "m"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want the deadline", err)
	}

	if hits.Load() != 2 {
		t.Errorf("%d requests, want 2 within one timeout", hits.Load())
	}
}

func TestChatRejectsUnfinishedAnswers(t *testing.T) {
	cases := map[string]struct {
		body string
		want error
	}{
		"cut at max_tokens":     {`{"choices":[{"finish_reason":"length","message":{"content":"half a sen"}}]}`, ErrTruncated},
		"only reasoning":        {`{"choices":[{"finish_reason":"length","message":{"content":"","reasoning_content":"hmm"}}]}`, ErrTruncated},
		"content filter":        {`{"choices":[{"finish_reason":"content_filter","message":{"content":"half"}}]}`, ErrFiltered},
		"stop is fine":          {pong, nil},
		"no reason is accepted": {`{"choices":[{"message":{"content":"pong"}}]}`, nil},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(tc.body)) }))
			defer srv.Close()

			if _, err := (&Client{URL: srv.URL}).Chat(context.Background(), Request{Model: "m"}); !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

// Class names a failure for the log without the endpoint's text.
func TestClass(t *testing.T) {
	var hits atomic.Int32

	_, err := flaky(t, &hits, nil, 404).Chat(context.Background(), Request{Model: "m"})

	for want, in := range map[string]error{"status 404": err, "truncated": ErrTruncated, "filtered": ErrFiltered, "": errors.New("secret text")} {
		if got := Class(in); got != want {
			t.Errorf("Class(%v) = %q, want %q", in, got, want)
		}
	}
}
