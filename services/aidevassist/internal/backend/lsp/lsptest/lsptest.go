// Package lsptest builds the scripted language server of the tests.
package lsptest

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// Binary builds cmd fakelsp into a temporary directory and returns its path.
func Binary(t *testing.T) string {
	t.Helper()

	out, err := Build(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	return out
}

// Build builds cmd fakelsp into dir and returns its path. A TestMain that builds the server once
// for its package calls it; a single test uses Binary.
func Build(dir string) (string, error) {
	_, file, _, _ := runtime.Caller(0)
	src := filepath.Join(filepath.Dir(filepath.Dir(file)), "fakelsp")
	out := filepath.Join(dir, "fakelsp")

	if msg, err := exec.Command("go", "build", "-o", out, src).CombinedOutput(); err != nil {
		return "", fmt.Errorf("build fakelsp: %w\n%s", err, msg)
	}

	return out, nil
}

// Script writes a script for the fake server and returns the environment that selects it, plus the
// path of the log file the server appends to.
func Script(t *testing.T, script map[string]any) (env []string, logPath string) {
	t.Helper()

	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "script.json")
	logPath = filepath.Join(dir, "log.jsonl")

	data, err := json.Marshal(script)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(scriptPath, data, 0o600); err != nil {
		t.Fatal(err)
	}

	return []string{"FAKE_LSP_SCRIPT=" + scriptPath, "FAKE_LSP_LOG=" + logPath}, logPath
}
