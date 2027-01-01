package daemon

import (
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/opencoderun"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/egress"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/obs"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/sched"
)

// newOpencode builds a runner for opencode children with the model and the budget of the two keys. Its
// secret scan has a gate of its own, so that the audit names the model that gets the text.
func newOpencode(cfg *config.Config, modelKey, budgetKey string, slots *sched.Sched, audit *obs.Log, scanner egress.ScanFunc) *opencoderun.Runner {
	gate := &egress.Gate{Scanner: scanner, Audit: audit, Model: cfg.String(modelKey)}

	return &opencoderun.Runner{
		Bin:       cfg.String("explore.bin.opencode"),
		Model:     cfg.String(modelKey),
		ModelKey:  modelKey,
		ConfigDir: cfg.String("opencode_run.config_dir"),
		BudgetUSD: cfg.Float(budgetKey),
		Limit:     slots,
		Grace:     2 * time.Second,
		Check:     gate.CheckText,
	}
}
