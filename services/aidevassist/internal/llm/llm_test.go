package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const token = "secret-token-value"

func writeToken(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "llm-token")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

func TestNewKeepsTheTokenFileAndReadsNothing(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "none")

	c, err := New("http://x/", missing)
	if err != nil || c.TokenFile != missing || c.URL != "http://x" {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestNewAcceptsABaseURLWithV1(t *testing.T) {
	for in, want := range map[string]string{
		"http://h:1": "http://h:1", "http://h:1/": "http://h:1", "http://h:1/v1": "http://h:1", "http://h:1/v1/": "http://h:1", "http://h:1/p/v1": "http://h:1/p",
	} {
		c, err := New(in, "")
		if err != nil || c.URL != want {
			t.Errorf("New(%q) = %+v, %v; want URL %q", in, c, err, want)
		}
	}
}

func TestNewRefusals(t *testing.T) {
	cases := map[string]struct{ url, want string }{
		"non-http url":     {"ftp://x", "http"},
		"url without host": {"http://", "host"},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := New(c.url, ""); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}

// An unreadable token file fails the call before any request leaves the machine.
func TestUnreadableTokenFileFailsBeforeTheRequest(t *testing.T) {
	var hits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"model":"m","choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer srv.Close()

	c := &Client{URL: srv.URL, TokenFile: filepath.Join(t.TempDir(), "none")}

	_, err := c.Chat(context.Background(), Request{Model: "m"})
	if err == nil || !strings.Contains(err.Error(), "llm: token file: read the token file") {
		t.Fatalf("err = %v", err)
	}

	if hits.Load() != 0 {
		t.Errorf("%d requests sent without a token", hits.Load())
	}
}

// A rotated token applies to the next request without a new client.
func TestTokenIsReadOnEveryRequest(t *testing.T) {
	var (
		mu    sync.Mutex
		auths []string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()

		_, _ = w.Write([]byte(`{"model":"m","choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer srv.Close()

	path := writeToken(t, "first-token\n")

	c, err := New(srv.URL, path)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := c.Chat(context.Background(), Request{Model: "m"}); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte("second-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := c.Chat(context.Background(), Request{Model: "m"}); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()

	if len(auths) != 2 || auths[0] != "Bearer first-token" || auths[1] != "Bearer second-token" {
		t.Errorf("authorization headers = %q", auths)
	}
}

// Without llm.token_file the client sends no Authorization header at all.
func TestNoTokenFileSendsNoBearer(t *testing.T) {
	var sawAuth bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, sawAuth = r.Header["Authorization"]
		_, _ = w.Write([]byte(`{"model":"m","choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer srv.Close()

	c, err := New(srv.URL, "")
	if err != nil || c.TokenFile != "" {
		t.Fatalf("%+v %v", c, err)
	}

	if _, err := c.Chat(context.Background(), Request{Model: "m"}); err != nil {
		t.Fatal(err)
	}

	if sawAuth {
		t.Fatal("an Authorization header was sent without a token")
	}
}

func TestChatSendsOpenAIRequestWithBearerToken(t *testing.T) {
	var gotAuth, gotPath string

	var body struct {
		Model     string    `json:"model"`
		Messages  []Message `json:"messages"`
		MaxTokens int       `json:"max_tokens"`
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotPath = r.Header.Get("Authorization"), r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = w.Write([]byte(`{"model":"real-model","choices":[{"message":{"role":"assistant","content":"pong"}}]}`))
	}))
	defer srv.Close()

	c := &Client{URL: srv.URL, TokenFile: writeToken(t, " "+token+"\n")}

	r, err := c.Chat(context.Background(), Request{Model: "auto", MaxTokens: 20, Messages: []Message{{Role: "user", Content: "ping"}}})
	if err != nil {
		t.Fatal(err)
	}

	if r.Content != "pong" || r.Model != "real-model" {
		t.Errorf("reply = %+v", r)
	}

	if gotAuth != "Bearer "+token || gotPath != "/v1/chat/completions" {
		t.Errorf("auth %q path %q", gotAuth, gotPath)
	}

	if body.Model != "auto" || body.MaxTokens != 20 || len(body.Messages) != 1 || body.Messages[0].Content != "ping" {
		t.Errorf("body = %+v", body)
	}
}

func TestChatErrorsNameTheStatusAndNeverTheToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		// A server that echoes the credential or the prompt must not leak it into our error.
		_, _ = w.Write([]byte(`{"error":{"message":"bad key ` + r.Header.Get("Authorization") + `"}}`))
	}))
	defer srv.Close()

	c := &Client{URL: srv.URL, TokenFile: writeToken(t, token)}

	_, err := c.Chat(context.Background(), Request{Model: "auto", Messages: []Message{{Role: "user", Content: "private prompt"}}})
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("err = %v", err)
	}

	if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "private prompt") {
		t.Errorf("error leaks: %v", err)
	}
}

func TestChatRejectsAnswersWithoutContent(t *testing.T) {
	for name, body := range map[string]string{"nochoices": `{"choices":[]}`, "notjson": `nope`, "empty": `{"choices":[{"message":{"content":""}}]}`} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
			defer srv.Close()

			if _, err := (&Client{URL: srv.URL, TokenFile: writeToken(t, token)}).Chat(context.Background(), Request{Model: "m"}); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

func TestChatTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	defer srv.Close()

	start := time.Now()
	if _, err := (&Client{URL: srv.URL, TokenFile: writeToken(t, token), Timeout: 50 * time.Millisecond}).Chat(context.Background(), Request{Model: "m"}); err == nil {
		t.Fatal("want a timeout")
	}

	if time.Since(start) > time.Second {
		t.Fatal("timeout not applied")
	}
}

// A redirect would carry the credential to another host; the client refuses to follow one.
func TestTokenIsNeverSentToARedirectTarget(t *testing.T) {
	var leaked atomic.Bool

	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { leaked.Store(r.Header.Get("Authorization") != "") }))
	defer other.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()

	if _, err := (&Client{URL: srv.URL, TokenFile: writeToken(t, token)}).Chat(context.Background(), Request{Model: "m"}); err == nil {
		t.Fatal("want an error")
	}

	if leaked.Load() {
		t.Fatal("the token reached the redirect target")
	}
}

func TestModels(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "no", http.StatusUnauthorized)

			return
		}

		_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"auto"},{"id":"fusion"}]}`))
	}))
	defer srv.Close()

	got, err := (&Client{URL: srv.URL, TokenFile: writeToken(t, token)}).Models(context.Background())
	if err != nil || len(got) != 2 || got[0] != "auto" {
		t.Fatalf("%v %v", got, err)
	}
}

// TestLive talks to a real endpoint when AIDEVASSIST_LLM_LIVE_URL and AIDEVASSIST_LLM_LIVE_TOKEN_FILE are set.
func TestLive(t *testing.T) {
	url := os.Getenv("AIDEVASSIST_LLM_LIVE_URL")
	if url == "" {
		t.Skip("AIDEVASSIST_LLM_LIVE_URL is not set")
	}

	c, err := New(url, os.Getenv("AIDEVASSIST_LLM_LIVE_TOKEN_FILE"))
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	models, err := c.Models(ctx)
	if err != nil || len(models) == 0 {
		t.Fatalf("models %v: %v", models, err)
	}

	r, err := c.Chat(ctx, Request{Model: "auto", MaxTokens: 20, Messages: []Message{{Role: "user", Content: "Reply with the single word: pong"}}})
	if err != nil || !strings.Contains(strings.ToLower(r.Content), "pong") {
		t.Fatalf("reply %+v: %v", r, err)
	}

	t.Logf("%d models; answered by %s", len(models), r.Model)
}

// Scrubbing an empty token must not touch the endpoint's message.
func TestErrorTextIsIntactWithoutAToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"Invalid API key"}}`))
	}))
	defer srv.Close()

	_, err := (&Client{URL: srv.URL}).Chat(context.Background(), Request{Model: "m"})
	if err == nil || !strings.Contains(err.Error(), "Invalid API key") {
		t.Fatalf("err = %v", err)
	}

	_, err = (&Client{URL: "http://127.0.0.1:1"}).Models(context.Background())
	if err == nil || strings.Contains(err.Error(), "<token>") {
		t.Fatalf("err = %v", err)
	}
}

// reasoning_effort defaults to low; max_tokens is sent only when the client (llm.max_tokens) or the
// request sets it, the request winning.
func TestChatDefaultsAndOptionalMaxTokens(t *testing.T) {
	var got map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"model":"m","choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
	}))
	defer srv.Close()

	msgs := []Message{{Role: "user", Content: "hi"}}

	cases := []struct {
		name   string
		client int
		req    Request
		effort string
		max    any
	}{
		{"unset", 0, Request{}, "low", nil},
		{"client value", 4096, Request{}, "low", float64(4096)},
		{"request wins", 4096, Request{MaxTokens: 20, ReasoningEffort: "high"}, "high", float64(20)},
	}

	for _, tc := range cases {
		tc.req.Model, tc.req.Messages = "auto", msgs

		if _, err := (&Client{URL: srv.URL, MaxTokens: tc.client}).Chat(context.Background(), tc.req); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}

		if got["reasoning_effort"] != tc.effort || got["max_tokens"] != tc.max {
			t.Errorf("%s: body = %v", tc.name, got)
		}
	}
}

// The endpoint's message is cut to 200 bytes on a character boundary: the error goes into logs and JSON.
func TestALongErrorMessageIsCutBetweenCharacters(t *testing.T) {
	long, _ := json.Marshal("x" + strings.Repeat("ä", 150))

	got := reason([]byte(`{"error":{"message":`+string(long)+`}}`), "")
	if want := ": x" + strings.Repeat("ä", 99); got != want {
		t.Errorf("reason = %q (%d bytes), want %q", got, len(got), want)
	}
}
