package advise

import (
	"sync"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

// keep is how long a session's counter and an answer for a repeated call are remembered.
const keep = 24 * time.Hour

// Sessions counts the consults of every session. It lives as long as the daemon: after an idle exit
// the counters start again.
type Sessions struct {
	mu      sync.Mutex
	calls   map[any]*counter
	answers map[string]answer
	now     func() time.Time
}

type counter struct {
	n    int
	busy bool
	used time.Time
}

type answer struct {
	out api.AdviseOutput
	at  time.Time
}

// NewSessions returns empty counters.
func NewSessions() *Sessions {
	return &Sessions{calls: map[any]*counter{}, answers: map[string]answer{}, now: time.Now}
}

// begin takes one of limit consults of a session and marks the session busy.
func (s *Sessions) begin(key any, limit int) (left int, busy, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.forget()

	c := s.calls[key]
	if c == nil {
		c = &counter{}
		s.calls[key] = c
	}

	c.used = s.now()

	switch {
	case c.busy:
		return max(limit-c.n, 0), true, false
	case c.n >= limit:
		return 0, false, false
	}

	c.n++
	c.busy = true

	return limit - c.n, false, true
}

func (s *Sessions) end(key any) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if c := s.calls[key]; c != nil {
		c.busy = false
	}
}

func (s *Sessions) left(key any, limit int) int {
	s.mu.Lock()
	defer s.mu.Unlock()

	if c := s.calls[key]; c != nil {
		return max(limit-c.n, 0)
	}

	return limit
}

// Store keeps the finished answer for a repeated call with the same tool use id: Claude Code may
// send a pending read-only call again after its connection dropped.
func (s *Sessions) Store(id string, out api.AdviseOutput) {
	if id == "" {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.answers[id] = answer{out, s.now()}
}

func (s *Sessions) stored(id string) (api.AdviseOutput, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	a, ok := s.answers[id]

	return a.out, ok && id != ""
}

// forget drops what is older than keep. s.mu is held.
func (s *Sessions) forget() {
	limit := s.now().Add(-keep)

	for k, c := range s.calls {
		if !c.busy && c.used.Before(limit) {
			delete(s.calls, k)
		}
	}

	for id, a := range s.answers {
		if a.at.Before(limit) {
			delete(s.answers, id)
		}
	}
}
