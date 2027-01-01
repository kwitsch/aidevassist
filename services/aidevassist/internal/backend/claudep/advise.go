package claudep

import (
	"context"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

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
