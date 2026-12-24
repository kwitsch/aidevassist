package daemon

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/loop"
)

const (
	// handBackKeep is how long a handed-back run_task task is refused.
	handBackKeep = 30 * time.Minute
	// handBackMax bounds the remembered digests; the oldest leaves first.
	handBackMax = 256
)

// handBackID is the digest of what a session did or was told; nothing of it is kept in clear.
type handBackID [sha256.Size]byte

// handBacks is a bounded set of digests in memory, each with a time window. One instance holds which
// run_task tasks went back to their session, a second one the trust notes already shown.
type handBacks struct {
	mu   sync.Mutex
	keep time.Duration
	at   map[handBackID]time.Time
	now  func() time.Time
}

// newHandBacks returns an empty set whose entries last for keep.
func newHandBacks(keep time.Duration) *handBacks {
	return &handBacks{keep: keep, at: map[handBackID]time.Time{}, now: time.Now}
}

// seen reports whether id was remembered less than h.keep ago.
func (h *handBacks) seen(id handBackID) bool {
	h.mu.Lock()
	defer h.mu.Unlock()

	return h.fresh(id)
}

// add remembers id from now on.
func (h *handBacks) add(id handBackID) {
	h.mu.Lock()
	defer h.mu.Unlock()

	h.insert(id)
}

// reserve remembers id from now on unless it is remembered already, and reports whether it did: of
// two callers at once only one reserves. A refused reserve leaves the window as it is.
func (h *handBacks) reserve(id handBackID) bool {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.fresh(id) {
		return false
	}

	h.insert(id)

	return true
}

// forget drops id, for a reserve that led to nothing.
func (h *handBacks) forget(id handBackID) {
	h.mu.Lock()
	defer h.mu.Unlock()

	delete(h.at, id)
}

// first reports whether id is new, and in the same step remembers it from now on. Asking again
// therefore extends the window.
func (h *handBacks) first(id handBackID) bool {
	h.mu.Lock()
	defer h.mu.Unlock()

	known := h.fresh(id)
	h.insert(id)

	return !known
}

// fresh reports whether id is stored and younger than h.keep. h.mu must be held.
func (h *handBacks) fresh(id handBackID) bool {
	at, ok := h.at[id]

	return ok && h.now().Sub(at) < h.keep
}

// insert stores id with the current time. It drops the expired entries and, when id is not stored
// and the set holds handBackMax, the oldest one. h.mu must be held.
func (h *handBacks) insert(id handBackID) {
	now := h.now()

	var (
		oldest   handBackID
		oldestAt time.Time
	)

	for other, at := range h.at {
		switch {
		case now.Sub(at) >= h.keep:
			delete(h.at, other)
		case oldestAt.IsZero() || at.Before(oldestAt):
			oldest, oldestAt = other, at
		}
	}

	if _, stored := h.at[id]; !stored && len(h.at) >= handBackMax {
		delete(h.at, oldest)
	}

	h.at[id] = now
}

// sessionPID stands for the session only when the session has no id: 0 when it has one.
func sessionPID(scope api.Scope) int {
	if scope.SessionID != "" {
		return 0
	}

	return scope.PID
}

// digest is the SHA-256 over the length-prefixed fields.
func digest(fields ...string) handBackID {
	h := sha256.New()
	// Length prefixes keep the fields apart, as in the decision cache key.
	for _, s := range fields {
		fmt.Fprintf(h, "%d:%s", len(s), s)
	}

	var id handBackID

	h.Sum(id[:0])

	return id
}

// handBackKey is the digest of a run_task call. ok is false for any other loop call
// (req.Subagent false) and for a scope that names neither a session nor a process.
func handBackKey(scope api.Scope, commonDir string, req loop.Request) (id handBackID, ok bool) {
	pid := sessionPID(scope)
	if !req.Subagent || (scope.SessionID == "" && pid <= 0) {
		return handBackID{}, false
	}

	files := slices.Clone(req.Files)
	slices.Sort(files)

	return digest(append([]string{scope.SessionID, strconv.Itoa(pid), commonDir, req.Prompt}, slices.Compact(files)...)...), true
}
