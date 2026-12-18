// Package sched limits concurrent work and serves waiting requests round-robin per connection, so
// that one busy session cannot starve the others.
package sched

import (
	"context"
	"sync"
)

// Sched hands out a fixed number of slots. Waiters are served one per connection in turn.
type Sched struct {
	mu      sync.Mutex
	free    int
	waiters map[any][]*waiter
	ring    []any // keys with waiters, in arrival order
	next    int
}

type waiter struct {
	ready   chan struct{}
	granted bool
}

// New returns a scheduler with n slots.
func New(n int) *Sched {
	return &Sched{free: n, waiters: map[any][]*waiter{}}
}

// Acquire waits for a slot on behalf of key. The returned release is idempotent.
func (s *Sched) Acquire(ctx context.Context, key any) (func(), error) {
	s.mu.Lock()

	if s.free > 0 && len(s.ring) == 0 {
		s.free--
		s.mu.Unlock()

		return s.releaser(), nil
	}

	w := &waiter{ready: make(chan struct{})}
	if len(s.waiters[key]) == 0 {
		s.ring = append(s.ring, key)
	}

	s.waiters[key] = append(s.waiters[key], w)
	s.mu.Unlock()

	select {
	case <-w.ready:
		return s.releaser(), nil
	case <-ctx.Done():
		s.mu.Lock()
		defer s.mu.Unlock()

		if w.granted {
			s.give()
		} else {
			s.drop(key, w)
		}

		return nil, ctx.Err()
	}
}

func (s *Sched) releaser() func() {
	var once sync.Once

	return func() {
		once.Do(func() {
			s.mu.Lock()
			s.give()
			s.mu.Unlock()
		})
	}
}

// give passes a slot to the next waiting connection, or frees it. The caller holds mu.
func (s *Sched) give() {
	if len(s.ring) == 0 {
		s.free++

		return
	}

	if s.next >= len(s.ring) {
		s.next = 0
	}

	key := s.ring[s.next]
	q := s.waiters[key]
	w := q[0]
	w.granted = true
	close(w.ready)

	if len(q) == 1 {
		s.removeKey(key, s.next)
	} else {
		s.waiters[key] = q[1:]
		s.next++
	}
}

func (s *Sched) drop(key any, w *waiter) {
	q := s.waiters[key]

	for i, x := range q {
		if x != w {
			continue
		}

		q = append(q[:i:i], q[i+1:]...)

		if len(q) == 0 {
			for j, k := range s.ring {
				if k == key {
					s.removeKey(key, j)

					break
				}
			}
		} else {
			s.waiters[key] = q
		}

		return
	}
}

func (s *Sched) removeKey(key any, at int) {
	delete(s.waiters, key)
	s.ring = append(s.ring[:at], s.ring[at+1:]...)

	if s.next > at {
		s.next--
	}
}

// Waiting is the number of queued requests.
func (s *Sched) Waiting() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	n := 0
	for _, q := range s.waiters {
		n += len(q)
	}

	return n
}

func (s *Sched) queuedFor(key any) int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return len(s.waiters[key])
}

// Keyed limits the concurrent holders per key.
type Keyed struct {
	n    int
	mu   sync.Mutex
	sems map[any]*keySem
}

type keySem struct {
	ch   chan struct{}
	refs int
}

// NewKeyed returns a limiter that lets n holders of one key run at once.
func NewKeyed(n int) *Keyed {
	return &Keyed{n: n, sems: map[any]*keySem{}}
}

// Acquire waits for one of key's slots.
func (k *Keyed) Acquire(ctx context.Context, key any) (func(), error) {
	k.mu.Lock()

	ks := k.sems[key]
	if ks == nil {
		ks = &keySem{ch: make(chan struct{}, k.n)}
		k.sems[key] = ks
	}

	ks.refs++
	k.mu.Unlock()

	leave := func() {
		k.mu.Lock()
		defer k.mu.Unlock()

		if ks.refs--; ks.refs == 0 {
			delete(k.sems, key)
		}
	}

	select {
	case ks.ch <- struct{}{}:
	case <-ctx.Done():
		leave()

		return nil, ctx.Err()
	}

	var once sync.Once

	return func() {
		once.Do(func() {
			<-ks.ch
			leave()
		})
	}, nil
}

// Len is the number of keys with a holder or a waiter.
func (k *Keyed) Len() int {
	k.mu.Lock()
	defer k.mu.Unlock()

	return len(k.sems)
}
