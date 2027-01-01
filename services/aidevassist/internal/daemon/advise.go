package daemon

import (
	"context"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/advise"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/claudep"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/delegate"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/egress"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/obs"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/record"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/sched"
)

// maxAdvisors is the number of reviewer children at once over all sessions.
const maxAdvisors = 2

func newAdvisor(cfg *config.Config, slots *sched.Sched, judge delegate.Decider, store projcfg.Trust, audit *obs.Log, scanner egress.ScanFunc) *advise.Advisor {
	external := newLoop(cfg, nil, nil, judge, store, audit, scanner)
	external.Gate.DaemonBackend, external.Gate.Fixed = cfg.String("advise.backend"), true
	external.LLM.Effort = cfg.String("advise.external.reasoning_effort")

	if m := cfg.String("advise.external.model"); m != "" {
		external.Gate.Model = m
	}

	if n := cfg.Int("advise.external.max_tokens"); n > 0 {
		external.LLM.MaxTokens = int(n)
	}

	a := &advise.Advisor{
		Mode:      cfg.String("advise.mode"),
		Backend:   cfg.String("advise.backend"),
		MaxCalls:  int(cfg.Int("advise.max_calls")),
		Subagents: cfg.Bool("advise.subagents"),
		Timeout:   millis(cfg, "advise.timeout_ms"),
		MaxAdvice: int(cfg.Int("advise.max_advice_bytes")),
		DiffBytes: int(cfg.Int("advise.brief.diff_bytes")),
		Model:     cfg.String("advise.claude_p.model"),
		Effort:    cfg.String("advise.claude_p.effort"),
		MaxTurns:  int(cfg.Int("advise.claude_p.max_turns")),
		ConfigDir: cfg.String("advise.full.config_dir"),
		Settle:    millis(cfg, "advise.full.settle_ms"),
		Reviewer: &claudep.Runner{
			Bin:       cfg.String("explore.bin.claude"),
			BudgetUSD: cfg.Float("advise.claude_p.max_budget_usd"),
			Limit:     slots,
			Grace:     2 * time.Second,
		},
		ReviewerBackend: "claude_p",
		Fallback:        cfg.String("advise.fallback"),
		External:        external,
		Git:             projcfg.ExecGit{Bin: cfg.String("explore.bin.git")},
	}

	backend := cfg.String("advise.backend")
	if backend == egress.BackendOpencode || (backend == egress.BackendExternal && a.Fallback == egress.BackendOpencode) {
		runner := newOpencode(cfg, "advise.opencode_run.model", "advise.opencode_run.max_budget_usd", slots, audit, scanner)
		a.Reviewer, a.ReviewerBackend, a.Check = runner, egress.BackendOpencode, runner.Check
		a.Model, a.MaxTurns = runner.Model, int(cfg.Int("advise.opencode_run.max_turns"))
	}

	return a
}

// adviseEntry is one line of the advise journal. It holds no question, advice or file name.
type adviseEntry struct {
	Time          string  `json:"ts"`
	Session       string  `json:"session,omitempty"`
	Root          string  `json:"root"`
	Stage         string  `json:"stage"`
	Mode          string  `json:"mode"`
	Status        string  `json:"status"`
	Reason        string  `json:"reason,omitempty"`
	Verdict       string  `json:"verdict,omitempty"`
	Level         string  `json:"level,omitempty"`
	Backend       string  `json:"backend,omitempty"`
	Model         string  `json:"model,omitempty"`
	CallerModel   string  `json:"callerModel,omitempty"`
	Subagent      bool    `json:"subagent,omitempty"`
	QuestionBytes int     `json:"questionBytes"`
	AdviceBytes   int     `json:"adviceBytes"`
	CostUSD       float64 `json:"costUsd,omitempty"`
	Ms            int64   `json:"ms"`
}

// handleAdvise answers POST /v1/delegate/advise. Every outcome of a valid call is 200, a refusal and
// a failed consult included: the caller goes on without advice.
func (d *Daemon) handleAdvise(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeDelegate[api.AdviseInput](w, r)
	if !ok {
		return
	}

	if err := advise.Check(req.Input); err != nil {
		writeError(w, http.StatusBadRequest, api.CodeBadRequest, err.Error())

		return
	}

	ctx, scope := r.Context(), req.Scope
	nested := scope.Depth > 0 || scope.DecideChild
	scope.DecideChild = false // refused below as an answer, not as an error

	state, eff, release, err := d.admitDelegate(ctx, "advise", scope)
	if err == nil {
		defer release()

		var root string
		if root, err = adviseRoot(ctx, state, eff, scope, req.Input); err == nil {
			// The note goes in after the answer was stored, so a stored answer never holds one.
			out := d.advise(egress.WithCaller(ctx, "advise", eff.Home), state, eff, scope, root, nested, req.Input)
			d.noteTrust(ctx, scope, eff, &out.Note)
			writeJSON(w, http.StatusOK, out)

			return
		}
	}

	writeAdmitError(w, "advise", scope, err)
}

// adviseRoot returns the working tree of a consult. It adds the data classes of that tree to eff and
// refuses a call that names a C3 file: every level and backend puts the names into its prompt.
func adviseRoot(ctx context.Context, state *loadedConfig, eff *api.EffectiveConfig, scope api.Scope, in api.AdviseInput) (string, error) {
	root, err := state.root(ctx, eff, scope, in.Root)
	if err != nil {
		return "", err
	}

	if reason := projcfg.Rules(eff).RefuseNamed(root, dataclass.C3, in.Files...); reason != "" {
		return "", badRequest("%s", reason)
	}

	return root, nil
}

func (d *Daemon) advise(ctx context.Context, state *loadedConfig, eff *api.EffectiveConfig, scope api.Scope, root string, nested bool, in api.AdviseInput) *api.AdviseOutput {
	session := in.SessionID
	if session == "" {
		session = scope.SessionID
	}

	// Without any session id the process of the wrapper stands for the session, else its connection.
	key := any(session)
	if session == "" {
		key = sessionKey(ctx, scope)
	}

	res := state.advisor.Run(ctx, d.advice, advise.Call{Session: key, Nested: nested, Eff: eff, Root: root, In: in})
	if res.Repeated {
		return &res.Out
	}

	if res.Full != "" {
		record.Step(ctx, "answer", answerStep{Text: res.Full})

		path, err := writeOut(eff.CommonDir, "advise", adviceFile(in, res))
		if err != nil {
			log.Printf("advise: out file: %v", err)

			// No file holds the rest of cut advice: the answer carries all of it, without the note
			// about the cut, which Run puts last.
			if res.Out.Advice != res.Full {
				res.Out.Advice, res.Out.Notes = res.Full, res.Out.Notes[:len(res.Out.Notes)-1]
			}
		} else {
			res.Out.Path = path
		}
	}

	// Only a finished consult is an answer to repeat. A caller that gave up gets its consult when it
	// sends the call again, and so does one that met a consult of its session still running.
	if ctx.Err() == nil && res.Out.Reason != api.AdviseBusy {
		d.advice.Store(in.ToolUseID, res.Out)
	}

	entry := adviseEntry{
		Time: time.Now().UTC().Format(time.RFC3339), Session: session, Root: root, Stage: in.Stage, Mode: state.advisor.Mode,
		Status: res.Out.Status, Reason: res.Out.Reason, Verdict: res.Out.Verdict, Level: res.Out.Level, Backend: res.Out.Backend,
		Model: res.Out.Model, CallerModel: in.CallerModel, Subagent: in.AgentID != "", QuestionBytes: len(in.Question) + len(in.Context),
		AdviceBytes: len(res.Full), CostUSD: res.CostUSD, Ms: res.Out.Ms,
	}

	record.Step(ctx, "journal", entry)

	if err := d.adviseLog.Write(entry); err != nil {
		log.Printf("advise: journal: %v", err)
	}

	return &res.Out
}

// adviceFile is the out file of a consult.
func adviceFile(in api.AdviseInput, res *advise.Result) string {
	var b strings.Builder

	b.WriteString("# Advice (" + in.Stage + ")\n\nReviewer: " + res.Out.Model + ", level " + res.Out.Level + ", verdict: " + res.Out.Verdict + "\n\n## Question\n\n" + in.Question + "\n")

	if in.Context != "" {
		b.WriteString("\n## Context\n\n" + in.Context + "\n")
	}

	if len(in.Files) > 0 {
		b.WriteString("\n## Files\n\n- " + strings.Join(in.Files, "\n- ") + "\n")
	}

	b.WriteString("\n## Advice\n\n" + res.Full + "\n")

	return b.String()
}
