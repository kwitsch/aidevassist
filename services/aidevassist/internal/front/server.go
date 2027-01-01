package front

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/rpc"
)

// ToolName is the name of the explore tool.
const ToolName = "explore"

const toolDescription = "Explore a code repository with several lenses at once (definitions, references, callers, " +
	"impact, text search, outline) and get compact evidence: places in files, never source text. " +
	"Use it instead of many separate searches. " +
	"To find what a change touches, pass only the task: the daemon then plans the lenses itself (see `plan` in the answer)."

// Daemon answers the tool calls of a session; *rpc.Client implements it.
type Daemon interface {
	Explore(ctx context.Context, req api.ExploreRequest) (*api.ExploreOutput, error)
	Gate(ctx context.Context, req api.DelegateRequest[api.GateInput]) (*api.GateOutput, error)
	Rank(ctx context.Context, req api.DelegateRequest[api.RankInput]) (*api.RankOutput, error)
	Judge(ctx context.Context, req api.DelegateRequest[api.JudgeInput]) (*api.JudgeOutput, error)
	Size(ctx context.Context, req api.DelegateRequest[api.SizeInput]) (*api.SizeOutput, error)
	Triage(ctx context.Context, req api.DelegateRequest[api.TriageInput]) (*api.TriageOutput, error)
	Summarize(ctx context.Context, req api.DelegateRequest[api.LoopInput]) (*api.LoopOutput, error)
	Draft(ctx context.Context, req api.DelegateRequest[api.LoopInput]) (*api.LoopOutput, error)
	RunTask(ctx context.Context, req api.DelegateRequest[api.LoopInput]) (*api.LoopOutput, error)
	Advise(ctx context.Context, req api.DelegateRequest[api.AdviseInput]) (*api.AdviseOutput, error)
	Rejected(ctx context.Context, req api.RejectedCall) error
}

// NewServer returns the MCP server of one session with the tools explore, gate, rank, judge, size,
// triage, summarize, draft and run_task. Each call goes to the daemon with the session's scope;
// explore and triage extend it by the client's roots. The server holds no domain logic. With advise
// the server also offers the tool advise and says in its instructions when to use it. With opencode
// every call counts as one of an opencode session. catalog holds, per tool name, a text that is
// appended to the description of gate, rank and judge; nil adds nothing. With report the server tells
// the daemon about calls it refused itself; wait returns when those reports are done, at the latest
// after a second.
func NewServer(d Daemon, scope api.Scope, opencode, advise bool, catalog map[string]string, report bool) (server *mcp.Server, wait func()) {
	opts := &mcp.ServerOptions{}
	if advise {
		opts.Instructions = adviseInstructions
	}

	server = mcp.NewServer(&mcp.Implementation{Name: "aidevassist", Version: api.Build().Version}, opts)

	t := &session{scope: scope, opencode: opencode}

	mcp.AddTool(server, &mcp.Tool{
		Name:         ToolName,
		Description:  toolDescription,
		Annotations:  &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
		InputSchema:  inputSchema(),
		OutputSchema: outputSchema(),
	}, handler(ToolName, t.rooted, d.Explore))

	addDelegate(server, GateTool, gateDescription+catalog[GateTool], gateOutputSchema(), true, t.fixed, d.Gate)
	addDelegate(server, RankTool, rankDescription+catalog[RankTool], schemaFor[api.RankOutput]("rank output"), true, t.fixed, d.Rank)
	addDelegate(server, JudgeTool, judgeDescription+catalog[JudgeTool], schemaFor[api.JudgeOutput]("judge output"), true, t.fixed, d.Judge)
	addDelegate(server, SizeTool, sizeDescription, schemaFor[api.SizeOutput]("size output"), true, t.fixed, d.Size)

	// Not through addDelegate: triage works on a root, and the same tree and input give the same answer.
	mcp.AddTool(server, &mcp.Tool{
		Name:         TriageTool,
		Description:  triageDescription,
		Annotations:  &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
		InputSchema:  schemaFor[api.TriageInput]("triage input"),
		OutputSchema: triageOutputSchema(),
	}, handler(TriageTool, t.rooted, d.Triage))

	addDelegate(server, SummarizeTool, summarizeDescription, schemaFor[api.LoopOutput]("summarize output"), false, t.fixed, d.Summarize)
	addDelegate(server, DraftTool, draftDescription, schemaFor[api.LoopOutput]("draft output"), false, t.fixed, d.Draft)
	addDelegate(server, RunTaskTool, runTaskDescription, schemaFor[api.LoopOutput]("run_task output"), false, t.fixed, d.RunTask)

	if advise {
		addAdvise(server, t, d.Advise)
	}

	if !report {
		return server, func() {}
	}

	r := &reporter{send: d.Rejected, scope: t.fixed, opencode: t.fromOpencode}
	server.AddReceivingMiddleware(r.middleware)

	return server, r.wait
}

// session holds the scope of one session and the roots its client reported.
type session struct {
	scope api.Scope
	// opencode is set when the client of the session is opencode.
	opencode bool

	// rootsMu guards rootsDone and extraDirs.
	rootsMu   sync.Mutex
	rootsDone bool
	extraDirs []string
}

// fromOpencode reports whether a call comes from an opencode session, and the id of that session, ""
// when the call names none.
func (s *session) fromOpencode(req *mcp.CallToolRequest) (id string, ok bool) {
	var value any

	if req.Params != nil {
		value, ok = req.Params.Meta[metaSession]
	}

	id, _ = value.(string)

	return id, ok || s.opencode
}

// fixed is the session's scope. For a call from opencode the session id is the one opencode sends: the
// environment can hold the id of another session.
func (s *session) fixed(_ context.Context, req *mcp.CallToolRequest) api.Scope {
	scope := s.scope
	if id, ok := s.fromOpencode(req); ok {
		scope.SessionID = id
	}

	return scope
}

// rooted is the session's scope, extended by the client's roots.
func (s *session) rooted(ctx context.Context, req *mcp.CallToolRequest) api.Scope {
	scope := s.fixed(ctx, req)
	scope.ExtraDirs = s.roots(ctx, req.Session)

	return scope
}

// roots asks the client for its roots and keeps the answer. A client without the capability or the
// protocol era from 2026-07-28 on (no standalone roots/list; the multi round-trip replacement is not
// used) leave the scope at the project directory. So does an error, for this call only: a cancelled
// first call must not cost the session its extra directories, so the next call asks again.
func (s *session) roots(ctx context.Context, ss *mcp.ServerSession) []string {
	s.rootsMu.Lock()
	defer s.rootsMu.Unlock()

	if s.rootsDone || ss == nil {
		return s.extraDirs
	}

	init := ss.InitializeParams()
	if init == nil || init.Capabilities == nil || init.Capabilities.RootsV2 == nil { //nolint:staticcheck // roots are an addition to CLAUDE_PROJECT_DIR (spec §5)
		s.rootsDone = true

		return nil
	}

	res, err := ss.ListRoots(ctx, nil) //nolint:staticcheck // roots are an addition to CLAUDE_PROJECT_DIR (spec §5)
	if err != nil {
		return nil
	}

	for _, r := range res.Roots {
		if p := fileURIPath(r.URI); p != "" {
			s.extraDirs = append(s.extraDirs, p)
		}
	}

	s.rootsDone = true

	return s.extraDirs
}

// describe turns a client error of tool into the text of a tool error. rpc errors for an
// unreachable daemon already carry the systemd hint.
func describe(tool string, err error) string {
	if rpcErr, ok := errors.AsType[*rpc.Error](err); ok {
		return fmt.Sprintf("%s failed (%s): %s", tool, rpcErr.Code, rpcErr.Message)
	}

	return tool + " failed: " + err.Error()
}

// fileURIPath returns the cleaned absolute path of a file:// URI, or "" for anything else.
func fileURIPath(uri string) string {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" || (u.Host != "" && u.Host != "localhost") || !strings.HasPrefix(u.Path, "/") {
		return ""
	}

	return path.Clean(u.Path)
}

// inputSchema is inferred from the Go type; the lens kind gets an explicit enum because inference
// does not know the constants.
func inputSchema() *jsonschema.Schema {
	schema := schemaFor[api.ExploreInput]("explore input")

	if kind := property(schema.Properties["lenses"].Items, "kind"); kind != nil {
		for _, k := range api.Kinds() {
			kind.Enum = append(kind.Enum, string(k))
		}
	}

	return schema
}

func outputSchema() *jsonschema.Schema {
	schema := schemaFor[api.ExploreOutput]("explore output")

	lens := schema.Properties["lenses"].Items

	if kind := property(lens, "kind"); kind != nil {
		for _, k := range api.Kinds() {
			if k != api.KindAuto {
				kind.Enum = append(kind.Enum, string(k))
			}
		}
	}

	if status := property(lens, "status"); status != nil {
		for _, st := range []api.LensStatus{api.LensResolved, api.LensPartial, api.LensUnresolved, api.LensError} {
			status.Enum = append(status.Enum, string(st))
		}
	}

	return schema
}

func property(s *jsonschema.Schema, name string) *jsonschema.Schema {
	if s == nil {
		return nil
	}

	return s.Properties[name]
}
