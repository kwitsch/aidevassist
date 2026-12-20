// Package loop runs the generative loops of the daemon's tools. The backend of each call follows
// the egress policy: claude_p runs a `claude -p` child in the repository, and when that child fails
// the controlling session is told to do the work itself ({route:"claude"}). external is checked by
// the egress gate; in this milestone it then stops and sends nothing.
package loop

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/claudep"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/egress"
)

var (
	// ErrExternalNotImplemented is the D3 state of the external backend: every egress check ran
	// and passed, and nothing was sent.
	ErrExternalNotImplemented = errors.New("loop: backend external is not implemented yet (milestone D4); the egress checks passed and nothing was sent")
	// ErrInvalidRequest is a request the loop refuses before any child or check runs.
	ErrInvalidRequest = errors.New("loop: invalid request")
)

// RouteClaude tells the caller that claude_p failed and the controlling session does the work.
const RouteClaude = "claude"

// Request is one generative call.
type Request struct {
	// Prompt is required.
	Prompt string
	// Files are paths relative to the repository root.
	Files []string
}

// Result is the answer of one generative call.
type Result struct {
	Backend string `json:"backend"`          // claude_p or external
	Source  string `json:"source"`           // the egress decision's source
	Text    string `json:"text,omitempty"`   // the answer
	Route   string `json:"route,omitempty"`  // RouteClaude when claude_p failed
	Reason  string `json:"reason,omitempty"` // timeout, canceled or failed
}

// Loop runs generative calls. Claude is shared with the concept lenses; Gate is the egress gate of
// the same configuration.
type Loop struct {
	Claude *claudep.Runner
	Gate   *egress.Gate
}

// Run validates the request, picks the backend through the egress policy and runs it. It adds no
// deadline of its own: ctx must carry one.
func (l *Loop) Run(ctx context.Context, eff *api.EffectiveConfig, req Request) (*Result, error) {
	if err := validate(eff, req); err != nil {
		return nil, err
	}

	d := l.Gate.Policy(eff)

	if d.Backend != egress.BackendExternal {
		text, err := l.Claude.Generate(ctx, eff.Home, claudePrompt(req))
		if err != nil {
			reason := failureClass(err)
			// The error text is never logged: claude's stderr or an error result can echo the payload.
			log.Printf("loop: claude_p failed (%s)", reason)

			return &Result{Backend: egress.BackendClaudeP, Source: d.Source, Route: RouteClaude, Reason: reason}, nil
		}

		return &Result{Backend: egress.BackendClaudeP, Source: d.Source, Text: text}, nil
	}

	if _, err := l.Gate.Check(ctx, eff, egress.Payload{Text: req.Prompt, Files: req.Files}); err != nil {
		return nil, err
	}

	return nil, ErrExternalNotImplemented
}

func validate(eff *api.EffectiveConfig, req Request) error {
	switch {
	case eff == nil:
		return fmt.Errorf("%w: no effective configuration", ErrInvalidRequest)
	case eff.Home == "":
		return fmt.Errorf("%w: no repository", ErrInvalidRequest)
	case strings.TrimSpace(req.Prompt) == "":
		return fmt.Errorf("%w: empty prompt", ErrInvalidRequest)
	}

	for _, p := range req.Files {
		if !filepath.IsLocal(p) || p != filepath.Clean(p) {
			return fmt.Errorf("%w: invalid file path %q", ErrInvalidRequest, p)
		}
	}

	return nil
}

// failureClass is the reason of a failed claude_p child.
func failureClass(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	default:
		return "failed"
	}
}

// claudePrompt is the prompt plus the list of files the child reads with its own tools.
func claudePrompt(req Request) string {
	if len(req.Files) == 0 {
		return req.Prompt
	}

	var b strings.Builder

	b.WriteString(req.Prompt)
	b.WriteString("\n\nFiles (relative to the current directory):\n")

	for _, p := range req.Files {
		b.WriteString("- " + p + "\n")
	}

	return b.String()
}
