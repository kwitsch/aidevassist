package egress

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"os"
	"os/exec"
	"strings"
	"time"
)

const (
	gitleaksTimeout = 30 * time.Second
	// gitleaksLeak is the exit code gitleaks is told to use for a finding (--exit-code 3), distinct
	// from its fatal exit 1.
	gitleaksLeak = 3
)

// allowMarker is gitleaks' inline comment that suppresses a finding on its line. It is honored only
// where the repository controls it (tracked files with egress.tracked_only on); checkMarker blocks
// it everywhere else.
const allowMarker = "gitleaks:allow"

// scanSecrets runs gitleaks over the text and every file on stdin. It works in a private empty
// temporary directory with a fixed environment, so neither a repository's .gitleaks.toml or
// .gitleaksignore nor an inherited GITLEAKS_CONFIG can weaken the scan. Its output is discarded.
// Exit 0 passes, exit 3 is a secret, anything else (a start error, the timeout) fails closed.
func (g *Gate) scanSecrets(ctx context.Context, text string, files []File) *Blocked {
	failed := &Blocked{Check: "secrets", Reason: "gitleaks failed"}

	dir, err := os.MkdirTemp("", "aidevassist-egress-")
	if err != nil {
		log.Printf("egress: gitleaks working directory: %v", err)

		return failed
	}

	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			log.Printf("egress: removing %s: %v", dir, err)
		}
	}()

	ctx, cancel := context.WithTimeout(ctx, gitleaksTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, g.Gitleaks, "stdin", "--no-banner", "--log-level", "error", "--redact", "--exit-code", "3")
	cmd.Dir = dir
	cmd.Env = []string{"LC_ALL=C", "PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	cmd.Stdin = gitleaksInput(text, files)
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	// A child that keeps the output pipes open must not hold the call past the kill.
	cmd.WaitDelay = time.Second

	err = cmd.Run()

	var exit *exec.ExitError

	switch {
	case err == nil:
		return nil
	case ctx.Err() == nil && errors.As(err, &exit) && exit.ExitCode() == gitleaksLeak:
		return &Blocked{Check: "secrets", Reason: "gitleaks found a secret in the payload"}
	default:
		log.Printf("egress: gitleaks %s: %v", g.Gitleaks, err)

		return failed
	}
}

// gitleaksInput is the text, then each file's content, each followed by a newline.
func gitleaksInput(text string, files []File) io.Reader {
	var buf bytes.Buffer

	buf.WriteString(text)
	buf.WriteByte('\n')

	for _, f := range files {
		buf.Write(f.Data)
		buf.WriteByte('\n')
	}

	return &buf
}

// checkMarker blocks the inline allow marker where the caller controls it: in the text always, and
// in any file while egress.tracked_only is off. With tracked_only on, every file is a tracked path
// and the marker keeps its effect in gitleaks. Reasons name the file path, never content.
func (g *Gate) checkMarker(text string, files []File) *Blocked {
	if strings.Contains(text, allowMarker) {
		return &Blocked{Check: "secrets", Reason: "the text contains the gitleaks:allow marker"}
	}

	if g.TrackedOnly {
		return nil
	}

	for _, f := range files {
		if bytes.Contains(f.Data, []byte(allowMarker)) {
			return &Blocked{Check: "secrets", Reason: "file " + f.Path + " contains the gitleaks:allow marker and egress.tracked_only is off"}
		}
	}

	return nil
}
