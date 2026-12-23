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
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/d1"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/delegate"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/egress"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gates"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/loop"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
)

// serveDelegate decodes an api.DelegateRequest[I] like handleExplore, settles refusal, scope and the
// call slot, runs run and maps its errors: an invalid input is bad_request, any other error of the
// decision step is upstream (502). Delegate calls write no journal line and no file.
func serveDelegate[I, O any](d *Daemon, tool string, run func(context.Context, *loadedConfig, I) (*O, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		req, ok := decodeDelegate[I](w, r)
		if !ok {
			return
		}

		ctx := r.Context()

		state, eff, release, err := d.admitDelegate(ctx, tool, req.Scope)
		if err != nil {
			writeAdmitError(w, tool, req.Scope, err)

			return
		}

		defer release()

		out, err := run(egress.WithCaller(ctx, tool, eff.Home), state, req.Input)

		var inErr *delegate.InputError

		switch {
		case err == nil:
			d.noteTrust(ctx, req.Scope, eff, noteOf(out))
			writeJSON(w, http.StatusOK, out)
		case errors.As(err, &inErr):
			writeError(w, http.StatusBadRequest, api.CodeBadRequest, err.Error())
		default:
			// The caller gets the whole error; it can quote the input, so the log gets its class only.
			log.Printf("%s: %s", tool, errorClass(err))
			writeError(w, http.StatusBadGateway, api.CodeUpstream, err.Error())
		}
	}
}

// errorClass is what the log says about a failed decision. It returns fixed texts only: the error
// text can quote the input through the endpoint's reason, claude's output or a model's answer.
func errorClass(err error) string {
	var (
		se      *d1.StatusError
		blocked *egress.Blocked
	)

	switch {
	case errors.As(err, &se):
		return se.Status()
	case errors.As(err, &blocked):
		return "egress blocked by " + blocked.Check
	case errors.Is(err, d1.ErrCoolingDown):
		return d1.ErrCoolingDown.Error()
	default:
		return loop.FailureClass(err)
	}
}

// decodeDelegate reads an api.DelegateRequest[I]: the whole body (at most maxRequestBody) before
// any work starts, unknown fields rejected, nothing but whitespace after the object. A bad body is
// answered with 400 bad_request here; ok is false then.
func decodeDelegate[I any](w http.ResponseWriter, r *http.Request) (api.DelegateRequest[I], bool) {
	var req api.DelegateRequest[I]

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

		return req, false
	}

	return req, true
}

// admitDelegate settles everything before the work, in this order: an absolute project directory,
// the refusal of a decision child (before any configuration or decision request), the project file
// and repository check of explore (one Resolve on one configuration snapshot), and one of the
// session's call slots. It returns the snapshot, the project's effective configuration and the
// slot's release.
func (d *Daemon) admitDelegate(ctx context.Context, tool string, scope api.Scope) (*loadedConfig, *api.EffectiveConfig, func(), error) {
	if !filepath.IsAbs(scope.ProjectDir) {
		return nil, nil, nil, badRequest("scope.projectDir must be an absolute path")
	}

	if scope.DecideChild {
		return nil, nil, nil, outOfScope("%s: decision requests from a decision child are refused", tool)
	}

	state := d.state.Load()
	git := projcfg.ExecGit{Bin: state.cfg.String("explore.bin.git")}

	eff, err := projcfg.Resolve(ctx, state.cfg, d.trust, git, scope.ProjectDir)
	if err != nil {
		return nil, nil, nil, err
	}

	release, err := d.calls.Acquire(ctx, connOf(ctx))
	if err != nil {
		return nil, nil, nil, err
	}

	return state, eff, release, nil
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

	return gates.Gate(ctx, state.d1, t, in)
}

func (d *Daemon) rank(ctx context.Context, state *loadedConfig, in api.RankInput) (*api.RankOutput, error) {
	return gates.Rank(ctx, state.d1, in)
}

func (d *Daemon) judge(ctx context.Context, state *loadedConfig, in api.JudgeInput) (*api.JudgeOutput, error) {
	return gates.Judge(ctx, state.d1, in)
}

func (d *Daemon) size(ctx context.Context, state *loadedConfig, in api.SizeInput) (*api.SizeOutput, error) {
	return delegate.Size(ctx, state.d1, in)
}

func (d *Daemon) decide(ctx context.Context, state *loadedConfig, in api.DecideInput) (*api.DecideOutput, error) {
	return delegate.Decide(ctx, state.d1, in)
}
