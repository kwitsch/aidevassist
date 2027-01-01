package egress

import (
	"context"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

type callerKey struct{}

type caller struct{ tool, repo string }

// WithCaller records the tool and the repository of a call for the audit line of CheckText.
func WithCaller(ctx context.Context, tool, repo string) context.Context {
	return context.WithValue(ctx, callerKey{}, caller{tool: tool, repo: repo})
}

// CheckText scans a text bound for a remote decision endpoint or for an opencode child for secrets.
// It returns nil or a *Blocked and writes one audit line either way. ctx limits the wait.
// ScanSecrets does not apply: egress.scan_secrets governs the generative loops, decide.egress the
// decisions; neither switches the scan for an opencode child off.
func (g *Gate) CheckText(ctx context.Context, text string) error {
	by, _ := ctx.Value(callerKey{}).(caller)
	// Every decide.* key is strict, so the source is always the daemon.
	entry := auditEntry{Tool: by.tool, Repo: by.repo, Model: g.Model, Bytes: len(text), Source: api.SourceDaemon}

	// A nil *Blocked must not become a non-nil error.
	if blocked := g.conclude(entry, g.scanSecrets(ctx, text, nil)); blocked != nil {
		return blocked
	}

	return nil
}
