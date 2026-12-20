package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"path/filepath"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/delegate"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
)

// serveDelegate decodes an api.DelegateRequest[I] like handleExplore, settles refusal, scope and the
// call slot, runs run and maps its errors: an invalid input is bad_request, any other error of the
// decision step is upstream (502). Delegate calls write no journal line and no file.
func serveDelegate[I, O any](d *Daemon, tool string, run func(context.Context, *loadedConfig, I) (*O, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req api.DelegateRequest[I]

		// The body is read to its end before any work starts, as for explore.
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBody))
		if err == nil {
			dec := json.NewDecoder(bytes.NewReader(data))
			dec.DisallowUnknownFields()
			err = dec.Decode(&req)

			// Trailing whitespace is valid; any further value is not.
			if err == nil && dec.Decode(&struct{}{}) != io.EOF {
				err = errors.New("unexpected data after the request object")
			}
		}

		if err != nil {
			writeError(w, http.StatusBadRequest, api.CodeBadRequest, "invalid request body: "+err.Error())

			return
		}

		ctx := r.Context()

		state, release, err := d.admitDelegate(ctx, tool, req.Scope)
		if err != nil {
			writeAdmitError(w, tool, req.Scope, err)

			return
		}

		defer release()

		out, err := run(ctx, state, req.Input)

		var inErr *delegate.InputError

		switch {
		case err == nil:
			writeJSON(w, http.StatusOK, out)
		case errors.As(err, &inErr):
			writeError(w, http.StatusBadRequest, api.CodeBadRequest, err.Error())
		default:
			// The error names tool and cause, never the input text.
			log.Printf("%s: %v", tool, err)
			writeError(w, http.StatusBadGateway, api.CodeUpstream, err.Error())
		}
	}
}

// admitDelegate settles everything before the decision, in this order: an absolute project
// directory, the refusal of a decision child (before any configuration or decision request), the
// project file and repository check of explore, and one of the session's call slots. The project's
// effective configuration is otherwise unused: decide.* and gates.* are strict.
func (d *Daemon) admitDelegate(ctx context.Context, tool string, scope api.Scope) (*loadedConfig, func(), error) {
	if !filepath.IsAbs(scope.ProjectDir) {
		return nil, nil, badRequest("scope.projectDir must be an absolute path")
	}

	if scope.DecideChild {
		return nil, nil, outOfScope("%s: decision requests from a decision child are refused", tool)
	}

	state := d.state.Load()
	git := projcfg.ExecGit{Bin: state.cfg.String("explore.bin.git")}

	if _, err := projcfg.Resolve(ctx, state.cfg, d.trust, git, scope.ProjectDir); err != nil {
		return nil, nil, err
	}

	release, err := d.calls.Acquire(ctx, connOf(ctx))
	if err != nil {
		return nil, nil, err
	}

	return state, release, nil
}

// writeAdmitError answers an error of admitDelegate the way handleExplore answers the same errors.
func writeAdmitError(w http.ResponseWriter, tool string, scope api.Scope, err error) {
	var (
		reqErr *requestError
		cfgErr *projcfg.Error
	)

	switch {
	case errors.As(err, &reqErr):
		if reqErr.code == api.CodeScope {
			log.Printf("%s: %v (client %s, pid %d)", tool, err, scope.Client, scope.PID)
		}

		writeError(w, reqErr.status, reqErr.code, reqErr.message)
	case errors.As(err, &cfgErr):
		writeError(w, http.StatusUnprocessableEntity, api.CodeConfig, err.Error())
	case errors.Is(err, projcfg.ErrNotRepo):
		writeError(w, http.StatusBadRequest, api.CodeBadRequest, err.Error())
	default:
		log.Printf("%s: %v", tool, err)
		writeError(w, http.StatusInternalServerError, api.CodeInternal, err.Error())
	}
}

func (d *Daemon) gate(ctx context.Context, state *loadedConfig, in api.GateInput) (*api.GateOutput, error) {
	t := delegate.Thresholds{Accept: state.cfg.Float("gates.accept"), Reject: state.cfg.Float("gates.reject")}

	return delegate.Gate(ctx, state.d1, t, in)
}

func (d *Daemon) rank(ctx context.Context, state *loadedConfig, in api.RankInput) (*api.RankOutput, error) {
	return delegate.Rank(ctx, state.d1, in)
}

func (d *Daemon) judge(ctx context.Context, state *loadedConfig, in api.JudgeInput) (*api.JudgeOutput, error) {
	return delegate.Judge(ctx, state.d1, in)
}

func (d *Daemon) decide(ctx context.Context, state *loadedConfig, in api.DecideInput) (*api.DecideOutput, error) {
	return delegate.Decide(ctx, state.d1, in)
}
