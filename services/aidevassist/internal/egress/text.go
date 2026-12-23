package egress

import (
	"context"
	"log"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

type callerKey struct{}

type caller struct{ tool, repo string }

// WithCaller records the tool and the repository of a call for the audit line of CheckText.
func WithCaller(ctx context.Context, tool, repo string) context.Context {
	return context.WithValue(ctx, callerKey{}, caller{tool: tool, repo: repo})
}

// CheckText checks a text bound for a remote decision endpoint: the inline allow marker, then
// secrets. It returns nil or a *Blocked and writes one audit line either way. ctx limits the wait.
// ScanSecrets does not apply: egress.gitleaks governs the generative loops, decide.egress the
// decisions.
func (g *Gate) CheckText(ctx context.Context, text string) error {
	by, _ := ctx.Value(callerKey{}).(caller)
	// Every decide.* key is strict, so the source is always the daemon.
	entry := auditEntry{Tool: by.tool, Repo: by.repo, Model: g.Model, Bytes: len(text), Source: api.SourceDaemon}

	blocked := g.checkMarker(text, nil)
	if blocked == nil {
		blocked = g.scanSecrets(ctx, text, nil)
	}

	if blocked != nil {
		entry.Verdict, entry.Check = "blocked", blocked.Check
		if err := g.writeAudit(entry); err != nil {
			log.Printf("egress: audit of a blocked call: %v", err)
		}

		return blocked
	}

	entry.Verdict = "allowed"
	if err := g.writeAudit(entry); err != nil {
		log.Printf("egress: audit: %v", err)

		return &Blocked{Check: "audit", Reason: "the egress audit could not be written"}
	}

	return nil
}
