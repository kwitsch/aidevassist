package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gittest"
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

	dir := gittest.Repo(t)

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
	if len(lines) != 1 || lines[0] != "missing\tdecide.url\thttp://127.0.0.1:8080\tDecision model endpoint (SystemOne base URL)" {
		t.Fatalf("check output = %q", stdout)
	}

	if fields := strings.Split(lines[0], "\t"); len(fields) != 4 || fields[3] == "" {
		t.Errorf("line %q: want kind, key, default and prompt", lines[0])
	}

	// The claude_p decision backend needs no decision endpoint: nothing is missing.
	mustRun(t, "config", "set", "decide.backend", "claude_p")

	if code, stdout, _ := exec1(t, "config", "check"); code != 0 || stdout != "" {
		t.Errorf("check with the claude_p backend: exit %d, stdout %q", code, stdout)
	}

	mustRun(t, "config", "set", "decide.backend", "typesafe")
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

	if code, stdout, _ := exec1(t, "config", "check"); code != exitIncomplete || !strings.HasPrefix(stdout, "missing\tllm.url\t") {
		t.Errorf("check with the external backend: exit %d, stdout %q", code, stdout)
	}
}

// writeConfig writes the configuration file of the directory home returned.
func writeConfig(t *testing.T, dir, content string) {
	t.Helper()

	path := filepath.Join(dir, "config", "aidevassist", "config.toml")

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadConfigPointsToConfigCheck(t *testing.T) {
	dir := home(t)
	writeConfig(t, dir, "[decide]\nmodel = \"m\"\n")

	if cfg, err := loadConfig(); err != nil || cfg.String("decide.model") != "m" {
		t.Fatalf("a valid file: %v", err)
	}

	writeConfig(t, dir, "[decide]\ntimeout_ms = 1\n")

	_, err := loadConfig()
	if err == nil || !strings.HasPrefix(err.Error(), "configuration: ") || !strings.Contains(err.Error(), "decide.timeout_ms: 1 is outside 100..60000") ||
		!strings.HasSuffix(err.Error(), " (run `aidevassist config check`)") {
		t.Errorf("a broken file: %v", err)
	}
}

func TestConfigCheckReportsBrokenFiles(t *testing.T) {
	const missingURL = "missing\tdecide.url\thttp://127.0.0.1:8080\tDecision model endpoint (SystemOne base URL)\n"

	cases := map[string]struct{ file, want string }{
		"an invalid needed key is invalid and missing": {
			"[decide]\nurl = \"nope\"\n",
			"invalid\tdecide.url\tnot an http(s) URL\n" + missingURL,
		},
		"an invalid optional key and an unknown key": {
			"[decide]\nurl = \"http://d:1\"\ntimeout_ms = 1\n[s1]\nurl = \"http://x:1\"\n",
			"invalid\tdecide.timeout_ms\t1 is outside 100..60000\ninvalid\ts1.url\tunknown key\n",
		},
		"an invalid decide.url that is not needed": {
			"[decide]\nbackend = \"claude_p\"\nurl = \"nope\"\n",
			"invalid\tdecide.url\tnot an http(s) URL\n",
		},
		"an unknown key with a tab and a newline": {
			"\"a\\tb\\nc\" = 1\n[decide]\nurl = \"http://d:1\"\n",
			"invalid\t\"a\\tb\\nc\"\tunknown key\n",
		},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			writeConfig(t, home(t), c.file)

			if code, stdout, stderr := exec1(t, "config", "check"); code != exitIncomplete || stdout != c.want || stderr != "" {
				t.Errorf("exit %d, stdout %q, stderr %q, want exit %d and %q", code, stdout, stderr, exitIncomplete, c.want)
			}
		})
	}

	t.Run("a syntax error", func(t *testing.T) {
		writeConfig(t, home(t), "[decide\n")

		if code, stdout, stderr := exec1(t, "config", "check"); code != exitFailure || stdout != "" || stderr == "" {
			t.Errorf("exit %d, stdout %q, stderr %q, want exit %d", code, stdout, stderr, exitFailure)
		}
	})
}

func TestConfigUnset(t *testing.T) {
	writeConfig(t, home(t), "[decide]\nurl = \"http://d:1\"\nmodel = \"m\"\n")

	if out := mustRun(t, "config", "unset", "decide.model"); out != "" {
		t.Errorf("unset printed %q", out)
	}

	if out := mustRun(t, "config", "show"); !strings.Contains(out, "decide.model\tjev-latest\tdefault\t") || !strings.Contains(out, "decide.url\thttp://d:1\tdaemon\t") {
		t.Errorf("show after unset = %q", out)
	}

	if code, _, stderr := exec1(t, "config", "unset", "decide.model"); code != exitFailure || !strings.Contains(stderr, "aidevassist config unset: decide.model: not set in ") {
		t.Errorf("absent key: exit %d, stderr %q", code, stderr)
	}

	for _, args := range [][]string{{"config", "unset"}, {"config", "unset", "a", "b"}} {
		if code, _, stderr := exec1(t, args...); code != exitUsage || !strings.Contains(stderr, "unset <key>") {
			t.Errorf("%v: exit %d, stderr %q", args, code, stderr)
		}
	}
}

func TestConfigRepair(t *testing.T) {
	writeConfig(t, home(t), "[decide]\nurl = \"http://d:1\"\ntimeout_ms = 1\n[s1]\nurl = \"http://x:1\"\n")

	if code, _, _ := exec1(t, "config", "show"); code != exitFailure {
		t.Fatalf("show accepted the broken file: exit %d", code)
	}

	if code, stdout, _ := exec1(t, "config", "check"); code != exitIncomplete || strings.Count(stdout, "invalid\t") != 2 {
		t.Fatalf("check: exit %d, stdout %q", code, stdout)
	}

	mustRun(t, "config", "unset", "s1.url")
	mustRun(t, "config", "set", "decide.timeout_ms", "15000")

	if out := mustRun(t, "config", "check"); out != "" {
		t.Errorf("check after the repair = %q", out)
	}

	mustRun(t, "config", "show")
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
		{[]string{"config", "set", "build.docs_dir", "../x"}, "build.docs_dir: must be empty or a directory relative to the repository root"},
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
		"decide.timeout_ms\t15000\tdefault\tstrict\t",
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
	if err := json.Unmarshal([]byte(mustRun(t, "config", "show", "--format", "json", "--project", repo)), &eff); err != nil || eff.FileSHA256 == "" {
		t.Errorf("show --format json: %v, %+v", err, eff)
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

	for line := range strings.SplitSeq(mustRun(t, "config", "show", "--project", repo), "\n") {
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

// noMarker fails when the output holds a part of the marker FAKE-MARKER.
func noMarker(t *testing.T, what, output string) {
	t.Helper()

	if strings.Contains(output, "FAKE") || strings.Contains(output, "MARKER") {
		t.Errorf("%s quotes the file: %q", what, output)
	}
}

func TestConfigurationErrorsHoldNoToken(t *testing.T) {
	const missingURL = "missing\tdecide.url\thttp://127.0.0.1:8080\tDecision model endpoint (SystemOne base URL)\n"

	cases := map[string]struct {
		file, reason, checkOut string
		checkCode              int
	}{
		"value without quotes": {
			"[llm]\ntoken_file = FAKE-MARKER\n", "invalid TOML syntax at line 2 (key llm.token_file)", "", exitFailure,
		},
		"token on a line of its own": {
			"[llm]\nFAKE-MARKER==\n", "invalid TOML syntax at line 2", "", exitFailure,
		},
		"relative llm path": {
			"[llm]\ntoken_file = \"FAKE-MARKER\"\n", "llm.token_file: not an absolute path",
			"invalid\tllm.token_file\tnot an absolute path\n" + missingURL, exitIncomplete,
		},
		"relative decide path": {
			"[decide]\ntoken_file = \"FAKE-MARKER\"\n", "decide.token_file: not an absolute path",
			"invalid\tdecide.token_file\tnot an absolute path\n" + missingURL, exitIncomplete,
		},
	}

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			dir := home(t)
			socket := filepath.Join(t.TempDir(), "d.sock")

			writeConfig(t, dir, c.file)

			code, stdout, stderr := exec1(t, "config", "check")
			if code != c.checkCode || stdout != c.checkOut {
				t.Errorf("check: exit %d, stdout %q, want exit %d and %q", code, stdout, c.checkCode, c.checkOut)
			}

			noMarker(t, "config check", stdout+stderr)

			for _, args := range [][]string{{"config", "show"}, {"doctor", "--socket", socket}} {
				code, stdout, stderr := exec1(t, args...)
				if code != exitFailure || !strings.Contains(stderr, c.reason) {
					t.Errorf("%v: exit %d, stderr %q, want %q", args, code, stderr, c.reason)
				}

				noMarker(t, strings.Join(args, " "), stdout+stderr)
			}

			for _, args := range [][]string{{"config", "set", "decide.backend", "claude_p"}, {"config", "unset", "decide.model"}} {
				writeConfig(t, dir, c.file)

				_, stdout, stderr := exec1(t, args...)
				noMarker(t, strings.Join(args, " "), stdout+stderr)
			}
		})
	}

	t.Run("a relative path given to set", func(t *testing.T) {
		home(t)

		code, stdout, stderr := exec1(t, "config", "set", "llm.token_file", "FAKE-MARKER")
		if code != exitFailure || !strings.Contains(stderr, "llm.token_file: not an absolute path") {
			t.Errorf("exit %d, stderr %q", code, stderr)
		}

		noMarker(t, "config set", stdout+stderr)
	})
}

// An approval must be withdrawable when something is wrong, which is when it matters: with a project
// file the daemon rejects, and with a daemon configuration that does not load.
func TestTrustRevokeNeedsNoValidConfiguration(t *testing.T) {
	dir := home(t)
	repo := gitRepo(t, "[loop]\nbackend = \"external\"\n")
	file := filepath.Join(repo, ".aidevassist.toml")

	approve := func() {
		t.Helper()

		writeConfig(t, dir, "")

		if err := os.WriteFile(file, []byte("[loop]\nbackend = \"external\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		withTTY(t, "y\n", nil)
		mustRun(t, "trust", repo)

		if out := mustRun(t, "trust", "--list"); strings.Count(out, "\n") != 1 {
			t.Fatalf("trust --list after the approval = %q", out)
		}
	}

	broken := map[string]func(){
		"a rejected project file": func() {
			if err := os.WriteFile(file, []byte("[decide]\nmodel = \"other\"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"an unknown key in the daemon configuration": func() { writeConfig(t, dir, "[s1]\nurl = \"http://x:1\"\n") },
		"a daemon configuration that is no TOML":     func() { writeConfig(t, dir, "[decide\n") },
	}

	for name, breakIt := range broken {
		approve()
		breakIt()

		code, stdout, stderr := exec1(t, "trust", "--revoke", repo)
		if code != 0 || !strings.Contains(stdout, "Approval for ") || !strings.Contains(stdout, " withdrawn.") {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want the approval withdrawn", name, code, stdout, stderr)
		}

		if out := mustRun(t, "trust", "--list"); out != "" {
			t.Errorf("%s: trust --list after the revoke = %q", name, out)
		}

		if out := mustRun(t, "trust", "--revoke", repo); !strings.Contains(out, "No approval for ") {
			t.Errorf("%s: a second revoke = %q", name, out)
		}
	}

	// Granting still needs both to be valid.
	if code, _, _ := exec1(t, "trust", repo); code != exitFailure {
		t.Errorf("trust with a broken configuration: exit %d, want %d", code, exitFailure)
	}

	if code, _, stderr := exec1(t, "trust", "--revoke", t.TempDir()); code != exitFailure || !strings.Contains(stderr, "not a git repository") {
		t.Errorf("revoke outside a repository: exit %d, stderr %q", code, stderr)
	}
}

// The daemon of this test reads the files of its own directory, the CLI those of XDG_CONFIG_HOME and
// XDG_STATE_HOME: doctor must say so, because `config set` and `trust` then write past the daemon.
func TestDoctorComparesItsPathsWithTheDaemon(t *testing.T) {
	dir := home(t)
	socket := startDaemonWith(t, "[decide]\nurl = \"http://127.0.0.1:1\"\n")

	var out, errOut strings.Builder

	if code := runDoctor([]string{"--socket", socket, "--json"}, &out, &errOut); code != exitFailure {
		t.Errorf("exit %d, want %d; %s", code, exitFailure, errOut.String())
	}

	var rep struct {
		Checks []struct{ Name, Status, Detail string }
	}
	if err := json.Unmarshal([]byte(out.String()), &rep); err != nil {
		t.Fatal(err)
	}

	for _, c := range rep.Checks {
		if c.Name != "status" {
			continue
		}

		for _, path := range []string{
			filepath.Join(dir, "config", "aidevassist", "config.toml"), filepath.Join(dir, "state", "aidevassist", "trust.json"),
			filepath.Join(filepath.Dir(socket), "config.toml"), filepath.Join(filepath.Dir(socket), "trust.json"),
		} {
			if c.Status != "fail" || !strings.Contains(c.Detail, path) {
				t.Errorf("status = %+v, want a failure that names %s", c, path)
			}
		}

		return
	}

	t.Errorf("no status check in %+v", rep.Checks)
}

// planMode returns value and source of explore.plan.mode as `config show --project` prints them.
func planMode(t *testing.T, repo string) string {
	t.Helper()

	for line := range strings.SplitSeq(mustRun(t, "config", "show", "--project", repo), "\n") {
		if fields := strings.Split(line, "\t"); fields[0] == "explore.plan.mode" {
			return fields[1] + " " + fields[2]
		}
	}

	t.Fatal("no explore.plan.mode line")

	return ""
}

// The local plan mode sends the task and the file map to embed.url: a project file gets it only
// with an approval, and the dialog names that endpoint.
func TestLocalPlanModeOfAProjectNeedsTrust(t *testing.T) {
	home(t)
	repo := gitRepo(t, "[explore.plan]\nmode = \"local\"\n")

	if got := planMode(t, repo); got != "claude_p project-untrusted" {
		t.Errorf("before the approval: %s", got)
	}

	withTTY(t, "y\n", nil)

	out := mustRun(t, "trust", repo)
	if !strings.Contains(out, "explore.plan.mode = local") || !strings.Contains(out, "Target endpoint (embed.url): http://127.0.0.1:8081/v1") || strings.Contains(out, "llm.url") {
		t.Errorf("approval dialog: %q, want the key and embed.url as its endpoint", out)
	}

	if got := planMode(t, repo); got != "local project" {
		t.Errorf("after the approval: %s", got)
	}

	// A mode that sends nothing new needs no approval.
	off := gitRepo(t, "[explore.plan]\nmode = \"off\"\n")
	if got := planMode(t, off); got != "off project" {
		t.Errorf("mode off: %s", got)
	}
}

// The approval dialog names the recipient of every value it lists: an external value without one
// would be approved without its recipient.
func TestEveryExternalKeyHasItsEndpoint(t *testing.T) {
	for _, k := range config.Keys() {
		for _, value := range k.External {
			if target, ok := config.Lookup(endpointOf(k.Name, value)); !ok || target.Class != config.Strict {
				t.Errorf("%s = %s has no strict recipient key", k.Name, value)
			}
		}
	}

	if got := endpointOf("loop.backend", "claude_p"); got != "" {
		t.Errorf("claude_p has the recipient key %q", got)
	}
}

func TestTrustNamesTheOpencodeModelOnce(t *testing.T) {
	dir := home(t)
	repo := gitRepo(t, "[explore.plan]\nmode = \"opencode_run\"\n[explore.concept]\nmode = \"opencode_run\"\n")

	if got := planMode(t, repo); got != "claude_p project-untrusted" {
		t.Errorf("before the approval: %s", got)
	}

	withTTY(t, "n\n", nil)

	if _, out, _ := exec1(t, "trust", repo); strings.Count(out, "Target model (loop.opencode_run.model): not set\n") != 1 || strings.Contains(out, "Target endpoint") {
		t.Errorf("dialog without a model = %q", out)
	}

	writeConfig(t, dir, "[loop.opencode_run]\nmodel = \"acme/fast\"\n")
	withTTY(t, "y\n", nil)

	if out := mustRun(t, "trust", repo); !strings.Contains(out, "explore.plan.mode = opencode_run") || strings.Count(out, "Target model (loop.opencode_run.model): acme/fast\n") != 1 {
		t.Errorf("dialog = %q", out)
	}

	if got := planMode(t, repo); got != "opencode_run project" {
		t.Errorf("after the approval: %s", got)
	}
}

func TestConfigShowPrintsTheDocsDirForScripts(t *testing.T) {
	home(t)

	for _, c := range []struct{ file, want string }{
		{"[build]\ndocs_dir = \"docs/build\"\n", "build.docs_dir\tdocs/build\tproject\tpolicy\t"},
		{"", "build.docs_dir\t\tdefault\tpolicy\t"},
	} {
		code, stdout, stderr := exec1(t, "config", "show", "--project", gitRepo(t, c.file))
		if code != 0 || stderr != "" || !strings.Contains("\n"+stdout, "\n"+c.want) {
			t.Errorf("exit %d, stderr %q, want a line that starts with %q in %q", code, stderr, c.want, stdout)
		}
	}
}

func TestConfigCheckNamesAMissingOpencodeModel(t *testing.T) {
	dir := home(t)
	writeConfig(t, dir, "[decide]\nurl = \"http://127.0.0.1:1\"\n[loop]\nbackend = \"opencode_run\"\n")

	code, stdout, _ := exec1(t, "config", "check", "--format", "tsv")
	if want := "missing\tloop.opencode_run.model\t\topencode model for generative work, plans and concept lenses (provider/model)\n"; code != exitIncomplete || stdout != want {
		t.Errorf("exit %d, stdout %q, want %d and %q", code, stdout, exitIncomplete, want)
	}
}
