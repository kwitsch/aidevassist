package front

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

func adviseSession(t *testing.T, d Daemon, on bool) *mcp.ClientSession {
	t.Helper()

	serverSide, clientSide := mcp.NewInMemoryTransports()

	go func() {
		_ = NewServer(d, api.Scope{ProjectDir: "/repo", SessionID: "env"}, on, nil).Run(context.Background(), serverSide)
	}()

	s, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "0"}, nil).Connect(context.Background(), clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = s.Close() })

	return s
}

func adviseTool(t *testing.T, s *mcp.ClientSession) *mcp.Tool {
	t.Helper()

	list, err := s.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}

	for _, tool := range list.Tools {
		if tool.Name == AdviseTool {
			return tool
		}
	}

	return nil
}

func TestAdviseIsOfferedOnlyWhenItIsOn(t *testing.T) {
	off := adviseSession(t, &fakeDaemon{}, false)
	if adviseTool(t, off) != nil || off.InitializeResult().Instructions != "" {
		t.Error("advise is offered although it is off")
	}

	on := adviseSession(t, &fakeDaemon{}, true)

	tool := adviseTool(t, on)
	if tool == nil || tool.Meta["anthropic/alwaysLoad"] != true || !tool.Annotations.ReadOnlyHint {
		t.Fatalf("tool = %+v", tool)
	}

	// Claude Code cuts longer instructions.
	if in := on.InitializeResult().Instructions; !strings.Contains(in, "stage verify") || len(in) > 4096 {
		t.Errorf("instructions = %d bytes", len(in))
	}
}

func TestAdviseForwardsScopeAndInput(t *testing.T) {
	d := &fakeDaemon{advise: &api.AdviseOutput{Status: api.AdviseOK, Advice: "a", CallsLeft: 3}}

	res := callTool(t, adviseSession(t, d, true), AdviseTool, map[string]any{"stage": "plan", "question": "q", "session_id": "s", "caller_model": "m"})

	var out api.AdviseOutput

	structured(t, res, &out)

	if res.IsError || out.Advice != "a" || out.CallsLeft != 3 {
		t.Errorf("result = %+v", res)
	}

	req, ok := d.delegateRequests()[0].(api.DelegateRequest[api.AdviseInput])
	if !ok || req.Scope.SessionID != "env" || req.Input.SessionID != "s" || req.Input.CallerModel != "m" || req.Input.Question != "q" {
		t.Errorf("request = %+v", d.delegateRequests()[0])
	}
}
