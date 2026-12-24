package front

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/rpc"
)

func delegateFake() *fakeDaemon {
	return &fakeDaemon{
		gate:  &api.GateOutput{Verdict: api.VerdictAccept, P: 0.9, Model: "m"},
		rank:  &api.RankOutput{Items: []api.RankedItem{{Index: 1, Score: 2, Confidence: 0.5}}, Levels: 5, Model: "m"},
		judge: &api.JudgeOutput{Score: 1, Confidence: 0.5, Level: "mid", Model: "m"},
		size:  &api.SizeOutput{Size: "M", P: 0.75, Confident: true, Probabilities: map[string]float64{"S": 0, "M": 0.75, "L": 0.25, "XL": 0}, Scale: api.ScaleTask, Model: "m"},
		triage: &api.TriageOutput{
			Git:      api.TriageGit{Clean: true, Branch: "feature", Head: "abc"},
			Findings: []api.TriagedFinding{{Index: 0, Where: api.WhereHunk}},
		},
		loop: &api.LoopOutput{Backend: "claude_p", Source: "default", Path: "/repo/.git/aidevassist/out/summarize-x.md"},
	}
}

var validDelegateArgs = map[string]map[string]any{
	GateTool:      {"question": "ok?", "text": "body"},
	RankTool:      {"criterion": "c", "items": []any{"a", "b"}},
	JudgeTool:     {"text": "t", "criterion": "c", "rubric": []any{"lo", "mid"}},
	SizeTool:      {"task": "add a flag", "subsystems": []any{"cli: flags"}, "scale": "task"},
	TriageTool:    {"base": "main", "findings": []any{map[string]any{"source": "code-review", "file": "a.go", "line": 3, "title": "a title"}}},
	SummarizeTool: {"instructions": "the parser", "files": []any{"a.go"}},
	DraftTool:     {"instructions": "a note"},
	RunTaskTool:   {"instructions": "add a test", "files": []any{"a.go"}},
}

func callTool(t *testing.T, s *mcp.ClientSession, name string, args any) *mcp.CallToolResult {
	t.Helper()

	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("call %s: %v", name, err)
	}

	return res
}

func structured(t *testing.T, res *mcp.CallToolResult, out any) {
	t.Helper()

	raw, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatalf("structured content %s: %v", raw, err)
	}
}

func TestDelegateCallsForwardScopeAndInput(t *testing.T) {
	d := delegateFake()
	scope := api.Scope{ProjectDir: "/repo", Client: api.ClientMCP, PID: 7, DecideChild: true}
	s := connect(t, d, scope, "file:///work/a")

	for _, name := range []string{GateTool, RankTool, JudgeTool, SizeTool} {
		if res := callTool(t, s, name, validDelegateArgs[name]); res.IsError {
			t.Fatalf("%s: tool error %+v", name, res.Content)
		}
	}

	var gate api.GateOutput

	structured(t, callTool(t, s, GateTool, validDelegateArgs[GateTool]), &gate)

	if gate != *d.gate {
		t.Errorf("gate structured content = %+v", gate)
	}

	var rank api.RankOutput

	structured(t, callTool(t, s, RankTool, validDelegateArgs[RankTool]), &rank)

	if rank.Levels != 5 || len(rank.Items) != 1 || rank.Items[0].Index != 1 {
		t.Errorf("rank structured content = %+v", rank)
	}

	var judge api.JudgeOutput

	structured(t, callTool(t, s, JudgeTool, validDelegateArgs[JudgeTool]), &judge)

	if judge != *d.judge {
		t.Errorf("judge structured content = %+v", judge)
	}

	var size api.SizeOutput

	structured(t, callTool(t, s, SizeTool, validDelegateArgs[SizeTool]), &size)

	if !reflect.DeepEqual(size, *d.size) {
		t.Errorf("size structured content = %+v", size)
	}

	reqs := d.delegateRequests()
	if len(reqs) != 8 {
		t.Fatalf("daemon got %d delegate requests, want 8", len(reqs))
	}

	g, ok := reqs[0].(api.DelegateRequest[api.GateInput])
	if !ok || g.Input != (api.GateInput{Question: "ok?", Text: "body"}) {
		t.Errorf("gate request = %+v", reqs[0])
	}

	// The scope goes out as it is: delegate tools take texts, so the client's roots are not asked for.
	if g.Scope.ProjectDir != "/repo" || g.Scope.PID != 7 || !g.Scope.DecideChild || g.Scope.Client != api.ClientMCP || len(g.Scope.ExtraDirs) != 0 {
		t.Errorf("gate scope = %+v", g.Scope)
	}

	r, ok := reqs[1].(api.DelegateRequest[api.RankInput])
	if !ok || r.Input.Criterion != "c" || !slices.Equal(r.Input.Items, []string{"a", "b"}) || len(r.Input.Levels) != 0 {
		t.Errorf("rank request = %+v", reqs[1])
	}

	j, ok := reqs[2].(api.DelegateRequest[api.JudgeInput])
	if !ok || j.Input.Text != "t" || !slices.Equal(j.Input.Rubric, []string{"lo", "mid"}) {
		t.Errorf("judge request = %+v", reqs[2])
	}

	z, ok := reqs[3].(api.DelegateRequest[api.SizeInput])
	if !ok || z.Input.Task != "add a flag" || z.Input.Scale != api.ScaleTask || !slices.Equal(z.Input.Subsystems, []string{"cli: flags"}) || z.Scope.ProjectDir != "/repo" {
		t.Errorf("size request = %+v", reqs[3])
	}
}

// The tool works on a root like explore, so the client's roots count.
func TestTriageForwardsTheClientsRoots(t *testing.T) {
	d := delegateFake()
	s := connect(t, d, api.Scope{ProjectDir: "/repo", Client: api.ClientMCP, PID: 7}, "file:///work/a")

	args := map[string]any{"root": "/work/a/r"}
	for k, v := range validDelegateArgs[TriageTool] {
		args[k] = v
	}

	res := callTool(t, s, TriageTool, args)
	if res.IsError {
		t.Fatalf("tool error %+v", res.Content)
	}

	var out api.TriageOutput

	structured(t, res, &out)

	if !reflect.DeepEqual(out, *d.triage) {
		t.Errorf("structured content = %+v, want %+v", out, *d.triage)
	}

	reqs := d.delegateRequests()
	if len(reqs) != 1 {
		t.Fatalf("daemon got %d requests, want 1", len(reqs))
	}

	want := api.DelegateRequest[api.TriageInput]{
		Scope: api.Scope{ProjectDir: "/repo", Client: api.ClientMCP, PID: 7, ExtraDirs: []string{"/work/a"}},
		Input: api.TriageInput{Root: "/work/a/r", Base: "main", Findings: []api.TriageFinding{{Source: "code-review", File: "a.go", Line: 3, Title: "a title"}}},
	}
	if !reflect.DeepEqual(reqs[0], want) {
		t.Errorf("request = %+v\nwant %+v", reqs[0], want)
	}
}

func TestDelegateErrorsBecomeToolErrors(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{&rpc.Error{Status: 502, Code: api.CodeUpstream, Message: "decision model unavailable"}, " failed (upstream): decision model unavailable"},
		{errors.New("boom"), " failed: boom"},
	}

	for _, tc := range cases {
		for _, name := range []string{GateTool, RankTool, JudgeTool, SizeTool, TriageTool, SummarizeTool, DraftTool, RunTaskTool} {
			d := delegateFake()
			d.err = tc.err

			res := callTool(t, connect(t, d, api.Scope{ProjectDir: "/repo"}), name, validDelegateArgs[name])
			if !res.IsError {
				t.Fatalf("%s: want a tool error", name)
			}

			if text := res.Content[0].(*mcp.TextContent).Text; text != name+tc.want {
				t.Errorf("%s: error text %q, want %q", name, text, name+tc.want)
			}
		}
	}
}

// A daemon that answers neither a result nor an error must not take the session down.
func TestDelegateWithoutAnAnswerIsAToolError(t *testing.T) {
	for name, args := range validDelegateArgs {
		res := callTool(t, connect(t, &fakeDaemon{}, api.Scope{ProjectDir: "/repo"}), name, args)
		if !res.IsError || res.Content[0].(*mcp.TextContent).Text != name+" failed: the daemon sent no answer" {
			t.Errorf("%s: %+v, want a tool error", name, res.Content)
		}
	}
}

func TestDelegateInvalidInputNeverReachesTheDaemon(t *testing.T) {
	d := delegateFake()
	s := connect(t, d, api.Scope{ProjectDir: "/repo"})

	cases := map[string]struct {
		tool string
		args any
	}{
		"gate question not a string":     {GateTool, map[string]any{"question": 5, "text": "t"}},
		"gate without text":              {GateTool, map[string]any{"question": "q"}},
		"rank items not a list":          {RankTool, map[string]any{"criterion": "c", "items": "a"}},
		"judge unknown field":            {JudgeTool, map[string]any{"text": "t", "criterion": "c", "rubric": []any{"a"}, "extra": 1}},
		"size without task":              {SizeTool, map[string]any{"scale": "step"}},
		"triage without base":            {TriageTool, map[string]any{"findings": []any{map[string]any{"source": "s", "file": "a.go", "title": "t"}}}},
		"triage finding with a fix":      {TriageTool, map[string]any{"base": "main", "findings": []any{map[string]any{"source": "s", "file": "a.go", "title": "t", "fix": "x"}}}},
		"summarize without instructions": {SummarizeTool, map[string]any{"files": []any{"a.go"}}},
	}

	for name, tc := range cases {
		res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: tc.tool, Arguments: tc.args})
		if err == nil && !res.IsError {
			t.Errorf("%s: accepted", name)
		}
	}

	if n := len(d.delegateRequests()); n != 0 {
		t.Errorf("daemon got %d delegate requests, want 0", n)
	}
}

// A catalog entry replaces the caller's question, so the schema must not require one.
func TestCatalogCallsNeedNoQuestion(t *testing.T) {
	d := delegateFake()
	s := connect(t, d, api.Scope{ProjectDir: "/repo"})

	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{GateTool, map[string]any{"catalog": "e", "text": "t"}},
		{RankTool, map[string]any{"catalog": "e", "context": "a task", "items": []any{"a"}}},
		{JudgeTool, map[string]any{"catalog": "e", "text": "t"}},
	} {
		if res := callTool(t, s, c.tool, c.args); res.IsError {
			t.Fatalf("%s: tool error %+v", c.tool, res.Content)
		}
	}

	reqs := d.delegateRequests()
	if len(reqs) != 3 {
		t.Fatalf("daemon got %d requests, want 3", len(reqs))
	}

	if g, ok := reqs[0].(api.DelegateRequest[api.GateInput]); !ok || g.Input != (api.GateInput{Text: "t", Catalog: "e"}) {
		t.Errorf("gate request = %+v", reqs[0])
	}

	if r, ok := reqs[1].(api.DelegateRequest[api.RankInput]); !ok || r.Input.Catalog != "e" || r.Input.Context != "a task" {
		t.Errorf("rank request = %+v", reqs[1])
	}

	if j, ok := reqs[2].(api.DelegateRequest[api.JudgeInput]); !ok || j.Input.Catalog != "e" || j.Input.Text != "t" {
		t.Errorf("judge request = %+v", reqs[2])
	}

	// The text and the items stay required.
	for tool, args := range map[string]map[string]any{
		GateTool:  {"catalog": "e"},
		RankTool:  {"catalog": "e", "context": "a task"},
		JudgeTool: {"catalog": "e"},
	} {
		res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
		if err == nil && !res.IsError {
			t.Errorf("%s without its text or items: accepted", tool)
		}
	}

	if n := len(d.delegateRequests()); n != 3 {
		t.Errorf("daemon got %d requests, want still 3", n)
	}
}

func TestNewServerBuildsEverySchema(t *testing.T) {
	if NewServer(delegateFake(), api.Scope{ProjectDir: "/repo"}, true, nil) == nil {
		t.Fatal("NewServer returned nil")
	}
}

func TestCatalogNotesExtendTheirTools(t *testing.T) {
	serverSide, clientSide := mcp.NewInMemoryTransports()
	server := NewServer(delegateFake(), api.Scope{ProjectDir: "/repo"}, false, map[string]string{GateTool: " gate note", RankTool: " rank note", JudgeTool: " judge note"})

	go func() { _ = server.Run(context.Background(), serverSide) }()

	s, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(context.Background(), clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = s.Close() })

	list, err := s.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}

	want := map[string]string{
		GateTool:  gateDescription + " gate note",
		RankTool:  rankDescription + " rank note",
		JudgeTool: judgeDescription + " judge note",
	}

	seen := 0

	for _, tool := range list.Tools {
		if w, ok := want[tool.Name]; ok {
			seen++

			if tool.Description != w {
				t.Errorf("%s description = %q, want %q", tool.Name, tool.Description, w)
			}
		} else if strings.Contains(tool.Description, " note") {
			t.Errorf("%s got a catalog note: %q", tool.Name, tool.Description)
		}
	}

	if seen != 3 {
		t.Errorf("%d of gate, rank and judge listed, want 3", seen)
	}
}

func TestLoopToolsForwardScopeAndInput(t *testing.T) {
	d := delegateFake()
	s := connect(t, d, api.Scope{ProjectDir: "/repo", Client: api.ClientMCP, PID: 7, Depth: 1})

	for _, name := range []string{SummarizeTool, DraftTool, RunTaskTool} {
		res := callTool(t, s, name, validDelegateArgs[name])
		if res.IsError {
			t.Fatalf("%s: tool error %+v", name, res.Content)
		}

		var out api.LoopOutput

		structured(t, res, &out)

		if out.Path != d.loop.Path || out.Backend != d.loop.Backend || out.Text != "" {
			t.Errorf("%s structured content = %+v", name, out)
		}
	}

	reqs := d.delegateRequests()
	if len(reqs) != 3 {
		t.Fatalf("daemon got %d requests, want 3", len(reqs))
	}

	sum, ok := reqs[0].(api.DelegateRequest[api.LoopInput])
	if !ok || sum.Input.Instructions != "the parser" || !slices.Equal(sum.Input.Files, []string{"a.go"}) ||
		sum.Scope.ProjectDir != "/repo" || sum.Scope.Depth != 1 || sum.Scope.PID != 7 || sum.Scope.Client != api.ClientMCP {
		t.Errorf("summarize request = %+v", reqs[0])
	}

	draft, ok := reqs[1].(api.DelegateRequest[api.LoopInput])
	if !ok || draft.Input.Instructions != "a note" || len(draft.Input.Files) != 0 {
		t.Errorf("draft request = %+v", reqs[1])
	}

	task, ok := reqs[2].(api.DelegateRequest[api.LoopInput])
	if !ok || task.Input.Instructions != "add a test" || !slices.Equal(task.Input.Files, []string{"a.go"}) ||
		task.Scope.ProjectDir != "/repo" || task.Scope.Depth != 1 || task.Scope.PID != 7 || task.Scope.Client != api.ClientMCP {
		t.Errorf("run_task request = %+v", reqs[2])
	}
}

func TestRunTaskToolHandsTheTaskBackWithoutAChild(t *testing.T) {
	s := connect(t, delegateFake(), api.Scope{ProjectDir: "/repo"})

	list, err := s.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}

	var tool *mcp.Tool

	for _, tl := range list.Tools {
		if tl.Name == RunTaskTool {
			tool = tl
		}
	}

	if tool == nil {
		t.Fatalf("no %s tool listed", RunTaskTool)
	}

	if tool.Annotations == nil || tool.Annotations.ReadOnlyHint || tool.Annotations.IdempotentHint {
		t.Errorf("run_task annotations = %+v, want neither readOnly nor idempotent", tool.Annotations)
	}

	if tool.Description != runTaskDescription || strings.Contains(tool.Description, "claude -p") ||
		!strings.Contains(tool.Description, `reason "subagent"`) || !strings.Contains(tool.Description, "as a subagent") || !strings.Contains(tool.Description, "must not call run_task") ||
		!strings.Contains(tool.Description, "the daemon refuses the same task from this session for 30 minutes") ||
		!strings.Contains(tool.Description, `reason "policy" of the route backend`) {
		t.Errorf("run_task description = %q", tool.Description)
	}

	in, _ := json.Marshal(tool.InputSchema)
	if !strings.Contains(string(in), "What to do: the summary's focus, the draft's task, or the task to carry out.") {
		t.Errorf("run_task input schema lacks the instructions text: %s", in)
	}
}

// Every tool offers the optional note and passes on what the daemon puts there.
func TestEveryToolOffersAndPassesOnTheNote(t *testing.T) {
	const note = "the project file is not trusted"

	d := delegateFake()
	d.out = sampleOutput()
	d.advise = &api.AdviseOutput{Status: api.AdviseOK, CallsLeft: 1}
	d.out.Note, d.gate.Note, d.rank.Note, d.judge.Note, d.size.Note, d.triage.Note, d.loop.Note, d.advise.Note = note, note, note, note, note, note, note, note

	args := map[string]any{ToolName: validArgs, AdviseTool: map[string]any{"stage": "plan", "question": "q"}}
	for name, a := range validDelegateArgs {
		args[name] = a
	}

	s := adviseSession(t, d, true)

	list, err := s.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}

	if len(list.Tools) != 10 || len(args) != 10 {
		t.Fatalf("%d tools listed, %d with arguments; want 10", len(list.Tools), len(args))
	}

	for _, tool := range list.Tools {
		var schema struct {
			Properties map[string]any `json:"properties"`
			Required   []string       `json:"required"`
		}

		raw, err := json.Marshal(tool.OutputSchema)
		if err == nil {
			err = json.Unmarshal(raw, &schema)
		}

		if err != nil {
			t.Fatalf("%s: output schema: %v", tool.Name, err)
		}

		if _, ok := schema.Properties["note"]; !ok || slices.Contains(schema.Required, "note") {
			t.Errorf("%s: want an optional note in the output schema: %s", tool.Name, raw)
		}

		res := callTool(t, s, tool.Name, args[tool.Name])

		var out struct {
			Note string `json:"note"`
		}

		structured(t, res, &out)

		if res.IsError || out.Note != note {
			t.Errorf("%s: note %q in the structured content, want %q", tool.Name, out.Note, note)
		}
	}
}
