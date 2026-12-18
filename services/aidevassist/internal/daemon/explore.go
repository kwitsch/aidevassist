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

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
)

const (
	maxRequestBody = 1 << 20
	// gapNoBackend is reported for every valid lens until the first backend exists.
	gapNoBackend = "no backend is implemented yet"
)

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

	out, err := d.explore(r.Context(), req)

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
func (d *Daemon) explore(ctx context.Context, req api.ExploreRequest) (*api.ExploreOutput, error) {
	if !filepath.IsAbs(req.Scope.ProjectDir) {
		return nil, badRequest("scope.projectDir must be an absolute path")
	}

	cfg := d.config()
	git := projcfg.ExecGit{Bin: cfg.String("explore.bin.git")}

	eff, err := projcfg.Resolve(ctx, cfg, d.trust, git, req.Scope.ProjectDir)
	if err != nil {
		return nil, err
	}

	root, err := resolveRoot(ctx, git, eff.Home, eff.CommonDir, req.Scope, req.Input.Root)
	if err != nil {
		return nil, err
	}

	maxLenses := int(cfg.Int("explore.max_lenses"))
	if err := checkCall(req.Input, maxLenses); err != nil {
		return nil, err
	}

	head, err := git.Head(ctx, root)
	if err != nil {
		return nil, err
	}

	out := &api.ExploreOutput{
		Root:   root,
		Head:   head,
		Index:  api.IndexState{Reason: gapNoBackend},
		Lenses: make([]api.LensResult, 0, len(req.Input.Lenses)),
		Daemon: api.DaemonInfo{Version: api.Version},
	}

	seen := map[string]bool{}

	for _, lens := range req.Input.Lenses {
		out.Lenses = append(out.Lenses, stubResult(lens, seen))
	}

	return out, nil
}

// checkCall validates what makes the whole call unusable. Problems of a single lens do not fail
// the call; they become that lens's error result.
func checkCall(in api.ExploreInput, maxLenses int) error {
	switch {
	case in.Task == "":
		return badRequest("task is required")
	case len(in.Task) > api.MaxTaskLength:
		return badRequest("task is longer than %d bytes", api.MaxTaskLength)
	case len(in.Lenses) == 0:
		return badRequest("at least one lens is required")
	case len(in.Lenses) > maxLenses:
		return badRequest("%d lenses, at most %d are allowed (explore.max_lenses)", len(in.Lenses), maxLenses)
	}

	return nil
}

// stubResult is the result of a lens while no backend exists: an invalid lens is an error, a valid
// one is unresolved with the reason in gaps.
func stubResult(lens api.Lens, seen map[string]bool) api.LensResult {
	res := api.LensResult{ID: lens.ID, Kind: lens.Kind, Status: api.LensUnresolved, Backends: []string{}, Evidence: []api.Evidence{}, Gaps: []string{gapNoBackend}}

	if problem := checkLens(lens, seen); problem != "" {
		res.Status, res.Gaps = api.LensError, []string{problem}
	}

	// Without the decision model an auto lens falls back to a text search.
	if res.Kind == api.KindAuto || !res.Kind.Valid() {
		res.Kind = api.KindText
	}

	seen[lens.ID] = true

	return res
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
	case lens.Query == "" || len(lens.Query) > api.MaxQueryLength:
		return fmt.Sprintf("query must have 1 to %d bytes", api.MaxQueryLength)
	case lens.Depth < 0 || lens.Depth > api.MaxLensDepth:
		return fmt.Sprintf("depth must be between 0 and %d", api.MaxLensDepth)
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
