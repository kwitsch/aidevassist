package lens

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"runtime/debug"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

// Judge scores how relevant each item is for a task and query, in [0,1], in the order given. The
// int is how many scores came from a cache; it is valid with an error too.
type Judge interface {
	Score(ctx context.Context, task, query string, items []string) ([]float64, int, error)
}

// refusedGap is the gap of a lens whose filter was skipped because the caller is a decision child.
const refusedGap = "not filtered: decision requests from a decision child are refused"

// refine applies the relevance filter and the token budget to a finished result. It never makes a
// result worse than it came in: a failing filter leaves the evidence as it was.
func (e *Env) refine(ctx context.Context, p Params, l api.Lens, res api.LensResult, st *Stats) (out api.LensResult) {
	out = res

	defer func() {
		if r := recover(); r != nil {
			log.Printf("lens %s: refine panic: %v\n%s", l.ID, r, debug.Stack())

			out = res
		}
	}()

	if e.Judge != nil && p.Task != "" && filterable(res) {
		if p.DecideChild {
			out.Gaps = append(out.Gaps, refusedGap)
		} else {
			out = e.filter(ctx, p, l, out, st)
		}
	}

	return fit(out, p.TokensPerLens)
}

// filterable is true for hits of a plain text search, the only evidence without a structural
// source: language server and code graph answers are exact and are never judged away.
func filterable(res api.LensResult) bool {
	if (res.Kind != api.KindText && res.Kind != api.KindSymbol) || len(res.Evidence) == 0 {
		return false
	}

	for _, ev := range res.Evidence {
		if ev.Via != backendRG {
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

func (e *Env) filter(ctx context.Context, p Params, l api.Lens, res api.LensResult, st *Stats) api.LensResult {
	items := make([]string, len(res.Evidence))
	for i, ev := range res.Evidence {
		items[i] = item(ev)
	}

	scores, hits, err := e.Judge.Score(ctx, p.Task, l.Query, items)
	st.VerdictHits += hits
	st.VerdictMisses += len(items) - hits

	if err != nil || len(scores) != len(items) {
		if err == nil {
			err = fmt.Errorf("decision model answered %d scores for %d items", len(scores), len(items))
		}

		res.Gaps = append(res.Gaps, clip("not filtered: "+reason(err, p.Timeout)))

		return res
	}

	kept := make([]api.Evidence, 0, len(res.Evidence))

	for i, ev := range res.Evidence {
		if scores[i] <= p.Reject {
			continue
		}

		ev.P = scores[i]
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

// fit cuts the evidence to the token budget. The estimate is a quarter of the JSON bytes, rounded
// up; at least one item stays so that a tiny budget does not erase a finding.
func fit(res api.LensResult, budget int) api.LensResult {
	if budget <= 0 || len(res.Evidence) <= 1 {
		return res
	}

	used := 0

	for i, ev := range res.Evidence {
		used += evidenceTokens([]api.Evidence{ev})
		if used > budget && i > 0 {
			res.Evidence = res.Evidence[:i]
			res.Truncated = true

			if res.Next == "" {
				res.Next = "refine"
			}

			return res
		}
	}

	return res
}

func evidenceTokens(evs []api.Evidence) int {
	n := 0

	for _, ev := range evs {
		b, _ := json.Marshal(ev)
		n += (len(b) + 3) / 4
	}

	return n
}
