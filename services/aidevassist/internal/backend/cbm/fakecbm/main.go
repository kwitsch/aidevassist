// Command fakecbm is a scripted stand-in for codebase-memory-mcp, for tests. Without arguments it
// serves MCP on stdio; `cli [--quiet] <tool> <json>` runs one tool. The script (FAKE_CBM_SCRIPT) maps
// a tool name to its payload; "get_code_snippet:<qualified name>" overrides the snippet of one symbol.
// Every call is appended to FAKE_CBM_LOG as one JSON line.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var tools = []string{"index_status", "index_repository", "trace_path", "get_code_snippet"}

func main() {
	script := map[string]json.RawMessage{}

	if p := os.Getenv("FAKE_CBM_SCRIPT"); p != "" {
		if data, err := os.ReadFile(p); err == nil {
			_ = json.Unmarshal(data, &script)
		}
	}

	if len(os.Args) > 1 && os.Args[1] == "cli" {
		cli(script)

		return
	}

	srv := mcp.NewServer(&mcp.Implementation{Name: "fakecbm", Version: "0"}, nil)

	for _, name := range tools {
		srv.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			var args map[string]any
			_ = json.Unmarshal(req.Params.Arguments, &args)

			text, _ := answer(script, req.Params.Name, args, "mcp")

			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil
		})
	}

	_ = srv.Run(context.Background(), &mcp.StdioTransport{})
}

func cli(script map[string]json.RawMessage) {
	args := os.Args[2:]
	for len(args) > 0 && strings.HasPrefix(args[0], "--") {
		args = args[1:]
	}

	if len(args) < 1 {
		os.Exit(2)
	}

	var in map[string]any
	if len(args) > 1 {
		_ = json.Unmarshal([]byte(args[1]), &in)
	}

	text, failed := answer(script, args[0], in, "cli")
	fmt.Println(text)

	if failed {
		os.Exit(1)
	}
}

func answer(script map[string]json.RawMessage, tool string, args map[string]any, mode string) (string, bool) {
	if p := os.Getenv("FAKE_CBM_LOG"); p != "" {
		cwd, _ := os.Getwd()
		line, _ := json.Marshal(map[string]any{"tool": tool, "args": args, "cwd": cwd, "mode": mode, "pid": os.Getpid()})

		if f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			_, _ = f.Write(append(line, '\n'))
			_ = f.Close()
		}
	}

	if tool == "get_code_snippet" {
		if qn, _ := args["qualified_name"].(string); qn != "" {
			if raw, ok := script["get_code_snippet:"+qn]; ok {
				return string(raw), false
			}
		}
	}

	raw, ok := script[tool]
	if !ok {
		return `{"error":"unscripted tool ` + tool + `"}`, true
	}

	return string(raw), strings.Contains(string(raw), `"error"`)
}
