// Command aidevassist is the stack daemon, its session wrapper and its CLI in one binary.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/daemon"
)

const (
	exitFailure = 1
	exitUsage   = 2
)

// planned lists the subcommands of the design that this scaffold does not implement yet.
var planned = map[string]bool{"mcp": true, "cli": true, "trust": true, "config": true, "doctor": true}

const usage = `Usage: aidevassist <command> [flags]

Commands:
  version [--json]                        print build information
  daemon [--foreground --socket <path>]   run the daemon (default: on the socket passed by systemd)

Not implemented yet: mcp, cli, trust, config, doctor
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)

		return exitUsage
	}

	switch cmd, rest := args[0], args[1:]; {
	case cmd == "version":
		return runVersion(rest, stdout, stderr)
	case cmd == "daemon":
		return runDaemon(rest, stderr)
	case cmd == "help" || cmd == "-h" || cmd == "--help":
		fmt.Fprint(stdout, usage)

		return 0
	case planned[cmd]:
		fmt.Fprintf(stderr, "aidevassist %s: not implemented yet\n", cmd)

		return exitFailure
	default:
		fmt.Fprintf(stderr, "aidevassist: unknown command %q\n\n%s", cmd, usage)

		return exitUsage
	}
}

func runVersion(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("version", flag.ContinueOnError)
	flags.SetOutput(stderr)

	asJSON := flags.Bool("json", false, "print build information as JSON")

	if err := flags.Parse(args); err != nil {
		return exitUsage
	}

	build := api.Build()

	if *asJSON {
		if err := json.NewEncoder(stdout).Encode(build); err != nil {
			fmt.Fprintf(stderr, "aidevassist version: %v\n", err)

			return exitFailure
		}

		return 0
	}

	fmt.Fprintf(stdout, "aidevassist %s (commit %s, built %s, protocol %d)\n", build.Version, build.Commit, build.Date, build.Protocol)

	return 0
}

func runDaemon(args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("daemon", flag.ContinueOnError)
	flags.SetOutput(stderr)

	foreground := flags.Bool("foreground", false, "run without systemd on the socket given with --socket")
	socket := flags.String("socket", os.Getenv("AIDEVASSIST_SOCKET"), "unix socket path for --foreground")

	if err := flags.Parse(args); err != nil {
		return exitUsage
	}

	if *foreground && *socket == "" {
		fmt.Fprintln(stderr, "aidevassist daemon: --foreground needs --socket <path> or AIDEVASSIST_SOCKET")

		return exitUsage
	}

	if !*foreground {
		*socket = ""
	}

	ln, err := daemon.Listen(*socket)
	if err != nil {
		fmt.Fprintf(stderr, "aidevassist daemon: %v\n", err)

		if errors.Is(err, daemon.ErrNoListener) {
			return exitUsage
		}

		return exitFailure
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	if err := daemon.Serve(ctx, ln); err != nil {
		fmt.Fprintf(stderr, "aidevassist daemon: %v\n", err)

		return exitFailure
	}

	return 0
}
