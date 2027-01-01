package lens

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/record"
)

// Judge scores how relevant each item is for a task and query, in [0,1], in the order given. The
// int is how many scores came from a cache; it is valid with an error too.
type Judge interface {
	Score(ctx context.Context, task, query string, items []string) ([]float64, int, error)
}

// refusedGap is the gap of a lens whose filter was skipped because the caller is a decision child.
const refusedGap = "not filtered: decision requests from a decision child are refused"

// refine applies the relevance filter and the token budget to a finished result. It never makes a
// result worse than it came in: a failing filter leaves the evidence as it was. The hits of a planned
// call are not filtered: measured, the scores did not tell hits in changed files from other hits.
func (e *Env) refine(ctx context.Context, p Params, l api.Lens, res api.LensResult, st *Stats) (out api.LensResult) {
	out = res

	defer func() {
		if r := recover(); r != nil {
			log.Printf("lens %s: refine panic: %v\n%s", l.ID, r, debug.Stack())

			out = res
		}
	}()

	if e.Judge != nil && !p.Planned && p.Task != "" && filterable(res) {
		if p.DecideChild {
			out.Gaps = append(out.Gaps, refusedGap)
		} else {
			out = e.filter(ctx, p, l, out, st)
		}
	}

	return fit(out, p.TokensPerLens, p.cuts)
}

// filterable is true for hits of a plain text search, the only evidence without a structural
// source: language server and code graph answers are exact and are never judged away.
func filterable(res api.LensResult) bool {
	if (res.Kind != api.KindText && res.Kind != api.KindSymbol) || len(res.Evidence) == 0 {
		return false
	}

	for _, ev := range res.Evidence {
		if ev.Via != backendText {
			return false
		}
	}

	return true
}

// item is what leaves the daemon for the decision model: location, role and symbol, never code.
func item(ev api.Evidence) string {
	s := fmt.Sprintf("%s:%d %s", ev.Path, ev.Line, ev.Role)
	if ev.Symbol != "" {
		s += " " + ev.Symbol
	}

	return s
}

// filterStep is what a debug record holds of one filter.
type filterStep struct {
	Query  string    `json:"query"`
	Items  []string  `json:"items"`
	Scores []float64 `json:"scores,omitempty"`
	Reject float64   `json:"reject"`
	// Dropped are indices into Items.
	Dropped []int  `json:"dropped"`
	Error   string `json:"error,omitempty"`
	Ms      int64  `json:"ms"`
}

// recordFilter captures one filter of the call in ctx. A failed judge drops nothing; the scores are
// recorded as they came.
func recordFilter(ctx context.Context, query string, items []string, scores []float64, reject float64, err error, took time.Duration) {
	step := filterStep{Query: query, Items: items, Scores: scores, Reject: reject, Dropped: []int{}, Ms: took.Milliseconds()}

	if err != nil {
		step.Error = err.Error()
	} else {
		for i, s := range scores {
			if s <= reject {
				step.Dropped = append(step.Dropped, i)
			}
		}
	}

	record.Step(ctx, "filter", step)
}

// filter drops the hits the judge finds irrelevant and gives the others their score. Hits in C2 files
// are not sent to a judge that is not on this machine: they stay in their place without a score.
func (e *Env) filter(ctx context.Context, p Params, l api.Lens, res api.LensResult, st *Stats) api.LensResult {
	var (
		items []string
		sent  []int // the index in the evidence of every item
	)

	// A project can add patterns without trust, so the check has the time of a lens.
	timed, cancel := context.WithTimeout(ctx, p.Timeout)
	defer cancel()

	for i, ev := range res.Evidence {
		if p.RemoteJudge {
			if class, _ := p.Classes.OfUntil(ev.Path, func() bool { return timed.Err() != nil }); class >= dataclass.C2 {
				continue
			}
		}

		items, sent = append(items, item(ev)), append(sent, i)
	}

	if err := timed.Err(); p.RemoteJudge && err != nil {
		res.Gaps = append(res.Gaps, clip("not filtered: "+reason(err, p.Timeout)))

		return res
	}

	if held := len(res.Evidence) - len(items); held > 0 {
		res.Gaps = append(res.Gaps, fmt.Sprintf("%d hits not filtered: C2 files are not sent to %s", held, p.JudgeName))
	}

	if len(items) == 0 {
		return res
	}

	start := time.Now()
	scores, hits, err := e.Judge.Score(ctx, p.Task, l.Query, items)
	took := time.Since(start)
	st.VerdictHits += hits
	st.VerdictMisses += len(items) - hits

	if err == nil && len(scores) != len(items) {
		err = fmt.Errorf("decision model answered %d scores for %d items", len(scores), len(items))
	}

	recordFilter(ctx, l.Query, items, scores, p.Reject, err, took)

	if err != nil {
		res.Gaps = append(res.Gaps, clip("not filtered: "+reason(err, p.Timeout)))

		return res
	}

	score := make(map[int]float64, len(sent))
	for i, at := range sent {
		score[at] = scores[i]
	}

	kept := make([]api.Evidence, 0, len(res.Evidence))

	for i, ev := range res.Evidence {
		if s, judged := score[i]; judged {
			if s <= p.Reject {
				continue
			}

			ev.P = s
		}

		kept = append(kept, ev)
	}

	res.Filtered = true

	if dropped := len(res.Evidence) - len(kept); dropped > 0 {
		noun := "hits"
		if dropped == 1 {
			noun = "hit"
		}

		res.Gaps = append(res.Gaps, fmt.Sprintf("%d %s judged irrelevant", dropped, noun))
	}

	res.Evidence = kept

	if len(kept) == 0 {
		res.Status = api.LensUnresolved
	}

	return res
}

// cuts is what the token budget has to know about the evidence of a lens beyond what the result
// shows. The zero value cuts from the end and knows no name.
type cuts struct {
	// rank is the rank of a declaration of an outline, by its entry; a higher rank is cut first.
	rank map[string]int
	// name is the name of a declaration whose evidence holds none, by path and line.
	name map[linePlace]string
}

type linePlace struct {
	path string
	line int
}

func newCuts() *cuts { return &cuts{rank: map[string]int{}, name: map[linePlace]string{}} }

// fit cuts the evidence to the token budget. The estimate is a quarter of the JSON bytes, rounded
// up; at least one item stays so that a tiny budget does not erase a finding. The highest rank goes
// first and the rest keeps its order. An outline names in More what was cut, and More has a budget of
// the same size.
func fit(res api.LensResult, budget int, c *cuts) api.LensResult {
	if budget <= 0 {
		return res
	}

	if c == nil {
		c = &cuts{}
	}

	rank := func(ev api.Evidence) int { return c.rank[entry(ev)] }

	order := slices.Clone(res.Evidence)
	slices.SortStableFunc(order, func(a, b api.Evidence) int { return rank(a) - rank(b) })

	used, keep := 0, len(order)

	for i, ev := range order {
		used += evidenceTokens([]api.Evidence{ev})
		if used > budget && i > 0 {
			keep = i

			break
		}
	}

	if keep < len(order) {
		shown, rest := cutByRank(res.Evidence, keep, rank)

		if res.Kind == api.KindOutline {
			for i, ev := range rest {
				if ev.Symbol == "" {
					rest[i].Symbol = c.name[linePlace{ev.Path, ev.Line}]
				}
			}

			res.More = strings.TrimSpace(entries(rest) + " " + res.More)
		}

		res.Evidence = shown
		res.Truncated = true

		if res.Next == "" {
			res.Next = "refine"
		}
	}

	res.More = clipEntries(res.More, 4*budget)

	return res
}

// moreCut ends a LensResult.More that was cut.
const moreCut = " …"

// wholeEntries matches up to the last entry that a space follows. Names can hold spaces too, so an
// entry ends at its line number.
var wholeEntries = regexp.MustCompile(`(?s)^.*:\d+ `)

// clipEntries cuts a LensResult.More to at most limit bytes, after a whole entry.
func clipEntries(more string, limit int) string {
	if len(more) <= limit {
		return more
	}

	return strings.TrimSuffix(wholeEntries.FindString(more[:limit-len(moreCut)+1]), " ") + moreCut
}

func evidenceTokens(evs []api.Evidence) int {
	n := 0

	for _, ev := range evs {
		b, _ := json.Marshal(ev)
		n += (len(b) + 3) / 4
	}

	return n
}
