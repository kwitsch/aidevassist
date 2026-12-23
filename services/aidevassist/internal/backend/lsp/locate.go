package lsp

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/proc"
)

// maxLocateError bounds the part of the locate command's error output that goes into an error.
const maxLocateError = 300

// locate runs spec's command and returns the program it prints: the last line of its output, an
// absolute path. The command ends with ctx, together with the children it started.
func locate(ctx context.Context, spec Spec) (string, error) {
	cmd := exec.Command(spec.Bin, spec.Args...)
	cmd.Dir, cmd.Env = spec.Root, spec.environ()
	// A grandchild that keeps the pipes open must not hold Wait back after the command was killed.
	cmd.WaitDelay = time.Second

	var stdout, stderr bytes.Buffer

	cmd.Stdout, cmd.Stderr = &stdout, &stderr

	if err := proc.Start(cmd); err != nil {
		return "", fmt.Errorf("start %s: %w", spec.Bin, err)
	}

	var err error

	exited := make(chan struct{})

	go func() { err = cmd.Wait(); close(exited) }()

	select {
	case <-exited:
	case <-ctx.Done():
		proc.KillGroup(cmd, exited, spec.StopGrace)

		return "", fmt.Errorf("%s did not find the server: %w", spec.Bin, ctx.Err())
	}

	if err != nil {
		msg := strings.TrimSpace(stderr.String())

		return "", fmt.Errorf("%s did not find the server: %w: %s", spec.Bin, err, msg[:min(len(msg), maxLocateError)])
	}

	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")

	path := lines[len(lines)-1]
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%s printed no absolute path of the server", spec.Bin)
	}

	return path, nil
}
