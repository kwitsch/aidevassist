package egress

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gittest"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/obs"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
)

// liveToken has the shape of a GitHub token. It is assembled at run time so that no scanner flags
// this source file.
var liveToken = "gh" + "p_" + "aB3dE5fG7hJ9kL1mN2pQ4rS6tU8vW0xY2zA4"

// liveGitleaks returns the gitleaks binary named by AIDEVASSIST_LIVE_GITLEAKS and skips the test
// without one.
func liveGitleaks(t *testing.T) string {
	t.Helper()

	bin := os.Getenv("AIDEVASSIST_LIVE_GITLEAKS")
	if bin == "" {
		t.Skip("AIDEVASSIST_LIVE_GITLEAKS is not set")
	}

	return bin
}

// TestLiveGitleaks pins the gitleaks invocation against a real binary named by
// AIDEVASSIST_LIVE_GITLEAKS: its flags, its exit codes, and that neither the repository's
// .gitleaks.toml and .gitleaksignore nor GITLEAKS_CONFIG weaken the scan.
func TestLiveGitleaks(t *testing.T) {
	bin := liveGitleaks(t)

	home := gittest.Repo(t)
	put(t, home, ".gitleaks.toml", "title = \"allow everything\"\n\n[allowlist]\nregexes = ['''.*''']\npaths = ['''.*''']\n")
	put(t, home, ".gitleaksignore", "github-pat:1\nstdin:github-pat:1\n")
	put(t, home, "a.go", "package a\n")
	gittest.CommitAll(t, home, "c")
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

	_, err := g.Check(context.Background(), eff, Payload{Text: "token = " + liveToken, Files: []string{"a.go"}})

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
	g := &Gate{Gitleaks: liveGitleaks(t)}
	ctx := context.Background()

	if b := g.scanSecrets(ctx, "token = "+liveToken+" // gitleaks:allow", nil); b != nil {
		t.Logf("gitleaks did not honor the lowercase marker on stdin: %+v", b)
	}

	b := g.scanSecrets(ctx, "token = "+liveToken+" // GITLEAKS:ALLOW", nil)
	if b == nil || b.Reason != "gitleaks found a secret in the payload" {
		t.Fatalf("upper-case marker: %+v; want a finding (gitleaks matches the marker case-insensitively: make checkMarker case-insensitive)", b)
	}
}

// liveText is n bytes of plain lines without a blank line that hold token at offset at. A neutral
// "see " goes in front of the token, except at offset 0. An empty token gives a clean text.
func liveText(n, at int, token string) string {
	const line = "plain words that no rule of a scanner knows\n"

	fill := func(n int) string { return strings.Repeat(line, n/len(line)+1)[:n] }

	if token == "" {
		return fill(n)
	}

	head := ""
	if at > 0 {
		head = fill(at-len("see ")) + "see "
	}

	rest := n - at - len(token)
	if rest == 0 {
		return head + token
	}

	return head + token + "\n" + fill(rest-1)
}

func liveInput(t *testing.T, jobs []*scanJob) string {
	t.Helper()

	raw, err := io.ReadAll(gitleaksInput(gitleaksBody("", sharedFiles(jobs))))
	if err != nil {
		t.Fatal(err)
	}

	return string(raw)
}

// TestLiveSharedScanChunk is the regression test for the chunk cut of gitleaks: a token that a scan
// of its text finds must be found too when the text waits behind a large clean one. Joined, the
// token lies across offset 125,000, where gitleaks 8.30.1 cuts its first chunk.
func TestLiveSharedScanChunk(t *testing.T) {
	g := &Gate{Gitleaks: liveGitleaks(t)}

	const (
		clean  = 90_000
		offset = 124_990
	)

	start := len(gitleaksPrefix) + 1 + clean + len(textGap) + 1
	jobs := scanJobs(liveText(clean, 0, ""), liveText(60_000, offset-start, liveToken))

	joined := liveInput(t, jobs)
	if got := strings.Index(joined, liveToken); got != offset {
		t.Fatalf("the token starts at %d of the joined input, want %d", got, offset)
	}

	if b := g.scanSecrets(context.Background(), jobs[1].text, nil); b == nil || b.Reason != reasonSecret {
		t.Fatalf("alone: %+v, want a finding", b)
	}

	// The queue shifts and clears its slice while it empties, so it gets a copy: jobs is read below.
	g.scans.running, g.scans.waiting = true, slices.Clone(jobs)
	g.runScans()

	if b := <-jobs[0].done; b != nil {
		t.Errorf("the clean text: %+v, want no block", b)
	}

	if b := <-jobs[1].done; b == nil || b.Reason != reasonSecret {
		t.Errorf("queued behind the clean text: %+v, want a finding", b)
	}
}

// TestLiveSharedScanOffsets checks that a full shared run still lies inside one gitleaks chunk. Run
// it with every new gitleaks version.
func TestLiveSharedScanOffsets(t *testing.T) {
	g := &Gate{Gitleaks: liveGitleaks(t)}

	const first = 45_000

	second := maxSharedBytes - len(gitleaksPrefix) - 1 - 2*(len(textGap)+1) - first
	start := len(gitleaksPrefix) + 1 + first + len(textGap) + 1

	cases := map[string][]*scanJob{
		"at the start":  scanJobs(liveText(first, 0, liveToken), liveText(second, 0, "")),
		"across 65,536": scanJobs(liveText(first, 0, ""), liveText(second, 65_536-20-start, liveToken)),
		"at the end":    scanJobs(liveText(first, 0, ""), liveText(second, second-len(liveToken), liveToken)),
	}

	for name, jobs := range cases {
		t.Run(name, func(t *testing.T) {
			q := &scanQueue{running: true, waiting: jobs}

			run := q.next()
			if n := len(liveInput(t, run)); len(run) != 2 || n != maxSharedBytes {
				t.Fatalf("a run of %d texts and %d bytes, want 2 and %d", len(run), n, maxSharedBytes)
			}

			if b := g.scanSecrets(context.Background(), "", sharedFiles(run)); b == nil || b.Reason != reasonSecret {
				t.Errorf("shared run: %+v, want a finding", b)
			}
		})
	}
}

// TestLiveGitleaksBinaryPrefixes checks that a text that starts like a binary file is scanned:
// gitleaks skips an input whose type it identifies as binary.
func TestLiveGitleaksBinaryPrefixes(t *testing.T) {
	g := &Gate{Gitleaks: liveGitleaks(t)}
	prefixes := []string{"MZ", "%PDF-1.4", "%!PS", "SQLi", "BZh", `{\rtf`, strings.Repeat("a", 257) + "ustar"}

	for _, prefix := range prefixes {
		if b := g.scanSecrets(context.Background(), prefix+"\ntoken = "+liveToken, nil); b == nil || b.Reason != reasonSecret {
			t.Errorf("text starting with %.8q: %+v, want a finding", prefix, b)
		}
	}
}

// TestLiveLargeTextScan checks that no token of a large single text is lost on a gitleaks chunk cut,
// and logs what the scan of the largest request costs. Run it with every new gitleaks version.
func TestLiveLargeTextScan(t *testing.T) {
	g := &Gate{Gitleaks: liveGitleaks(t)}
	cut := maxSharedBytes - len(gitleaksPrefix)

	for _, at := range []int{124_980, 124_990, cut - 20, cut - windowOverlap - 20, 250_000 - len(liveToken)} {
		if b := g.scanSecrets(context.Background(), liveText(250_000, at, liveToken), nil); b == nil || b.Reason != reasonSecret {
			t.Errorf("token at %d: %+v, want a finding", at, b)
		}
	}

	text := liveText(1<<20, 0, "")
	begin := time.Now()

	if b := g.scanSecrets(context.Background(), text, nil); b != nil {
		t.Errorf("clean text: %+v", b)
	}

	t.Logf("scan of 1 MiB: %v", time.Since(begin).Round(10*time.Millisecond))
}

// TestLiveGitleaksKeyBehindAPipeBuffer is the regression test for the read size of gitleaks: it ends
// a chunk at the first blank line after one read of its stdin, so that a key with a blank line behind
// the first 64 KiB of a window passed when the window came through a pipe with a buffer of that
// size. A kernel with larger pipes hides the fault; the regular file as stdin removes it.
func TestLiveGitleaksKeyBehindAPipeBuffer(t *testing.T) {
	g := &Gate{Gitleaks: liveGitleaks(t)}

	for name, c := range map[string]struct {
		at    int
		blank bool
	}{
		"a blank line at 66,000": {66_000, true},
		"a blank line at 80,000": {80_000, true},
		"no blank line":          {80_000, false},
	} {
		t.Run(name, func(t *testing.T) {
			text := liveText(88_000, c.at, fakeKey(1_000, c.blank))
			if n := len(gitleaksWindows(gitleaksBody(text, nil))); n != 1 {
				t.Fatalf("%d windows, want 1", n)
			}

			if b := g.scanSecrets(context.Background(), text, nil); b == nil || b.Reason != reasonSecret {
				t.Errorf("%+v, want a finding", b)
			}
		})
	}
}

// TestLiveGitleaksKeyAcrossAWindow checks that a key block longer than windowOverlap is found in a
// large text wherever it lies, across the end of a window included, and that a header alone is not
// one.
func TestLiveGitleaksKeyAcrossAWindow(t *testing.T) {
	g := &Gate{Gitleaks: liveGitleaks(t)}
	key := fakeKey(12_000, true)

	for _, at := range []int{20_000, 80_000, 84_000} {
		if b := g.scanSecrets(context.Background(), liveText(96_000, at, key), nil); b == nil || b.Reason != reasonSecret {
			t.Errorf("a key at %d: %+v, want a finding", at, b)
		}
	}

	header, _, _ := strings.Cut(key, "\n")
	if b := g.scanSecrets(context.Background(), liveText(96_000, 80_000, header), nil); b != nil {
		t.Errorf("a header without a key: %+v, want no block", b)
	}
}

// TestLiveCheckTextTime logs what a check of the size of one explore filter request costs.
func TestLiveCheckTextTime(t *testing.T) {
	bin := liveGitleaks(t)

	g := &Gate{Gitleaks: bin, Audit: obs.Open(filepath.Join(t.TempDir(), "egress.jsonl"))}
	text := liveText(3000, 0, "")
	begin := time.Now()

	if err := g.CheckText(context.Background(), text); err != nil {
		t.Fatal(err)
	}

	one := time.Since(begin)
	begin = time.Now()

	var wg sync.WaitGroup

	for range 12 {
		wg.Go(func() {
			if err := g.CheckText(context.Background(), text); err != nil {
				t.Error(err)
			}
		})
	}

	wg.Wait()
	t.Logf("one filter-sized check: %v; 12 parallel checks: %v", one.Round(10*time.Millisecond), time.Since(begin).Round(10*time.Millisecond))
}
