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
	GateTool  = "gate"
	RankTool  = "rank"
	JudgeTool = "judge"
)

const (
	gateDescription  = "Ask the decision model a yes/no question about a text and get accept, reject or uncertain, using the daemon's gate thresholds."
	rankDescription  = "Order up to 64 short items by how well each meets a criterion, scored by the decision model."
	judgeDescription = "Score a text against an ordered rubric of 1 to 10 levels with the decision model."
)

// addDelegate registers one delegate tool. Its calls go to the daemon with the session's scope as
// it is: delegate tools take texts, not roots, so the client's roots are not asked for. Model
// answers can vary, so the tools are not idempotent.
func addDelegate[I, O any](server *mcp.Server, name, description string, output *jsonschema.Schema, scope api.Scope,
	call func(context.Context, api.DelegateRequest[I]) (*O, error),
) {
	mcp.AddTool(server, &mcp.Tool{
		Name:         name,
		Description:  description,
		Annotations:  &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: false},
		InputSchema:  schemaFor[I](name + " input"),
		OutputSchema: output,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in I) (*mcp.CallToolResult, O, error) {
		var zero O

		out, err := call(ctx, api.DelegateRequest[I]{Scope: scope, Input: in})
		if err != nil {
			return nil, zero, errors.New(describe(name, err))
		}

		return nil, *out, nil
	})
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
