package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/daemon"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/proc"
)

const lspUsage = "usage: aidevassist lsp warm"

// Where a setting can be stored so that the daemon and `aidevassist lsp warm` both see it.
const (
	inNpmrc     = "set it in ~/.npmrc"
	inGoEnv     = "set it with `go env -w`"
	unsupported = "not supported by the daemon"
)

// cacheSettings are the variables that choose the cache or the source of npm and go. The daemon does
// not pass them on (see lsp.Environ). fallback is the default below HOME: a variable that only
// repeats it changes nothing. remedy is one of the constants above.
var cacheSettings = []struct{ name, fallback, remedy string }{
	{"npm_config_cache", ".npm", inNpmrc},
	{"npm_config_registry", "", inNpmrc},
	{"npm_config_userconfig", ".npmrc", unsupported},
	{"npm_config_globalconfig", "", unsupported},
	{"GOCACHE", ".cache/go-build", inGoEnv},
	{"GOMODCACHE", "go/pkg/mod", inGoEnv},
	{"GOPATH", "go", inGoEnv},
	{"GOPROXY", "", inGoEnv},
	{"GOFLAGS", "", inGoEnv},
	{"GOTOOLCHAIN", "", inGoEnv},
	{"GOENV", ".config/go/env", unsupported},
	{"XDG_CACHE_HOME", ".cache", unsupported},
	{"XDG_CONFIG_HOME", ".config", unsupported},
	{"HTTP_PROXY", "", unsupported},
	{"HTTPS_PROXY", "", unsupported},
	{"NO_PROXY", "", unsupported},
}

// hiddenSettings returns the cacheSettings in environ that the daemon does not see, sorted, each as
// "NAME (remedy)". Never a value: a registry or proxy address can hold credentials.
func hiddenSettings(environ []string, home string) []string {
	var hidden []string

	for _, entry := range environ {
		name, value, _ := strings.Cut(entry, "=")
		// npm and go treat an empty value as unset.
		if value == "" {
			continue
		}

		for _, s := range cacheSettings {
			// npm accepts both spellings, and proxy variables exist in both.
			if !strings.EqualFold(name, s.name) {
				continue
			}

			if s.fallback == "" || filepath.Clean(value) != filepath.Join(home, s.fallback) {
				hidden = append(hidden, name+" ("+s.remedy+")")
			}
		}
	}

	slices.Sort(hidden)

	return hidden
}

// runLSP dispatches the lsp subcommands. Only a malformed invocation exits 2: install.sh reads 2 as
// "this binary has no `lsp warm`".
func runLSP(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 || args[0] != "warm" {
		fmt.Fprintln(stderr, lspUsage)

		return exitUsage
	}

	if err := warmLSP(stdout, stderr); err != nil {
		fmt.Fprintf(stderr, "aidevassist lsp warm: %v\n", err)

		return exitFailure
	}

	return 0
}

// warmLSP runs the version command of every language server, so that npx and go fetch and build their
// packages now and not on the first explore call. Without go the Go server is skipped: that machine
// has no use for it. One failure does not stop the others. A child's exit code is never passed on.
func warmLSP(stdout, stderr io.Writer) error {
	path, err := config.DefaultPath()
	if err != nil {
		return err
	}

	cfg, err := config.Load(path)
	if err != nil {
		return fmt.Errorf("configuration: %w (run `aidevassist config check`)", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	// A typescript already installed in the caller's project would be left out of the cache.
	dir, remove, err := lsp.NeutralDir()
	if err != nil {
		return err
	}
	defer remove()

	// Before the first server: a run can be cut off after minutes, and a proxy that is left out
	// explains a failure that follows.
	if hidden := hiddenSettings(os.Environ(), os.Getenv("HOME")); len(hidden) > 0 {
		fmt.Fprintf(stdout, "note: the daemon does not see these settings of your environment, so they are not used here: %s\n", strings.Join(hidden, ", "))
	}

	var failed error

	for _, lang := range lsp.Languages() {
		server := daemon.LanguageServer(cfg, lang, true)

		if _, err := exec.LookPath(server.Bin); err != nil && lang == lsp.Go {
			fmt.Fprintf(stdout, "%s: %s not found, skipped\n", lang, server.Bin)

			continue
		}

		fmt.Fprintf(stdout, "%s: ", lang)

		if err := runServer(ctx, server, dir, stdout, stderr); err != nil {
			fmt.Fprintln(stdout, "failed")

			failed = errors.Join(failed, err)
		}
	}

	return failed
}

func runServer(ctx context.Context, server daemon.ServerCommand, dir string, stdout, stderr io.Writer) error {
	cmd := exec.CommandContext(ctx, server.Bin, server.Args...)
	cmd.Dir = dir
	// The daemon's environment, not the user's: the cache to fill is the one the daemon starts from.
	cmd.Env = lsp.Environ(server.Env)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	// proc.Start puts the child in its own process group; a signal ends the whole group.
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }

	if err := proc.Start(cmd); err != nil {
		return fmt.Errorf("run %s: %w", server.Bin, err)
	}

	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("run %s: %w", server.Bin, err)
	}

	return nil
}
