package egress

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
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
// its arguments and GITLEAKS_CONFIG (file log) and its stdin (file stdin), exits 3 when a stdin
// line without the inline marker gitleaks:allow holds secretMarker (like gitleaks, it honors the
// marker) and otherwise runs body.
func fakeGitleaks(t *testing.T, body string) (bin, dir string) {
	t.Helper()

	dir = t.TempDir()
	bin = filepath.Join(dir, "gitleaks")
	in := filepath.Join(dir, "stdin")
	script := "#!/bin/sh\n" +
		"{ echo \"cwd=$(pwd)\"; echo \"args=$*\"; echo \"config=${GITLEAKS_CONFIG-unset}\"; } > " + shQuote(filepath.Join(dir, "log")) + "\n" +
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
	if err != nil || string(stdin) != "summarize\npackage a\nhello\n" {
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
