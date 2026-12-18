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
	"path/filepath"
	"syscall"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/front"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/rpc"
)

const cliUsage = `usage: aidevassist cli health [--socket <path>]
       aidevassist cli explore [--project <dir>] [--input <file>] [--socket <path>]   (input: JSON, default stdin)`

// maxCLIInput bounds the JSON read from stdin or a file; the daemon accepts less.
const maxCLIInput = 1 << 20

// stdin is replaced in tests.
var stdin io.Reader = os.Stdin

// runCLI calls the daemon's tools from a shell, a hook or a skill. It is a thin client like the
// session wrapper: it reports the scope and passes the input on.
func runCLI(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, cliUsage)

		return exitUsage
	}

	flags := flag.NewFlagSet("cli "+args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)

	socket := flags.String("socket", "", "daemon socket (default: $AIDEVASSIST_SOCKET, else the systemd socket)")
	project := flags.String("project", "", "project directory of the call (default: $CLAUDE_PROJECT_DIR, else the working directory)")
	input := flags.String("input", "-", "file with the tool input as JSON, - for stdin")

	if (args[0] != "health" && args[0] != "explore") || flags.Parse(args[1:]) != nil || flags.NArg() != 0 {
		fmt.Fprintln(stderr, cliUsage)

		return exitUsage
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	var (
		out any
		err error
	)

	if args[0] == "health" {
		out, err = cliHealth(ctx, *socket)
	} else {
		out, err = cliExplore(ctx, *socket, *project, *input)
	}

	if err == nil {
		err = json.NewEncoder(stdout).Encode(out)
	}

	if err != nil {
		fmt.Fprintf(stderr, "aidevassist cli %s: %v\n", args[0], err)

		return exitFailure
	}

	return 0
}

func client(socket string) (*rpc.Client, error) {
	if socket == "" {
		var err error
		if socket, err = rpc.DefaultSocket(); err != nil {
			return nil, err
		}
	}

	return rpc.New(socket), nil
}

func cliHealth(ctx context.Context, socket string) (any, error) {
	c, err := client(socket)
	if err != nil {
		return nil, err
	}
	defer c.Close()

	return c.Health(ctx)
}

func cliExplore(ctx context.Context, socket, project, inputPath string) (any, error) {
	scope, err := cliScope(project)
	if err != nil {
		return nil, err
	}

	in, err := readInput(inputPath)
	if err != nil {
		return nil, err
	}

	c, err := client(socket)
	if err != nil {
		return nil, err
	}
	defer c.Close()

	return c.Explore(ctx, api.ExploreRequest{Scope: scope, Input: in})
}

func cliScope(project string) (api.Scope, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return api.Scope{}, fmt.Errorf("find the working directory: %w", err)
	}

	scope := front.Scope(os.Getenv, cwd, api.ClientCLI, os.Getpid())

	if project != "" {
		if scope.ProjectDir, err = filepath.Abs(project); err != nil {
			return api.Scope{}, fmt.Errorf("resolve the project directory: %w", err)
		}
	}

	return scope, nil
}

func readInput(path string) (api.ExploreInput, error) {
	var (
		in  api.ExploreInput
		src = stdin
	)

	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return in, fmt.Errorf("open the input: %w", err)
		}
		defer f.Close()

		src = f
	}

	data, err := io.ReadAll(io.LimitReader(src, maxCLIInput+1))
	if err != nil {
		return in, fmt.Errorf("read the input: %w", err)
	}

	if len(data) > maxCLIInput {
		return in, errors.New("the input is larger than 1 MiB")
	}

	if err := json.Unmarshal(data, &in); err != nil {
		return in, fmt.Errorf("the input is not valid JSON for this tool: %w", err)
	}

	return in, nil
}
