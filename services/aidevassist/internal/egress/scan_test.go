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
	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	good, bad := (&fakeScanner{}).scan, (&fakeScanner{err: errors.New("broken")}).scan

	for name, c := range map[string]struct {
		ctx     context.Context
		scanner ScanFunc
		text    string
		secret  bool
		ok      bool
	}{
		"clean":          {context.Background(), good, "a text", false, true},
		"finding":        {context.Background(), good, "key " + secretMarker, true, false},
		"a marker alone": {context.Background(), good, "x // gitleaks:allow", false, true},
		"failing":        {context.Background(), bad, "a text", false, false},
		"no scanner":     {context.Background(), nil, "a text", false, false},
		"ctx":            {canceled, good, "a text", false, false},
	} {
		t.Run(name, func(t *testing.T) {
			captureLog(t)

			audit := filepath.Join(t.TempDir(), "egress.jsonl")
			g := &Gate{Scanner: c.scanner, Audit: obs.Open(audit)}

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
