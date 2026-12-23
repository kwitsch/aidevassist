package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"syscall"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/daemon"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/proc"
)

const lspUsage = "usage: aidevassist lsp warm"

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

	// An empty directory: npx resolves packages against the project tree of its working directory, and
	// a typescript already installed there would be left out of the cache.
	dir, err := os.MkdirTemp("", "aidevassist-lsp-warm-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()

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
	// The full user environment: npm needs HOME and go needs its caches; both may need proxy settings.
	cmd.Env = append(os.Environ(), server.Env...)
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
