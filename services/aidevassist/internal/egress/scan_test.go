package egress

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/obs"
)

func TestScan(t *testing.T) {
	good, _ := fakeGitleaks(t, "exit 0")
	bad, _ := fakeGitleaks(t, "exit 1")

	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	for name, c := range map[string]struct {
		ctx    context.Context
		bin    string
		text   string
		secret bool
		ok     bool
	}{
		"clean":   {context.Background(), good, "a text", false, true},
		"finding": {context.Background(), good, "key " + secretMarker, true, false},
		"marker":  {context.Background(), good, "x // gitleaks:allow", true, false},
		"failing": {context.Background(), bad, "a text", false, false},
		"missing": {context.Background(), "/nonexistent/gitleaks", "a text", false, false},
		"ctx":     {canceled, good, "a text", false, false},
	} {
		t.Run(name, func(t *testing.T) {
			audit := filepath.Join(t.TempDir(), "egress.jsonl")
			g := &Gate{Gitleaks: c.bin, Audit: obs.Open(audit)}

			err := g.Scan(c.ctx, c.text)
			if (err == nil) != c.ok || errors.Is(err, ErrSecret) != c.secret {
				t.Errorf("err = %v, want ok %v, secret %v", err, c.ok, c.secret)
			}

			if _, err := os.Stat(audit); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the scan wrote an audit line: %v", err)
			}
		})
	}
}
