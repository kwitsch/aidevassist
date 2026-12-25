package front

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/rpc"
)

var reportScope = api.Scope{ProjectDir: "/repo", Client: api.ClientMCP, PID: 7, SessionID: "s"}

// misspelt is a call the schema refuses.
var misspelt = map[string]any{"question": "q", "txt": "a text"}

func reporting(t *testing.T, d *fakeDaemon, on bool) (*mcp.ClientSession, func()) {
	t.Helper()

	var wait func()

	s := openSession(t, d, sessionOptions{scope: reportScope, report: on, wait: &wait, advise: true, version: legacyProtocol, roots: []string{"file:///work/a"}})

	return s, wait
}

func TestRefusalsAreReportedOnce(t *testing.T) {
	d := delegateFake()
	s, wait := reporting(t, d, true)

	res := callTool(t, s, GateTool, misspelt)
	if !res.IsError {
		t.Fatal("the misspelt call was accepted")
	}

	if _, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "no_such_tool", Arguments: map[string]any{"a": 1}}); err == nil {
		t.Fatal("the unknown tool was accepted")
	}

	wait()

	if len(d.rejected) != 2 {
		t.Fatalf("%d reports, want 2: %+v", len(d.rejected), d.rejected)
	}

	byTool := map[string]api.RejectedCall{}
	for _, r := range d.rejected {
		byTool[r.Tool] = r
	}

	gate := byTool[GateTool]
	if gate.Scope.PID != 7 || gate.Scope.SessionID != "s" || gate.Scope.ExtraDirs != nil || gate.Error != res.Content[0].(*mcp.TextContent).Text || gate.Truncated {
		t.Errorf("report = %+v", gate)
	}

	var args map[string]any
	if err := json.Unmarshal(gate.Arguments, &args); err != nil || args["txt"] != "a text" {
		t.Errorf("arguments = %s, %v", gate.Arguments, err)
	}

	if unknown := byTool["no_such_tool"]; !strings.Contains(unknown.Error, "no_such_tool") {
		t.Errorf("report = %+v", unknown)
	}

	// After wait began nothing is reported any more.
	callTool(t, s, GateTool, misspelt)
	wait()

	if len(d.rejected) != 2 {
		t.Errorf("%d reports after wait", len(d.rejected))
	}
}

func TestNoReportWithTheSwitchOffOrAfterTheDaemonWasAsked(t *testing.T) {
	off := delegateFake()
	s, wait := reporting(t, off, false)
	callTool(t, s, GateTool, misspelt)
	wait()

	failing := delegateFake()
	failing.err = &rpc.Error{Status: 502, Code: api.CodeUpstream, Message: "down"}
	s, wait = reporting(t, failing, true)

	for _, name := range []string{GateTool, TriageTool, SummarizeTool} {
		if !callTool(t, s, name, validDelegateArgs[name]).IsError {
			t.Errorf("%s: want a tool error", name)
		}
	}

	callTool(t, s, AdviseTool, map[string]any{"stage": "plan", "question": "q"})
	callTool(t, s, ToolName, validArgs)
	wait()

	if len(off.rejected)+len(failing.rejected) != 0 {
		t.Errorf("reports = %+v, %+v; want none", off.rejected, failing.rejected)
	}
}

func TestAFailingReportChangesNothing(t *testing.T) {
	d := delegateFake()
	want, _ := reporting(t, d, false)
	text := callTool(t, want, GateTool, misspelt).Content[0].(*mcp.TextContent).Text

	d.rejectErr = errors.New("daemon gone")
	s, wait := reporting(t, d, true)

	if res := callTool(t, s, GateTool, misspelt); !res.IsError || res.Content[0].(*mcp.TextContent).Text != text {
		t.Errorf("result = %+v, want %q", res.Content, text)
	}

	wait()
}

func TestAHangingReportDelaysNothing(t *testing.T) {
	d := delegateFake()
	d.rejectHang = true
	s, wait := reporting(t, d, true)

	begin := time.Now()
	callTool(t, s, GateTool, misspelt)

	if took := time.Since(begin); took > 700*time.Millisecond {
		t.Errorf("the result took %v", took)
	}

	begin = time.Now()
	wait()

	if took := time.Since(begin); took > 1500*time.Millisecond {
		t.Errorf("wait took %v, want at most 1 s", took)
	}
}

func TestOversizedReportsAreMarked(t *testing.T) {
	big := json.RawMessage(`"` + strings.Repeat("a", maxReport) + `"`)

	got, ok := fitted(api.RejectedCall{Tool: "gate", Arguments: big, Error: "e"})
	if !ok || !got.Truncated || string(got.Arguments) != `{"omittedBytes":1048578}` || got.Error != "e" {
		t.Errorf("arguments: %v, %.100s", ok, got.Arguments)
	}

	got, ok = fitted(api.RejectedCall{Tool: "gate", Arguments: big, Error: strings.Repeat("e", maxReport)})
	if !ok || !got.Truncated || got.Error != `{"omittedBytes":1048576}` {
		t.Errorf("error: %v, %.100s", ok, got.Error)
	}

	if _, ok = fitted(api.RejectedCall{Tool: strings.Repeat("t", maxReport)}); ok {
		t.Error("a report that stays too large is not sent")
	}

	small := api.RejectedCall{Tool: "gate", Arguments: json.RawMessage(`{}`), Error: "e"}
	if got, ok = fitted(small); !ok || got.Truncated || string(got.Arguments) != `{}` {
		t.Errorf("small = %+v", got)
	}
}

func TestAnOversizedRefusalIsReportedWithAMarker(t *testing.T) {
	d := delegateFake()
	s, wait := reporting(t, d, true)

	args := map[string]any{"question": "q", "txt": strings.Repeat("a", maxReport)}
	if !callTool(t, s, GateTool, args).IsError {
		t.Fatal("the misspelt call was accepted")
	}

	wait()

	if len(d.rejected) != 1 {
		t.Fatalf("%d reports, want 1", len(d.rejected))
	}

	got := d.rejected[0]

	var marker struct {
		Bytes int `json:"omittedBytes"`
	}

	if err := json.Unmarshal(got.Arguments, &marker); err != nil || marker.Bytes <= maxReport || !got.Truncated {
		t.Errorf("arguments = %.100s, truncated %v, %v", got.Arguments, got.Truncated, err)
	}
}
