package obs

import (
	"bufio"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
)

// The third line has the key cached of older daemons; it is ignored.
const journal = `{"ts":"2026-12-18T10:00:00Z","ms":1000,"warm":false,"lenses":[{"ms":900,"queueMs":0,"status":"resolved"}]}
{"ts":"2026-12-18T10:01:00Z","ms":100,"warm":true,"lenses":[{"ms":90,"queueMs":10,"status":"resolved"}]}
{"ts":"2026-12-18T10:02:00Z","ms":200,"warm":true,"cached":true,"lenses":[{"ms":5,"queueMs":50,"status":"resolved"}]}
{"ts":"2026-12-18T10:03:00Z","ms":10,"warm":false,"error":"bad_request"}
not json
`

func TestSummarizeCountsCallsErrorsAndWarmShare(t *testing.T) {
	r, err := Summarize(strings.NewReader(journal), Baseline{})
	if err != nil {
		t.Fatal(err)
	}

	if r.Calls != 4 || r.Errors != 1 || r.Skipped != 1 {
		t.Fatalf("calls/errors/skipped = %d/%d/%d", r.Calls, r.Errors, r.Skipped)
	}

	if r.ErrorRate != 0.25 {
		t.Errorf("error rate = %v", r.ErrorRate)
	}

	// Refused calls (errors) are not counted as warm or cold: 2 of 3 answered calls were warm.
	if got := r.WarmShare; got < 0.666 || got > 0.667 {
		t.Errorf("warm share = %v", got)
	}

	if r.GraphCache != (CacheUse{}) || r.VerdictCache != (CacheUse{}) {
		t.Errorf("caches = %+v, %+v; lines without lookups add none", r.GraphCache, r.VerdictCache)
	}
}

func TestSummarizeLatencyPercentiles(t *testing.T) {
	r, _ := Summarize(strings.NewReader(journal), Baseline{})

	// The refused call of 10 ms is left out: 100, 200 and 1000 ms remain.
	if r.P50Ms != 200 || r.P95Ms != 1000 || r.P95QueueMs != 50 {
		t.Errorf("p50 %d p95 %d queue p95 %d", r.P50Ms, r.P95Ms, r.P95QueueMs)
	}
}

// A refused call ends in a millisecond; it must not pull the latency of the answered calls down.
func TestSummarizeLatencyIsOfAnsweredCalls(t *testing.T) {
	lines := strings.Repeat(`{"ms":2000}`+"\n", 10) + strings.Repeat(`{"ms":1,"error":"scope"}`+"\n", 10)

	r, err := Summarize(strings.NewReader(lines), Baseline{})
	if err != nil {
		t.Fatal(err)
	}

	if r.Calls != 20 || r.Errors != 10 || r.P50Ms != 2000 || r.P95Ms != 2000 {
		t.Errorf("calls %d, errors %d, p50 %d, p95 %d; want 20, 10 and 2000 for both", r.Calls, r.Errors, r.P50Ms, r.P95Ms)
	}
}

// One line longer than the limit is skipped like any other line that is no entry; the lines around
// it still count.
func TestSummarizeSkipsAnOverlongLine(t *testing.T) {
	long := `{"ms":7,"error":"` + strings.Repeat("x", maxLine) + `"}`

	for name, lines := range map[string]string{
		"in the middle": `{"ms":100}` + "\n" + long + "\n" + `{"ms":300}` + "\n",
		"at the end":    `{"ms":100}` + "\n" + `{"ms":300}` + "\n" + long,
	} {
		r, err := Summarize(strings.NewReader(lines), Baseline{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		if r.Calls != 2 || r.Errors != 0 || r.Skipped != 1 || r.P95Ms != 300 {
			t.Errorf("%s: calls %d, errors %d, skipped %d, p95 %d; want 2, 0, 1, 300", name, r.Calls, r.Errors, r.Skipped, r.P95Ms)
		}
	}

	// A line of exactly the limit is read.
	atLimit := `{"ms":7,"error":"` + strings.Repeat("x", maxLine-len(`{"ms":7,"error":""}`)) + `"}`
	if r, err := Summarize(strings.NewReader(atLimit+"\n"), Baseline{}); err != nil || r.Calls != 1 || r.Skipped != 0 {
		t.Errorf("at the limit: %+v, %v", r, err)
	}
}

var errRead = errors.New("read failed")

type brokenReader struct{}

func (brokenReader) Read([]byte) (int, error) { return 0, errRead }

func TestSummarizeReturnsTheReadError(t *testing.T) {
	if _, err := Summarize(brokenReader{}, Baseline{}); !errors.Is(err, errRead) {
		t.Errorf("err = %v, want the read error", err)
	}
}

func TestSummarizeSavingsNeedBaselines(t *testing.T) {
	r, _ := Summarize(strings.NewReader(journal), Baseline{})
	if r.Savings != nil {
		t.Fatalf("savings without baselines: %+v", r.Savings)
	}

	r, _ = Summarize(strings.NewReader(journal), Baseline{SubagentMs: 20000, ColdStartMs: 8000})
	if r.Savings == nil {
		t.Fatal("no savings")
	}

	// 3 answered calls x 20 s subagent, minus 1300 ms spent; 2 warm calls each avoided an 8 s cold start.
	if r.Savings.VsSubagentMs != 3*20000-1300 || r.Savings.VsColdStartMs != 2*8000 {
		t.Errorf("savings = %+v", r.Savings)
	}
}

func TestSummarizeEmptyJournal(t *testing.T) {
	r, err := Summarize(strings.NewReader(""), Baseline{SubagentMs: 1})
	if err != nil || r.Calls != 0 || r.ErrorRate != 0 || r.WarmShare != 0 {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestSummarizeColdCallsPerDay(t *testing.T) {
	r, err := Summarize(strings.NewReader(`{"ts":"2026-12-18T10:00:00Z","ms":1,"cold":true}
{"ts":"2026-12-18T23:59:59Z","ms":1,"cold":true}
{"ts":"2026-12-18T12:00:00Z","ms":1,"warm":true}
{"ts":"2026-12-20T10:00:00Z","ms":1,"cold":true}
{"ts":"2026-12-21T10:00:00Z","ms":1,"error":"scope"}
{"ts":"garbled","ms":1}
`), Baseline{})
	if err != nil {
		t.Fatal(err)
	}

	// Days without a call do not count: nobody worked on them.
	if r.ColdCalls != 3 || r.Days != 3 || r.ColdCallsPerDay != 1 {
		t.Errorf("cold calls = %d on %d days, %v per day; want 3, 3, 1", r.ColdCalls, r.Days, r.ColdCallsPerDay)
	}

	if r, _ := Summarize(strings.NewReader(""), Baseline{}); r.Days != 0 || r.ColdCallsPerDay != 0 {
		t.Errorf("empty journal = %+v", r)
	}
}

func TestSummarizeCacheUse(t *testing.T) {
	r, err := Summarize(strings.NewReader(`{"ms":1,"graphHits":1,"verdictHits":3}
{"ms":1,"graphHits":1,"graphMisses":8,"verdictMisses":1}
{"ms":1}
{"ms":1,"error":"scope","graphHits":50,"graphMisses":50,"verdictHits":50,"verdictMisses":50}
`), Baseline{})
	if err != nil {
		t.Fatal(err)
	}

	// 2 of 10 and 3 of 4: the rate is taken over all lookups, it is not the mean of the calls.
	if want := (CacheUse{Hits: 2, Misses: 8, HitRate: 0.2}); r.GraphCache != want {
		t.Errorf("graph cache = %+v, want %+v", r.GraphCache, want)
	}

	if want := (CacheUse{Hits: 3, Misses: 1, HitRate: 0.75}); r.VerdictCache != want {
		t.Errorf("verdict cache = %+v, want %+v", r.VerdictCache, want)
	}

	if r, _ := Summarize(strings.NewReader(""), Baseline{}); r.GraphCache != (CacheUse{}) || r.VerdictCache != (CacheUse{}) {
		t.Errorf("empty journal = %+v", r)
	}
}

// tableRows returns the rows of the table with single spaces between name and value.
func tableRows(t *testing.T, r Report) []string {
	t.Helper()

	var out strings.Builder
	if err := r.WriteTable(&out); err != nil {
		t.Fatal(err)
	}

	var rows []string

	for line := range strings.Lines(out.String()) {
		rows = append(rows, strings.Join(strings.Fields(line), " "))
	}

	return rows
}

func TestWriteTable(t *testing.T) {
	r := Report{
		Calls: 3, Errors: 1, Skipped: 2, ErrorRate: 1.0 / 3, WarmShare: 0.5,
		GraphCache: CacheUse{Hits: 2, Misses: 1, HitRate: 2.0 / 3},
		ColdCalls:  3, Days: 2, ColdCallsPerDay: 1.5, P50Ms: 100, P95Ms: 1000, P95QueueMs: 50,
	}

	want := []string{
		"calls 3", "errors 1", "skipped 2", "errorRate 33.3%", "warmShare 50.0%",
		"graphCache.hits 2", "graphCache.misses 1", "graphCache.hitRate 66.7%",
		// Never used is not the same as never hit.
		"verdictCache.hits 0", "verdictCache.misses 0", "verdictCache.hitRate -",
		"coldCalls 3", "days 2", "coldCallsPerDay 1.5", "p50Ms 100", "p95Ms 1000", "p95QueueMs 50",
	}
	if got := tableRows(t, r); !slices.Equal(got, want) {
		t.Errorf("rows = %q\nwant %q", got, want)
	}

	r.VerdictCache = CacheUse{Misses: 4}
	r.Baseline = Baseline{SubagentMs: 20000, ColdStartMs: 8000}
	r.Savings = &Savings{VsSubagentMs: 58700, VsColdStartMs: 16000}
	want[8], want[9], want[10] = "verdictCache.hits 0", "verdictCache.misses 4", "verdictCache.hitRate 0.0%"
	want = append(want, "baseline.subagentMs 20000", "baseline.coldStartMs 8000", "savings.vsSubagentMs 58700", "savings.vsColdStartMs 16000")

	if got := tableRows(t, r); !slices.Equal(got, want) {
		t.Errorf("rows with savings = %q\nwant %q", got, want)
	}
}

var errFull = errors.New("disk full")

type fullDisk struct{}

func (fullDisk) Write([]byte) (int, error) { return 0, errFull }

func TestWriteTableReturnsTheWriteError(t *testing.T) {
	if err := (Report{}).WriteTable(fullDisk{}); !errors.Is(err, errFull) {
		t.Errorf("err = %v, want the write error", err)
	}
}

func TestPercentileIsNearestRank(t *testing.T) {
	if got := Percentile(nil, 0.5); got != 0 {
		t.Errorf("empty set = %d, want 0", got)
	}

	if p50, p95 := Percentile([]int64{30, 10, 20}, 0.5), Percentile([]int64{30, 10, 20}, 0.95); p50 != 20 || p95 != 30 {
		t.Errorf("p50 %d, p95 %d; want 20 and 30", p50, p95)
	}
}

func TestReadLineReturnsTheLastLineWithEOF(t *testing.T) {
	br := bufio.NewReader(strings.NewReader("a\nb"))

	if line, long, err := ReadLine(br, nil); string(line) != "a" || long || err != nil {
		t.Errorf("first line = %q, %v, %v", line, long, err)
	}

	if line, long, err := ReadLine(br, nil); string(line) != "b" || long || !errors.Is(err, io.EOF) {
		t.Errorf("last line = %q, %v, %v", line, long, err)
	}
}
