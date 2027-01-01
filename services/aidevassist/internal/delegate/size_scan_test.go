package delegate

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/d1"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/egress"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/obs"
)

type countingChild struct{ calls int }

func (c *countingChild) Structured(context.Context, string, string, []byte) (json.RawMessage, error) {
	c.calls++

	return nil, errors.New("no answer")
}

// The child sees the cut state only. A key that lies across the cut is found in the uncut one.
func TestSizeScansTheUncutTaskForAnOpencodeChild(t *testing.T) {
	scanner, err := egress.SecretScanner()
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	defer srv.Close()

	const line = "no key material, a filler line of the armored block for tests 0123\n"

	// Put together at run time, so that no scanner flags this file.
	key := "-----BEGIN PGP PRIVATE" + " KEY BLOCK-----\n" + strings.Repeat(line, 20) + "-----END PGP PRIVATE" + " KEY BLOCK-----\n"
	task := strings.Repeat("plain word\n", 420) + key + strings.Repeat("plain word\n", 400)

	if cut, was := CutMiddle(task, api.MaxSizeState); !was || strings.Contains(cut, "-----END") || !strings.Contains(cut, "-----BEGIN") {
		t.Fatal("the key does not lie across the cut")
	}

	for name, c := range map[string]*d1.Client{
		"backend":  {Backend: d1.BackendOpencode},
		"fallback": {URL: srv.URL, Fallback: true},
	} {
		child := &countingChild{}
		gate := &egress.Gate{Scanner: scanner, Audit: obs.Open(filepath.Join(t.TempDir(), "audit.jsonl"))}
		c.Timeout, c.Claude, c.ChildModel, c.ChildBackend, c.ChildCheck = 10*time.Second, child, "acme/d", d1.BackendOpencode, gate.CheckText

		_, err := Size(context.Background(), c, api.SizeInput{Task: task})

		var blocked *egress.Blocked
		if !errors.As(err, &blocked) || blocked.Check != "secrets" || child.calls != 0 || c.Stats().Requests != 0 {
			t.Errorf("%s: err = %v, %d children, stats %+v", name, err, child.calls, c.Stats())
		}
	}
}
