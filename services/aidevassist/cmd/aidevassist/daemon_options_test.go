package main

import (
	"path/filepath"
	"testing"
)

func TestDaemonOptionsPutTheEgressAuditIntoTheStateDirectory(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	opts, err := daemonOptions()
	if err != nil {
		t.Fatal(err)
	}

	if want := filepath.Join(state, "aidevassist", "egress.jsonl"); opts.AuditPath != want {
		t.Errorf("AuditPath = %q, want %q", opts.AuditPath, want)
	}

	if want := filepath.Join(state, "aidevassist", "explore.jsonl"); opts.LogPath != want {
		t.Errorf("LogPath = %q, want %q", opts.LogPath, want)
	}
}
