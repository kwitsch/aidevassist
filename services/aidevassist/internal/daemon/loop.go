package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/delegate"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/egress"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/loop"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/obs"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/record"
)

const (
	// loopTimeout bounds one summarize, draft or run_task call: the LLM request, the judge and the
	// fallback.
	loopTimeout = 5 * time.Minute
	// summarizeLead, draftLead and runTaskLead go in front of the caller's instructions.
	summarizeLead = "Summarize the material below as these instructions ask:\n\n"
	draftLead     = "Write a draft as these instructions ask, from the material below:\n\n"
	runTaskLead   = "Carry out the task below as these instructions ask, from the material below. You cannot run commands or change files: answer with the finished result only, for code changes as a unified diff against the given files or as the complete changed files.\n\n"
	// outDir holds the full answers, relative to the git common directory.
	outDir = "aidevassist/out"
)

// newLoop builds the generative loop of a configuration: claude and opencode run the children of
// claude_p and opencode_run (nil where the loop runs neither), the egress gate reads its checks from
// the daemon configuration, the [llm] settings go in as plain values (only internal/loop builds the
// client) and judge is the configuration's decision client.
func newLoop(cfg *config.Config, claude, opencode loop.Child, judge delegate.Decider, store projcfg.Trust, audit *obs.Log, scanner egress.ScanFunc) *loop.Loop {
	model := ""
	if models := cfg.Strings("llm.models"); len(models) > 0 {
		model = models[0]
	}

	return &loop.Loop{
		Claude:   claude,
		Opencode: opencode,
		Fallback: cfg.String("loop.fallback"),
		Gate: &egress.Gate{
			Git:                projcfg.ExecGit{Bin: cfg.String("explore.bin.git")},
			Scanner:            scanner,
			TrackedOnly:        cfg.Bool("egress.tracked_only"),
			ScanSecrets:        cfg.Bool("egress.scan_secrets"),
			StrictPublicRemote: cfg.Bool("llm.strict_public_remote"),
			DaemonBackend:      cfg.String("loop.backend"),
			RequireTrust:       cfg.Bool("project.require_trust"),
			Trust:              store,
			Audit:              audit,
			Model:              model,
		},
		LLM:        loop.LLM{URL: cfg.String("llm.url"), TokenFile: cfg.String("llm.token_file"), MaxTokens: int(cfg.Int("llm.max_tokens"))},
		Judge:      judge,
		Thresholds: delegate.Thresholds{Accept: cfg.Float("gates.accept"), Reject: cfg.Float("gates.reject")},
	}
}

// serveLoop answers POST /v1/delegate/<tool> for a generative tool: the body as for gate, blank
// instructions as bad_request, then runLoop with lead in front of the instructions. With subagent
// the loop never starts a claude_p child and hands the call to the controlling session instead
// (run_task). Route results, egress blocks included, are 200.
func serveLoop(d *Daemon, tool, lead string, subagent bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		req, ok := decodeDelegate[api.LoopInput](w, r)
		if !ok {
			return
		}

		if strings.TrimSpace(req.Input.Instructions) == "" {
			writeError(w, http.StatusBadRequest, api.CodeBadRequest, "instructions must not be blank")

			return
		}

		out, err := d.runLoop(r.Context(), tool, req.Scope, loop.Request{Prompt: lead + req.Input.Instructions, Files: req.Input.Files, Subagent: subagent})

		switch {
		case err == nil:
			writeJSON(w, http.StatusOK, out)
		case errors.Is(err, loop.ErrInvalidRequest):
			writeError(w, http.StatusBadRequest, api.CodeBadRequest, err.Error())
		default:
			writeAdmitError(w, tool, req.Scope, err)
		}
	}
}

// runLoop runs one generative call. A nested agent is refused before anything else; admitDelegate
// then settles scope, project file and the call slot from one configuration snapshot. A run_task
// task that went back to the same session less than handBackKeep ago, or that the session has
// running right now, is refused before the loop.
// The loop runs under loopTimeout. Its answer goes to an out file below the git common directory
// and only the path is returned; the text stays inline only when that write fails.
func (d *Daemon) runLoop(ctx context.Context, tool string, scope api.Scope, req loop.Request) (*api.LoopOutput, error) {
	if scope.Depth > 0 {
		return nil, outOfScope("%s: requests from a nested agent (depth %d) are refused", tool, scope.Depth)
	}

	state, eff, release, err := d.admitDelegate(ctx, tool, scope)
	if err != nil {
		return nil, err
	}

	defer release()

	// The task is taken before the run, in one step with the look into the memory: the same task
	// sent twice at once would otherwise run twice and go back twice.
	id, tracked := handBackKey(scope, eff.CommonDir, req)
	if tracked && !d.handBacks.reserve(id) {
		return nil, outOfScope("%s: this task was already handed back to this session: do the work yourself with your own tools and do not call %s for it again", tool, tool)
	}

	runCtx, cancel := context.WithTimeout(egress.WithCaller(ctx, tool, eff.Home), loopTimeout)
	defer cancel()

	out, err := state.loop.Run(runCtx, eff, req)

	// A caller that gave up received nothing, so nothing was handed back to it. This asks ctx, not
	// runCtx: a run that hit loopTimeout still reaches the caller.
	switch {
	case !tracked:
	case err == nil && out.Route == loop.RouteClaude && ctx.Err() == nil:
		// The window starts with the hand-back, not with the run.
		d.handBacks.add(id)
	default:
		d.handBacks.forget(id)
	}

	if err != nil {
		return nil, err
	}

	if out.Text != "" {
		record.Step(ctx, "answer", answerStep{Text: out.Text})

		path, werr := writeOut(eff.CommonDir, tool, out.Text)
		if werr != nil {
			// The text is never logged; the caller keeps it inline.
			log.Printf("%s: out file: %v", tool, werr)
		} else {
			out.Path, out.Text = path, ""
		}
	}

	d.noteTrust(ctx, scope, eff, &out.Note)

	return out, nil
}

// answerStep is what a debug record holds of an answer whose text goes to an out file.
type answerStep struct {
	Text string `json:"text"`
}

// writeOut writes text to <commonDir>/aidevassist/out/<tool>-<UTC time>-<8 hex>.md through an
// os.Root on commonDir (directory 0700, file 0600, exclusive create, no symlink followed) and
// returns the file's absolute path. A partly written file is removed.
func writeOut(commonDir, tool, text string) (string, error) {
	root, err := os.OpenRoot(commonDir)
	if err != nil {
		return "", err
	}

	defer func() {
		if err := root.Close(); err != nil {
			log.Printf("%s: out file: %v", tool, err)
		}
	}()

	if err := root.MkdirAll(outDir, 0o700); err != nil {
		return "", err
	}

	var suffix [4]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", err
	}

	rel := filepath.Join(outDir, tool+"-"+time.Now().UTC().Format("20060102T150405Z")+"-"+hex.EncodeToString(suffix[:])+".md")

	f, err := root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return "", err
	}

	_, werr := f.WriteString(text)
	cerr := f.Close()

	if err := errors.Join(werr, cerr); err != nil {
		if rerr := root.Remove(rel); rerr != nil {
			log.Printf("%s: removing a partial out file: %v", tool, rerr)
		}

		return "", err
	}

	return filepath.Join(commonDir, rel), nil
}
