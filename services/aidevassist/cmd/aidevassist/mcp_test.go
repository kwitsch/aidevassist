package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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

// callTool calls a tool of the session; the result can still be a tool error.
func callTool(t *testing.T, s *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()

	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}

	return res
}

// structured decodes the structured content of a tool call that must have succeeded into out and
// returns it as JSON.
func structured(t *testing.T, res *mcp.CallToolResult, out any) []byte {
	t.Helper()

	if res.IsError {
		t.Fatalf("tool error: %+v", res.Content)
	}

	raw, err := json.Marshal(res.StructuredContent)
	if err == nil {
		err = json.Unmarshal(raw, out)
	}

	if err != nil {
		t.Fatalf("structured content %s: %v", raw, err)
	}

	return raw
}

func lensArgs(extra map[string]any) map[string]any {
	args := map[string]any{"task": "t", "lenses": []any{map[string]any{"id": "l1", "kind": "text", "query": "a"}}}
	maps.Copy(args, extra)

	return args
}

func TestMCPExploreThroughTheDaemon(t *testing.T) {
	socket := startDaemon(t)
	repo := gitRepo(t, "")

	resolved, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}

	var out api.ExploreOutput

	raw := structured(t, callTool(t, mcpSession(t, socket, repo), front.ToolName, lensArgs(nil)), &out)

	if out.Root != resolved || len(out.Lenses) != 1 || out.Lenses[0].ID != "l1" {
		t.Errorf("output = %s, want root %s and a result for l1", raw, resolved)
	}
}

func TestMCPForeignRootIsAScopeError(t *testing.T) {
	socket := startDaemon(t)
	repo, foreign := gitRepo(t, ""), gitRepo(t, "")

	res := callTool(t, mcpSession(t, socket, repo), front.ToolName, lensArgs(map[string]any{"root": foreign}))
	if !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "scope") {
		t.Errorf("result = %+v, want a tool error with code scope", res)
	}
}

func TestMCPWithoutDaemonIsAToolErrorWithAHint(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "none.sock")

	res := callTool(t, mcpSession(t, socket, gitRepo(t, "")), front.ToolName, lensArgs(nil))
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

	var out api.GateOutput

	raw := structured(t, callTool(t, s, front.GateTool, map[string]any{"question": "Is this ok?", "text": "GOOD"}), &out)
	if out.Verdict != api.VerdictAccept || out.Model != "claude-haiku-5-5" {
		t.Errorf("output = %s, want accept from the claude decision model", raw)
	}
}

func TestMCPSizeThroughTheDaemon(t *testing.T) {
	socket := delegateDaemon(t)

	t.Setenv("AIDEVASSIST_DECIDE_CHILD", "")

	s := mcpSession(t, socket, gitRepo(t, ""))

	var out api.SizeOutput

	raw := structured(t, callTool(t, s, front.SizeTool, map[string]any{"task": "Add a --json flag to the status command"}), &out)
	if out.Size != "M" || out.P != 0.75 || !out.Confident || out.Scale != api.ScaleTask || out.Model != "claude-haiku-5-5" {
		t.Errorf("output = %s, want M from the claude decision model", raw)
	}
}

func TestMCPTriageThroughTheDaemon(t *testing.T) {
	socket, repo := startDaemon(t), triageRepo(t)

	t.Setenv("AIDEVASSIST_DECIDE_CHILD", "")

	var args map[string]any
	if err := json.Unmarshal([]byte(triageCall), &args); err != nil {
		t.Fatal(err)
	}

	wantTriage(t, repo, structured(t, callTool(t, mcpSession(t, socket, repo), front.TriageTool, args), new(api.TriageOutput)))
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

	task := map[string]any{"instructions": "add a test"}

	var out api.LoopOutput

	raw := structured(t, callTool(t, s, front.RunTaskTool, task), &out)
	if out.Backend != "claude_p" || out.Route != "claude" || out.Reason != "subagent" || out.Path != "" || out.Bytes != 0 {
		t.Errorf("output = %s, want the subagent route", raw)
	}

	// The wrapper's session identity reaches the daemon: the same task is refused the second time.
	again := callTool(t, s, front.RunTaskTool, task)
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

// One request at the start gives the switches of advise and of the reports.
func TestMCPReadsBothSwitchesWithOneRequest(t *testing.T) {
	for name, c := range map[string]struct {
		collect string
		reports int
	}{"on": {"true", 1}, "off": {"false", 0}} {
		t.Run(name, func(t *testing.T) {
			var (
				mu   sync.Mutex
				seen []string
			)

			socket := filepath.Join(t.TempDir(), "d.sock")

			ln, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}

			srv := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				seen = append(seen, r.URL.Path)
				mu.Unlock()

				if r.URL.Path != "/v1/config" {
					w.WriteHeader(http.StatusNoContent)

					return
				}

				_, _ = w.Write([]byte(`{"entries":[{"key":"advise.mode","value":"brief"},{"key":"debug.collect","value":` + c.collect + `}]}`))
			})}

			go func() { _ = srv.Serve(ln) }()

			t.Cleanup(func() { _ = srv.Close() })

			ctx := t.Context()

			t.Setenv("CLAUDE_PROJECT_DIR", gitRepo(t, ""))

			serverSide, clientSide := mcp.NewInMemoryTransports()
			done := make(chan error, 1)

			go func() { done <- serveMCP(ctx, socket, serverSide, io.Discard) }()

			s, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, clientSide, nil)
			if err != nil {
				t.Fatal(err)
			}

			list, err := s.ListTools(ctx, nil)
			if err != nil || !slices.ContainsFunc(list.Tools, func(tool *mcp.Tool) bool { return tool.Name == front.AdviseTool }) {
				t.Errorf("advise is not listed (%v)", err)
			}

			if !callTool(t, s, front.GateTool, map[string]any{"question": "q", "txt": "t"}).IsError {
				t.Error("the misspelt call was accepted")
			}

			_ = s.Close()

			// serveMCP waits for the report before it returns.
			if err := <-done; err != nil {
				t.Errorf("serveMCP: %v", err)
			}

			mu.Lock()
			defer mu.Unlock()

			count := func(path string) (n int) {
				for _, p := range seen {
					if p == path {
						n++
					}
				}

				return n
			}

			if count("/v1/config") != 1 || count("/v1/debug/rejected") != c.reports || len(seen) != 1+c.reports {
				t.Errorf("requests = %v, want one for the configuration and %d reports", seen, c.reports)
			}
		})
	}
}

// The plugin for opencode says who the client is: the session id of an outer Claude Code session in the
// environment is not the one of the call.
func TestMCPForOpencodeSendsNoInheritedSession(t *testing.T) {
	for client, want := range map[string]string{"opencode": "", "OpenCode": "outer", "": "outer"} {
		bodies := make(chan string, 1)
		socket := filepath.Join(t.TempDir(), "d.sock")

		ln, err := net.Listen("unix", socket)
		if err != nil {
			t.Fatal(err)
		}

		srv := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/config" {
				_, _ = w.Write([]byte(`{"entries":[]}`))

				return
			}

			raw, _ := io.ReadAll(r.Body)
			bodies <- string(raw)

			_, _ = w.Write([]byte(`{"verdict":"accept","p":0.9,"model":"m"}`))
		})}

		go func() { _ = srv.Serve(ln) }()

		t.Cleanup(func() { _ = srv.Close() })
		t.Setenv("CLAUDE_CODE_SESSION_ID", "outer")
		t.Setenv("AIDEVASSIST_CLIENT", client)

		structured(t, callTool(t, mcpSession(t, socket, gitRepo(t, "")), front.GateTool, map[string]any{"question": "q", "text": "t"}), new(api.GateOutput))

		var req api.DelegateRequest[api.GateInput]
		if err := json.Unmarshal([]byte(<-bodies), &req); err != nil || req.Scope.SessionID != want {
			t.Errorf("%q: session %q (%v), want %q", client, req.Scope.SessionID, err, want)
		}
	}
}
