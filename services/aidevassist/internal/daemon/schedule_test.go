package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/sched"
)

func TestAcquireLensChargesTheWaitToTheTimeout(t *testing.T) {
	g := sched.New(1)
	hold, _ := g.Acquire(context.Background(), "x")

	go func() {
		time.Sleep(80 * time.Millisecond)
		hold()
	}()

	rel, waited, left, err := acquireLens(context.Background(), g, "a", time.Second)
	if err != nil {
		t.Fatal(err)
	}

	defer rel()

	if waited < 60*time.Millisecond || left > time.Second-waited+5*time.Millisecond || left <= 0 {
		t.Errorf("waited %v, left %v: the wait must come off the lens timeout", waited, left)
	}
}

func TestAcquireLensGivesUpAtTheTimeout(t *testing.T) {
	g := sched.New(1)
	hold, _ := g.Acquire(context.Background(), "x")

	defer hold()

	start := time.Now()
	_, waited, _, err := acquireLens(context.Background(), g, "a", 50*time.Millisecond)

	if err == nil || time.Since(start) > time.Second || waited < 40*time.Millisecond {
		t.Errorf("err %v after %v (waited %v), want a timeout near 50 ms", err, time.Since(start), waited)
	}
}
