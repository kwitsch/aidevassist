package lsp

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// ScanWindow is how long a look at the file tree counts as current. The lenses of one call share it.
const ScanWindow = 200 * time.Millisecond

// File event types of workspace/didChangeWatchedFiles.
const (
	fileCreated = 1
	fileChanged = 2
	fileDeleted = 3
)

// Watched reports whether a change of the file name matters to the server of lang: its source files
// and the files that describe a project.
func Watched(lang Language, name string) bool {
	if l, ok := LanguageOf(name); ok {
		return l == lang
	}

	base := filepath.Base(name)

	switch lang {
	case TypeScript:
		return base == "package.json" || base == "jsconfig.json" || strings.HasPrefix(base, "tsconfig") && strings.HasSuffix(base, ".json")
	case Go:
		return slices.Contains([]string{"go.mod", "go.sum", "go.work", "go.work.sum"}, base)
	default:
		return false
	}
}

type fileStamp struct {
	mtime time.Time
	size  int64
}

func (s fileStamp) is(info os.FileInfo) bool {
	return s.size == info.Size() && s.mtime.Equal(info.ModTime())
}

// tree is what the server was last told about the files of the project.
type tree struct {
	at    time.Time
	files map[string]fileStamp
}

// know takes over what the server was told of the files. No map of a tree changes behind it.
func (c *Client) know(t tree) {
	c.tree = t
	c.listed.Store(&t.files)
}

// news reports whether an opening tells the server something new: the file changed since the server was last told
// of it, or nothing is known of it, as without a list of the files.
func (c *Client) news(path string, info os.FileInfo) bool {
	listed := c.listed.Load()
	if listed == nil {
		return true
	}

	stamp, known := (*listed)[path]

	return !known || !stamp.is(info)
}

// scan reads the state of the project's files. A file that vanished in between is left out.
func (s Spec) scan(ctx context.Context) (map[string]fileStamp, error) {
	names, err := s.Files(ctx)
	if err != nil {
		return nil, err
	}

	files := make(map[string]fileStamp, len(names))

	for _, name := range names {
		path := filepath.Join(s.Root, name)
		if info, err := os.Stat(path); err == nil {
			files[path] = fileStamp{info.ModTime(), info.Size()}
		}
	}

	return files, nil
}

// refresh tells the server which files changed since the last call: servers read a file that is not
// open once and rely on the client for changes. The error says that the server does not know all of them: the
// files could not be listed, or a notification was not sent. It then keeps what it knows, and a request can go on.
func (c *Client) refresh(ctx context.Context) error {
	if c.spec.Files == nil {
		return nil
	}

	c.treeMu.Lock()
	defer c.treeMu.Unlock()

	if time.Since(c.tree.at) < ScanWindow {
		return nil
	}

	begin := time.Now()

	files, err := c.spec.scan(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("language server for %s: list files: %v", c.spec.Root, err)
		}

		return fmt.Errorf("the files of the project cannot be listed: %w", err)
	}

	old := c.tree.files

	// Without a first state, because listing failed at the start, nothing is known to have changed.
	if old == nil {
		c.know(tree{at: begin, files: files})

		return nil
	}

	events := map[string]int{}

	for path, stamp := range files {
		if before, known := old[path]; !known {
			events[path] = fileCreated
		} else if before.size != stamp.size || !before.mtime.Equal(stamp.mtime) {
			events[path] = fileChanged
		}
	}

	for path := range old {
		if _, ok := files[path]; !ok {
			events[path] = fileDeleted
		}
	}

	// The tree follows the send, as the documents do (see sync): after a notification that was not
	// sent the old state stays, and the next call finds the same changes again.
	if c.report(ctx, events) {
		c.know(tree{at: begin, files: files})

		return nil
	}

	return errors.New("the language server was not told of changed files")
}

// report brings open documents up to date and sends the events. It reports whether the server was told all
// of it: false after a notification that was not sent (see unsent).
func (c *Client) report(ctx context.Context, events map[string]int) (told bool) {
	if len(events) == 0 {
		return true
	}

	told = true
	defer c.tell()()

	paths := slices.Sorted(maps.Keys(events))
	changes := make([]any, 0, len(paths))

	for _, path := range paths {
		changes = append(changes, map[string]any{"uri": pathURI(path), "type": events[path]})

		var err error

		switch {
		case events[path] == fileDeleted:
			err = c.closeDoc(ctx, path)
		case c.isOpen(path):
			err = c.sync(ctx, path)
		}

		if err != nil {
			log.Printf("language server for %s: %v", c.spec.Root, err)

			told = told && !unsent(err)
		}
	}

	if err := c.conn.Notify(ctx, "workspace/didChangeWatchedFiles", map[string]any{"changes": changes}); err != nil {
		log.Printf("language server for %s: %v", c.spec.Root, err)

		if unsent(err) {
			return false
		}
	}

	// The server may load the project again: the next request waits for that.
	c.settle()

	return told
}

func (c *Client) isOpen(path string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	_, open := c.docs[path]

	return open
}

// closeDoc closes path in the server if it is open there. A document whose didClose was not sent
// stays open.
func (c *Client) closeDoc(ctx context.Context, path string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if _, open := c.docs[path]; !open {
		return nil
	}

	return c.closeOpen(ctx, path)
}

// closeOpen closes a document that is open. c.mu is held.
func (c *Client) closeOpen(ctx context.Context, path string) error {
	err := c.conn.Notify(ctx, "textDocument/didClose", map[string]any{"textDocument": map[string]string{"uri": pathURI(path)}})
	if !unsent(err) {
		c.docs[path].closed = true
		delete(c.docs, path)
	}

	return err
}

// existing drops the locations in files that are gone: a server may still know them. A location that
// is no file, such as a library built into the server, has an empty path and stays for the caller.
func existing(locs []Location) []Location {
	gone := map[string]bool{}

	return slices.DeleteFunc(locs, func(l Location) bool {
		missing, seen := gone[l.Path]
		if !seen {
			_, err := os.Stat(l.Path)
			missing = l.Path != "" && os.IsNotExist(err)
			gone[l.Path] = missing
		}

		return missing
	})
}
