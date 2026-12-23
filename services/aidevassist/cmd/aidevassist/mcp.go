package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os/signal"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/front"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gates"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/rpc"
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

	if err := serveMCP(ctx, *socket, &mcp.StdioTransport{}, stderr); err != nil {
		fmt.Fprintf(stderr, "aidevassist mcp: %v\n", err)

		return exitFailure
	}

	return 0
}

// adviseOn asks the daemon whether the tool advise is switched on. A tool that only refuses would
// waste context, so it is left out when it is off or the daemon does not answer in time.
func adviseOn(ctx context.Context, c *rpc.Client, stderr io.Writer) bool {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	cfg, err := c.Config(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "aidevassist mcp: the tool advise is not offered: %v\n", err)

		return false
	}

	mode, ok := cfg.Entry("advise.mode")

	return ok && mode.Value != "off"
}

// serveMCP runs the session's MCP server on t until the client goes away or ctx ends. The daemon
// is contacted per call, and once at the start for the switch of advise, so a session starts even
// when the daemon is down.
func serveMCP(ctx context.Context, socket string, t mcp.Transport, stderr io.Writer) error {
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

	err = front.NewServer(c, scope, adviseOn(ctx, c, stderr), gates.Notes()).Run(ctx, t)
	if errors.Is(err, context.Canceled) {
		return nil
	}

	return err
}
