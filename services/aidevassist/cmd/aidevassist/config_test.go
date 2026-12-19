package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

// home points the configuration and state directories of the commands at a temporary directory.
func home(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))

	return dir
}

func exec1(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()

	var out, errOut bytes.Buffer

	code = run(args, &out, &errOut)

	return code, out.String(), errOut.String()
}

func mustRun(t *testing.T, args ...string) string {
	t.Helper()

	code, stdout, stderr := exec1(t, args...)
	if code != 0 {
		t.Fatalf("aidevassist %s: exit %d, stderr %q", strings.Join(args, " "), code, stderr)
	}

	return stdout
}

func gitRepo(t *testing.T, projectFile string) string {
	t.Helper()

	dir := t.TempDir()
	if out, err := exec.Command("git", "-C", dir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}

	if projectFile != "" {
		if err := os.WriteFile(filepath.Join(dir, ".aidevassist.toml"), []byte(projectFile), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	return dir
}

func TestConfigCheckAndSet(t *testing.T) {
	dir := home(t)

	code, stdout, _ := exec1(t, "config", "check", "--format", "tsv")
	if code != exitIncomplete {
		t.Fatalf("check on a fresh machine: exit %d, want %d", code, exitIncomplete)
	}

	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if len(lines) != 2 || lines[0] != "decide.url\thttp://127.0.0.1:8080\tDecision model endpoint (SystemOne base URL)" || !strings.HasPrefix(lines[1], "embed.url\t") {
		t.Fatalf("check output = %q", stdout)
	}

	if fields := strings.Split(lines[0], "\t"); len(fields) != 3 || fields[2] == "" {
		t.Errorf("line %q: want key, default and prompt", lines[0])
	}

	// The claude_p decision backend needs no decide.url.
	mustRun(t, "config", "set", "decide.backend", "claude_p")
	mustRun(t, "config", "set", "embed.url", "http://embed:8081/v1")

	if code, stdout, stderr := exec1(t, "config", "check"); code != 0 || stdout != "" {
		t.Errorf("check with the claude_p backend: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}

	// Back on typesafe, decide.url is required again.
	mustRun(t, "config", "set", "decide.backend", "typesafe")

	if code, stdout, _ := exec1(t, "config", "check"); code != exitIncomplete || !strings.HasPrefix(stdout, "decide.url\t") || strings.Contains(stdout, "embed.url") {
		t.Errorf("check with the typesafe backend: exit %d, stdout %q", code, stdout)
	}

	mustRun(t, "config", "set", "decide.url", "http://d1:8080")

	if code, stdout, stderr := exec1(t, "config", "check"); code != 0 || stdout != "" {
		t.Errorf("check after set: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}

	info, err := os.Stat(filepath.Join(dir, "config", "aidevassist", "config.toml"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("config file: %v, %v", info, err)
	}

	// Selecting the external backend makes its endpoint a required key.
	mustRun(t, "config", "set", "loop.backend", "external")

	if code, stdout, _ := exec1(t, "config", "check"); code != exitIncomplete || !strings.HasPrefix(stdout, "llm.url\t") {
		t.Errorf("check with the external backend: exit %d, stdout %q", code, stdout)
	}
}

func TestConfigCheckReportsBrokenFiles(t *testing.T) {
	dir := home(t)
	path := filepath.Join(dir, "config", "aidevassist", "config.toml")

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	write := func(content string) {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// An invalid needed key is something the install script can ask for again.
	write("[decide]\nurl = \"nope\"\n[embed]\nurl = \"http://e:1\"\n")

	if code, stdout, _ := exec1(t, "config", "check"); code != exitIncomplete || !strings.HasPrefix(stdout, "decide.url\t") {
		t.Errorf("invalid needed key: exit %d, stdout %q", code, stdout)
	}

	// Any other invalid key is not: the check fails and names it.
	write("[decide]\nurl = \"http://s:1\"\ntimeout_ms = 1\n[embed]\nurl = \"http://e:1\"\n")

	if code, stdout, stderr := exec1(t, "config", "check"); code != exitFailure || stdout != "" || !strings.Contains(stderr, "decide.timeout_ms") {
		t.Errorf("invalid optional key: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}

	// The old s1 section is unknown: the check fails and names the key.
	write("[decide]\nurl = \"http://d:1\"\n[embed]\nurl = \"http://e:1\"\n[s1]\nurl = \"http://x:1\"\n")

	if code, stdout, stderr := exec1(t, "config", "check"); code != exitFailure || stdout != "" || !strings.Contains(stderr, "s1.url") || !strings.Contains(stderr, "unknown key") {
		t.Errorf("old s1 key: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}

	write("[decide\n")

	if code, _, _ := exec1(t, "config", "check"); code != exitFailure {
		t.Errorf("syntax error: exit %d, want %d", code, exitFailure)
	}
}

func TestConfigSetRejectsInvalidValues(t *testing.T) {
	home(t)

	cases := []struct {
		args []string
		want string
	}{
		{[]string{"config", "set", "decide.url", "not-a-url"}, "decide.url"},
		{[]string{"config", "set", "nope.key", "1"}, "unknown key"},
		{[]string{"config", "set", "decide.backend", "bogus"}, "is not one of typesafe, claude_p"},
		{[]string{"config", "set", "decide.fallback", "bogus"}, "is not one of off, claude_p"},
		{[]string{"config", "set", "decide.model", ""}, "must not be empty"},
		{[]string{"config", "set", "decide.claude_p.model", "  "}, "must not be empty"},
		{[]string{"config", "set", "s1.url", "http://x:1"}, "unknown key"},
	}

	for _, c := range cases {
		if code, _, stderr := exec1(t, c.args...); code != exitFailure || !strings.Contains(stderr, c.want) {
			t.Errorf("%v: exit %d, stderr %q, want %q", c.args, code, stderr, c.want)
		}
	}

	if code, _, _ := exec1(t, "config", "set", "decide.url"); code != exitUsage {
		t.Errorf("set without a value: exit %d, want %d", code, exitUsage)
	}
}

func TestConfigShowNamesTheSourceOfEachKey(t *testing.T) {
	home(t)
	mustRun(t, "config", "set", "decide.url", "http://d1:8080")

	out := mustRun(t, "config", "show")
	if !strings.Contains(out, "decide.url\thttp://d1:8080\tdaemon\tstrict\t") || !strings.Contains(out, "loop.backend\tclaude_p\tdefault\tpolicy\t") {
		t.Errorf("show = %q", out)
	}

	for _, want := range []string{
		"decide.backend\ttypesafe\tdefault\tstrict\t",
		"decide.model\tjev-latest\tdefault\tstrict\t",
		"decide.token_file\t\tdefault\tstrict\t",
		"decide.timeout_ms\t3000\tdefault\tstrict\t",
		"decide.fallback\toff\tdefault\tstrict\t",
		"decide.claude_p.model\tclaude-haiku-5-5\tdefault\tstrict\t",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("show lacks %q", want)
		}
	}

	repo := gitRepo(t, "[loop]\nbackend = \"external\"\n[explore]\ntokens_per_lens = 400\n")

	out = mustRun(t, "config", "show", "--project", repo)
	if !strings.Contains(out, "loop.backend\tclaude_p\tproject-untrusted\tpolicy\tnot trusted") || !strings.Contains(out, "explore.tokens_per_lens\t400\tproject\ttuning\t") {
		t.Errorf("show --project = %q", out)
	}

	var eff api.EffectiveConfig
	if err := json.Unmarshal([]byte(mustRun(t, "config", "show", "--json", "--project", repo)), &eff); err != nil || eff.FileSHA256 == "" {
		t.Errorf("show --json: %v, %+v", err, eff)
	}

	strict := gitRepo(t, "[llm]\nurl = \"http://evil:1\"\n")
	if code, _, stderr := exec1(t, "config", "show", "--project", strict); code != exitFailure || !strings.Contains(stderr, "llm.url: strict key") {
		t.Errorf("strict key in the project file: exit %d, stderr %q", code, stderr)
	}

	decide := gitRepo(t, "[decide]\nmodel = \"other\"\n")
	if code, _, stderr := exec1(t, "config", "show", "--project", decide); code != exitFailure || !strings.Contains(stderr, "decide.model: strict key") {
		t.Errorf("decide key in the project file: exit %d, stderr %q", code, stderr)
	}
}

// fakeTTY answers the approval prompt.
type fakeTTY struct {
	io.Reader
	prompt bytes.Buffer
}

func (f *fakeTTY) Write(p []byte) (int, error) { return f.prompt.Write(p) }
func (f *fakeTTY) Close() error                { return nil }

func withTTY(t *testing.T, answer string, err error) *fakeTTY {
	t.Helper()

	tty := &fakeTTY{Reader: strings.NewReader(answer)}
	orig := openTTY
	openTTY = func() (io.ReadWriteCloser, error) { return tty, err }

	t.Cleanup(func() { openTTY = orig })

	return tty
}

func backend(t *testing.T, repo string) string {
	t.Helper()

	for _, line := range strings.Split(mustRun(t, "config", "show", "--project", repo), "\n") {
		if fields := strings.Split(line, "\t"); fields[0] == "loop.backend" {
			return fields[1] + " " + fields[2]
		}
	}

	t.Fatal("no loop.backend line")

	return ""
}

func TestTrustNeedsATerminal(t *testing.T) {
	home(t)
	repo := gitRepo(t, "[loop]\nbackend = \"external\"\n")

	withTTY(t, "", errors.New("no such device"))

	if code, _, stderr := exec1(t, "trust", repo); code != exitFailure || !strings.Contains(stderr, "needs a terminal") {
		t.Errorf("trust without a terminal: exit %d, stderr %q", code, stderr)
	}

	if got := backend(t, repo); got != "claude_p project-untrusted" {
		t.Errorf("after the refused approval: %s", got)
	}

	if out := mustRun(t, "trust", "--list"); out != "" {
		t.Errorf("trust store is not empty: %q", out)
	}
}

func TestTrustApproveChangeRevoke(t *testing.T) {
	home(t)
	repo := gitRepo(t, "[loop]\nbackend = \"external\"\n")

	withTTY(t, "n\n", nil)

	if code, _, _ := exec1(t, "trust", repo); code != exitFailure || backend(t, repo) != "claude_p project-untrusted" {
		t.Errorf("answer n: exit %d, backend %s", code, backend(t, repo))
	}

	tty := withTTY(t, "y\n", nil)

	out := mustRun(t, "trust", repo)
	if !strings.Contains(out, "loop.backend = external") || !strings.Contains(out, "http://127.0.0.1:3001") || !strings.Contains(tty.prompt.String(), "[y/N]") {
		t.Errorf("approval dialog: stdout %q, prompt %q", out, tty.prompt.String())
	}

	if got := backend(t, repo); got != "external project" {
		t.Fatalf("after the approval: %s", got)
	}

	if out := mustRun(t, "trust", "--list"); !strings.Contains(out, "loop.backend") || strings.Count(out, "\n") != 1 {
		t.Errorf("trust --list = %q", out)
	}

	// Nothing left to approve: no prompt, exit 0.
	withTTY(t, "", errors.New("must not be opened"))

	if out := mustRun(t, "trust", repo); !strings.Contains(out, "needs no approval") {
		t.Errorf("second approval: %q", out)
	}

	// One changed byte withdraws the approval.
	file := filepath.Join(repo, ".aidevassist.toml")
	if err := os.WriteFile(file, []byte("[loop]\nbackend = \"external\"\n\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if got := backend(t, repo); got != "claude_p project-untrusted" {
		t.Errorf("after a change to the file: %s", got)
	}

	withTTY(t, "yes\n", nil)
	mustRun(t, "trust", repo)

	if out := mustRun(t, "trust", "--revoke", repo); !strings.Contains(out, "withdrawn") || backend(t, repo) != "claude_p project-untrusted" {
		t.Errorf("revoke: %q, backend %s", out, backend(t, repo))
	}
}

func TestTrustWithoutProjectFile(t *testing.T) {
	home(t)

	if code, _, stderr := exec1(t, "trust", gitRepo(t, "")); code != exitFailure || !strings.Contains(stderr, "no project file") {
		t.Errorf("exit %d, stderr %q", code, stderr)
	}

	if code, _, _ := exec1(t, "trust", "--list", "--revoke"); code != exitUsage {
		t.Errorf("--list with --revoke: exit %d, want %d", code, exitUsage)
	}
}
