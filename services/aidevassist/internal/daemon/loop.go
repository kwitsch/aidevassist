package daemon

import (
	"context"
	"path/filepath"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/claudep"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/egress"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/loop"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/obs"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
)

// newLoop builds the generative loop of a configuration: claude is the concept lenses' runner and
// the egress gate reads its checks from the daemon configuration.
func newLoop(cfg *config.Config, claude *claudep.Runner, store projcfg.Trust, audit *obs.Log) *loop.Loop {
	model := ""
	if models := cfg.Strings("llm.models"); len(models) > 0 {
		model = models[0]
	}

	return &loop.Loop{Claude: claude, Gate: &egress.Gate{
		Git:                projcfg.ExecGit{Bin: cfg.String("explore.bin.git")},
		Gitleaks:           cfg.String("explore.bin.gitleaks"),
		TrackedOnly:        cfg.Bool("egress.tracked_only"),
		ScanSecrets:        cfg.Bool("egress.gitleaks"),
		StrictPublicRemote: cfg.Bool("llm.strict_public_remote"),
		DaemonBackend:      cfg.String("loop.backend"),
		RequireTrust:       cfg.Bool("project.require_trust"),
		Trust:              store,
		Audit:              audit,
		Model:              model,
	}}
}

// runLoop is the entry point of the D4 generative tools. It refuses recursion before any
// configuration is read, resolves the project file and trust from one configuration snapshot, and
// runs the loop. No HTTP route calls it yet; the D4 handler takes the per-connection call slot.
func (d *Daemon) runLoop(ctx context.Context, scope api.Scope, req loop.Request) (*loop.Result, error) {
	if !filepath.IsAbs(scope.ProjectDir) {
		return nil, badRequest("scope.projectDir must be an absolute path")
	}

	if scope.DecideChild {
		return nil, outOfScope("loop: requests from a decision or loop child are refused")
	}

	if scope.Depth > 0 {
		return nil, outOfScope("loop: requests from a nested agent (depth %d) are refused", scope.Depth)
	}

	state := d.state.Load()

	eff, err := projcfg.Resolve(ctx, state.cfg, d.trust, projcfg.ExecGit{Bin: state.cfg.String("explore.bin.git")}, scope.ProjectDir)
	if err != nil {
		return nil, err
	}

	return state.loop.Run(ctx, eff, req)
}
