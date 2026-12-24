package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// runHook runs a hook of the plugin. It never blocks a tool call: whatever goes wrong, it prints
// nothing and exits 0, and the call goes on unchanged.
func runHook(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) != 1 || args[0] != "advise" {
		fmt.Fprintln(stderr, "usage: aidevassist hook advise   (reads a PreToolUse payload from stdin)")

		return 0
	}

	answer, err := adviseHook(stdin)
	if err != nil {
		fmt.Fprintf(stderr, "aidevassist hook advise: %v\n", err)

		return 0
	}

	if _, err := stdout.Write(answer); err != nil {
		fmt.Fprintf(stderr, "aidevassist hook advise: %v\n", err)
	}

	return 0
}

// adviseHook answers the PreToolUse payload of an advise call with the same input plus the session
// reference. The reference fields the model wrote are dropped first: it could name any session.
func adviseHook(stdin io.Reader) ([]byte, error) {
	var p struct {
		SessionID      string         `json:"session_id"`
		TranscriptPath string         `json:"transcript_path"`
		AgentID        string         `json:"agent_id"`
		Model          string         `json:"model"`
		ToolUseID      string         `json:"tool_use_id"`
		ToolInput      map[string]any `json:"tool_input"`
	}

	if err := json.NewDecoder(io.LimitReader(stdin, maxCLIInput)).Decode(&p); err != nil {
		return nil, fmt.Errorf("read the payload: %w", err)
	}

	if p.ToolInput == nil {
		return nil, errors.New("the payload has no tool_input")
	}

	for name, value := range map[string]string{
		"session_id": p.SessionID, "transcript_path": p.TranscriptPath, "agent_id": p.AgentID, "caller_model": p.Model, "tool_use_id": p.ToolUseID,
	} {
		delete(p.ToolInput, name)

		if value != "" {
			p.ToolInput[name] = value
		}
	}

	return json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName":            "PreToolUse",
		"permissionDecision":       "allow",
		"permissionDecisionReason": "advise only reads and has its own limits",
		"updatedInput":             p.ToolInput,
	}})
}
