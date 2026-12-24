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
}

// NewServer returns the MCP server of one session with the tools explore, gate, rank, judge, size,
// triage, summarize, draft and run_task. Each call goes to the daemon with the session's scope;
// explore and triage extend it by the client's roots. The server holds no domain logic. With advise
// the server also offers the tool advise and says in its instructions when to use it. catalog holds,
// per tool name, a text that is appended to the description of gate, rank and judge; nil adds nothing.
func NewServer(d Daemon, scope api.Scope, advise bool, catalog map[string]string) *mcp.Server {
	opts := &mcp.ServerOptions{}
	if advise {
		opts.Instructions = adviseInstructions
	}

	server := mcp.NewServer(&mcp.Implementation{Name: "aidevassist", Version: api.Build().Version}, opts)

	t := &session{daemon: d, scope: scope}

	mcp.AddTool(server, &mcp.Tool{
		Name:         ToolName,
		Description:  toolDescription,
		Annotations:  &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
		InputSchema:  inputSchema(),
		OutputSchema: outputSchema(),
	}, t.explore)

	addDelegate(server, GateTool, gateDescription+catalog[GateTool], gateOutputSchema(), true, scope, d.Gate)
	addDelegate(server, RankTool, rankDescription+catalog[RankTool], schemaFor[api.RankOutput]("rank output"), true, scope, d.Rank)
	addDelegate(server, JudgeTool, judgeDescription+catalog[JudgeTool], schemaFor[api.JudgeOutput]("judge output"), true, scope, d.Judge)
	addDelegate(server, SizeTool, sizeDescription, schemaFor[api.SizeOutput]("size output"), true, scope, d.Size)

	// Not through addDelegate: triage works on a root, and the same tree and input give the same answer.
	mcp.AddTool(server, &mcp.Tool{
		Name:         TriageTool,
		Description:  triageDescription,
		Annotations:  &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
		InputSchema:  schemaFor[api.TriageInput]("triage input"),
		OutputSchema: triageOutputSchema(),
	}, t.triage)

	addDelegate(server, SummarizeTool, summarizeDescription, schemaFor[api.LoopOutput]("summarize output"), false, scope, d.Summarize)
	addDelegate(server, DraftTool, draftDescription, schemaFor[api.LoopOutput]("draft output"), false, scope, d.Draft)
	addDelegate(server, RunTaskTool, runTaskDescription, schemaFor[api.LoopOutput]("run_task output"), false, scope, d.RunTask)

	if advise {
		addAdvise(server, scope, d.Advise)
	}

	return server
}

type session struct {
	daemon Daemon
	scope  api.Scope

	rootsOnce sync.Once
	extraDirs []string
}

func (s *session) explore(ctx context.Context, req *mcp.CallToolRequest, in api.ExploreInput) (*mcp.CallToolResult, api.ExploreOutput, error) {
	scope := s.scope
	scope.ExtraDirs = s.roots(ctx, req.Session)

	out, err := s.daemon.Explore(ctx, api.ExploreRequest{Scope: scope, Input: in})
	if err != nil {
		return nil, api.ExploreOutput{}, errors.New(describe(ToolName, err))
	}

	return nil, *out, nil
}

func (s *session) triage(ctx context.Context, req *mcp.CallToolRequest, in api.TriageInput) (*mcp.CallToolResult, api.TriageOutput, error) {
	scope := s.scope
	scope.ExtraDirs = s.roots(ctx, req.Session)

	out, err := s.daemon.Triage(ctx, api.DelegateRequest[api.TriageInput]{Scope: scope, Input: in})
	if err != nil {
		return nil, api.TriageOutput{}, errors.New(describe(TriageTool, err))
	}

	if out == nil {
		return nil, api.TriageOutput{}, errors.New(TriageTool + " failed: the daemon sent no answer")
	}

	return nil, *out, nil
}

// roots asks the client for its roots on the first call and keeps the answer. A client without the
// capability, an error, or the protocol era from 2026-07-28 on (no standalone roots/list; the
// multi round-trip replacement is not used) leave the scope at the project directory.
func (s *session) roots(ctx context.Context, ss *mcp.ServerSession) []string {
	s.rootsOnce.Do(func() {
		if ss == nil {
			return
		}

		init := ss.InitializeParams()
		if init == nil || init.Capabilities == nil || init.Capabilities.RootsV2 == nil { //nolint:staticcheck // roots are an addition to CLAUDE_PROJECT_DIR (spec §5)
			return
		}

		res, err := ss.ListRoots(ctx, nil) //nolint:staticcheck // roots are an addition to CLAUDE_PROJECT_DIR (spec §5)
		if err != nil {
			return
		}

		for _, r := range res.Roots {
			if p := fileURIPath(r.URI); p != "" {
				s.extraDirs = append(s.extraDirs, p)
			}
		}
	})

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
	schema, err := jsonschema.For[api.ExploreInput](nil)
	if err != nil {
		panic(fmt.Sprintf("explore input schema: %v", err))
	}

	if kind := property(schema.Properties["lenses"].Items, "kind"); kind != nil {
		for _, k := range api.Kinds() {
			kind.Enum = append(kind.Enum, string(k))
		}
	}

	return schema
}

func outputSchema() *jsonschema.Schema {
	schema, err := jsonschema.For[api.ExploreOutput](nil)
	if err != nil {
		panic(fmt.Sprintf("explore output schema: %v", err))
	}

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
