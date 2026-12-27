package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/front"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gates"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/obs"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/rpc"
)

const cliUsage = `usage: aidevassist cli health [--socket <path>]
       aidevassist cli explore [--project <dir>] [--input <file>] [--socket <path>]   (input: JSON, default stdin)
       aidevassist cli gate|rank|judge|size|triage|decide|summarize|draft|run_task|advise [--project <dir>] [--input <file>] [--socket <path>]   (input: JSON, default stdin)
       aidevassist cli gates   (lists the gate catalog, no daemon)
       aidevassist cli measure [--journal <file>] [--format json|table] [--subagent-ms <n>] [--cold-start-ms <n>]   (reads the journal, no daemon)
       aidevassist cli debug [--dir <dir>] [--format json|table]   (summarizes the debug records, no daemon)`

// cliCommands are the subcommands of `aidevassist cli`.
var cliCommands = []string{"health", "explore", "gate", "rank", "judge", "size", "triage", "decide", "summarize", "draft", "run_task", "advise", "gates", "measure", "debug"}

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

	journal := flags.String("journal", "", "explore journal (default: the daemon's state directory)")
	dir := flags.String("dir", "", "directory of the debug records (default: debug in the daemon's state directory)")
	format := flags.String("format", "json", "output of measure and debug: json or table")
	subagentMs := flags.Int64("subagent-ms", 0, "measured wall time of one explore subagent, for the savings estimate")
	coldMs := flags.Int64("cold-start-ms", 0, "measured cold start of a session without the daemon, for the savings estimate")

	if !slices.Contains(cliCommands, args[0]) || flags.Parse(args[1:]) != nil || flags.NArg() != 0 {
		fmt.Fprintln(stderr, cliUsage)

		return exitUsage
	}

	if *format != "json" && *format != "table" {
		fmt.Fprintln(stderr, cliUsage)

		return exitUsage
	}

	var (
		out any
		err error
	)

	switch args[0] {
	case "health":
		out, err = cliHealth(*socket)
	case "gates":
		out = gates.All()
	case "measure":
		out, err = cliMeasure(*journal, obs.Baseline{SubagentMs: *subagentMs, ColdStartMs: *coldMs})
	case "debug":
		out, err = cliDebug(*dir)
	default:
		out, err = cliDelegate(args[0], *socket, *project, *input)
	}

	if err == nil {
		if table, ok := out.(interface{ WriteTable(io.Writer) error }); ok && *format == "table" {
			err = table.WriteTable(stdout)
		} else {
			err = json.NewEncoder(stdout).Encode(out)
		}
	}

	if err != nil {
		return fail(stderr, "cli "+args[0], err)
	}

	return 0
}

func cliMeasure(path string, base obs.Baseline) (any, error) {
	if path == "" {
		dir, err := config.StateDir()
		if err != nil {
			return nil, err
		}

		path = filepath.Join(dir, journalFile)
	}

	f, err := os.Open(path) //nolint:gosec // the path is the journal the user named on the command line, or the one in the state directory
	if err != nil {
		return nil, fmt.Errorf("open the journal: %w", err)
	}
	defer f.Close()

	return obs.Summarize(f, base)
}

// socketPath returns socket, or the daemon's default socket when none is given.
func socketPath(socket string) (string, error) {
	if socket != "" {
		return socket, nil
	}

	return rpc.DefaultSocket()
}

func client(socket string) (*rpc.Client, error) {
	socket, err := socketPath(socket)
	if err != nil {
		return nil, err
	}

	return rpc.New(socket), nil
}

// callContext is the context of a call to the daemon: SIGTERM and SIGINT cancel it, and with it the
// call in the daemon. It is made after the input is read, so that the read still ends with the
// default action of the signal: Ctrl-C ends a command that waits for its input on a terminal.
func callContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
}

func cliHealth(socket string) (any, error) {
	c, err := client(socket)
	if err != nil {
		return nil, err
	}
	defer c.Close()

	ctx, stop := callContext()
	defer stop()

	return c.Health(ctx)
}

// cliDelegate runs one of explore, gate, rank, judge, size, triage, decide, summarize, draft, run_task and
// advise with the typed input of that tool. summarize, draft and run_task print the out file's path, not the text; a
// run_task the controlling session has to carry out itself prints the route to claude.
func cliDelegate(tool, socket, project, inputPath string) (any, error) {
	scope, err := cliScope(project)
	if err != nil {
		return nil, err
	}

	c, err := client(socket)
	if err != nil {
		return nil, err
	}
	defer c.Close()

	switch tool {
	case "explore":
		return delegateCall(scope, inputPath, c.Explore)
	case "gate":
		return delegateCall(scope, inputPath, c.Gate)
	case "rank":
		return delegateCall(scope, inputPath, c.Rank)
	case "judge":
		return delegateCall(scope, inputPath, c.Judge)
	case "size":
		return delegateCall(scope, inputPath, c.Size)
	case "triage":
		return delegateCall(scope, inputPath, c.Triage)
	case "decide":
		return delegateCall(scope, inputPath, c.Decide)
	case "summarize":
		return delegateCall(scope, inputPath, c.Summarize)
	case "draft":
		return delegateCall(scope, inputPath, c.Draft)
	case "run_task":
		return delegateCall(scope, inputPath, c.RunTask)
	case "advise":
		return delegateCall(scope, inputPath, c.Advise)
	default:
		return nil, fmt.Errorf("unknown delegate tool %s\n%s", tool, cliUsage)
	}
}

// delegateCall reads the input of one delegate call and sends it with scope.
func delegateCall[I, O any](scope api.Scope, inputPath string, call func(context.Context, api.DelegateRequest[I]) (*O, error)) (any, error) {
	in, err := readInput[I](inputPath)
	if err != nil {
		return nil, err
	}

	ctx, stop := callContext()
	defer stop()

	out, err := call(ctx, api.DelegateRequest[I]{Scope: scope, Input: in})
	if err != nil {
		return nil, err
	}

	return out, nil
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

func readInput[T any](path string) (T, error) {
	var (
		in  T
		src = stdin
	)

	if path != "-" {
		f, err := os.Open(path) //nolint:gosec // the path is the file the user named on the command line
		if err != nil {
			return in, fmt.Errorf("open the input: %w", err)
		}
		defer f.Close()

		src = f
	}

	data, err := readLimited(src)
	if err != nil {
		return in, err
	}

	// A field the tool does not know is refused, as the daemon does: dropped without a word, a
	// misspelt name would change what the call asks for.
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	if err := dec.Decode(&in); err != nil {
		return in, fmt.Errorf("the input is not valid JSON for this tool: %w", err)
	}

	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return in, errors.New("the input holds data after the JSON object")
	}

	return in, nil
}

// readLimited reads the whole input and refuses one of more than maxCLIInput bytes.
func readLimited(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxCLIInput+1))
	if err != nil {
		return nil, fmt.Errorf("read the input: %w", err)
	}

	if len(data) > maxCLIInput {
		return nil, errors.New("the input is larger than 1 MiB")
	}

	return data, nil
}
