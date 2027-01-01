package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/front"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gates"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/rpc"
)

// runMCP serves the daemon's tools to one Claude Code or opencode session over stdio. stdout
// carries MCP only; everything else goes to stderr.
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
		return fail(stderr, "mcp", err)
	}

	return 0
}

// switches asks the daemon once whether the tool advise is switched on and whether it wants reports
// of refused calls (debug.collect). A tool that only refuses would waste context, so advise is left
// out when it is off or the daemon does not answer in time; then nothing is reported either.
func switches(ctx context.Context, c *rpc.Client, stderr io.Writer) (advise, report bool) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	cfg, err := c.Config(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "aidevassist mcp: the tool advise is not offered: %v\n", err)

		return false, false
	}

	mode, ok := cfg.Entry("advise.mode")
	collect, _ := cfg.Entry("debug.collect")

	return ok && mode.Value != "off", collect.Value == true
}

// serveMCP runs the session's MCP server on t until the client goes away or ctx ends. The daemon
// is contacted per call, and once at the start for the switches of advise and debug.collect, so a
// session starts even when the daemon is down.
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

	advise, report := switches(ctx, c, stderr)
	server, wait := front.NewServer(c, scope, os.Getenv(front.EnvClient) == front.ClientOpencode, advise, gates.Notes(), report)

	err = server.Run(ctx, t)

	// Before the client is closed.
	wait()

	if errors.Is(err, context.Canceled) {
		return nil
	}

	return err
}
