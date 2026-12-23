package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
)

// planInput returns the JSON input that names path.
func planInput(t *testing.T, path string) string {
	t.Helper()

	data, err := json.Marshal(map[string]string{"plan": path})
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

// planFixture returns the absolute path of a fixture of internal/flow.
func planFixture(t *testing.T, name string) string {
	t.Helper()

	path, err := filepath.Abs(filepath.Join("..", "..", "internal", "flow", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}

	return path
}

func TestFlowPlanLoad(t *testing.T) {
	// The command must not need a daemon.
	t.Setenv("AIDEVASSIST_SOCKET", filepath.Join(t.TempDir(), "missing.sock"))

	dir := t.TempDir()

	write := func(name string, data []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}

		return path
	}

	valid := planInput(t, planFixture(t, "valid.md"))

	cases := []struct {
		name, input string
		code        int
		status      string // for exit 0
		stderr      string // for the others
	}{
		{"valid plan", valid, 0, "ok", ""},
		{"minor finding", planInput(t, planFixture(t, "placeholder.md")), 0, "ok", ""},
		{"blocking finding", planInput(t, planFixture(t, "task_ids.md")), 0, "invalid", ""},
		{"white space after the object", valid + " \n", 0, "ok", ""},

		{"empty input", "", exitUsage, "", "not valid JSON"},
		{"broken JSON", `{"plan":`, exitUsage, "", "not valid JSON"},
		{"wrong type", `{"plan":1}`, exitUsage, "", "not valid JSON"},
		{"unknown field", `{"plan":"/x.md","mode":"fast"}`, exitUsage, "", "mode"},
		{"trailing data", valid + `{}`, exitUsage, "", "after the JSON object"},
		{"trailing garbage", valid + `x`, exitUsage, "", "after the JSON object"},
		{"too much input", valid + strings.Repeat(" ", maxCLIInput), exitUsage, "", "larger than 1 MiB"},
		{"no plan", `{}`, exitUsage, "", "absolute path"},
		{"null", `null`, exitUsage, "", "absolute path"},
		{"relative plan", `{"plan":"x.md"}`, exitUsage, "", "absolute path"},

		{"missing file", planInput(t, filepath.Join(dir, "missing.md")), exitFailure, "", "no such file"},
		{"directory", planInput(t, dir), exitFailure, "", "not a regular file"},
		{"file too large", planInput(t, write("large.md", bytes.Repeat([]byte("a"), 4<<20+1))), exitFailure, "", "larger than 4 MiB"},
		{"invalid UTF-8", planInput(t, write("latin1.md", []byte("caf\xe9"))), exitFailure, "", "not valid UTF-8"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			withStdin(t, c.input)

			code, stdout, stderr := exec1(t, "flow", "plan_load")
			if code != c.code {
				t.Fatalf("exit code = %d, want %d, stderr = %q", code, c.code, stderr)
			}

			if c.code != 0 {
				if stdout != "" || !strings.HasPrefix(stderr, "aidevassist flow plan_load: ") || !strings.Contains(stderr, c.stderr) {
					t.Errorf("stdout = %q, stderr = %q, want only a message with %q", stdout, stderr, c.stderr)
				}

				return
			}

			var out struct{ Status string }
			if err := json.Unmarshal([]byte(stdout), &out); err != nil || out.Status != c.status || stderr != "" {
				t.Errorf("status = %q, want %q, err = %v, stderr = %q", out.Status, c.status, err, stderr)
			}
		})
	}
}

func TestFlowPlanLoadOutput(t *testing.T) {
	input := planInput(t, planFixture(t, "valid.md"))

	withStdin(t, input)
	_, first, _ := exec1(t, "flow", "plan_load")

	withStdin(t, input)
	_, second, _ := exec1(t, "flow", "plan_load")

	if first == "" || first != second {
		t.Errorf("two runs differ:\n%s\n%s", first, second)
	}

	for _, part := range []string{"<files>", "&& golangci-lint", `"findings":[]`, `"coverage":null`, `"waves":[[1,2],[3]]`} {
		if !strings.Contains(first, part) {
			t.Errorf("output = %s, want it to contain %s", first, part)
		}
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("pipe closed") }

func TestFlowReportsBrokenStreams(t *testing.T) {
	var stdout, stderr bytes.Buffer

	input := strings.NewReader(planInput(t, planFixture(t, "valid.md")))
	if code := runFlow([]string{"plan_load"}, input, brokenWriter{}, &stderr); code != exitFailure || !strings.Contains(stderr.String(), "pipe closed") {
		t.Errorf("broken stdout: exit code = %d, stderr = %q", code, stderr.String())
	}

	stderr.Reset()

	broken := iotest.ErrReader(errors.New("stdin was read"))
	if code := runFlow([]string{"plan_load"}, broken, &stdout, &stderr); code != exitUsage || !strings.Contains(stderr.String(), "stdin was read") {
		t.Errorf("broken stdin: exit code = %d, stderr = %q", code, stderr.String())
	}

	stderr.Reset()

	if code := runFlow(nil, broken, &stdout, &stderr); code != exitUsage || strings.Contains(stderr.String(), "stdin was read") {
		t.Errorf("a usage error must not read stdin: exit code = %d, stderr = %q", code, stderr.String())
	}
}

func TestHelpNamesFlow(t *testing.T) {
	if _, stdout, _ := exec1(t, "help"); !strings.Contains(stdout, "flow plan_load") {
		t.Errorf("help = %q", stdout)
	}
}
