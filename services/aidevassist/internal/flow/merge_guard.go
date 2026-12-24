package flow

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// onTarget fails when the checkout has left the target branch.
func (r *mergeRun) onTarget(ctx context.Context) error {
	branch, err := currentBranch(ctx, r.tree.root)

	switch {
	case err != nil:
		return err
	case branch != r.tree.branch:
		r.switched = true

		return errors.New(wrongBranch(branch, r.tree.branch))
	}

	return nil
}

// leftTarget ends the call after a merge during which the checkout left the target branch. Nothing is
// removed.
func (r *mergeRun) leftTarget(ctx context.Context, e MergeEntry, res *MergedEntry, problem error) {
	res.Commit, res.Cleanup = "", nil

	// An answer that cannot be read counts as a no.
	merged, _ := gitSays(ctx, r.tree.root, "merge-base", "--is-ancestor", "refs/heads/"+e.Branch, "refs/heads/"+r.tree.branch)
	if !merged {
		r.fail(res, problem)

		return
	}

	left := ""
	if e.Worktree != "" {
		left = "the worktree and the branch stay: the checkout left the target branch"
	}

	res.Status, res.Cleanup, r.result.Status = statusMerged, &left, statusFailed
	r.note("after the merge of task %d: %s", res.ID, gitMessage(problem))
}

// ready checks right before a merge of branch and returns the commit that will be merged.
func (r *mergeRun) ready(ctx context.Context, branch string) (string, error) {
	if err := r.tree.remember(ctx); err != nil {
		return "", err
	}

	// remember records the open operations of the start only.
	open, err := r.tree.openOperations(ctx)

	switch {
	case err != nil:
		return "", err
	case open != [3]string{}:
		return "", errors.New("a merge, cherry-pick or revert is open in the checkout")
	}

	if err := r.checkIgnored(ctx, branch); err != nil {
		return "", err
	}

	return r.headCommit(ctx, "refs/heads/"+branch)
}

// checkIgnored fails when a file that the branch adds would replace an ignored one: git overwrites
// such a file without a word, and taking the merge back deletes it.
func (r *mergeRun) checkIgnored(ctx context.Context, branch string) error {
	added, err := r.addedBy(ctx, branch)
	if err != nil {
		return err
	}

	for _, name := range added {
		lost, err := r.untrackedAt(ctx, name)

		switch {
		case err != nil:
			return err
		case lost != "":
			return fmt.Errorf("the merge would replace the ignored file %q; move it away first", lost)
		}
	}

	return nil
}

// addedBy returns the files that merging branch would add to HEAD: those that HEAD lacks and that the
// branch changed since the merge base. A file that only HEAD has stopped tracking stays deleted.
func (r *mergeRun) addedBy(ctx context.Context, branch string) ([]string, error) {
	ref := "refs/heads/" + branch

	added, err := diffNames(ctx, r.tree.root, "--diff-filter=A", "HEAD", ref)
	if err != nil {
		return nil, err
	}

	_, err = git(ctx, r.tree.root, "", "merge-base", "HEAD", ref)

	switch {
	case exitCode(err) == 1: // no merge base
		return added, nil
	case err != nil:
		return nil, err
	}

	changed, err := diffNames(ctx, r.tree.root, "--diff-filter=d", "HEAD..."+ref)
	if err != nil {
		return nil, err
	}

	return slices.DeleteFunc(added, func(name string) bool { return !slices.Contains(changed, name) }), nil
}

// diffNames lists the files a diff names, a renamed one under both of its names. args are the
// filter of the diff and what it compares.
func diffNames(ctx context.Context, root string, args ...string) ([]string, error) {
	out, err := git(ctx, root, "", append([]string{"diff", "-z", "--name-only", "--no-renames", "--no-ext-diff", "--ignore-submodules=all"}, args...)...)
	if err != nil {
		return nil, err
	}

	return splitNul(out), nil
}

// untrackedAt returns a file of the checkout that git does not track and that writing name would
// replace: name itself, a file below it, or a file in the place of one of its directories. The checkout
// is clean, so such a file is ignored.
func (r *mergeRun) untrackedAt(ctx context.Context, name string) (string, error) {
	for i := 0; i <= len(name); i++ {
		if i < len(name) && name[i] != '/' {
			continue
		}

		info, err := os.Lstat(filepath.Join(r.tree.root, name[:i]))

		switch {
		case errors.Is(err, fs.ErrNotExist):
			return "", nil
		case err != nil:
			return "", err
		case i < len(name) && info.IsDir():
			continue
		}

		out, err := git(ctx, r.tree.root, "", "ls-files", "-z", "--others", "--", ":(literal)"+name[:i])
		if files := splitNul(out); err == nil && len(files) > 0 {
			return files[0], nil
		}

		return "", err
	}

	return "", nil
}

// abort aborts the open merge of this call. git refuses when a file of the merge was changed
// afterwards, for example by the formatter of a hook that then refused; such files are reset to the
// index first. Files outside the merge stay as they are.
func (r *mergeRun) abort(ctx context.Context) error {
	_, abortErr := git(ctx, r.tree.root, "", "merge", "--abort")
	if abortErr == nil {
		return nil
	}

	// The lower case filter leaves out unmerged paths.
	touched, err := diffNames(ctx, r.tree.root, "--diff-filter=u", "--cached", "HEAD")
	if err != nil {
		return errors.Join(abortErr, err)
	}

	unstaged, err := diffNames(ctx, r.tree.root, "--diff-filter=u")
	if err != nil {
		return errors.Join(abortErr, err)
	}

	changed := slices.DeleteFunc(unstaged, func(path string) bool { return !slices.Contains(touched, path) })
	if len(changed) == 0 {
		return abortErr
	}

	_, err = git(ctx, r.tree.root, strings.Join(changed, "\x00"), "restore", "--worktree", "--pathspec-from-file=-", "--pathspec-file-nul")
	if err != nil {
		return errors.Join(abortErr, err)
	}

	_, err = git(ctx, r.tree.root, "", "merge", "--abort")

	return err
}
