package lens

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/claudep"
)

const backendClaudeP = "claude_p"

// Finding is one location a concept lens got from the agent.
type Finding = claudep.Finding

// Concept answers concept lenses with an agent. Nil in Env means the mode is off. deny are the
// patterns relative to root that the agent must not read.
type Concept interface {
	Ask(ctx context.Context, root, task, query string, deny []string) ([]Finding, error)
}

// runConcept answers one concept lens. Inside an agent that explore started (Depth > 0) it starts
// no further agent.
func (e *Env) runConcept(ctx context.Context, p Params, l api.Lens, res api.LensResult) api.LensResult {
	switch {
	case p.Depth > 0:
		res.Gaps = append(res.Gaps, "concept lenses cannot be nested: this call comes from an agent started by explore")

		return res
	case e.Concept == nil:
		res.Gaps = append(res.Gaps, "concept lenses are off: set explore.concept.mode = \"claude_p\"")

		return res
	}

	timeout := p.Timeout
	if p.ConceptTimeout > 0 {
		timeout = p.ConceptTimeout
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	found, err := e.Concept.Ask(ctx, p.Root, p.Task, l.Query, p.Classes.C3)
	if err != nil {
		res.Status = api.LensError
		res.Gaps = append(res.Gaps, clip(reason(err, timeout)))

		return res
	}

	res.Backends = append(res.Backends, backendClaudeP)

	var secret hidden

	dropped := 0

	for _, f := range found {
		if !filepath.IsLocal(f.Path) || f.Line < 1 {
			dropped++

			continue
		}

		if secret.drop(p, f.Path) {
			continue
		}

		role := f.Role
		if role == "" {
			role = "related"
		}

		res.Evidence = append(res.Evidence, api.Evidence{Path: f.Path, Line: f.Line, Symbol: f.Symbol, Role: clipTo(role, 40), Via: backendClaudeP})
	}

	res.Total = len(res.Evidence)

	if p.EvidenceLimit > 0 && len(res.Evidence) > p.EvidenceLimit {
		res.Evidence, res.Truncated, res.Next = res.Evidence[:p.EvidenceLimit], true, "refine"
	}

	if dropped > 0 {
		res.Gaps = append(res.Gaps, fmt.Sprintf("%d findings dropped: not a line inside the root", dropped))
	}

	if gap := secret.gap(); gap != "" {
		res.Gaps = append(res.Gaps, clip(gap))
	}

	if len(res.Evidence) > 0 {
		res.Status = api.LensResolved
		res.Gaps = append(res.Gaps, "locations come from an agent's reading, not from an index: verify before relying on them")
	} else if dropped == 0 && secret.n == 0 {
		res.Gaps = append(res.Gaps, "the agent named no finding")
	}

	return res
}

// clipTo cuts s to at most n bytes, between two characters.
func clipTo(s string, n int) string {
	if len(s) > n {
		return strings.ToValidUTF8(s[:n], "")
	}

	return s
}
