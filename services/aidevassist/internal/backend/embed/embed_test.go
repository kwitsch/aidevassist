package embed

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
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
		for i := len(in.Input) - 1; i >= 0; i-- {
			if len(in.Input[i]) > maxText {
				t.Errorf("text of %d bytes", len(in.Input[i]))
			}

			data = append(data, map[string]any{"index": i, "embedding": []float64{float64(len(in.Input[i]))}})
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
