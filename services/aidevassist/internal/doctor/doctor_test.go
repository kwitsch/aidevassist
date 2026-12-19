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

	// The test configuration lacks decide.url (typesafe backend) and embed.url: status warns about them.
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

	// The language server runs through npx; the removed tsls key has no check.
	find(t, r, "bin.npx")

	for _, c := range r.Checks {
		if c.Name == "bin.tsls" {
			t.Errorf("unexpected check: %+v", c)
		}
	}
}
