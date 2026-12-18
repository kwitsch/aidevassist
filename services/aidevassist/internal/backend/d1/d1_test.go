package d1

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// server answers every item with the score its text maps to, 0.5 otherwise.
func server(t *testing.T, scores map[string]float64, calls *atomic.Int32) *httptest.Server {
	t.Helper()

	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/systemone" || r.Method != http.MethodPost {
			http.Error(w, "bad route", http.StatusNotFound)

			return
		}

		calls.Add(1)

		var req wireRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)

			return
		}

		resp := wireResponse{Model: "m1"}

		for _, it := range req.Items {
			sc, ok := scores[it.Text]
			if !ok {
				sc = 0.5
			}

			resp.Scores = append(resp.Scores, wireScore{ID: it.ID, Score: sc})
		}

		_ = json.NewEncoder(w).Encode(resp)
	}))
}

func TestScore(t *testing.T) {
	var calls atomic.Int32

	srv := server(t, map[string]float64{"a": 0.9, "b": 0.1}, &calls)
	defer srv.Close()

	c := &Client{URL: srv.URL, Timeout: time.Second, Limit: 2}

	got, err := c.Score(context.Background(), "task", "query", []string{"a", "b", "c"})
	if err != nil {
		t.Fatal(err)
	}

	want := []float64{0.9, 0.1, 0.5}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("scores %v, want %v", got, want)
		}
	}
}

func TestScoreCachesVerdicts(t *testing.T) {
	var calls atomic.Int32

	srv := server(t, nil, &calls)
	defer srv.Close()

	c := &Client{URL: srv.URL, Timeout: time.Second, Limit: 2}

	for range 2 {
		if _, err := c.Score(context.Background(), "task", "q", []string{"a", "b"}); err != nil {
			t.Fatal(err)
		}
	}

	if calls.Load() != 1 {
		t.Fatalf("%d requests, want 1: verdicts must be cached", calls.Load())
	}

	// A new item is sent alone; the cached ones are not asked again.
	if _, err := c.Score(context.Background(), "task", "q", []string{"a", "z"}); err != nil {
		t.Fatal(err)
	}

	if calls.Load() != 2 {
		t.Fatalf("%d requests, want 2", calls.Load())
	}

	// Another task is another key.
	if _, err := c.Score(context.Background(), "other", "q", []string{"a"}); err != nil {
		t.Fatal(err)
	}

	if calls.Load() != 3 {
		t.Fatalf("%d requests, want 3: the task is part of the key", calls.Load())
	}
}

func TestScoreErrorsAndBreaker(t *testing.T) {
	var calls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	c := &Client{URL: srv.URL, Timeout: time.Second, Limit: 2, Cooldown: time.Minute}

	if _, err := c.Score(context.Background(), "t", "q", []string{"a"}); err == nil {
		t.Fatal("want an error for status 500")
	}

	// While cooling down the endpoint is not called again.
	_, err := c.Score(context.Background(), "t", "q", []string{"b"})
	if err == nil || calls.Load() != 1 {
		t.Fatalf("breaker open: err %v, requests %d", err, calls.Load())
	}
}

func TestScoreRejectsMalformedAnswers(t *testing.T) {
	cases := map[string]string{
		"short":    `{"model":"m","scores":[]}`,
		"range":    `{"model":"m","scores":[{"id":"0","score":1.5}]}`,
		"unknown":  `{"model":"m","scores":[{"id":"9","score":0.5}]}`,
		"notjson":  `nope`,
		"nomodel":  `{"scores":[{"id":"0","score":0.5}]}`,
		"negative": `{"model":"m","scores":[{"id":"0","score":-0.1}]}`,
	}

	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
			defer srv.Close()

			c := &Client{URL: srv.URL, Timeout: time.Second, Limit: 1}
			if _, err := c.Score(context.Background(), "t", "q", []string{"a"}); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

func TestScoreTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		// The body is read first: net/http notices a vanished client only then.
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	defer srv.Close()

	c := &Client{URL: srv.URL, Timeout: 50 * time.Millisecond, Limit: 1}

	start := time.Now()
	if _, err := c.Score(context.Background(), "t", "q", []string{"a"}); err == nil {
		t.Fatal("want a timeout")
	}

	if time.Since(start) > time.Second {
		t.Fatal("timeout not applied")
	}
}

func TestLimitBoundsConcurrency(t *testing.T) {
	var cur, peak atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := cur.Add(1)
		defer cur.Add(-1)

		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}

		time.Sleep(30 * time.Millisecond)

		var req wireRequest

		_ = json.NewDecoder(r.Body).Decode(&req)
		resp := wireResponse{Model: "m"}

		for _, it := range req.Items {
			resp.Scores = append(resp.Scores, wireScore{ID: it.ID, Score: 0.5})
		}

		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	c := &Client{URL: srv.URL, Timeout: 5 * time.Second, Limit: 2}
	done := make(chan struct{})

	for i := range 6 {
		go func() {
			defer func() { done <- struct{}{} }()

			_, _ = c.Score(context.Background(), "t", "q", []string{string(rune('a' + i))})
		}()
	}

	for range 6 {
		<-done
	}

	if peak.Load() > 2 {
		t.Fatalf("peak %d concurrent requests, limit 2", peak.Load())
	}
}
