package egress

import (
	"context"
	"log"
	"slices"
	"sync"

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

	if blocked != nil {
		entry.Verdict, entry.Check = "blocked", blocked.Check
		if err := g.writeAudit(entry); err != nil {
			log.Printf("egress: audit of a blocked call: %v", err)
		}

		return blocked
	}

	entry.Verdict = "allowed"
	if err := g.writeAudit(entry); err != nil {
		log.Printf("egress: audit: %v", err)

		return &Blocked{Check: "audit", Reason: "the egress audit could not be written"}
	}

	return nil
}

const (
	// maxShared bounds the texts of one shared run, and with it the single scans after a finding.
	maxShared = 8
	// maxSharedBytes bounds the gitleaks input of a shared run, separators included. gitleaks reads
	// stdin in chunks of about 100,000 bytes and misses a secret that lies across the end of a chunk.
	// A shared run stays inside one chunk, so that sharing never moves a secret onto such a cut.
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
		go g.runScans()
	}

	select {
	case blocked := <-job.done:
		return blocked
	case <-ctx.Done():
		return &Blocked{Check: "secrets", Reason: "gitleaks did not finish in time"}
	}
}

// runScans empties the queue. A run has no caller's context, because one caller that gives up must
// not fail the others; scanSecrets applies its own limit.
func (g *Gate) runScans() {
	for jobs := g.scans.next(); jobs != nil; jobs = g.scans.next() {
		if len(jobs) == 1 {
			jobs[0].done <- g.scanSecrets(context.Background(), jobs[0].text, nil)

			continue
		}

		blocked := g.scanSecrets(context.Background(), "", sharedFiles(jobs))
		if blocked != nil && blocked.Reason == reasonSecret {
			g.scanEach(jobs)

			continue
		}

		for _, job := range jobs {
			job.done <- blocked
		}
	}
}

// scanEach scans every text of a shared run with a finding alone, so that a secret in one request
// blocks no other.
func (g *Gate) scanEach(jobs []*scanJob) {
	var wg sync.WaitGroup

	for _, job := range jobs {
		wg.Add(1)

		go func() {
			defer wg.Done()

			job.done <- g.scanSecrets(job.ctx, job.text, nil)
		}()
	}

	wg.Wait()
}

// sharedFiles are the texts of a shared run as gitleaksInput takes them.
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

	// What gitleaksInput writes: a newline after the empty text, then each text with its gap and a newline.
	n, size := 0, 1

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
