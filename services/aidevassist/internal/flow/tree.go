package flow

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
)

const (
	gitTimeout = 2 * time.Minute
	// restoreTimeout is far longer, for calls that write or remove many files or run hooks: a slow smudge
	// filter, a large checkout or a hook that runs tests must not be cut off.
	restoreTimeout = 30 * time.Minute
	// gitStopDelay is what git has to remove its lock files after SIGTERM.
	gitStopDelay  = 10 * time.Second
	maxGitMessage = 300
	// maxCleanPasses ends the cleaning when a process outside the command's group goes on writing.
	maxCleanPasses = 10
)

// git runs one git command in root; args[0] is the subcommand. The error wraps the
// *exec.ExitError.
func git(ctx context.Context, root, stdin string, args ...string) (string, error) {
	return gitWithout(ctx, root, stdin, "", args...)
}

// gitWithout is git with the configuration key cleared, whatever a configuration file or the session
// sets it to. An empty key clears nothing. Unlike "-c", the environment takes a key that holds "=".
func gitWithout(ctx context.Context, root, stdin, key string, args ...string) (string, error) {
	timeout := gitTimeout

	switch args[0] {
	case "restore", "merge", "worktree":
		timeout = restoreTimeout
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	global := []string{"-C", root, "--no-optional-locks"}
	env := gitEnv()

	// Only a merge runs the hooks of the repository, as when an agent merges; taking it back does not.
	// The hooks read text in the locale of the session.
	if args[0] == "merge" && !slices.Contains(args, "--abort") {
		env = hookEnv()
	} else {
		global = append(global, "-c", "core.hooksPath=/dev/null")
	}

	// restore is the only subcommand that takes a list of paths. ls-files marks its one path as literal
	// itself, and check-ignore refuses the option.
	if args[0] == "restore" {
		global = append(global, "--literal-pathspecs")

		for _, arg := range args {
			// Line ends are converted by the attributes of the source, not by those in the worktree.
			if source, ok := strings.CutPrefix(arg, "--source="); ok {
				env = append(env, "GIT_ATTR_SOURCE="+source)
			}
		}
	}

	switch args[0] {
	case "ls-remote": // the only subcommand that logs in
		env = slices.Concat(env, loginEnv(), configEnv(), networkEnv())
	case "config", "remote": // they read the remote, which the session's configuration can rewrite
		env = append(env, configEnv()...)
	case "merge": // the only subcommand that commits
		env = slices.Concat(env, configEnv(), identityEnv())
	}

	if key != "" {
		env = clearConfig(env, key)
	}

	cmd := exec.CommandContext(ctx, "git", append(global, args...)...)
	cmd.Env = env
	cmd.Stdin = strings.NewReader(stdin)
	// SIGTERM, not SIGKILL, so that git removes .git/index.lock; the group includes its filters.
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}

		return err
	}
	cmd.WaitDelay = gitStopDelay
	// Ctrl-C in a terminal must not end a restore half way.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	var stdout, stderr bytes.Buffer

	cmd.Stdout, cmd.Stderr = &stdout, &stderr

	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())

		return "", fmt.Errorf("git %s: %w: %s", args[0], err, msg[:min(len(msg), maxGitMessage)])
	}

	return stdout.String(), nil
}

// clearConfig adds an empty value for key after the entries env already passes to git, so that it wins.
// git reads GIT_CONFIG_PARAMETERS, which "git -c" sets, after those of GIT_CONFIG_COUNT, so an env that
// holds it gets the empty value there too.
func clearConfig(env []string, key string) []string {
	count, parameters, set := 0, "", false

	for _, v := range env {
		if value, ok := strings.CutPrefix(v, "GIT_CONFIG_COUNT="); ok {
			count, _ = strconv.Atoi(value) // git reads an empty count as none
		}

		if value, ok := strings.CutPrefix(v, "GIT_CONFIG_PARAMETERS="); ok {
			parameters, set = value, true
		}
	}

	if set {
		// git's own quoting: a quote or "!" ends the quoted string and follows escaped.
		quoted := strings.NewReplacer("'", `'\''`, "!", `'\!'`).Replace(key)
		env = append(env, "GIT_CONFIG_PARAMETERS="+strings.TrimPrefix(parameters+" '"+quoted+"'=''", " "))
	}

	n := strconv.Itoa(count)

	return append(env, "GIT_CONFIG_KEY_"+n+"="+key, "GIT_CONFIG_VALUE_"+n+"=", "GIT_CONFIG_COUNT="+strconv.Itoa(count+1))
}

// gitEnv is hookEnv with untranslated messages.
func gitEnv() []string {
	return append(hookEnv(), "LC_ALL=C")
}

// hookEnv is the environment of the session without the variables that redirect git or change how it
// reads paths.
func hookEnv() []string {
	return slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, "GIT_") })
}

// loginEnv puts back how the session logs in to a remote. git itself does not prompt; ssh still can,
// and such a call ends at gitTimeout.
func loginEnv() []string {
	env := []string{"GIT_TERMINAL_PROMPT=0"}

	for _, name := range []string{"GIT_SSH", "GIT_SSH_COMMAND", "GIT_SSH_VARIANT", "GIT_ASKPASS"} {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}

	return env
}

// configEnv puts back where the session takes git configuration from, credential helpers and
// insteadOf included.
func configEnv() []string {
	return sessionEnv(func(name string) bool {
		switch name {
		case "GIT_CONFIG_GLOBAL", "GIT_CONFIG_SYSTEM", "GIT_CONFIG_NOSYSTEM", "GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS":
			return true
		}

		return strings.HasPrefix(name, "GIT_CONFIG_KEY_") || strings.HasPrefix(name, "GIT_CONFIG_VALUE_")
	})
}

// networkEnv puts back how the session reaches a remote.
func networkEnv() []string {
	return sessionEnv(func(name string) bool {
		return strings.HasPrefix(name, "GIT_SSL_") || strings.HasPrefix(name, "GIT_PROXY_")
	})
}

// identityEnv puts back who the session commits as.
func identityEnv() []string {
	return sessionEnv(func(name string) bool {
		return strings.HasPrefix(name, "GIT_AUTHOR_") || strings.HasPrefix(name, "GIT_COMMITTER_")
	})
}

// sessionEnv returns the variables of the session whose names keep accepts.
func sessionEnv(keep func(name string) bool) []string {
	return slices.DeleteFunc(os.Environ(), func(v string) bool {
		name, _, _ := strings.Cut(v, "=")

		return !keep(name)
	})
}

// exitCode returns the exit code err carries, or -1 when the program did not end by itself.
func exitCode(err error) int {
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return exit.ExitCode()
	}

	return -1
}

// gitSays runs a git command that answers with its exit code: 0 is yes, 1 is no. Any other answer
// is an error.
func gitSays(ctx context.Context, root string, args ...string) (bool, error) {
	_, err := git(ctx, root, "", args...)

	switch {
	case err == nil:
		return true, nil
	case exitCode(err) == 1:
		return false, nil
	default:
		return false, err
	}
}

func splitNul(out string) []string {
	return slices.DeleteFunc(strings.Split(out, "\x00"), func(s string) bool { return s == "" })
}

// change is one entry of git status.
type change struct {
	code string // two letters: index and worktree
	path string // relative to the root; an untracked repository ends in "/"
}

func (c change) untracked() bool { return c.code == "??" }

// inHead reports whether HEAD has the file of a tracked entry.
func (c change) inHead() bool {
	switch c.code {
	case "AA", "AU", "UU", "UD":
		return true
	case "UA", "DU", "DD":
		return false
	default:
		return !strings.Contains(c.code, "A")
	}
}

// rules reports whether git reads the file from the worktree to decide what it ignores or converts.
func (c change) rules() bool {
	base := c.path[strings.LastIndexByte(c.path, '/')+1:]

	return base == ".gitignore" || base == ".gitattributes"
}

// status lists what differs from HEAD, independently of the user's configuration.
func status(ctx context.Context, root string) ([]change, error) {
	out, err := git(ctx, root, "", "status", "--porcelain", "-z", "--untracked-files=all", "--no-renames", "--ignore-submodules=none")
	if err != nil {
		return nil, err
	}

	var changes []change

	for _, record := range splitNul(out) {
		if len(record) < 4 {
			return nil, fmt.Errorf("git status: unexpected entry %q", record)
		}

		changes = append(changes, change{code: record[:2], path: record[3:]})
	}

	return changes, nil
}

// currentBranch is empty for a detached HEAD.
func currentBranch(ctx context.Context, root string) (string, error) {
	out, err := git(ctx, root, "", "branch", "--show-current")

	return strings.TrimSuffix(out, "\n"), err
}

// localBranches maps the name of each local branch to the shortest name git resolves to it. The two
// differ when a tag or another ref has the same name.
func localBranches(ctx context.Context, root string) (map[string]string, error) {
	out, err := git(ctx, root, "", "for-each-ref", "--format=%(refname) %(refname:short)", "refs/heads")
	if err != nil {
		return nil, err
	}

	branches := map[string]string{}

	for line := range strings.SplitSeq(out, "\n") {
		if ref, short, ok := strings.Cut(line, " "); ok {
			branches[strings.TrimPrefix(ref, "refs/heads/")] = short
		}
	}

	return branches, nil
}

// worktrees maps the resolved path of each worktree to its checked-out branch, empty for a detached one.
func worktrees(ctx context.Context, root string) (map[string]string, error) {
	out, err := git(ctx, root, "", "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}

	var (
		trees = map[string]string{}
		path  string
	)

	for _, line := range splitNul(out) {
		if value, ok := strings.CutPrefix(line, "worktree "); ok {
			path = resolvePath(value)
			trees[path] = ""
		} else if value, ok := strings.CutPrefix(line, "branch refs/heads/"); ok {
			trees[path] = value
		}
	}

	return trees, nil
}

// resolvePath is path without symbolic links, or the cleaned path when it cannot be resolved.
func resolvePath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}

	return filepath.Clean(path)
}

// ignored reports whether git ignores the absolute path below root. A path that names a directory
// that does not exist yet ends in "/".
func ignored(ctx context.Context, root, path string) (bool, error) {
	return gitSays(ctx, root, "check-ignore", "-q", "--", path)
}

// toplevel is the root of the checkout that contains dir. A lookup that was cut off looks like a
// missing repository, so the end of ctx is reported in its place.
func toplevel(ctx context.Context, dir string) (string, error) {
	root, err := projcfg.ExecGit{Bin: "git"}.Toplevel(ctx, dir)
	if ctx.Err() != nil {
		return "", errInterrupted
	}

	return root, err
}

// tree brings the checkout back to its clean start after a command.
type tree struct {
	root     string
	head     string // commit at the start
	branch   string // branch at the start
	strayDir string
	keep     map[string]bool // paths git ignored before a command; a directory ends in "/"
	open     *[3]string      // contents of the stateFiles at the start
	restored map[string]bool // tracked files restored so far
	stray    map[string]bool // new files moved so far
}

// start records the commit and the branch of the checkout a run starts on: a clean one that has
// branch checked out. The problem says why the checkout is not that.
func (t *tree) start(ctx context.Context, lookup projcfg.ExecGit, branch string) (problem string, err error) {
	head, err := lookup.Head(ctx, t.root)

	switch {
	case ctx.Err() != nil: // a lookup that the end of ctx cut off is an interruption, whatever git said
		return "", errInterrupted
	case err != nil:
		return "", err
	case head == "":
		return "the repository has no commit", nil
	}

	t.head = head

	current, err := currentBranch(ctx, t.root)

	switch {
	case err != nil:
		return "", err
	case current != branch:
		return wrongBranch(current, branch), nil
	}

	t.branch = current

	changes, err := status(ctx, t.root)

	switch {
	case err != nil:
		return "", err
	case len(changes) > 0:
		return notClean(changes), nil
	}

	return "", nil
}

// clean restores the tracked files a command changed and moves the new files git does not ignore to
// the stray directory. It returns the files of HEAD it restored. When the command moved HEAD,
// switched the branch or left a merge, cherry-pick or revert open, it touches nothing: a restore would
// mix two commits.
func (t *tree) clean(ctx context.Context) (restored []string, moved bool, err error) {
	if moved, err = t.moved(ctx); err != nil || moved {
		return nil, moved, err
	}

	changes, err := t.changes(ctx)
	if err != nil || len(changes) == 0 {
		return nil, false, err
	}

	var (
		found   = map[string]bool{}
		tracked bool
	)

	for _, c := range changes {
		if c.untracked() {
			continue
		}

		tracked = true

		if c.inHead() {
			found[c.path] = true
		}
	}

	// Afterwards the index is that of HEAD: a file the command only added is untracked.
	// The whole index: git refuses a staged path below a file of HEAD, such as a.txt/x.
	if tracked {
		if err := t.restore(ctx, "--staged", []string{"."}); err != nil {
			return nil, false, err
		}
	}

	if err := t.cleanWorktree(ctx, found); err != nil {
		return nil, false, err
	}

	left, err := t.changes(ctx)
	if err != nil {
		return nil, false, err
	}

	if len(left) > 0 {
		return nil, false, fmt.Errorf("%d entries could not be restored, the first is %q", len(left), left[0].path)
	}

	maps.Copy(t.restored, found)

	return sortedKeys(found), false, nil
}

// cleanWorktree works in passes, because the rule files in the worktree decide which files git
// reports: a changed .gitignore can reveal ignored files or hide new ones. No other new file is moved
// before the rules are those of the start. The passes go on until nothing is left, so that a file a
// process outside the command's group writes meanwhile is moved too.
func (t *tree) cleanWorktree(ctx context.Context, found map[string]bool) error {
	for range maxCleanPasses {
		changes, err := t.changes(ctx)
		if err != nil || len(changes) == 0 {
			return err
		}

		var tracked, trackedRules, untracked, untrackedRules []string

		for _, c := range changes {
			switch {
			case c.untracked():
				untracked = append(untracked, c.path)

				if c.rules() {
					untrackedRules = append(untrackedRules, c.path)
				}
			default:
				found[c.path] = true
				tracked = append(tracked, c.path)

				if c.rules() {
					trackedRules = append(trackedRules, c.path)
				}
			}
		}

		switch {
		case len(trackedRules) > 0:
			err = t.restoreRules(ctx, trackedRules)
		case len(untrackedRules) > 0:
			err = t.moveAll(ctx, topmost(untrackedRules))
		default:
			// Moving comes first: a new file may stand where a tracked one belongs.
			if err = t.moveAll(ctx, untracked); err == nil {
				err = t.restore(ctx, "--worktree", tracked)
			}
		}

		if err != nil {
			return err
		}
	}

	return nil // the caller reads the status again and reports what is left
}

// restoreRules restores rule files. git removes what stands in the way of one, so that is moved first.
func (t *tree) restoreRules(ctx context.Context, rules []string) error {
	for _, rule := range rules {
		if path, ok := t.inTheWay(rule); ok && !t.kept(path) {
			if err := t.moveAll(ctx, []string{path}); err != nil {
				return err
			}
		}
	}

	return t.restore(ctx, "--worktree", rules)
}

// inTheWay returns what has to go before the file name can be written: a file or link in the place of
// one of its directories, or a directory in its own place.
func (t *tree) inTheWay(name string) (string, bool) {
	for i := 0; i <= len(name); i++ {
		if i < len(name) && name[i] != '/' {
			continue
		}

		info, err := os.Lstat(filepath.Join(t.root, name[:i]))
		if err != nil {
			return "", false // nothing there
		}

		if info.IsDir() == (i == len(name)) {
			return name[:i], true
		}
	}

	return "", false
}

// topmost leaves out the rule files below the directory of another one: that one may reveal or hide
// them.
func topmost(rules []string) []string {
	dir := func(path string) string { return path[:strings.LastIndexByte(path, '/')+1] }

	return slices.DeleteFunc(slices.Clone(rules), func(path string) bool {
		return slices.ContainsFunc(rules, func(other string) bool {
			return dir(other) != dir(path) && strings.HasPrefix(dir(path), dir(other))
		})
	})
}

// moved reports whether HEAD or the branch is another one than at the start, or a merge, cherry-pick
// or revert is open that was not open then.
func (t *tree) moved(ctx context.Context) (bool, error) {
	head, err := git(ctx, t.root, "", "rev-parse", "--verify", "--quiet", "HEAD")
	if err != nil && exitCode(err) != 1 {
		return false, err
	}

	branch, err := currentBranch(ctx, t.root)
	if err != nil {
		return false, err
	}

	if strings.TrimSpace(head) != t.head || branch != t.branch {
		return true, nil
	}

	open, err := t.openOperations(ctx)
	if err != nil {
		return false, err
	}

	for i, state := range open {
		if state != "" && (t.open == nil || state != t.open[i]) {
			return true, nil
		}
	}

	return false, nil
}

// restore restores paths from the start commit; where is --staged or --worktree.
func (t *tree) restore(ctx context.Context, where string, paths []string) error {
	if len(paths) == 0 {
		return nil
	}

	_, err := git(ctx, t.root, strings.Join(paths, "\x00"), "restore", where, "--source="+t.head, "--pathspec-from-file=-", "--pathspec-file-nul")

	return err
}

func (t *tree) moveAll(ctx context.Context, paths []string) error {
	for _, path := range paths {
		err := t.move(ctx, path)

		switch {
		case err == nil:
			t.stray[path] = true
		case vanished(filepath.Join(t.root, path)):
			// A process outside the command's group removed it; there is nothing to list.
		default:
			return fmt.Errorf("move the new file %q to %s: %w", path, t.strayDir, err)
		}
	}

	return nil
}

func vanished(path string) bool {
	_, err := os.Lstat(strings.TrimSuffix(path, "/"))

	return errors.Is(err, fs.ErrNotExist)
}

// move moves one untracked entry to the stray directory and replaces an earlier one of that name. It
// removes the directories of the checkout that the entry leaves empty.
func (t *tree) move(ctx context.Context, path string) error {
	name := strings.TrimSuffix(path, "/")
	from, to := filepath.Join(t.root, name), filepath.Join(t.strayDir, name)

	// An earlier stray of this name stays when the file is already gone.
	if _, err := os.Lstat(from); err != nil {
		return err
	}

	// An earlier stray file or link may stand where this one needs a directory.
	for i, r := range name {
		if r != '/' {
			continue
		}

		parent := filepath.Join(t.strayDir, name[:i])
		if info, err := os.Lstat(parent); err == nil && !info.IsDir() {
			if err := os.Remove(parent); err != nil {
				return err
			}
		}
	}

	if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
		return err
	}

	if err := os.RemoveAll(to); err != nil {
		return err
	}

	err := os.Rename(from, to)
	if errors.Is(err, syscall.EXDEV) {
		err = moveAcross(ctx, from, to)
	}

	if err != nil {
		return err
	}

	// git lists no directory: one that is empty now would be left, in the way of the next command.
	// The first one that holds something else ends the way up.
	dir := filepath.Dir(name)
	for dir != "." && os.Remove(filepath.Join(t.root, dir)) == nil {
		dir = filepath.Dir(dir)
	}

	return nil
}

// moveAcross moves a file, link or directory to another file system.
func moveAcross(ctx context.Context, from, to string) error {
	cmd := exec.CommandContext(ctx, "mv", "--", from, to)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // as in git: a SIGINT of the terminal must not end it

	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("mv: %w: %s", err, strings.TrimSpace(string(out[:min(len(out), maxGitMessage)])))
	}

	return nil
}

// sortedKeys never returns nil: an empty list is [] in the output.
func sortedKeys(set map[string]bool) []string {
	return append([]string{}, slices.Sorted(maps.Keys(set))...)
}

// changedFiles lists the files that differ between two commits, without the deleted ones.
func changedFiles(ctx context.Context, root, base, head string) ([]string, error) {
	out, err := git(ctx, root, "", "diff", "-z", "--name-only", "--diff-filter=d", "--no-ext-diff", "--ignore-submodules=all", "-M", base, head)
	if err != nil {
		return nil, err
	}

	files := splitNul(out)
	slices.Sort(files)

	return files, nil
}

// changedLines returns the numbers of the lines added or changed between two commits, per file.
func changedLines(ctx context.Context, root, base, head string) (map[string][]int, error) {
	out, err := git(ctx, root, "", "diff", "-U0", "--inter-hunk-context=0", "--no-ext-diff", "--no-textconv", "--no-color",
		"--ignore-submodules=all", "--diff-filter=d", "-M", "--src-prefix=a/", "--dst-prefix=b/", base, head)
	if err != nil {
		return nil, err
	}

	files, _, err := projcfg.ParseDiff(strings.NewReader(out))
	if err != nil {
		return nil, fmt.Errorf("git diff: %w", err)
	}

	lines := map[string][]int{}

	for _, f := range files {
		for _, r := range f.Lines {
			// A range of removed lines only is empty.
			for n := r.First; n <= r.Last; n++ {
				lines[f.Path] = append(lines[f.Path], n)
			}
		}
	}

	return lines, nil
}
