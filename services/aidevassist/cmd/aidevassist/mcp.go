package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os/signal"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/front"
)

// runMCP serves the explore tool to one Claude Code session over stdio. stdout carries MCP only;
// everything else goes to stderr.
func runMCP(args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("mcp", flag.ContinueOnError)
	flags.SetOutput(stderr)

	socket := flags.String("socket", "", "daemon socket (default: $AIDEVASSIST_SOCKET, else the systemd socket)")

	if flags.Parse(args) != nil || flags.NArg() != 0 {
		fmt.Fprintln(stderr, "usage: aidevassist mcp [--socket <path>]")

		return exitUsage
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	if err := serveMCP(ctx, *socket, &mcp.StdioTransport{}); err != nil {
		fmt.Fprintf(stderr, "aidevassist mcp: %v\n", err)

		return exitFailure
	}

	return 0
}

// serveMCP runs the session's MCP server on t until the client goes away or ctx ends. The daemon
// is contacted per call, so a session starts even when the daemon is down.
func serveMCP(ctx context.Context, socket string, t mcp.Transport) error {
	scope, err := cliScope("")
	if err != nil {
		return err
	}

	scope.Client = api.ClientMCP

	c, err := client(socket)
	if err != nil {
		return err
	}
	defer c.Close()

	err = front.NewServer(c, scope).Run(ctx, t)
	if errors.Is(err, context.Canceled) {
		return nil
	}

	return err
}
