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
	"testing"
	"time"
)

const token = "secret-token-value"

func writeToken(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "llm-token")
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}

	return path
}

func TestFromFileReadsAndTrimsTheToken(t *testing.T) {
	c, err := FromFile("http://x/", writeToken(t, " "+token+"\n", 0o600))
	if err != nil || c.Token != token || c.URL != "http://x" {
		t.Fatalf("%+v %v", c, err)
	}
}

func TestFromFileRefusals(t *testing.T) {
	good := writeToken(t, token, 0o600)

	cases := map[string]struct{ url, path, want string }{
		"no path":          {"http://x", "", "llm.token_file"},
		"missing file":     {"http://x", filepath.Join(t.TempDir(), "none"), "read the token"},
		"empty file":       {"http://x", writeToken(t, "\n", 0o600), "empty"},
		"group readable":   {"http://x", writeToken(t, token, 0o640), "0640"},
		"world readable":   {"http://x", writeToken(t, token, 0o644), "0644"},
		"non-http url":     {"ftp://x", good, "http"},
		"url without host": {"http://", good, "host"},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := FromFile(c.url, c.path)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want it to contain %q", err, c.want)
			}

			if strings.Contains(err.Error(), token) {
				t.Errorf("error leaks the token: %v", err)
			}
		})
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

	c := &Client{URL: srv.URL, Token: token}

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

	c := &Client{URL: srv.URL, Token: token}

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

			if _, err := (&Client{URL: srv.URL, Token: token}).Chat(context.Background(), Request{Model: "m"}); err == nil {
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
	if _, err := (&Client{URL: srv.URL, Token: token, Timeout: 50 * time.Millisecond}).Chat(context.Background(), Request{Model: "m"}); err == nil {
		t.Fatal("want a timeout")
	}

	if time.Since(start) > time.Second {
		t.Fatal("timeout not applied")
	}
}

// A redirect would carry the credential to another host; the client refuses to follow one.
func TestTokenIsNeverSentToARedirectTarget(t *testing.T) {
	var leaked bool

	other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { leaked = r.Header.Get("Authorization") != "" }))
	defer other.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()

	if _, err := (&Client{URL: srv.URL, Token: token}).Chat(context.Background(), Request{Model: "m"}); err == nil {
		t.Fatal("want an error")
	}

	if leaked {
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

	got, err := (&Client{URL: srv.URL, Token: token}).Models(context.Background())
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

	c, err := FromFile(url, os.Getenv("AIDEVASSIST_LLM_LIVE_TOKEN_FILE"))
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
