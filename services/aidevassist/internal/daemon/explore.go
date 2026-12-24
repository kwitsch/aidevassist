package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/anchor"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/egress"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/lens"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/plan"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
)

const maxRequestBody = 1 << 20

func (d *Daemon) handleExplore(w http.ResponseWriter, r *http.Request) {
	var req api.ExploreRequest

	// The body is read to its end before any work starts: net/http notices a client that went away,
	// and cancels the request context, only once nothing is left to read.
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBody))
	if err == nil {
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		err = dec.Decode(&req)
	}

	if err != nil {
		writeError(w, http.StatusBadRequest, api.CodeBadRequest, "invalid request body: "+err.Error())

		return
	}

	d.running.Add(1)
	defer d.running.Add(-1)

	start := time.Now()
	out, tr, err := d.explore(r.Context(), req)

	d.journal(req, out, tr, err, time.Since(start))

	var (
		reqErr *requestError
		cfgErr *projcfg.Error
	)

	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, out)
	case errors.As(err, &reqErr):
		if reqErr.code == api.CodeScope {
			log.Printf("explore: %v (client %s, pid %d)", err, req.Scope.Client, req.Scope.PID)
		}

		writeError(w, reqErr.status, reqErr.code, reqErr.message)
	case errors.As(err, &cfgErr):
		writeError(w, http.StatusUnprocessableEntity, api.CodeConfig, err.Error())
	case errors.Is(err, projcfg.ErrNotRepo):
		writeError(w, http.StatusBadRequest, api.CodeBadRequest, err.Error())
	default:
		log.Printf("explore: %v", err)
		writeError(w, http.StatusInternalServerError, api.CodeInternal, err.Error())
	}
}

// explore answers one call. The order matters: the session's configuration and scope are settled
// before any lens is looked at, so a rejected project file or a foreign root never reaches a backend.
func (d *Daemon) explore(ctx context.Context, req api.ExploreRequest) (*api.ExploreOutput, *trace, error) {
	if !filepath.IsAbs(req.Scope.ProjectDir) {
		return nil, nil, badRequest("scope.projectDir must be an absolute path")
	}

	state := d.state.Load()
	cfg := state.cfg
	git := projcfg.ExecGit{Bin: cfg.String("explore.bin.git")}

	eff, err := projcfg.Resolve(ctx, cfg, d.trust, git, req.Scope.ProjectDir)
	if err != nil {
		return nil, nil, err
	}

	// For the audit of the filter's and the planner's decision requests.
	ctx = egress.WithCaller(ctx, "explore", eff.Home)

	root, err := resolveRoot(ctx, git, eff.Home, eff.CommonDir, req.Scope, req.Input.Root)
	if err != nil {
		return nil, nil, err
	}

	// Another tree brings its own marks. A broken file there ends the call like one in the session's tree.
	if err := projcfg.AddRoot(eff, cfg, root); err != nil {
		return nil, nil, err
	}

	maxLenses := int(cfg.Int("explore.max_lenses"))
	if err := checkCall(req.Input, maxLenses); err != nil {
		return nil, nil, err
	}

	head, err := git.Head(ctx, root)
	if err != nil {
		return nil, nil, err
	}

	timeoutKey, _ := config.Lookup("explore.timeout_ms")
	tokensKey, _ := config.Lookup("explore.tokens_per_lens")
	params := lens.Params{
		Root:           root,
		EvidenceLimit:  effInt(eff, "explore.evidence_per_lens"),
		Timeout:        time.Duration(budgetTimeoutMs(req.Input.Budget, effInt(eff, "explore.timeout_ms"), int(timeoutKey.Min), int(timeoutKey.Max))) * time.Millisecond,
		Task:           req.Input.Task,
		Accept:         cfg.Float("gates.accept"),
		Reject:         cfg.Float("gates.reject"),
		Depth:          req.Scope.Depth,
		DecideChild:    req.Scope.DecideChild,
		ConceptTimeout: time.Duration(cfg.Int("explore.concept.timeout_ms")) * time.Millisecond,
		TokensPerLens:  budgetTokens(req.Input.Budget, effInt(eff, "explore.tokens_per_lens"), int(tokensKey.Min), int(tokensKey.Max)),
		Classes:        projcfg.Rules(eff),
		RemoteJudge:    cfg.DecideRemote(),
	}

	conn := connOf(ctx)

	env := state.lenses
	if effString(eff, "explore.concept.mode") != "claude_p" {
		off := *env
		off.Concept, env = nil, &off
	}

	release, err := d.calls.Acquire(ctx, conn)
	if err != nil {
		return nil, nil, err
	}

	defer release()

	var planned *api.Plan

	lenses := req.Input.Lenses
	if len(lenses) == 0 {
		if planned, err = d.plan(ctx, state, effString(eff, "explore.plan.mode"), root, req, maxLenses, params.Classes); err != nil {
			return nil, nil, err
		}

		lenses = planned.Lenses
		params.Planned = true
		params.Focus = outlinedFiles(lenses)
		// A plan names whole files; it needs more room than a pointed question.
		params.EvidenceLimit = max(params.EvidenceLimit, plannedEvidence)
		params.TokensPerLens = budgetTokens(req.Input.Budget, max(params.TokensPerLens, plannedTokens), int(tokensKey.Min), int(tokensKey.Max))
	}

	out := &api.ExploreOutput{
		Root:   root,
		Head:   head,
		Index:  api.IndexState{},
		Lenses: make([]api.LensResult, len(lenses)),
		Plan:   planned,
		Daemon: api.DaemonInfo{Version: api.Version},
	}
	tr := &trace{root: root, head: head, queueMs: make([]int64, len(lenses)), tuning: tuningOf(eff)}

	// Each lens writes only its own element; they are summed when all are done.
	stats := make([]lens.Stats, len(lenses))

	// The code graph index is checked, and built when missing or stale, while the lenses start:
	// a lens that needs the graph waits for it, the others do not.
	prepared := make(chan api.IndexState, 1)

	go func() { prepared <- d.prepareIndex(ctx, cfg, root) }()

	// Invalid lenses fail alone; the others run side by side, a few at a time.
	var (
		wg   sync.WaitGroup
		slot = make(chan struct{}, cfg.Int("explore.limits.lenses_per_call"))
		seen = map[string]bool{}
	)

	for i, l := range lenses {
		if problem := checkLens(l, seen); problem != "" {
			out.Lenses[i] = invalidResult(l, problem)
			seen[l.ID] = true

			continue
		}

		seen[l.ID] = true

		slot <- struct{}{}

		wg.Add(1)

		go func() {
			defer func() { <-slot; wg.Done() }()

			out.Lenses[i], stats[i] = d.runLens(ctx, env, conn, params, l)
		}()
	}

	wg.Wait()

	out.Index = <-prepared

	usedLSP := false

	for i, st := range stats {
		tr.queueMs[i] = st.QueueMs
		usedLSP = usedLSP || st.LSP
		tr.cold = tr.cold || st.Cold
		tr.graphHits += st.GraphHits
		tr.graphMisses += st.GraphMisses
		tr.verdictHits += st.VerdictHits
		tr.verdictMisses += st.VerdictMisses
	}

	// Warm means a language server answered and none had to be started for this call.
	out.Daemon.Warm = usedLSP && !tr.cold

	d.noteTrust(ctx, req.Scope, eff, &out.Note)

	return out, tr, nil
}

const (
	// plannedEvidence and plannedTokens are the least room a lens of a planned call gets.
	plannedEvidence = 32
	plannedTokens   = 1200
	planTimeout     = 2 * time.Minute
)

// plan chooses the lenses of a call that brought none. It fails the call instead of guessing: the
// caller can still name lenses. A call from an agent the daemon started plans nothing.
func (d *Daemon) plan(ctx context.Context, state *loadedConfig, mode, root string, req api.ExploreRequest, limit int, rules dataclass.Rules) (*api.Plan, error) {
	switch {
	case mode == plan.ModeOff:
		return nil, badRequest("lenses are required: planning them from the task is off (explore.plan.mode)")
	case req.Scope.Depth > 0 || req.Scope.DecideChild:
		return nil, badRequest("lenses are required: a call from an agent started by the daemon is not planned")
	}

	ctx, cancel := context.WithTimeout(ctx, planTimeout)
	defer cancel()

	start := time.Now()

	lenses, err := state.planner.Plan(ctx, mode, root, req.Input.Task, limit, rules)
	if err != nil {
		return nil, &requestError{status: http.StatusBadGateway, code: api.CodeUpstream, message: fmt.Sprintf("planning the lenses (%s) failed: %v; name lenses yourself or try again", mode, err)}
	}

	return &api.Plan{Mode: mode, Lenses: lenses, Ms: time.Since(start).Milliseconds()}, nil
}

// outlinedFiles are the files the outline lenses name.
func outlinedFiles(lenses []api.Lens) map[string]bool {
	files := map[string]bool{}

	for _, l := range lenses {
		if l.Kind != api.KindOutline {
			continue
		}

		if file, ok := anchor.OutlineFile(l); ok {
			files[filepath.Clean(file)] = true
		}
	}

	return files
}

// prepareIndex makes sure the code graph knows the root and says how that went. A graph that is
// missing or fails is a state, never an error of the call.
func (d *Daemon) prepareIndex(ctx context.Context, cfg *config.Config, root string) api.IndexState {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(cfg.Int("explore.cbm.index_timeout_ms"))*time.Millisecond)
	defer cancel()

	gap, err := d.graph.Prepare(ctx, root)

	switch {
	case err != nil:
		return api.IndexState{Reason: clip("code graph index: "+err.Error(), api.MaxGapLength)}
	case gap != "":
		return api.IndexState{Reason: clip(gap, api.MaxGapLength)}
	}

	return api.IndexState{Fresh: true}
}

// effString reads a string key of the session's effective configuration.
func effString(eff *api.EffectiveConfig, key string) string {
	e, _ := eff.Entry(key)
	s, _ := e.Value.(string)

	return s
}

// effInt reads an integer key of the session's effective configuration.
func effInt(eff *api.EffectiveConfig, key string) int {
	e, _ := eff.Entry(key)

	switch v := e.Value.(type) {
	case int64:
		return int(v)
	case int:
		return v
	case float64:
		return int(v)
	}

	return 0
}

// budgetTokens returns the evidence budget of a lens: the call's value if set, else the configured
// one, within the key's bounds.
func budgetTokens(b *api.Budget, configured, lo, hi int) int {
	n := configured
	if b != nil && b.TokensPerLens != 0 {
		n = b.TokensPerLens
	}

	return min(max(n, lo), hi)
}

// budgetTimeoutMs returns the lens timeout of a call: the budget's value if set, else the
// configured one, within the key's bounds like a value from the project file.
func budgetTimeoutMs(b *api.Budget, configured, lo, hi int) int {
	ms := configured
	if b != nil && b.TimeoutMs != 0 {
		ms = b.TimeoutMs
	}

	return min(max(ms, lo), hi)
}

// invalidResult is the result of a lens that cannot be run.
func invalidResult(l api.Lens, problem string) api.LensResult {
	kind := l.Kind
	if kind == api.KindAuto || !kind.Valid() {
		kind = api.KindText
	}

	return api.LensResult{ID: l.ID, Kind: kind, Status: api.LensError, Backends: []string{}, Evidence: []api.Evidence{}, Gaps: []string{clip(problem, api.MaxGapLength)}}
}

// checkCall validates what makes the whole call unusable. Problems of a single lens do not fail
// the call; they become that lens's error result.
func checkCall(in api.ExploreInput, maxLenses int) error {
	switch {
	case in.Task == "":
		return badRequest("task is required")
	case len(in.Task) > api.MaxTaskLength:
		return badRequest("task is longer than %d bytes", api.MaxTaskLength)
	case len(in.Lenses) > maxLenses:
		return badRequest("%d lenses, at most %d are allowed (explore.max_lenses)", len(in.Lenses), maxLenses)
	}

	return nil
}

// checkLens returns what is wrong with a lens, or an empty string.
func checkLens(lens api.Lens, seen map[string]bool) string {
	switch {
	case lens.ID == "" || len(lens.ID) > api.MaxIDLength:
		return fmt.Sprintf("id must have 1 to %d bytes", api.MaxIDLength)
	case seen[lens.ID]:
		return "duplicate id"
	case !lens.Kind.Valid():
		return "unknown kind " + clip(string(lens.Kind), 40)
	case lens.Query == "" && lens.Base == "" || len(lens.Query) > api.MaxQueryLength:
		return fmt.Sprintf("query must have 1 to %d bytes", api.MaxQueryLength)
	case lens.Depth < 0 || lens.Depth > api.MaxLensDepth:
		return fmt.Sprintf("depth must be between 0 and %d", api.MaxLensDepth)
	case lens.Base != "" && lens.Kind != api.KindImpact:
		return "base is only for kind impact"
	case lens.Base != "" && (lens.At != nil || lens.Symbol != ""):
		return "base cannot be combined with symbol or at"
	case lens.Base != "" && !validBase(lens.Base):
		return "base must be a branch, tag or commit"
	case lens.At != nil && lens.At.Line < 1:
		return "at.line is 1-based"
	case lens.At != nil && !localPath(lens.At.Path):
		return "at.path must be a relative path inside the root"
	}

	for _, glob := range lens.Scope {
		if !localPath(glob) {
			return "scope globs must be relative paths inside the root"
		}
	}

	return ""
}

// validBase reports whether base can name one commit. Values that git would read as an option, a
// range, a path in a commit or a search never reach it.
func validBase(base string) bool {
	if len(base) > api.MaxBaseLength || strings.HasPrefix(base, "-") || strings.HasPrefix(base, "^") {
		return false
	}

	for _, syntax := range []string{"..", ":", `\`, "^{"} {
		if strings.Contains(base, syntax) {
			return false
		}
	}

	for i := range len(base) {
		if base[i] < 0x21 || base[i] == 0x7f {
			return false
		}
	}

	return true
}

// localPath reports whether p is a relative path that stays inside the directory it is joined to.
func localPath(p string) bool {
	return p != "" && filepath.IsLocal(p)
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}

	return s
}
