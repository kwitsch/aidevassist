package projcfg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const gitTimeout = 5 * time.Second

// ErrNotRepo means the session's project directory is not inside a git repository.
var ErrNotRepo = errors.New("not a git repository")

// Git resolves the repository of a project directory.
type Git interface {
	// Toplevel returns the root of the working tree that contains dir.
	Toplevel(ctx context.Context, dir string) (string, error)
	// CommonDir returns the repository's shared git directory, the same for all of its worktrees.
	CommonDir(ctx context.Context, dir string) (string, error)
}

// ExecGit implements Git with the git binary.
type ExecGit struct {
	Bin string
}

// Toplevel implements Git.
func (g ExecGit) Toplevel(ctx context.Context, dir string) (string, error) {
	return g.revParse(ctx, dir, "--show-toplevel")
}

// CommonDir implements Git.
func (g ExecGit) CommonDir(ctx context.Context, dir string) (string, error) {
	return g.revParse(ctx, dir, "--path-format=absolute", "--git-common-dir")
}

func (g ExecGit) revParse(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, g.Bin, append([]string{"-C", dir, "rev-parse"}, args...)...)
	// A fixed environment: GIT_DIR and friends of a calling session must not redirect the lookup.
	cmd.Env = []string{"LC_ALL=C", "PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}

	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return "", fmt.Errorf("%w: %s: %s", ErrNotRepo, dir, strings.TrimSpace(stderr.String()))
		}

		return "", fmt.Errorf("run %s: %w", g.Bin, err)
	}

	path, err := filepath.EvalSymlinks(strings.TrimRight(string(out), "\n"))
	if err != nil {
		return "", fmt.Errorf("resolve git path: %w", err)
	}

	return path, nil
}
