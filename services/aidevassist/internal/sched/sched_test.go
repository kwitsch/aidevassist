package sched

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestFairRoundRobin(t *testing.T) {
	s := New(1)

	hold, err := s.Acquire(context.Background(), "x")
	if err != nil {
		t.Fatal(err)
	}

	var (
		mu    sync.Mutex
		order []string
		wg    sync.WaitGroup
	)

	// Conn a queues three requests before conn b queues one: b must not wait behind all of a's.
	enqueue := func(key string) {
		wg.Go(func() {
			rel, err := s.Acquire(context.Background(), key)
			if err != nil {
				t.Error(err)

				return
			}

			mu.Lock()
			order = append(order, key)
			mu.Unlock()
			rel()
		})

		waitQueued(t, s, key)
	}

	enqueue("a")
	enqueue("a")
	enqueue("a")
	enqueue("b")

	hold()
	wg.Wait()

	if got := order[0] + order[1]; got != "ab" && got != "ba" {
		t.Fatalf("b starved behind a: order %v", order)
	}
}

// queuedFor is the number of requests of key that wait for a slot.
func (s *Sched) queuedFor(key any) int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return len(s.waiters[key])
}

// keys is the number of keys with a holder or a waiter.
func (k *Keyed) keys() int {
	k.mu.Lock()
	defer k.mu.Unlock()

	return len(k.sems)
}

func waitQueued(t *testing.T, s *Sched, key string) {
	t.Helper()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if s.queuedFor(key) > 0 {
			time.Sleep(5 * time.Millisecond)

			return
		}

		time.Sleep(time.Millisecond)
	}

	t.Fatal("request never queued")
}

func TestAcquireHonorsContext(t *testing.T) {
	s := New(1)

	rel, _ := s.Acquire(context.Background(), "a")
	defer rel()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	if _, err := s.Acquire(ctx, "b"); err == nil {
		t.Fatal("want a context error")
	}

	if s.Waiting() != 0 {
		t.Fatalf("cancelled waiter still queued: %d", s.Waiting())
	}

	rel()

	rel2, err := s.Acquire(context.Background(), "c")
	if err != nil {
		t.Fatalf("slot lost after a cancelled waiter: %v", err)
	}

	rel2()
}

func TestReleaseIsIdempotent(t *testing.T) {
	s := New(1)
	rel, _ := s.Acquire(context.Background(), "a")
	rel()
	rel()

	r1, _ := s.Acquire(context.Background(), "a")
	defer r1()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	if _, err := s.Acquire(ctx, "a"); err == nil {
		t.Fatal("double release freed a second slot")
	}
}

func TestKeyedLimit(t *testing.T) {
	k := NewKeyed(2)

	r1, _ := k.Acquire(context.Background(), "a")
	r2, _ := k.Acquire(context.Background(), "a")

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	if _, err := k.Acquire(ctx, "a"); err == nil {
		t.Fatal("third call of one connection ran")
	}

	// Another connection is not affected.
	r3, err := k.Acquire(context.Background(), "b")
	if err != nil {
		t.Fatal(err)
	}

	r3()
	r1()
	r2()

	if k.keys() != 0 {
		t.Fatalf("idle keys kept: %d", k.keys())
	}
}
