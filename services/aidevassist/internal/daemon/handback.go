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
	// handBackMax bounds the remembered tasks; the oldest leaves first.
	handBackMax = 256
)

// handBackID is the digest of a session's task; nothing of the task itself is kept.
type handBackID [sha256.Size]byte

// handBacks remembers in memory which run_task tasks went back to their session.
type handBacks struct {
	mu  sync.Mutex
	at  map[handBackID]time.Time
	now func() time.Time
}

func newHandBacks() *handBacks {
	return &handBacks{at: map[handBackID]time.Time{}, now: time.Now}
}

// seen reports whether id was handed back less than handBackKeep ago.
func (h *handBacks) seen(id handBackID) bool {
	h.mu.Lock()
	defer h.mu.Unlock()

	at, ok := h.at[id]

	return ok && h.now().Sub(at) < handBackKeep
}

// add remembers id from now on. It drops the expired entries and, at handBackMax, the oldest one.
func (h *handBacks) add(id handBackID) {
	h.mu.Lock()
	defer h.mu.Unlock()

	now := h.now()

	var (
		oldest   handBackID
		oldestAt time.Time
	)

	for other, at := range h.at {
		switch {
		case now.Sub(at) >= handBackKeep:
			delete(h.at, other)
		case oldestAt.IsZero() || at.Before(oldestAt):
			oldest, oldestAt = other, at
		}
	}

	if len(h.at) >= handBackMax {
		delete(h.at, oldest)
	}

	h.at[id] = now
}

// handBackKey is the digest of a run_task call. ok is false for any other loop call
// (req.Subagent false) and for a scope that names neither a session nor a process.
func handBackKey(scope api.Scope, commonDir string, req loop.Request) (id handBackID, ok bool) {
	// The process stands for the session only when the session has no id.
	pid := 0
	if scope.SessionID == "" {
		pid = scope.PID
	}

	if !req.Subagent || (scope.SessionID == "" && pid <= 0) {
		return handBackID{}, false
	}

	files := slices.Clone(req.Files)
	slices.Sort(files)

	h := sha256.New()
	// Length prefixes keep the fields apart, as in the decision cache key.
	for _, s := range append([]string{scope.SessionID, strconv.Itoa(pid), commonDir, req.Prompt}, slices.Compact(files)...) {
		fmt.Fprintf(h, "%d:%s", len(s), s)
	}

	h.Sum(id[:0])

	return id, true
}
