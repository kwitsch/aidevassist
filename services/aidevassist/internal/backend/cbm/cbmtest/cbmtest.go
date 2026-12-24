// Package cbmtest builds the scripted CBM stand-in of the tests.
package cbmtest

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// Binary builds cmd fakecbm and returns a wrapper script that selects the given script, plus the
// path of the log the fake appends to. script maps tool names to JSON payloads.
func Binary(t *testing.T, script map[string]any) (bin, logPath string) {
	t.Helper()

	_, file, _, _ := runtime.Caller(0)
	src := filepath.Join(filepath.Dir(filepath.Dir(file)), "fakecbm")
	binary := filepath.Join(t.TempDir(), "fakecbm")

	if msg, err := exec.Command("go", "build", "-o", binary, src).CombinedOutput(); err != nil {
		t.Fatalf("build fakecbm: %v\n%s", err, msg)
	}

	dir := t.TempDir()
	logPath = filepath.Join(dir, "log.jsonl")

	data, err := json.Marshal(script)
	if err != nil {
		t.Fatal(err)
	}

	scriptPath := filepath.Join(dir, "script.json")
	if err := os.WriteFile(scriptPath, data, 0o600); err != nil {
		t.Fatal(err)
	}

	bin = filepath.Join(dir, "cbm")
	body := "#!/bin/sh\nexport FAKE_CBM_SCRIPT=" + scriptPath + " FAKE_CBM_LOG=" + logPath + "\nexec " + binary + ` "$@"` + "\n"

	if err := os.WriteFile(bin, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}

	return bin, logPath
}
