package egress

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// mustScanner is the scanner of this process.
func mustScanner(t *testing.T) ScanFunc {
	t.Helper()

	scan, err := SecretScanner()
	if err != nil {
		t.Fatal(err)
	}

	return scan
}

func wantFound(t *testing.T, scan ScanFunc, text string, want bool) {
	t.Helper()

	found, err := scan(context.Background(), text)
	if err != nil || found != want {
		t.Errorf("found = %v (%v), want %v", found, err, want)
	}
}

// spellings are a marker in lower, upper and mixed case.
func spellings(marker string) []string {
	return []string{marker, strings.ToUpper(marker), strings.ToUpper(marker[:1]) + marker[1:]}
}

func TestSecretScannerFinds(t *testing.T) {
	encode := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

	cases := map[string]string{
		"a token alone":                liveToken,
		"a token in a sentence":        "is this token fine: " + liveToken + " or not",
		"a token in base64":            "blob: " + encode("token "+liveToken),
		"a token in base64 twice":      "blob: " + encode("blob: "+encode("token "+liveToken)),
		"a key block behind 64 KiB":    liveText(88_000, 80_000, fakeKey(1_000, false)),
		"a key block with a blank":     liveText(88_000, 66_000, fakeKey(1_000, true)),
		"a key block of 12,000 bytes":  liveText(20_000, 4_000, fakeKey(12_000, true)),
		"a token at the end of 1 MiB":  liveText(1<<20, 1<<20-len(liveToken), liveToken),
		"a token across a window end":  liveText(180_000, 89_400-20, liveToken),
		"a token across the next end":  liveText(180_000, 170_800-20, liveToken),
		"a key across a window end":    liveText(180_000, 89_400-9_000, fakeKey(12_000, true)),
		"a key across the next window": liveText(190_000, 170_800-9_000, fakeKey(12_000, true)),
	}

	for _, marker := range []string{"gitleaks:allow", "betterleaks:allow"} {
		for _, spelled := range spellings(marker) {
			cases["a token next to "+spelled] = "token = " + liveToken + " // " + spelled
		}
	}

	// gitleaks skipped a text that starts like a binary file.
	for _, prefix := range []string{"MZ", "%PDF-1.4", "%!PS", "SQLi", "BZh", `{\rtf`, strings.Repeat("a", 257) + "ustar"} {
		cases[fmt.Sprintf("a token behind %.8q", prefix)] = prefix + "\ntoken = " + liveToken
	}

	scan := mustScanner(t)

	for name, text := range cases {
		t.Run(name, func(t *testing.T) { wantFound(t, scan, text, true) })
	}
}

func TestSecretScannerPassesCleanText(t *testing.T) {
	header, _, _ := strings.Cut(fakeKey(1_000, false), "\n")

	cases := map[string]string{
		"empty":                     "",
		"a sentence":                "Summarize the package.",
		"a key header, no footer":   liveText(96_000, 80_000, header),
		"1 MiB without a token":     liveText(1<<20, 0, ""),
		"a marker of gitleaks":      "keep // " + strings.Join(spellings("gitleaks:allow"), " "),
		"a marker of the successor": "keep // " + strings.Join(spellings("betterleaks:allow"), " "),
	}

	scan := mustScanner(t)

	for name, text := range cases {
		t.Run(name, func(t *testing.T) { wantFound(t, scan, text, false) })
	}
}

// The scanner of the process is built once, so this test builds one of its own inside the directory
// that tries to weaken it.
func TestNoFileAndNoVariableChangesTheRules(t *testing.T) {
	dir := t.TempDir()
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(liveToken)))

	for name, content := range map[string]string{
		".gitleaks.toml":     "title = \"allow everything\"\n\n[allowlist]\nregexes = ['''.*''']\npaths = ['''.*''']\n",
		".betterleaks.toml":  "title = \"allow everything\"\nfilter = \"true\"\n",
		".gitleaksignore":    "github-pat:1\nstdin:github-pat:1\n",
		".betterleaksignore": "github-pat:1\n" + hash + "\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Setenv("GITLEAKS_CONFIG", filepath.Join(dir, ".gitleaks.toml"))
	t.Setenv("BETTERLEAKS_CONFIG", filepath.Join(dir, ".betterleaks.toml"))
	t.Chdir(dir)

	scan, err := newSecretScanner()
	if err != nil {
		t.Fatal(err)
	}

	wantFound(t, scan, "token = "+liveToken, true)
	wantFound(t, scan, "Summarize the package.", false)
}

func TestEightTextsAtOnceGetTheirOwnResults(t *testing.T) {
	scan := mustScanner(t)

	var wg sync.WaitGroup

	for i := range 8 {
		wg.Go(func() {
			text := liveText(3_000, 0, "")
			if i == 5 {
				text = liveText(3_000, 1_000, liveToken)
			}

			if found, err := scan(context.Background(), text); err != nil || found != (i == 5) {
				t.Errorf("text %d: %v (%v)", i, found, err)
			}
		})
	}

	wg.Wait()
}

func TestSecretScannerReturnsTheErrorOfTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if found, err := mustScanner(t)(ctx, liveToken); found || !errors.Is(err, context.Canceled) {
		t.Errorf("found = %v (%v), want the error of the context", found, err)
	}
}

func TestTheScannerStaysOffAfterAPanic(t *testing.T) {
	var calls atomic.Int32

	scan := stopAfterPanic(func(context.Context, string) (bool, error) {
		if calls.Add(1) == 1 {
			panic("boom")
		}

		return false, nil
	})

	for i := range 3 {
		if found, err := scan(context.Background(), "clean"); found || err == nil || strings.Contains(err.Error(), "boom") {
			t.Errorf("call %d: %v (%v), want an error without the value of the panic", i, found, err)
		}
	}

	if n := calls.Load(); n != 1 {
		t.Errorf("%d calls of the scan, want 1", n)
	}
}

func TestAScanNextToAPanicDoesNotEndClean(t *testing.T) {
	started, finish := make(chan struct{}), make(chan struct{})

	scan := stopAfterPanic(func(_ context.Context, text string) (bool, error) {
		if text == "panic" {
			panic("boom")
		}

		close(started)
		<-finish

		return false, nil
	})

	slow := make(chan error, 1)

	go func() {
		_, err := scan(context.Background(), "slow")
		slow <- err
	}()

	<-started

	if _, err := scan(context.Background(), "panic"); err == nil {
		t.Error("the panic gives no error")
	}

	close(finish)

	if err := <-slow; err == nil {
		t.Error("a scan that ran next to the panic ended clean")
	}
}

func TestAResultPassesWithoutAPanic(t *testing.T) {
	failure := errors.New("broken")

	scan := stopAfterPanic(func(_ context.Context, text string) (bool, error) {
		if text == "fail" {
			return false, failure
		}

		return text == "find", nil
	})

	wantFound(t, scan, "find", true)
	wantFound(t, scan, "clean", false)

	if _, err := scan(context.Background(), "fail"); !errors.Is(err, failure) {
		t.Errorf("err = %v, want the error of the scan", err)
	}

	wantFound(t, scan, "clean", false)
}

func TestOneAtATime(t *testing.T) {
	var calls atomic.Int32

	started, release := make(chan struct{}, 4), make(chan struct{})

	// It ignores its context, like a slow rule of the library.
	scan := func(context.Context, string) (bool, error) {
		calls.Add(1)
		started <- struct{}{}
		<-release

		return true, nil
	}

	one := OneAtATime(scan)
	first := make(chan bool, 1)

	go func() {
		found, _ := one(context.Background(), "a")
		first <- found
	}()

	<-started

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	if _, err := one(ctx, "b"); !errors.Is(err, context.DeadlineExceeded) || calls.Load() != 1 {
		t.Errorf("a second call: %v, %d calls of the scan; want the error of its context and 1", err, calls.Load())
	}

	// A call that does not go through the wrapper is not held.
	go func() { _, _ = scan(context.Background(), "c") }()

	<-started
	close(release)

	if !<-first {
		t.Error("the first call lost its result")
	}

	wantFound(t, one, "d", true)

	if OneAtATime(nil) != nil {
		t.Error("nil does not stay nil")
	}
}

func TestOneAtATimeDoesNotStartForAnEndedContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	one := OneAtATime(func(context.Context, string) (bool, error) {
		t.Error("the scan started")

		return false, nil
	})

	if _, err := one(ctx, "a"); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want the error of the context", err)
	}
}
