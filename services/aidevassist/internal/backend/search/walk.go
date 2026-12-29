package search

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"unicode/utf8"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/nofollow"
)

// portion is how many entries of a directory are read at once.
const portion = 1024

// pathLimit is the length of the longest path that is searched. The time of a match grows with it.
const pathLimit = 4096

// entryLimit bounds the entries that one search reads in walked directories, and nameLimit the bytes of
// the paths it finds there; both are in memory. Only tests change them.
var entryLimit, nameLimit = 500_000, 64 << 20

// walker lists the files of the submodules and nested repositories of one search. git never runs in
// them: their configuration can start programs.
type walker struct {
	*tree

	reported map[string]bool // what git calls a repository
	left     int             // the entries that may still be read
	room     int             // the bytes that the paths found may still take
	found    []string
}

// names returns the paths that may be searched, in the order of the result and each one once: files, and
// what the walk of repos finds.
func (t *tree) names(files, repos []string) ([]string, error) {
	w := &walker{tree: t, reported: map[string]bool{}, left: entryLimit, room: nameLimit, found: cleanNames(t.ctx, files)}

	repos, err := inOrder(t.ctx, cleanNames(t.ctx, repos))
	if err != nil {
		return nil, err
	}

	for _, rel := range repos {
		w.reported[rel] = true
	}

	for _, rel := range repos {
		// A submodule can have become a file, so its name is a file name too. Everything else that is no
		// regular file is skipped when it is opened.
		w.found = append(w.found, rel)
		w.walk(rel)
	}

	if err := t.failure(); err != nil {
		return nil, err
	}

	return inOrder(t.ctx, w.found)
}

// walk adds the files below the directory rel. It follows no link, so it ends.
func (w *walker) walk(rel string) {
	if w.over() {
		return
	}

	f := w.judge(rel)
	if f.out || f.hidden && (w.reported[rel] || !w.scope.positive) {
		return
	}

	for _, entry := range w.enter(rel, f) {
		if w.over() {
			return
		}

		if isGit(entry) || !entry.IsDir() && !entry.Type().IsRegular() ||
			len(rel)+1+len(entry.Name()) > pathLimit || !utf8.ValidString(entry.Name()) {
			continue
		}

		name := path.Join(rel, entry.Name())

		if w.room -= len(name); w.room < 0 {
			w.tooMany()

			return
		}

		if entry.IsDir() {
			w.walk(name)
		} else {
			w.found = append(w.found, name)
		}
	}
}

// enter reads a directory and its ignore files and stores its state for the files below it. It returns
// the entries, none when the directory cannot be read or is a hidden repository of its own.
func (w *walker) enter(rel string, f *folder) []fs.DirEntry {
	dir, err := nofollow.Dir(w.root, rel)
	if err != nil {
		w.unread(err)

		return nil
	}
	defer dir.Close()

	entries := w.entries(dir)
	repo := w.reported[rel] || slices.ContainsFunc(entries, isGit)

	if w.over() || repo && f.hidden {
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

// entries reads a directory in portions. One that cannot be read has none. Too many entries fail
// the search.
func (w *walker) entries(dir *os.File) []fs.DirEntry {
	var all []fs.DirEntry

	for {
		part, err := dir.ReadDir(portion)
		all = append(all, part...)
		w.left -= len(part)

		switch {
		case w.left < 0:
			w.tooMany()

			return nil
		case w.over():
			return nil
		case errors.Is(err, io.EOF):
			return all
		case err != nil:
			w.unread(err)

			return nil
		}
	}
}

func (w *walker) tooMany() {
	w.fail(fmt.Errorf("nested repositories hold more than %d entries; hide them with .ignore", entryLimit))
}

// isGit reports whether an entry marks its directory as a repository. It is never entered or read.
func isGit(entry fs.DirEntry) bool { return entry.Name() == ".git" }
