package doctor

import (
	"archive/zip"
	"context"
	"encoding/base64"
	"errors"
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

// runAgainstDaemon runs all checks against a daemon with the given config.toml.
func runAgainstDaemon(t *testing.T, text string) Report {
	t.Helper()

	dir := t.TempDir()
	sock := filepath.Join(dir, "r", "daemon.sock")

	if err := os.Mkdir(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}

	daemonConfig := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(daemonConfig, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}

	d, err := daemon.New(daemon.Options{ConfigPath: daemonConfig, TrustPath: filepath.Join(dir, "trust.json")})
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

	cbmBin, _ := cbmtest.Binary(t, map[string]any{})
	cfgPath := filepath.Join(dir, "c.toml")
	_ = os.WriteFile(cfgPath, []byte("[explore.bin]\ncbm = \""+cbmBin+"\"\n"), 0o600)

	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}

	rg, _ := exec.LookPath("rg")
	if rg == "" {
		t.Skip("rg is not installed")
	}

	cctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	return Run(cctx, Options{Socket: sock, Config: cfg})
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
	find(t, r, "lsp.shell")
	find(t, r, "decide.egress")

	for _, c := range r.Checks {
		if c.Name == "bin.tsls" {
			t.Errorf("unexpected check: %+v", c)
		}
	}
}

// fakeNPX writes an npx stand-in that records its arguments and npm_config_offline, then runs body.
func fakeNPX(t *testing.T, body string) (cfg *config.Config, log string) {
	t.Helper()

	dir := t.TempDir()
	bin, log := filepath.Join(dir, "npx"), filepath.Join(dir, "log")

	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho \"offline=$npm_config_offline $*\" >>'"+log+"'\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte("[explore.bin]\nnpx = \""+bin+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}

	return cfg, log
}

func TestLanguageServerCache(t *testing.T) {
	warm, log := fakeNPX(t, "echo /cache/bin/server")

	if c := checkServerCache(context.Background(), warm, lsp.Shell); c.Name != "lsp.shell" || c.Status != OK || !strings.Contains(c.Detail, "/cache/bin/server") {
		t.Errorf("warm: %+v", c)
	}

	// The check asks what the daemon asks, but must never download.
	data, _ := os.ReadFile(log)
	if !strings.HasPrefix(string(data), "offline=true --yes ") || !strings.Contains(string(data), "--package=bash-language-server@5 ") {
		t.Errorf("npx call = %q", data)
	}

	cold, _ := fakeNPX(t, "echo ENOTCACHED >&2; exit 1")
	if c := checkServerCache(context.Background(), cold, lsp.TypeScript); c.Name != "lsp.typescript" || c.Status != Warn || !strings.Contains(c.Detail, "aidevassist lsp warm") {
		t.Errorf("cold: %+v", c)
	}
}

func TestLanguageServerCacheWithoutNPX(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	_ = os.WriteFile(path, []byte("[explore.bin]\nnpx = \"/nonexistent/npx\"\n"), 0o600)

	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}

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
	toml := "[explore.bin]\n"

	var tomlSb326 strings.Builder
	for key, script := range scripts {
		bin := filepath.Join(dir, key)
		writeTestFile(t, bin, "#!/bin/sh\n"+script+"\n", 0o700)

		tomlSb326.WriteString(key + " = \"" + bin + "\"\n")
	}
	toml += tomlSb326.String()

	return loadTestConfig(t, toml)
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
	if c := checkServerCache(context.Background(), cold, lsp.Shell); c != (Check{"lsp.shell", Warn, coldNPX}) {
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

	if want := []string{"lsp.typescript", "lsp.go", "lsp.shell"}; !slices.Equal(names, want) {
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

	return loadTestConfig(t, "[explore.lsp.go]\npackage = \"example.com/hello@v1.0.0\"\n"), modcache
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
	load := func(toml string) *config.Config {
		path := filepath.Join(dir, "c.toml")
		_ = os.WriteFile(path, []byte(toml), 0o600)

		cfg, err := config.Load(path)
		if err != nil {
			t.Fatal(err)
		}

		return cfg
	}

	if c := checkAdvise(config.Defaults()); c.Status != Skip || !strings.Contains(c.Detail, "config set advise.mode") {
		t.Errorf("off: %+v", c)
	}

	if c := checkAdvise(load("[advise]\nmode = \"brief\"\n")); c.Status != OK || !strings.Contains(c.Detail, "auto") {
		t.Errorf("brief: %+v", c)
	}

	full := "[advise]\nmode = \"full\"\n[advise.full]\nconfig_dir = \"" + dir + "\"\n"
	if c := checkAdvise(load(full)); c.Status != Warn {
		t.Errorf("full without transcripts: %+v", c)
	}

	_ = os.Mkdir(filepath.Join(dir, "projects"), 0o700)

	if c := checkAdvise(load(full)); c.Status != OK {
		t.Errorf("full: %+v", c)
	}
}

func TestDecideEgressCheck(t *testing.T) {
	cases := []struct {
		name, toml string
		status     Status
		detail     string
	}{
		{"remote", "url = \"http://decide.example:8080\"\n", OK, "active (decide.egress = auto): requests to decide.url are scanned with gitleaks and audited"},
		{"on", "url = \"http://127.0.0.1:8080\"\negress = \"on\"\n", OK, "active (decide.egress = on): requests to decide.url are scanned with gitleaks and audited"},
		{"claude_p", "url = \"http://decide.example:8080\"\nbackend = \"claude_p\"\negress = \"on\"\n", Skip, "not active: decide.backend is claude_p, so nothing goes to decide.url"},
		{"off", "url = \"http://decide.example:8080\"\negress = \"off\"\n", Skip, "not active: decide.egress is off, so requests go to decide.url unchecked"},
		{"loopback", "url = \"http://127.0.0.1:8080\"\n", Skip, "not active: decide.egress is auto and decide.url is a loopback address"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "c.toml")
			if err := os.WriteFile(path, []byte("[decide]\n"+c.toml), 0o600); err != nil {
				t.Fatal(err)
			}

			cfg, err := config.Load(path)
			if err != nil {
				t.Fatal(err)
			}

			// The exact detail also shows that the endpoint host is not printed.
			if got, want := checkDecideEgress(cfg), (Check{"decide.egress", c.status, c.detail}); got != want {
				t.Errorf("check = %+v, want %+v", got, want)
			}
		})
	}
}

func TestLoopCheck(t *testing.T) {
	if got, want := checkLoop(config.Defaults()), (Check{"loop", OK, "backend claude_p"}); got != want {
		t.Errorf("default: %+v, want %+v", got, want)
	}

	path := filepath.Join(t.TempDir(), "c.toml")
	if err := os.WriteFile(path, []byte("[loop]\nbackend = \"route\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}

	want := Check{"loop", OK, "backend route: summarize, draft and run_task hand the work back to the session"}
	if got := checkLoop(cfg); got != want {
		t.Errorf("route: %+v, want %+v", got, want)
	}
}
