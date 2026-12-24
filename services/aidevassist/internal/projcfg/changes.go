package projcfg

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/proc"
)

// Errors of ChangedLines and CommittedLines that come from the base a caller named.
var (
	ErrNoCommit    = errors.New("base names no commit")
	ErrNoMergeBase = errors.New("base and HEAD have no common history")
)

// LineRange is a run of changed lines, 1-based and inclusive. When only lines were removed it is
// empty: Last is the line before the removed ones and First the line after them (First == Last+1).
type LineRange struct{ First, Last int }

// ChangedFile is a file of the working tree that differs from the merge base. Path is relative to
// the top level. Lines is empty when Deleted.
type ChangedFile struct {
	Path    string
	Deleted bool
	Lines   []LineRange
}

// ChangedLines returns what changed between the merge base of base and HEAD and the working tree:
// tracked files in git's order, then untracked files that git does not ignore, as one range up to
// math.MaxInt. bare counts the tracked files that differ without changed lines and are not listed:
// pure renames, mode changes, empty and binary files. dir must be the top level of a working tree.
func (g ExecGit) ChangedLines(ctx context.Context, dir, base string) (files []ChangedFile, bare int, err error) {
	commit, err := g.commitOf(ctx, dir, base)
	if err != nil {
		return nil, 0, err
	}

	from, err := g.mergeBase(ctx, dir, commit, "HEAD")
	if err != nil {
		return nil, 0, err
	}

	files, bare, err = g.diffFrom(ctx, dir, from)
	if err != nil {
		return nil, 0, err
	}

	names, err := g.list(ctx, dir, "--others", "--exclude-standard")
	if err != nil {
		return nil, 0, ended(ctx, err)
	}

	// A file that only left the index is still there: it is listed as untracked, not as deleted.
	files = slices.DeleteFunc(files, func(f ChangedFile) bool { return f.Deleted && slices.Contains(names, f.Path) })

	for _, name := range names {
		// A name that ends in a slash is a nested repository.
		if !strings.HasSuffix(name, "/") {
			files = append(files, ChangedFile{Path: name, Lines: []LineRange{{First: 1, Last: math.MaxInt}}})
		}
	}

	return files, bare, nil
}

// CommittedLines returns the commit of HEAD and what it changed since its merge base with base, like
// git diff base...HEAD: uncommitted and untracked files do not count. changes has an entry for every
// changed path, relative to the top level, with the changed line ranges of the file at HEAD. The
// entry is empty for a path without any: a deleted, binary or empty file, a mode change, a submodule
// and both names of a pure rename. dir must be the top level of a working tree.
func (g ExecGit) CommittedLines(ctx context.Context, dir, base string) (head string, changes map[string][]LineRange, err error) {
	commit, err := g.commitOf(ctx, dir, base)
	if err != nil {
		return "", nil, err
	}

	// Every later command uses this id, so the answer describes one commit even when HEAD moves.
	head, err = g.commitOf(ctx, dir, "HEAD")
	if errors.Is(err, ErrNoCommit) {
		err = ErrNoMergeBase // an unborn branch
	}

	if err != nil {
		return "", nil, err
	}

	from, err := g.mergeBase(ctx, dir, commit, head)
	if err != nil {
		return "", nil, err
	}

	// The diff below names no file without changed lines. Without renames the old name of a moved
	// file is listed too: that path did change.
	names, err := g.runFor(ctx, trackedTimeout, dir, "diff", "--name-only", "-z", "--no-renames", "--ignore-submodules=none", from, head, "--")
	if err != nil {
		return "", nil, ended(ctx, err)
	}

	changes = map[string][]LineRange{}

	for _, name := range splitNUL(names) {
		changes[name] = nil
	}

	// This one detects renames, so that a moved file has only its edited lines as ranges.
	files, _, err := g.diffFrom(ctx, dir, from, head)
	if err != nil {
		return "", nil, err
	}

	for _, f := range files {
		changes[f.Path] = f.Lines
	}

	return head, changes, nil
}

// ended returns the error of ctx when it is done, err otherwise: a git that the context stopped
// fails with an error of its own.
func ended(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}

	return err
}

// commitOf resolves a caller's base to a commit id. The base stands behind --end-of-options, so it
// is never an option; every later command gets the id only.
func (g ExecGit) commitOf(ctx context.Context, dir, base string) (string, error) {
	id, err := g.run(ctx, dir, "rev-parse", "--verify", "--quiet", "--end-of-options", base+"^{commit}")
	if err == nil {
		return id, nil
	}

	if ctx.Err() != nil {
		return "", ctx.Err()
	}

	// A killed process has exit code -1: that says nothing about the base.
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() > 0 {
		return "", ErrNoCommit
	}

	return "", err
}

func (g ExecGit) mergeBase(ctx context.Context, dir, commit, head string) (string, error) {
	id, err := g.run(ctx, dir, "merge-base", commit, head)
	if err == nil {
		return id, nil
	}

	if ctx.Err() != nil {
		return "", ctx.Err()
	}

	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", ErrNoMergeBase
	}

	// HEAD on an unborn branch fails with another exit code. A Head that was stopped or killed is an
	// error, and the context is asked again: a timeout is no missing merge base.
	current, headErr := g.Head(ctx, dir)

	switch {
	case ctx.Err() != nil:
		return "", ctx.Err()
	case headErr == nil && current == "":
		return "", ErrNoMergeBase
	}

	return "", err
}

// diffFrom compares one commit with the working tree, or two commits with each other. The output is
// parsed while git writes it: with an old base it can be as large as the repository. The flags
// override the configuration of the user and the repository.
func (g ExecGit) diffFrom(parent context.Context, dir string, commits ...string) ([]ChangedFile, int, error) {
	ctx, cancel := context.WithTimeout(parent, trackedTimeout)
	defer cancel()

	args := []string{"-C", dir, "diff", "--no-ext-diff", "--no-textconv", "--no-color",
		"--ignore-submodules=all", "--find-renames", "--inter-hunk-context=0", "--src-prefix=a/", "--dst-prefix=b/", "-U0"}
	args = append(append(args, commits...), "--")

	cmd := exec.CommandContext(ctx, g.Bin, args...)
	cmd.Env = proc.Env("LC_ALL=C")

	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, 0, fmt.Errorf("run %s diff: %w", g.Bin, err)
	}

	if err := cmd.Start(); err != nil {
		if parent.Err() != nil {
			return nil, 0, parent.Err()
		}

		return nil, 0, fmt.Errorf("run %s diff: %w", g.Bin, err)
	}

	files, bare, parseErr := ParseDiff(out)
	timedOut := ctx.Err() != nil

	if parseErr != nil {
		cancel()
	}

	waitErr := cmd.Wait()
	// Git can also be killed between the end of its output and its exit.
	timedOut = timedOut || parseErr == nil && waitErr != nil && ctx.Err() != nil

	switch {
	case parent.Err() != nil:
		return nil, 0, parent.Err()
	case timedOut:
		return nil, 0, fmt.Errorf("git diff gave up after %s", trackedTimeout)
	case parseErr != nil:
		return nil, 0, fmt.Errorf("read git diff: %w", parseErr)
	case waitErr != nil:
		return nil, 0, fmt.Errorf("run %s diff: %w", g.Bin, waitErr)
	}

	return files, bare, nil
}

var hunkPattern = regexp.MustCompile(`^@@ -\d+(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// ParseDiff reads the changed line ranges of a diff without context lines (-U0). Binary files, mode
// changes, empty files and pure renames have none: they are not listed, and bare counts them. A hunk
// with fewer lines than its header counts, or with a line that is neither removed nor added, is an
// error. The errors leave out names and content, because errors are logged.
func ParseDiff(r io.Reader) (files []ChangedFile, bare int, err error) {
	var (
		old     string
		content int
		// pending is true for an entry that has had no hunk yet.
		pending bool
	)

	br := bufio.NewReaderSize(r, 64<<10)

	for {
		line, err := readDiffLine(br)

		switch {
		case errors.Is(err, io.EOF):
			if content > 0 {
				return nil, 0, errors.New("incomplete hunk")
			}

			if pending {
				bare++
			}

			return files, bare, nil
		case err != nil:
			return nil, 0, err
		case strings.HasPrefix(line, `\`):
			// "\ No newline at end of file" is not counted by the hunk header.
		case content > 0:
			// Only the first byte of content is looked at: an added line "++ b/x" is not a header.
			if !strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "-") {
				return nil, 0, errors.New("unexpected line in a hunk")
			}

			content--
		case strings.HasPrefix(line, "diff --git "):
			if pending {
				bare++
			}

			pending = true
		case strings.HasPrefix(line, "--- "):
			old = line[len("--- "):]
		case strings.HasPrefix(line, "+++ "):
			f, err := diffFile(old, line[len("+++ "):])
			if err != nil {
				return nil, 0, err
			}

			files = append(files, f)
		case strings.HasPrefix(line, "@@ "):
			lines, n, err := diffHunk(line)
			if err != nil || len(files) == 0 {
				return nil, 0, errors.New("unexpected hunk header")
			}

			content, pending = n, false

			if f := &files[len(files)-1]; !f.Deleted {
				f.Lines = append(f.Lines, lines)
			}
		}
	}
}

// readDiffLine returns the next line without its end. The rest of a line longer than the buffer is
// dropped: no header is that long.
func readDiffLine(br *bufio.Reader) (string, error) {
	part, more, err := br.ReadLine()
	line := string(part)

	for more && err == nil {
		_, more, err = br.ReadLine()
	}

	return line, err
}

// diffFile reads the two name lines of a file.
func diffFile(oldName, newName string) (ChangedFile, error) {
	if newName == "/dev/null" {
		name, err := diffName(oldName, "a/")

		return ChangedFile{Path: name, Deleted: true}, err
	}

	name, err := diffName(newName, "b/")

	return ChangedFile{Path: name}, err
}

// diffName reads a name as git writes it. Its errors leave the name out, because errors are logged.
func diffName(raw, prefix string) (string, error) {
	name := strings.TrimSuffix(raw, "\t")

	if strings.HasPrefix(name, `"`) {
		unquoted, err := strconv.Unquote(name)
		if err != nil {
			return "", errors.New("unreadable file name")
		}

		name = unquoted
	}

	name = strings.TrimPrefix(name, prefix)
	if !filepath.IsLocal(name) {
		return "", errors.New("file name outside the repository")
	}

	return name, nil
}

// diffHunk returns the changed lines of a hunk header and the number of content lines after it.
func diffHunk(line string) (LineRange, int, error) {
	m := hunkPattern.FindStringSubmatch(line)
	if m == nil {
		return LineRange{}, 0, errors.New("no hunk header")
	}

	var n [3]int

	for i, text := range m[1:] {
		if text == "" {
			n[i] = 1

			continue
		}

		v, err := strconv.Atoi(text)
		if err != nil {
			return LineRange{}, 0, err
		}

		n[i] = v
	}

	removed, start, added := n[0], n[1], n[2]
	if added == 0 {
		return LineRange{First: start + 1, Last: start}, removed, nil
	}

	return LineRange{First: start, Last: start + added - 1}, removed + added, nil
}
