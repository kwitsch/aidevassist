package front

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/rpc"
)

// fakeDaemon records the requests it gets and answers with fixed results.
type fakeDaemon struct {
	mu   sync.Mutex
	reqs []api.ExploreRequest
	out  *api.ExploreOutput
	err  error
	// block makes Explore wait for the context.
	block   bool
	started chan struct{}
	ctxErr  chan error

	// delegated records the delegate requests in order; gate, rank, judge, size, triage, summarize, draft and run_task answer them.
	delegated []any
	gate      *api.GateOutput
	rank      *api.RankOutput
	judge     *api.JudgeOutput
	size      *api.SizeOutput
	triage    *api.TriageOutput
	loop      *api.LoopOutput
	advise    *api.AdviseOutput

	// rejected holds the reports of refused calls; rejectErr answers them, rejectHang waits for their context.
	rejected   []api.RejectedCall
	rejectErr  error
	rejectHang bool
}

func (f *fakeDaemon) Rejected(ctx context.Context, req api.RejectedCall) error {
	f.mu.Lock()
	f.rejected = append(f.rejected, req)
	f.mu.Unlock()

	if f.rejectHang {
		<-ctx.Done()

		return ctx.Err()
	}

	return f.rejectErr
}

func (f *fakeDaemon) Explore(ctx context.Context, req api.ExploreRequest) (*api.ExploreOutput, error) {
	f.mu.Lock()
	f.reqs = append(f.reqs, req)
	f.mu.Unlock()

	if f.block {
		close(f.started)
		<-ctx.Done()
		f.ctxErr <- ctx.Err()

		return nil, ctx.Err()
	}

	return f.out, f.err
}

func (f *fakeDaemon) Advise(_ context.Context, req api.DelegateRequest[api.AdviseInput]) (*api.AdviseOutput, error) {
	f.record(req)

	return f.advise, f.err
}

func (f *fakeDaemon) record(req any) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.delegated = append(f.delegated, req)
}

func (f *fakeDaemon) Gate(_ context.Context, req api.DelegateRequest[api.GateInput]) (*api.GateOutput, error) {
	f.record(req)

	return f.gate, f.err
}

func (f *fakeDaemon) Rank(_ context.Context, req api.DelegateRequest[api.RankInput]) (*api.RankOutput, error) {
	f.record(req)

	return f.rank, f.err
}

func (f *fakeDaemon) Judge(_ context.Context, req api.DelegateRequest[api.JudgeInput]) (*api.JudgeOutput, error) {
	f.record(req)

	return f.judge, f.err
}

func (f *fakeDaemon) Size(_ context.Context, req api.DelegateRequest[api.SizeInput]) (*api.SizeOutput, error) {
	f.record(req)

	return f.size, f.err
}

func (f *fakeDaemon) Triage(_ context.Context, req api.DelegateRequest[api.TriageInput]) (*api.TriageOutput, error) {
	f.record(req)

	return f.triage, f.err
}

func (f *fakeDaemon) Summarize(_ context.Context, req api.DelegateRequest[api.LoopInput]) (*api.LoopOutput, error) {
	f.record(req)

	return f.loop, f.err
}

func (f *fakeDaemon) Draft(_ context.Context, req api.DelegateRequest[api.LoopInput]) (*api.LoopOutput, error) {
	f.record(req)

	return f.loop, f.err
}

func (f *fakeDaemon) RunTask(_ context.Context, req api.DelegateRequest[api.LoopInput]) (*api.LoopOutput, error) {
	f.record(req)

	return f.loop, f.err
}

func (f *fakeDaemon) requests() []api.ExploreRequest {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]api.ExploreRequest(nil), f.reqs...)
}

func (f *fakeDaemon) delegateRequests() []any {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]any(nil), f.delegated...)
}

func sampleOutput() *api.ExploreOutput {
	return &api.ExploreOutput{
		Root:  "/repo",
		Head:  "abc",
		Index: api.IndexState{Reason: "none"},
		Lenses: []api.LensResult{{
			ID: "a", Kind: api.KindText, Status: api.LensUnresolved, Backends: []string{},
			Evidence: []api.Evidence{}, Gaps: []string{"no backend"},
		}},
		Daemon: api.DaemonInfo{Version: "test"},
	}
}

// legacyProtocol is the last protocol version with a standalone roots/list request.
const legacyProtocol = "2025-11-25"

// sessionOptions vary the server and the client of a test session.
type sessionOptions struct {
	scope    api.Scope
	opencode bool
	// version is the protocol version the client asks for; empty means the client's default.
	version string
	advise  bool
	catalog map[string]string
	roots   []string
	// receive wraps the handler of the client for requests of the server; nil leaves it as it is.
	receive mcp.Middleware
	report  bool
	// wait receives the wait function of the server.
	wait *func()
}

// openSession serves d to a client on an in-memory transport and returns the client side.
func openSession(t *testing.T, d Daemon, o sessionOptions) *mcp.ClientSession {
	t.Helper()

	ctx := context.Background()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()

	server, wait := NewServer(d, o.scope, o.opencode, o.advise, o.catalog, o.report)
	if o.wait != nil {
		*o.wait = wait
	}

	go func() { _ = server.Run(ctx, serverTransport) }()

	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	for _, r := range o.roots {
		client.AddRoots(&mcp.Root{URI: r}) //nolint:staticcheck // the wrapper reads roots from clients of the older protocol era
	}

	if o.receive != nil {
		client.AddReceivingMiddleware(o.receive)
	}

	var opts *mcp.ClientSessionOptions
	if o.version != "" {
		opts = &mcp.ClientSessionOptions{ProtocolVersion: o.version}
	}

	session, err := client.Connect(ctx, clientTransport, opts)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	t.Cleanup(func() { _ = session.Close() })

	return session
}

// connect opens a session of the protocol era that still asks for roots.
func connect(t *testing.T, d Daemon, scope api.Scope, roots ...string) *mcp.ClientSession {
	t.Helper()

	return openSession(t, d, sessionOptions{scope: scope, version: legacyProtocol, roots: roots})
}

// findTool returns the listed tool of that name, or nil.
func findTool(t *testing.T, s *mcp.ClientSession, name string) *mcp.Tool {
	t.Helper()

	list, err := s.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}

	for _, tool := range list.Tools {
		if tool.Name == name {
			return tool
		}
	}

	return nil
}

var validArgs = map[string]any{
	"task":   "find it",
	"lenses": []any{map[string]any{"id": "a", "kind": "text", "query": "x"}},
}

func TestToolListing(t *testing.T) {
	s := connect(t, &fakeDaemon{out: sampleOutput()}, api.Scope{ProjectDir: "/repo"})

	list, err := s.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}

	tools := map[string]*mcp.Tool{}
	names := []string{}

	for _, tool := range list.Tools {
		tools[tool.Name] = tool
		names = append(names, tool.Name)
	}

	slices.Sort(names)

	if strings.Join(names, ",") != "draft,explore,gate,judge,rank,run_task,size,summarize,triage" {
		t.Fatalf("tools = %v, want draft, explore, gate, judge, rank, run_task, size, summarize and triage", names)
	}

	tool := tools[ToolName]
	if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint || !tool.Annotations.IdempotentHint {
		t.Errorf("explore annotations = %+v, want readOnly and idempotent", tool.Annotations)
	}

	in, _ := json.Marshal(tool.InputSchema)
	for _, kind := range api.Kinds() {
		if !strings.Contains(string(in), `"`+string(kind)+`"`) {
			t.Errorf("input schema lacks kind %q: %s", kind, in)
		}
	}

	out, _ := json.Marshal(tool.OutputSchema)
	for _, status := range []api.LensStatus{api.LensResolved, api.LensPartial, api.LensUnresolved, api.LensError} {
		if !strings.Contains(string(out), `"`+string(status)+`"`) {
			t.Errorf("output schema lacks status %q: %s", status, out)
		}
	}

	if !strings.Contains(string(out), `"more":{"description":"Further declarations of an outlined file`) {
		t.Errorf("output schema lacks the field more: %s", out)
	}

	descriptions := map[string]string{
		GateTool:  "Ask the decision model a yes/no question about a text and get accept, reject or uncertain, using the daemon's gate thresholds.",
		RankTool:  "Order up to 64 short items by how well each meets a criterion, scored by the decision model.",
		JudgeTool: "Score a text against an ordered rubric of 2 to 10 levels with the decision model.",
		SizeTool:  "Say how large a task is (S, M, L or XL) or, with scale \"step\", how complex one plan step is (trivial, standard or complex), as picked by the decision model. confident is false when the probability of the answer is below 0.5: keep the answer or judge yourself.",
	}

	for name, want := range descriptions {
		tool := tools[name]
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint || tool.Annotations.IdempotentHint {
			t.Errorf("%s annotations = %+v, want readOnly and not idempotent", name, tool.Annotations)
		}

		if tool.Description != want {
			t.Errorf("%s description = %q", name, tool.Description)
		}

		if tool.InputSchema == nil || tool.OutputSchema == nil {
			t.Errorf("%s has no input or output schema", name)
		}
	}

	gateOut, _ := json.Marshal(tools[GateTool].OutputSchema)
	for _, v := range []string{api.VerdictAccept, api.VerdictReject, api.VerdictUncertain} {
		if !strings.Contains(string(gateOut), `"`+v+`"`) {
			t.Errorf("gate output schema lacks verdict %q: %s", v, gateOut)
		}
	}

	triageTool := tools[TriageTool]
	if triageTool.Annotations == nil || !triageTool.Annotations.ReadOnlyHint || !triageTool.Annotations.IdempotentHint {
		t.Errorf("triage annotations = %+v, want readOnly and idempotent", triageTool.Annotations)
	}

	if triageTool.Description != triageDescription || !strings.Contains(triageTool.Description, "no model is asked") {
		t.Errorf("triage description = %q", triageTool.Description)
	}

	triageOut, _ := json.Marshal(triageTool.OutputSchema)
	for _, where := range []string{api.WhereHunk, api.WhereNear, api.WhereFile, api.WhereOutside} {
		if !strings.Contains(string(triageOut), `"`+where+`"`) {
			t.Errorf("triage output schema lacks %q: %s", where, triageOut)
		}
	}

	loopDescriptions := map[string]string{SummarizeTool: summarizeDescription, DraftTool: draftDescription, RunTaskTool: runTaskDescription}

	for name, want := range loopDescriptions {
		tool := tools[name]
		if tool.Annotations == nil || tool.Annotations.ReadOnlyHint || tool.Annotations.IdempotentHint {
			t.Errorf("%s annotations = %+v, want neither readOnly nor idempotent", name, tool.Annotations)
		}

		if tool.Description != want || !strings.Contains(want, ".git/aidevassist/out/") || !strings.Contains(want, `route "claude"`) || !strings.Contains(want, `reason "policy"`) {
			t.Errorf("%s description = %q", name, tool.Description)
		}

		out, _ := json.Marshal(tool.OutputSchema)
		for _, field := range []string{`"path"`, `"route"`, `"check"`, `"fallback"`} {
			if !strings.Contains(string(out), field) {
				t.Errorf("%s output schema lacks %s: %s", name, field, out)
			}
		}
	}
}

func TestCallForwardsScopeAndInputAndReturnsStructuredContent(t *testing.T) {
	d := &fakeDaemon{out: sampleOutput()}
	scope := api.Scope{ProjectDir: "/repo", Client: api.ClientMCP, PID: 7, Depth: 1}
	s := connect(t, d, scope)

	res := callTool(t, s, ToolName, validArgs)
	if res.IsError {
		t.Fatalf("unexpected tool error: %+v", res.Content)
	}

	reqs := d.requests()
	if len(reqs) != 1 {
		t.Fatalf("daemon got %d requests, want 1", len(reqs))
	}

	got := reqs[0]
	if got.Scope.ProjectDir != "/repo" || got.Scope.PID != 7 || got.Scope.Depth != 1 || got.Scope.Client != api.ClientMCP {
		t.Errorf("scope = %+v, want %+v", got.Scope, scope)
	}

	if got.Input.Task != "find it" || len(got.Input.Lenses) != 1 || got.Input.Lenses[0].Kind != api.KindText {
		t.Errorf("input = %+v", got.Input)
	}

	var out api.ExploreOutput

	raw, _ := json.Marshal(res.StructuredContent)
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}

	if out.Root != "/repo" || len(out.Lenses) != 1 || out.Lenses[0].ID != "a" {
		t.Errorf("structured content = %s", raw)
	}
}

func TestDaemonErrorsBecomeToolErrors(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want []string
	}{
		{"scope", &rpc.Error{Status: 403, Code: api.CodeScope, Message: "root is outside the session"}, []string{"scope", "root is outside the session"}},
		{"protocol", &rpc.Error{Status: 409, Code: api.CodeProtocol, Message: "restart the session"}, []string{"protocol", "restart the session"}},
		{"unreachable", fmt.Errorf("%w at /x: no such file; check `systemctl --user status aidevassist.socket`", rpc.ErrUnavailable), []string{"daemon not reachable", "systemctl --user status aidevassist.socket"}},
		{"other", errors.New("boom"), []string{"boom"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := connect(t, &fakeDaemon{err: tc.err}, api.Scope{ProjectDir: "/repo"})

			res := callTool(t, s, ToolName, validArgs)
			if !res.IsError {
				t.Fatal("want a tool error")
			}

			text := res.Content[0].(*mcp.TextContent).Text
			for _, w := range tc.want {
				if got := strings.Count(text, w); got != 1 {
					t.Errorf("error text %q has %q %d times, want once", text, w, got)
				}
			}
		})
	}
}

func TestInvalidInputNeverReachesTheDaemon(t *testing.T) {
	d := &fakeDaemon{out: sampleOutput()}
	s := connect(t, d, api.Scope{ProjectDir: "/repo"})

	for name, args := range map[string]any{
		"missing task":  map[string]any{"lenses": validArgs["lenses"]},
		"unknown kind":  map[string]any{"task": "t", "lenses": []any{map[string]any{"id": "a", "kind": "bogus", "query": "x"}}},
		"unknown field": map[string]any{"task": "t", "lenses": validArgs["lenses"], "extra": 1},
	} {
		res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "explore", Arguments: args})
		if err == nil && !res.IsError {
			t.Errorf("%s: accepted", name)
		}
	}

	if n := len(d.requests()); n != 0 {
		t.Errorf("daemon got %d requests, want 0", n)
	}
}

func TestRootsBecomeExtraDirsOnce(t *testing.T) {
	d := &fakeDaemon{out: sampleOutput()}
	s := connect(t, d, api.Scope{ProjectDir: "/repo"}, "file:///work/a", "file:///work/b%20c", "https://example.com/x", "file:///repo/../w/rel")

	callTool(t, s, ToolName, validArgs)
	callTool(t, s, ToolName, validArgs)

	reqs := d.requests()
	if len(reqs) != 2 {
		t.Fatalf("want 2 requests, got %d", len(reqs))
	}

	want := []string{"/w/rel", "/work/a", "/work/b c"} // the client lists roots in its own order, sorted here
	for i, r := range reqs {
		if got := slices.Sorted(slices.Values(r.Scope.ExtraDirs)); strings.Join(got, "|") != strings.Join(want, "|") {
			t.Errorf("request %d ExtraDirs = %v, want %v", i, r.Scope.ExtraDirs, want)
		}
	}
}

// A first roots/list that fails, as with a cancelled call, must not leave the session without the
// client's directories for good.
func TestRootsAreAskedAgainAfterAFailedAnswer(t *testing.T) {
	var asked atomic.Int32

	failFirst := func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method == "roots/list" && asked.Add(1) == 1 {
				return nil, errors.New("not now")
			}

			return next(ctx, method, req)
		}
	}

	d := &fakeDaemon{out: sampleOutput()}
	s := openSession(t, d, sessionOptions{scope: api.Scope{ProjectDir: "/repo"}, version: legacyProtocol, roots: []string{"file:///work/a"}, receive: failFirst})

	for range 3 {
		if res := callTool(t, s, ToolName, validArgs); res.IsError {
			t.Fatalf("tool error: %+v", res.Content)
		}
	}

	reqs := d.requests()
	if len(reqs) != 3 {
		t.Fatalf("want 3 requests, got %d", len(reqs))
	}

	if dirs := reqs[0].Scope.ExtraDirs; len(dirs) != 0 {
		t.Errorf("ExtraDirs of the call whose roots/list failed = %v, want none", dirs)
	}

	for i, r := range reqs[1:] {
		if !slices.Equal(r.Scope.ExtraDirs, []string{"/work/a"}) {
			t.Errorf("ExtraDirs of call %d = %v, want /work/a", i+2, r.Scope.ExtraDirs)
		}
	}

	// The successful answer is kept: the third call does not ask again.
	if n := asked.Load(); n != 2 {
		t.Errorf("roots/list was asked %d times, want 2", n)
	}
}

func TestNewProtocolEraSkipsRootsButStillWorks(t *testing.T) {
	d := &fakeDaemon{out: sampleOutput()}
	s := openSession(t, d, sessionOptions{scope: api.Scope{ProjectDir: "/repo"}, version: "2026-07-28", roots: []string{"file:///work/a"}})

	if res := callTool(t, s, ToolName, validArgs); res.IsError {
		t.Fatalf("tool error: %+v", res.Content)
	}

	if dirs := d.requests()[0].Scope.ExtraDirs; len(dirs) != 0 {
		t.Errorf("ExtraDirs = %v, want none", dirs)
	}
}

func TestNoRootsCapabilityMeansNoExtraDirs(t *testing.T) {
	d := &fakeDaemon{out: sampleOutput()}
	s := connect(t, d, api.Scope{ProjectDir: "/repo"})

	if res := callTool(t, s, ToolName, validArgs); res.IsError {
		t.Fatalf("tool error: %+v", res.Content)
	}

	if dirs := d.requests()[0].Scope.ExtraDirs; len(dirs) != 0 {
		t.Errorf("ExtraDirs = %v, want none", dirs)
	}
}

func TestCancellingTheCallCancelsTheDaemonRequest(t *testing.T) {
	d := &fakeDaemon{block: true, started: make(chan struct{}), ctxErr: make(chan error, 1)}
	s := connect(t, d, api.Scope{ProjectDir: "/repo"})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		defer close(done)

		_, _ = s.CallTool(ctx, &mcp.CallToolParams{Name: "explore", Arguments: validArgs})
	}()

	<-d.started
	cancel()

	select {
	case err := <-d.ctxErr:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("daemon context error = %v, want canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the daemon request was not cancelled")
	}

	<-done
}

func TestFileURIPaths(t *testing.T) {
	cases := map[string]string{
		"file:///a/b":       "/a/b",
		"file:///a/b%20c":   "/a/b c",
		"file:///a/../b":    "/b",
		"file://host/a":     "",
		"https://x/a":       "",
		"file:relative":     "",
		"::not a uri":       "",
		"":                  "",
		"file:///":          "/",
		"file:///a/b/":      "/a/b",
		"FILE:///upper/a":   "/upper/a",
		"file:///a?query=1": "/a",
	}

	for uri, want := range cases {
		if got := fileURIPath(uri); got != want {
			t.Errorf("fileURIPath(%q) = %q, want %q", uri, got, want)
		}
	}
}

// The model only knows the input from its schema: a field without a description is guessed at.
func TestExploreInputDescribesEveryField(t *testing.T) {
	var check func(path string, s *jsonschema.Schema)

	check = func(path string, s *jsonschema.Schema) {
		for name, p := range s.Properties {
			if p.Description == "" {
				t.Errorf("%s%s has no description", path, name)
			}

			check(path+name+".", p)

			if p.Items != nil {
				check(path+name+"[].", p.Items)
			}
		}
	}

	schema := inputSchema()
	check("", schema)

	if root := schema.Properties["root"].Description; !strings.Contains(root, "worktree") {
		t.Errorf("root = %q, want the advice for subagents in a worktree", root)
	}
}
