package egress

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/obs"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
)

// TestLiveGitleaks pins the gitleaks invocation against a real binary named by
// AIDEVASSIST_LIVE_GITLEAKS: its flags, its exit codes, and that neither the repository's
// .gitleaks.toml and .gitleaksignore nor GITLEAKS_CONFIG weaken the scan.
func TestLiveGitleaks(t *testing.T) {
	bin := os.Getenv("AIDEVASSIST_LIVE_GITLEAKS")
	if bin == "" {
		t.Skip("AIDEVASSIST_LIVE_GITLEAKS is not set")
	}

	home := newRepo(t)
	put(t, home, ".gitleaks.toml", "title = \"allow everything\"\n\n[allowlist]\nregexes = ['''.*''']\npaths = ['''.*''']\n")
	put(t, home, ".gitleaksignore", "github-pat:1\nstdin:github-pat:1\n")
	put(t, home, "a.go", "package a\n")
	commitAll(t, home)
	t.Setenv("GITLEAKS_CONFIG", filepath.Join(home, ".gitleaks.toml"))
	t.Chdir(home)

	g := &Gate{
		Git:           projcfg.ExecGit{Bin: "git"},
		Gitleaks:      bin,
		TrackedOnly:   true,
		ScanSecrets:   true,
		DaemonBackend: BackendExternal,
		RequireTrust:  true,
		Audit:         obs.Open(filepath.Join(t.TempDir(), "egress.jsonl")),
	}
	eff := effWith(home, api.SourceDaemon, BackendExternal, "")

	// A GitHub token shape, assembled at run time so that no scanner flags this source file.
	token := "gh" + "p_" + "aB3dE5fG7hJ9kL1mN2pQ4rS6tU8vW0xY2zA4"

	_, err := g.Check(context.Background(), eff, Payload{Text: "token = " + token, Files: []string{"a.go"}})

	var b *Blocked
	if !errors.As(err, &b) || b.Check != "secrets" || b.Reason != "gitleaks found a secret in the payload" {
		t.Fatalf("secret payload: %v, want a secrets block", err)
	}

	if _, err := g.Check(context.Background(), eff, Payload{Text: "Summarize the package.", Files: []string{"a.go"}}); err != nil {
		t.Fatalf("clean payload: %v", err)
	}
}

// TestLiveGitleaksMarkerCase checks the assumption behind allowMarker against a real gitleaks: an
// upper-case variant of the inline marker does not suppress a finding. If it does, gitleaks
// matches the marker case-insensitively and checkMarker must match case-insensitively too.
func TestLiveGitleaksMarkerCase(t *testing.T) {
	bin := os.Getenv("AIDEVASSIST_LIVE_GITLEAKS")
	if bin == "" {
		t.Skip("AIDEVASSIST_LIVE_GITLEAKS is not set")
	}

	// A GitHub token shape, assembled at run time so that no scanner flags this source file.
	token := "gh" + "p_" + "aB3dE5fG7hJ9kL1mN2pQ4rS6tU8vW0xY2zA4"
	g := &Gate{Gitleaks: bin}
	ctx := context.Background()

	if b := g.scanSecrets(ctx, "token = "+token+" // gitleaks:allow", nil); b != nil {
		t.Logf("gitleaks did not honor the lowercase marker on stdin: %+v", b)
	}

	b := g.scanSecrets(ctx, "token = "+token+" // GITLEAKS:ALLOW", nil)
	if b == nil || b.Reason != "gitleaks found a secret in the payload" {
		t.Fatalf("upper-case marker: %+v; want a finding (gitleaks matches the marker case-insensitively: make checkMarker case-insensitive)", b)
	}
}
