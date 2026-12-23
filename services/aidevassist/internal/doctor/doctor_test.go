package doctor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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

func TestRunAgainstDaemon(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "r", "daemon.sock")

	if err := os.Mkdir(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}

	d, err := daemon.New(daemon.Options{ConfigPath: filepath.Join(dir, "config.toml"), TrustPath: filepath.Join(dir, "trust.json")})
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

	r := Run(cctx, Options{Socket: sock, Config: cfg})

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

	// The language servers run through npx; the removed tsls key has no check.
	find(t, r, "bin.npx")
	find(t, r, "lsp.typescript")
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
