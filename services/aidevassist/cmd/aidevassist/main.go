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
	"path/filepath"
	"syscall"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/daemon"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/trust"
)

const (
	exitFailure = 1
	exitUsage   = 2
	// exitIncomplete is the exit code of `config check` when it reports invalid, unknown or missing keys.
	exitIncomplete = 3
)

const usage = `Usage: aidevassist <command> [flags]

Commands:
  version [--json]                        print build information
  daemon [--foreground --socket <path>]   run the daemon (default: on the socket passed by systemd)
  config check [--format tsv]             list invalid, unknown and missing keys (exit 3 if any)
  config set <key> <value>                validate a value and write it to the daemon configuration
  config unset <key>                      remove a key from the daemon configuration
  config show [--project <dir>] [--json]  print the effective configuration with the source of each key
  trust [<dir>]                           approve the project file of a repository (needs a terminal)
  trust --list | --revoke [<dir>]         list approvals, or withdraw one
  cli health                              ask the daemon for its health
  cli explore [--project <dir>]           run the explore tool with the JSON input from stdin
  cli gate|rank|judge|size|triage|decide|summarize|draft|run_task|advise [--project <dir>]
                                          run a delegate tool, or one decision, with the JSON input from stdin
  cli gates                               list the catalog entries of gate, rank and judge (no daemon needed)
  cli measure [--journal <file>] [--format json|table]
                                          summarize the journal: error rate, warm share, cache hit rates, latency, savings estimate
  flow plan_load                          parse and check a plan file named by the JSON input from stdin (no daemon)
  flow verify                             run the check commands of a plan on the checked-out branch, JSON input from stdin (no daemon)
  flow ci                                 wait for the CI of a pushed branch and report failed jobs, JSON input from stdin (asks the daemon for causes)
  flow merge                              merge the task branches of a wave into the checked-out branch, JSON input from stdin (no daemon)
  doctor [--socket <path>] [--json]        check binaries, socket, daemon and the CBM contract
  hook advise                             add the session reference to an advise call (PreToolUse hook of the plugin)
  lsp warm                                fetch and build the language servers in the npx and Go caches the daemon uses
  mcp [--socket <path>]                   serve explore, gate, rank, judge, size, triage, summarize, draft and run_task to one Claude Code session over stdio

`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)

		return exitUsage
	}

	switch cmd, rest := args[0], args[1:]; cmd {
	case "version":
		return runVersion(rest, stdout, stderr)
	case "daemon":
		return runDaemon(rest, stderr)
	case "config":
		return runConfig(rest, stdout, stderr)
	case "trust":
		return runTrust(rest, stdout, stderr)
	case "cli":
		return runCLI(rest, stdout, stderr)
	case "mcp":
		return runMCP(rest, stderr)
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)

		return 0
	case "doctor":
		return runDoctor(rest, stdout, stderr)
	case "hook":
		return runHook(rest, stdin, stdout, stderr)
	case "lsp":
		return runLSP(rest, stdout, stderr)
	case "flow":
		return runFlow(rest, stdin, stdout, stderr)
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
			return fail(stderr, "version", err)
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

	opts, err := daemonOptions()
	if err == nil {
		err = serve(*socket, opts)
	}

	if err != nil {
		fmt.Fprintf(stderr, "aidevassist daemon: %v\n", err)

		if errors.Is(err, daemon.ErrNoListener) {
			return exitUsage
		}

		return exitFailure
	}

	return 0
}

// journalFile is the name of the explore journal in the state directory: the daemon writes it and
// `cli measure` reads it.
const journalFile = "explore.jsonl"

func daemonOptions() (daemon.Options, error) {
	configPath, err := config.DefaultPath()
	if err != nil {
		return daemon.Options{}, err
	}

	trustPath, err := trust.DefaultPath()
	if err != nil {
		return daemon.Options{}, err
	}

	stateDir, err := config.StateDir()
	if err != nil {
		return daemon.Options{}, err
	}

	return daemon.Options{
		ConfigPath: configPath,
		TrustPath:  trustPath,
		LogPath:    filepath.Join(stateDir, journalFile),
		AuditPath:  filepath.Join(stateDir, "egress.jsonl"),
		AdvisePath: filepath.Join(stateDir, "advise.jsonl"),
	}, nil
}

// serve runs the daemon until SIGTERM or SIGINT; SIGHUP reloads the configuration.
func serve(socket string, opts daemon.Options) error {
	reload := make(chan struct{}, 1)
	opts.Reload = reload

	// The configuration is read before the socket is touched, so a broken file fails fast.
	d, err := daemon.New(opts)
	if err != nil {
		return err
	}

	ln, err := daemon.Listen(socket)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)

	go func() {
		for range hup {
			select {
			case reload <- struct{}{}:
			default: // a reload is already pending
			}
		}
	}()

	return d.Serve(ctx, ln)
}
