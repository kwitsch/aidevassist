package egress

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// secretMarker is what the gitleaks stand-in treats as a leak.
const secretMarker = "AKIA_FAKE_SECRET"

// shQuote single-quotes s for a POSIX shell script.
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// fakeGitleaks writes a gitleaks stand-in into its own directory: it records its working directory,
// its arguments, GITLEAKS_CONFIG, whether its stdin is a regular file and the names in its working
// directory (file log) and its stdin (file stdin), exits 3 when a stdin line without the inline
// marker gitleaks:allow holds secretMarker (like gitleaks, it honors the marker) and otherwise runs
// body.
func fakeGitleaks(t *testing.T, body string) (bin, dir string) {
	t.Helper()

	dir = t.TempDir()
	bin = filepath.Join(dir, "gitleaks")
	in := filepath.Join(dir, "stdin")
	script := "#!/bin/sh\n" +
		"if [ -f /dev/stdin ]; then kind=file; else kind=other; fi\n" +
		"{ echo \"cwd=$(pwd)\"; echo \"args=$*\"; echo \"config=${GITLEAKS_CONFIG-unset}\"; echo \"stdin=$kind\"; echo \"files=$(ls -A)\"; } > " + shQuote(filepath.Join(dir, "log")) + "\n" +
		"cat > " + shQuote(in) + "\n" +
		"grep -v 'gitleaks:allow' " + shQuote(in) + " | grep -q " + secretMarker + " && exit 3\n" +
		body + "\n"

	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	return bin, dir
}

// gitleaksLog returns the value of key=value in the stand-in's log.
func gitleaksLog(t *testing.T, dir, key string) string {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}

	for line := range strings.SplitSeq(string(raw), "\n") {
		if v, ok := strings.CutPrefix(line, key+"="); ok {
			return v
		}
	}

	t.Fatalf("log lacks %s:\n%s", key, raw)

	return ""
}

func TestGateScanSecretsRunsGitleaksOverStdinInAPrivateDirectory(t *testing.T) {
	t.Setenv("GITLEAKS_CONFIG", "/elsewhere/.gitleaks.toml")

	bin, dir := fakeGitleaks(t, "exit 0")
	g := &Gate{Gitleaks: bin}
	files := []File{{Path: "a.go", Data: []byte("package a")}, {Path: "b.txt", Data: []byte("hello")}}

	if b := g.scanSecrets(context.Background(), "summarize", files); b != nil {
		t.Fatalf("clean payload blocked: %+v", b)
	}

	stdin, err := os.ReadFile(filepath.Join(dir, "stdin"))
	if err != nil || string(stdin) != gitleaksPrefix+"summarize\npackage a\nhello\n" {
		t.Errorf("stdin = %q (%v)", stdin, err)
	}

	if args := gitleaksLog(t, dir, "args"); args != "stdin --no-banner --log-level error --redact --exit-code 3" {
		t.Errorf("args = %q", args)
	}

	if v := gitleaksLog(t, dir, "config"); v != "unset" {
		t.Errorf("GITLEAKS_CONFIG = %q, want it not inherited", v)
	}

	cwd := gitleaksLog(t, dir, "cwd")
	if !strings.HasPrefix(filepath.Base(cwd), "aidevassist-egress-") {
		t.Errorf("cwd = %s, want a fresh aidevassist-egress- directory", cwd)
	}

	if _, err := os.Stat(cwd); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("working directory %s left behind (%v)", cwd, err)
	}
}

// gitleaks ends a chunk at the first blank line after one read of its stdin, and a pipe returns a
// read of at most its buffer (64 KiB on most kernels): a private key with a blank line behind that
// offset would lie across two chunks and pass. One read of a regular file returns the whole window.
func TestGateScanSecretsGivesGitleaksARegularFileAsStdin(t *testing.T) {
	bin, dir := fakeGitleaks(t, "exit 0")

	if b := (&Gate{Gitleaks: bin}).scanSecrets(context.Background(), "summarize", nil); b != nil {
		t.Fatalf("clean payload blocked: %+v", b)
	}

	if kind := gitleaksLog(t, dir, "stdin"); kind != "file" {
		t.Errorf("stdin of gitleaks is %q, want a regular file", kind)
	}

	// The file holds the payload: it has no name while gitleaks reads it.
	if files := gitleaksLog(t, dir, "files"); files != "" {
		t.Errorf("the working directory of gitleaks holds %q, want it empty", files)
	}
}

func TestGateScanSecretsBlocksALeak(t *testing.T) {
	bin, _ := fakeGitleaks(t, "exit 0")
	g := &Gate{Gitleaks: bin}
	ctx := context.Background()

	wantBlocked(t, g.scanSecrets(ctx, "key "+secretMarker, nil), "secrets", "gitleaks found a secret in the payload")
	wantBlocked(t, g.scanSecrets(ctx, "clean", []File{{Path: "k.txt", Data: []byte(secretMarker)}}), "secrets", "gitleaks found a secret in the payload")
}

func TestGateScanSecretsFailsClosed(t *testing.T) {
	for name, body := range map[string]string{"fatal": "exit 1", "other": "exit 2"} {
		t.Run(name, func(t *testing.T) {
			bin, _ := fakeGitleaks(t, body)
			wantBlocked(t, (&Gate{Gitleaks: bin}).scanSecrets(context.Background(), "clean", nil), "secrets", "gitleaks failed")
		})
	}

	t.Run("missing binary", func(t *testing.T) {
		wantBlocked(t, (&Gate{Gitleaks: "/nonexistent/gitleaks"}).scanSecrets(context.Background(), "clean", nil), "secrets", "gitleaks failed")
	})
}

func TestGateScanSecretsStopsWithTheContext(t *testing.T) {
	if gitleaksTimeout != 30*time.Second {
		t.Errorf("gitleaksTimeout = %v", gitleaksTimeout)
	}

	bin, _ := fakeGitleaks(t, "exec sleep 30")

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	start := time.Now()

	wantBlocked(t, (&Gate{Gitleaks: bin}).scanSecrets(ctx, "clean", nil), "secrets", "gitleaks failed")

	if time.Since(start) > 5*time.Second {
		t.Errorf("scan took %v after the deadline", time.Since(start))
	}
}

// No file signature may sit at its expected offset, or gitleaks skips the input as a binary file.
// The farthest one is that of tar, at offset 257.
func TestGitleaksInputStartsWithNewlines(t *testing.T) {
	raw, err := io.ReadAll(gitleaksInput(gitleaksBody("MZ", nil)))
	if err != nil {
		t.Fatal(err)
	}

	if len(gitleaksPrefix) < 512 || string(raw) != strings.Repeat("\n", len(gitleaksPrefix))+"MZ\n" {
		t.Errorf("input = %q", raw)
	}
}

func TestGitleaksWindows(t *testing.T) {
	size := maxSharedBytes - len(gitleaksPrefix)

	for _, n := range []int{0, 1, size, size + 1, 2 * size, 1<<20 + 1} {
		body := make([]byte, n)
		for i := range body {
			body[i] = byte(i % 251)
		}

		windows := gitleaksWindows(body)
		joined := slices.Clone(windows[0])

		for i, w := range windows {
			if len(w) > size {
				t.Errorf("n=%d: window %d holds %d bytes, at most %d", n, i, len(w), size)
			}

			if i == 0 {
				continue
			}

			if !bytes.Equal(w[:windowOverlap], joined[len(joined)-windowOverlap:]) {
				t.Fatalf("n=%d: window %d does not overlap its predecessor", n, i)
			}

			joined = append(joined, w[windowOverlap:]...)
		}

		if !bytes.Equal(joined, body) {
			t.Errorf("n=%d: the windows do not cover the body", n)
		}

		if (n <= size) != (len(windows) == 1) || len(windows) > 14 {
			t.Errorf("n=%d: %d windows", n, len(windows))
		}
	}
}

func TestGateScanSecretsScansALargeInputInWindows(t *testing.T) {
	const n = 300_000

	cut := maxSharedBytes - len(gitleaksPrefix)
	clean := strings.Repeat("x", n)

	g, _, dir := countingGitleaks(t, "exit 0")
	if b := g.scanSecrets(context.Background(), clean, nil); b != nil {
		t.Fatalf("clean text: %+v", b)
	}

	runs := scanRuns(t, dir)
	if len(runs) != len(gitleaksWindows([]byte(clean+"\n"))) {
		t.Errorf("%d runs", len(runs))
	}

	for _, in := range runs {
		if len(in) > maxSharedBytes || !strings.HasPrefix(in, gitleaksPrefix) {
			t.Errorf("a run reads %d bytes", len(in))
		}
	}

	for name, at := range map[string]int{"across a window end": cut - 5, "at the end": n - len(secretMarker)} {
		t.Run(name, func(t *testing.T) {
			g, _, _ := countingGitleaks(t, "exit 0")
			text := clean[:at] + secretMarker + clean[at+len(secretMarker):]

			wantBlocked(t, g.scanSecrets(context.Background(), text, nil), "secrets", reasonSecret)
		})
	}

	t.Run("failing scanner", func(t *testing.T) {
		g, _, _ := countingGitleaks(t, "exit 1")
		wantBlocked(t, g.scanSecrets(context.Background(), clean, nil), "secrets", "gitleaks failed")
	})

	t.Run("expired context", func(t *testing.T) {
		g, _, _ := countingGitleaks(t, "exit 0")
		ctx, cancel := context.WithCancel(context.Background())

		cancel()
		wantBlocked(t, g.scanSecrets(ctx, clean, nil), "secrets", "gitleaks failed")
	})
}

// fakeKey is an armored private key block of n bytes without key material, on request with the blank
// line of a PGP block or an encrypted PEM block. Its ends are assembled at run time so that no
// scanner flags this source file.
func fakeKey(n int, blank bool) string {
	const line = "no key material, a filler line of the armored block for tests 0123\n"

	head, foot := "-----BEGIN PGP PRIVATE"+" KEY BLOCK-----\n", "-----END PGP PRIVATE"+" KEY BLOCK-----\n"
	if blank {
		head += "Version: none\n\n"
	}

	fill := n - len(head) - len(foot)

	return head + strings.Repeat(line, fill/len(line)+1)[:fill-1] + "\n" + foot
}

// gitleaks reports a private key only when its header and its footer lie in one input, and two
// windows share windowOverlap bytes only: a longer block across a window end must not pass.
func TestGateScanSecretsBlocksAKeyThatNoWindowHoldsWhole(t *testing.T) {
	const n = 200_000

	cut := maxSharedBytes - len(gitleaksPrefix)
	long, short := fakeKey(12_000, false), fakeKey(2_000, false)
	header, footer, _ := strings.Cut(short, "\n")
	footer = footer[strings.LastIndex(footer[:len(footer)-1], "\n")+1:]
	across := liveText(n, cut-9_000, long)

	cases := map[string]struct {
		text  string
		files []File
		block bool
	}{
		"a long block across a window end":      {text: across, block: true},
		"in lower case":                         {text: strings.ToLower(across), block: true},
		"in a file":                             {text: "summarize", files: []File{{Path: "k.txt", Data: []byte(across)}}, block: true},
		"the header and the footer far apart":   {text: liveText(n, 10_000, header) + liveText(n, 10_000, footer), block: true},
		"a long block inside one window":        {text: liveText(n, 20_000, long)},
		"a short block across a window end":     {text: liveText(n, cut-1_000, short)},
		"a header without a footer":             {text: liveText(n, cut-9_000, header)},
		"a footer in front of the header":       {text: liveText(n, 10_000, footer) + liveText(n, 10_000, header)},
		"a long block in a text of one window":  {text: liveText(50_000, 20_000, long)},
		"a block that ends with the one window": {text: liveText(cut-1, cut-1-len(long), long)},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			g, _, _ := countingGitleaks(t, "exit 0")

			b := g.scanSecrets(context.Background(), c.text, c.files)
			if !c.block {
				if b != nil {
					t.Fatalf("blocked: %+v, want the verdict of gitleaks", b)
				}

				return
			}

			wantBlocked(t, b, "secrets", reasonSecret)
		})
	}
}
