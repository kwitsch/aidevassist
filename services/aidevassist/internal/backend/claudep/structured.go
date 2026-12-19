package claudep

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
)

// EnvDecideChild marks a decision child; a decision request from such a child is refused.
const EnvDecideChild = "AIDEVASSIST_DECIDE_CHILD"

// Structured runs one schema-constrained answer: no tools, no MCP servers, no setting sources,
// no session file, cwd a private empty temporary directory removed afterwards, prompt on stdin.
// It returns the envelope's structured_output.
func (r *Runner) Structured(ctx context.Context, system, user string, schema []byte) (json.RawMessage, error) {
	dir, err := os.MkdirTemp("", "aidevassist-decide-")
	if err != nil {
		return nil, fmt.Errorf("temporary directory: %w", err)
	}

	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			log.Printf("claude decision child: removing %s: %v", dir, err)
		}
	}()

	out, err := r.run(ctx, dir, decideEnv(os.Environ()), r.structuredArgs(system, schema), user)
	if err != nil {
		return nil, err
	}

	return structuredOutput(out)
}

// structuredArgs is the argv of a decision child.
func (r *Runner) structuredArgs(system string, schema []byte) []string {
	args := []string{"-p", "--output-format", "json", "--json-schema", string(schema), "--system-prompt", system,
		"--no-session-persistence", "--strict-mcp-config", "--setting-sources=", "--tools="}
	if r.Model != "" {
		args = append(args, "--model", r.Model)
	}

	if r.BudgetUSD > 0 {
		args = append(args, "--max-budget-usd", strconv.FormatFloat(r.BudgetUSD, 'f', -1, 64))
	}

	return args
}

// decideEnv is base without CLAUDECODE and with the decision child marker.
func decideEnv(base []string) []string {
	env := make([]string, 0, len(base)+1)

	for _, kv := range base {
		if strings.HasPrefix(kv, "CLAUDECODE=") {
			continue
		}

		env = append(env, kv)
	}

	return append(env, EnvDecideChild+"=1")
}

// structuredOutput reads the structured_output of a claude JSON envelope.
func structuredOutput(raw []byte) (json.RawMessage, error) {
	var env struct {
		IsError          bool            `json:"is_error"`
		Result           string          `json:"result"`
		StructuredOutput json.RawMessage `json:"structured_output"`
	}

	if err := json.Unmarshal(bytes.TrimSpace(raw), &env); err != nil {
		return nil, errors.New("claude answered something other than JSON")
	}

	if env.IsError {
		return nil, errors.New("claude reported an error" + tail(env.Result))
	}

	if len(env.StructuredOutput) == 0 || string(env.StructuredOutput) == "null" {
		return nil, errors.New("claude's answer holds no structured_output")
	}

	return env.StructuredOutput, nil
}
