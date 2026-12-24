package egress

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

type callerKey struct{}

type caller struct{ tool, repo string }

// WithCaller records the tool and the repository of a call for the audit line of CheckText.
func WithCaller(ctx context.Context, tool, repo string) context.Context {
	return context.WithValue(ctx, callerKey{}, caller{tool: tool, repo: repo})
}

// CheckText checks a text bound for a remote decision endpoint: the inline allow marker, then
// secrets. It returns nil or a *Blocked and writes one audit line either way. ctx limits the wait.
// ScanSecrets does not apply: egress.gitleaks governs the generative loops, decide.egress the
// decisions.
func (g *Gate) CheckText(ctx context.Context, text string) error {
	by, _ := ctx.Value(callerKey{}).(caller)
	// Every decide.* key is strict, so the source is always the daemon.
	entry := auditEntry{Tool: by.tool, Repo: by.repo, Model: g.Model, Bytes: len(text), Source: api.SourceDaemon}

	blocked := g.checkMarker(text, nil)
	if blocked == nil {
		blocked = g.scanShared(ctx, text)
	}

	// A nil *Blocked must not become a non-nil error.
	if blocked = g.conclude(entry, blocked); blocked != nil {
		return blocked
	}

	return nil
}

const (
	// maxShared bounds the texts of one shared run, and with it the single scans after a finding.
	maxShared = 8
	// maxSharedBytes bounds the gitleaks input of one run, prefix and separators included. gitleaks
	// asks its stdin for 100,000 bytes at a time, ends the chunk at the first blank line behind what
	// one read returned (after 25,000 more bytes at the latest) and misses a secret that lies across
	// the end of a chunk. Only a read that returns the whole input keeps a run inside one chunk, so
	// runGitleaks hands gitleaks a regular file, never a pipe. Then sharing never moves a secret onto
	// such a cut; a larger input is scanned in windows of this size.
	maxSharedBytes = 90_000
	// textGap keeps the end of one text and the start of the next from matching one rule together.
	textGap = "\n\n\n\n\n\n\n\n"
)

// scanJob is one text that waits for its result.
type scanJob struct {
	ctx  context.Context
	text string
	done chan *Blocked // buffered (1): a job that gave up blocks nobody
}

// scanQueue holds the texts that arrive while gitleaks runs; one runner at a time empties it.
type scanQueue struct {
	mu      sync.Mutex
	running bool
	waiting []*scanJob
}

// scanShared scans text for secrets. An idle queue starts at once; texts that wait for a running
// scan share the next run when they are small. ctx limits the wait.
func (g *Gate) scanShared(ctx context.Context, text string) *Blocked {
	job := &scanJob{ctx: ctx, text: text, done: make(chan *Blocked, 1)}

	g.scans.mu.Lock()
	g.scans.waiting = append(g.scans.waiting, job)
	idle := !g.scans.running
	g.scans.running = true
	g.scans.mu.Unlock()

	if idle {
		go g.runScans() //nolint:contextcheck // the runner serves every caller's texts; runContext ends a run when all its callers gave up
	}

	select {
	case blocked := <-job.done:
		return blocked
	case <-ctx.Done():
		return &Blocked{Check: "secrets", Reason: "gitleaks did not finish in time"}
	}
}

// runScans empties the queue. A run stops only when every caller of it has given up, because one
// that gives up must not fail the others; scanSecrets applies its own limit.
func (g *Gate) runScans() {
	for jobs := g.scans.next(); jobs != nil; jobs = g.scans.next() {
		g.runScan(jobs)
	}
}

// runScan scans the texts of one run and hands every job its result.
func (g *Gate) runScan(jobs []*scanJob) {
	ctx, release := runContext(jobs)
	defer release()

	if len(jobs) == 1 {
		jobs[0].done <- g.scanSecrets(ctx, jobs[0].text, nil)

		return
	}

	blocked := g.scanSecrets(ctx, "", sharedFiles(jobs))
	if blocked != nil && blocked.Reason == reasonSecret {
		g.scanEach(jobs)

		return
	}

	for _, job := range jobs {
		job.done <- blocked
	}
}

// runContext is canceled once the contexts of all jobs are done. The returned func releases it.
func runContext(jobs []*scanJob) (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.Background())

	var left atomic.Int64

	left.Store(int64(len(jobs)))

	stops := make([]func() bool, len(jobs))
	for i, job := range jobs {
		stops[i] = context.AfterFunc(job.ctx, func() {
			if left.Add(-1) == 0 {
				cancel()
			}
		})
	}

	return ctx, func() {
		for _, stop := range stops {
			stop()
		}

		cancel()
	}
}

// scanEach scans every text of a shared run with a finding alone, so that a secret in one request
// blocks no other.
func (g *Gate) scanEach(jobs []*scanJob) {
	var wg sync.WaitGroup

	for _, job := range jobs {
		wg.Go(func() {
			job.done <- g.scanSecrets(job.ctx, job.text, nil)
		})
	}

	wg.Wait()
}

// sharedFiles are the texts of a shared run as gitleaksBody takes them.
func sharedFiles(jobs []*scanJob) []File {
	files := make([]File, len(jobs))
	for i, job := range jobs {
		files[i] = File{Data: []byte(job.text + textGap)}
	}

	return files
}

// next takes the texts of the next run in their order: the first one always, the following ones
// while the run stays within maxShared and maxSharedBytes. Jobs that gave up are dropped. It
// returns nil and marks the queue idle when nothing is left.
func (q *scanQueue) next() []*scanJob {
	q.mu.Lock()
	defer q.mu.Unlock()

	q.waiting = slices.DeleteFunc(q.waiting, func(job *scanJob) bool { return job.ctx.Err() != nil })

	// What gitleaks reads: the prefix, then gitleaksBody, that is a newline after the empty text and
	// each text with its gap and a newline.
	n, size := 0, len(gitleaksPrefix)+1

	for n < len(q.waiting) && n < maxShared {
		size += len(q.waiting[n].text) + len(textGap) + 1
		if n > 0 && size > maxSharedBytes {
			break
		}

		n++
	}

	if n == 0 {
		q.running, q.waiting = false, nil

		return nil
	}

	jobs := slices.Clone(q.waiting[:n])
	q.waiting = slices.Delete(q.waiting, 0, n)

	return jobs
}
