package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"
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
	_, stdout, _ := exec1(t, "help")

	for _, name := range []string{"flow plan_load", "flow verify"} {
		if !strings.Contains(stdout, name) {
			t.Errorf("help = %q, want it to name %q", stdout, name)
		}
	}
}

// verifyRepo makes the working directory a repository with one commit on main and returns it.
func verifyRepo(t *testing.T) string {
	t.Helper()

	// The command must not need a daemon.
	t.Setenv("AIDEVASSIST_SOCKET", filepath.Join(t.TempDir(), "missing.sock"))

	root := t.TempDir()
	t.Chdir(root)

	if err := os.WriteFile("a.txt", []byte("a\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"add", "-A"},
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "start"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	return root
}

// verifyInput returns the input of a baseline run with a test command.
func verifyInput(t *testing.T, test string, more map[string]any) string {
	t.Helper()

	in := map[string]any{
		"branch": "main", "label": "l",
		"toolchain": map[string]any{"setup": []string{}, "test": test, "lint": nil, "format": "fmt <files> && true", "coverage": nil},
	}
	for key, value := range more {
		in[key] = value
	}

	data, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

func TestFlowVerify(t *testing.T) {
	root := verifyRepo(t)
	file := filepath.Join(t.TempDir(), "file")

	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	valid := verifyInput(t, "true", nil)

	cases := []struct {
		name, input string
		code        int
		want        string // status for exit 0, else a part of stderr
	}{
		{"green", valid, 0, "green"},
		{"red", verifyInput(t, "exit 1", nil), 0, "red"},
		{"blocked", verifyInput(t, "true", map[string]any{"branch": "other"}), 0, "blocked"},
		{"dry run", verifyInput(t, "true", map[string]any{"dry_run": true}), 0, "dry_run"},

		{"empty object", `{}`, exitUsage, "exactly one of plan and toolchain"},
		{"null", `null`, exitUsage, "exactly one of plan and toolchain"},
		{"no JSON", ``, exitUsage, "not valid JSON"},
		{"unknown field", verifyInput(t, "true", map[string]any{"mode": "fast"}), exitUsage, "mode"},
		{"toolchain without its keys", verifyInput(t, "true", map[string]any{"toolchain": map[string]any{}}), exitUsage, `"setup" is missing`},
		{"trailing data", valid + `{}`, exitUsage, "after the JSON object"},
		{"too much input", valid + strings.Repeat(" ", maxCLIInput), exitUsage, "larger than 1 MiB"},
		{"bad label", verifyInput(t, "true", map[string]any{"label": "a b"}), exitUsage, "label"},

		{"out below a file", verifyInput(t, "true", map[string]any{"out": filepath.Join(file, "out")}), exitFailure, "out"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			withStdin(t, c.input)

			code, stdout, stderr := exec1(t, "flow", "verify")
			if code != c.code {
				t.Fatalf("exit code = %d, want %d, stderr = %q", code, c.code, stderr)
			}

			if c.code != 0 {
				if stdout != "" || !strings.HasPrefix(stderr, "aidevassist flow verify: ") || !strings.Contains(stderr, c.want) {
					t.Errorf("stdout = %q, stderr = %q, want only a message with %q", stdout, stderr, c.want)
				}

				return
			}

			var out struct{ Status, Result string }
			if err := json.Unmarshal([]byte(stdout), &out); err != nil || out.Status != c.want || stderr != "" {
				t.Fatalf("stdout = %s, stderr = %q, err = %v, want status %q", stdout, stderr, err, c.want)
			}

			if !strings.Contains(stdout, "fmt <files> && true") && c.want != "blocked" {
				t.Errorf("stdout = %s, want the command unescaped", stdout)
			}

			if out.Result == "" {
				return
			}

			if data, err := os.ReadFile(out.Result); err != nil || string(data) != stdout {
				t.Errorf("result file = %s, err = %v, want the output", data, err)
			}
		})
	}

	if out, err := exec.Command("git", "-C", root, "status", "--porcelain").Output(); err != nil || len(out) != 0 {
		t.Errorf("status = %q, err = %v, want a clean tree", out, err)
	}
}

func TestFlowVerifyBrokenStreams(t *testing.T) {
	root := verifyRepo(t)

	var stdout, stderr bytes.Buffer

	if code := runFlow([]string{"verify"}, strings.NewReader(verifyInput(t, "true", nil)), brokenWriter{}, &stderr); code != exitFailure || !strings.Contains(stderr.String(), "pipe closed") {
		t.Errorf("broken stdout: exit code = %d, stderr = %q", code, stderr.String())
	}

	if _, err := os.Stat(filepath.Join(root, ".git", "aidevassist", "out", "verify-main-l.json")); err != nil {
		t.Errorf("the result file must exist: %v", err)
	}

	stderr.Reset()

	broken := iotest.ErrReader(errors.New("stdin was read"))
	if code := runFlow([]string{"verify", "extra"}, broken, &stdout, &stderr); code != exitUsage || strings.Contains(stderr.String(), "stdin was read") {
		t.Errorf("a usage error must not read stdin: exit code = %d, stderr = %q", code, stderr.String())
	}
}

func TestFlowVerifySignal(t *testing.T) {
	root := verifyRepo(t)
	marker := filepath.Join(t.TempDir(), "marker")

	// The marker exists only while the command runs, when the signal is already handled.
	go func() {
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(marker); err == nil {
				_ = syscall.Kill(os.Getpid(), syscall.SIGTERM) // the exit code below shows a failure

				return
			}
		}
	}()

	withStdin(t, verifyInput(t, "echo x >> a.txt; echo > "+marker+"; sleep 60", map[string]any{"timeout_ms": 30_000}))

	code, stdout, stderr := exec1(t, "flow", "verify")
	if code != exitFailure || stdout != "" || !strings.Contains(stderr, "interrupted") {
		t.Errorf("exit code = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}

	if data, err := os.ReadFile(filepath.Join(root, "a.txt")); err != nil || string(data) != "a\n" {
		t.Errorf("a.txt = %q, err = %v, want it restored", data, err)
	}
}

func TestInterruptSignals(t *testing.T) {
	cases := map[string]struct{ ignored, want []os.Signal }{
		"none ignored": {nil, []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP}},
		"under nohup":  {[]os.Signal{syscall.SIGHUP}, []os.Signal{syscall.SIGINT, syscall.SIGTERM}},
		"all ignored":  {[]os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP}, nil},
	}

	for name, c := range cases {
		got := interruptSignals(func(sig os.Signal) bool { return slices.Contains(c.ignored, sig) })
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: signals = %v, want %v", name, got, c.want)
		}
	}
}
