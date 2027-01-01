package front

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

// forged is an advise call in which the model wrote all reference fields.
func forged() map[string]any {
	return map[string]any{"stage": "plan", "question": "q", "session_id": "s", "transcript_path": "/t", "agent_id": "a", "caller_model": "m", "tool_use_id": "u"}
}

func callMeta(t *testing.T, s *mcp.ClientSession, name string, args any, meta mcp.Meta) *mcp.CallToolResult {
	t.Helper()

	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Meta: meta, Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}

	return res
}

func TestAnOpencodeCallCarriesItsOwnSession(t *testing.T) {
	for name, c := range map[string]struct {
		opencode bool
		meta     mcp.Meta
		session  string
	}{
		"key":            {false, mcp.Meta{"ai.opencode/sessionID": "ses_1"}, "ses_1"},
		"client only":    {true, nil, ""},
		"both":           {true, mcp.Meta{"ai.opencode/sessionID": "ses_2"}, "ses_2"},
		"no string":      {false, mcp.Meta{"ai.opencode/sessionID": 7}, ""},
		"an empty value": {false, mcp.Meta{"ai.opencode/sessionID": ""}, ""},
	} {
		d := delegateFake()
		d.out, d.advise = sampleOutput(), &api.AdviseOutput{Status: api.AdviseOK}
		s := openSession(t, d, sessionOptions{scope: api.Scope{ProjectDir: "/repo", SessionID: "env"}, opencode: c.opencode, advise: true})

		callMeta(t, s, AdviseTool, forged(), c.meta)
		callMeta(t, s, GateTool, validDelegateArgs[GateTool], c.meta)
		callMeta(t, s, ToolName, validArgs, c.meta)

		advise, _ := d.delegateRequests()[0].(api.DelegateRequest[api.AdviseInput])
		if in := advise.Input; in.SessionID+in.TranscriptPath+in.AgentID+in.CallerModel+in.ToolUseID != "" || in.Question != "q" || advise.Scope.SessionID != c.session {
			t.Errorf("%s: advise = %+v", name, advise)
		}

		gate, _ := d.delegateRequests()[1].(api.DelegateRequest[api.GateInput])
		if explore := d.requests()[0]; gate.Scope.SessionID != c.session || explore.Scope.SessionID != c.session || explore.Scope.ProjectDir != "/repo" {
			t.Errorf("%s: gate %+v, explore %+v", name, gate.Scope, explore.Scope)
		}
	}
}

func TestOtherCallsKeepTheirFields(t *testing.T) {
	d := &fakeDaemon{advise: &api.AdviseOutput{Status: api.AdviseOK}}
	callMeta(t, adviseSession(t, d, true), AdviseTool, forged(), mcp.Meta{"other/key": "x"})

	req, _ := d.delegateRequests()[0].(api.DelegateRequest[api.AdviseInput])
	if in := req.Input; req.Scope.SessionID != "env" || in.SessionID != "s" || in.TranscriptPath != "/t" || in.AgentID != "a" || in.CallerModel != "m" || in.ToolUseID != "u" {
		t.Errorf("request = %+v", req)
	}
}

func TestARefusedOpencodeCallIsReportedWithoutTheFields(t *testing.T) {
	refused := forged()
	refused["txt"] = "a text"

	for name, c := range map[string]struct {
		tool     string
		meta     mcp.Meta
		session  string
		stripped bool
	}{
		"opencode advise": {AdviseTool, mcp.Meta{metaSession: "ses_1"}, "ses_1", true},
		"opencode gate":   {GateTool, mcp.Meta{metaSession: "ses_1"}, "ses_1", false},
		"other advise":    {AdviseTool, nil, "s", false},
	} {
		d := delegateFake()
		s, wait := reporting(t, d, true)

		if !callMeta(t, s, c.tool, refused, c.meta).IsError {
			t.Fatalf("%s: the call was accepted", name)
		}

		wait()

		if len(d.rejected) != 1 {
			t.Fatalf("%s: %d reports", name, len(d.rejected))
		}

		r := d.rejected[0]

		var args map[string]any
		if err := json.Unmarshal(r.Arguments, &args); err != nil || args["txt"] != "a text" || r.Scope.SessionID != c.session || r.Scope.ExtraDirs != nil {
			t.Errorf("%s: report = %+v, %v", name, r, err)
		}

		if _, there := args["session_id"]; there == c.stripped {
			t.Errorf("%s: arguments = %s", name, r.Arguments)
		}
	}
}

func TestWithoutReferences(t *testing.T) {
	for in, want := range map[string]string{
		`{"a": 1,  "SESSION_ID":"s" , "b" : {"session_id":"kept"}}`:                                           `{"a": 1,"b" : {"session_id":"kept"}}`,
		`{"session_id":"s","transcript_path":1,"agent_id":null,"caller_model":[1,2],"tool_use_id":{"x":"}"}}`: `{}`,
		`{"se` + "\\u0073" + `sion_id":"s","x":"\u00e4,"}`:                                                    `{"x":"\u00e4,"}`,
		"{\"\u017fession_id\":1,\"session_id\":2,\"q\":\"z\"}":                                                `{"q":"z"}`,
		`{"a":1}`: `{"a":1}`,
		`[1]`:     `[1]`,
		`"text"`:  `"text"`,
		``:        ``,
	} {
		if got := string(withoutReferences(json.RawMessage(in))); got != want {
			t.Errorf("withoutReferences(%s) = %s, want %s", in, got, want)
		}
	}
}

func TestTheLoopToolsNameBothChildren(t *testing.T) {
	if !strings.Contains(summarizeDescription, "(a claude -p or opencode run child, the external LLM") {
		t.Errorf("description = %q", summarizeDescription)
	}
}
