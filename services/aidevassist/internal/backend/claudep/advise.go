package claudep

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

// Consult is one question to a reviewer model.
type Consult struct {
	// Dir is the working directory: the repository.
	Dir string
	// Model and Effort select the reviewer; they replace the runner's model.
	Model, Effort string
	MaxTurns      int
	// Transcript forks the session of this file: the reviewer sees its conversation and has no tools.
	// Empty starts a new conversation with read-only tools.
	Transcript string
	// ConfigDir is CLAUDE_CONFIG_DIR of the child, "" for Claude Code's default.
	ConfigDir string
	Input     string
	Schema    []byte
	// Deny are patterns relative to Dir that the reviewer must not read; a fork has no tools and ignores them.
	Deny []string
}

// Reply is the answer of a consult.
type Reply struct {
	// Structured follows the schema; empty when the child answered in prose, which is in Text.
	Structured json.RawMessage
	Text       string
	// Model is the model that answered, "" when the envelope does not name the requested one.
	Model string
	// CostUSD is what that model cost.
	CostUSD float64
}

// Consult asks a reviewer. No settings, plugins, hooks or MCP servers are loaded and no session
// file is written; a forked session stays as it is.
func (r *Runner) Consult(ctx context.Context, c Consult) (*Reply, error) {
	env := append(decideEnv(os.Environ()), api.EnvDepth+"=1")
	if c.ConfigDir != "" {
		env = append(env, "CLAUDE_CONFIG_DIR="+c.ConfigDir)
	}

	if c.Transcript != "" {
		// A long conversation must not be compacted before the question is answered.
		env = append(env, "CLAUDE_CODE_AUTO_COMPACT_WINDOW=1000000")
	}

	out, err := r.run(ctx, c.Dir, env, r.consultArgs(c), c.Input)
	if err != nil {
		return nil, err
	}

	return reply(out, c.Model)
}

func (r *Runner) consultArgs(c Consult) []string {
	args := []string{"-p", "--output-format", "json", "--json-schema", string(c.Schema), "--no-session-persistence",
		"--strict-mcp-config", "--setting-sources=", "--disable-slash-commands", "--permission-mode", "dontAsk",
		"--model", c.Model, "--effort", c.Effort}

	if c.Transcript != "" {
		args = append(args, "--resume", c.Transcript, "--fork-session", "--tools=")
	} else {
		args = append(args, "--tools", "Read,Grep,Glob", "--max-turns", strconv.Itoa(c.MaxTurns))
	}

	args = append(args, r.budgetArgs()...)

	if c.Transcript == "" {
		args = append(args, denyArgs(c.Deny)...)
	}

	return args
}

func reply(raw []byte, requested string) (*Reply, error) {
	env, err := open(raw)
	if err != nil {
		return nil, err
	}

	out := &Reply{Text: env.Result, Structured: env.structured()}

	// A forked session also lists the models of the conversation so far.
	for _, name := range slices.Sorted(maps.Keys(env.ModelUsage)) {
		if strings.Contains(name, requested) {
			out.Model, out.CostUSD = name, env.ModelUsage[name].CostUSD
		}
	}

	return out, nil
}
