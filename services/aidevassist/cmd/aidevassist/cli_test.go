package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/daemon"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gates"
)

// startDaemon runs a foreground daemon with defaults and returns its socket path.
func startDaemon(t *testing.T) string {
	t.Helper()

	return startDaemonWith(t, "")
}

// startDaemonWith runs a foreground daemon with the given configuration file content (empty means
// defaults) and returns its socket path.
func startDaemonWith(t *testing.T, configTOML string) string {
	t.Helper()

	dir := t.TempDir()
	socket := filepath.Join(dir, "daemon.sock")
	configPath := filepath.Join(dir, "config.toml")

	if configTOML != "" {
		if err := os.WriteFile(configPath, []byte(configTOML), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	d, err := daemon.New(daemon.Options{ConfigPath: configPath, TrustPath: filepath.Join(dir, "trust.json")})
	if err != nil {
		t.Fatal(err)
	}

	ln, err := daemon.Listen(socket)
	if err != nil {
		t.Fatal(err)
	}

	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)

	go func() { done <- d.Serve(ctx, ln) }()

	t.Cleanup(func() {
		stop()

		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Serve: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("daemon did not stop")
		}
	})

	return socket
}

func withStdin(t *testing.T, content string) {
	t.Helper()

	old := stdin
	stdin = strings.NewReader(content)

	t.Cleanup(func() { stdin = old })
}

const oneLens = `{"task":"find a","lenses":[{"id":"l1","kind":"text","query":"a"}]}`

func TestCLIHealth(t *testing.T) {
	t.Setenv("AIDEVASSIST_SOCKET", startDaemon(t))

	var health api.Health
	if err := json.Unmarshal([]byte(mustRun(t, "cli", "health")), &health); err != nil || health.Protocol != api.Protocol {
		t.Errorf("health = %+v, %v", health, err)
	}
}

func TestCLIExploreUsesTheProjectOfTheSession(t *testing.T) {
	socket := startDaemon(t)
	repo := gitRepo(t, "")

	resolved, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("CLAUDE_PROJECT_DIR", repo)
	withStdin(t, oneLens)

	var out api.ExploreOutput
	if err := json.Unmarshal([]byte(mustRun(t, "cli", "explore", "--socket", socket)), &out); err != nil {
		t.Fatal(err)
	}

	if out.Root != resolved || len(out.Lenses) != 1 || out.Lenses[0].ID != "l1" {
		t.Errorf("output = %+v, want root %s and the result of l1", out, resolved)
	}

	// --project wins over the session's directory, and --input replaces stdin.
	other := gitRepo(t, "")
	input := filepath.Join(t.TempDir(), "in.json")

	if err := os.WriteFile(input, []byte(oneLens), 0o600); err != nil {
		t.Fatal(err)
	}

	withStdin(t, "not read")

	if err := json.Unmarshal([]byte(mustRun(t, "cli", "explore", "--socket", socket, "--project", other, "--input", input)), &out); err != nil {
		t.Fatal(err)
	}

	if want, _ := filepath.EvalSymlinks(other); out.Root != want {
		t.Errorf("root = %s, want %s", out.Root, want)
	}
}

func TestCLIReportsDaemonErrors(t *testing.T) {
	socket := startDaemon(t)
	repo := gitRepo(t, "")
	foreign := gitRepo(t, "")

	t.Setenv("CLAUDE_PROJECT_DIR", repo)
	withStdin(t, `{"root":"`+foreign+`","task":"t","lenses":[{"id":"a","kind":"text","query":"q"}]}`)

	code, stdout, stderr := exec1(t, "cli", "explore", "--socket", socket)
	if code != exitFailure || stdout != "" || !strings.Contains(stderr, "scope:") {
		t.Errorf("foreign root: exit %d, stdout %q, stderr %q; want exit 1 with the scope error", code, stdout, stderr)
	}

	withStdin(t, `{"task":`)

	if code, _, stderr := exec1(t, "cli", "explore", "--socket", socket); code != exitFailure || !strings.Contains(stderr, "not valid JSON") {
		t.Errorf("broken input: exit %d, stderr %q", code, stderr)
	}
}

func TestCLIWithoutDaemon(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "none.sock")

	code, _, stderr := exec1(t, "cli", "health", "--socket", socket)
	if code != exitFailure || !strings.Contains(stderr, "systemctl --user status aidevassist.socket") {
		t.Errorf("exit %d, stderr %q; want exit 1 with the systemd hint", code, stderr)
	}
}

func TestCLIUsage(t *testing.T) {
	for _, args := range [][]string{{"cli"}, {"cli", "nonsense"}, {"cli", "health", "extra"}, {"cli", "explore", "--nope"}, {"cli", "gate", "extra"}, {"cli", "size", "extra"}, {"cli", "triage", "extra"}, {"cli", "decide", "--nope"}, {"cli", "summarize", "extra"}, {"cli", "draft", "--nope"}, {"cli", "run_task", "extra"}} {
		if code, _, _ := exec1(t, args...); code != exitUsage {
			t.Errorf("aidevassist %s: exit %d, want %d", strings.Join(args, " "), code, exitUsage)
		}
	}

	if _, _, stderr := exec1(t, "cli", "nonsense"); !strings.Contains(stderr, "aidevassist cli gate|rank|judge|size|triage|decide|summarize|draft|run_task|advise [--project <dir>] [--input <file>] [--socket <path>]") {
		t.Errorf("usage = %q, want the delegate line", stderr)
	}

	if _, stdout, _ := exec1(t, "help"); !strings.Contains(stdout, "cli gate|rank|judge|size|triage|decide|summarize|draft|run_task") || !strings.Contains(stdout, "serve explore, gate, rank, judge, size, triage, summarize, draft and run_task") {
		t.Errorf("help = %q, want the delegate subcommands and the nine MCP tools", stdout)
	}
}

func TestCLIGatesListsTheCatalogWithoutADaemon(t *testing.T) {
	t.Setenv("AIDEVASSIST_SOCKET", filepath.Join(t.TempDir(), "none.sock"))

	var got []gates.Entry
	if err := json.Unmarshal([]byte(mustRun(t, "cli", "gates")), &got); err != nil {
		t.Fatal(err)
	}

	if len(got) != 5 {
		t.Fatalf("%d entries, want 5", len(got))
	}

	for i, want := range gates.All() {
		if e := got[i]; e.Name != want.Name || e.Description == "" || e.Tool != want.Tool || len(e.Hash) != 12 || e.Hash != want.Hash {
			t.Errorf("entry %d = %+v, want %+v", i, e, want)
		}
	}
}

func TestCLIGatesUsage(t *testing.T) {
	code, _, stderr := exec1(t, "cli", "gates", "extra")
	if code != exitUsage || !strings.Contains(stderr, "aidevassist cli gates") {
		t.Errorf("exit %d, stderr %q; want %d with the usage", code, stderr, exitUsage)
	}

	if _, stdout, _ := exec1(t, "help"); !strings.Contains(stdout, "cli gates ") {
		t.Errorf("help = %q, want the command cli gates", stdout)
	}
}

func TestCLIMeasureReadsTheJournal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "explore.jsonl")
	if err := os.WriteFile(path, []byte(`{"ms":100,"warm":true}`+"\n"+`{"ms":300,"warm":false}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errOut strings.Builder
	if code := runCLI([]string{"measure", "--journal", path, "--subagent-ms", "1000", "--cold-start-ms", "500"}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}

	var got struct {
		Calls     int
		WarmShare float64
		Savings   struct{ VsSubagentMs, VsColdStartMs int64 }
	}
	if err := json.Unmarshal([]byte(out.String()), &got); err != nil {
		t.Fatal(err)
	}

	if got.Calls != 2 || got.WarmShare != 0.5 || got.Savings.VsSubagentMs != 1600 || got.Savings.VsColdStartMs != 500 {
		t.Errorf("%+v", got)
	}
}

// Without --journal, measure reads the journal the daemon writes.
func TestCLIMeasureReadsTheJournalOfTheDaemonByDefault(t *testing.T) {
	home(t)

	opts, err := daemonOptions()
	if err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Dir(opts.LogPath), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(opts.LogPath, []byte(`{"ms":100,"warm":true}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var got struct{ Calls int }
	if err := json.Unmarshal([]byte(mustRun(t, "cli", "measure")), &got); err != nil || got.Calls != 1 {
		t.Errorf("calls = %d, %v; want the one call of the daemon's journal", got.Calls, err)
	}
}

func TestSocketPath(t *testing.T) {
	t.Setenv("AIDEVASSIST_SOCKET", "/run/default.sock")

	if got, err := socketPath("/run/named.sock"); err != nil || got != "/run/named.sock" {
		t.Errorf("a named socket: %q, %v", got, err)
	}

	if got, err := socketPath(""); err != nil || got != "/run/default.sock" {
		t.Errorf("no socket: %q, %v; want the default", got, err)
	}

	t.Setenv("AIDEVASSIST_SOCKET", "")
	t.Setenv("XDG_RUNTIME_DIR", "")

	if _, err := socketPath(""); err == nil {
		t.Error("no socket and no default: no error")
	}
}

func TestCLIMeasureMissingJournal(t *testing.T) {
	for _, format := range []string{"json", "table"} {
		code, stdout, stderr := exec1(t, "cli", "measure", "--format", format, "--journal", filepath.Join(t.TempDir(), "none"))
		if code != exitFailure || stdout != "" || !strings.Contains(stderr, "open the journal") {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want exit %d and nothing on stdout", format, code, stdout, stderr, exitFailure)
		}
	}
}

func TestCLIMeasurePrintsTheCacheHitRates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "explore.jsonl")
	if err := os.WriteFile(path, []byte(`{"ms":100,"graphMisses":1,"verdictMisses":2}`+"\n"+`{"ms":10,"graphHits":1,"verdictHits":6}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	type use struct {
		Hits, Misses int64
		HitRate      float64
	}

	// JSON is the default.
	for _, args := range [][]string{{"cli", "measure", "--journal", path}, {"cli", "measure", "--journal", path, "--format", "json"}} {
		var got struct{ GraphCache, VerdictCache use }
		if err := json.Unmarshal([]byte(mustRun(t, args...)), &got); err != nil {
			t.Fatal(err)
		}

		if got.GraphCache != (use{1, 1, 0.5}) || got.VerdictCache != (use{6, 2, 0.75}) {
			t.Errorf("%v: %+v", args, got)
		}
	}

	rows := map[string]string{}

	for line := range strings.Lines(mustRun(t, "cli", "measure", "--journal", path, "--format", "table")) {
		if f := strings.Fields(line); len(f) == 2 {
			rows[f[0]] = f[1]
		}
	}

	for name, want := range map[string]string{
		"calls": "2", "graphCache.hits": "1", "graphCache.misses": "1", "graphCache.hitRate": "50.0%",
		"verdictCache.hits": "6", "verdictCache.misses": "2", "verdictCache.hitRate": "75.0%",
	} {
		if rows[name] != want {
			t.Errorf("row %s = %q, want %q", name, rows[name], want)
		}
	}
}

func TestCLIMeasureUnknownFormatIsAUsageError(t *testing.T) {
	code, stdout, stderr := exec1(t, "cli", "measure", "--format", "xml")
	if code != exitUsage || stdout != "" || !strings.Contains(stderr, "[--format json|table]") {
		t.Errorf("exit %d, stdout %q, stderr %q; want exit %d with the usage", code, stdout, stderr, exitUsage)
	}

	if _, stdout, _ := exec1(t, "help"); !strings.Contains(stdout, "cli measure [--journal <file>] [--format json|table]") || !strings.Contains(stdout, "cache hit rates") {
		t.Errorf("help = %q, want the format and the cache hit rates", stdout)
	}
}

func TestDoctorReportsAndExitsNonzeroOnFailure(t *testing.T) {
	home(t)

	var out, errOut strings.Builder

	code := runDoctor([]string{"--socket", filepath.Join(t.TempDir(), "none.sock"), "--json"}, &out, &errOut)
	if code != exitFailure {
		t.Fatalf("exit %d, want %d; %s", code, exitFailure, errOut.String())
	}

	var rep struct {
		Checks []struct{ Name, Status string }
	}
	if err := json.Unmarshal([]byte(out.String()), &rep); err != nil {
		t.Fatal(err)
	}

	if len(rep.Checks) == 0 || rep.Checks[0].Name != "socket" || rep.Checks[0].Status != "fail" {
		t.Errorf("%+v", rep)
	}
}

func TestDoctorTextOutput(t *testing.T) {
	home(t)

	var out, errOut strings.Builder

	runDoctor([]string{"--socket", filepath.Join(t.TempDir(), "none.sock")}, &out, &errOut)

	if !strings.Contains(out.String(), "fail  socket") {
		t.Errorf("%q", out.String())
	}
}

func TestReadLimited(t *testing.T) {
	whole := strings.Repeat("x", maxCLIInput)

	if data, err := readLimited(strings.NewReader(whole)); err != nil || string(data) != whole {
		t.Errorf("at the limit: %d bytes, err = %v", len(data), err)
	}

	if _, err := readLimited(strings.NewReader(whole + "x")); err == nil || err.Error() != "the input is larger than 1 MiB" {
		t.Errorf("above the limit: err = %v", err)
	}

	if _, err := readLimited(iotest.ErrReader(errors.New("broken"))); err == nil || err.Error() != "read the input: broken" {
		t.Errorf("unreadable: err = %v", err)
	}
}

// A field the tool does not know would be dropped without a word: a misspelt "lenses" lets the daemon
// plan lenses of its own. No daemon runs here: the input is refused before the call.
func TestCLIRefusesUnknownFieldsAndDataAfterTheInput(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "none.sock")

	t.Setenv("CLAUDE_PROJECT_DIR", gitRepo(t, ""))

	cases := map[string]struct{ tool, in, want string }{
		"unknown field":            {"explore", `{"task":"t","lense":[{"id":"l1","kind":"text","query":"a"}]}`, `unknown field "lense"`},
		"unknown field of a lens":  {"explore", `{"task":"t","lenses":[{"id":"l1","kind":"text","query":"a","quary":"b"}]}`, `unknown field "quary"`},
		"unknown field of a gate":  {"gate", `{"question":"q","text":"t","catalogue":"c"}`, `unknown field "catalogue"`},
		"a second object":          {"explore", oneLens + oneLens, "data after the JSON object"},
		"text after the object":    {"gate", `{"question":"q","text":"t"} x`, "data after the JSON object"},
		"an object that is closed": {"gate", `{"question":"q","text":"t"}}`, "data after the JSON object"},
	}

	for name, c := range cases {
		withStdin(t, c.in)

		code, stdout, stderr := exec1(t, "cli", c.tool, "--socket", socket)
		if code != exitFailure || stdout != "" || !strings.Contains(stderr, c.want) || strings.Contains(stderr, "daemon not reachable") {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want exit %d and %q", name, code, stdout, stderr, exitFailure, c.want)
		}
	}

	// White space after the object is no data: the input passes and the call reaches for the daemon.
	withStdin(t, oneLens+"\n \n")

	if code, _, stderr := exec1(t, "cli", "explore", "--socket", socket); code != exitFailure || !strings.Contains(stderr, "daemon not reachable") {
		t.Errorf("white space after the object: exit %d, stderr %q", code, stderr)
	}
}

// Typed without a pipe, the command waits for its input on the terminal. Ctrl-C must end it there:
// a handler that is installed before the read would swallow the signal while the read goes on.
func TestCLIWaitingForItsInputEndsWithASignal(t *testing.T) {
	const child = "AIDEVASSIST_TEST_CLI_WAITS_FOR_INPUT"

	if os.Getenv(child) != "" {
		fmt.Fprintln(os.Stderr, "started")
		os.Exit(run([]string{"cli", "explore", "--socket", "/nonexistent/daemon.sock"}, os.Stdout, os.Stderr))
	}

	if signal.Ignored(syscall.SIGINT) {
		t.Skip("SIGINT is ignored in this process, and a child inherits that")
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestCLIWaitingForItsInputEndsWithASignal$")
	cmd.Env = append(os.Environ(), child+"=1")

	// The write end stays open and unused, like a terminal nobody types on.
	if _, err := cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}

	// An os.Pipe and not StderrPipe: Wait may then run while the test still reads.
	stderr, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}

	cmd.Stderr = w

	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	_ = w.Close()

	var (
		waitErr error
		exited  = make(chan struct{})
	)

	go func() { waitErr = cmd.Wait(); close(exited) }()

	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-exited
		_ = stderr.Close()
	})

	if line, err := bufio.NewReader(stderr).ReadString('\n'); err != nil || line != "started\n" {
		t.Fatalf("the child did not start: %q, %v", line, err)
	}

	// Time for the command to parse its flags and to block in the read.
	time.Sleep(300 * time.Millisecond)

	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}

	select {
	case <-exited:
		if exit, ok := errors.AsType[*exec.ExitError](waitErr); !ok || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGINT {
			t.Errorf("the command ended with %v, want the end by SIGINT", waitErr)
		}
	case <-time.After(5 * time.Second):
		t.Error("the command still waits for its input 5 s after SIGINT")
	}
}
