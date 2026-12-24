package lsp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/proc"
)

// maxLocateError bounds the part of the locate command's error output that goes into an error.
const maxLocateError = 300

// NeutralDir creates a temporary directory to run npx in, and returns a function that removes it.
// npx reads .npmrc and node_modules of the project around its working directory: run inside a
// repository, it would let that repository name the registry of the program that is started next.
// The empty package.json makes the directory a project of its own, so npx does not go on to look in
// the parent directories, where /tmp is open to other users.
func NeutralDir() (dir string, remove func(), err error) {
	dir, err = os.MkdirTemp("", "aidevassist-lsp-")
	if err != nil {
		return "", nil, err
	}

	remove = func() { _ = os.RemoveAll(dir) }

	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte("{}\n"), 0o600); err != nil {
		remove()

		return "", nil, err
	}

	return dir, remove, nil
}

// Output runs spec's Bin with Args in a neutral directory (see NeutralDir) and returns the last line
// it prints. The command ends with ctx, together with the children it started.
func Output(ctx context.Context, spec Spec) (string, error) {
	dir, remove, err := NeutralDir()
	if err != nil {
		return "", err
	}
	defer remove()

	cmd := proc.Command(ctx, spec.Bin, spec.Args...)
	cmd.Dir, cmd.Env = dir, proc.Env(spec.Env...)
	// A grandchild that keeps the pipes open must not hold Wait back after the command was killed.
	cmd.WaitDelay = time.Second

	var stdout, stderr bytes.Buffer

	cmd.Stdout, cmd.Stderr = &stdout, &stderr

	if err := proc.Start(cmd); err != nil {
		return "", fmt.Errorf("start %s: %w", spec.Bin, err)
	}

	grace := spec.StopGrace
	if grace == 0 {
		grace = defaultStopGrace
	}

	if err := proc.Wait(ctx, cmd, grace); err != nil {
		if cause := ctx.Err(); cause != nil && errors.Is(err, cause) {
			return "", fmt.Errorf("%s did not find the server: %w", spec.Bin, cause)
		}

		msg := strings.TrimSpace(stderr.String())

		return "", fmt.Errorf("%s did not find the server: %w: %s", spec.Bin, err, msg[:min(len(msg), maxLocateError)])
	}

	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")

	return lines[len(lines)-1], nil
}

// locate runs spec's command and returns the program it prints: an absolute path, see Output.
func locate(ctx context.Context, spec Spec) (string, error) {
	path, err := Output(ctx, spec)
	if err != nil {
		return "", err
	}

	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%s printed no absolute path of the server", spec.Bin)
	}

	return filepath.Clean(path), nil
}
