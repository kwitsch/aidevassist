package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/front"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gates"
)

// mcpSession serves the wrapper for a project on an in-memory transport and returns the client side.
func mcpSession(t *testing.T, socket, project string) *mcp.ClientSession {
	t.Helper()

	t.Setenv("CLAUDE_PROJECT_DIR", project)

	ctx, cancel := context.WithCancel(context.Background())
	serverSide, clientSide := mcp.NewInMemoryTransports()
	done := make(chan error, 1)

	go func() { done <- serveMCP(ctx, socket, serverSide, io.Discard) }()

	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = session.Close()

		cancel()

		if err := <-done; err != nil {
			t.Errorf("serveMCP: %v", err)
		}
	})

	return session
}

func callExplore(t *testing.T, s *mcp.ClientSession, args map[string]any) *mcp.CallToolResult {
	t.Helper()

	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "explore", Arguments: args})
	if err != nil {
		t.Fatal(err)
	}

	return res
}

func lensArgs(extra map[string]any) map[string]any {
	args := map[string]any{"task": "t", "lenses": []any{map[string]any{"id": "l1", "kind": "text", "query": "a"}}}
	for k, v := range extra {
		args[k] = v
	}

	return args
}

func TestMCPExploreThroughTheDaemon(t *testing.T) {
	socket := startDaemon(t)
	repo := gitRepo(t, "")

	real, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}

	res := callExplore(t, mcpSession(t, socket, repo), lensArgs(nil))
	if res.IsError {
		t.Fatalf("tool error: %+v", res.Content)
	}

	var out api.ExploreOutput

	raw, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}

	if out.Root != real || len(out.Lenses) != 1 || out.Lenses[0].ID != "l1" {
		t.Errorf("output = %s, want root %s and a result for l1", raw, real)
	}
}

func TestMCPForeignRootIsAScopeError(t *testing.T) {
	socket := startDaemon(t)
	repo, foreign := gitRepo(t, ""), gitRepo(t, "")

	res := callExplore(t, mcpSession(t, socket, repo), lensArgs(map[string]any{"root": foreign}))
	if !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "scope") {
		t.Errorf("result = %+v, want a tool error with code scope", res)
	}
}

func TestMCPWithoutDaemonIsAToolErrorWithAHint(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "none.sock")

	res := callExplore(t, mcpSession(t, socket, gitRepo(t, "")), lensArgs(nil))
	if !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "systemctl --user status aidevassist.socket") {
		t.Errorf("result = %+v, want a tool error with the systemd hint", res)
	}
}

func TestMCPUsage(t *testing.T) {
	if code, _, _ := exec1(t, "mcp", "extra"); code != exitUsage {
		t.Errorf("exit %d, want %d", code, exitUsage)
	}
}

func TestMCPGateThroughTheDaemon(t *testing.T) {
	socket := delegateDaemon(t)

	t.Setenv("AIDEVASSIST_DECIDE_CHILD", "")

	s := mcpSession(t, socket, gitRepo(t, ""))

	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "gate", Arguments: map[string]any{"question": "Is this ok?", "text": "GOOD"}})
	if err != nil {
		t.Fatal(err)
	}

	if res.IsError {
		t.Fatalf("tool error: %+v", res.Content)
	}

	var out api.GateOutput

	raw, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(raw, &out); err != nil || out.Verdict != api.VerdictAccept || out.Model != "claude-haiku-5-5" {
		t.Errorf("output = %s (%v), want accept from the claude decision model", raw, err)
	}
}

func TestMCPSizeThroughTheDaemon(t *testing.T) {
	socket := delegateDaemon(t)

	t.Setenv("AIDEVASSIST_DECIDE_CHILD", "")

	s := mcpSession(t, socket, gitRepo(t, ""))

	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "size", Arguments: map[string]any{"task": "Add a --json flag to the status command"}})
	if err != nil {
		t.Fatal(err)
	}

	if res.IsError {
		t.Fatalf("tool error: %+v", res.Content)
	}

	var out api.SizeOutput

	raw, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(raw, &out); err != nil || out.Size != "M" || out.P != 0.75 || !out.Confident || out.Scale != api.ScaleTask || out.Model != "claude-haiku-5-5" {
		t.Errorf("output = %s (%v), want M from the claude decision model", raw, err)
	}
}

func TestMCPTriageThroughTheDaemon(t *testing.T) {
	socket, repo := startDaemon(t), triageRepo(t)

	t.Setenv("AIDEVASSIST_DECIDE_CHILD", "")

	var args map[string]any
	if err := json.Unmarshal([]byte(triageCall), &args); err != nil {
		t.Fatal(err)
	}

	res, err := mcpSession(t, socket, repo).CallTool(context.Background(), &mcp.CallToolParams{Name: front.TriageTool, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}

	if res.IsError {
		t.Fatalf("tool error: %+v", res.Content)
	}

	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}

	wantTriage(t, repo, raw)
}

// A session learns the catalog from the tool descriptions, also while the daemon is down.
func TestMCPDescriptionsNameTheCatalog(t *testing.T) {
	s := mcpSession(t, filepath.Join(t.TempDir(), "none.sock"), gitRepo(t, ""))

	list, err := s.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}

	descriptions := map[string]string{}
	for _, tool := range list.Tools {
		descriptions[tool.Name] = tool.Description
	}

	for _, e := range gates.All() {
		if d := descriptions[e.Tool]; !strings.Contains(d, e.Name+" ("+e.Description+")") {
			t.Errorf("the description of %s lacks %s: %q", e.Tool, e.Name, d)
		}
	}
}

// Spec criterion 5: a stdio session lists run_task and gets the handoff in claude_p mode.
func TestMCPRunTaskHandsTheTaskBack(t *testing.T) {
	bin, log := recordingClaude(t)
	socket := startDaemonWith(t, fmt.Sprintf("[explore.bin]\nclaude = %q\n", bin))

	t.Setenv("AIDEVASSIST_DECIDE_CHILD", "")
	t.Setenv("EXPLORE_DEPTH", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "mcp-test-session")

	s := mcpSession(t, socket, gitRepo(t, ""))

	list, err := s.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}

	var tool *mcp.Tool

	for _, tl := range list.Tools {
		if tl.Name == "run_task" {
			tool = tl
		}
	}

	if tool == nil || tool.Annotations == nil || tool.Annotations.ReadOnlyHint || tool.Annotations.IdempotentHint {
		t.Fatalf("run_task tool = %+v, want it listed, neither readOnly nor idempotent", tool)
	}

	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "run_task", Arguments: map[string]any{"instructions": "add a test"}})
	if err != nil {
		t.Fatal(err)
	}

	if res.IsError {
		t.Fatalf("tool error: %+v", res.Content)
	}

	var out api.LoopOutput

	raw, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(raw, &out); err != nil || out.Backend != "claude_p" || out.Route != "claude" || out.Reason != "subagent" || out.Path != "" || out.Bytes != 0 {
		t.Errorf("output = %s (%v), want the subagent route", raw, err)
	}

	// The wrapper's session identity reaches the daemon: the same task is refused the second time.
	again, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "run_task", Arguments: map[string]any{"instructions": "add a test"}})
	if err != nil {
		t.Fatal(err)
	}

	if !again.IsError || !strings.Contains(again.Content[0].(*mcp.TextContent).Text, "already handed back") {
		t.Errorf("repeat = %+v, want a tool error that refuses it", again.Content)
	}

	if _, err := os.Stat(log); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the claude stand-in ran for run_task (%v)", err)
	}
}

// The tool advise costs context in every session, so it is only listed when it is switched on.
func TestMCPOffersAdviseWhenItIsOn(t *testing.T) {
	repo := gitRepo(t, "")

	for name, c := range map[string]struct {
		socket string
		want   bool
	}{
		"off":       {startDaemon(t), false},
		"on":        {startDaemonWith(t, "[advise]\nmode = \"brief\"\n"), true},
		"no daemon": {filepath.Join(t.TempDir(), "none.sock"), false},
	} {
		list, err := mcpSession(t, c.socket, repo).ListTools(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}

		got := false
		for _, tool := range list.Tools {
			got = got || tool.Name == "advise"
		}

		if got != c.want {
			t.Errorf("%s: advise listed = %v, want %v", name, got, c.want)
		}
	}
}
