package embed

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestEmbedBatchesCutsAndKeepsTheOrder(t *testing.T) {
	var sizes []int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Model string
			Input []string
		}

		_ = json.NewDecoder(r.Body).Decode(&in)

		if r.URL.Path != "/v1/embeddings" || in.Model != "m" {
			t.Errorf("path %q model %q", r.URL.Path, in.Model)
		}

		sizes = append(sizes, len(in.Input))

		data := []any{}

		// Backwards: the index counts, not the position.
		for i, v := range slices.Backward(in.Input) {
			if len(v) > maxText {
				t.Errorf("text of %d bytes", len(v))
			}

			data = append(data, map[string]any{"index": i, "embedding": []float64{float64(len(v))}})
		}

		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer srv.Close()

	texts := make([]string, batch+2)
	for i := range texts {
		texts[i] = strings.Repeat("a", i+1)
	}

	texts[1] = strings.Repeat("ü", maxText)

	for _, suffix := range []string{"", "/v1", "/v1/"} {
		sizes = nil

		got, err := (&Client{URL: srv.URL + suffix, Model: "m", Timeout: time.Second}).Embed(context.Background(), texts)
		if err != nil || len(got) != len(texts) || got[0][0] != 1 || got[batch+1][0] != batch+2 || fmt.Sprint(sizes) != fmt.Sprint([]int{batch, 2}) {
			t.Fatalf("%q: %d vectors, sizes %v, err %v", suffix, len(got), sizes, err)
		}
	}
}

func TestEmbedErrors(t *testing.T) {
	for name, answer := range map[string]string{"missing": `{"data":[{"embedding":[1]}]}`, "unknown index": `{"data":[{"index":7,"embedding":[1]}]}`, "malformed": `nope`, "uneven": `{"data":[{"embedding":[1]},{"embedding":[1,2]}]}`, "status": ""} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if answer == "" {
					w.WriteHeader(http.StatusBadGateway)
				}

				_, _ = w.Write([]byte(answer))
			}))
			defer srv.Close()

			if _, err := (&Client{URL: srv.URL}).Embed(context.Background(), []string{"a", "b"}); err == nil {
				t.Error("want an error")
			}
		})
	}
}

// A redirect would carry the texts to a host that the egress decision did not look at.
func TestEmbedDoesNotFollowARedirect(t *testing.T) {
	var reached atomic.Bool

	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached.Store(true)

		_, _ = w.Write([]byte(`{"data":[{"embedding":[1]}]}`))
	}))
	defer other.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()

	_, err := (&Client{URL: srv.URL}).Embed(context.Background(), []string{"a"})
	if err == nil || !strings.Contains(err.Error(), "status 307") {
		t.Errorf("err = %v, want the redirect as a failed status", err)
	}

	if reached.Load() {
		t.Error("the texts were sent to the target of the redirect")
	}
}
