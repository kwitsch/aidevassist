// Package lens runs one lens of an explore call: it picks the backend for the lens kind, searches,
// and turns the answer into evidence and a status. With only the text search present, `text` and
// `symbol` lenses are answered; every other kind stays unresolved and says why.
package lens

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"runtime/debug"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/search"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
)

const backendText = "text"

// Searcher is the text search backend.
type Searcher interface {
	Search(ctx context.Context, q search.Query) (search.Result, error)
}

// Stats describe how a lens run went, for the journal and the output's daemon info.
type Stats struct {
	// QueueMs is the time spent waiting for a search slot.
	QueueMs int64
	// LSP is true if a language server took part; Cold if it had to be started for this call.
	LSP  bool
	Cold bool
	// The cache lookups of the lens: graph questions (one per changed symbol with a base) and
	// scored search hits, each counted as answered from the cache or not. A question that failed is
	// a miss.
	GraphHits, GraphMisses     int
	VerdictHits, VerdictMisses int
}

// countGraph counts one question to the code graph.
func (s *Stats) countGraph(cached bool) {
	if cached {
		s.GraphHits++
	} else {
		s.GraphMisses++
	}
}

// Env holds what lenses share across calls.
type Env struct {
	Search Searcher
	// LSP answers the kinds that need a language server. Nil means none is available.
	LSP Provider
	// Graph answers impact and deep caller or callee lenses. Nil means no code graph.
	Graph Graph
	// Git reads the changed lines of an impact lens with a base.
	Git projcfg.ExecGit
	// Concepts answer concept lenses, by the value of explore.concept.mode. A mode without an entry is off.
	Concepts map[string]Concept
	// Judge scores how relevant text and symbol hits are for the task. Nil means no filter.
	Judge Judge
	// Slots limits concurrent searches over all calls: a search holds one slot while it runs.
	Slots chan struct{}
}

// Params are the settings of one lens run.
type Params struct {
	// Root is the absolute working tree.
	Root string
	// EvidenceLimit is the number of evidence items per lens.
	EvidenceLimit int
	// Timeout covers waiting for a slot, the search itself and the check of what it found.
	Timeout time.Duration
	// Task is the caller's task, for the relevance filter; empty disables the filter.
	Task string
	// Accept and Reject are the score thresholds: at or above Accept a hit is kept as certain,
	// at or below Reject it is dropped, in between it is kept with its score.
	Accept, Reject float64
	// TokensPerLens bounds the evidence of one lens; 0 means no bound.
	TokensPerLens int
	// ConceptTimeout bounds a concept lens, which starts an agent; 0 means Timeout.
	ConceptTimeout time.Duration
	// Depth is the nesting level of the calling session (EXPLORE_DEPTH); above zero no agent starts.
	Depth int
	// DecideChild is true when the calling session runs inside a decision child; the relevance
	// filter then refuses to ask the decision backend.
	DecideChild bool
	// Planned is true when the daemon chose the lenses of the call; the relevance filter is then skipped.
	Planned bool
	// Focus holds the files (relative to Root, cleaned) that the outline lenses of a planned call
	// name; a text search then leaves out tests of other files. Empty: nothing is left out.
	Focus map[string]bool
	// Classes are the data classes of the call.
	Classes dataclass.Rules
	// RemoteJudge is true when Judge is not on this machine and not Claude: hits in C2 files are not sent there.
	RemoteJudge bool
	// JudgeName names the recipient in the gap of the hits that RemoteJudge holds back.
	JudgeName string
	// ConceptMode is the effective explore.concept.mode of the call.
	ConceptMode string

	// secrets collects the results that finishEvidence drops as C3, with absolute paths; nil: not wanted.
	secrets *[]api.Evidence
	// waited collects the time the helper searches of the lens waited for a search slot.
	waited *time.Duration
	// tree classifies the results of one lens, see classOf.
	tree *dataclass.Tree
	// cuts collects what the token budget has to know about the evidence of one lens.
	cuts *cuts
}

// Run answers one valid lens. It returns the result and how the run went. A lens never fails the
// call: every problem becomes a status and a gap. A lens that names a C3 file is refused, and no
// search looks into one.
func (e *Env) Run(ctx context.Context, p Params, l api.Lens) (api.LensResult, Stats) {
	if Resolve(l) == api.KindConcept && p.ConceptTimeout > 0 {
		p.Timeout = p.ConceptTimeout
	}

	p.tree = secretTree(p)
	p.cuts = newCuts()

	timed, cancel := context.WithTimeout(ctx, p.Timeout)
	defer cancel()

	if refused, err := namedSecret(timed, p, l); refused != "" || err != nil {
		res := emptyResult(l.ID, Resolve(l))
		if err != nil {
			return tooLate(res, p, err), Stats{}
		}

		res.Gaps = append(res.Gaps, clip(refused))

		return res, Stats{}
	}

	e = e.withoutSecrets(p.Classes.C3)

	res, stats := e.run(timed, p, l)
	start := time.Now()
	res = e.refine(ctx, p, l, res, &stats)

	more, err := companions(ctx, p, textHits(res.Evidence))
	res.Evidence = append(res.Evidence, more...)

	if err != nil {
		res.Gaps = append(res.Gaps, clip("not all companions are shown: "+reason(err, p.Timeout)))
	}

	res.Ms += time.Since(start).Milliseconds()

	return res, stats
}

// run answers a lens until ctx is over, which ends with p.Timeout.
func (e *Env) run(ctx context.Context, p Params, l api.Lens) (result api.LensResult, stats Stats) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("lens %s: panic: %v\n%s", l.ID, r, debug.Stack())

			result = emptyResult(l.ID, Resolve(l))
			result.Status, result.Gaps = api.LensError, append(result.Gaps, "internal error")
		}
	}()

	start := time.Now()
	kind := Resolve(l)
	res := emptyResult(l.ID, kind)

	var waited time.Duration

	p.waited = &waited

	finish := func(queueMs int64) (api.LensResult, Stats) {
		res.Ms = time.Since(start).Milliseconds()
		stats.QueueMs = queueMs + waited.Milliseconds()

		return res, stats
	}

	if e.wantsGraph(p, l, kind) {
		if l.Base != "" {
			res = e.runDiff(ctx, p, l, res, &stats)
		} else {
			res = e.runGraph(ctx, p, l, kind, res, &stats, true)
		}

		return finish(0)
	}

	if kind == api.KindConcept {
		res = e.runConcept(ctx, p, l, res)

		return finish(0)
	}

	if kind != api.KindText && kind != api.KindSymbol {
		if e.LSP == nil || !languageKind(kind) {
			res.Gaps = append(res.Gaps, fmt.Sprintf("kind %s needs a language server or code graph backend, not available yet", kind))

			return finish(0)
		}

		res = e.runLanguage(ctx, p, l, kind, res, &stats)

		if res.Status == api.LensError && e.Graph != nil && (kind == api.KindCallers || kind == api.KindCallees) {
			res = e.graphAfterLanguageServer(ctx, p, l, kind, res, &stats)
		}

		return finish(0)
	}

	queued := time.Now()

	select {
	case e.Slots <- struct{}{}:
		defer func() { <-e.Slots }()
	case <-ctx.Done():
		res.Status = api.LensError
		res.Gaps = append(res.Gaps, "gave up waiting for a search slot: "+reason(ctx.Err(), p.Timeout))

		return finish(time.Since(queued).Milliseconds())
	}

	queueMs := time.Since(queued).Milliseconds()
	q := search.Query{Root: p.Root, Pattern: l.Query, Globs: l.Scope, Limit: p.EvidenceLimit * spreadFactor}

	role := "match"
	if kind == api.KindSymbol {
		q.Pattern, q.Word, role = symbolOf(l), true, "mention"
	}

	// The rule of planned calls applies while the hits are read, so that the tests it leaves out
	// take no place of the hit limit. A scope that names tests asks for them.
	if len(p.Focus) > 0 && !scopeNamesTests(l.Scope) {
		q.Skip = func(rel string) bool { return filepath.IsLocal(rel) && testOutside(p.Focus, rel) }
	}

	out, err := e.Search.Search(ctx, q)
	if err != nil {
		res.Status = api.LensError
		res.Gaps = append(res.Gaps, clip(reason(err, p.Timeout)))

		return finish(queueMs)
	}

	res.Backends = append(res.Backends, backendText)

	dropped := 0

	var secret hidden

	hits := make([]search.Hit, 0, len(out.Hits))

	for _, h := range out.Hits {
		if !filepath.IsLocal(h.Path) {
			dropped++

			continue
		}

		// The search leaves C3 files out already; this is the second check.
		if secret.drop(ctx, p, h.Path) {
			if secret.err != nil {
				res = tooLate(res, p, secret.err)

				return finish(queueMs)
			}

			continue
		}

		hits = append(hits, h)
	}

	selected := spread(hits, p.EvidenceLimit)

	for _, h := range selected {
		ev := api.Evidence{Path: h.Path, Line: h.Line, Role: role, Via: backendText}
		if kind == api.KindSymbol {
			ev.Symbol = q.Pattern
		}

		res.Evidence = append(res.Evidence, ev)
	}

	res.Total = out.Total - dropped - secret.n - out.Skipped
	res.Truncated = out.Truncated || len(selected) < len(hits)

	if dropped > 0 {
		res.Gaps = append(res.Gaps, fmt.Sprintf("%d hits outside the root were dropped", dropped))
	}

	if gap := secret.gap(); gap != "" {
		res.Gaps = append(res.Gaps, clip(gap))
	}

	if gap := unfocusedGap(out.Skipped); gap != "" {
		res.Gaps = append(res.Gaps, clip(gap))
	}

	switch {
	case len(res.Evidence) > 0:
		res.Status = api.LensResolved
	case dropped == 0 && secret.n == 0 && out.Skipped == 0:
		res.Gaps = append(res.Gaps, "no match")
	}

	if res.Truncated {
		res.Next = "refine"
	}

	return finish(queueMs)
}

// emptyResult is the result of a lens before any backend answered. Its lists are empty, not nil:
// they are arrays in the JSON output.
func emptyResult(id string, kind api.Kind) api.LensResult {
	return api.LensResult{ID: id, Kind: kind, Status: api.LensUnresolved, Backends: []string{}, Evidence: []api.Evidence{}, Gaps: []string{}}
}

// spreadFactor is how many times the evidence limit the search reads, so that the evidence can
// cover more files than the first noisy one.
const spreadFactor = 4

// spread picks at most limit hits, the first hit of every file before a second one of any file,
// and returns them in search order.
func spread(hits []search.Hit, limit int) []search.Hit {
	if limit <= 0 || len(hits) <= limit {
		return hits
	}

	picked := make([]bool, len(hits))
	seen := map[string]bool{}
	n := 0

	for i, h := range hits {
		if n < limit && !seen[h.Path] {
			seen[h.Path], picked[i] = true, true
			n++
		}
	}

	for i := range hits {
		if n < limit && !picked[i] {
			picked[i] = true
			n++
		}
	}

	out := make([]search.Hit, 0, n)

	for i, h := range hits {
		if picked[i] {
			out = append(out, h)
		}
	}

	return out
}

// Resolve turns auto into the kind the available backends can answer.
func Resolve(l api.Lens) api.Kind {
	if l.Kind != api.KindAuto {
		return l.Kind
	}

	if l.Symbol != "" {
		return api.KindSymbol
	}

	return api.KindText
}

func symbolOf(l api.Lens) string {
	if l.Symbol != "" {
		return l.Symbol
	}

	return l.Query
}

func reason(err error, timeout time.Duration) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Sprintf("timeout after %d ms", timeout.Milliseconds())
	}

	return err.Error()
}

// clip cuts a gap to the length the output allows.
func clip(s string) string { return clipTo(s, api.MaxGapLength) }
