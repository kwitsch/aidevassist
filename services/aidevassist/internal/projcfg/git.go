package projcfg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
)

const (
	gitTimeout = 5 * time.Second
	// trackedTimeout bounds git ls-files, which walks the index of a possibly large repository.
	trackedTimeout = 30 * time.Second
)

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

// Head returns the commit that HEAD of the working tree containing dir points to. It is empty in a
// repository without commits.
func (g ExecGit) Head(ctx context.Context, dir string) (string, error) {
	out, err := g.run(ctx, dir, "rev-parse", "--verify", "--quiet", "HEAD")

	if _, ok := errors.AsType[*exec.ExitError](err); ok {
		return "", nil
	}

	return out, err
}

// Tracked returns the names git tracks in dir (the index counts as tracked) among paths. Paths are
// literal pathspecs; a directory lists the files below it, never itself, so a caller that compares
// exact names never matches a directory or a glob. Without paths it runs no git and returns an
// empty set.
func (g ExecGit) Tracked(ctx context.Context, dir string, paths []string) (map[string]bool, error) {
	set := map[string]bool{}
	if len(paths) == 0 {
		return set, nil
	}

	args := append([]string{"--literal-pathspecs", "ls-files", "-z", "--cached", "--"}, paths...)

	out, err := g.runFor(ctx, trackedTimeout, dir, args...)
	if err != nil {
		return nil, err
	}

	for name := range strings.SplitSeq(out, "\x00") {
		if name != "" {
			set[name] = true
		}
	}

	return set, nil
}

// Worktree returns the names of all files below dir that git does not ignore, tracked or not,
// relative to it. A tracked file that was deleted is still listed.
func (g ExecGit) Worktree(ctx context.Context, dir string) ([]string, error) {
	return g.list(ctx, dir, "--cached", "--others", "--exclude-standard")
}

// Changes returns git status and the diff of tracked files against HEAD without the files that match
// an exclude pattern (data_classes) or lie below one. The status is complete: it holds paths only.
// Commands that a repository can configure for a diff do not run, and a submodule shows its commits
// only: the exclude patterns do not apply inside it.
func (g ExecGit) Changes(ctx context.Context, dir string, exclude []string) (status, diff string, err error) {
	if status, err = g.runFor(ctx, trackedTimeout, dir, "status", "--porcelain"); err != nil {
		return "", "", err
	}

	args := []string{"diff", "--no-ext-diff", "--no-textconv", "--no-color", "--submodule=short", "HEAD"}

	if len(exclude) > 0 {
		args = append(args, "--", ".")
		for _, pattern := range dataclass.Expand(exclude) {
			args = append(args, ":(exclude,glob)"+pattern, ":(exclude,glob)"+pattern+"/**")
		}
	}

	diff, err = g.runFor(ctx, trackedTimeout, dir, args...)

	return status, diff, err
}

// TreeState says whether the working tree of dir has no uncommitted and no untracked files, and which
// branch is checked out: empty on a detached HEAD. The flags override the configuration of the user
// and the repository, which can hide untracked files and submodules. It takes no lock, so git status
// does not rewrite the index.
func (g ExecGit) TreeState(ctx context.Context, dir string) (clean bool, branch string, err error) {
	status, err := g.runFor(ctx, trackedTimeout, dir, "--no-optional-locks", "status", "--porcelain", "--untracked-files=normal", "--ignore-submodules=none")
	if err != nil {
		return false, "", err
	}

	if branch, err = g.run(ctx, dir, "branch", "--show-current"); err != nil {
		return false, "", err
	}

	return status == "", branch, nil
}

// Files returns the names git tracks below dir, relative to it, in git's order.
func (g ExecGit) Files(ctx context.Context, dir string) ([]string, error) {
	return g.list(ctx, dir, "--cached")
}

func (g ExecGit) list(ctx context.Context, dir string, flags ...string) ([]string, error) {
	out, err := g.runFor(ctx, trackedTimeout, dir, append([]string{"ls-files", "-z"}, flags...)...)
	if err != nil {
		return nil, err
	}

	names := []string{}

	for name := range strings.SplitSeq(out, "\x00") {
		if name != "" {
			names = append(names, name)
		}
	}

	return names, nil
}

// Remotes returns the names of the remotes configured for the repository of dir.
func (g ExecGit) Remotes(ctx context.Context, dir string) ([]string, error) {
	out, err := g.run(ctx, dir, "remote")
	if err != nil {
		return nil, err
	}

	names := []string{}

	for name := range strings.SplitSeq(out, "\n") {
		if name = strings.TrimSpace(name); name != "" {
			names = append(names, name)
		}
	}

	return names, nil
}

// run executes git in dir with gitTimeout and returns its trimmed output.
func (g ExecGit) run(ctx context.Context, dir string, args ...string) (string, error) {
	return g.runFor(ctx, gitTimeout, dir, args...)
}

// runFor executes git in dir with the given timeout and returns its output without trailing newlines.
// Its error leaves out the arguments after "--": they are file names of a caller, and errors are logged.
func (g ExecGit) runFor(ctx context.Context, timeout time.Duration, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, g.Bin, append([]string{"-C", dir}, args...)...)
	cmd.Env = gitEnv()

	out, err := cmd.Output()
	if err != nil {
		if i := slices.Index(args, "--"); i >= 0 {
			args = args[:i]
		}

		return "", fmt.Errorf("run %s %s: %w", g.Bin, strings.Join(args, " "), err)
	}

	return strings.TrimRight(string(out), "\n"), nil
}

// gitEnv is a fixed environment: GIT_DIR and friends of a calling session must not redirect a lookup.
func gitEnv() []string {
	return []string{"LC_ALL=C", "PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
}

func (g ExecGit) revParse(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, g.Bin, append([]string{"-C", dir, "rev-parse"}, args...)...)
	cmd.Env = gitEnv()

	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	out, err := cmd.Output()
	if err != nil {
		if _, ok := errors.AsType[*exec.ExitError](err); ok {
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
