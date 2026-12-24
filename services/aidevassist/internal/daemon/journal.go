package daemon

import (
	"errors"
	"log"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
)

// tuningKeys are the effective values whose source the journal records.
var tuningKeys = []string{"explore.tokens_per_lens", "explore.evidence_per_lens", "explore.timeout_ms"}

// trace is what a call knows beyond its output, for the journal.
type trace struct {
	root, head string
	queueMs    []int64
	// cold is true when the call had to start a language server or waited for one that was starting.
	cold   bool
	tuning map[string]tuningEntry
	// The cache lookups of all lenses of the call.
	graphHits, graphMisses, verdictHits, verdictMisses int
}

type tuningEntry struct {
	Value  any    `json:"value"`
	Source string `json:"source"`
}

func tuningOf(eff *api.EffectiveConfig) map[string]tuningEntry {
	out := make(map[string]tuningEntry, len(tuningKeys))

	for _, k := range tuningKeys {
		e, _ := eff.Entry(k)
		out[k] = tuningEntry{Value: e.Value, Source: e.Source}
	}

	return out
}

type journalEntry struct {
	Time      string `json:"ts"`
	Client    string `json:"client,omitempty"`
	PID       int    `json:"pid,omitempty"`
	Depth     int    `json:"depth,omitempty"`
	Root      string `json:"root,omitempty"`
	Head      string `json:"head,omitempty"`
	TaskBytes int    `json:"taskBytes"`
	Ms        int64  `json:"ms"`
	Warm      bool   `json:"warm"`
	Cold      bool   `json:"cold,omitempty"`
	// The cache lookups of the call: graph questions and scored search hits.
	GraphHits     int                    `json:"graphHits,omitempty"`
	GraphMisses   int                    `json:"graphMisses,omitempty"`
	VerdictHits   int                    `json:"verdictHits,omitempty"`
	VerdictMisses int                    `json:"verdictMisses,omitempty"`
	Error         string                 `json:"error,omitempty"`
	Tuning        map[string]tuningEntry `json:"tuning,omitempty"`
	Plan          string                 `json:"plan,omitempty"`
	PlanMs        int64                  `json:"planMs,omitempty"`
	Lenses        []journalLens          `json:"lenses,omitempty"`
}

// journalLens describes a lens without its query: the journal holds no task or query text.
type journalLens struct {
	ID        string   `json:"id"`
	Kind      string   `json:"kind"`
	Status    string   `json:"status"`
	Backends  []string `json:"backends"`
	Evidence  int      `json:"evidence"`
	Total     int      `json:"total"`
	Truncated bool     `json:"truncated"`
	Filtered  bool     `json:"filtered"`
	Ms        int64    `json:"ms"`
	QueueMs   int64    `json:"queueMs"`
}

// journal writes the entry of one call. A failing journal never fails the call.
func (d *Daemon) journal(req api.ExploreRequest, out *api.ExploreOutput, tr *trace, err error, took time.Duration) {
	e := journalEntry{
		Time: time.Now().UTC().Format(time.RFC3339Nano), Client: req.Scope.Client, PID: req.Scope.PID, Depth: req.Scope.Depth,
		TaskBytes: len(req.Input.Task), Ms: took.Milliseconds(),
	}

	if err != nil {
		e.Error = errorCode(err)
	}

	if out != nil && tr != nil {
		e.Root, e.Head, e.Tuning, e.Warm, e.Cold = tr.root, tr.head, tr.tuning, out.Daemon.Warm, tr.cold
		e.GraphHits, e.GraphMisses = tr.graphHits, tr.graphMisses
		e.VerdictHits, e.VerdictMisses = tr.verdictHits, tr.verdictMisses

		if out.Plan != nil {
			e.Plan, e.PlanMs = out.Plan.Mode, out.Plan.Ms
		}

		for i, l := range out.Lenses {
			e.Lenses = append(e.Lenses, journalLens{
				ID: l.ID, Kind: string(l.Kind), Status: string(l.Status), Backends: l.Backends, Evidence: len(l.Evidence),
				Total: l.Total, Truncated: l.Truncated, Filtered: l.Filtered, Ms: l.Ms, QueueMs: tr.queueMs[i],
			})
		}
	}

	if err := d.log.Write(e); err != nil {
		log.Printf("journal: %v", err)
	}
}

func errorCode(err error) string {
	var (
		reqErr *requestError
		cfgErr *projcfg.Error
	)

	switch {
	case errors.As(err, &reqErr):
		return reqErr.code
	case errors.As(err, &cfgErr):
		return api.CodeConfig
	case errors.Is(err, projcfg.ErrNotRepo):
		return api.CodeBadRequest
	}

	return api.CodeInternal
}
