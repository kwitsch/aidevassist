package egress

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/obs"
)

// textGate is a gate for decision texts over a fakeScanner. ScanSecrets stays false: it does not
// govern decisions.
func textGate(t *testing.T) (g *Gate, audit string, scanner *fakeScanner) {
	t.Helper()

	scanner = &fakeScanner{}
	audit = filepath.Join(t.TempDir(), "state", "egress.jsonl")

	return &Gate{Scanner: scanner.scan, Audit: obs.Open(audit), Model: "jev-latest"}, audit, scanner
}

func TestCheckTextAuditsACleanText(t *testing.T) {
	g, audit, _ := textGate(t)

	if err := g.CheckText(WithCaller(context.Background(), "gate", "/r"), "find the parser"); err != nil {
		t.Fatal(err)
	}

	lines := auditLines(t, audit)
	if len(lines) != 1 {
		t.Fatalf("audit lines = %v, want one", lines)
	}

	want := map[string]any{"tool": "gate", "repo": "/r", "model": "jev-latest", "bytes": float64(len("find the parser")),
		"files": float64(0), "source": "daemon", "verdict": "allowed"}
	for k, v := range want {
		if lines[0][k] != v {
			t.Errorf("audit %s = %v, want %v", k, lines[0][k], v)
		}
	}

	if _, ok := lines[0]["check"]; ok {
		t.Errorf("allowed line names a check: %v", lines[0])
	}

	raw, err := os.ReadFile(audit)
	if err != nil || strings.Contains(string(raw), "parser") {
		t.Errorf("audit = %q (%v), want no payload text", raw, err)
	}
}

func TestCheckTextWithoutACallerIsChecked(t *testing.T) {
	g, audit, _ := textGate(t)

	if err := g.CheckText(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}

	if l := auditLines(t, audit); len(l) != 1 || l[0]["verdict"] != "allowed" {
		t.Errorf("audit lines = %v", l)
	}
}

func TestCheckTextBlocks(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	for name, c := range map[string]struct {
		ctx          context.Context
		err          error
		text, reason string
	}{
		"a secret":          {context.Background(), nil, "use " + secretMarker, "the payload holds a secret"},
		"a failing scanner": {context.Background(), errors.New("broken"), "clean words", "the secret scan failed"},
		"an ended context":  {canceled, nil, "clean words", "the secret scan failed"},
	} {
		t.Run(name, func(t *testing.T) {
			captureLog(t)

			g, audit, scanner := textGate(t)
			scanner.err = c.err

			blockedBy(t, nil, g.CheckText(WithCaller(c.ctx, "judge", "/r"), c.text), "secrets", c.reason)

			lines := auditLines(t, audit)
			if len(lines) != 1 || lines[0]["verdict"] != "blocked" || lines[0]["check"] != "secrets" || lines[0]["tool"] != "judge" {
				t.Errorf("audit lines = %v", lines)
			}

			if auditHolds(t, audit, secretMarker) || auditHolds(t, audit, "clean words") {
				t.Error("the audit holds payload text")
			}
		})
	}
}

func TestCheckTextWithoutAScannerBlocks(t *testing.T) {
	g, _, _ := textGate(t)
	g.Scanner = nil

	blockedBy(t, nil, g.CheckText(context.Background(), "x"), "secrets", reasonScanFailed)
}

func TestCheckTextScansEveryTextAlone(t *testing.T) {
	g, audit, scanner := textGate(t)
	errs := make(chan error, 8)

	texts := []string{"a", "b", "c", "d", "e", "f", "g", "use " + secretMarker}
	for _, text := range texts {
		go func() { errs <- g.CheckText(context.Background(), text) }()
	}

	blocked := 0

	for range texts {
		if err := <-errs; err != nil {
			blocked++

			blockedBy(t, nil, err, "secrets", reasonSecret)
		}
	}

	if got := scanner.seen(); blocked != 1 || !slices.Equal(slices.Sorted(slices.Values(got)), texts) {
		t.Errorf("%d blocks, scanned %q; want one block and every text alone", blocked, got)
	}

	if lines := auditLines(t, audit); len(lines) != len(texts) {
		t.Errorf("%d audit lines, want %d", len(lines), len(texts))
	}
}

func TestCheckTextNeedsAWritableAudit(t *testing.T) {
	captureLog(t)

	g, _, _ := textGate(t)
	g.Audit = nil

	blockedBy(t, nil, g.CheckText(context.Background(), "x"), "audit", "the egress audit could not be written")
	// A block without an audit stays blocked by its own check.
	blockedBy(t, nil, g.CheckText(context.Background(), secretMarker), "secrets", reasonSecret)

	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	g.Audit = obs.Open(filepath.Join(file, "egress.jsonl"))

	blockedBy(t, nil, g.CheckText(context.Background(), "x"), "audit", "the egress audit could not be written")
}
