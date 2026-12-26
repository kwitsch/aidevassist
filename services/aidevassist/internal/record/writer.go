package record

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/obs"
)

const (
	maxQueued      = 64
	maxQueuedBytes = 32 << 20
	// minSegment is the least size limit of a segment; a tenth of the directory's limit is the usual one.
	minSegment = 1 << 20
	stampForm  = "20060102T150405Z"
)

// Reasons of a record without content.
const (
	withheldSecret = "secret"
	withheldFailed = "scan_failed"
)

var segmentForm = regexp.MustCompile(`^calls-([0-9]{8}T[0-9]{6}Z)-([0-9]+)\.jsonl$`)

// IsSegment reports whether name is the file name of a segment.
func IsSegment(name string) bool { return segmentForm.MatchString(name) }

// Limits bound the directory.
type Limits struct {
	MaxBytes int64
	Keep     time.Duration
}

// ScanFunc looks for secrets in text. nil clears it, an error matching ErrSecret is a finding, any
// other error a failed scan.
type ScanFunc func(ctx context.Context, text string) error

// ErrSecret is wrapped by a ScanFunc for a finding.
var ErrSecret = errors.New("the record holds a secret")

// Writer writes records to the segments of one directory. One goroutine does all the work, so that
// no caller waits for a scan or a file.
type Writer struct {
	dir    string
	now    func() time.Time
	wake   chan struct{}
	done   chan struct{}
	ctx    context.Context
	cancel context.CancelFunc

	mu          sync.Mutex
	limits      Limits
	scan        ScanFunc
	configured  bool // the goroutine has yet to apply the limits
	queue       []*job
	queuedBytes int64
	closed      bool // no further records
	stopped     bool // the time is up: write nothing more
	busy        bool // the goroutine works on something
	committed   bool // and that is no record that Close may still drop
	seq         int64
	dropped     int64 // since the last log line
	lastLog     time.Time

	// appendLine appends one line to a segment; tests make it fail as on a full disk.
	appendLine func(path string, line []byte) error

	// The current segment and the counter of segments; only the goroutine uses them.
	path  string
	day   string
	size  int64
	count int
}

// NewWriter returns a writer for dir. The directory is made with the first record.
func NewWriter(dir string) *Writer { return newWriter(dir, time.Now) }

func newWriter(dir string, now func() time.Time) *Writer {
	ctx, cancel := context.WithCancel(context.Background())
	w := &Writer{dir: dir, now: now, wake: make(chan struct{}, 1), done: make(chan struct{}), ctx: ctx, cancel: cancel, appendLine: appendLine}

	go w.run()

	return w
}

func appendLine(path string, line []byte) error { return obs.Open(path).Write(json.RawMessage(line)) }

func (w *Writer) signal() {
	select {
	case w.wake <- struct{}{}:
	default: // the goroutine has a signal to read
	}
}

// Configure stores the settings for the records that are taken from the queue from now on, and has
// the goroutine apply the limits to the directory. It waits for nothing.
func (w *Writer) Configure(limits Limits, scan ScanFunc) {
	w.mu.Lock()
	w.limits, w.scan, w.configured = limits, scan, true
	w.mu.Unlock()

	w.signal()
}

// Submit ends the call c, which may be nil, and queues its record. It never blocks: a full queue
// drops the record.
func (w *Writer) Submit(e Entry, c *Call) {
	if c == nil {
		c = NewCall()
	}

	j, ok := c.finish(e)
	if !ok {
		return
	}

	w.mu.Lock()

	w.seq++
	j.entry.Seq = w.seq

	late := w.closed

	switch {
	case late:
	case len(w.queue) >= maxQueued || w.queuedBytes+j.size > maxQueuedBytes:
		w.dropped++
	default:
		w.queue = append(w.queue, j)
		w.queuedBytes += j.size
	}

	w.mu.Unlock()

	if late {
		// Nothing counts drops any more.
		log.Print("debug records: 1 records dropped")

		return
	}

	w.signal()
}

// Close takes no further records and writes the queued ones until ctx is done; the rest is dropped.
func (w *Writer) Close(ctx context.Context) {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()

	w.signal()

	select {
	case <-w.done:
	case <-ctx.Done():
	}

	w.mu.Lock()

	w.stopped = true
	w.dropped += int64(len(w.queue))
	w.queue, w.queuedBytes = nil, 0

	if w.busy && !w.committed {
		w.dropped++
	}

	dropped := w.dropped
	w.dropped = 0
	w.mu.Unlock()

	w.cancel()
	w.signal()

	if dropped > 0 {
		log.Printf("debug records: %d records dropped", dropped)
	}
}

// task is one piece of work: a record, or without one the retention.
type task struct {
	job    *job
	limits Limits
	scan   ScanFunc
}

func (w *Writer) run() {
	defer close(w.done)

	for {
		t, ok := w.next()
		if !ok {
			return
		}

		w.handle(t)
	}
}

// next waits for the next task. It reads the settings together with the record.
func (w *Writer) next() (task, bool) {
	for {
		w.reportDropped()

		w.mu.Lock()

		t, work := task{limits: w.limits, scan: w.scan}, true

		switch {
		case w.stopped:
			w.mu.Unlock()

			return task{}, false
		case w.configured:
			w.configured = false
		case len(w.queue) > 0:
			t.job, w.queue[0] = w.queue[0], nil
			w.queue = w.queue[1:]
			w.queuedBytes -= t.job.size
		case w.closed:
			w.mu.Unlock()

			return task{}, false
		default:
			work = false
		}

		w.busy, w.committed = work, t.job == nil
		w.mu.Unlock()

		if work {
			return t, true
		}

		<-w.wake
	}
}

// reportDropped logs the number of dropped records, at most once a minute.
func (w *Writer) reportDropped() {
	w.mu.Lock()

	n, now := w.dropped, w.now()
	if n == 0 || (!w.lastLog.IsZero() && now.Sub(w.lastLog) < time.Minute) {
		w.mu.Unlock()

		return
	}

	w.dropped, w.lastLog = 0, now
	w.mu.Unlock()

	log.Printf("debug records: %d records dropped", n)
}

func (w *Writer) handle(t task) {
	defer func() {
		r := recover()

		w.mu.Lock()

		if r != nil && t.job != nil && !w.stopped {
			w.dropped++
		}

		w.busy = false
		w.mu.Unlock()

		if r != nil {
			// The value of the panic can quote the record.
			log.Printf("debug records: panic of type %T", r)
		}
	}()

	if t.job == nil {
		w.prune(t.limits)

		return
	}

	withheld := w.check(t)
	if !w.commit() {
		return
	}

	line, err := t.job.encode(withheld)
	if err != nil {
		log.Print("debug records: a record could not be encoded")

		return
	}

	w.write(line, t.limits)
}

// check scans the record and returns the reason to withhold its content.
func (w *Writer) check(t task) string {
	if t.job.unscanned || t.scan == nil {
		return withheldFailed
	}

	text, ok := t.job.scanText()
	if !ok {
		log.Print("debug records: the decoded form of a record is too large, its content is withheld")

		return withheldFailed
	}

	err := t.scan(w.ctx, text)

	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrSecret):
		return withheldSecret
	default:
		log.Print("debug records: the secret scan failed, the content of a record is withheld")

		return withheldFailed
	}
}

// commit reports whether the scanned record may still be written: Close has counted it as dropped
// when its time was up during the scan.
func (w *Writer) commit() bool {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.committed = !w.stopped

	return w.committed
}

func (w *Writer) write(line []byte, limits Limits) {
	now := w.now().UTC()

	if day := now.Format(time.DateOnly); w.path == "" || day != w.day || w.size >= max(limits.MaxBytes/10, minSegment) {
		w.prune(limits)

		w.count++
		w.path = filepath.Join(w.dir, "calls-"+now.Format(stampForm)+"-"+strconv.Itoa(w.count)+".jsonl")
		w.day, w.size = day, 0
	}

	if err := w.appendLine(w.path, line); err != nil {
		log.Printf("debug records: %v", err)

		// The segment may end in a fragment now: the next record must not be glued to it.
		removeEmpty(w.path)
		w.path = ""

		return
	}

	w.size += int64(len(line)) + 1
}

// removeEmpty removes the segment at path, a name that write made, if a failed append left it empty:
// on a full disk the file is made and the write fails, and the size rule of prune would keep it.
func removeEmpty(path string) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != 0 {
		return
	}

	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("debug records: %v", err)
	}
}

// prune removes the segments older than limits.Keep, then the oldest ones until the rest holds at
// most limits.MaxBytes. The age is that of the name. Other files stay.
func (w *Writer) prune(limits Limits) {
	entries, err := os.ReadDir(w.dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("debug records: %v", err)
		}

		return
	}

	type segment struct {
		name string
		at   time.Time
		n    int
		size int64
	}

	var (
		found []segment
		total int64
	)

	for _, e := range entries {
		m := segmentForm.FindStringSubmatch(e.Name())
		if m == nil || !e.Type().IsRegular() {
			continue
		}

		at, timeErr := time.Parse(stampForm, m[1])
		n, numErr := strconv.Atoi(m[2])
		info, infoErr := e.Info()

		// A name that is no time, or a file that is gone.
		if errors.Join(timeErr, numErr, infoErr) != nil {
			continue
		}

		found = append(found, segment{e.Name(), at, n, info.Size()})
		total += info.Size()
	}

	slices.SortFunc(found, func(a, b segment) int { return cmp.Or(a.at.Compare(b.at), cmp.Compare(a.n, b.n)) })

	for _, s := range found {
		expired := limits.Keep > 0 && w.now().Sub(s.at) > limits.Keep
		if !expired && (limits.MaxBytes <= 0 || total <= limits.MaxBytes) {
			return
		}

		path := filepath.Join(w.dir, s.name)
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Printf("debug records: %v", err)

			continue
		}

		total -= s.size

		if path == w.path {
			w.path = ""
		}
	}
}
