package shell

import (
	"cmp"
	"context"
	"errors"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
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

// workers is how many files one load opens and reads at once.
const workers = 4

// file is a file of the index and its path relative to the root.
type file struct {
	rel   string
	facts *facts
}

// def says that a file defines a name.
type def struct {
	name string
	file int32
}

// state holds the files that one handle works with, by path. It does not change.
type state struct {
	root  string
	files []file
	index map[string]int32
	cost  int

	// Which files define a function or a global variable of a name, sorted by name and file.
	funcs, vars []def

	// For every file what its source paths lead to, computed at the first use. Two requests at once can both
	// compute it, with the same result.
	sources []atomic.Pointer[[]int32]
	near    []atomic.Pointer[near]
	// The absolute paths, made at the first use: all places of an answer in one file share a string.
	paths []atomic.Pointer[string]
}

// newState makes the lists of the files, which are sorted by path.
func newState(ctx context.Context, root string, files []file) (*state, error) {
	s, work := &state{
		root: root, files: files, index: make(map[string]int32, len(files)),
		sources: make([]atomic.Pointer[[]int32], len(files)), near: make([]atomic.Pointer[near], len(files)),
		paths: make([]atomic.Pointer[string], len(files)),
	}, steps{ctx: ctx}

	for i, f := range files {
		if work.over() {
			return nil, work.err
		}

		s.index[f.rel] = i32(i)
		s.cost += f.facts.cost

		for id, name := range f.facts.names {
			if work.over() {
				return nil, work.err
			}

			if len(f.facts.defsOf(i32(id))) > 0 {
				s.funcs = append(s.funcs, def{name: name, file: i32(i)})
			}

			if f.facts.global[id] != none {
				s.vars = append(s.vars, def{name: name, file: i32(i)})
			}
		}
	}

	byName := func(a, b def) int { return cmp.Or(strings.Compare(a.name, b.name), cmp.Compare(a.file, b.file)) }

	if !order(&work, s.funcs, byName) || !order(&work, s.vars, byName) {
		return nil, work.err
	}

	return s, nil
}

// loading is a load that others can wait for. The fields are set before done is closed.
type loading struct {
	done  chan struct{}
	state *state
	err   error
}

// files returns the files of the root. The first request loads them; those that come meanwhile wait for it
// with their own context.
func (h *Handle) files(ctx context.Context) (*state, error) {
	for {
		h.mu.Lock()

		if s := h.state; s != nil {
			h.mu.Unlock()

			return s, nil
		}

		l := h.loading
		first := l == nil

		if first {
			l = &loading{done: make(chan struct{})}
			h.loading = l
		}

		h.mu.Unlock()

		if first {
			l.state, l.err = h.load(ctx)

			h.mu.Lock()
			h.loading = nil
			h.mu.Unlock()

			close(l.done)

			return l.state, l.err
		}

		select {
		case <-l.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}

		// The time of the other request says nothing about this one.
		if !errors.Is(l.err, context.Canceled) && !errors.Is(l.err, context.DeadlineExceeded) {
			return l.state, l.err
		}
	}
}

// load lists and reads the files of the root and keeps them in the handle.
func (h *Handle) load(ctx context.Context) (s *state, err error) {
	defer func() {
		if v := recover(); v != nil {
			s, err = nil, panicked(v)
		}
	}()

	listed, _, err := h.git.Listing(ctx, h.root)
	if err != nil {
		if ended := ctx.Err(); ended != nil {
			return nil, ended
		}

		return nil, &Error{err.Error()}
	}

	names, err := h.names(ctx, listed)
	if err != nil {
		return nil, err
	}

	root, err := openRoot(h.root)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	files, err := h.read(ctx, root, names)
	if err != nil {
		return nil, err
	}

	if s, err = newState(ctx, h.root, files); err != nil {
		return nil, err
	}

	if err := h.settle(s); err != nil {
		return nil, err
	}

	return s, nil
}

// names returns the shell files of a listing in the order of their paths.
func (h *Handle) names(ctx context.Context, listed []string) ([]string, error) {
	work, seen := steps{ctx: ctx}, map[string]bool{}

	var out []string

	for _, name := range listed {
		if work.over() {
			return nil, work.err
		}

		if lang, _ := lsp.LanguageOf(name); lang != lsp.Shell {
			continue
		}

		rel, ok := nofollow.Clean(name)
		if !ok || seen[rel] {
			continue
		}

		seen[rel] = true

		if h.excluded(ctx, rel) {
			// It says yes to every file when the context is over.
			if err := ctx.Err(); err != nil {
				return nil, err
			}

			continue
		}

		if len(out) == fileLimit {
			return nil, &Error{"more than 20000 shell files"}
		}

		out = append(out, rel)
	}

	if !order(&work, out, strings.Compare) {
		return nil, work.err
	}

	return out, nil
}

// loader reads the files of one root with some workers. The first error ends all of them.
type loader struct {
	h      *Handle
	ctx    context.Context
	cancel context.CancelFunc
	root   *os.File
	names  []string
	found  []*facts      // for every name, nil for a file that is left out
	share  chan struct{} // the places that this load may use at once

	mu    sync.Mutex
	next  int
	bytes int64
	cost  int
	err   error
}

// read returns the files that can be read and parsed.
func (h *Handle) read(ctx context.Context, root *os.File, names []string) ([]file, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	l := &loader{h: h, ctx: ctx, cancel: cancel, root: root, names: names, found: make([]*facts, len(names)), share: make(chan struct{}, cap(places)/2)}

	var wg sync.WaitGroup

	for range min(workers, len(names)) {
		wg.Go(l.work)
	}

	wg.Wait()

	if err := cmp.Or(l.err, ctx.Err()); err != nil {
		return nil, err
	}

	files, work := make([]file, 0, len(names)), steps{ctx: ctx}

	for i, f := range l.found {
		if work.over() {
			return nil, work.err
		}

		if f != nil {
			files = append(files, file{rel: names[i], facts: f})
		}
	}

	return files, nil
}

// work reads files until none is left. A panic ends the load, not the daemon.
func (l *loader) work() {
	o := nofollow.NewOpener(l.root)
	defer o.Close()

	defer func() {
		if v := recover(); v != nil {
			l.fail(panicked(v))
		}
	}()

	for {
		i, ok := l.take()
		if !ok {
			return
		}

		if err := l.file(o, i); err != nil {
			l.fail(err)

			return
		}
	}
}

func (l *loader) take() (i int, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.next == len(l.names) || l.ctx.Err() != nil {
		return 0, false
	}

	l.next++

	return l.next - 1, true
}

func (l *loader) fail(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.err == nil {
		l.err = err
	}

	l.cancel()
}

// count adds a file to the bounds of the root.
func (l *loader) count(bytes int64, cost int) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.bytes += bytes
	l.cost += cost

	switch {
	case l.bytes > int64(byteLimit):
		return &Error{"the shell files hold more than 64 MiB"}
	case l.cost > factsLimit:
		return errFacts
	}

	return nil
}

// file reads the file number i. One that cannot be read or does not parse is left out.
func (l *loader) file(o *nofollow.Opener, i int) error {
	k := key{l.h.root, l.names[i]}

	f := l.h.held(k.rel)
	if f != nil {
		if err := l.count(f.size, 0); err != nil {
			return err
		}
	} else {
		got, err := l.h.x.fetch(o, k)
		if err != nil {
			return fatal(err)
		}

		if err := l.count(got.stamp.Size, 0); err != nil {
			return err
		}

		if f, err = l.h.x.parse(l.ctx, k, got, l.share); err != nil {
			return err
		}
	}

	if f.broken {
		return nil
	}

	l.found[i] = f

	return l.count(0, f.cost)
}

// with returns the files of the root and one more that a request names. The handle keeps the last one.
func (h *Handle) with(ctx context.Context, s *state, rel string, f *facts) (*state, error) {
	h.mu.Lock()
	more := h.more
	h.mu.Unlock()

	if more != nil {
		if i, ok := more.index[rel]; ok && more.files[i].facts == f {
			return more, nil
		}
	}

	at, _ := slices.BinarySearchFunc(s.files, rel, func(f file, rel string) int { return strings.Compare(f.rel, rel) })

	more, err := newState(ctx, h.root, slices.Insert(slices.Clone(s.files), at, file{rel: rel, facts: f}))
	if err != nil {
		return nil, err
	}

	h.mu.Lock()
	h.more = more
	h.mu.Unlock()

	return more, nil
}
