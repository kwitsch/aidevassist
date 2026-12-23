package obs

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"slices"
	"time"
)

// Baseline holds costs measured outside the journal. Zero values mean "not measured".
type Baseline struct {
	// SubagentMs is the wall time of one explore subagent answering a comparable task.
	SubagentMs int64 `json:"subagentMs,omitempty"`
	// ColdStartMs is the cost of a cold start (language server and graph) a session would pay without the daemon.
	ColdStartMs int64 `json:"coldStartMs,omitempty"`
}

// Savings is derived from a Baseline; it is an estimate, not a measurement.
type Savings struct {
	// VsSubagentMs: answered calls times the subagent time, minus the time the daemon spent.
	VsSubagentMs int64 `json:"vsSubagentMs"`
	// VsColdStartMs: warm calls times the cold start each of them avoided.
	VsColdStartMs int64 `json:"vsColdStartMs"`
}

// Report summarizes a journal.
type Report struct {
	Calls       int     `json:"calls"`
	Errors      int     `json:"errors"`
	Skipped     int     `json:"skipped"`
	ErrorRate   float64 `json:"errorRate"`
	WarmShare   float64 `json:"warmShare"`
	CachedShare float64 `json:"cachedShare"`
	// ColdCalls had to start a language server or waited for one that was starting. ColdCallsPerDay
	// divides them by Days, the days (UTC) with at least one call.
	ColdCalls       int      `json:"coldCalls"`
	Days            int      `json:"days"`
	ColdCallsPerDay float64  `json:"coldCallsPerDay"`
	P50Ms           int64    `json:"p50Ms"`
	P95Ms           int64    `json:"p95Ms"`
	P95QueueMs      int64    `json:"p95QueueMs"`
	Baseline        Baseline `json:"baseline"`
	Savings         *Savings `json:"savings,omitempty"`
}

type record struct {
	Time   string `json:"ts"`
	Cold   bool   `json:"cold"`
	Ms     int64  `json:"ms"`
	Warm   bool   `json:"warm"`
	Cached bool   `json:"cached"`
	Error  string `json:"error"`
	Lenses []struct {
		QueueMs int64 `json:"queueMs"`
	} `json:"lenses"`
}

// Summarize reads a JSONL journal. Lines that are not valid entries are counted in Skipped.
// Warm and cached shares are taken over answered calls; refused calls count only as errors.
func Summarize(r io.Reader, base Baseline) (Report, error) {
	rep := Report{Baseline: base}

	var (
		all, queue          []int64
		answered, warm, hit int
		spent               int64
		days                = map[string]bool{}
	)

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)

	for sc.Scan() {
		var rec record
		if json.Unmarshal(sc.Bytes(), &rec) != nil {
			rep.Skipped++

			continue
		}

		rep.Calls++
		all = append(all, rec.Ms)

		if ts, err := time.Parse(time.RFC3339Nano, rec.Time); err == nil {
			days[ts.UTC().Format(time.DateOnly)] = true
		}

		if rec.Error != "" {
			rep.Errors++

			continue
		}

		answered++
		spent += rec.Ms

		if rec.Warm {
			warm++
		}

		if rec.Cold {
			rep.ColdCalls++
		}

		if rec.Cached {
			hit++
		}

		for _, l := range rec.Lenses {
			queue = append(queue, l.QueueMs)
		}
	}

	if err := sc.Err(); err != nil {
		return rep, fmt.Errorf("read journal: %w", err)
	}

	if rep.Calls > 0 {
		rep.ErrorRate = float64(rep.Errors) / float64(rep.Calls)
	}

	if rep.Days = len(days); rep.Days > 0 {
		rep.ColdCallsPerDay = float64(rep.ColdCalls) / float64(rep.Days)
	}

	if answered > 0 {
		rep.WarmShare = float64(warm) / float64(answered)
		rep.CachedShare = float64(hit) / float64(answered)
	}

	rep.P50Ms, rep.P95Ms, rep.P95QueueMs = percentile(all, 0.5), percentile(all, 0.95), percentile(queue, 0.95)

	if base.SubagentMs > 0 || base.ColdStartMs > 0 {
		rep.Savings = &Savings{
			VsSubagentMs:  int64(answered)*base.SubagentMs - spent,
			VsColdStartMs: int64(warm) * base.ColdStartMs,
		}

		if base.SubagentMs == 0 {
			rep.Savings.VsSubagentMs = 0
		}
	}

	return rep, nil
}

// percentile is the nearest-rank percentile; an empty set gives 0.
func percentile(v []int64, p float64) int64 {
	if len(v) == 0 {
		return 0
	}

	s := slices.Clone(v)
	slices.Sort(s)

	return s[int(math.Ceil(p*float64(len(s))))-1]
}
