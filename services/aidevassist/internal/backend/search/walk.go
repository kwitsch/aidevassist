package search

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"unicode/utf8"
)

// portion is how many entries of a directory are read at once.
const portion = 1024

// entryLimit bounds the entries that one search reads in walked directories; their names are in memory.
// Only tests change it.
var entryLimit = 500_000

// walker lists the files of the submodules and nested repositories of one search. git never runs in
// them: their configuration can start programs.
type walker struct {
	*tree

	reported map[string]bool // what git calls a repository
	left     int             // the entries that may still be read
	found    []string
	err      error // the first error; it ends the walk
}

// names returns the paths that may be searched, in the order of the result and each one once: files, and
// what the walk of repos finds.
func (t *tree) names(ctx context.Context, files, repos []string) ([]string, error) {
	w := &walker{tree: t, reported: map[string]bool{}, left: entryLimit, found: cleanNames(files)}

	repos = inOrder(cleanNames(repos))
	for _, rel := range repos {
		w.reported[rel] = true
	}

	for _, rel := range repos {
		// A submodule can have become a file, so its name is a file name too. Everything else that is no
		// regular file is skipped when it is opened.
		w.found = append(w.found, rel)
		w.walk(ctx, rel)
	}

	if w.err != nil {
		return nil, w.err
	}

	return inOrder(w.found), nil
}

// walk adds the files below the directory rel. It follows no link, so it ends.
func (w *walker) walk(ctx context.Context, rel string) {
	if w.err != nil {
		return
	}

	f := w.judge(rel)
	if f.out || f.hidden && (w.reported[rel] || !w.scope.positive) {
		return
	}

	for _, entry := range w.enter(ctx, rel, f) {
		name := path.Join(rel, entry.Name())

		switch {
		case isGit(entry) || !utf8.ValidString(name):
		case entry.IsDir():
			w.walk(ctx, name)
		case entry.Type().IsRegular():
			w.found = append(w.found, name)
		}
	}
}

// enter reads a directory and its ignore files and stores its state for the files below it. It returns
// the entries, none when the directory cannot be read or is a hidden repository of its own.
func (w *walker) enter(ctx context.Context, rel string, f *folder) []fs.DirEntry {
	dir := openDir(w.root, rel)
	if dir == nil {
		return nil
	}
	defer dir.Close()

	entries := w.entries(ctx, dir)
	repo := w.reported[rel] || slices.ContainsFunc(entries, isGit)

	if w.err != nil || repo && f.hidden {
		return nil
	}

	if repo {
		f.ignores[gitKind] = nil // the .gitignore files above belong to another repository
	}

	f.walked = true
	w.readRules(f, rel, dir)

	w.mu.Lock()
	w.folders[rel] = func() *folder { return f }
	w.mu.Unlock()

	return entries
}

// entries reads a directory in portions. One that cannot be read has none. Too many entries and a
// context that is over set w.err.
func (w *walker) entries(ctx context.Context, dir *os.File) []fs.DirEntry {
	var all []fs.DirEntry

	for {
		part, err := dir.ReadDir(portion)
		all = append(all, part...)
		w.left -= len(part)

		switch {
		case w.left < 0:
			w.err = fmt.Errorf("nested repositories hold more than %d entries; hide them with .ignore", entryLimit)

			return nil
		case ctx.Err() != nil:
			w.err = ctx.Err()

			return nil
		case errors.Is(err, io.EOF):
			return all
		case err != nil:
			return nil
		}
	}
}

// isGit reports whether an entry marks its directory as a repository. It is never entered or read.
func isGit(entry fs.DirEntry) bool { return entry.Name() == ".git" }
