package lsp_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp/lsptest"
)

// newPool returns a pool of scripted servers; every root gets its own directory.
func newPool(t *testing.T, script map[string]any, mutate func(*lsp.PoolConfig)) (*lsp.Pool, func() string) {
	t.Helper()

	env, _ := lsptest.Script(t, script)

	cfg := lsp.PoolConfig{
		Spec: func(_ lsp.Language, root string) lsp.Spec {
			return lsp.Spec{Bin: fakeServer, Root: root, Env: env, StopGrace: time.Second, Label: "label of " + root}
		},
		Max:              3,
		IdleShutdown:     time.Hour,
		SweepInterval:    10 * time.Millisecond,
		ColdStartTimeout: 10 * time.Second,
	}

	if mutate != nil {
		mutate(&cfg)
	}

	p := lsp.NewPool(cfg)

	t.Cleanup(p.Close)

	return p, func() string { return t.TempDir() }
}

func acquire(t *testing.T, p *lsp.Pool, root string) (*lsp.Lease, bool) {
	t.Helper()

	l, warm, err := p.Acquire(context.Background(), lsp.TypeScript, root)
	if err != nil {
		t.Fatalf("Acquire(%s): %v", root, err)
	}

	return l, warm
}

func TestSecondAcquireOfARootIsWarmAndShared(t *testing.T) {
	p, dir := newPool(t, nil, nil)
	root := dir()

	a, warm := acquire(t, p, root)
	if warm {
		t.Error("first acquire was warm")
	}

	pid := a.PID()
	a.Release()

	b, warm := acquire(t, p, root)
	if !warm || b.PID() != pid || p.Count() != 1 {
		t.Errorf("warm %v, pid %d vs %d, count %d; want a warm reuse of one instance", warm, b.PID(), pid, p.Count())
	}

	b.Release()
}

// Shell files have an index in the daemon and no server: another one would answer nonsense for them.
func TestALanguageWithoutAServerIsRefused(t *testing.T) {
	p, dir := newPool(t, nil, nil)

	for _, lang := range []lsp.Language{lsp.Shell, "", "rust"} {
		l, _, err := p.Acquire(context.Background(), lang, dir())
		if err == nil {
			l.Release()
		}

		if err == nil || p.Starts() != 0 || p.Count() != 0 {
			t.Errorf("%q: %v, %d starts, %d instances; want an error and no server", lang, err, p.Starts(), p.Count())
		}
	}
}

func TestDifferentRootsGetDifferentInstances(t *testing.T) {
	p, dir := newPool(t, nil, nil)

	a, _ := acquire(t, p, dir())
	b, _ := acquire(t, p, dir())

	if a.PID() == b.PID() || p.Count() != 2 {
		t.Errorf("pids %d %d, count %d", a.PID(), b.PID(), p.Count())
	}

	a.Release()
	b.Release()
}

func TestCapEvictsTheLeastRecentlyUsedIdleInstance(t *testing.T) {
	p, dir := newPool(t, nil, func(c *lsp.PoolConfig) { c.Max = 2 })

	r1, r2, r3 := dir(), dir(), dir()

	a, _ := acquire(t, p, r1)
	first := a.Client
	a.Release()

	time.Sleep(5 * time.Millisecond)

	b, _ := acquire(t, p, r2)
	b.Release()

	c, _ := acquire(t, p, r3)
	c.Release()

	if p.Count() != 2 {
		t.Errorf("count = %d, want 2", p.Count())
	}

	select {
	case <-first.Done():
	case <-time.After(5 * time.Second):
		t.Error("the least recently used instance was not stopped")
	}

	if _, warm := acquire2(t, p, r2); !warm {
		t.Error("the more recent instance must have survived")
	}
}

func acquire2(t *testing.T, p *lsp.Pool, root string) (*lsp.Lease, bool) {
	t.Helper()

	l, warm := acquire(t, p, root)
	l.Release()

	return l, warm
}

func TestCapWithAllInstancesLeasedIsBusy(t *testing.T) {
	p, dir := newPool(t, nil, func(c *lsp.PoolConfig) { c.Max = 1 })

	a, _ := acquire(t, p, dir())
	defer a.Release()

	if _, _, err := p.Acquire(context.Background(), lsp.TypeScript, dir()); !errors.Is(err, lsp.ErrBusy) {
		t.Errorf("err = %v, want ErrBusy", err)
	}
}

func TestIdleInstancesAreShutDown(t *testing.T) {
	p, dir := newPool(t, nil, func(c *lsp.PoolConfig) { c.IdleShutdown = 100 * time.Millisecond })

	leased, _ := acquire(t, p, dir())
	idle, _ := acquire(t, p, dir())
	idleClient := idle.Client
	idle.Release()

	select {
	case <-idleClient.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the idle instance was not shut down")
	}

	if p.Count() != 1 {
		t.Errorf("count = %d, want only the leased instance", p.Count())
	}

	select {
	case <-leased.Done():
		t.Error("an instance in use was shut down")
	default:
	}

	leased.Release()
}

func TestColdStartContinuesAfterTheCallerGivesUp(t *testing.T) {
	p, dir := newPool(t, map[string]any{"initDelayMs": 400}, nil)
	root := dir()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	if _, _, err := p.Acquire(ctx, lsp.TypeScript, root); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the caller's deadline", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for p.Ready() != 1 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}

	l, warm := acquire(t, p, root)
	if !warm {
		t.Error("the start that outlived the first caller must serve the next one warm")
	}

	l.Release()
}

func TestConcurrentAcquiresStartOneServer(t *testing.T) {
	p, dir := newPool(t, map[string]any{"initDelayMs": 200}, nil)
	root := dir()

	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		pids = map[int]bool{}
	)

	for range 6 {
		wg.Go(func() {
			l, _, err := p.Acquire(context.Background(), lsp.TypeScript, root)
			if err != nil {
				t.Error(err)

				return
			}

			mu.Lock()
			pids[l.PID()] = true
			mu.Unlock()
			l.Release()
		})
	}

	wg.Wait()

	if len(pids) != 1 || p.Count() != 1 {
		t.Errorf("%d distinct servers, count %d; want 1", len(pids), p.Count())
	}
}

func TestADeadServerIsReplaced(t *testing.T) {
	p, dir := newPool(t, nil, nil)
	root := dir()

	a, _ := acquire(t, p, root)
	pid := a.PID()
	a.Release()

	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}

	<-a.Done()

	b, warm := acquire(t, p, root)
	defer b.Release()

	if warm || b.PID() == pid {
		t.Errorf("warm %v, pid %d (old %d); want a cold start of a new server", warm, b.PID(), pid)
	}
}

func TestFailedStartLeavesNothingBehind(t *testing.T) {
	p, dir := newPool(t, map[string]any{"failInit": true}, nil)

	if _, _, err := p.Acquire(context.Background(), lsp.TypeScript, dir()); err == nil {
		t.Fatal("want the start error")
	}

	if p.Count() != 0 {
		t.Errorf("count = %d after a failed start", p.Count())
	}
}

func TestCloseStopsEverythingAndRefusesNewWork(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	p, dir := newPool(t, map[string]any{"childPidFile": pidFile}, nil)

	a, _ := acquire(t, p, dir())
	a.Release()

	data, err := os.ReadFile(pidFile)
	if err != nil || len(data) == 0 {
		t.Fatalf("no child pid: %v", err)
	}

	p.Close()

	select {
	case <-a.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Close left a server running")
	}

	if p.Count() != 0 {
		t.Errorf("count = %d", p.Count())
	}

	if _, _, err := p.Acquire(context.Background(), lsp.TypeScript, dir()); err == nil {
		t.Error("Acquire after Close succeeded")
	}
}

func TestSnapshotDescribesInstances(t *testing.T) {
	p, dir := newPool(t, nil, nil)
	root := dir()

	l, _ := acquire(t, p, root)
	defer l.Release()

	snap := p.Snapshot()
	if len(snap) != 1 || snap[0].Root != root || snap[0].PID != l.PID() || snap[0].State != "ready" || snap[0].Leases != 1 || snap[0].RSSKB <= 0 || snap[0].LastUse.IsZero() || snap[0].Detail != "label of "+root {
		t.Errorf("snapshot = %+v", snap)
	}
}

// One pass over the processes of the machine measures every instance.
func TestSnapshotMeasuresEveryInstance(t *testing.T) {
	p, dir := newPool(t, nil, nil)

	for range 2 {
		l, _ := acquire(t, p, dir())
		defer l.Release()
	}

	snap := p.Snapshot()
	if len(snap) != 2 || snap[0].RSSKB <= 0 || snap[1].RSSKB <= 0 || snap[0].PID == snap[1].PID {
		t.Errorf("snapshot = %+v, want the memory of two servers", snap)
	}
}

// A root with files of two languages gets a server for each, and each counts towards the cap.
func TestPoolKeepsOneServerPerLanguage(t *testing.T) {
	p, dir := newPool(t, nil, func(c *lsp.PoolConfig) { c.Max = 2 })
	root := dir()

	pids := map[lsp.Language]int{}

	for _, lang := range []lsp.Language{lsp.TypeScript, lsp.Go, lsp.TypeScript} {
		l, warm, err := p.Acquire(context.Background(), lang, root)
		if err != nil {
			t.Fatal(err)
		}

		if old, seen := pids[lang]; seen != warm || (seen && old != l.PID()) {
			t.Errorf("%s: warm %v, pid %d, before %d", lang, warm, l.PID(), old)
		}

		pids[lang] = l.PID()
		l.Release()
	}

	got := p.Snapshot()
	if len(got) != 2 || got[0].Language != lsp.Go || got[1].Language != lsp.TypeScript || pids[lsp.Go] == pids[lsp.TypeScript] {
		t.Errorf("snapshot %+v, pids %v", got, pids)
	}
}

// A language server may start children, `go run` for example is only the parent of gopls: the memory of an instance is that of its group.
func TestSnapshotCountsTheMemoryOfChildren(t *testing.T) {
	alone, dir := newPool(t, nil, nil)
	l, _ := acquire(t, alone, dir())

	defer l.Release()

	parent, dir := newPool(t, map[string]any{"childPidFile": filepath.Join(t.TempDir(), "pid")}, nil)
	lp, _ := acquire(t, parent, dir())

	defer lp.Release()

	// The child is a `sleep`. The snapshot may see it right after exec, before its pages are mapped,
	// and the server's own size may still move by a few pages: read both until the sum shows the child.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		data, err := os.ReadFile(fmt.Sprintf("/proc/%d/statm", lp.PID()))
		if err != nil {
			t.Fatal(err)
		}

		var size, own int
		if _, err := fmt.Sscan(string(data), &size, &own); err != nil {
			t.Fatal(err)
		}

		ownKB := own * os.Getpagesize() / 1024

		got := parent.Snapshot()[0].RSSKB
		if got >= ownKB+500 {
			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("instance with a child = %d KB, the server alone %d KB (without a child %d KB)", got, ownKB, alone.Snapshot()[0].RSSKB)
		}
	}
}

// The caller that started a server holds it from the start: under a full pool another caller must
// not clear it away between the end of the start and the first use.
func TestStarterKeepsItsServerUnderAFullPool(t *testing.T) {
	p, dir := newPool(t, map[string]any{"initDelayMs": 30}, func(c *lsp.PoolConfig) { c.Max = 1 })

	for range 5 {
		root, other := dir(), dir()
		started := make(chan error, 1)
		release := make(chan struct{})

		go func() {
			l, _, err := p.Acquire(context.Background(), lsp.TypeScript, root)
			started <- err

			if err == nil {
				<-release
				l.Release()
			}
		}()

		// The others begin once the server of root is in the pool, starting.
		waitUntil(t, func() bool {
			return slices.ContainsFunc(p.Snapshot(), func(i lsp.Info) bool { return i.Root == root })
		})

		var (
			wg   sync.WaitGroup
			stop = make(chan struct{})
		)

		for range 4 {
			wg.Go(func() {
				for {
					select {
					case <-stop:
						return
					default:
					}

					if l, _, err := p.Acquire(context.Background(), lsp.TypeScript, other); err == nil {
						l.Release()
					}
				}
			})
		}

		err := <-started

		close(stop)
		wg.Wait()
		close(release)

		if err != nil {
			t.Fatalf("the caller that started the server: %v", err)
		}

		// The next round starts with an empty pool again.
		waitUntil(t, func() bool {
			l, _, err := p.Acquire(context.Background(), lsp.TypeScript, dir())
			if err == nil {
				l.Release()
			}

			return err == nil
		})
	}
}

// A broken frame ends the connection and leaves the process: such a server answers nothing any more.
func TestServerWithABrokenConnectionIsReplaced(t *testing.T) {
	p, dir := newPool(t, map[string]any{"garbageOn": "textDocument/documentSymbol"}, nil)
	root := dir()
	file := filepath.Join(root, "a.ts")

	if err := os.WriteFile(file, []byte("export const x = 1;\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	a, _ := acquire(t, p, root)
	pid := a.PID()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if _, err := a.DocumentSymbols(ctx, file); err == nil {
		t.Fatal("a broken frame must fail the request")
	}

	a.Release()

	b, warm := acquire(t, p, root)
	defer b.Release()

	if warm || b.PID() == pid {
		t.Errorf("warm %v, pid %d (old %d); want a new server", warm, b.PID(), pid)
	}

	waitUntil(t, func() bool { return syscall.Kill(pid, 0) != nil })
}
