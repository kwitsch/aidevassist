package flow

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
)

const maxMergeEntries = 32

// The states of an entry and, besides pending, of a merge call.
const (
	statusMerged   = "merged"
	statusConflict = "conflict"
	statusFailed   = "failed"
	statusPending  = "pending"
)

// errForeign says that the open merge is not the one of this call.
var errForeign = errors.New("a merge that this call did not start is open, so it was left as it is")

// errMoved says that a merge was not taken back, because that would mix two commits.
var errMoved = errors.New("HEAD, the branch or an open cherry-pick or revert state has moved, so the tree was left as it is")

// MergeInput is the input of merge.
type MergeInput struct {
	Target  string       `json:"target"`
	Entries []MergeEntry `json:"entries"`
}

// MergeEntry is one approved task branch.
type MergeEntry struct {
	ID       *int   `json:"id"` // nil: missing
	Branch   string `json:"branch"`
	Worktree string `json:"worktree"` // empty: the worktree and the branch stay
}

// MergeResult is the output of merge. Results is never null.
type MergeResult struct {
	Status  string        `json:"status"` // merged, conflict, failed, blocked
	Root    string        `json:"root"`
	Head    string        `json:"head"` // after the call
	Results []MergedEntry `json:"results"`
	Detail  string        `json:"detail"`
}

// MergedEntry is the outcome of one entry.
type MergedEntry struct {
	ID      int      `json:"id"`
	Status  string   `json:"status"`            // merged, conflict, failed, pending
	Commit  string   `json:"commit,omitempty"`  // the merge commit; absent when the branch was merged before
	Paths   []string `json:"paths,omitempty"`   // conflict
	Cleanup *string  `json:"cleanup,omitempty"` // merged: what could not be cleaned up, else empty
}

// Check reports input a caller has to correct; nothing has run.
func (in MergeInput) Check() error {
	switch {
	case in.Target == "":
		return errors.New("target is required")
	case strings.HasPrefix(in.Target, "-"):
		return fmt.Errorf(`target must not start with "-", got %q`, in.Target)
	case len(in.Entries) < 1 || len(in.Entries) > maxMergeEntries:
		return fmt.Errorf("entries must hold 1 to %d entries, got %d", maxMergeEntries, len(in.Entries))
	}

	ids := map[int]bool{}

	for i, e := range in.Entries {
		switch {
		case e.ID == nil:
			return fmt.Errorf("entries[%d].id is required", i)
		case ids[*e.ID]:
			return fmt.Errorf("entries[%d].id must be unique, got %d again", i, *e.ID)
		case e.Branch == "":
			return fmt.Errorf("entries[%d].branch is required", i)
		case strings.HasPrefix(e.Branch, "-"):
			return fmt.Errorf(`entries[%d].branch must not start with "-", got %q`, i, e.Branch)
		case e.Worktree != "" && !filepath.IsAbs(e.Worktree):
			return fmt.Errorf("entries[%d].worktree must be an absolute path, got %q", i, e.Worktree)
		}

		ids[*e.ID] = true
	}

	return nil
}

// mergeRun is the state of one merge call.
type mergeRun struct {
	in       MergeInput
	lookup   projcfg.ExecGit
	tree     *tree
	result   *MergeResult
	headLost bool // the detail already says that HEAD could not be read
	switched bool // the checkout left the target branch during the call
}

// Merge merges the entries in order into the target branch, which the checkout that contains dir has
// checked out, and removes each merged worktree and its branch. It resolves nothing and stops at the
// first conflict or failure. An error means that there is no result: no checkout, no git, or ctx ended
// before every entry was merged; the message then names the tasks that are.
func Merge(ctx context.Context, dir string, in MergeInput) (*MergeResult, error) {
	root, err := toplevel(ctx, dir)
	if err != nil {
		return nil, err
	}

	r := newMergeRun(in)
	r.result.Root, r.tree.root = root, root

	if problem := r.prepare(ctx); problem != "" {
		if ctx.Err() != nil {
			return nil, errInterrupted
		}

		r.result.Status, r.result.Detail = statusBlocked, problem

		return r.result, nil
	}

	for i, e := range in.Entries {
		if ctx.Err() != nil {
			return nil, r.interrupted()
		}

		if err := r.entry(ctx, e, &r.result.Results[i]); err != nil {
			return nil, err
		}

		if r.result.Status != statusMerged {
			break
		}
	}

	r.readHead(context.WithoutCancel(ctx))

	return r.result, nil
}

// newMergeRun is a call that has merged nothing yet: every entry is pending.
func newMergeRun(in MergeInput) *mergeRun {
	r := &mergeRun{
		in: in, lookup: projcfg.ExecGit{Bin: "git"},
		tree:   &tree{restored: map[string]bool{}, stray: map[string]bool{}},
		result: &MergeResult{Status: statusMerged, Results: []MergedEntry{}},
	}

	for _, e := range in.Entries {
		r.result.Results = append(r.result.Results, MergedEntry{ID: *e.ID, Status: statusPending})
	}

	return r
}

// prepare checks everything before the first merge. The first problem blocks the call.
func (r *mergeRun) prepare(ctx context.Context) (problem string) {
	problem, err := r.tree.start(ctx, r.lookup, r.in.Target)
	r.result.Head = r.tree.head

	switch {
	case err != nil:
		return gitMessage(err)
	case problem != "":
		return problem
	}

	// An open merge can have an empty status; taking a failed merge back would destroy it.
	if err := r.tree.remember(ctx); err != nil {
		return gitMessage(err)
	}

	if *r.tree.open != [3]string{} {
		return "a merge, cherry-pick or revert is open in the checkout"
	}

	if problem := r.checkEntries(ctx); problem != "" {
		return problem
	}

	common, err := r.lookup.CommonDir(ctx, r.tree.root)
	if err != nil {
		return gitMessage(err)
	}

	r.tree.strayDir = filepath.Join(outDir(common), "merge-stray-"+outName(r.in.Target))

	return ""
}

// checkEntries compares the entries with what git lists; no name of the input is passed to git.
func (r *mergeRun) checkEntries(ctx context.Context) (problem string) {
	branches, err := localBranches(ctx, r.tree.root)
	if err != nil {
		return gitMessage(err)
	}

	trees, err := worktrees(ctx, r.tree.root)
	if err != nil {
		return gitMessage(err)
	}

	seen := map[string]bool{}

	for _, e := range r.in.Entries {
		short, known := branches[e.Branch]

		switch {
		case e.Branch == r.in.Target:
			return fmt.Sprintf("the branch %q is the target", e.Branch)
		case seen[e.Branch]:
			return fmt.Sprintf("the branch %q is named twice", e.Branch)
		case !known:
			return fmt.Sprintf("the branch %q does not exist here", e.Branch)
		case short != e.Branch || commitPattern.MatchString(e.Branch): // git would merge the tag or commit
			return fmt.Sprintf("the name of the branch %q is ambiguous", e.Branch)
		}

		seen[e.Branch] = true

		if e.Worktree == "" {
			continue
		}

		path := resolvePath(e.Worktree)
		branch, listed := trees[path]

		switch {
		case !listed:
			return fmt.Sprintf("git lists no worktree %q", e.Worktree)
		case branch != e.Branch:
			return fmt.Sprintf("the worktree %q has the branch %q checked out, not %q", e.Worktree, branch, e.Branch)
		case inside(path, resolvePath(r.tree.root)): // the cleanup would delete the checkout
			return fmt.Sprintf("the checkout lies inside the worktree %q", e.Worktree)
		}
	}

	return ""
}

// entry merges one branch and cleans up after it. Only the merge itself ends with ctx, so that an
// interruption never looks like a failure. The error is an interruption.
func (r *mergeRun) entry(ctx context.Context, e MergeEntry, res *MergedEntry) error {
	work := context.WithoutCancel(ctx)

	if err := r.onTarget(work); err != nil {
		r.fail(res, err)

		return nil
	}

	var tip string

	before, err := r.contains(work, e.Branch)
	if err == nil && !before {
		tip, err = r.ready(work, e.Branch)
	}

	if err != nil {
		r.fail(res, err)

		return nil
	}

	if !before {
		// The options override a configuration that would commit nothing or stage a recorded resolution.
		// Those of the target branch are cleared: they can resolve a conflict or drop the task's change.
		_, err := gitWithout(ctx, r.tree.root, "", "branch."+r.in.Target+".mergeOptions", "merge", "--no-ff", "--no-edit", "--commit", "--no-squash", "--no-rerere-autoupdate", "--", e.Branch)
		if err != nil {
			if merged, stop := r.takeBack(ctx, e, res, err, tip); !merged {
				return stop
			}
		}

		if !r.readCommit(work, e, res) {
			return nil
		}
	}

	if err := r.onTarget(work); err != nil {
		r.leftTarget(work, e, res, err)

		return nil
	}

	left := r.cleanup(work, e)
	res.Status, res.Cleanup = statusMerged, &left

	return nil
}

// contains reports whether the branch is merged into HEAD.
func (r *mergeRun) contains(ctx context.Context, branch string) (bool, error) {
	return gitSays(ctx, r.tree.root, "merge-base", "--is-ancestor", "refs/heads/"+branch, "HEAD")
}

// takeBack brings the checkout back after a merge that ended with an error and records why it did.
// merged means that the merge commit exists and only something after it failed, such as a post-merge
// hook. The error is an interruption.
func (r *mergeRun) takeBack(ctx context.Context, e MergeEntry, res *MergedEntry, mergeErr error, tip string) (merged bool, err error) {
	work := context.WithoutCancel(ctx)

	// The exit code of git is the same for a conflict and for a hook that refuses.
	out, pathsErr := git(work, r.tree.root, "", "diff", "--name-only", "-z", "--diff-filter=U")
	paths := slices.Compact(splitNul(out))
	undoErr := r.undo(work, tip)

	if errors.Is(undoErr, errForeign) {
		paths = nil // they are those of the other merge
	}

	merged, containsErr := r.contains(work, e.Branch)
	if merged {
		if undoErr != nil && !errors.Is(undoErr, errMoved) {
			r.note("after the merge of task %d: %v", res.ID, undoErr)
		}

		return true, nil
	}

	if ctx.Err() != nil {
		return false, r.interrupted(undoErr, containsErr)
	}

	if len(paths) > 0 {
		res.Status, res.Paths, r.result.Status = statusConflict, paths, statusConflict
	} else {
		r.fail(res, mergeErr)
	}

	if pathsErr != nil {
		r.note("the conflicting paths could not be read: %s", gitMessage(pathsErr))
	}

	for _, err := range []error{undoErr, containsErr} {
		if err != nil {
			r.note("%s", notTakenBack(err))
		}
	}

	return false, nil
}

func notTakenBack(err error) string {
	return "the checkout may not be as before the merge: " + err.Error()
}

// undo takes an unfinished merge of the commit tip back. git writes MERGE_HEAD only after the
// pre-merge-commit hook; a merge that was cut off before cannot be aborted by git.
func (r *mergeRun) undo(ctx context.Context, tip string) error {
	open, err := r.tree.openOperations(ctx)
	if err != nil {
		return r.withLeft(ctx, err)
	}

	switch head := strings.TrimSpace(open[0]); head {
	case "":
	case tip:
		return r.withLeft(ctx, r.abort(ctx))
	default:
		return r.withLeft(ctx, errForeign)
	}

	_, moved, err := r.tree.clean(ctx)

	switch {
	case err != nil:
		return r.withLeft(ctx, err)
	case moved:
		return r.withLeft(ctx, errMoved)
	default:
		return nil
	}
}

// withLeft adds to err what still differs from HEAD. It returns nil when err is nil and nothing does.
func (r *mergeRun) withLeft(ctx context.Context, err error) error {
	changes, statusErr := status(ctx, r.tree.root)

	var left error

	switch {
	case statusErr != nil:
		left = statusErr
	case len(changes) > 0:
		left = fmt.Errorf("%d entries are left, the first is %q", len(changes), changes[0].path)
	default:
		return err
	}

	if err == nil {
		return left
	}

	return fmt.Errorf("%w; %w", err, left)
}

// readCommit records the merge commit. It reports false when HEAD cannot be read; the call then stops,
// because nothing is known about the checkout any more.
func (r *mergeRun) readCommit(ctx context.Context, e MergeEntry, res *MergedEntry) bool {
	res.Status = statusMerged

	head, err := r.headCommit(ctx, "HEAD")
	if err == nil && head != "" {
		res.Commit, r.tree.head = head, head

		return true
	}

	r.result.Status, r.headLost = statusFailed, true
	r.note("HEAD could not be read after the merge of task %d%s", res.ID, reason(err))

	left := ""
	if e.Worktree != "" {
		left = "the worktree and the branch stay: HEAD could not be read"
	}

	res.Cleanup = &left

	return false
}

// readHead sets the head of the result after the last entry.
func (r *mergeRun) readHead(ctx context.Context) {
	head, err := r.targetHead(ctx)
	if err == nil && head != "" {
		r.result.Head = head

		return
	}

	r.result.Head, r.result.Status = "", statusFailed

	if !r.headLost {
		r.note("HEAD could not be read after the merges%s", reason(err))
	}
}

func reason(err error) string {
	if err == nil {
		return ""
	}

	return ": " + gitMessage(err)
}

// headCommit is the commit of rev. Unlike lookup.Head, a Ctrl-C does not reach this git, it has more
// time, and a git that was ended is an error.
func (r *mergeRun) headCommit(ctx context.Context, rev string) (string, error) {
	out, err := git(ctx, r.tree.root, "", "rev-parse", "--verify", rev)

	return strings.TrimSpace(out), err
}

// targetHead is HEAD, or the tip of the target branch once the checkout has left it.
func (r *mergeRun) targetHead(ctx context.Context) (string, error) {
	if !r.switched {
		return r.headCommit(ctx, "HEAD")
	}

	return r.headCommit(ctx, "refs/heads/"+r.in.Target)
}

// cleanup removes the worktree and the branch of a merged entry and returns why something stays.
// Nothing is forced.
func (r *mergeRun) cleanup(ctx context.Context, e MergeEntry) string {
	if e.Worktree == "" {
		return ""
	}

	path := resolvePath(e.Worktree)

	trees, err := worktrees(ctx, r.tree.root)
	if err != nil {
		return "the worktree stays: " + gitMessage(err)
	}

	if branch, listed := trees[path]; !listed || branch != e.Branch {
		return "the worktree stays: git does not list it for the branch any more"
	}

	// git removes a nested worktree in an ignored directory with everything in it.
	for other := range trees {
		if other != path && inside(path, other) {
			return "the worktree stays: another worktree lies inside it"
		}
	}

	// git refuses a dirty worktree itself, but not untracked files that status.showUntrackedFiles hides.
	changes, err := status(ctx, path)

	switch {
	case err != nil:
		return "the worktree stays: " + gitMessage(err)
	case len(changes) > 0:
		return fmt.Sprintf("the worktree stays: %d uncommitted entries, the first is %q", len(changes), changes[0].path)
	}

	if _, err := git(ctx, r.tree.root, "", "worktree", "remove", "--", path); err != nil {
		return "the worktree stays: " + gitMessage(err)
	}

	delete(trees, path)

	return r.deleteBranch(ctx, e.Branch, trees)
}

// deleteBranch deletes a merged branch and returns why it stays. git branch -d is of no use here: it
// compares a branch that has an upstream with the upstream, not with the target, and so keeps every
// task branch that was created from a remote branch. The checks of git are made here instead: no
// worktree of others has the branch checked out, its tip is in the target, and it is deleted only
// while it still has that tip.
func (r *mergeRun) deleteBranch(ctx context.Context, branch string, others map[string]string) string {
	for _, path := range slices.Sorted(maps.Keys(others)) {
		if others[path] == branch {
			return fmt.Sprintf("the branch stays: the worktree %q has it checked out", path)
		}
	}

	ref := "refs/heads/" + branch

	tip, err := r.headCommit(ctx, ref)
	if err != nil {
		return "the branch stays: " + gitMessage(err)
	}

	merged, err := gitSays(ctx, r.tree.root, "merge-base", "--is-ancestor", tip, "refs/heads/"+r.tree.branch)

	switch {
	case err != nil:
		return "the branch stays: " + gitMessage(err)
	case !merged:
		return "the branch stays: it has commits that the target does not contain"
	}

	if _, err := git(ctx, r.tree.root, "", "update-ref", "--no-deref", "-d", ref, tip); err != nil {
		return "the branch stays: " + gitMessage(err)
	}

	return r.forget(ctx, branch)
}

// forget removes the configuration of a deleted branch, its upstream for one, as git branch -d does.
// It returns what stays.
func (r *mergeRun) forget(ctx context.Context, branch string) string {
	section := "branch." + branch + "."

	out, err := git(ctx, r.tree.root, "", "config", "--local", "--name-only", "--list", "-z")

	// The name of a variable holds no dot: "branch.a.b.remote" belongs to the branch "a.b", not to "a".
	if err == nil && slices.ContainsFunc(splitNul(out), func(key string) bool {
		variable, ok := strings.CutPrefix(key, section)

		return ok && !strings.Contains(variable, ".")
	}) {
		_, err = git(ctx, r.tree.root, "", "config", "--local", "--remove-section", strings.TrimSuffix(section, "."))
	}

	if err != nil {
		return "the configuration of the deleted branch stays: " + gitMessage(err)
	}

	return ""
}

// interrupted is the error of a call that was ended. It names the merged tasks, the problems of
// taking the last merge back, and where the new files of that merge are now.
func (r *mergeRun) interrupted(problems ...error) error {
	var ids, notes []string

	for _, res := range r.result.Results {
		if res.Status == statusMerged {
			ids = append(ids, strconv.Itoa(res.ID))
		}
	}

	if len(ids) > 0 {
		notes = append(notes, "already merged: task "+strings.Join(ids, ", "))
	}

	for _, err := range problems {
		if err != nil {
			notes = append(notes, notTakenBack(err))
		}
	}

	if len(r.tree.stray) > 0 {
		notes = append(notes, "new files were moved to "+r.tree.strayDir)
	}

	if len(notes) == 0 {
		return errInterrupted
	}

	return fmt.Errorf("%w; %s", errInterrupted, strings.Join(notes, "; "))
}

// fail ends the call with a failed entry.
func (r *mergeRun) fail(res *MergedEntry, err error) {
	res.Status, r.result.Status = statusFailed, statusFailed
	r.note("%s", oneLine(fmt.Sprintf("task %d: %s", res.ID, gitMessage(err)), maxMessage))
}

// note adds to the detail.
func (r *mergeRun) note(format string, args ...any) {
	if r.result.Detail != "" {
		r.result.Detail += "; "
	}

	r.result.Detail += fmt.Sprintf(format, args...)
}

// gitMessage is the message of a failed git call on one line.
func gitMessage(err error) string {
	return strings.TrimSuffix(oneLine(err.Error(), maxMessage), ":")
}
