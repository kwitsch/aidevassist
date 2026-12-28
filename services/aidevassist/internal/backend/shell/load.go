package shell

import (
	"context"
	"errors"
	"os"
	"runtime"
	"syscall"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/nofollow"
)

// largeFile is the size above which only one file at a time is parsed in the whole process.
const largeFile = 256 << 10

// places bounds the parses over the whole process, large those of large files. Nobody waits for a file
// while it holds one.
var (
	places = make(chan struct{}, min(max(runtime.GOMAXPROCS(0), 2), 4))
	large  = make(chan struct{}, 1)
)

// fatal returns an error of the index when the system has no handle or no memory left. Any other error of an
// open or a read says something about that file only: nil.
func fatal(err error) error {
	if errno, ok := errors.AsType[syscall.Errno](err); ok && nofollow.Exhausted(errno) {
		return &Error{errno.Error()}
	}

	return nil
}

// openRoot opens the root of a handle.
func openRoot(name string) (*os.File, error) {
	root, err := nofollow.Root(name)
	if err == nil {
		return root, nil
	}

	if err := fatal(err); err != nil {
		return nil, err
	}

	return nil, &Error{"cannot open the root for the shell index"}
}

// fetched is a file before its parse: its facts from the cache, or its text.
type fetched struct {
	stamp nofollow.Stamp
	keep  bool // the change is old enough for the cache
	facts *facts
	text  []byte
}

// fetch opens a file and reads it, unless the cache holds its facts. It takes no place: a file system that
// hangs then holds up nobody else.
func (x *Index) fetch(o *nofollow.Opener, k key) (got fetched, err error) {
	before := now()

	file, err := o.Open(k.rel)
	if err != nil {
		return fetched{}, err
	}
	defer file.Close()

	got.stamp = file.Stamp()
	changed := time.Unix(got.stamp.Changed.Unix())
	got.keep = changed.After(now().Add(tick)) || changed.Before(before.Add(-tick))

	if got.facts = x.cached(k, got.stamp); got.facts != nil {
		return got, nil
	}

	got.text, err = file.Read(nil)

	return got, err
}

// parse returns the facts of a file. share holds the places of the load, nil for a single file.
func (x *Index) parse(ctx context.Context, k key, got fetched, share chan struct{}) (*facts, error) {
	if got.facts != nil {
		return got.facts, nil
	}

	wanted := []chan struct{}{share, places}
	if len(got.text) > largeFile {
		wanted = []chan struct{}{large, share, places}
	}

	var held []chan struct{}

	defer func() {
		for _, place := range held {
			<-place
		}
	}()

	for _, place := range wanted {
		if place == nil {
			continue
		}

		select {
		case place <- struct{}{}:
			held = append(held, place)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	// Another lens can have parsed the same file meanwhile.
	if f := x.cached(k, got.stamp); f != nil {
		return f, nil
	}

	f, err := extract(ctx, got.text)
	if err != nil {
		return nil, err
	}

	f.cost += len(k.rel) // nobody else has the facts yet

	if got.keep {
		x.store(k, got.stamp, f)
	}

	return f, nil
}

// one returns the facts of a file that a request names.
func (h *Handle) one(ctx context.Context, rel string) (*facts, error) {
	unread := &Error{"cannot read " + rel + " for the shell index"}

	if h.excluded(ctx, rel) {
		return nil, unread
	}

	f := h.held(rel)

	if f == nil {
		root, err := openRoot(h.root)
		if err != nil {
			return nil, err
		}
		defer root.Close()

		o := nofollow.NewOpener(root)
		defer o.Close()

		k := key{h.root, rel}

		got, err := h.x.fetch(o, k)
		if err != nil {
			if err := fatal(err); err != nil {
				return nil, err
			}

			return nil, unread
		}

		if f, err = h.x.parse(ctx, k, got, nil); err != nil {
			return nil, err
		}

		if f, err = h.keep(rel, f); err != nil {
			return nil, err
		}
	}

	if f.broken {
		return nil, &Error{"shell syntax error in " + rel}
	}

	return f, nil
}
