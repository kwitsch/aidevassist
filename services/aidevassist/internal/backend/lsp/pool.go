package lsp

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ErrBusy means the cap is reached and every instance is in use.
var ErrBusy = errors.New("all language server instances are in use")

// ErrClosed means the pool was shut down.
var ErrClosed = errors.New("language server pool is closed")

// PoolConfig configures a Pool.
type PoolConfig struct {
	// Spec returns the server process of a language for a root.
	Spec func(lang Language, root string) Spec
	// Max caps the instances of the pool.
	Max int
	// IdleShutdown stops an instance that nobody used for this long.
	IdleShutdown time.Duration
	// SweepInterval is how often idle instances are looked for. Default: IdleShutdown/4, at most 10 s.
	SweepInterval time.Duration
	// ColdStartTimeout bounds a server start, independent of the caller that triggered it.
	ColdStartTimeout time.Duration
}

// Info describes one instance.
type Info struct {
	Language Language
	Root     string
	PID      int
	State    string // "starting" or "ready"
	Leases   int
	LastUse  time.Time
	// RSSKB sums the resident set of the server's process group: the server and its children. Pages
	// they share count for each.
	RSSKB  int
	Detail string
}

// key identifies an instance: a root with files of several languages has several servers.
type key struct {
	lang Language
	root string
}

type entry struct {
	key
	ready   chan struct{} // closed when the start finished
	client  *Client
	err     error
	leases  int
	lastUse time.Time
}

// Pool keeps one server per language and root, shared by all sessions.
type Pool struct {
	cfg PoolConfig

	mu      sync.Mutex
	entries map[key]*entry
	starts  int
	closed  bool
	stop    chan struct{}
	wg      sync.WaitGroup
}

// NewPool returns a pool and starts its idle sweeper.
func NewPool(cfg PoolConfig) *Pool {
	if cfg.SweepInterval <= 0 {
		cfg.SweepInterval = min(max(cfg.IdleShutdown/4, 10*time.Millisecond), 10*time.Second)
	}

	if cfg.ColdStartTimeout <= 0 {
		cfg.ColdStartTimeout = time.Minute
	}

	p := &Pool{cfg: cfg, entries: map[key]*entry{}, stop: make(chan struct{})}

	p.wg.Add(1)

	go p.sweeper()

	return p
}

// Lease is a server in use. Release it when done; the server stays in the pool.
type Lease struct {
	*Client
	once    sync.Once
	release func()
}

// Release gives the server back.
func (l *Lease) Release() { l.once.Do(l.release) }

// Acquire returns the server of a language for a root and whether it was already running. A server that is not
// running is started; the start continues in the background if ctx ends first, so that a later call
// finds it ready. A language that Languages does not list has no server.
func (p *Pool) Acquire(ctx context.Context, lang Language, root string) (*Lease, bool, error) {
	if !slices.Contains(Languages(), lang) {
		return nil, false, fmt.Errorf("no language server reads %q files", lang)
	}

	warm := true
	k := key{lang, root}

	for {
		p.mu.Lock()

		if p.closed {
			p.mu.Unlock()

			return nil, false, ErrClosed
		}

		e, ok := p.entries[k]
		if ok && e.client != nil && e.client.dead() {
			// The server died, or its connection did: replace it.
			delete(p.entries, k)
			p.mu.Unlock()
			e.client.Stop() //nolint:contextcheck // clearing away a dead server is the pool's cleanup, not a part of this request

			warm = false

			continue
		}

		if !ok {
			victim, err := p.makeRoom()
			if err != nil {
				p.mu.Unlock()

				return nil, false, err
			}

			// The caller that starts the server holds a lease from the beginning. Without it the entry is
			// idle between the end of the start and this caller's first look, and makeRoom of another
			// caller would clear the new server away under a full pool.
			e = &entry{key: k, ready: make(chan struct{}), leases: 1, lastUse: time.Now()}
			p.entries[k] = e
			p.starts++
			p.wg.Add(1)

			go p.start(e) //nolint:contextcheck,gosec // the start goes on when ctx ends, so that a later call finds the server ready

			p.mu.Unlock()

			if victim != nil {
				victim.Stop() //nolint:contextcheck // the victim has left the pool and must end whatever becomes of this request
			}

			if err := p.wait(ctx, e); err != nil {
				p.release(e)

				return nil, false, err
			}

			return p.lease(e), false, nil
		}

		select {
		case <-e.ready:
			if e.err != nil {
				err := e.err
				p.mu.Unlock()

				return nil, false, err
			}

			e.leases++
			e.lastUse = time.Now()
			p.mu.Unlock()

			return p.lease(e), warm, nil
		default:
			p.mu.Unlock()

			warm = false

			if err := p.wait(ctx, e); err != nil {
				return nil, false, err
			}
		}
	}
}

// wait blocks until e is started or ctx ends. A nil error means: look again.
func (p *Pool) wait(ctx context.Context, e *entry) error {
	select {
	case <-e.ready:
		// e.err is written before ready is closed.
		return e.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *Pool) lease(e *entry) *Lease {
	return &Lease{Client: e.client, release: func() { p.release(e) }}
}

func (p *Pool) release(e *entry) {
	p.mu.Lock()
	e.leases--
	e.lastUse = time.Now()
	p.mu.Unlock()
}

// makeRoom removes the least recently used idle instance if the cap is reached and returns it, to be
// stopped outside the lock. p.mu is held.
func (p *Pool) makeRoom() (*Client, error) {
	if len(p.entries) < p.cfg.Max {
		return nil, nil
	}

	var victim *entry

	for _, e := range p.entries {
		if e.leases == 0 && e.client != nil && (victim == nil || e.lastUse.Before(victim.lastUse)) {
			victim = e
		}
	}

	if victim == nil {
		return nil, ErrBusy
	}

	delete(p.entries, victim.key)

	return victim.client, nil
}

// start launches the server of e. It does not depend on any caller's context.
func (p *Pool) start(e *entry) {
	defer p.wg.Done()

	ctx, cancel := context.WithTimeout(context.Background(), p.cfg.ColdStartTimeout)
	defer cancel()

	c, err := Start(ctx, p.cfg.Spec(e.lang, e.root))

	p.mu.Lock()
	defer p.mu.Unlock()

	if err != nil || p.closed {
		if err == nil {
			c.Stop()

			err = ErrClosed
		}

		e.err = err
		delete(p.entries, e.key)
		close(e.ready)

		if !errors.Is(err, ErrClosed) {
			log.Printf("%s language server for %s: %v", e.lang, e.root, err)
		}

		return
	}

	e.client, e.lastUse = c, time.Now()
	close(e.ready)
}

func (p *Pool) sweeper() {
	defer p.wg.Done()

	t := time.NewTicker(p.cfg.SweepInterval)
	defer t.Stop()

	for {
		select {
		case <-p.stop:
			return
		case <-t.C:
			p.sweep(time.Now())
		}
	}
}

func (p *Pool) sweep(now time.Time) {
	var stale []*Client

	p.mu.Lock()

	for k, e := range p.entries {
		if e.client == nil || e.leases > 0 {
			continue
		}

		if !e.client.dead() && now.Sub(e.lastUse) < p.cfg.IdleShutdown {
			continue
		}

		delete(p.entries, k)

		stale = append(stale, e.client)
	}

	p.mu.Unlock()

	for _, c := range stale {
		c.Stop()
	}
}

// Count is the number of instances, running or starting. The daemon does not exit while it is above zero.
func (p *Pool) Count() int {
	p.mu.Lock()
	defer p.mu.Unlock()

	return len(p.entries)
}

// Ready is the number of instances that finished starting.
func (p *Pool) Ready() int {
	p.mu.Lock()
	defer p.mu.Unlock()

	n := 0

	for _, e := range p.entries {
		if e.client != nil {
			n++
		}
	}

	return n
}

// Starts counts the servers started so far, failed starts included.
func (p *Pool) Starts() int {
	p.mu.Lock()
	defer p.mu.Unlock()

	return p.starts
}

// Snapshot describes the instances, ordered by root and language.
func (p *Pool) Snapshot() []Info {
	p.mu.Lock()

	out := make([]Info, 0, len(p.entries))
	rss := map[int]int{}

	for _, e := range p.entries {
		info := Info{Language: e.lang, Root: e.root, State: "starting", Leases: e.leases, LastUse: e.lastUse}
		if e.client != nil {
			info.State, info.PID, info.Detail = "ready", e.client.PID(), e.client.spec.Label
			rss[info.PID] = 0
		}

		out = append(out, info)
	}

	p.mu.Unlock()

	// Outside the lock: the walk over the processes of the machine must not hold up an Acquire.
	if len(rss) > 0 {
		groupRSSKB(rss)
	}

	for i := range out {
		out[i].RSSKB = rss[out[i].PID]
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Root != out[j].Root {
			return out[i].Root < out[j].Root
		}

		return out[i].Language < out[j].Language
	})

	return out
}

// groupRSSKB adds, to each process group that is a key of sums, the resident set sizes of its
// processes, in one pass over /proc.
func groupRSSKB(sums map[int]int) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return
	}

	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}

		// A process that ends in between has no group.
		if g, err := syscall.Getpgid(pid); err == nil {
			if _, wanted := sums[g]; wanted {
				sums[g] += RSSKB(pid)
			}
		}
	}
}

// RSSKB reads the resident set size of a process from /proc, 0 if unknown.
func RSSKB(pid int) int {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/statm", pid))
	if err != nil {
		return 0
	}

	fields := strings.Fields(string(data))
	if len(fields) < 2 {
		return 0
	}

	pages, _ := strconv.Atoi(fields[1])

	return pages * os.Getpagesize() / 1024
}

// Close stops every instance and the sweeper. Starts in progress are stopped when they finish.
func (p *Pool) Close() {
	p.mu.Lock()

	if p.closed {
		p.mu.Unlock()

		return
	}

	p.closed = true
	close(p.stop)

	var all []*Client

	for k, e := range p.entries {
		if e.client != nil {
			all = append(all, e.client)

			delete(p.entries, k)
		}
	}

	p.mu.Unlock()

	var wg sync.WaitGroup

	for _, c := range all {
		wg.Go(c.Stop)
	}

	wg.Wait()
	p.wg.Wait()
}
