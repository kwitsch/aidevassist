// Package recordtest shows tests which steps and guarded texts code captures.
package recordtest

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/record"
)

// Result is what one call captured.
type Result struct {
	Steps []map[string]any
	// Scanned is the text the secret scan got, guarded texts included.
	Scanned string
}

// Kind returns the steps of one kind.
func (r Result) Kind(kind string) []map[string]any {
	var out []map[string]any

	for _, s := range r.Steps {
		if s["kind"] == kind {
			out = append(out, s)
		}
	}

	return out
}

// Run runs f with a context that holds a call, writes its record and reads it again.
func Run(t *testing.T, f func(ctx context.Context)) Result {
	t.Helper()

	var out Result

	dir := t.TempDir()
	w := record.NewWriter(dir)
	w.Configure(record.Limits{MaxBytes: 1 << 30, Keep: 24 * time.Hour}, func(_ context.Context, text string) error {
		out.Scanned = text

		return nil
	})

	c := record.NewCall()
	f(record.WithCall(context.Background(), c))
	w.Submit(record.Entry{Time: time.Now(), Tool: "explore"}, c)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	w.Close(ctx)

	paths, err := filepath.Glob(filepath.Join(dir, "calls-*.jsonl"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("segments = %v, %v; want one", paths, err)
	}

	raw, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}

	var line struct {
		Steps []map[string]any `json:"steps"`
	}

	if err := json.Unmarshal(raw, &line); err != nil {
		t.Fatal(err)
	}

	out.Steps = line.Steps

	return out
}
