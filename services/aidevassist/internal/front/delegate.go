package front

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

// Names of the delegate tools. /v1/decide has no MCP tool.
const (
	GateTool      = "gate"
	RankTool      = "rank"
	JudgeTool     = "judge"
	SizeTool      = "size"
	TriageTool    = "triage"
	SummarizeTool = "summarize"
	DraftTool     = "draft"
	RunTaskTool   = "run_task"
)

const (
	gateDescription   = "Ask the decision model a yes/no question about a text and get accept, reject or uncertain, using the daemon's gate thresholds."
	rankDescription   = "Order up to 64 short items by how well each meets a criterion, scored by the decision model."
	judgeDescription  = "Score a text against an ordered rubric of 2 to 10 levels with the decision model."
	sizeDescription   = "Say how large a task is (S, M, L or XL) or, with scale \"step\", how complex one plan step is (trivial, standard or complex), as picked by the decision model. confident is false when the probability of the answer is below 0.5: keep the answer or judge yourself."
	triageDescription = "Say where the findings of code reviews lie against the changes of a branch (git diff base...HEAD) and give the state of the checkout. Per finding, in input order: hunk (its line was changed), near (within 3 lines of a change), file (the file changed, the line is elsewhere or missing) or outside (the file did not change, or the path leaves the root). It only reads git: no model is asked, and no finding is merged, rated, dropped or checked for truth."

	// loopNote is the shared part of the generative tools' descriptions.
	loopNote = " The daemon chooses the backend (a claude -p or opencode run child, the external LLM after the egress checks, or route: no model runs and the work is handed back with reason \"policy\")." +
		" The full result is written to the file at `path` under .git/aidevassist/out/ and must be read from there;" +
		" `text` appears only when that file could not be written." +
		` route "claude" means: do the work yourself; this also follows an egress block (see check and reason).`
	summarizeDescription = "Summarize repository files or a topic as the instructions ask." + loopNote
	draftDescription     = "Write a draft (text, code or a message) as the instructions ask, from repository files." + loopNote
	runTaskDescription   = "Carry out a task (a code change, a fix, a write-up) from repository files." +
		" In the default mode the daemon does not run it: the answer is route \"claude\" with reason \"subagent\", and you then run the same task yourself as a subagent with the same instructions and files." +
		" With the external backend the daemon sends the instructions and files to the external LLM after the egress checks; the result is text you apply yourself (nothing in the repository is changed), written to the file at `path` under .git/aidevassist/out/, which must be read from there; `text` appears only when that file could not be written." +
		" Any other route \"claude\" (reason \"policy\" of the route backend, a failed external attempt, see fallback, or an egress block, see check and reason) also means: run it yourself as a subagent." +
		" That subagent does the work with its own tools and must not call run_task: the daemon refuses the same task from this session for 30 minutes."
)

// scopeFunc returns the scope a tool call goes to the daemon with.
type scopeFunc func(context.Context, *mcp.CallToolRequest) api.Scope

// handler returns the handler of the tool name: it sends the input to the daemon with the scope of
// the call and turns an error or a missing answer into a tool error. It marks the call as one the
// daemon was asked about, see reporter.
func handler[I, O any](name string, scope scopeFunc, call func(context.Context, api.DelegateRequest[I]) (*O, error)) mcp.ToolHandlerFor[I, O] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in I) (*mcp.CallToolResult, O, error) {
		markAsked(ctx)

		var zero O

		out, err := call(ctx, api.DelegateRequest[I]{Scope: scope(ctx, req), Input: in})
		if err != nil {
			return nil, zero, errors.New(describe(name, err))
		}

		if out == nil {
			return nil, zero, errors.New(name + " failed: the daemon sent no answer")
		}

		return nil, *out, nil
	}
}

// addDelegate registers one delegate tool. Its calls go to the daemon with the session's scope as
// it is: delegate tools take texts and file names, not roots, so the client's roots are not asked
// for. Gate, rank, judge and size only read (readOnly); summarize, draft and run_task write their
// out file. Model answers can vary, so no tool is idempotent.
func addDelegate[I, O any](server *mcp.Server, name, description string, output *jsonschema.Schema, readOnly bool, scope scopeFunc,
	call func(context.Context, api.DelegateRequest[I]) (*O, error),
) {
	mcp.AddTool(server, &mcp.Tool{
		Name:         name,
		Description:  description,
		Annotations:  &mcp.ToolAnnotations{ReadOnlyHint: readOnly, IdempotentHint: false},
		InputSchema:  schemaFor[I](name + " input"),
		OutputSchema: output,
	}, handler(name, scope, call))
}

// schemaFor infers the JSON schema of T; name says which schema failed.
func schemaFor[T any](name string) *jsonschema.Schema {
	schema, err := jsonschema.For[T](nil)
	if err != nil {
		panic(fmt.Sprintf("%s schema: %v", name, err))
	}

	return schema
}

// gateOutputSchema lists the verdicts, which inference does not know.
func gateOutputSchema() *jsonschema.Schema {
	schema := schemaFor[api.GateOutput]("gate output")

	if verdict := property(schema, "verdict"); verdict != nil {
		verdict.Enum = []any{api.VerdictAccept, api.VerdictReject, api.VerdictUncertain}
	}

	return schema
}

// triageOutputSchema lists the places of a finding, which inference does not know.
func triageOutputSchema() *jsonschema.Schema {
	schema := schemaFor[api.TriageOutput]("triage output")

	if where := property(schema.Properties["findings"].Items, "where"); where != nil {
		where.Enum = []any{api.WhereHunk, api.WhereNear, api.WhereFile, api.WhereOutside}
	}

	return schema
}
