package opencoderun

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/nofollow"
)

// portion is how many entries of a directory are read at once.
const portion = 1024

// entryLimit bounds the entries that the walk before a child reads. Only tests change it.
var entryLimit = 500_000

// instructionFiles are the names whose content opencode adds to what a child reads below their
// directory.
var instructionFiles = []string{"AGENTS.md", "CLAUDE.md"}

type walker struct {
	ctx   context.Context
	root  *os.File
	rules dataclass.Rules
	left  int // the entries that may still be read
	// denied are the paths that the child must not read, with what lies below them.
	denied map[string]bool
}

// unsafePaths returns the paths below root that a child must not read, whatever its patterns say,
// sorted and in the form of opencode's resources:
//   - every symbolic link: opencode checks a read by the name alone, so a link reads what it leads to;
//   - every directory below root with an instruction file that is a link or covered by deny: a read
//     below it adds that file to the context, and no rule for the file itself stops that.
//
// It follows no link and skips .git directories. Ignored and untracked files count like all others. A
// directory that may not be opened is returned too; every other error fails the walk.
func unsafePaths(ctx context.Context, root string, deny []string) ([]string, error) {
	dir, err := nofollow.Root(root)
	if err != nil {
		return nil, walkError(err)
	}
	defer dir.Close()

	w := &walker{ctx: ctx, root: dir, rules: dataclass.Rules{C3: deny}, left: entryLimit, denied: map[string]bool{}}

	for todo := []string{"."}; len(todo) > 0; {
		rel := todo[len(todo)-1]
		todo = todo[:len(todo)-1]

		entries, err := w.list(rel)

		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case errors.Is(err, fs.ErrNotExist):
			// It vanished meanwhile.
		case errors.Is(err, fs.ErrPermission) && rel != ".":
			// The child runs as the same user, so it cannot read it either.
			w.deny(rel)
		case err != nil:
			return nil, walkError(err)
		}

		todo = append(todo, w.judge(rel, entries)...)
	}

	// The patterns cover every file once the call has ended.
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	return slices.Sorted(maps.Keys(w.denied)), nil
}

func walkError(err error) error {
	return fmt.Errorf("opencode: checking the working tree for the child: %w", err)
}

// list reads the directory rel. With an error it returns no entries.
func (w *walker) list(rel string) ([]fs.DirEntry, error) {
	if err := w.ctx.Err(); err != nil {
		return nil, err
	}

	dir, err := nofollow.Dir(w.root, rel)
	if err != nil {
		return nil, err
	}
	defer dir.Close()

	var all []fs.DirEntry

	for {
		part, err := dir.ReadDir(portion)
		all = append(all, part...)

		if w.left -= len(part); w.left < 0 {
			return nil, fmt.Errorf("it holds more than %d entries, too many to look for links", entryLimit)
		}

		switch {
		case errors.Is(err, io.EOF):
			return all, nil
		case err != nil:
			return nil, err
		}

		if err := w.ctx.Err(); err != nil {
			return nil, err
		}
	}
}

// judge denies what the entries of the directory rel call for and returns the directories among them.
func (w *walker) judge(rel string, entries []fs.DirEntry) []string {
	var dirs []string

	for _, entry := range entries {
		name := path.Join(rel, entry.Name())
		link := entry.Type()&fs.ModeSymlink != 0

		if link {
			w.deny(name)
		}

		switch {
		case entry.IsDir():
			if entry.Name() != ".git" {
				dirs = append(dirs, name)
			}
		// opencode does not add the one of the root.
		case rel != "." && isInstructionFile(entry.Name()) && (link || w.covered(name)):
			w.deny(rel)
		}
	}

	return dirs
}

// isInstructionFile ignores the case: a file system can do that too.
func isInstructionFile(name string) bool {
	return slices.ContainsFunc(instructionFiles, func(f string) bool { return strings.EqualFold(f, name) })
}

// covered reports whether the patterns of the call cover name. Once the call has ended, it does.
func (w *walker) covered(name string) bool {
	class, _ := w.rules.OfUntil(name, func() bool { return w.ctx.Err() != nil })

	return class == dataclass.C3
}

// deny keeps the path. A byte that is no UTF-8 would not survive the configuration; * matches it.
func (w *walker) deny(rel string) { w.denied[strings.ToValidUTF8(rel, "*")] = true }
