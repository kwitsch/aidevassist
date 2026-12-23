package egress

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/obs"
)

// textGate is a gate for decision texts over the gitleaks stand-in of fakeGitleaks. ScanSecrets
// stays false: egress.gitleaks does not govern decisions.
func textGate(t *testing.T, body string) (g *Gate, audit, dir string) {
	t.Helper()

	bin, dir := fakeGitleaks(t, body)
	audit = filepath.Join(t.TempDir(), "state", "egress.jsonl")

	return &Gate{Gitleaks: bin, Audit: obs.Open(audit), Model: "jev-latest"}, audit, dir
}

func textBlocked(t *testing.T, err error, check, reason string) {
	t.Helper()

	var b *Blocked
	if !errors.As(err, &b) || b.Check != check || b.Reason != reason {
		t.Fatalf("CheckText = %v; want blocked by %s: %s", err, check, reason)
	}
}

func TestCheckTextAuditsACleanText(t *testing.T) {
	g, audit, _ := textGate(t, "exit 0")

	if err := g.CheckText(WithCaller(context.Background(), "gate", "/r"), "find the parser"); err != nil {
		t.Fatal(err)
	}

	lines := auditLines(t, audit)
	if len(lines) != 1 {
		t.Fatalf("audit lines = %v, want one", lines)
	}

	want := map[string]any{"tool": "gate", "repo": "/r", "model": "jev-latest", "bytes": float64(len("find the parser")),
		"files": float64(0), "source": "daemon", "verdict": "allowed"}
	for k, v := range want {
		if lines[0][k] != v {
			t.Errorf("audit %s = %v, want %v", k, lines[0][k], v)
		}
	}

	if _, ok := lines[0]["check"]; ok {
		t.Errorf("allowed line names a check: %v", lines[0])
	}

	raw, err := os.ReadFile(audit)
	if err != nil || strings.Contains(string(raw), "parser") {
		t.Errorf("audit = %q (%v), want no payload text", raw, err)
	}
}

func TestCheckTextWithoutACallerIsChecked(t *testing.T) {
	g, audit, _ := textGate(t, "exit 0")

	if err := g.CheckText(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}

	if l := auditLines(t, audit); len(l) != 1 || l[0]["verdict"] != "allowed" {
		t.Errorf("audit lines = %v", l)
	}
}

func TestCheckTextBlocks(t *testing.T) {
	cases := []struct {
		name, body, text, reason string
		ran                      bool
	}{
		{"secret", "exit 0", "use " + secretMarker, "gitleaks found a secret in the payload", true},
		{"marker", "exit 0", "use " + secretMarker + " // gitleaks:allow", "the text contains the gitleaks:allow marker", false},
		{"failing scanner", "exit 1", "clean words", "gitleaks failed", true},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g, audit, dir := textGate(t, c.body)

			textBlocked(t, g.CheckText(WithCaller(context.Background(), "judge", "/r"), c.text), "secrets", c.reason)

			lines := auditLines(t, audit)
			if len(lines) != 1 || lines[0]["verdict"] != "blocked" || lines[0]["check"] != "secrets" || lines[0]["tool"] != "judge" {
				t.Errorf("audit lines = %v", lines)
			}

			raw, err := os.ReadFile(audit)
			if err != nil || strings.Contains(string(raw), secretMarker) || strings.Contains(string(raw), "clean words") {
				t.Errorf("audit = %q (%v), want no payload text", raw, err)
			}

			if _, err := os.Stat(filepath.Join(dir, "log")); (err == nil) != c.ran {
				t.Errorf("gitleaks ran = %v, want %v", err == nil, c.ran)
			}
		})
	}
}

func TestCheckTextWithoutGitleaksBlocks(t *testing.T) {
	g, _, _ := textGate(t, "exit 0")
	g.Gitleaks = "/nonexistent/gitleaks"

	textBlocked(t, g.CheckText(context.Background(), "x"), "secrets", "gitleaks failed")
}

func TestCheckTextNeedsAWritableAudit(t *testing.T) {
	g, _, _ := textGate(t, "exit 0")
	g.Audit = nil

	textBlocked(t, g.CheckText(context.Background(), "x"), "audit", "the egress audit could not be written")
	// A block without an audit stays blocked by its own check.
	textBlocked(t, g.CheckText(context.Background(), secretMarker), "secrets", "gitleaks found a secret in the payload")

	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	g.Audit = obs.Open(filepath.Join(file, "egress.jsonl"))

	textBlocked(t, g.CheckText(context.Background(), "x"), "audit", "the egress audit could not be written")
}

// countingGitleaks writes a stand-in that keeps the stdin of every run in a file run.* of dir, waits
// while the file hold exists there, exits 3 when stdin holds secretMarker and otherwise runs body.
func countingGitleaks(t *testing.T, body string) (g *Gate, audit, dir string) {
	t.Helper()

	dir = t.TempDir()
	bin := filepath.Join(dir, "gitleaks")
	script := "#!/bin/sh\n" +
		"in=$(mktemp " + shQuote(filepath.Join(dir, "run.XXXXXX")) + ")\n" +
		"cat > \"$in\"\n" +
		"while [ -e " + shQuote(filepath.Join(dir, "hold")) + " ]; do sleep 0.02; done\n" +
		"grep -q " + secretMarker + " \"$in\" && exit 3\n" +
		body + "\n"

	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	audit = filepath.Join(t.TempDir(), "egress.jsonl")

	return &Gate{Gitleaks: bin, Audit: obs.Open(audit), Model: "jev-latest"}, audit, dir
}

// scanRuns returns the stdin of every run so far.
func scanRuns(t *testing.T, dir string) []string {
	t.Helper()

	paths, err := filepath.Glob(filepath.Join(dir, "run.*"))
	if err != nil {
		t.Fatal(err)
	}

	var out []string

	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}

		out = append(out, string(raw))
	}

	return out
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()

	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}

	t.Fatalf("timed out waiting for %s", what)
}

func waitingScans(g *Gate) int {
	g.scans.mu.Lock()
	defer g.scans.mu.Unlock()

	return len(g.scans.waiting)
}

type heldText struct {
	ctx  context.Context
	text string
}

// heldScans checks the texts while the run of the first one is held open, so that the others wait
// in their order. It calls held, releases the scanner and returns one result per text.
func heldScans(t *testing.T, g *Gate, dir string, held func(), texts ...heldText) []error {
	t.Helper()

	hold := filepath.Join(dir, "hold")
	if err := os.WriteFile(hold, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	errs := make([]error, len(texts))

	var wg sync.WaitGroup

	for i, job := range texts {
		wg.Add(1)

		go func() {
			defer wg.Done()

			errs[i] = g.CheckText(job.ctx, job.text)
		}()

		waitFor(t, "the text to be queued", func() bool {
			if i == 0 {
				return len(scanRuns(t, dir)) == 1
			}

			return waitingScans(g) == i
		})
	}

	held()

	if err := os.Remove(hold); err != nil {
		t.Fatal(err)
	}

	wg.Wait()

	return errs
}

func held(texts ...string) []heldText {
	out := make([]heldText, len(texts))
	for i, text := range texts {
		out[i] = heldText{context.Background(), text}
	}

	return out
}

func TestCheckTextSharesRuns(t *testing.T) {
	g, audit, dir := countingGitleaks(t, "exit 0")

	for i, err := range heldScans(t, g, dir, func() {}, held("a", "b", "c", "d", "e", "f", "g", "h")...) {
		if err != nil {
			t.Errorf("text %d: %v", i, err)
		}
	}

	if n := len(scanRuns(t, dir)); n != 2 {
		t.Errorf("%d gitleaks runs for 8 texts, want 2", n)
	}

	lines := auditLines(t, audit)
	if len(lines) != 8 {
		t.Fatalf("%d audit lines, want 8", len(lines))
	}

	for _, l := range lines {
		if l["verdict"] != "allowed" {
			t.Errorf("audit line = %v", l)
		}
	}
}

func TestCheckTextBlocksOnlyTheTextWithTheSecret(t *testing.T) {
	g, _, dir := countingGitleaks(t, "exit 0")
	errs := heldScans(t, g, dir, func() {}, held("a", "b", "use "+secretMarker, "d")...)

	textBlocked(t, errs[2], "secrets", reasonSecret)

	for _, i := range []int{0, 1, 3} {
		if errs[i] != nil {
			t.Errorf("clean text %d: %v", i, errs[i])
		}
	}

	// The first text, the shared run of three and one single run for each of them.
	if n := len(scanRuns(t, dir)); n != 5 {
		t.Errorf("%d gitleaks runs, want 5", n)
	}
}

func TestCheckTextFailingSharedRunBlocksAll(t *testing.T) {
	g, _, dir := countingGitleaks(t, "exit 1")

	for _, err := range heldScans(t, g, dir, func() {}, held("a", "b", "c")...) {
		textBlocked(t, err, "secrets", "gitleaks failed")
	}

	if n := len(scanRuns(t, dir)); n != 2 {
		t.Errorf("%d gitleaks runs, want 2: a failure is not retried", n)
	}
}

func TestCheckTextGivingUpFailsNobodyElse(t *testing.T) {
	g, _, dir := countingGitleaks(t, "exit 0")
	ctx, cancel := context.WithCancel(context.Background())

	defer cancel()

	// The running text and one waiting text give up; the last one still gets its result.
	errs := heldScans(t, g, dir, cancel, heldText{ctx, "a"}, heldText{ctx, "b"}, heldText{context.Background(), "c"})

	textBlocked(t, errs[0], "secrets", "gitleaks did not finish in time")
	textBlocked(t, errs[1], "secrets", "gitleaks did not finish in time")

	if errs[2] != nil {
		t.Errorf("the remaining text: %v", errs[2])
	}

	for _, in := range scanRuns(t, dir) {
		if in != gitleaksPrefix+"a\n" && in != gitleaksPrefix+"c\n" {
			t.Errorf("gitleaks read %q, want a and c, each alone", in)
		}
	}
}

func TestCheckTextWithAnExpiredContext(t *testing.T) {
	g, audit, dir := countingGitleaks(t, "exit 0")
	ctx, cancel := context.WithCancel(context.Background())

	cancel()
	textBlocked(t, g.CheckText(ctx, "a"), "secrets", "gitleaks did not finish in time")

	if l := auditLines(t, audit); len(l) != 1 || l[0]["verdict"] != "blocked" {
		t.Errorf("audit lines = %v", l)
	}

	if n := len(scanRuns(t, dir)); n != 0 {
		t.Errorf("%d gitleaks runs, want none", n)
	}
}

// A run that hangs must not hold the queue once every caller of it has given up.
func TestCheckTextStopsARunThatNobodyWaitsFor(t *testing.T) {
	for name, hanging := range map[string]int{"single run": 1, "shared run": 2} {
		t.Run(name, func(t *testing.T) {
			g, _, dir := countingGitleaks(t, "grep -q hang \"$in\" && exec sleep 30\nexit 0")
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)

			defer cancel()

			var texts []heldText
			if hanging > 1 {
				texts = held("a")
			}

			for range hanging {
				texts = append(texts, heldText{ctx, "hang"})
			}

			errs := heldScans(t, g, dir, func() {}, texts...)
			textBlocked(t, errs[len(errs)-1], "secrets", "gitleaks did not finish in time")

			next, stop := context.WithTimeout(context.Background(), 5*time.Second)
			defer stop()

			if err := g.CheckText(next, "clean"); err != nil {
				t.Errorf("the next text: %v", err)
			}
		})
	}
}

// A run of one text reads what the scan without a queue reads; a shared run puts textGap between.
func TestCheckTextScanInput(t *testing.T) {
	g, _, dir := countingGitleaks(t, "exit 0")
	heldScans(t, g, dir, func() {}, held("one", "two", "three")...)

	want := map[string]bool{
		gitleaksPrefix + "one\n": true,
		gitleaksPrefix + "\ntwo" + textGap + "\nthree" + textGap + "\n": true,
	}

	runs := scanRuns(t, dir)
	if len(runs) != 2 || runs[0] == runs[1] || !want[runs[0]] || !want[runs[1]] {
		t.Errorf("gitleaks read %q", runs)
	}
}

func scanJobs(texts ...string) []*scanJob {
	out := make([]*scanJob, len(texts))
	for i, text := range texts {
		out[i] = &scanJob{ctx: context.Background(), text: text, done: make(chan *Blocked, 1)}
	}

	return out
}

func TestScanQueueNext(t *testing.T) {
	// Two texts of these lengths fill a shared run to the byte.
	const first = 40_000

	second := maxSharedBytes - len(gitleaksPrefix) - 1 - 2*(len(textGap)+1) - first

	text := func(n int) string { return strings.Repeat("x", n) }
	large := text(maxSharedBytes + 1)

	cases := []struct {
		name  string
		texts []string
		want  []int
	}{
		{"nine small", strings.Split("a,b,c,d,e,f,g,h,i", ","), []int{8, 1}},
		{"exact fit", []string{text(first), text(second)}, []int{2}},
		{"one byte more", []string{text(first), text(second + 1)}, []int{1, 1}},
		{"large at the head", []string{large, "a", "b"}, []int{1, 2}},
		{"large behind small ones", []string{"a", "b", large, "c"}, []int{2, 1, 1}},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			q := &scanQueue{running: true, waiting: scanJobs(c.texts...)}

			var (
				got   []int
				order []string
			)

			for jobs := q.next(); jobs != nil; jobs = q.next() {
				got = append(got, len(jobs))

				for _, j := range jobs {
					order = append(order, j.text)
				}

				raw, err := io.ReadAll(gitleaksInput(gitleaksBody("", sharedFiles(jobs))))
				if err != nil {
					t.Fatal(err)
				}

				if len(jobs) > 1 && len(raw) > maxSharedBytes {
					t.Errorf("a shared run reads %d bytes, at most %d are allowed", len(raw), maxSharedBytes)
				}

				if c.name == "exact fit" && len(raw) != maxSharedBytes {
					t.Errorf("the exact fit reads %d bytes, want %d", len(raw), maxSharedBytes)
				}
			}

			if len(got) != len(c.want) {
				t.Fatalf("runs = %v, want %v", got, c.want)
			}

			for i := range got {
				if got[i] != c.want[i] {
					t.Fatalf("runs = %v, want %v", got, c.want)
				}
			}

			for i := range order {
				if order[i] != c.texts[i] {
					t.Fatalf("text %d is out of order", i)
				}
			}

			if q.running {
				t.Error("the empty queue still counts as running")
			}
		})
	}
}

func TestScanQueueDropsExpiredJobs(t *testing.T) {
	expired, cancel := context.WithCancel(context.Background())
	cancel()

	jobs := scanJobs("a", "b", "c")
	jobs[0].ctx, jobs[2].ctx = expired, expired
	q := &scanQueue{running: true, waiting: jobs}

	if got := q.next(); len(got) != 1 || got[0].text != "b" {
		t.Errorf("next = %v, want only b", got)
	}

	if got := q.next(); got != nil || q.running {
		t.Errorf("next = %v, running %v, want the end", got, q.running)
	}
}
