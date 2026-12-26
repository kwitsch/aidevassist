package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

func TestVersionJSON(t *testing.T) {
	var stdout, stderr bytes.Buffer

	if code := run([]string{"version", "--json"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit code = %d, stderr = %q", code, stderr.String())
	}

	var build api.BuildInfo
	if err := json.Unmarshal(stdout.Bytes(), &build); err != nil {
		t.Fatalf("output is not JSON: %v", err)
	}

	if build.Protocol != api.Protocol || build.Version == "" {
		t.Errorf("build = %+v", build)
	}
}

func TestExitCodes(t *testing.T) {
	cases := []struct {
		name string
		args []string
		code int
		want string
	}{
		{"no command", nil, exitUsage, "Usage:"},
		{"unknown command", []string{"nope"}, exitUsage, `unknown command "nope"`},
		{"doctor rejects stray arguments", []string{"doctor", "extra"}, exitUsage, "usage: aidevassist doctor"},
		{"foreground without socket", []string{"daemon", "--foreground", "--socket", ""}, exitUsage, "--foreground needs --socket"},
		{"lsp without subcommand", []string{"lsp"}, exitUsage, "usage: aidevassist lsp warm"},
		{"lsp unknown subcommand", []string{"lsp", "cool"}, exitUsage, "usage: aidevassist lsp warm"},
		{"lsp warm extra arg", []string{"lsp", "warm", "x"}, exitUsage, "usage: aidevassist lsp warm"},
		{"flow without subcommand", []string{"flow"}, exitUsage, "usage: aidevassist flow plan_load"},
		{"flow unknown subcommand", []string{"flow", "nope"}, exitUsage, "usage: aidevassist flow plan_load"},
		{"flow plan_load extra arg", []string{"flow", "plan_load", "extra"}, exitUsage, "usage: aidevassist flow plan_load"},
		{"flow names verify", []string{"flow"}, exitUsage, "plan_load|verify"},
		{"flow verify extra arg", []string{"flow", "verify", "extra"}, exitUsage, "usage: aidevassist flow plan_load|verify"},
		{"flow names ci", []string{"flow"}, exitUsage, "plan_load|verify|ci"},
		{"flow ci extra arg", []string{"flow", "ci", "extra"}, exitUsage, "usage: aidevassist flow plan_load|verify|ci"},
		{"flow names merge", []string{"flow"}, exitUsage, "plan_load|verify|ci|merge"},
		{"flow merge extra arg", []string{"flow", "merge", "extra"}, exitUsage, "usage: aidevassist flow plan_load|verify|ci|merge"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer

			if code := run(c.args, &stdout, &stderr); code != c.code {
				t.Errorf("exit code = %d, want %d", code, c.code)
			}

			if !strings.Contains(stderr.String(), c.want) {
				t.Errorf("stderr = %q, want it to contain %q", stderr.String(), c.want)
			}
		})
	}
}

func TestDaemonOptionsUseTheXDGPaths(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "/xdg/config")
	t.Setenv("XDG_STATE_HOME", "/xdg/state")

	opts, err := daemonOptions()
	if err != nil {
		t.Fatal(err)
	}

	if opts.ConfigPath != "/xdg/config/aidevassist/config.toml" || opts.TrustPath != "/xdg/state/aidevassist/trust.json" ||
		opts.LogPath != "/xdg/state/aidevassist/explore.jsonl" || opts.AuditPath != "/xdg/state/aidevassist/egress.jsonl" ||
		opts.DebugPath != "/xdg/state/aidevassist/debug" {
		t.Errorf("options = %+v", opts)
	}
}
