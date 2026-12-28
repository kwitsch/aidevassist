// Package shell is the index of shell files: it reads them in the process with a parser and answers what a
// language server would, callers and callees included. It returns places in files, never source text.
package shell

import (
	lru "container/list"
	"context"
	"fmt"
	"log"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sync"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/nofollow"
)

// The bounds of memory. Only tests change them.
var (
	// factsLimit bounds the facts that one handle uses, by their estimate; one file is checked while it is read.
	factsLimit = 64 << 20
	// cacheLimit bounds the facts in the cache over all roots, by the same estimate.
	cacheLimit = 128 << 20
	// idleTime is how long facts that nobody uses stay in the cache.
	idleTime = 10 * time.Minute
	// fileLimit and byteLimit bound the shell files of one root and their bytes together.
	fileLimit, byteLimit = 20_000, 64 << 20
)

const (
	// sweepSize is how many entries are dropped in one hold of the mutex.
	sweepSize = 1000
	// tick is the time around a change in which a second one can get the same stamp.
	tick = 2 * time.Second
)

// now is the clock that a change time is compared with. Only tests change it.
var now = time.Now

// errFacts is the error above factsLimit.
var errFacts = &Error{"the shell index needs more than 64 MiB"}

// Error says why the index has no answer. Its text holds no source text.
type Error struct{ text string }

func (e *Error) Error() string { return e.text }

// panicked logs a recovered panic with its stack and returns the error of the request. The value of a panic
// can quote the source; that of the runtime cannot.
func panicked(v any) error {
	what := fmt.Sprintf("%T", v)
	if err, ok := v.(runtime.Error); ok {
		what = err.Error()
	}

	log.Printf("shell index: panic: %s\n%s", what, debug.Stack())

	return &Error{"internal error of the shell index"}
}

// done ends a method in a defer: a panic becomes an error, the context is looked at once more, and an error
// leaves no part of an answer.
func done[T any](ctx context.Context, out *[]T, err *error) {
	if v := recover(); v != nil {
		*err = panicked(v)
	}

	if ended := ctx.Err(); ended != nil {
		*err = ended
	}

	if *err != nil {
		*out = nil
	}
}

// Git lists the files of a working tree; projcfg.ExecGit implements it.
type Git interface {
	Listing(ctx context.Context, dir string) (files, repos []string, err error)
}

// Exclude names the files that are never opened. When ctx is over it may say yes to every file; the
// index then answers with the error of ctx.
type Exclude func(ctx context.Context, rel string) bool

// key names a file over all roots.
type key struct{ root, rel string }

// entry holds the facts of a file in the state of the stamp.
type entry struct {
	key

	facts *facts
	stamp nofollow.Stamp
	last  time.Time // its last use
}

// Index keeps the facts of the shell files of all roots. It is safe for concurrent use.
type Index struct {
	mu      sync.Mutex // only for the fields below, never held during an open, a read, a parse or an answer
	entries map[key]*lru.Element
	used    *lru.List // of *entry, the last used one first
	cost    int
	timer   *time.Timer // armed while there are entries
}

// NewIndex returns an empty index.
func NewIndex() *Index { return &Index{entries: map[key]*lru.Element{}, used: lru.New()} }

// Open returns the server of one lens. It opens nothing yet and needs no release.
func (x *Index) Open(git Git, root string, exclude Exclude) *Handle {
	return &Handle{x: x, git: git, root: root, exclude: exclude, own: map[string]*facts{}}
}

// cached returns the facts of a file in this state, nil when there are none.
func (x *Index) cached(k key, stamp nofollow.Stamp) *facts {
	x.mu.Lock()
	defer x.mu.Unlock()

	at, ok := x.entries[k]
	if !ok {
		return nil
	}

	e, _ := at.Value.(*entry)
	if e.stamp != stamp {
		return nil
	}

	e.last = time.Now()
	x.used.MoveToFront(at)

	return e.facts
}

// store replaces the facts of a file. The longest unused ones go when there is no room.
func (x *Index) store(k key, stamp nofollow.Stamp, f *facts) {
	x.mu.Lock()
	defer x.mu.Unlock()

	if at, ok := x.entries[k]; ok {
		x.remove(at)
	}

	x.entries[k] = x.used.PushFront(&entry{key: k, facts: f, stamp: stamp, last: time.Now()})
	x.cost += f.cost

	for x.cost > cacheLimit {
		x.remove(x.used.Back())
	}

	if x.timer == nil && x.used.Len() > 0 {
		x.timer = time.AfterFunc(idleTime, x.sweep)
	}
}

// remove drops an entry. x.mu is held.
func (x *Index) remove(at *lru.Element) {
	e, _ := x.used.Remove(at).(*entry)
	delete(x.entries, e.key)
	x.cost -= e.facts.cost
}

// sweep drops what nobody used for idleTime. Between two portions others get the mutex.
func (x *Index) sweep() {
	for x.dropUnused() {
	}
}

// dropUnused drops one portion and reports whether there can be more. At the end it arms the timer for the
// next entry.
func (x *Index) dropUnused() bool {
	x.mu.Lock()
	defer x.mu.Unlock()

	for range sweepSize {
		oldest := x.used.Back()
		if oldest == nil {
			x.timer = nil

			return false
		}

		e, _ := oldest.Value.(*entry)
		if left := idleTime - time.Since(e.last); left > 0 {
			x.timer = time.AfterFunc(left, x.sweep)

			return false
		}

		x.remove(oldest)
	}

	return true
}

// Handle implements lens.Server. Its methods can run at the same time.
type Handle struct {
	x       *Index
	git     Git
	root    string
	exclude Exclude

	mu      sync.Mutex        // only for the fields below
	state   *state            // the files of the root, once they are loaded
	more    *state            // state and the last named file that is not in it, nil before one was named
	loading *loading          // the load that runs, nil for none
	own     map[string]*facts // of the files that requests named and that are not in state
	cost    int               // of all facts this handle uses
}

// excluded asks exclude for a file. It comes before every open and every use of cached facts.
func (h *Handle) excluded(ctx context.Context, rel string) bool {
	return h.exclude != nil && h.exclude(ctx, rel)
}

// held returns the facts that the handle has of a file, nil for none.
func (h *Handle) held(rel string) *facts {
	h.mu.Lock()
	defer h.mu.Unlock()

	return h.known(rel)
}

// known is held for a caller that holds h.mu.
func (h *Handle) known(rel string) *facts {
	if h.state != nil {
		if i, ok := h.state.index[rel]; ok {
			return h.state.files[i].facts
		}
	}

	return h.own[rel]
}

// keep adds the facts of one file to those the handle uses. Another request or a load can have been faster:
// then its facts count, so that the handle has one state of a file.
func (h *Handle) keep(rel string, f *facts) (*facts, error) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if first := h.known(rel); first != nil {
		return first, nil
	}

	if h.cost+f.cost > factsLimit {
		return nil, errFacts
	}

	h.own[rel] = f
	h.cost += f.cost

	return f, nil
}

// settle makes s the state of the root for the rest of the handle. A request can have named a file that the load
// had passed, and have found a newer state of it: that one goes, because the lists of s are made of its own
// facts. No answer mixes the two. One before this moment used the facts of the named file alone; one behind it
// uses s, and own only for files that s does not hold.
//
// The loops do not look at the context, so that the state changes as a whole. They are short: each file counts
// fileCost or more, so factsLimit leaves room for 65,536 in own, and a request that needs the root names few.
func (h *Handle) settle(s *state) error {
	h.mu.Lock()
	defer h.mu.Unlock()

	cost := s.cost

	for rel, f := range h.own {
		if _, ok := s.index[rel]; !ok {
			cost += f.cost
		}
	}

	if cost > factsLimit {
		return errFacts
	}

	for rel := range h.own {
		if _, ok := s.index[rel]; ok {
			delete(h.own, rel)
		}
	}

	h.state, h.cost = s, cost

	return nil
}

// relative returns a path of a request relative to the root, for the errors too.
func (h *Handle) relative(name string) (rel string, ok bool) {
	rel, err := filepath.Rel(h.root, name)
	if err != nil {
		return filepath.Base(name), false
	}

	clean, ok := nofollow.Clean(rel)
	if !ok {
		return rel, false
	}

	return clean, true
}
