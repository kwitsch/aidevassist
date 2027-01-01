package front

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

// AdviseTool is the name of the advise tool. It is not called advisor: Claude Code has a server tool
// of that name.
const AdviseTool = "advise"

const (
	adviseDescription = "Ask a stronger model for a second opinion on your work. It reviews and advises; it changes nothing." +
		" Use it at decision points of a larger task, not for small steps: a session has only a few consults (callsLeft)." +
		" status ok carries the advice; refused and unavailable mean: go on without advice."

	// adviseInstructions are the server instructions; Claude Code cuts them at 4096 characters.
	adviseInstructions = `The tool advise asks a stronger model to review your work. Call it at these points of a task that takes more than a few steps:

- stage plan: after you have read what you need to orient yourself, before you commit to an approach.
- stage stuck: when the same error keeps coming back, results do not fit together, or you are about to change the approach.
- stage verify: before you tell the user the task is done. First save your work and run the tests; pass diff: true.

Do not call it for simple tasks, for questions you can settle by reading a file or running a test, or twice for the same question.

Ask one focused question. Say in it what you are about to do. Put the task in the user's words, your plan and exact error text into context, and name the files that matter.

Weigh the advice seriously, but it is not an order: the reviewer can be wrong or lack context. If a step you tried fails or a file you read contradicts a point, trust the evidence. If advice and your own findings conflict, say so and settle it with a check instead of silently picking one.`
)

// addAdvise registers the advise tool. Always loaded: Claude Code would otherwise hide it behind its
// tool search, and the caller has to think of it by itself.
func addAdvise(server *mcp.Server, s *session, call func(context.Context, api.DelegateRequest[api.AdviseInput]) (*api.AdviseOutput, error)) {
	input := schemaFor[api.AdviseInput]("advise input")
	if stage := property(input, "stage"); stage != nil {
		stage.Enum = []any{api.StagePlan, api.StageStuck, api.StageVerify}
	}

	forward := handler(AdviseTool, s.fixed, call)

	tool := &mcp.Tool{
		Name:         AdviseTool,
		Description:  adviseDescription,
		Meta:         mcp.Meta{"anthropic/alwaysLoad": true},
		Annotations:  &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: false},
		InputSchema:  input,
		OutputSchema: schemaFor[api.AdviseOutput]("advise output"),
	}

	mcp.AddTool(server, tool, func(ctx context.Context, req *mcp.CallToolRequest, in api.AdviseInput) (*mcp.CallToolResult, api.AdviseOutput, error) {
		// No hook sets these fields in opencode, so a value there was written by the model.
		if _, ok := s.fromOpencode(req); ok {
			in.SessionID, in.TranscriptPath, in.AgentID, in.CallerModel, in.ToolUseID = "", "", "", "", ""
		}

		return forward(ctx, req, in)
	})
}
