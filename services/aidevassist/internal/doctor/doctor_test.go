package doctor

import (
	"archive/zip"
	"context"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/cbm/cbmtest"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/daemon"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/egress"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gittest"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/rpc"
)

func find(t *testing.T, r Report, name string) Check {
	t.Helper()

	for _, c := range r.Checks {
		if c.Name == name {
			return c
		}
	}

	t.Fatalf("no check %q in %+v", name, r.Checks)

	return Check{}
}

func TestSocketPermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "run")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	sock := filepath.Join(dir, "d.sock")

	if c := checkSocket(sock); c.Status != Fail || !strings.Contains(c.Detail, "does not exist") {
		t.Errorf("missing: %+v", c)
	}

	if err := os.WriteFile(sock, nil, 0o666); err != nil { // a plain file is enough for the mode check
		t.Fatal(err)
	}

	_ = os.Chmod(sock, 0o666)

	if c := checkSocket(sock); c.Status != Fail || !strings.Contains(c.Detail, "0666") {
		t.Errorf("open mode: %+v", c)
	}

	_ = os.Chmod(sock, 0o600)

	if c := checkSocket(sock); c.Status != OK {
		t.Errorf("private: %+v", c)
	}

	_ = os.Chmod(dir, 0o777)

	if c := checkSocket(sock); c.Status != Fail {
		t.Errorf("open directory: %+v", c)
	}
}

func TestBinaryChecks(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "tool")

	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 'tool 1.2.3'\necho second\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	if c := checkBinary(context.Background(), "x", bin); c.Status != OK || !strings.Contains(c.Detail, "tool 1.2.3") || strings.Contains(c.Detail, "second") {
		t.Errorf("present: %+v", c)
	}

	if c := checkBinary(context.Background(), "x", "definitely-not-installed-bin"); c.Status != Fail {
		t.Errorf("missing: %+v", c)
	}

	// Only the first line counts, without the carriage return of a CRLF line end.
	crlf := filepath.Join(dir, "crlf")
	_ = os.WriteFile(crlf, []byte("#!/bin/sh\nprintf 'tool 9\\r\\nsecond\\r\\n'\n"), 0o700)

	if c := checkBinary(context.Background(), "x", crlf); c != (Check{"x", OK, crlf + ": tool 9"}) {
		t.Errorf("CRLF: %+v", c)
	}

	// A binary that does not know --version is present, not failing.
	noVer := filepath.Join(dir, "nover")
	_ = os.WriteFile(noVer, []byte("#!/bin/sh\nexit 2\n"), 0o700)

	if c := checkBinary(context.Background(), "x", noVer); c.Status != Warn {
		t.Errorf("no version: %+v", c)
	}
}

func TestCBMContract(t *testing.T) {
	bin, _ := cbmtest.Binary(t, map[string]any{})

	if c := checkCBM(context.Background(), bin, t.TempDir()); c.Status != OK {
		t.Errorf("fake has every tool: %+v", c)
	}

	stub := filepath.Join(t.TempDir(), "cbm")
	_ = os.WriteFile(stub, []byte("#!/bin/sh\nexit 1\n"), 0o700)

	if c := checkCBM(context.Background(), stub, t.TempDir()); c.Status != Fail {
		t.Errorf("broken binary: %+v", c)
	}
}

// startDaemon serves a daemon with the given config.toml and returns its socket and the paths of
// its configuration file and its trust store.
func startDaemon(t *testing.T, text string) (sock, configPath, trustStore string) {
	t.Helper()

	dir := t.TempDir()
	sock = filepath.Join(dir, "r", "daemon.sock")

	if err := os.Mkdir(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}

	configPath, trustStore = filepath.Join(dir, "config.toml"), filepath.Join(dir, "trust.json")
	if err := os.WriteFile(configPath, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}

	d, err := daemon.New(daemon.Options{ConfigPath: configPath, TrustPath: trustStore})
	if err != nil {
		t.Fatal(err)
	}

	ln, err := daemon.Listen(sock)
	if err != nil {
		t.Fatal(err)
	}

	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() { _ = d.Serve(ctx, ln); close(done) }()

	t.Cleanup(func() { stop(); <-done })

	return sock, configPath, trustStore
}

// runAgainstDaemon runs all checks against a daemon with the given config.toml, which is also the
// file of the CLI, as on an installed machine.
func runAgainstDaemon(t *testing.T, text string) Report {
	t.Helper()

	cbmBin, _ := cbmtest.Binary(t, map[string]any{})
	sock, configPath, trustStore := startDaemon(t, text+"[explore.bin]\ncbm = \""+cbmBin+"\"\n")

	cfg, err := config.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}

	cctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	return Run(cctx, Options{Socket: sock, Config: cfg, TrustStore: trustStore})
}

func TestRunAgainstDaemon(t *testing.T) {
	r := runAgainstDaemon(t, "")

	// The test configuration lacks decide.url (typesafe backend): status warns about it.
	if c := find(t, r, "status"); c.Status != Warn || !strings.Contains(c.Detail, "decide.url") {
		t.Errorf("status: %+v", c)
	}

	for _, name := range []string{"socket", "health", "explore", "bin.cbm", "cbm contract"} {
		if c := find(t, r, name); c.Status != OK {
			t.Errorf("%s: %+v", name, c)
		}
	}

	if r.Failed() {
		// Missing optional tools on the test machine (node, claude, …) fail their own checks only.
		t.Logf("report: %+v", r.Checks)
	}
}

// The decision model could judge the fixture irrelevant, and a decision costs time or quota.
func TestRunAsksNoDecisionModel(t *testing.T) {
	var decisions atomic.Int32

	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		decisions.Add(1)
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(model.Close)

	if c := find(t, runAgainstDaemon(t, "[decide]\nurl = \""+model.URL+"\"\n"), "explore"); c.Status != OK {
		t.Errorf("explore: %+v", c)
	}

	if n := decisions.Load(); n != 0 {
		t.Errorf("doctor sent %d requests to the decision model, want none", n)
	}
}

func TestRunWithoutDaemon(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "none.sock")
	r := Run(context.Background(), Options{Socket: sock, Config: config.Defaults()})

	if find(t, r, "socket").Status != Fail || find(t, r, "health").Status != Fail || !r.Failed() {
		t.Errorf("%+v", r.Checks)
	}

	// Checks that need the daemon are skipped, not repeated as failures.
	for _, c := range r.Checks {
		if c.Name == "explore" && c.Status != Skip {
			t.Errorf("explore: %+v", c)
		}
	}

	// One cache check per language server; the removed tsls key has no check.
	find(t, r, "bin.npx")
	find(t, r, "lsp.typescript")
	find(t, r, "lsp.go")
	find(t, r, "decide.egress")
	find(t, r, "bin.claude")

	if c := find(t, r, "bin.opencode"); c.Status != Skip {
		t.Errorf("bin.opencode: %+v", c)
	}

	if c := find(t, r, "secret scan"); c.Status != OK {
		t.Errorf("secret scan: %+v", c)
	}

	for _, c := range r.Checks {
		if c.Name == "bin.tsls" || c.Name == "bin.gitleaks" || c.Name == "bin.rg" || c.Name == "lsp.shell" {
			t.Errorf("unexpected check: %+v", c)
		}
	}
}

// fakeNPX returns a configuration with an npx stand-in that records its arguments and
// npm_config_offline in log, then runs body.
func fakeNPX(t *testing.T, body string) (cfg *config.Config, log string) {
	t.Helper()

	log = filepath.Join(t.TempDir(), "log")

	return stubBinaries(t, map[string]string{"npx": "echo \"offline=$npm_config_offline $*\" >>'" + log + "'\n" + body}), log
}

func TestLanguageServerCache(t *testing.T) {
	warm, log := fakeNPX(t, "echo /cache/bin/server")

	if c := checkServerCache(context.Background(), warm, lsp.TypeScript); c.Name != "lsp.typescript" || c.Status != OK || !strings.Contains(c.Detail, "/cache/bin/server") {
		t.Errorf("warm: %+v", c)
	}

	// The check asks what the daemon asks, but must never download.
	data, _ := os.ReadFile(log)
	if !strings.HasPrefix(string(data), "offline=true --yes ") || !strings.Contains(string(data), "--package=typescript@7 ") {
		t.Errorf("npx call = %q", data)
	}

	cold, _ := fakeNPX(t, "echo ENOTCACHED >&2; exit 1")
	if c := checkServerCache(context.Background(), cold, lsp.TypeScript); c.Name != "lsp.typescript" || c.Status != Warn || !strings.Contains(c.Detail, "aidevassist lsp warm") {
		t.Errorf("cold: %+v", c)
	}
}

func TestLanguageServerCacheWithoutNPX(t *testing.T) {
	cfg := loadTestConfig(t, "[explore.bin]\nnpx = \"/nonexistent/npx\"\n")

	if c := checkServerCache(context.Background(), cfg, lsp.TypeScript); c.Status != Skip {
		t.Errorf("without npx: %+v", c)
	}
}

func writeTestFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func loadTestConfig(t *testing.T, toml string) *config.Config {
	t.Helper()

	path := filepath.Join(t.TempDir(), "config.toml")
	writeTestFile(t, path, toml, 0o600)

	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}

	return cfg
}

// stubBinaries writes a shell script for each key of explore.bin and returns a configuration with them.
func stubBinaries(t *testing.T, scripts map[string]string) *config.Config {
	t.Helper()

	dir := t.TempDir()

	var toml strings.Builder

	toml.WriteString("[explore.bin]\n")

	for key, script := range scripts {
		bin := filepath.Join(dir, key)
		writeTestFile(t, bin, "#!/bin/sh\n"+script+"\n", 0o700)

		toml.WriteString(key + " = \"" + bin + "\"\n")
	}

	return loadTestConfig(t, toml.String())
}

// goStub is a go that appends its arguments and environment to log, answers `go env GOMODCACHE` with
// modcache and runs body for every other command.
func goStub(log, modcache, body string) string {
	return "{ echo \"args=$*\"; env; } >>'" + log + "'\n" +
		"if [ \"$1\" = env ]; then echo '" + modcache + "'; exit 0; fi\n" + body
}

func readLines(t *testing.T, path string) []string {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// lineValue returns what follows prefix in the only line that starts with it.
func lineValue(t *testing.T, lines []string, prefix string) string {
	t.Helper()

	var found []string

	for _, l := range lines {
		if v, ok := strings.CutPrefix(l, prefix); ok {
			found = append(found, v)
		}
	}

	if len(found) != 1 {
		t.Fatalf("%d lines start with %q, want 1", len(found), prefix)
	}

	return found[0]
}

func wantEmptyDir(t *testing.T, dir string) {
	t.Helper()

	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Errorf("left behind in the temporary directory: %v (%v)", entries, err)
	}
}

const (
	coldNPX = "not completely in the npx cache, so the first explore call downloads it; run `aidevassist lsp warm`"
	coldGo  = "not completely in the Go cache, so the first explore call downloads it; run `aidevassist lsp warm`"
)

func TestLanguageServerCacheDetails(t *testing.T) {
	warm := stubBinaries(t, map[string]string{"npx": "echo /cache/bin/server"})
	if c := checkServerCache(context.Background(), warm, lsp.TypeScript); c != (Check{"lsp.typescript", OK, "starts without the network: /cache/bin/server"}) {
		t.Errorf("warm: %+v", c)
	}

	cold := stubBinaries(t, map[string]string{"npx": "echo secret-error-output >&2; exit 1"})
	if c := checkServerCache(context.Background(), cold, lsp.TypeScript); c != (Check{"lsp.typescript", Warn, coldNPX}) {
		t.Errorf("cold: %+v", c)
	}
}

func TestGoServerCache(t *testing.T) {
	work, tmp := t.TempDir(), t.TempDir()
	log, modcache := filepath.Join(work, "log"), filepath.Join(work, "mod")
	writeTestFile(t, filepath.Join(modcache, "cache", "download", "example.com", "f"), "x", 0o600)

	cfg := stubBinaries(t, map[string]string{"go": goStub(log, modcache, "test -d \"$GOTMPDIR\" && echo gotmpdir-exists >>'"+log+"'\necho a notice\necho gopls v0.25.0")})

	t.Setenv("TMPDIR", tmp)

	want := Check{"lsp.go", OK, "in the Go cache: gopls v0.25.0; go run still asks the module proxy at every start, so gopls does not start without the network"}
	if c := checkServerCache(context.Background(), cfg, lsp.Go); c != want {
		t.Errorf("warm: %+v, want %+v", c, want)
	}

	lines := readLines(t, log)
	for _, l := range []string{"args=env GOMODCACHE", "args=run golang.org/x/tools/gopls@v0.25.0 version", "GONOPROXY=none", "GOSUMDB=off", "gotmpdir-exists"} {
		if !slices.Contains(lines, l) {
			t.Errorf("the log of go lacks %q: %q", l, lines)
		}
	}

	// go skips the checksum database for a toolchain only with one single file:// entry.
	if proxy := lineValue(t, lines, "GOPROXY="); !strings.HasPrefix(proxy, "file://"+tmp+"/") || strings.ContainsAny(proxy, ",|") {
		t.Errorf("GOPROXY = %q", proxy)
	}

	if _, err := os.Stat(lineValue(t, lines, "GOTMPDIR=")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("GOTMPDIR after the check: %v", err)
	}

	wantEmptyDir(t, tmp)
}

func TestGoServerCacheCold(t *testing.T) {
	work, tmp := t.TempDir(), t.TempDir()
	log, modcache := filepath.Join(work, "log"), filepath.Join(work, "mod")
	writeTestFile(t, filepath.Join(modcache, "cache", "download", "example.com", "f"), "x", 0o600)

	empty := filepath.Join(work, "empty")
	if err := os.Mkdir(empty, 0o700); err != nil {
		t.Fatal(err)
	}

	fails := stubBinaries(t, map[string]string{"go": goStub(log, modcache, "echo secret-error-output >&2; exit 1")})
	emptyLog := filepath.Join(work, "empty.log")
	noModules := stubBinaries(t, map[string]string{"go": goStub(emptyLog, empty, "echo gopls v0.25.0")})
	hangs := stubBinaries(t, map[string]string{"go": goStub(log, modcache, "sleep 60 & wait")})

	t.Setenv("TMPDIR", tmp)

	if c := checkServerCache(context.Background(), fails, lsp.Go); c != (Check{"lsp.go", Warn, coldGo}) {
		t.Errorf("go run fails: %+v", c)
	}

	if c := checkServerCache(context.Background(), noModules, lsp.Go); c != (Check{"lsp.go", Warn, coldGo}) {
		t.Errorf("empty module cache: %+v", c)
	}

	if lines := readLines(t, emptyLog); slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, "args=run") }) {
		t.Errorf("go run was called without a module cache: %q", lines)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	want := Check{"lsp.go", Warn, "no answer in time, so it may not be in the Go cache; run `aidevassist lsp warm`"}
	if c := checkServerCache(ctx, hangs, lsp.Go); c != want {
		t.Errorf("go run hangs: %+v, want %+v", c, want)
	}

	wantEmptyDir(t, tmp)
}

func TestGoServerCacheWithoutGo(t *testing.T) {
	cfg := loadTestConfig(t, "[explore.bin]\ngo = \"/nonexistent/go\"\n")

	if c := checkServerCache(context.Background(), cfg, lsp.Go); c != (Check{"lsp.go", Skip, "needs /nonexistent/go"}) {
		t.Errorf("without go: %+v", c)
	}
}

// The daemon does not see the cache settings of the shell, so an answer that used them would be wrong.
func TestServerCacheChecksUseTheEnvironmentOfTheDaemon(t *testing.T) {
	work := t.TempDir()
	log, modcache := filepath.Join(work, "log"), filepath.Join(work, "mod")
	writeTestFile(t, filepath.Join(modcache, "cache", "download", "example.com", "f"), "x", 0o600)

	cfg := stubBinaries(t, map[string]string{
		"npx": "env >>'" + log + "'\necho /cache/bin/server",
		"go":  goStub(log, modcache, "echo gopls v0.25.0"),
	})

	t.Setenv("npm_config_cache", "/hidden-setting/npm")
	t.Setenv("GOCACHE", "/hidden-setting/go")
	t.Setenv("GOPROXY", "https://hidden-setting.example")

	for _, lang := range lsp.Languages() {
		if c := checkServerCache(context.Background(), cfg, lang); c.Status != OK {
			t.Errorf("%s: %+v", lang, c)
		}
	}

	lines := readLines(t, log)
	if !slices.Contains(lines, "HOME="+os.Getenv("HOME")) {
		t.Error("the children do not see HOME")
	}

	if i := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, "hidden-setting") }); i >= 0 {
		t.Errorf("a child sees %q", lines[i])
	}
}

func TestOfflineProxyServesTheModuleCache(t *testing.T) {
	modcache := filepath.Join(t.TempDir(), "mod")
	download := filepath.Join(modcache, "cache", "download")
	platform := runtime.GOOS + "-" + runtime.GOARCH
	files := []string{filepath.Join("example.com", "a", "@v", "list"), filepath.Join("golang.org", "x", "tools", "@v", "list")}

	for _, f := range files {
		writeTestFile(t, filepath.Join(download, f), "content of "+f, 0o600)
	}

	toolchainFile := filepath.Join(download, "golang.org", "toolchain", "@v", "v0.0.1-go1.99.0."+platform+".ziphash")
	writeTestFile(t, toolchainFile, "h1:x", 0o600)

	for _, name := range []string{"toolchain@v0.0.1-go1.99.0." + platform, "toolchain@v0.0.1-go1.98.0.plan9-386"} {
		if err := os.MkdirAll(filepath.Join(modcache, "golang.org", name), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	dir := filepath.Join(t.TempDir(), "proxy")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := offlineProxy(dir, modcache); err != nil {
		t.Fatal(err)
	}

	for _, f := range files {
		if data, err := os.ReadFile(filepath.Join(dir, f)); err != nil || string(data) != "content of "+f {
			t.Errorf("%s through the proxy: %q, %v", f, data, err)
		}
	}

	list, err := os.ReadFile(filepath.Join(dir, "golang.org", "toolchain", "@v", "list"))
	if err != nil || string(list) != "v0.0.1-go1.99.0."+platform+"\n" {
		t.Errorf("toolchain list = %q, %v", list, err)
	}

	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}

	for _, f := range append(files, filepath.Join("golang.org", "toolchain", "@v", filepath.Base(toolchainFile))) {
		if _, err := os.Stat(filepath.Join(download, f)); err != nil {
			t.Errorf("the module cache lost a file: %v", err)
		}
	}

	if _, err := os.Stat(filepath.Join(download, "golang.org", "toolchain", "@v", "list")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the toolchain list was written into the module cache: %v", err)
	}
}

func TestOfflineProxyWithoutGolangOrgModules(t *testing.T) {
	modcache, dir := t.TempDir(), t.TempDir()
	writeTestFile(t, filepath.Join(modcache, "cache", "download", "example.com", "f"), "x", 0o600)

	if err := offlineProxy(dir, modcache); err != nil {
		t.Fatal(err)
	}

	if list, err := os.ReadFile(filepath.Join(dir, "golang.org", "toolchain", "@v", "list")); err != nil || len(list) != 0 {
		t.Errorf("toolchain list = %q, %v; want an empty file", list, err)
	}
}

// The background sleep holds the output pipe: killing only the direct child would not end the check.
func TestServerCacheChecksShareOneLimit(t *testing.T) {
	cfg := stubBinaries(t, map[string]string{"npx": "sleep 60 & wait", "go": "sleep 60 & wait"})

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	begin := time.Now()
	checks := checkServerCaches(ctx, cfg)

	if took := time.Since(begin); took > 3*time.Second {
		t.Errorf("the checks took %s", took)
	}

	var names []string

	for _, c := range checks {
		names = append(names, c.Name)

		if c.Status != Warn || !strings.HasPrefix(c.Detail, "no answer in time") || !strings.HasSuffix(c.Detail, "run `aidevassist lsp warm`") {
			t.Errorf("%+v", c)
		}
	}

	if want := []string{"lsp.typescript", "lsp.go"}; !slices.Equal(names, want) {
		t.Errorf("checks = %q, want %q", names, want)
	}
}

// helloModule prepares a HOME whose module cache holds only the program example.com/hello, which needs
// goVersion, and returns a configuration with it as the Go server, and the module cache. The tests
// that use it run the real go: a stub would hide a wrong idea of what go does offline.
func helloModule(t *testing.T, goVersion string) (cfg *config.Config, modcache string) {
	t.Helper()

	// The real build cache, so that the standard library is not compiled for every test.
	out, err := exec.Command("go", "env", "GOCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}

	home := t.TempDir()
	t.Setenv("HOME", home)
	// -modcacherw: the test must be able to remove the module cache.
	writeTestFile(t, filepath.Join(home, ".config", "go", "env"), "GOCACHE="+strings.TrimSpace(string(out))+"\nGOFLAGS=-modcacherw\n", 0o600)
	// No telemetry process may still write below HOME while the test removes it.
	writeTestFile(t, filepath.Join(home, ".config", "go", "telemetry", "mode"), "off", 0o600)

	modcache = filepath.Join(home, "go", "pkg", "mod")
	versions := filepath.Join(modcache, "cache", "download", "example.com", "hello", "@v")
	gomod := "module example.com/hello\n\ngo " + goVersion + "\n"

	writeTestFile(t, filepath.Join(versions, "list"), "v1.0.0\n", 0o600)
	writeTestFile(t, filepath.Join(versions, "v1.0.0.info"), `{"Version":"v1.0.0","Time":"2026-01-01T00:00:00Z"}`, 0o600)
	writeTestFile(t, filepath.Join(versions, "v1.0.0.mod"), gomod, 0o600)

	archive, err := os.Create(filepath.Join(versions, "v1.0.0.zip"))
	if err != nil {
		t.Fatal(err)
	}

	w := zip.NewWriter(archive)

	for _, f := range [][2]string{
		{"go.mod", gomod},
		{"main.go", "package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Println(\"hello from the module cache\") }\n"},
	} {
		entry, err := w.Create("example.com/hello@v1.0.0/" + f[0])
		if err != nil {
			t.Fatal(err)
		}

		if _, err := entry.Write([]byte(f[1])); err != nil {
			t.Fatal(err)
		}
	}

	if err := errors.Join(w.Close(), archive.Close()); err != nil {
		t.Fatal(err)
	}

	// An absolute path, as the installer writes it: a bare name is a warning.
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}

	return loadTestConfig(t, "[explore.lsp.go]\npackage = \"example.com/hello@v1.0.0\"\n[explore.bin]\ngo = \""+goBin+"\"\n"), modcache
}

// checkWithRealGo has its own limit: CI runs with the race detector and a cold build cache.
func checkWithRealGo(t *testing.T, cfg *config.Config) Check {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	return checkServerCache(ctx, cfg, lsp.Go)
}

func TestRealGoRunsACachedProgramOffline(t *testing.T) {
	cfg, _ := helloModule(t, "1.21")

	if c := checkWithRealGo(t, cfg); c.Status != OK || !strings.HasPrefix(c.Detail, "in the Go cache: hello from the module cache; ") {
		t.Errorf("%+v", c)
	}
}

func TestRealGoSwitchesToACachedToolchainOffline(t *testing.T) {
	cfg, modcache := helloModule(t, "1.99.0")
	version := "v0.0.1-go1.99.0." + runtime.GOOS + "-" + runtime.GOARCH

	writeTestFile(t, filepath.Join(modcache, "golang.org", "toolchain@"+version, "bin", "go"), "#!/bin/sh\necho \"cached toolchain: $*\"\n", 0o700)
	// go accepts only a sum of exactly this length, without a newline.
	writeTestFile(t, filepath.Join(modcache, "cache", "download", "golang.org", "toolchain", "@v", version+".ziphash"), "h1:"+base64.StdEncoding.EncodeToString(make([]byte, 32)), 0o600)

	if c := checkWithRealGo(t, cfg); c.Status != OK || !strings.HasPrefix(c.Detail, "in the Go cache: cached toolchain: run example.com/hello@v1.0.0 version; ") {
		t.Errorf("%+v", c)
	}
}

func TestRealGoWithoutTheNeededToolchain(t *testing.T) {
	cfg, _ := helloModule(t, "1.99.0")

	if c := checkWithRealGo(t, cfg); c != (Check{"lsp.go", Warn, coldGo}) {
		t.Errorf("%+v", c)
	}
}

func TestAdviseCheck(t *testing.T) {
	dir := t.TempDir()

	if c := checkAdvise(config.Defaults()); c.Status != Skip || !strings.Contains(c.Detail, "config set advise.mode") {
		t.Errorf("off: %+v", c)
	}

	if c := checkAdvise(loadTestConfig(t, "[advise]\nmode = \"brief\"\n")); c.Status != OK || !strings.Contains(c.Detail, "auto") {
		t.Errorf("brief: %+v", c)
	}

	full := "[advise]\nmode = \"full\"\n[advise.full]\nconfig_dir = \"" + dir + "\"\n"
	if c := checkAdvise(loadTestConfig(t, full)); c.Status != Warn {
		t.Errorf("full without transcripts: %+v", c)
	}

	_ = os.Mkdir(filepath.Join(dir, "projects"), 0o700)

	if c := checkAdvise(loadTestConfig(t, full)); c.Status != OK {
		t.Errorf("full: %+v", c)
	}
}

func TestDecideEgressCheck(t *testing.T) {
	cases := []struct {
		name, toml string
		status     Status
		detail     string
	}{
		{"remote", "url = \"http://decide.example:8080\"\n", OK, "active (decide.egress = auto): requests to decide.url are scanned for secrets and audited"},
		{"on", "url = \"http://127.0.0.1:8080\"\negress = \"on\"\n", OK, "active (decide.egress = on): requests to decide.url are scanned for secrets and audited"},
		{"claude_p", "url = \"http://decide.example:8080\"\nbackend = \"claude_p\"\negress = \"on\"\n", Skip, "not active: decide.backend is claude_p, so nothing goes to decide.url"},
		{"opencode_run", "url = \"http://decide.example:8080\"\nbackend = \"opencode_run\"\n", Skip, "not active: decide.backend is opencode_run, so nothing goes to decide.url"},
		{"off", "url = \"http://decide.example:8080\"\negress = \"off\"\n", Skip, "not active: decide.egress is off, so requests go to decide.url unchecked"},
		{"loopback", "url = \"http://127.0.0.1:8080\"\n", Skip, "not active: decide.egress is auto and decide.url is a loopback address"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := loadTestConfig(t, "[decide]\n"+c.toml)

			// The exact detail also shows that the endpoint host is not printed.
			if got, want := checkDecideEgress(cfg), (Check{"decide.egress", c.status, c.detail}); got != want {
				t.Errorf("check = %+v, want %+v", got, want)
			}
		})
	}
}

func TestSecretScanCheck(t *testing.T) {
	if got, want := checkSecretScan(egress.SecretScanner), (Check{"secret scan", OK, "built in, the rules load"}); got != want {
		t.Errorf("check = %+v, want %+v", got, want)
	}

	broken := func() (egress.ScanFunc, error) { return nil, errors.New("rule 7 is broken") }
	if got, want := checkSecretScan(broken), (Check{"secret scan", Fail, "rule 7 is broken"}); got != want {
		t.Errorf("check = %+v, want %+v", got, want)
	}
}

func TestLoopCheck(t *testing.T) {
	if got, want := checkLoop(config.Defaults()), (Check{"loop", OK, "backend claude_p"}); got != want {
		t.Errorf("default: %+v, want %+v", got, want)
	}

	cfg := loadTestConfig(t, "[loop]\nbackend = \"route\"\n")

	want := Check{"loop", OK, "backend route: summarize, draft and run_task hand the work back to the session"}
	if got := checkLoop(cfg); got != want {
		t.Errorf("route: %+v, want %+v", got, want)
	}
}

func TestChildBinariesAreCheckedWhenTheyAreUsed(t *testing.T) {
	for name, c := range map[string]struct {
		toml             string
		claude, opencode Status
	}{
		"claude only":   {"", Fail, Skip},
		"opencode only": {"[loop]\nbackend = \"opencode_run\"\n[explore.plan]\nmode = \"opencode_run\"\n[loop.opencode_run]\nmodel = \"a/b\"\n", Skip, Fail},
		"both":          {"[loop]\nbackend = \"opencode_run\"\n[loop.opencode_run]\nmodel = \"a/b\"\n", Fail, Fail},
		"none":          {"[loop]\nbackend = \"route\"\n[explore.plan]\nmode = \"off\"\n", Skip, Skip},
	} {
		cfg := loadTestConfig(t, c.toml+"[explore.bin]\nclaude = \"/nonexistent/claude\"\nopencode = \"/nonexistent/opencode\"\n")
		claude, opencode := checkClaude(context.Background(), cfg), checkOpencode(context.Background(), cfg)

		if claude.Name != "bin.claude" || claude.Status != c.claude || (c.claude == Skip && claude.Detail != "no setting selects claude_p") {
			t.Errorf("%s: %+v", name, claude)
		}

		if opencode.Name != "bin.opencode" || opencode.Status != c.opencode || (c.opencode == Skip && opencode.Detail != "no setting selects opencode_run") {
			t.Errorf("%s: %+v", name, opencode)
		}
	}
}

func TestOpencodeVersion(t *testing.T) {
	for body, want := range map[string]Status{
		"echo 2.7.0":                          OK,
		"echo 'opencode v3.0.1 (linux)'":      OK,
		"echo 1.14.2":                         Fail,
		"echo 'build 10.2.0 of 1.0.0'":        OK,
		"echo dev":                            Warn,
		"exit 1":                              Warn,
		"printf 'notice\\nopencode 2.0.0\\n'": OK,
	} {
		bin := filepath.Join(t.TempDir(), "1.2.3", "opencode")
		writeTestFile(t, bin, "#!/bin/sh\n"+body+"\n", 0o700)

		cfg := loadTestConfig(t, "[loop]\nbackend = \"opencode_run\"\n[explore.bin]\nopencode = \""+bin+"\"\n")
		if c := checkOpencode(context.Background(), cfg); c.Status != want {
			t.Errorf("%s: %+v, want %s", body, c, want)
		}
	}

	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "opencode"), "#!/bin/sh\necho 2.7.0\n", 0o700)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	if c := checkOpencode(context.Background(), loadTestConfig(t, "[loop]\nbackend = \"opencode_run\"\n")); c.Status != Warn || !strings.Contains(c.Detail, "explore.bin.opencode") {
		t.Errorf("bare name: %+v", c)
	}
}

func TestOpencodeModelsCheck(t *testing.T) {
	const selected = "[decide]\nbackend = \"opencode_run\"\n[loop]\nbackend = \"opencode_run\"\n"

	if got := checkOpencodeModels(config.Defaults()); len(got) != 0 {
		t.Errorf("nothing selected: %+v", got)
	}

	if got := checkOpencodeModels(loadTestConfig(t, selected)); len(got) != 1 || got[0] != (Check{"opencode models", Fail, "not set: decide.opencode_run.model, loop.opencode_run.model"}) {
		t.Errorf("missing: %+v", got)
	}

	set := selected + "[decide.opencode_run]\nmodel = \"a/b\"\n[loop.opencode_run]\nmodel = \"a/b\"\n"
	if got := checkOpencodeModels(loadTestConfig(t, set)); len(got) != 1 || got[0].Status != OK {
		t.Errorf("set: %+v", got)
	}
}

func TestAdviseCheckWithOpencode(t *testing.T) {
	const model = "[advise.opencode_run]\nmodel = \"acme/big\"\n[advise.full]\nconfig_dir = \"/nonexistent\"\n"

	for head, want := range map[string]Status{
		"[advise]\nmode = \"full\"\nbackend = \"opencode_run\"\n":                           OK,
		"[advise]\nmode = \"brief\"\nbackend = \"external\"\nfallback = \"opencode_run\"\n": OK,
		"[advise]\nmode = \"full\"\nbackend = \"external\"\nfallback = \"opencode_run\"\n":  Warn,
	} {
		if c := checkAdvise(loadTestConfig(t, head+model)); c.Status != want || (want == OK && !strings.Contains(c.Detail, "reviewer acme/big")) {
			t.Errorf("%q: %+v", head, c)
		}
	}
}

// wantFixtureCommit fails unless dir is a repository of its own whose only commit is the fixture.
func wantFixtureCommit(t *testing.T, dir string) {
	t.Helper()

	if out := gittest.Run(t, dir, "--git-dir", ".git", "log", "--format=%s"); out != "fixture" {
		t.Errorf("commits of the fixture = %q, want the one named fixture", out)
	}
}

func fixtureDir(t *testing.T) string {
	t.Helper()

	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}

	return t.TempDir()
}

// With GIT_DIR exported, a git that inherits the environment would commit the fixture into the
// repository of the caller.
func TestFixtureDoesNotFollowGitDirOfTheCaller(t *testing.T) {
	dir, own := fixtureDir(t), gittest.Repo(t)

	t.Setenv("GIT_DIR", filepath.Join(own, ".git"))

	if err := prepareFixture(context.Background(), "git", dir); err != nil {
		t.Errorf("prepareFixture: %v", err)
	}

	if out := gittest.Run(t, own, "log", "--format=%s", "--all"); out != "" {
		t.Errorf("the repository of the caller got commits: %q", out)
	}

	if out := gittest.Run(t, own, "ls-files", "--cached"); out != "" {
		t.Errorf("the index of the caller holds %q", out)
	}

	wantFixtureCommit(t, dir)
}

// Signed commits, a hooks directory or a template with hooks are settings of the user: they must not
// turn a healthy installation into a failed check.
func TestFixtureIgnoresTheGitConfigurationOfTheUser(t *testing.T) {
	dir, home := fixtureDir(t), t.TempDir()

	failing := "#!/bin/sh\necho hook-ran >&2\nexit 1\n"
	writeTestFile(t, filepath.Join(home, "hooks", "pre-commit"), failing, 0o700)
	writeTestFile(t, filepath.Join(home, "template", "hooks", "pre-commit"), failing, 0o700)
	writeTestFile(t, filepath.Join(home, ".gitconfig"), "[commit]\n\tgpgsign = true\n[gpg]\n\tprogram = /nonexistent/gpg\n"+
		"[core]\n\thooksPath = "+filepath.Join(home, "hooks")+"\n[init]\n\ttemplateDir = "+filepath.Join(home, "template")+"\n", 0o600)

	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	t.Setenv("GIT_TEMPLATE_DIR", filepath.Join(home, "template"))

	if err := prepareFixture(context.Background(), "git", dir); err != nil {
		t.Fatalf("prepareFixture: %v", err)
	}

	wantFixtureCommit(t, dir)

	if entries, err := os.ReadDir(filepath.Join(dir, ".git", "hooks")); err == nil && len(entries) > 0 {
		t.Errorf("the fixture got hooks from a template: %v", entries)
	}
}

// The fixture is made with the git of explore.bin.git, the one the daemon runs.
func TestFixtureUsesTheConfiguredGit(t *testing.T) {
	dir, log := fixtureDir(t), filepath.Join(t.TempDir(), "log")

	installed, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}

	wrapper := filepath.Join(t.TempDir(), "configured-git")
	writeTestFile(t, wrapper, "#!/bin/sh\n{ echo \"args=$*\"; env; } >>'"+log+"'\nexec '"+installed+"' \"$@\"\n", 0o700)

	t.Setenv("GIT_AUTHOR_NAME", "hidden-setting")
	t.Setenv("GIT_DIR", filepath.Join(t.TempDir(), "hidden-setting"))

	if err := prepareFixture(context.Background(), wrapper, dir); err != nil {
		t.Fatalf("prepareFixture: %v", err)
	}

	lines := readLines(t, log)
	if n := len(slices.DeleteFunc(slices.Clone(lines), func(l string) bool { return !strings.HasPrefix(l, "args=") })); n != 3 {
		t.Errorf("the configured git ran %d times, want 3: %q", n, lines)
	}

	if i := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, "hidden-setting") }); i >= 0 {
		t.Errorf("git sees %q", lines[i])
	}

	if err := prepareFixture(context.Background(), "/nonexistent/git", t.TempDir()); err == nil || !strings.Contains(err.Error(), "prepare the fixture") {
		t.Errorf("a missing git: %v", err)
	}
}

// The unit runs the daemon with its own PATH: what this shell finds for a bare name says nothing
// about what the daemon starts.
func TestBareBinaryNameIsAWarning(t *testing.T) {
	cbmBin, _ := cbmtest.Binary(t, map[string]any{})
	dir := filepath.Dir(cbmBin)

	writeTestFile(t, filepath.Join(dir, "tool"), "#!/bin/sh\necho 'tool 1.2.3'\n", 0o700)
	writeTestFile(t, filepath.Join(dir, "go"), "#!/bin/sh\necho 'go version go9.9'\n", 0o700)
	writeTestFile(t, filepath.Join(dir, "npx"), "#!/bin/sh\necho /cache/bin/server\n", 0o700)

	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	ctx := context.Background()
	npx := loadTestConfig(t, "[explore.bin]\nnpx = \"npx\"\n")

	cases := map[string]struct {
		got           Check
		key, okDetail string
	}{
		"binary":          {checkBinary(ctx, "bin.tool", "tool"), "explore.bin.tool", filepath.Join(dir, "tool") + ": tool 1.2.3"},
		"go":              {checkGo(ctx, "go"), "explore.bin.go", filepath.Join(dir, "go") + ": go version go9.9"},
		"cbm":             {checkCBM(ctx, "cbm", t.TempDir()), "explore.bin.cbm", "all required ones present"},
		"language server": {checkServerCache(ctx, npx, lsp.TypeScript), "explore.bin.npx", "starts without the network: /cache/bin/server"},
	}

	for name, c := range cases {
		if c.got.Status != Warn || !strings.Contains(c.got.Detail, c.okDetail) || !strings.Contains(c.got.Detail, c.key+" ") || !strings.Contains(c.got.Detail, "the daemon resolves it with its own PATH") {
			t.Errorf("%s: %+v, want a warning with %q that names %s and the PATH of the daemon", name, c.got, c.okDetail, c.key)
		}
	}

	// A bare name that this shell does not find either stays what it was.
	if c := checkBinary(ctx, "bin.tool", "definitely-not-installed-bin"); c.Status != Fail {
		t.Errorf("missing binary: %+v", c)
	}

	if c := checkGo(ctx, "definitely-not-installed-bin"); c.Status != Skip {
		t.Errorf("missing go: %+v", c)
	}

	// An absolute path, as the installer writes it, is ok.
	if c := checkBinary(ctx, "bin.tool", filepath.Join(dir, "tool")); c != (Check{"bin.tool", OK, filepath.Join(dir, "tool") + ": tool 1.2.3"}) {
		t.Errorf("absolute path: %+v", c)
	}
}

// The unit does not see XDG_CONFIG_HOME and XDG_STATE_HOME of a shell: `config set` and `trust` then
// write files the daemon never reads.
func TestStatusComparesThePathsWithTheDaemon(t *testing.T) {
	sock, configPath, trustStore := startDaemon(t, "[decide]\nurl = \"http://127.0.0.1:1\"\n")
	ctx := context.Background()

	client := rpc.New(sock)
	defer client.Close()

	if c := checkStatus(ctx, client, configPath, trustStore); c.Status != OK || !strings.Contains(c.Detail, configPath) {
		t.Errorf("the same paths: %+v", c)
	}

	// A caller that does not know its trust store compares the configuration alone.
	if c := checkStatus(ctx, client, configPath, ""); c.Status != OK {
		t.Errorf("without a trust store: %+v", c)
	}

	other := filepath.Join(t.TempDir(), "elsewhere")

	for name, paths := range map[string][2]string{
		"configuration": {filepath.Join(other, "config.toml"), trustStore},
		"trust store":   {configPath, filepath.Join(other, "trust.json")},
	} {
		c := checkStatus(ctx, client, paths[0], paths[1])
		if c.Status != Fail || !strings.Contains(c.Detail, other) || !strings.Contains(c.Detail, filepath.Dir(configPath)) || !strings.Contains(c.Detail, "XDG_") {
			t.Errorf("another %s: %+v, want a failure that names both paths", name, c)
		}
	}
}

// hangingDaemon is a socket that accepts connections and never answers.
func hangingDaemon(t *testing.T) string {
	t.Helper()

	dir := filepath.Join(t.TempDir(), "r")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	sock := filepath.Join(dir, "daemon.sock")

	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(sock, 0o600); err != nil {
		t.Fatal(err)
	}

	var conns []net.Conn

	done := make(chan struct{})

	go func() {
		defer close(done)

		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}

			conns = append(conns, conn)
		}
	}()

	t.Cleanup(func() {
		_ = ln.Close()
		<-done

		for _, conn := range conns {
			conn.Close()
		}
	})

	return sock
}

// A daemon that does not answer costs its own checks their time, not the checks after them.
func TestSlowDaemonDoesNotFailTheLaterChecks(t *testing.T) {
	cbmBin, _ := cbmtest.Binary(t, map[string]any{})
	cfg := loadTestConfig(t, "[explore.bin]\ncbm = \""+cbmBin+"\"\n")

	r := run(context.Background(), Options{Socket: hangingDaemon(t), Config: cfg}, 500*time.Millisecond)

	for _, name := range []string{"health", "status", "explore"} {
		if c := find(t, r, name); c.Status != Fail {
			t.Errorf("%s: %+v, want a failure", name, c)
		}
	}

	for _, name := range []string{"bin.cbm", "cbm contract"} {
		if c := find(t, r, name); c.Status != OK {
			t.Errorf("%s after a daemon that did not answer: %+v", name, c)
		}
	}
}
