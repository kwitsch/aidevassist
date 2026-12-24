package d1

import (
	"container/list"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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

		resp := wireResponse{Model: "m1", Answers: map[string]Answer{}}

		for id := range req.Questions {
			sc, ok := scores[hitText(req, id)]
			if !ok {
				sc = 0.5
			}

			resp.Answers[id] = Answer{Type: "noul", Noul: &sc}
		}

		_ = json.NewEncoder(w).Encode(resp)
	}))
}

// hitText returns the text of the hit that question id (q<i>) asks about: the state lists each hit
// as a line `h<i>: <text>`.
func hitText(req wireRequest, id string) string {
	prefix := "h" + strings.TrimPrefix(id, "q") + ": "

	for line := range strings.SplitSeq(req.State, "\n") {
		if text, ok := strings.CutPrefix(line, prefix); ok {
			return text
		}
	}

	return ""
}

// The wire format is the one of the real System One route (`POST /v1/systemone` of a llama.cpp
// router, checked against the live endpoint): a model alias, one state text and one `noul`
// question per hit, answered as `answers.q<i>.noul`.
func TestWireFormat(t *testing.T) {
	var got wireRequest

	var raw map[string]json.RawMessage

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &raw)
		_ = json.Unmarshal(body, &got)
		_, _ = w.Write([]byte(`{"model":"d1-3b","answers":{"q0":{"type":"noul","noul":0.9},"q1":{"type":"noul","noul":0.1}},"usage":{"input_tokens":1,"output_tokens":0}}`))
	}))
	defer srv.Close()

	c := &Client{URL: srv.URL, Timeout: time.Second, Limit: 1, Model: "jev-preview"}

	scores, _, err := c.Score(context.Background(), "find login", "login", []string{"auth.go:1 definition", "doc.md:3 mention"})
	if err != nil || scores[0] != 0.9 || scores[1] != 0.1 {
		t.Fatalf("scores %v, err %v", scores, err)
	}

	if len(raw) != 3 || got.Model != "jev-preview" {
		t.Errorf("fields %v, model %q: want exactly model, state, questions with the configured model", raw, got.Model)
	}

	for _, want := range []string{"find login", "login", "h0: auth.go:1 definition", "h1: doc.md:3 mention"} {
		if !strings.Contains(got.State, want) {
			t.Errorf("state lacks %q: %q", want, got.State)
		}
	}

	if len(got.Questions) != 2 || got.Questions["q0"].Type != "noul" || got.Questions["q1"].Instructions == "" {
		t.Errorf("questions = %+v", got.Questions)
	}
}

func TestScore(t *testing.T) {
	var calls atomic.Int32

	srv := server(t, map[string]float64{"a": 0.9, "b": 0.1}, &calls)
	defer srv.Close()

	c := &Client{URL: srv.URL, Timeout: time.Second, Limit: 2}

	got, _, err := c.Score(context.Background(), "task", "query", []string{"a", "b", "c"})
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

	for i, want := range []int{0, 2} {
		if _, hits, err := c.Score(context.Background(), "task", "q", []string{"a", "b"}); err != nil || hits != want {
			t.Fatalf("call %d: %d hits, err %v; want %d hits", i, hits, err, want)
		}
	}

	if calls.Load() != 1 {
		t.Fatalf("%d requests, want 1: verdicts must be cached", calls.Load())
	}

	// A new item is sent alone; the cached ones are not asked again.
	if _, hits, err := c.Score(context.Background(), "task", "q", []string{"a", "z"}); err != nil || hits != 1 {
		t.Fatalf("%d hits, err %v; want 1 hit", hits, err)
	}

	if calls.Load() != 2 {
		t.Fatalf("%d requests, want 2", calls.Load())
	}

	if st := c.Stats(); st.Hits != 3 || st.Misses != 3 {
		t.Errorf("stats = %+v, want 3 hits and 3 misses like the calls returned", st)
	}

	// Another task is another key.
	if _, _, err := c.Score(context.Background(), "other", "q", []string{"a"}); err != nil {
		t.Fatal(err)
	}

	if calls.Load() != 3 {
		t.Fatalf("%d requests, want 3: the task is part of the key", calls.Load())
	}
}

// The hits are valid with an error too: the cached item was a hit, whatever happened to the other.
func TestScoreReturnsItsHitsWithAnError(t *testing.T) {
	var (
		calls atomic.Int32
		fail  atomic.Bool
	)

	good := server(t, nil, &calls)
	defer good.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			http.Error(w, "boom", http.StatusInternalServerError)

			return
		}

		good.Config.Handler.ServeHTTP(w, r)
	}))
	defer srv.Close()

	c := &Client{URL: srv.URL, Timeout: time.Second}

	if _, _, err := c.Score(context.Background(), "t", "q", []string{"a"}); err != nil {
		t.Fatal(err)
	}

	fail.Store(true)

	scores, hits, err := c.Score(context.Background(), "t", "q", []string{"a", "new"})
	if err == nil || scores != nil || hits != 1 {
		t.Fatalf("scores %v, %d hits, err %v; want no scores, 1 hit and an error", scores, hits, err)
	}

	if st := c.Stats(); st.Hits != 1 || st.Misses != 2 {
		t.Errorf("stats = %+v, want 1 hit and 2 misses", st)
	}
}

// The daemon gives the clients of successive configurations one Counters, so a reload keeps the
// numbers although the verdict cache starts empty.
func TestClientsWithOneCountersAddUp(t *testing.T) {
	var calls atomic.Int32

	srv := server(t, nil, &calls)
	defer srv.Close()

	shared := &Counters{}
	first := &Client{URL: srv.URL, Timeout: time.Second, Counters: shared}
	second := &Client{URL: srv.URL, Timeout: time.Second, Counters: shared}

	for _, c := range []*Client{first, first, second} {
		if _, _, err := c.Score(context.Background(), "t", "q", []string{"a"}); err != nil {
			t.Fatal(err)
		}
	}

	want := Stats{Requests: 2, Hits: 1, Misses: 2}
	if first.Stats() != want || second.Stats() != want {
		t.Errorf("stats = %+v and %+v, want %+v from both", first.Stats(), second.Stats(), want)
	}

	if got := (&Client{URL: srv.URL}).Stats(); got != (Stats{}) {
		t.Errorf("a client without Counters has stats %+v, want its own at zero", got)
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

	if _, _, err := c.Score(context.Background(), "t", "q", []string{"a"}); err == nil {
		t.Fatal("want an error for status 500")
	}

	// While cooling down the endpoint is not called again.
	_, _, err := c.Score(context.Background(), "t", "q", []string{"b"})
	if err == nil || calls.Load() != 1 {
		t.Fatalf("breaker open: err %v, requests %d", err, calls.Load())
	}
}

func TestScoreRejectsMalformedAnswers(t *testing.T) {
	cases := map[string]string{
		"short":     `{"model":"m","answers":{}}`,
		"range":     `{"model":"m","answers":{"q0":{"type":"noul","noul":1.5}}}`,
		"unknown":   `{"model":"m","answers":{"q9":{"type":"noul","noul":0.5}}}`,
		"notjson":   `nope`,
		"nomodel":   `{"answers":{"q0":{"type":"noul","noul":0.5}}}`,
		"negative":  `{"model":"m","answers":{"q0":{"type":"noul","noul":-0.1}}}`,
		"wrongtype": `{"model":"m","answers":{"q0":{"type":"score","noul":0.5}}}`,
		"nonoul":    `{"model":"m","answers":{"q0":{"type":"noul"}}}`,
	}

	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
			defer srv.Close()

			c := &Client{URL: srv.URL, Timeout: time.Second, Limit: 1}
			if _, _, err := c.Score(context.Background(), "t", "q", []string{"a"}); err == nil {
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
	if _, _, err := c.Score(context.Background(), "t", "q", []string{"a"}); err == nil {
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
		resp := wireResponse{Model: "m", Answers: map[string]Answer{}}

		for id := range req.Questions {
			half := 0.5
			resp.Answers[id] = Answer{Type: "noul", Noul: &half}
		}

		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	c := &Client{URL: srv.URL, Timeout: 5 * time.Second, Limit: 2}
	done := make(chan struct{})

	for i := range 6 {
		go func() {
			defer func() { done <- struct{}{} }()

			_, _, _ = c.Score(context.Background(), "t", "q", []string{string(rune('a' + i))})
		}()
	}

	for range 6 {
		<-done
	}

	if peak.Load() > 2 {
		t.Fatalf("peak %d concurrent requests, limit 2", peak.Load())
	}
}

func TestBearerTokenOnlyWhenConfigured(t *testing.T) {
	var auth []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = append(auth, r.Header.Get("Authorization")+"|"+strings.Join(r.Header.Values("Authorization"), ","))

		var req wireRequest

		_ = json.NewDecoder(r.Body).Decode(&req)
		resp := wireResponse{Model: "m", Answers: map[string]Answer{}}

		for id := range req.Questions {
			half := 0.5
			resp.Answers[id] = Answer{Type: "noul", Noul: &half}
		}

		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	file := filepath.Join(t.TempDir(), "s1-token")
	if err := os.WriteFile(file, []byte("tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	with := &Client{URL: srv.URL, Timeout: time.Second, TokenFile: file}
	without := &Client{URL: srv.URL, Timeout: time.Second}

	if _, _, err := with.Score(context.Background(), "t", "q", []string{"a"}); err != nil {
		t.Fatal(err)
	}

	if _, _, err := without.Score(context.Background(), "t", "q", []string{"a"}); err != nil {
		t.Fatal(err)
	}

	if len(auth) != 2 || auth[0] != "Bearer tok|Bearer tok" || auth[1] != "|" {
		t.Errorf("Authorization headers = %q", auth)
	}
}

func TestUnreadableTokenFileFailsTheRequest(t *testing.T) {
	var calls atomic.Int32

	srv := server(t, nil, &calls)
	defer srv.Close()

	c := &Client{URL: srv.URL, Timeout: time.Second, TokenFile: filepath.Join(t.TempDir(), "none")}
	if _, _, err := c.Score(context.Background(), "t", "q", []string{"a"}); err == nil || calls.Load() != 0 {
		t.Fatalf("err %v, requests %d: want an error without a request", err, calls.Load())
	}
}

// The cache holds verdicts only. An element of another type is a miss that is dropped, and the
// eviction passes over it.
func TestACacheElementThatIsNoVerdictIsDropped(t *testing.T) {
	c := &Client{Keep: 1, verdicts: map[string]*list.Element{}, lru: list.New()}
	c.verdicts["k"] = c.lru.PushFront("no verdict")

	if _, ok := c.cached("k"); ok || c.lru.Len() != 0 || len(c.verdicts) != 0 {
		t.Fatalf("hit = %v with %d elements and %d keys, want a miss that empties the cache", ok, c.lru.Len(), len(c.verdicts))
	}

	c.lru.PushFront("no verdict")
	c.store("a", 0.5)

	if score, ok := c.cached("a"); !ok || score != 0.5 || c.lru.Len() != 1 {
		t.Fatalf("score = %v, %v with %d elements, want the stored verdict alone", score, ok, c.lru.Len())
	}
}
