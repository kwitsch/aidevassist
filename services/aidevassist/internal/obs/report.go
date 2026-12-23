package obs

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"slices"
	"text/tabwriter"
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

// CacheUse sums the lookups of one cache. HitRate is 0 without lookups.
type CacheUse struct {
	Hits    int64   `json:"hits"`
	Misses  int64   `json:"misses"`
	HitRate float64 `json:"hitRate"`
}

// Report summarizes a journal.
type Report struct {
	Calls     int     `json:"calls"`
	Errors    int     `json:"errors"`
	Skipped   int     `json:"skipped"`
	ErrorRate float64 `json:"errorRate"`
	WarmShare float64 `json:"warmShare"`
	// GraphCache counts graph questions, VerdictCache scored search hits.
	GraphCache   CacheUse `json:"graphCache"`
	VerdictCache CacheUse `json:"verdictCache"`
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
	Time          string `json:"ts"`
	Cold          bool   `json:"cold"`
	Ms            int64  `json:"ms"`
	Warm          bool   `json:"warm"`
	GraphHits     int64  `json:"graphHits"`
	GraphMisses   int64  `json:"graphMisses"`
	VerdictHits   int64  `json:"verdictHits"`
	VerdictMisses int64  `json:"verdictMisses"`
	Error         string `json:"error"`
	Lenses        []struct {
		QueueMs int64 `json:"queueMs"`
	} `json:"lenses"`
}

// Summarize reads a JSONL journal. Lines that are not valid entries are counted in Skipped.
// The warm share and the cache use are taken over answered calls; refused calls count only as errors.
func Summarize(r io.Reader, base Baseline) (Report, error) {
	rep := Report{Baseline: base}

	var (
		all, queue     []int64
		answered, warm int
		spent          int64
		days           = map[string]bool{}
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

		rep.GraphCache.Hits += rec.GraphHits
		rep.GraphCache.Misses += rec.GraphMisses
		rep.VerdictCache.Hits += rec.VerdictHits
		rep.VerdictCache.Misses += rec.VerdictMisses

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
	}

	rep.GraphCache.rate()
	rep.VerdictCache.rate()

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

// rate sets HitRate from the sums.
func (u *CacheUse) rate() {
	if n := u.Hits + u.Misses; n > 0 {
		u.HitRate = float64(u.Hits) / float64(n)
	}
}

// WriteTable prints one row per number, name and value. The names are the JSON names, nested ones
// with a dot; the savings and their baseline appear only when there are savings.
func (r Report) WriteTable(w io.Writer) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)

	row := func(name string, value any) { fmt.Fprintf(tw, "%s\t%v\n", name, value) }
	percent := func(v float64) string { return fmt.Sprintf("%.1f%%", 100*v) }

	cache := func(name string, u CacheUse) {
		row(name+".hits", u.Hits)
		row(name+".misses", u.Misses)

		if u.Hits+u.Misses == 0 {
			// Never used must not read as never hit.
			row(name+".hitRate", "-")
		} else {
			row(name+".hitRate", percent(u.HitRate))
		}
	}

	row("calls", r.Calls)
	row("errors", r.Errors)
	row("skipped", r.Skipped)
	row("errorRate", percent(r.ErrorRate))
	row("warmShare", percent(r.WarmShare))
	cache("graphCache", r.GraphCache)
	cache("verdictCache", r.VerdictCache)
	row("coldCalls", r.ColdCalls)
	row("days", r.Days)
	row("coldCallsPerDay", fmt.Sprintf("%.1f", r.ColdCallsPerDay))
	row("p50Ms", r.P50Ms)
	row("p95Ms", r.P95Ms)
	row("p95QueueMs", r.P95QueueMs)

	if r.Savings != nil {
		row("baseline.subagentMs", r.Baseline.SubagentMs)
		row("baseline.coldStartMs", r.Baseline.ColdStartMs)
		row("savings.vsSubagentMs", r.Savings.VsSubagentMs)
		row("savings.vsColdStartMs", r.Savings.VsColdStartMs)
	}

	return tw.Flush()
}
