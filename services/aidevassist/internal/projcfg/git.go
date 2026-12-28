package projcfg

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/proc"
)

const (
	gitTimeout = 5 * time.Second
	// trackedTimeout bounds git ls-files, which walks the index of a possibly large repository.
	trackedTimeout = 30 * time.Second
)

// ErrNotRepo means the session's project directory is not inside a git repository.
var ErrNotRepo = errors.New("not a git repository")

// ExecGit asks the git binary about a repository.
type ExecGit struct {
	Bin string
}

// Toplevel returns the root of the working tree that contains dir.
func (g ExecGit) Toplevel(ctx context.Context, dir string) (string, error) {
	return g.revParsePath(ctx, dir, "--show-toplevel")
}

// CommonDir returns the repository's shared git directory, the same for all of its worktrees.
func (g ExecGit) CommonDir(ctx context.Context, dir string) (string, error) {
	return g.revParsePath(ctx, dir, "--path-format=absolute", "--git-common-dir")
}

// Repo returns what Toplevel and CommonDir return for dir, from one git call. git prints the two
// paths as two lines; any other number of lines is an error.
func (g ExecGit) Repo(ctx context.Context, dir string) (top, common string, err error) {
	out, err := g.revParse(ctx, dir, "--path-format=absolute", "--show-toplevel", "--git-common-dir")
	if err != nil {
		return "", "", err
	}

	lines := strings.Split(out, "\n")
	if len(lines) != 2 {
		return "", "", fmt.Errorf("run %s rev-parse: %d lines of output, want 2", g.Bin, len(lines))
	}

	if top, err = resolvePath(lines[0]); err != nil {
		return "", "", err
	}

	if common, err = resolvePath(lines[1]); err != nil {
		return "", "", err
	}

	return top, common, nil
}

// Head returns the commit that HEAD of the working tree containing dir points to. It is empty in a
// repository without commits: git says so with an exit status. A git that was stopped or killed is
// an error.
func (g ExecGit) Head(ctx context.Context, dir string) (string, error) {
	out, err := g.run(ctx, dir, "rev-parse", "--verify", "--quiet", "HEAD")

	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() > 0 {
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

	for _, name := range splitNUL(out) {
		set[name] = true
	}

	return set, nil
}

// Worktree returns the names of all files below dir that git does not ignore, tracked or not,
// relative to it. A tracked file that was deleted is still listed.
func (g ExecGit) Worktree(ctx context.Context, dir string) ([]string, error) {
	return g.list(ctx, dir, "--cached", "--others", "--exclude-standard")
}

// gitlink is the mode of a submodule in the index.
const gitlink = "160000"

// Listing returns the files below dir that git does not ignore, tracked or not, and the directories
// of submodules and nested repositories, all relative to dir. A symbolic link and a tracked file
// that was deleted are among the files, and an unmerged file is there once per stage. Only ctx
// limits the call.
func (g ExecGit) Listing(ctx context.Context, dir string) (files, repos []string, err error) {
	cmd := exec.CommandContext(ctx, g.Bin, "-C", dir, "-c", "core.fsmonitor=false", "ls-files", "-z", "--stage", "--cached", "--others", "--exclude-standard")
	// A listing starts nothing: no fetch of a missing object, no transport and no program of core.fsmonitor.
	cmd.Env = proc.Env("LC_ALL=C", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=")

	out, err := cmd.Output()
	if err != nil {
		return nil, nil, listingError(ctx, err)
	}

	for _, entry := range splitNUL(string(out)) {
		if mode, name, ok := stageEntry(entry); ok {
			if mode == gitlink {
				repos = append(repos, name)
			} else {
				files = append(files, name)
			}
		} else if name, ok := strings.CutSuffix(entry, "/"); ok {
			repos = append(repos, name)
		} else {
			files = append(files, entry)
		}
	}

	return files, repos, nil
}

// listingError is short, because a gap has little room: the cause and the first line of stderr, not the
// command line.
func listingError(ctx context.Context, err error) error {
	if stopped := ctx.Err(); stopped != nil {
		return fmt.Errorf("git ls-files: %w", stopped)
	}

	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		if line, _, _ := strings.Cut(strings.TrimSpace(string(exit.Stderr)), "\n"); line != "" {
			return fmt.Errorf("git ls-files: %w: %s", err, line)
		}
	}

	return fmt.Errorf("git ls-files: %w", err)
}

// stageEntry reads "<mode> <hash> <stage>\t<name>", the form of a tracked entry; ok is false for any
// other one, which is the name of something untracked.
func stageEntry(entry string) (mode, name string, ok bool) {
	info, name, ok := strings.Cut(entry, "\t")
	mode, rest, _ := strings.Cut(info, " ")
	hash, stage, _ := strings.Cut(rest, " ")

	ok = ok && len(mode) == 6 && strings.Trim(mode, "01234567") == "" &&
		(len(hash) == 40 || len(hash) == 64) && strings.Trim(hash, "0123456789abcdef") == "" &&
		len(stage) == 1 && strings.Trim(stage, "0123") == ""

	return mode, name, ok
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

	return splitNUL(out), nil
}

// splitNUL returns the names of a list that git wrote with -z, never nil.
func splitNUL(out string) []string {
	names := []string{}

	for name := range strings.SplitSeq(out, "\x00") {
		if name != "" {
			names = append(names, name)
		}
	}

	return names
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
// A git that the timeout or the caller's context stopped fails with the error of the context, not
// with the exit status of a killed process.
func (g ExecGit) runFor(ctx context.Context, timeout time.Duration, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, g.Bin, append([]string{"-C", dir}, args...)...)
	// A fixed environment: GIT_DIR and friends of a calling session must not redirect git.
	cmd.Env = proc.Env("LC_ALL=C")

	out, err := cmd.Output()
	if err != nil {
		if i := slices.Index(args, "--"); i >= 0 {
			args = args[:i]
		}

		if stopped := ctx.Err(); stopped != nil {
			err = stopped
		}

		return "", fmt.Errorf("run %s %s: %w", g.Bin, strings.Join(args, " "), err)
	}

	return strings.TrimRight(string(out), "\n"), nil
}

// revParse returns what git rev-parse prints for args. A git that exits with an error status means
// that dir is in no repository. A git that was stopped or killed (exit code -1) has not answered:
// that is an error of its own.
func (g ExecGit) revParse(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := g.run(ctx, dir, append([]string{"rev-parse"}, args...)...)
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() > 0 {
		return "", fmt.Errorf("%w: %s: %s", ErrNotRepo, dir, strings.TrimSpace(string(exit.Stderr)))
	}

	return out, err
}

// revParsePath is revParse for arguments that print one path, which it resolves.
func (g ExecGit) revParsePath(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := g.revParse(ctx, dir, args...)
	if err != nil {
		return "", err
	}

	return resolvePath(out)
}

// resolvePath resolves the symlinks of a path that git printed.
func resolvePath(path string) (string, error) {
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("resolve git path: %w", err)
	}

	return path, nil
}
