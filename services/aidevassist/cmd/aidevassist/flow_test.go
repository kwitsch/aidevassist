package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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

// flowCall runs a session command with input and checks its exit code. For a code other than 0 it
// checks that the command printed nothing but a message with want, and reports false; for 0 it
// returns the output.
func flowCall(t *testing.T, command, input string, code int, want string) (stdout string, ok bool) {
	t.Helper()
	withStdin(t, input)

	got, stdout, stderr := exec1(t, "flow", command)
	if got != code {
		t.Fatalf("exit code = %d, want %d, stderr = %q", got, code, stderr)
	}

	if code != 0 {
		if stdout != "" || !strings.HasPrefix(stderr, "aidevassist flow "+command+": ") || !strings.Contains(stderr, want) {
			t.Errorf("stdout = %q, stderr = %q, want only a message with %q", stdout, stderr, want)
		}

		return "", false
	}

	if stderr != "" {
		t.Errorf("stderr = %q, want none", stderr)
	}

	return stdout, true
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
			stdout, ok := flowCall(t, "plan_load", c.input, c.code, c.stderr)
			if !ok {
				return
			}

			var out struct{ Status string }
			if err := json.Unmarshal([]byte(stdout), &out); err != nil || out.Status != c.status {
				t.Errorf("status = %q, want %q, err = %v", out.Status, c.status, err)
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

// flowStub is the input of a session command that is valid when it names something.
type flowStub struct {
	Name string `json:"name"`
}

func (in flowStub) Check() error {
	if in.Name == "" {
		return errors.New("name is required")
	}

	return nil
}

func TestRunFlowCommand(t *testing.T) {
	calls := 0
	call := func(in flowStub) (map[string]string, error) {
		calls++

		if in.Name == "fail" {
			return nil, errors.New("no result")
		}

		return map[string]string{"got": in.Name + " <&>"}, nil
	}

	cases := []struct {
		name, input    string
		code, calls    int
		stdout, stderr string
	}{
		{"a result", `{"name":"x"}`, 0, 1, `{"got":"x <&>"}` + "\n", ""},
		{"input of another command", `{"name":"x","more":1}`, exitUsage, 0, "",
			"aidevassist flow stub: the input is not valid JSON for this command: json: unknown field \"more\"\n"},
		{"input that Check refuses", `{}`, exitUsage, 0, "", "aidevassist flow stub: name is required\n"},
		{"no result", `{"name":"fail"}`, exitFailure, 1, "", "aidevassist flow stub: no result\n"},
	}

	for _, c := range cases {
		var stdout, stderr bytes.Buffer

		calls = 0

		code := runFlowCommand("stub", strings.NewReader(c.input), &stdout, &stderr, call)
		if code != c.code || calls != c.calls || stdout.String() != c.stdout || stderr.String() != c.stderr {
			t.Errorf("%s: exit code = %d, calls = %d, stdout = %q, stderr = %q, want %d, %d, %q, %q",
				c.name, code, calls, stdout.String(), stderr.String(), c.code, c.calls, c.stdout, c.stderr)
		}
	}

	var stderr bytes.Buffer

	code := runFlowCommand("stub", strings.NewReader(`{"name":"x"}`), brokenWriter{}, &stderr, call)
	if code != exitFailure || stderr.String() != "aidevassist flow stub: pipe closed\n" {
		t.Errorf("broken stdout: exit code = %d, stderr = %q", code, stderr.String())
	}
}

func TestHerePassesTheWorkingDirectory(t *testing.T) {
	t.Chdir(t.TempDir())

	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	call := here(func(ctx context.Context, dir, in string) (string, error) { return dir + ": " + in, ctx.Err() })
	if got, err := call("x"); err != nil || got != dir+": x" {
		t.Errorf("result = %q, err = %v, want %q from an open context", got, err, dir+": x")
	}
}

func TestHelpNamesFlow(t *testing.T) {
	_, stdout, _ := exec1(t, "help")

	for _, name := range []string{"flow plan_load", "flow verify", "flow ci", "flow merge"} {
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

	gitHere(t, "init", "-q", "-b", "main")
	gitHere(t, "add", "-A")
	gitHere(t, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "start")

	return root
}

// verifyInput returns the input of a baseline run with a test command.
func verifyInput(t *testing.T, test string, more map[string]any) string {
	t.Helper()

	in := map[string]any{
		"branch": "main", "label": "l",
		"toolchain": map[string]any{"setup": []string{}, "test": test, "lint": nil, "format": "fmt <files> && true", "coverage": nil},
	}
	maps.Copy(in, more)

	data, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

func TestFlowVerify(t *testing.T) {
	verifyRepo(t)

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
			stdout, ok := flowCall(t, "verify", c.input, c.code, c.want)
			if !ok {
				return
			}

			var out struct{ Status, Result string }
			if err := json.Unmarshal([]byte(stdout), &out); err != nil || out.Status != c.want {
				t.Fatalf("stdout = %s, err = %v, want status %q", stdout, err, c.want)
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

	if got := gitHere(t, "status", "--porcelain"); got != "" {
		t.Errorf("status = %q, want a clean tree", got)
	}
}

func TestFlowVerifyBrokenStreams(t *testing.T) {
	root := verifyRepo(t)

	var stdout, stderr bytes.Buffer

	if code := runFlow([]string{"verify"}, strings.NewReader(verifyInput(t, "true", nil)), brokenWriter{}, &stderr); code != exitFailure || !strings.Contains(stderr.String(), "pipe closed") {
		t.Errorf("broken stdout: exit code = %d, stderr = %q", code, stderr.String())
	}

	// The name ends in a hash of the branch and the label.
	if files, err := filepath.Glob(filepath.Join(root, ".git", "aidevassist", "out", "verify-main-l-*.json")); err != nil || len(files) != 1 {
		t.Errorf("result files = %q, err = %v, want one", files, err)
	}

	stderr.Reset()

	broken := iotest.ErrReader(errors.New("stdin was read"))
	if code := runFlow([]string{"verify", "extra"}, broken, &stdout, &stderr); code != exitUsage || strings.Contains(stderr.String(), "stdin was read") {
		t.Errorf("a usage error must not read stdin: exit code = %d, stderr = %q", code, stderr.String())
	}
}

// signalAt sends SIGTERM to the test process once marker exists. The exit code of the command that
// runs then shows whether the signal arrived.
func signalAt(marker string) {
	go func() {
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(marker); err == nil {
				_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)

				return
			}
		}
	}()
}

func TestFlowVerifySignal(t *testing.T) {
	root := verifyRepo(t)
	marker := filepath.Join(t.TempDir(), "marker")

	// The marker exists only while the command runs, when the signal is already handled.
	signalAt(marker)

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

// putOnPath puts an executable script in front of PATH.
func putOnPath(t *testing.T, name, script string) {
	t.Helper()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// isolateGit keeps the settings and the git variables of the developer out of a test.
func isolateGit(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	for _, v := range os.Environ() {
		name, _, _ := strings.Cut(v, "=")
		if !strings.HasPrefix(name, "GIT_") {
			continue
		}

		t.Setenv(name, "") // restores the old value after the test

		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
}

// ciCheckout makes the working directory a checkout whose branch main is pushed to a remote with a
// GitHub URL, and puts a gh on PATH that knows one failed job. ssh is a script that serves a local
// bare repository: neither git nor gh talks to a host, whatever the developer has configured.
func ciCheckout(t *testing.T) string {
	t.Helper()

	root := verifyRepo(t)
	t.Setenv("CLAUDE_PROJECT_DIR", root)
	t.Setenv("AIDEVASSIST_DECIDE_CHILD", "")
	isolateGit(t)

	dir := t.TempDir()
	bare, ssh := filepath.Join(dir, "remote.git"), filepath.Join(dir, "ssh")

	if err := os.WriteFile(ssh, []byte("#!/bin/sh\nexec git upload-pack '"+bare+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	for _, args := range [][]string{
		{"init", "-q", "--bare", bare},
		{"push", "-q", bare, "main"},
		{"branch", "local"},
		{"remote", "add", "origin", "git@github.com:owner/repo.git"},
		{"config", "ssh.variant", "simple"},
		{"config", "core.sshCommand", ssh},
	} {
		gitHere(t, args...)
	}

	putOnPath(t, "gh", fmt.Sprintf(`#!/bin/sh
for last in "$@"; do :; done
case "$last" in
*/actions/runs?*) echo '{"workflow_runs":[]}' ;;
*/check-runs?*) echo '{"check_runs":[{"id":41,"name":"test","head_sha":"%s","status":"completed","conclusion":"failure","details_url":"https://github.com/owner/repo/actions/runs/7/job/41","app":{"slug":"github-actions"}}]}' ;;
*/status?*) echo '{"statuses":[]}' ;;
*/pulls?*) echo '[]' ;;
*/logs) printf 'a && b\n##[error]exit code 1\n' ;;
*) echo "unexpected path $last" >&2; exit 1 ;;
esac
`, gitHere(t, "rev-parse", "HEAD")))

	return root
}

type ciOutput struct {
	Status, Detail string
	Jobs           []struct {
		Name, State, RerunID, Reason, Log, Cause string
		P                                        *float64
	}
}

func TestFlowCI(t *testing.T) {
	ciCheckout(t)

	const valid = `{"branch":"main","wait_ms":0,"classify":false}`

	cases := []struct {
		name, input string
		code        int
		want        string // status for exit 0, else a part of stderr
	}{
		{"failed", valid, 0, "failed"},
		{"not pushed", `{"branch":"local"}`, 0, "blocked"},

		{"empty object", `{}`, exitUsage, "aidevassist flow ci: branch is required\n"},
		{"null", `null`, exitUsage, "branch is required"},
		{"no JSON", ``, exitUsage, "not valid JSON"},
		{"unknown field", `{"branch":"main","mode":"fast"}`, exitUsage, "mode"},
		{"trailing data", valid + `{}`, exitUsage, "after the JSON object"},
		{"too much input", valid + strings.Repeat(" ", maxCLIInput), exitUsage, "larger than 1 MiB"},
		{"wait too long", `{"branch":"main","wait_ms":570001}`, exitUsage, "wait_ms"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			stdout, ok := flowCall(t, "ci", c.input, c.code, c.want)
			if !ok {
				return
			}

			var out ciOutput
			if err := json.Unmarshal([]byte(stdout), &out); err != nil || out.Status != c.want {
				t.Fatalf("stdout = %s, err = %v, want status %q", stdout, err, c.want)
			}

			if c.want == "blocked" && !strings.HasPrefix(out.Detail, "not pushed") {
				t.Errorf("detail = %q", out.Detail)
			}

			if c.want == "failed" && !strings.Contains(stdout, `a && b`) {
				t.Errorf("stdout = %s, want the log unescaped", stdout)
			}
		})
	}
}

func TestFlowCICause(t *testing.T) {
	root := ciCheckout(t)

	const input = `{"branch":"main","wait_ms":0}`

	run := func(t *testing.T) ciOutput {
		t.Helper()
		withStdin(t, input)

		var out ciOutput
		if err := json.Unmarshal([]byte(mustRun(t, "flow", "ci")), &out); err != nil {
			t.Fatal(err)
		}

		if len(out.Jobs) != 1 || out.Status != "failed" || out.Jobs[0].RerunID != "7" || out.Jobs[0].Reason != "exit code 1" || out.Jobs[0].Log == "" {
			t.Fatalf("output = %+v, want one failed job of %s with its log", out, root)
		}

		return out
	}

	// verifyRepo names a socket that does not exist.
	if out := run(t); out.Jobs[0].Cause != "" || out.Jobs[0].P != nil || !strings.Contains(out.Detail, "1 questions about a cause failed") {
		t.Errorf("without a daemon: output = %+v", out)
	}

	bin := filepath.Join(t.TempDir(), "claude")
	script := `#!/bin/sh
cat > /dev/null
echo '{"is_error":false,"result":"","structured_output":{"answers":{"q0":{"type":"choice","choice":"code-caused","confidence":0.7,"probabilities":{"code-caused":0.8,"flaky-infra":0.2}}}}}'
`

	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	t.Setenv("AIDEVASSIST_SOCKET", startDaemonWith(t, fmt.Sprintf("[decide]\nbackend = \"claude_p\"\ntimeout_ms = 30000\n[explore.bin]\nclaude = %q\n", bin)))
	// The question is about the checkout that ci works on, not about the project of the session.
	t.Setenv("CLAUDE_PROJECT_DIR", t.TempDir())

	if out := run(t); out.Jobs[0].Cause != "code-caused" || out.Jobs[0].P == nil || *out.Jobs[0].P != 0.8 || out.Detail != "" {
		t.Errorf("with a daemon: output = %+v", out)
	}
}

// noCheckout returns a directory that is no checkout: git stops at its .git file instead of finding
// a repository above the temp directory.
func noCheckout(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: /missing\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	return dir
}

func TestFlowCIWithoutAResult(t *testing.T) {
	ciCheckout(t)

	var stdout, stderr bytes.Buffer

	input := `{"branch":"local"}`
	if code := runFlow([]string{"ci"}, strings.NewReader(input), brokenWriter{}, &stderr); code != exitFailure || !strings.Contains(stderr.String(), "pipe closed") {
		t.Errorf("broken stdout: exit code = %d, stderr = %q", code, stderr.String())
	}

	stderr.Reset()

	broken := iotest.ErrReader(errors.New("stdin was read"))
	if code := runFlow([]string{"ci", "extra"}, broken, &stdout, &stderr); code != exitUsage || strings.Contains(stderr.String(), "stdin was read") {
		t.Errorf("a usage error must not read stdin: exit code = %d, stderr = %q", code, stderr.String())
	}

	t.Chdir(noCheckout(t))
	withStdin(t, input)

	if code, stdout, stderr := exec1(t, "flow", "ci"); code != exitFailure || stdout != "" || !strings.HasPrefix(stderr, "aidevassist flow ci: not a git repository") {
		t.Errorf("no checkout: exit code = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
}

func TestFlowCISignal(t *testing.T) {
	ciCheckout(t)

	marker := filepath.Join(t.TempDir(), "marker")
	putOnPath(t, "gh", "#!/bin/sh\necho > '"+marker+"'\nexec sleep 60\n")

	// The marker exists only while gh runs, when the signal is already handled.
	signalAt(marker)

	withStdin(t, `{"branch":"main"}`)

	code, stdout, stderr := exec1(t, "flow", "ci")
	if code != exitFailure || stdout != "" || stderr != "aidevassist flow ci: interrupted\n" {
		t.Errorf("exit code = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
}

// gitHere runs git in the working directory.
func gitHere(t *testing.T, args ...string) string {
	t.Helper()

	out, err := exec.Command("git", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}

	return strings.TrimSpace(string(out))
}

// mergeCheckout makes the working directory a checkout of main with two task branches in worktrees of
// their own: clean merges, clash conflicts in a.txt.
func mergeCheckout(t *testing.T) (root, clean, clash string) {
	t.Helper()
	isolateGit(t)

	root = verifyRepo(t)
	gitHere(t, "config", "user.name", "t")
	gitHere(t, "config", "user.email", "t@example.com")
	gitHere(t, "config", "commit.gpgsign", "false")

	add := func(branch, file string) string {
		path := filepath.Join(t.TempDir(), "wt")
		gitHere(t, "worktree", "add", "-q", "-b", branch, path)

		if err := os.WriteFile(filepath.Join(path, file), []byte(branch+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		gitHere(t, "-C", path, "add", "-A")
		gitHere(t, "-C", path, "commit", "-q", "-m", branch)

		return path
	}

	clean, clash = add("clean", "b.txt"), add("clash", "a.txt")

	if err := os.WriteFile("a.txt", []byte("main\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	gitHere(t, "commit", "-q", "-a", "-m", "main")

	return root, clean, clash
}

// mergeInput returns the input for one entry.
func mergeInput(target, branch, worktree string) string {
	return fmt.Sprintf(`{"target":%q,"entries":[{"id":1,"branch":%q,"worktree":%q}]}`, target, branch, worktree)
}

func TestFlowMerge(t *testing.T) {
	_, clean, clash := mergeCheckout(t)
	valid := mergeInput("main", "clean", clean)

	// The valid call comes last: the calls before it must leave the checkout as it is.
	cases := []struct {
		name, input string
		code        int
		want        string // status for exit 0, else a part of stderr
	}{
		{"empty object", `{}`, exitUsage, "aidevassist flow merge: target is required\n"},
		{"null", `null`, exitUsage, "target is required"},
		{"no JSON", ``, exitUsage, "not valid JSON"},
		{"unknown field", `{"target":"main","force":true}`, exitUsage, "force"},
		{"duplicate id", `{"target":"main","entries":[{"id":1,"branch":"a"},{"id":1,"branch":"b"}]}`, exitUsage, "entries[1].id"},
		{"trailing data", valid + `{}`, exitUsage, "after the JSON object"},
		{"too much input", valid + strings.Repeat(" ", maxCLIInput), exitUsage, "larger than 1 MiB"},

		{"blocked", mergeInput("other", "clean", clean), 0, "blocked"},
		{"conflict", mergeInput("main", "clash", clash), 0, "conflict"},
		{"merged", valid, 0, "merged"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			stdout, ok := flowCall(t, "merge", c.input, c.code, c.want)
			if !ok {
				return
			}

			var out struct{ Status string }
			if err := json.Unmarshal([]byte(stdout), &out); err != nil || out.Status != c.want {
				t.Errorf("stdout = %s, err = %v, want status %q", stdout, err, c.want)
			}

			if strings.Count(stdout, "\n") != 1 {
				t.Errorf("stdout = %q, want one line", stdout)
			}

			if got := gitHere(t, "status", "--porcelain"); got != "" {
				t.Errorf("status = %q, want a clean tree", got)
			}
		})
	}

	if got := gitHere(t, "branch", "--format=%(refname:short)"); got != "clash\nmain" {
		t.Errorf("branches = %q, want the merged one gone", got)
	}

	if got := gitHere(t, "worktree", "list"); strings.Contains(got, clean) || !strings.Contains(got, clash) {
		t.Errorf("worktrees = %q, want only the merged one gone", got)
	}
}

func TestFlowMergeWithoutAResult(t *testing.T) {
	_, clean, _ := mergeCheckout(t)
	input := mergeInput("main", "clean", clean)

	var stdout, stderr bytes.Buffer

	broken := iotest.ErrReader(errors.New("stdin was read"))
	if code := runFlow([]string{"merge", "extra"}, broken, &stdout, &stderr); code != exitUsage || strings.Contains(stderr.String(), "stdin was read") {
		t.Errorf("a usage error must not read stdin: exit code = %d, stderr = %q", code, stderr.String())
	}

	stderr.Reset()

	if code := runFlow([]string{"merge"}, strings.NewReader(input), brokenWriter{}, &stderr); code != exitFailure || !strings.Contains(stderr.String(), "pipe closed") {
		t.Errorf("broken stdout: exit code = %d, stderr = %q", code, stderr.String())
	}

	if got := gitHere(t, "log", "-1", "--format=%s"); !strings.HasPrefix(got, "Merge branch 'clean'") {
		t.Errorf("last commit = %q, want the merge to stay", got)
	}

	t.Chdir(noCheckout(t))
	withStdin(t, input)

	if code, stdout, stderr := exec1(t, "flow", "merge"); code != exitFailure || stdout != "" || !strings.HasPrefix(stderr, "aidevassist flow merge: not a git repository") {
		t.Errorf("no checkout: exit code = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
}

func TestFlowMergeSignal(t *testing.T) {
	root, clean, _ := mergeCheckout(t)
	marker := filepath.Join(t.TempDir(), "marker")
	hook := filepath.Join(root, ".git", "hooks", "pre-merge-commit")

	if err := os.MkdirAll(filepath.Dir(hook), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(hook, []byte("#!/bin/sh\necho > '"+marker+"'\nsleep 60\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	// The marker exists only while the hook runs, when the signal is already handled.
	signalAt(marker)

	withStdin(t, mergeInput("main", "clean", clean))

	// The merge was cut off before git recorded it, so the file of the branch was moved out of the
	// checkout: the message says where to.
	sum := sha256.Sum256([]byte("main"))
	stray := filepath.Join(root, ".git", "aidevassist", "out", "merge-stray-main-"+hex.EncodeToString(sum[:4]))

	code, stdout, stderr := exec1(t, "flow", "merge")
	if code != exitFailure || stdout != "" || stderr != "aidevassist flow merge: interrupted; new files were moved to "+stray+"\n" {
		t.Errorf("exit code = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}

	if entries, err := os.ReadDir(stray); err != nil || len(entries) != 1 {
		t.Errorf("stray directory = %v, err = %v, want the one file of the branch", entries, err)
	}

	if got := gitHere(t, "status", "--porcelain"); got != "" {
		t.Errorf("status = %q, want a clean tree", got)
	}

	if got := gitHere(t, "log", "-1", "--format=%s"); got != "main" {
		t.Errorf("last commit = %q, want no merge", got)
	}
}
