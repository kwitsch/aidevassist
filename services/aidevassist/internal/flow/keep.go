package flow

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// stateFiles exist in the git directory of a worktree while an operation is open.
var stateFiles = [3]string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD"}

// remember records, before a command, what cleaning must not take for the command's work: the paths
// git ignores, which stay in place even when the command changes the rules, and, before the first
// command, the open operations. The record only grows: a path a command revealed stays protected.
func (t *tree) remember(ctx context.Context) error {
	out, err := git(ctx, t.root, "", "status", "--porcelain", "-z", "--untracked-files=all", "--ignored=matching",
		"--no-renames", "--ignore-submodules=all")
	if err != nil {
		return err
	}

	if t.keep == nil {
		t.keep = map[string]bool{}
	}

	for _, record := range splitNul(out) {
		if path, ok := strings.CutPrefix(record, "!! "); ok {
			t.keep[path] = true
		}
	}

	if t.open != nil {
		return nil
	}

	open, err := t.openOperations(ctx)
	if err != nil {
		return err
	}

	t.open = &open

	return nil
}

// kept reports whether git ignored path, or a directory above it, before a command.
func (t *tree) kept(path string) bool {
	if t.keep[path] {
		return true
	}

	for i, r := range path {
		if r == '/' && t.keep[path[:i+1]] {
			return true
		}
	}

	return false
}

// changes is the status without the new files that were ignored before.
func (t *tree) changes(ctx context.Context) ([]change, error) {
	changes, err := status(ctx, t.root)

	return slices.DeleteFunc(changes, func(c change) bool { return c.untracked() && t.kept(c.path) }), err
}

// openOperations returns the content of each of the stateFiles, empty for an absent one.
func (t *tree) openOperations(ctx context.Context) (open [3]string, err error) {
	args := []string{"rev-parse"}
	for _, name := range stateFiles {
		args = append(args, "--git-path", name)
	}

	out, err := git(ctx, t.root, "", args...)
	if err != nil {
		return open, err
	}

	paths := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	if len(paths) != len(open) {
		return open, errors.New("git rev-parse: unexpected paths of the state files")
	}

	for i, path := range paths {
		if !filepath.IsAbs(path) {
			path = filepath.Join(t.root, path)
		}

		data, err := os.ReadFile(path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return open, err
		}

		open[i] = string(data)
	}

	return open, nil
}
