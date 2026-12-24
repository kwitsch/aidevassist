package egress

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/proc"
)

const (
	gitleaksTimeout = 30 * time.Second
	// gitleaksLeak is the exit code gitleaks is told to use for a finding (--exit-code 3), distinct
	// from its fatal exit 1.
	gitleaksLeak = 3
	// reasonSecret is the reason of a finding; every other secrets reason is a failure or the marker.
	reasonSecret = "gitleaks found a secret in the payload"
	// windowOverlap is what two windows of a large input share, so that a secret on the end of one,
	// a private key of several lines included, lies whole in the next. splitKey covers a longer key.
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
// windows, because gitleaks misses a secret that lies across the end of a chunk. A private key that
// no window holds whole is a finding without gitleaks (splitKey). It works in a private empty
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

	body := gitleaksBody(text, files)
	if splitKey(body) {
		return &Blocked{Check: "secrets", Reason: reasonSecret}
	}

	return g.scanWindows(ctx, dir, gitleaksWindows(body))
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

		wg.Go(func() {
			defer func() { <-slots }()

			// A run that the context stops returns an error too, so no window passes unscanned.
			if err := g.runGitleaks(ctx, dir, window); err != nil {
				once.Do(func() {
					blocked = g.gitleaksBlock(ctx, err)

					cancel()
				})
			}
		})
	}

	wg.Wait()

	return blocked
}

// runGitleaks scans one window behind gitleaksPrefix. gitleaks gets it as a regular file in dir on
// its stdin: it ends a chunk at the first blank line after one read, and a pipe returns a read of at
// most its buffer (64 KiB on most kernels), so that a private key with a blank line behind that
// offset would lie across two chunks. One read of a regular file returns the whole window.
func (g *Gate) runGitleaks(ctx context.Context, dir string, window []byte) error {
	in, err := gitleaksFile(dir, window)
	if err != nil {
		return err
	}
	defer in.Close()

	cmd := exec.CommandContext(ctx, g.Gitleaks, "stdin", "--no-banner", "--log-level", "error", "--redact", "--exit-code", "3")
	cmd.Dir = dir
	cmd.Env = proc.Env("LC_ALL=C")
	cmd.Stdin = in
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

// gitleaksInput is what gitleaks reads of one window: gitleaksPrefix, then the window.
func gitleaksInput(window []byte) io.Reader {
	return io.MultiReader(strings.NewReader(gitleaksPrefix), bytes.NewReader(window))
}

// gitleaksFile writes gitleaksInput of one window into a new file in dir and returns it open at its
// start. The file holds the payload, so it has no name any more when it is returned: nothing of it
// stays behind, whatever ends the scan.
func gitleaksFile(dir string, window []byte) (*os.File, error) {
	f, err := os.CreateTemp(dir, "window-")
	if err != nil {
		return nil, err
	}

	err = os.Remove(f.Name())
	if err == nil {
		_, err = io.Copy(f, gitleaksInput(window))
	}

	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}

	if err != nil {
		return nil, errors.Join(err, f.Close())
	}

	return f, nil
}

// windowSize is what one window holds: with gitleaksPrefix it fits into one chunk of gitleaks
// (maxSharedBytes).
var windowSize = maxSharedBytes - len(gitleaksPrefix)

// gitleaksWindows splits body into windows of at most windowSize.
func gitleaksWindows(body []byte) [][]byte {
	var out [][]byte

	for len(body) > windowSize {
		out = append(out, body[:windowSize])
		body = body[windowSize-windowOverlap:]
	}

	return append(out, body)
}

// keyHeader and keyFooter are the two ends of what the private key rule of gitleaks matches, in any
// case like the rule. The header stops in front of its closing dashes, so the footer is never the
// end of the header itself.
var (
	keyHeader = regexp.MustCompile(`(?i)-----BEGIN[ A-Z0-9_-]{0,100}PRIVATE KEY`)
	keyFooter = regexp.MustCompile(`(?i)KEY(?: BLOCK)?-----`)
)

// splitKey reports whether body holds a private key header and behind it a key footer that no window
// of gitleaksWindows holds together. gitleaks reports a private key only when both ends lie in one
// input, so a key block that is longer than windowOverlap and crosses a window end would pass. From
// the first header to the last footer covers every key of the body, whatever lies between: where
// one window holds all of it, gitleaks decides as it does for a small input.
func splitKey(body []byte) bool {
	if len(body) <= windowSize {
		return false
	}

	head := keyHeader.FindIndex(body)
	if head == nil {
		return false
	}

	feet := keyFooter.FindAllIndex(body[head[1]:], -1)
	if len(feet) == 0 {
		return false
	}

	// Windows start every windowSize-windowOverlap bytes; the last one that starts at or in front of
	// the header reaches farthest.
	step := windowSize - windowOverlap
	start := head[0] / step * step
	end := head[1] + feet[len(feet)-1][1]

	return end-start > windowSize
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
