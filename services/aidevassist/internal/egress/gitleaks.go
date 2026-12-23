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
	"sync"
	"time"
)

const (
	gitleaksTimeout = 30 * time.Second
	// gitleaksLeak is the exit code gitleaks is told to use for a finding (--exit-code 3), distinct
	// from its fatal exit 1.
	gitleaksLeak = 3
	// reasonSecret is the reason of a finding; every other secrets reason is a failure or the marker.
	reasonSecret = "gitleaks found a secret in the payload"
	// windowOverlap is what two windows of a large input share, so that a secret on the end of one,
	// a private key of several lines included, lies whole in the next.
	windowOverlap = 8_000
	// maxWindowScans bounds the gitleaks runs of one large input at a time.
	maxWindowScans = 4
)

// gitleaksPrefix goes in front of every input. gitleaks skips an input that it identifies as a
// binary file by a signature at a fixed offset, that of tar at 257 the farthest; the newlines move
// the caller's bytes away from every such offset.
var gitleaksPrefix = strings.Repeat("\n", 600)

// allowMarker is gitleaks' inline comment that suppresses a finding on its line. checkMarker blocks
// it in the text and in every file: the scanned bytes are the working-tree content, so even a
// tracked file may carry an uncommitted marker.
const allowMarker = "gitleaks:allow"

// scanSecrets runs gitleaks over the text and every file on stdin, a large input in overlapping
// windows, because gitleaks misses a secret that lies across the end of a chunk. It works in a private empty
// temporary directory with a fixed environment, so neither a repository's .gitleaks.toml or
// .gitleaksignore nor an inherited GITLEAKS_CONFIG can weaken the scan. Its output is discarded.
// Exit 0 passes, exit 3 is a secret, anything else (a start error, the timeout) fails closed. The
// timeout covers all windows.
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

	return g.scanWindows(ctx, dir, gitleaksWindows(gitleaksBody(text, files)))
}

// scanWindows scans every window in dir. The first finding or failure is the result and stops the
// other runs.
func (g *Gate) scanWindows(ctx context.Context, dir string, windows [][]byte) *Blocked {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		wg      sync.WaitGroup
		once    sync.Once
		blocked *Blocked
	)

	slots := make(chan struct{}, maxWindowScans)

	for _, window := range windows {
		slots <- struct{}{}

		wg.Add(1)

		go func() {
			defer wg.Done()
			defer func() { <-slots }()

			// A run that the context stops returns an error too, so no window passes unscanned.
			if err := g.runGitleaks(ctx, dir, window); err != nil {
				once.Do(func() {
					blocked = g.gitleaksBlock(ctx, err)

					cancel()
				})
			}
		}()
	}

	wg.Wait()

	return blocked
}

// runGitleaks scans one window behind gitleaksPrefix.
func (g *Gate) runGitleaks(ctx context.Context, dir string, window []byte) error {
	cmd := exec.CommandContext(ctx, g.Gitleaks, "stdin", "--no-banner", "--log-level", "error", "--redact", "--exit-code", "3")
	cmd.Dir = dir
	cmd.Env = []string{"LC_ALL=C", "PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	cmd.Stdin = io.MultiReader(strings.NewReader(gitleaksPrefix), bytes.NewReader(window))
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	// A child that keeps the output pipes open must not hold the call past the kill.
	cmd.WaitDelay = time.Second

	return cmd.Run()
}

// gitleaksBlock is the block of a failed run: a secret, or a failure that is logged.
func (g *Gate) gitleaksBlock(ctx context.Context, err error) *Blocked {
	var exit *exec.ExitError
	if ctx.Err() == nil && errors.As(err, &exit) && exit.ExitCode() == gitleaksLeak {
		return &Blocked{Check: "secrets", Reason: reasonSecret}
	}

	log.Printf("egress: gitleaks %s: %v", g.Gitleaks, err)

	return &Blocked{Check: "secrets", Reason: "gitleaks failed"}
}

// gitleaksBody is the text, then each file's content, each followed by a newline.
func gitleaksBody(text string, files []File) []byte {
	var buf bytes.Buffer

	buf.WriteString(text)
	buf.WriteByte('\n')

	for _, f := range files {
		buf.Write(f.Data)
		buf.WriteByte('\n')
	}

	return buf.Bytes()
}

// gitleaksInput is what gitleaks reads of an input that fits one window.
func gitleaksInput(text string, files []File) io.Reader {
	return io.MultiReader(strings.NewReader(gitleaksPrefix), bytes.NewReader(gitleaksBody(text, files)))
}

// gitleaksWindows splits body into windows that each fit, behind gitleaksPrefix, into one chunk of
// gitleaks (maxSharedBytes).
func gitleaksWindows(body []byte) [][]byte {
	size := maxSharedBytes - len(gitleaksPrefix)

	var out [][]byte

	for len(body) > size {
		out = append(out, body[:size])
		body = body[size-windowOverlap:]
	}

	return append(out, body)
}

// checkMarker blocks the inline allow marker in the text and in every file, tracked or not. Reasons
// name the file path, never content.
func (g *Gate) checkMarker(text string, files []File) *Blocked {
	if strings.Contains(text, allowMarker) {
		return &Blocked{Check: "secrets", Reason: "the text contains the gitleaks:allow marker"}
	}

	for _, f := range files {
		if bytes.Contains(f.Data, []byte(allowMarker)) {
			return &Blocked{Check: "secrets", Reason: "file " + f.Path + " contains the gitleaks:allow marker"}
		}
	}

	return nil
}
