package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/trust"
)

const configUsage = "usage: aidevassist config check [--format tsv] | set <key> <value> | show [--project <dir>] [--json]"

func runConfig(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, configUsage)

		return exitUsage
	}

	switch args[0] {
	case "check":
		return runConfigCheck(args[1:], stdout, stderr)
	case "set":
		return runConfigSet(args[1:], stderr)
	case "show":
		return runConfigShow(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "aidevassist config: unknown subcommand %q\n%s\n", args[0], configUsage)

		return exitUsage
	}
}

// runConfigCheck prints one line per required key that is missing or invalid: key, default, prompt.
// The install script asks for exactly these values and repeats the check until it exits 0.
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

	code := 0
	needed := cfg.Missing()

	seen := map[string]bool{}
	for _, k := range needed {
		seen[k.Name] = true
	}

	for _, p := range problems {
		if k, ok := config.Lookup(p.Key); ok && k.Required {
			if !seen[k.Name] {
				seen[k.Name] = true
				needed = append(needed, k)
			}

			continue
		}

		// Nothing the install script could ask for: report it and fail.
		fmt.Fprintf(stderr, "aidevassist config check: %s: %v\n", path, p)

		code = exitFailure
	}

	for _, k := range needed {
		fmt.Fprintf(stdout, "%s\t%s\t%s\n", k.Name, config.Format(k.Default), k.Prompt)
	}

	if len(needed) > 0 {
		return exitIncomplete
	}

	return code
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

func runConfigShow(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("config show", flag.ContinueOnError)
	flags.SetOutput(stderr)

	project := flags.String("project", "", "merge the project file of the repository that contains this directory")
	asJSON := flags.Bool("json", false, "print JSON instead of tab-separated lines")

	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		fmt.Fprintln(stderr, configUsage)

		return exitUsage
	}

	eff, err := resolve(*project)
	if err != nil {
		return fail(stderr, "config show", err)
	}

	if *asJSON {
		if err := json.NewEncoder(stdout).Encode(eff); err != nil {
			return fail(stderr, "config show", err)
		}

		return 0
	}

	for _, e := range eff.Entries {
		fmt.Fprintf(stdout, "%s\t%s\t%s\t%s\t%s\n", e.Key, config.Format(e.Value), e.Source, e.Class, e.Note)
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

func trustStore() (*trust.Store, error) {
	path, err := trust.DefaultPath()
	if err != nil {
		return nil, err
	}

	return trust.Open(path), nil
}

func fail(stderr io.Writer, cmd string, err error) int {
	fmt.Fprintf(stderr, "aidevassist %s: %v\n", cmd, err)

	var cfgErr *projcfg.Error
	if errors.As(err, &cfgErr) {
		fmt.Fprintln(stderr, "The project file is rejected as a whole; fix or remove the listed keys.")
	}

	return exitFailure
}
