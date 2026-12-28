package egress

import (
	"bytes"
	"context"
	"log"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
)

// secretMarker is what fakeScanner takes for a secret.
const secretMarker = "AKIA_FAKE_SECRET"

// fakeScanner keeps every text it gets. It finds secretMarker, or fails with err when that is set.
type fakeScanner struct {
	err error

	mu    sync.Mutex
	texts []string
}

func (f *fakeScanner) scan(_ context.Context, text string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.texts = append(f.texts, text)

	if f.err != nil {
		return false, f.err
	}

	return strings.Contains(text, secretMarker), nil
}

func (f *fakeScanner) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	return slices.Clone(f.texts)
}

// captureLog collects the process log. The returned function ends that and returns what was logged.
func captureLog(t *testing.T) (logged func() string) {
	t.Helper()

	var buf bytes.Buffer

	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	return func() string {
		log.SetOutput(os.Stderr)

		return buf.String()
	}
}
