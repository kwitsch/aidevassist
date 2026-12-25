package record

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// clock is a settable time.
type clock struct{ atomic.Int64 }

func newClock() *clock {
	c := &clock{}
	c.Store(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC).UnixNano())

	return c
}

func (c *clock) now() time.Time { return time.Unix(0, c.Load()) }

func (c *clock) add(d time.Duration) { c.Add(int64(d)) }

func clean(context.Context, string) error { return nil }

var month = Limits{MaxBytes: 100 << 20, Keep: 30 * 24 * time.Hour}

func closeWriter(w *Writer) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	w.Close(ctx)
}

// open returns a writer on a directory that does not exist yet.
func open(t *testing.T, now func() time.Time) *Writer {
	t.Helper()

	w := newWriter(filepath.Join(t.TempDir(), "debug"), now)
	t.Cleanup(func() { closeWriter(w) })

	return w
}

// settle waits until the writer has nothing to do.
func settle(t *testing.T, w *Writer) {
	t.Helper()

	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		w.mu.Lock()
		idle := len(w.queue) == 0 && !w.busy && !w.configured
		w.mu.Unlock()

		if idle {
			return
		}

		if time.Now().After(deadline) {
			t.Fatal("the writer does not come to rest")
		}
	}
}

func segments(t *testing.T, dir string) []string {
	t.Helper()

	paths, err := filepath.Glob(filepath.Join(dir, "calls-*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}

	return paths
}

// stored returns the records of dir and the whole text.
func stored(t *testing.T, dir string) ([]map[string]any, string) {
	t.Helper()

	var (
		out  []map[string]any
		text strings.Builder
	)

	for _, path := range segments(t, dir) {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		text.Write(raw)
	}

	for line := range strings.Lines(text.String()) {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("line %.100q: %v", line, err)
		}

		out = append(out, m)
	}

	return out, text.String()
}

func call(request string) Entry { return Entry{Tool: "gate", Request: json.RawMessage(request)} }

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()

	var buf bytes.Buffer

	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	return &buf
}

func TestRecordsAreWrittenWithPrivateModes(t *testing.T) {
	w := open(t, newClock().now)
	w.Configure(month, clean)

	settle(t, w)

	if _, err := os.Stat(w.dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Configure made the directory: %v", err)
	}

	w.Submit(call(`{"a":1}`), nil)
	w.Submit(call(`{"a":2}`), nil)
	closeWriter(w)

	got, _ := stored(t, w.dir)
	if len(got) != 2 || got[0]["seq"] != 1.0 || got[1]["seq"] != 2.0 || got[0]["v"] != 1.0 {
		t.Fatalf("records = %v", got)
	}

	paths := segments(t, w.dir)
	if len(paths) != 1 || filepath.Base(paths[0]) != "calls-20261225T120000Z-1.jsonl" || !IsSegment(filepath.Base(paths[0])) {
		t.Fatalf("segments = %v", paths)
	}

	dir, _ := os.Stat(w.dir)
	file, _ := os.Stat(paths[0])

	if dir.Mode().Perm() != 0o700 || file.Mode().Perm() != 0o600 {
		t.Errorf("modes %v and %v, want 0700 and 0600", dir.Mode(), file.Mode())
	}
}

func TestSegmentsEndBySizeAndByDay(t *testing.T) {
	c := newClock()
	w := open(t, c.now)
	w.Configure(Limits{MaxBytes: 5 << 20, Keep: month.Keep}, clean) // a tenth is below the least segment, 1 MB

	big := string(manyStrings(t, 15))
	for range 3 {
		w.Submit(call(big), nil)
		settle(t, w)
	}

	if n := len(segments(t, w.dir)); n != 2 {
		t.Fatalf("%d segments after three records of 900 kB, want 2", n)
	}

	c.add(24 * time.Hour)
	w.Submit(call(`{}`), nil)
	settle(t, w)

	if n := len(segments(t, w.dir)); n != 3 {
		t.Errorf("%d segments on the next day, want 3", n)
	}
}

func TestTheDirectoryStaysBelowItsLimit(t *testing.T) {
	w := open(t, newClock().now)
	w.Configure(Limits{MaxBytes: 3 << 20, Keep: month.Keep}, clean)

	big := string(manyStrings(t, 15))
	for range 12 {
		w.Submit(call(big), nil)
		settle(t, w)
	}

	var total int64

	for _, path := range segments(t, w.dir) {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}

		total += info.Size()
	}

	// One segment ends with the record that reaches 1 MB, so it holds less than 2 MB.
	if total > 5<<20 {
		t.Errorf("%d bytes, want at most 3 MB and one segment", total)
	}
}

func TestRetentionRemovesOldSegmentsOnly(t *testing.T) {
	w := open(t, newClock().now)

	if err := os.MkdirAll(w.dir, 0o700); err != nil {
		t.Fatal(err)
	}

	for name, size := range map[string]int{
		"calls-20261101T000000Z-1.jsonl": 10, // older than 30 days
		"calls-20261220T000000Z-1.jsonl": 600,
		"calls-20261221T000000Z-2.jsonl": 600,
		"notes.txt":                      5000,
		"calls-20200101.jsonl":           5000,
	} {
		if err := os.WriteFile(filepath.Join(w.dir, name), make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	left := func() string {
		entries, err := os.ReadDir(w.dir)
		if err != nil {
			t.Fatal(err)
		}

		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}

		return strings.Join(names, " ")
	}

	w.Configure(month, nil)
	settle(t, w)

	if got := left(); got != "calls-20200101.jsonl calls-20261220T000000Z-1.jsonl calls-20261221T000000Z-2.jsonl notes.txt" {
		t.Errorf("after the age rule: %s", got)
	}

	w.Configure(Limits{MaxBytes: 1000, Keep: month.Keep}, nil)
	settle(t, w)

	if got := left(); got != "calls-20200101.jsonl calls-20261221T000000Z-2.jsonl notes.txt" {
		t.Errorf("after the size rule: %s", got)
	}
}

// hanging is a scan that waits for release or for its context.
func hanging() (scan ScanFunc, started chan struct{}, release func()) {
	started = make(chan struct{}, 100)
	open := make(chan struct{})

	return func(ctx context.Context, _ string) error {
		started <- struct{}{}

		select {
		case <-open:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}, started, func() { close(open) }
}

func TestAFullQueueDropsWithoutBlocking(t *testing.T) {
	logged := captureLog(t)
	scan, started, release := hanging()
	w := open(t, newClock().now)
	w.Configure(month, scan)
	w.Submit(call(`{"n":0}`), nil)
	<-started

	begin := time.Now()

	for i := range maxQueued + 3 {
		w.Submit(call(fmt.Sprintf(`{"n":%d}`, i+1)), nil)
	}

	if took := time.Since(begin); took > time.Second {
		t.Errorf("Submit blocked for %v", took)
	}

	release()
	closeWriter(w)

	if got, _ := stored(t, w.dir); len(got) != maxQueued+1 {
		t.Errorf("%d records, want %d", len(got), maxQueued+1)
	}

	if text := logged.String(); !strings.Contains(text, "3 records dropped") {
		t.Errorf("log = %q", text)
	}
}

func TestTheQueueIsBoundedInBytes(t *testing.T) {
	scan, started, release := hanging()
	w := open(t, newClock().now)
	w.Configure(month, scan)
	w.Submit(call(`0`), nil)
	<-started

	big := `"` + strings.Repeat("a", 15<<20) + `"`
	for range 3 {
		w.Submit(call(big), nil)
	}

	release()
	closeWriter(w)

	if got, _ := stored(t, w.dir); len(got) != 3 {
		t.Errorf("%d records, want the first and two of 15 MB", len(got))
	}
}

// likeGitleaks finds the secret only next to its key.
func likeGitleaks(_ context.Context, text string) error {
	if regexp.MustCompile(`(?m)api_key"?: ?"?TOPSECRETVALUE`).MatchString(text) {
		return fmt.Errorf("%w: rule 1", ErrSecret)
	}

	return nil
}

// secret is what the test scans look for.
const secret = "TOPSECRETVALUE"

func holdsSecret(_ context.Context, text string) error {
	if strings.Contains(text, secret) {
		return ErrSecret
	}

	return nil
}

func TestAFindingOrAFailedScanWithholdsTheContent(t *testing.T) {
	long := strings.Repeat("a", maxValue-5) + secret
	padded := strings.TrimSuffix(string(manyStrings(t, 20)), "}") + `,"last":"` + secret + `"}`

	for name, c := range map[string]struct {
		scan  ScanFunc
		entry Entry
		guard string
		want  any
	}{
		"clean":                   {holdsSecret, call(`{"a":"b"}`), "", nil},
		"secret":                  {holdsSecret, call(`{"a":"` + secret + `"}`), "", "secret"},
		"across the value cut":    {holdsSecret, call(`{"a":"` + long + `"}`), "", "secret"},
		"behind the record cut":   {holdsSecret, call(padded), "", "secret"},
		"guarded text":            {holdsSecret, call(`{}`), "diff " + secret, "secret"},
		"only with its key":       {likeGitleaks, call(`{"api\u005fkey":"` + secret + `"}`), "", "secret"},
		"in a JSON string":        {likeGitleaks, call(`{"stdout":"{\"api_key\" : \"` + secret + `\"}"}`), "", "secret"},
		"first duplicate member":  {likeGitleaks, call(`{"api\u005fkey":"` + secret + `","api_key":"x"}`), "", "secret"},
		"failed scan":             {func(context.Context, string) error { return errors.New("no gitleaks") }, call(`{"a":"` + secret + `"}`), "", "scan_failed"},
		"no scan":                 {nil, call(`{"a":"` + secret + `"}`), "", "scan_failed"},
		"guarded text over 16 MB": {clean, call(`{}`), secret + strings.Repeat("g", MaxCaptured), "scan_failed"},
		"secret as tool name":     {holdsSecret, Entry{Tool: secret, Rejected: true, Session: "ghp_" + strings.Repeat("a", 36), Request: json.RawMessage(`{"tool":"` + secret + `"}`)}, "", "secret"},
	} {
		t.Run(name, func(t *testing.T) {
			captureLog(t)

			w := open(t, newClock().now)
			w.Configure(month, c.scan)

			cl := NewCall()
			if c.guard != "" {
				Guard(WithCall(context.Background(), cl), c.guard)
			}

			w.Submit(c.entry, cl)
			closeWriter(w)

			got, text := stored(t, w.dir)
			if len(got) != 1 || got[0]["withheld"] != c.want || got[0]["seq"] != 1.0 {
				t.Fatalf("records = %.300s", text)
			}

			if strings.Contains(text, "TOPS") || strings.Contains(text, "ghp_") {
				t.Errorf("a part of the secret is in the file: %.300s", text)
			}

			if (got[0]["request"] == nil) != (c.want != nil) {
				t.Errorf("request = %v", got[0]["request"])
			}
		})
	}
}

func TestAPanicDropsOneRecord(t *testing.T) {
	logged := captureLog(t)
	w := open(t, newClock().now)
	w.Configure(month, func(_ context.Context, text string) error {
		if strings.Contains(text, "boom") {
			panic("boom with content")
		}

		return nil
	})
	w.Submit(call(`"boom"`), nil)
	w.Submit(call(`"fine"`), nil)
	closeWriter(w)

	if got, _ := stored(t, w.dir); len(got) != 1 || got[0]["request"] != "fine" {
		t.Errorf("records = %v", got)
	}

	if strings.Contains(logged.String(), "content") {
		t.Errorf("the log quotes the panic: %s", logged)
	}
}

func TestAnUnwritableDirectoryNeverBlocksSubmit(t *testing.T) {
	captureLog(t)

	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	w := newWriter(filepath.Join(file, "debug"), newClock().now)
	w.Configure(month, clean)

	begin := time.Now()

	for range 10 {
		w.Submit(call(`{}`), nil)
	}

	closeWriter(w)

	if took := time.Since(begin); took > 5*time.Second {
		t.Errorf("took %v", took)
	}
}

func TestCloseWithAHangingScanDropsWhatIsLeft(t *testing.T) {
	logged := captureLog(t)
	scan, started, _ := hanging()
	w := open(t, newClock().now)
	w.Configure(month, scan)

	for range 3 {
		w.Submit(call(`{}`), nil)
	}

	<-started

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	begin := time.Now()
	w.Close(ctx)

	if took := time.Since(begin); took > 2*time.Second {
		t.Errorf("Close took %v", took)
	}

	<-w.done

	if got, _ := stored(t, w.dir); len(got) != 0 {
		t.Errorf("unscanned records were written: %v", got)
	}

	if !strings.Contains(logged.String(), "3 records dropped") {
		t.Errorf("log = %q", logged)
	}
}

func TestConfigureReturnsDuringAHangingScan(t *testing.T) {
	scan, started, release := hanging()
	w := open(t, newClock().now)
	w.Configure(month, scan)
	w.Submit(call(`"old"`), nil)
	<-started
	w.Submit(call(`"new"`), nil)

	begin := time.Now()
	w.Configure(month, clean)
	w.Configure(month, func(context.Context, string) error { return ErrSecret })

	if took := time.Since(begin); took > time.Second {
		t.Errorf("Configure waited %v", took)
	}

	release()
	closeWriter(w)

	if got, _ := stored(t, w.dir); len(got) != 2 || got[0]["withheld"] != nil || got[1]["withheld"] != "secret" {
		t.Errorf("records = %v, want the queued one processed with the last settings", got)
	}
}

func TestDroppedRecordsAreLoggedOnceAMinute(t *testing.T) {
	logged := captureLog(t)
	c := newClock()
	w := &Writer{now: c.now}

	for range 3 {
		w.dropped++
		w.reportDropped()
	}

	if n := strings.Count(logged.String(), "dropped"); n != 1 {
		t.Errorf("%d log lines within a minute, want 1", n)
	}

	c.add(time.Minute)
	w.reportDropped()

	if !strings.Contains(logged.String(), "2 records dropped") {
		t.Errorf("log = %q", logged)
	}
}

// A segment grows to a tenth of the directory's limit, here 2 MB.
func TestASegmentEndsAtATenthOfTheLimit(t *testing.T) {
	w := open(t, newClock().now)
	w.Configure(Limits{MaxBytes: 20 << 20, Keep: month.Keep}, clean)

	big := string(manyStrings(t, 15)) // 900 kB
	for i, want := range []int{1, 1, 1, 2} {
		w.Submit(call(big), nil)
		settle(t, w)

		if n := len(segments(t, w.dir)); n != want {
			t.Fatalf("%d segments after record %d, want %d", n, i+1, want)
		}
	}
}

func TestAFailedAppendStartsANewSegment(t *testing.T) {
	captureLog(t)

	w := open(t, newClock().now)
	w.Configure(month, clean)
	w.Submit(call(`1`), nil)
	settle(t, w)

	// A directory in place of the segment makes the append fail, for root too.
	first := segments(t, w.dir)[0]
	if err := errors.Join(os.Remove(first), os.Mkdir(first, 0o700)); err != nil {
		t.Fatal(err)
	}

	w.Submit(call(`2`), nil)
	settle(t, w)
	w.Submit(call(`3`), nil)
	closeWriter(w)

	paths := segments(t, w.dir)
	if len(paths) != 2 {
		t.Fatalf("segments = %v, want a second one", paths)
	}

	if raw, err := os.ReadFile(paths[1]); err != nil || !strings.Contains(string(raw), `"request":3`) {
		t.Errorf("%s: %q, %v", paths[1], raw, err)
	}
}

func TestSubmitAfterCloseIsLogged(t *testing.T) {
	logged := captureLog(t)
	w := open(t, newClock().now)
	w.Configure(month, clean)
	closeWriter(w)
	w.Submit(call(`"content"`), nil)

	if text := logged.String(); !strings.Contains(text, "1 records dropped") || strings.Contains(text, "content") {
		t.Errorf("log = %q", text)
	}
}

// On a full disk the file of a segment is made and the write fails.
func TestFailedAppendsLeaveNoEmptySegment(t *testing.T) {
	captureLog(t)

	var written string // what reaches the file before the failure

	w := open(t, newClock().now)
	w.appendLine = func(path string, _ []byte) error {
		err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(written), 0o600))

		return errors.Join(err, errors.New("no space left on device"))
	}
	w.Configure(month, clean)

	for range 3 {
		w.Submit(call(`{}`), nil)
		settle(t, w)
	}

	if paths := segments(t, w.dir); len(paths) != 0 {
		t.Errorf("segments = %v, want none", paths)
	}

	written = `{"v":1,`
	w.Submit(call(`{}`), nil)
	settle(t, w)

	written = ""
	w.Submit(call(`{}`), nil)
	settle(t, w)

	paths := segments(t, w.dir)
	if len(paths) != 1 {
		t.Fatalf("segments = %v, want the one with content", paths)
	}

	if raw, err := os.ReadFile(paths[0]); err != nil || string(raw) != `{"v":1,` {
		t.Errorf("%s: %q, %v", paths[0], raw, err)
	}
}
