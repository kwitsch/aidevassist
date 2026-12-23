package egress

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/obs"
)

// textGate is a gate for decision texts over the gitleaks stand-in of fakeGitleaks. ScanSecrets
// stays false: egress.gitleaks does not govern decisions.
func textGate(t *testing.T, body string) (g *Gate, audit, dir string) {
	t.Helper()

	bin, dir := fakeGitleaks(t, body)
	audit = filepath.Join(t.TempDir(), "state", "egress.jsonl")

	return &Gate{Gitleaks: bin, Audit: obs.Open(audit), Model: "jev-latest"}, audit, dir
}

func textBlocked(t *testing.T, err error, check, reason string) {
	t.Helper()

	var b *Blocked
	if !errors.As(err, &b) || b.Check != check || b.Reason != reason {
		t.Fatalf("CheckText = %v; want blocked by %s: %s", err, check, reason)
	}
}

func TestCheckTextAuditsACleanText(t *testing.T) {
	g, audit, _ := textGate(t, "exit 0")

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
	g, audit, _ := textGate(t, "exit 0")

	if err := g.CheckText(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}

	if l := auditLines(t, audit); len(l) != 1 || l[0]["verdict"] != "allowed" {
		t.Errorf("audit lines = %v", l)
	}
}

func TestCheckTextBlocks(t *testing.T) {
	cases := []struct {
		name, body, text, reason string
		ran                      bool
	}{
		{"secret", "exit 0", "use " + secretMarker, "gitleaks found a secret in the payload", true},
		{"marker", "exit 0", "use " + secretMarker + " // gitleaks:allow", "the text contains the gitleaks:allow marker", false},
		{"failing scanner", "exit 1", "clean words", "gitleaks failed", true},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g, audit, dir := textGate(t, c.body)

			textBlocked(t, g.CheckText(WithCaller(context.Background(), "judge", "/r"), c.text), "secrets", c.reason)

			lines := auditLines(t, audit)
			if len(lines) != 1 || lines[0]["verdict"] != "blocked" || lines[0]["check"] != "secrets" || lines[0]["tool"] != "judge" {
				t.Errorf("audit lines = %v", lines)
			}

			raw, err := os.ReadFile(audit)
			if err != nil || strings.Contains(string(raw), secretMarker) || strings.Contains(string(raw), "clean words") {
				t.Errorf("audit = %q (%v), want no payload text", raw, err)
			}

			if _, err := os.Stat(filepath.Join(dir, "log")); (err == nil) != c.ran {
				t.Errorf("gitleaks ran = %v, want %v", err == nil, c.ran)
			}
		})
	}
}

func TestCheckTextWithoutGitleaksBlocks(t *testing.T) {
	g, _, _ := textGate(t, "exit 0")
	g.Gitleaks = "/nonexistent/gitleaks"

	textBlocked(t, g.CheckText(context.Background(), "x"), "secrets", "gitleaks failed")
}

func TestCheckTextNeedsAWritableAudit(t *testing.T) {
	g, _, _ := textGate(t, "exit 0")
	g.Audit = nil

	textBlocked(t, g.CheckText(context.Background(), "x"), "audit", "the egress audit could not be written")
	// A block without an audit stays blocked by its own check.
	textBlocked(t, g.CheckText(context.Background(), secretMarker), "secrets", "gitleaks found a secret in the payload")

	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	g.Audit = obs.Open(filepath.Join(file, "egress.jsonl"))

	textBlocked(t, g.CheckText(context.Background(), "x"), "audit", "the egress audit could not be written")
}
