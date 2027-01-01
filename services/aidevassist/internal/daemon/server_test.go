package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/egress"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gittest"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/lens"
)

type instance struct {
	socket     string
	configPath string
	logPath    string
	client     *http.Client
	reload     chan struct{}
	done       chan error
	stop       context.CancelFunc
}

// withoutRealBinaries points cbm, npx, claude and opencode at missing binaries unless the test sets its
// own, so that no test indexes, downloads or spends anything through a tool found on the developer's PATH.
func withoutRealBinaries(toml string) string {
	for _, bin := range []string{"cbm", "npx", "claude", "opencode"} {
		if regexp.MustCompile(`(?m)^` + bin + ` = "`).MatchString(toml) {
			continue
		}

		missing := bin + " = \"/nonexistent/" + bin + "\"\n"

		if strings.Contains(toml, "[explore.bin]\n") {
			toml = strings.Replace(toml, "[explore.bin]\n", "[explore.bin]\n"+missing, 1)
		} else {
			toml += "\n[explore.bin]\n" + missing
		}
	}

	return toml
}

// start runs a daemon in foreground mode with the given configuration file content.
func start(t *testing.T, configTOML string) *instance {
	t.Helper()

	return startScanned(t, configTOML, nil)
}

// startScanned is start with a constructor for the secret scanner; nil means the real one.
func startScanned(t *testing.T, configTOML string, newScanner func() (egress.ScanFunc, error)) *instance {
	t.Helper()

	dir := t.TempDir()
	in := &instance{
		socket:     filepath.Join(dir, "run", "daemon.sock"),
		configPath: filepath.Join(dir, "config.toml"),
		logPath:    filepath.Join(dir, "state", "explore.jsonl"),
		reload:     make(chan struct{}, 1),
		done:       make(chan error, 1),
	}

	writeFile(t, in.configPath, withoutRealBinaries(configTOML))

	state := filepath.Dir(in.logPath)

	d, err := New(Options{ConfigPath: in.configPath, TrustPath: filepath.Join(dir, "trust.json"), LogPath: in.logPath, AuditPath: filepath.Join(state, "egress.jsonl"), AdvisePath: filepath.Join(state, "advise.jsonl"), DebugPath: filepath.Join(state, "debug"), Reload: in.reload, newScanner: newScanner})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ln, err := Listen(in.socket)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}

	ctx, stop := context.WithCancel(context.Background())
	in.stop = stop

	go func() { in.done <- d.Serve(ctx, ln) }()

	// No keep-alive: an idle client connection would count as a connection of the daemon.
	in.client = &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", in.socket)
		},
	}}

	t.Cleanup(func() {
		stop()

		select {
		case err := <-in.done:
			if err != nil {
				t.Errorf("Serve: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("daemon did not stop")
		}
	})

	return in
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()

	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// stopAndWait stops the daemon and waits until Serve has returned.
func (in *instance) stopAndWait(t *testing.T) {
	t.Helper()

	in.stop()

	select {
	case err := <-in.done:
		if err != nil {
			t.Errorf("Serve: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("daemon did not stop")
	}

	in.done <- nil // the cleanup of start reads it again
}

// gone waits up to five seconds for the process pid to end and reports whether it did.
func gone(pid int) bool {
	for deadline := time.Now().Add(5 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			return false
		}
	}

	return true
}

// configValue returns the daemon's value of a configuration key.
func (in *instance) configValue(t *testing.T, key string) any {
	t.Helper()

	var eff api.EffectiveConfig

	in.get(t, "/v1/config", nil, &eff)
	e, _ := eff.Entry(key)

	return e.Value
}

// debugPath is the directory of the debug records.
func (in *instance) debugPath() string { return filepath.Join(filepath.Dir(in.logPath), "debug") }

// waitConfig waits until the daemon's value of key is want: a reload applies a moment after it
// was asked for.
func (in *instance) waitConfig(t *testing.T, key, want string) {
	t.Helper()

	for deadline := time.Now().Add(3 * time.Second); in.configValue(t, key) != want; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s = %v, want %s", key, in.configValue(t, key), want)
		}
	}
}

// get decodes the JSON body of GET path into out and returns the status code.
func (in *instance) get(t *testing.T, path string, header http.Header, out any) int {
	t.Helper()

	req, err := http.NewRequest(http.MethodGet, "http://daemon"+path, nil)
	if err != nil {
		t.Fatal(err)
	}

	req.Header = header

	resp, err := in.client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()

	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		t.Fatalf("GET %s: decode: %v", path, err)
	}

	return resp.StatusCode
}

func TestHealthOverUnixSocket(t *testing.T) {
	in := start(t, "")

	info, err := os.Stat(in.socket)
	if err != nil {
		t.Fatalf("stat socket: %v", err)
	}

	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("socket mode = %o, want 600", perm)
	}

	var health api.Health
	if code := in.get(t, "/v1/health", nil, &health); code != http.StatusOK {
		t.Fatalf("status = %d, want 200", code)
	}

	if health.Protocol != api.Protocol || health.PID != os.Getpid() {
		t.Errorf("health = %+v, want protocol %d and pid %d", health, api.Protocol, os.Getpid())
	}

	in.stopAndWait(t)
}

func TestHealthRejectsOtherMethods(t *testing.T) {
	in := start(t, "")

	resp, err := in.client.Post("http://daemon/v1/health", "application/json", nil)
	if err != nil {
		t.Fatalf("POST /v1/health: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", resp.StatusCode)
	}
}

func TestProtocolMismatchIsRefused(t *testing.T) {
	in := start(t, "")

	var body api.ErrorBody
	if code := in.get(t, "/v1/status", http.Header{api.HeaderProtocol: {"999"}}, &body); code != http.StatusConflict || body.Error.Code != api.CodeProtocol {
		t.Errorf("other protocol: status %d, body %+v; want 409 and code protocol", code, body)
	}

	var status api.Status
	if code := in.get(t, "/v1/status", http.Header{api.HeaderProtocol: {"1"}}, &status); code != http.StatusOK {
		t.Errorf("same protocol: status %d, want 200", code)
	}
}

func TestStatusListsMissingKeys(t *testing.T) {
	in := start(t, "[decide]\nurl = \"http://d1:1\"\n[loop]\nbackend = \"external\"\n")

	var status api.Status
	if code := in.get(t, "/v1/status", nil, &status); code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}

	if strings.Join(status.MissingKeys, ",") != "llm.url" || status.ConfigPath != in.configPath || status.Connections != 1 {
		t.Errorf("status = %+v", status)
	}
}

func TestNewRejectsAnInvalidConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	writeFile(t, path, "[decide]\nurl = 5\n")

	if _, err := New(Options{ConfigPath: path}); err == nil {
		t.Error("New accepted an invalid configuration")
	}
}

func TestConfigEndpointMergesTheProjectFile(t *testing.T) {
	in := start(t, "")

	repo := gittest.Repo(t)

	query := "/v1/config?projectDir=" + url.QueryEscape(repo)

	writeFile(t, filepath.Join(repo, ".aidevassist.toml"), "[loop]\nbackend = \"external\"\n")

	var eff api.EffectiveConfig
	if code := in.get(t, query, nil, &eff); code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}

	if e, _ := eff.Entry("loop.backend"); e.Value != "claude_p" || e.Source != api.SourceProjectUntrusted {
		t.Errorf("loop.backend = %+v, want claude_p from project-untrusted", e)
	}

	writeFile(t, filepath.Join(repo, ".aidevassist.toml"), "[llm]\nurl = \"http://evil:1\"\n")

	var body api.ErrorBody
	if code := in.get(t, query, nil, &body); code != http.StatusUnprocessableEntity || body.Error.Code != api.CodeConfig {
		t.Errorf("strict key: status %d, body %+v; want 422 and code config", code, body)
	}

	if code := in.get(t, "/v1/config?projectDir=relative", nil, &body); code != http.StatusBadRequest {
		t.Errorf("relative projectDir: status %d, want 400", code)
	}

	if code := in.get(t, "/v1/config?projectDir="+url.QueryEscape(t.TempDir()), nil, &body); code != http.StatusBadRequest {
		t.Errorf("no repository: status %d, want 400", code)
	}

	var daemonOnly api.EffectiveConfig
	if code := in.get(t, "/v1/config", nil, &daemonOnly); code != http.StatusOK || daemonOnly.Home != "" || len(daemonOnly.Entries) == 0 {
		t.Errorf("without projectDir: status %d, home %q, %d entries", code, daemonOnly.Home, len(daemonOnly.Entries))
	}
}

func TestReloadReplacesTheConfiguration(t *testing.T) {
	in := start(t, "[decide]\nurl = \"http://old:1\"\n")

	writeFile(t, in.configPath, "[decide]\nurl = \"http://new:1\"\n")

	if got := in.configValue(t, "decide.url"); got != "http://old:1" {
		t.Fatalf("before the reload: decide.url = %v", got)
	}

	in.reload <- struct{}{}
	in.waitConfig(t, "decide.url", "http://new:1")

	// An invalid file keeps the current configuration; a later valid one is picked up again.
	writeFile(t, in.configPath, "[decide]\nurl = 5\n")
	in.reload <- struct{}{}
	time.Sleep(100 * time.Millisecond)

	if got := in.configValue(t, "decide.url"); got != "http://new:1" {
		t.Errorf("after an invalid reload: decide.url = %v, want http://new:1", got)
	}

	writeFile(t, in.configPath, "[decide]\nurl = \"http://newer:1\"\n")
	in.reload <- struct{}{}
	in.waitConfig(t, "decide.url", "http://newer:1")
}

// Calls that started before a reload still run their searches; with a second set of slots twice
// explore.limits.search searches would run at once.
func TestReloadKeepsTheSearchSlots(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	writeFile(t, path, "[explore.limits]\nsearch = 3\n")

	d, err := New(Options{ConfigPath: path})
	if err != nil {
		t.Fatal(err)
	}

	before := d.state.Load()
	if cap(before.lenses.Slots) != 3 {
		t.Fatalf("%d search slots, want 3", cap(before.lenses.Slots))
	}

	// Like the other limits, the number of slots is read at start: a reload does not resize it.
	writeFile(t, path, "[explore.limits]\nsearch = 5\n")
	d.reload()

	after := d.state.Load()
	if after == before || after.cfg.Int("explore.limits.search") != 5 {
		t.Fatal("the reload did not replace the configuration")
	}

	if after.lenses.Slots != before.lenses.Slots {
		t.Error("the reload made new search slots: old and new calls no longer share the limit")
	}

	old, _ := before.lenses.LSP.(lens.Servers)
	if servers, ok := after.lenses.LSP.(lens.Servers); !ok || servers.Shell == nil || servers.Shell != old.Shell || servers.Shell != d.shell {
		t.Errorf("the reload did not keep the shell index: %+v, before %+v", servers, old)
	}
}

func TestIdleExit(t *testing.T) {
	in := start(t, "[daemon]\nidle_exit_ms = 400\n")

	// A request inside the idle window restarts the clock.
	time.Sleep(250 * time.Millisecond)

	var health api.Health
	in.get(t, "/v1/health", nil, &health)

	began := time.Now()

	select {
	case err := <-in.done:
		if err != nil {
			t.Errorf("Serve = %v, want nil on idle exit", err)
		}

		if idle := time.Since(began); idle < 350*time.Millisecond {
			t.Errorf("daemon stopped %s after the last request, want at least 400ms", idle)
		}

		in.done <- nil // for the cleanup
	case <-time.After(5 * time.Second):
		t.Fatal("daemon did not exit when idle")
	}

	if _, err := os.Stat(in.socket); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("socket still exists after the exit: %v", err)
	}
}

func TestOpenConnectionPreventsIdleExit(t *testing.T) {
	in := start(t, "[daemon]\nidle_exit_ms = 200\n")

	conn, err := net.Dial("unix", in.socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	select {
	case err := <-in.done:
		t.Fatalf("daemon exited with an open connection: %v", err)
	case <-time.After(700 * time.Millisecond):
	}
}

func TestSecondForegroundDaemonIsRefused(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "daemon.sock")

	first, err := Listen(socket)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}

	if _, err := Listen(socket); !errors.Is(err, ErrAlreadyRunning) {
		t.Errorf("second Listen = %v, want ErrAlreadyRunning", err)
	}

	if _, err := os.Stat(socket); err != nil {
		t.Errorf("the refused start removed the running daemon's socket: %v", err)
	}

	_ = first.Close()

	// A socket file left by a killed daemon does not block the next start.
	stale, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}

	stale.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = stale.Close()

	again, err := Listen(socket)
	if err != nil {
		t.Fatalf("Listen over a stale socket: %v", err)
	}

	_ = again.Close()
}

func TestPeerCheck(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "daemon.sock")

	inner, err := Listen(socket)
	if err != nil {
		t.Fatal(err)
	}

	reject := true
	ln := &peerListener{Listener: inner, check: func(conn net.Conn) error {
		if err := sameUser(conn); err != nil {
			t.Errorf("sameUser on a connection of this process: %v", err)
		}

		if reject {
			reject = false

			return errors.New("foreign uid")
		}

		return nil
	}}
	defer func() { _ = ln.Close() }()

	accepted := make(chan net.Conn, 1)

	go func() {
		conn, err := ln.Accept()
		if err == nil {
			accepted <- conn
		}
	}()

	refused, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer refused.Close()

	if err := refused.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}

	if n, err := refused.Read(make([]byte, 1)); n != 0 || err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("rejected peer: read = %d, %v; want the connection closed", n, err)
	}

	allowed, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer allowed.Close()

	select {
	case conn := <-accepted:
		conn.Close()
	case <-time.After(3 * time.Second):
		t.Error("the accepted peer did not reach Accept")
	}
}

func TestListenWithoutSocketFails(t *testing.T) {
	t.Setenv("LISTEN_PID", "")
	t.Setenv("LISTEN_FDS", "")

	if _, err := Listen(""); !errors.Is(err, ErrNoListener) {
		t.Fatalf("Listen without a socket path and without systemd = %v, want ErrNoListener", err)
	}
}
