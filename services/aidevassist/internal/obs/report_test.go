package obs

import (
	"strings"
	"testing"
)

const journal = `{"ts":"2026-12-18T10:00:00Z","ms":1000,"warm":false,"cached":false,"lenses":[{"ms":900,"queueMs":0,"status":"resolved"}]}
{"ts":"2026-12-18T10:01:00Z","ms":100,"warm":true,"cached":false,"lenses":[{"ms":90,"queueMs":10,"status":"resolved"}]}
{"ts":"2026-12-18T10:02:00Z","ms":200,"warm":true,"cached":true,"lenses":[{"ms":5,"queueMs":50,"status":"resolved"}]}
{"ts":"2026-12-18T10:03:00Z","ms":10,"warm":false,"cached":false,"error":"bad_request"}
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

	if r.CachedShare < 0.333 || r.CachedShare > 0.334 {
		t.Errorf("cached share = %v", r.CachedShare)
	}
}

func TestSummarizeLatencyPercentiles(t *testing.T) {
	r, _ := Summarize(strings.NewReader(journal), Baseline{})

	if r.P50Ms != 100 || r.P95Ms != 1000 || r.P95QueueMs != 50 {
		t.Errorf("p50 %d p95 %d queue p95 %d", r.P50Ms, r.P95Ms, r.P95QueueMs)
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
