package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/configui"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/trust"
)

const configUsage = "usage: aidevassist config show [--project <dir>] [--format table|tsv|json] | edit | set <key> <value> | unset <key> | check [--format tsv]"

const configHelp = `Usage: aidevassist config <subcommand>

Subcommands:
  show [--project <dir>] [--format table|tsv|json]  print the effective configuration with the source of each key
                                                    (default: table in a terminal, else tsv)
  edit                                              change the daemon configuration in an interactive view
  set <key> <value>                                 validate a value and write it; lists are comma-separated
  unset <key>                                       remove a key from the file
  check [--format tsv]                              list invalid, unknown and missing keys (exit 3 if any)

The file is ~/.config/aidevassist/config.toml, or below $XDG_CONFIG_HOME when that is set.
Every write drops the comments in the file.
Apply a change with: systemctl --user try-restart aidevassist.service
`

func runConfig(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, configHelp)

		return exitUsage
	}

	switch args[0] {
	case "check":
		return runConfigCheck(args[1:], stdout, stderr)
	case "set":
		return runConfigSet(args[1:], stderr)
	case "unset":
		return runConfigUnset(args[1:], stderr)
	case "show":
		return runConfigShow(args[1:], stdout, stderr)
	case "edit":
		return runConfigEdit(args[1:], stdout, stderr)
	case "help", "-h", "--help":
		fmt.Fprint(stdout, configHelp)

		return 0
	default:
		fmt.Fprintf(stderr, "aidevassist config: unknown subcommand %q\n%s\n", args[0], configUsage)

		return exitUsage
	}
}

// runConfigCheck prints every finding on one line: "invalid<TAB>key<TAB>reason" for a key the daemon refuses, then
// "missing<TAB>key<TAB>default<TAB>prompt" for a key that must be set and is not. The install script removes the first kind,
// asks for the second and repeats the check until it exits 0.
func runConfigCheck(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("config check", flag.ContinueOnError)
	flags.SetOutput(stderr)

	format := flags.String("format", "tsv", "output format (tsv)")

	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || *format != "tsv" {
		fmt.Fprintln(stderr, configUsage)

		return exitUsage
	}

	path, err := config.DefaultPath()
	if err != nil {
		return fail(stderr, "config check", err)
	}

	cfg, problems, err := config.LoadLenient(path)
	if err != nil {
		return fail(stderr, "config check", err)
	}

	missing := cfg.Missing()

	for _, p := range problems {
		// The reason goes on one line and into one field.
		fmt.Fprintf(stdout, "invalid\t%s\t%s\n", p.Key, strings.Join(strings.Fields(p.Err.Error()), " "))
	}

	for _, k := range missing {
		fmt.Fprintf(stdout, "missing\t%s\t%s\t%s\n", k.Name, config.Format(k.Default), k.Prompt)
	}

	if len(problems)+len(missing) > 0 {
		return exitIncomplete
	}

	return 0
}

func runConfigSet(args []string, stderr io.Writer) int {
	if len(args) != 2 {
		fmt.Fprintln(stderr, configUsage)

		return exitUsage
	}

	path, err := config.DefaultPath()
	if err == nil {
		err = config.Set(path, args[0], args[1])
	}

	if err != nil {
		return fail(stderr, "config set", err)
	}

	return 0
}

// runConfigUnset removes a key, known or not, from the daemon configuration.
func runConfigUnset(args []string, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(stderr, configUsage)

		return exitUsage
	}

	path, err := config.DefaultPath()
	if err == nil {
		err = config.Unset(path, args[0])
	}

	if err != nil {
		return fail(stderr, "config unset", err)
	}

	return 0
}

func runConfigShow(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("config show", flag.ContinueOnError)
	flags.SetOutput(stderr)

	state := terminal()

	format := "tsv"
	if state.stdout {
		format = "table"
	}

	project := flags.String("project", "", "merge the project file of the repository that contains this directory")
	flags.StringVar(&format, "format", format, "output format: table, tsv or json")

	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || !slices.Contains([]string{"table", "tsv", "json"}, format) {
		fmt.Fprintln(stderr, configUsage)

		return exitUsage
	}

	eff, err := resolve(*project)
	if err != nil {
		code := fail(stderr, "config show", err)

		if _, ok := errors.AsType[config.Problem](err); ok {
			fmt.Fprintln(stderr, "Fix the rejected keys with `aidevassist config edit`; `aidevassist config check` lists them.")
		}

		return code
	}

	switch format {
	case "table":
		err = configui.Table(stdout, eff, state.width)
	case "json":
		err = json.NewEncoder(stdout).Encode(eff)
	default:
		for _, e := range eff.Entries {
			fmt.Fprintf(stdout, "%s\t%s\t%s\t%s\t%s\n", e.Key, config.Format(e.Value), e.Source, e.Class, e.Note)
		}
	}

	if err != nil {
		return fail(stderr, "config show", err)
	}

	return 0
}

// resolve computes the effective configuration the way the daemon does, without talking to it.
func resolve(projectDir string) (*api.EffectiveConfig, error) {
	path, err := config.DefaultPath()
	if err != nil {
		return nil, err
	}

	cfg, err := config.Load(path)
	if err != nil {
		return nil, err
	}

	store, err := trustStore()
	if err != nil {
		return nil, err
	}

	if projectDir != "" {
		if projectDir, err = filepath.Abs(projectDir); err != nil {
			return nil, fmt.Errorf("resolve the project directory: %w", err)
		}
	}

	return projcfg.Resolve(context.Background(), cfg, store, projcfg.ExecGit{Bin: cfg.String("explore.bin.git")}, projectDir)
}

// loadConfig reads the daemon configuration for a command that needs a valid one; its error names
// the command that lists what is wrong.
func loadConfig() (*config.Config, error) {
	path, err := config.DefaultPath()
	if err != nil {
		return nil, err
	}

	cfg, err := config.Load(path)
	if err != nil {
		return nil, fmt.Errorf("configuration: %w (run `aidevassist config check`)", err)
	}

	return cfg, nil
}

func trustStore() (*trust.Store, error) {
	path, err := trust.DefaultPath()
	if err != nil {
		return nil, err
	}

	return trust.Open(path), nil
}

func fail(stderr io.Writer, cmd string, err error) int {
	fmt.Fprintf(stderr, "aidevassist %s: %v\n", cmd, err)

	if _, ok := errors.AsType[*projcfg.Error](err); ok {
		fmt.Fprintln(stderr, "The project file is rejected as a whole; fix or remove the listed keys.")
	}

	return exitFailure
}
