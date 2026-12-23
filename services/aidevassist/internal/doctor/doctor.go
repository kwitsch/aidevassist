// Package doctor checks an installation: binaries, the socket, the daemon and the CBM contract.
package doctor

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/cbm"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/daemon"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/rpc"
)

// Status of one check.
type Status string

// Check results. Warn means usable but unusual; Skip means a precondition failed earlier.
const (
	OK   Status = "ok"
	Warn Status = "warn"
	Fail Status = "fail"
	Skip Status = "skip"
)

// Check is one line of the report.
type Check struct {
	Name   string `json:"name"`
	Status Status `json:"status"`
	Detail string `json:"detail"`
}

// Report is the result of Run.
type Report struct {
	Checks []Check `json:"checks"`
}

// Failed reports whether any check failed.
func (r Report) Failed() bool {
	return slices.ContainsFunc(r.Checks, func(c Check) bool { return c.Status == Fail })
}

// Options select what Run checks.
type Options struct {
	Socket string
	Config *config.Config
}

// binaries are the configured child processes, in the order of the report.
var binaries = []string{"git", "rg", "cbm", "npx", "node", "claude", "gitleaks"}

const checkTimeout = 20 * time.Second

// Run executes all checks. It never starts a daemon.
func Run(ctx context.Context, o Options) Report {
	var r Report

	add := func(c Check) { r.Checks = append(r.Checks, c) }

	sock := checkSocket(o.Socket)
	add(sock)

	cctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()

	_, statErr := os.Stat(o.Socket)
	up := statErr == nil
	client := rpc.New(o.Socket)

	defer client.Close()

	if up {
		add(checkHealth(cctx, client))
		add(checkStatus(cctx, client))
		add(checkExplore(cctx, client))
	} else {
		add(Check{"health", Fail, "daemon not reachable: " + sock.Detail})
		add(Check{"status", Skip, "needs the daemon"})
		add(Check{"explore", Skip, "needs the daemon"})
	}

	for _, key := range binaries {
		add(checkBinary(cctx, "bin."+key, o.Config.String("explore.bin."+key)))
	}

	add(checkGo(cctx, o.Config.String("explore.bin.go")))
	add(checkServerCache(cctx, o.Config, lsp.TypeScript))
	add(checkServerCache(cctx, o.Config, lsp.Shell))
	add(checkLoop(o.Config))
	add(checkAdvise(o.Config))
	add(checkDecideEgress(o.Config))
	add(checkCBM(cctx, o.Config.String("explore.bin.cbm"), os.TempDir()))

	return r
}

// checkSocket verifies that the socket exists and that neither it nor its directory is open to others.
func checkSocket(path string) Check {
	fi, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return Check{"socket", Fail, path + " does not exist; check `systemctl --user status aidevassist.socket`"}
	}

	if err != nil {
		return Check{"socket", Fail, err.Error()}
	}

	if m := fi.Mode().Perm(); m&0o077 != 0 {
		return Check{"socket", Fail, fmt.Sprintf("%s has mode %04o; it must not be accessible to group or others", path, m)}
	}

	if di, err := os.Stat(filepath.Dir(path)); err == nil && di.Mode().Perm()&0o077 != 0 {
		return Check{"socket", Fail, fmt.Sprintf("%s has mode %04o; it must not be accessible to group or others", filepath.Dir(path), di.Mode().Perm())}
	}

	return Check{"socket", OK, path}
}

func checkHealth(ctx context.Context, c *rpc.Client) Check {
	h, err := c.Health(ctx)
	if err != nil {
		return Check{"health", Fail, err.Error()}
	}

	return Check{"health", OK, fmt.Sprintf("version %s, build %s, protocol %d, up %ds", h.Version, h.Build, h.Protocol, h.UptimeS)}
}

func checkStatus(ctx context.Context, c *rpc.Client) Check {
	s, err := c.Status(ctx)
	if err != nil {
		return Check{"status", Fail, err.Error()}
	}

	if len(s.MissingKeys) > 0 {
		return Check{"status", Warn, "required configuration keys are missing: " + strings.Join(s.MissingKeys, ", ")}
	}

	return Check{"status", OK, fmt.Sprintf("config %s, %d connections", s.ConfigPath, s.Connections)}
}

// checkExplore runs a text lens on a throwaway repository: the whole path from socket to rg.
func checkExplore(ctx context.Context, c *rpc.Client) Check {
	dir, err := os.MkdirTemp("", "aidevassist-doctor-")
	if err != nil {
		return Check{"explore", Fail, err.Error()}
	}
	defer func() { _ = os.RemoveAll(dir) }()

	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return Check{"explore", Fail, err.Error()}
	}

	if err := os.WriteFile(filepath.Join(dir, "fixture.txt"), []byte("doctor-fixture-needle\n"), 0o600); err != nil {
		return Check{"explore", Fail, err.Error()}
	}

	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=d", "-c", "user.email=d@d", "add", "."}, {"-c", "user.name=d", "-c", "user.email=d@d", "commit", "-qm", "fixture"}} {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = dir

		if out, err := cmd.CombinedOutput(); err != nil {
			return Check{"explore", Fail, fmt.Sprintf("prepare the fixture: git %s: %v: %s", args[len(args)-1], err, strings.TrimSpace(string(out)))}
		}
	}

	scope := api.Scope{ProjectDir: dir, Client: api.ClientCLI, PID: os.Getpid()}
	in := api.ExploreInput{Task: "doctor", Lenses: []api.Lens{{ID: "doctor", Kind: api.KindText, Query: "doctor-fixture-needle"}}}

	out, err := c.Explore(ctx, api.ExploreRequest{Scope: scope, Input: in})
	if err != nil {
		return Check{"explore", Fail, err.Error()}
	}

	if len(out.Lenses) != 1 || out.Lenses[0].Status != api.LensResolved || len(out.Lenses[0].Evidence) == 0 {
		return Check{"explore", Fail, fmt.Sprintf("the text lens did not find the fixture: %+v", out.Lenses)}
	}

	return Check{"explore", OK, "a text lens found the fixture"}
}

// checkBinary resolves bin and prints the first line of `bin --version`.
func checkBinary(ctx context.Context, name, bin string) Check {
	path, err := exec.LookPath(bin)
	if err != nil {
		return Check{name, Fail, fmt.Sprintf("%s not found: %v", bin, err)}
	}

	out, err := exec.CommandContext(ctx, path, "--version").Output()
	if err != nil {
		return Check{name, Warn, path + " is present but `--version` failed"}
	}

	line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	if sc := bufio.NewScanner(strings.NewReader(line)); sc.Scan() {
		line = sc.Text()
	}

	return Check{name, OK, path + ": " + line}
}

// checkGo reports the optional Go toolchain: gopls needs it, everything else works without.
func checkGo(ctx context.Context, bin string) Check {
	path, err := exec.LookPath(bin)
	if err != nil {
		return Check{"bin.go", Skip, bin + " not found: Go files are searched as text, without gopls"}
	}

	out, err := exec.CommandContext(ctx, path, "version").Output()
	if err != nil {
		return Check{"bin.go", Warn, path + " is present but `go version` failed"}
	}

	return Check{"bin.go", OK, path + ": " + strings.TrimSpace(string(out))}
}

// checkServerCache asks npx, without network, for the language server the daemon would start. A cold
// cache still works: the first explore call then waits for the download.
func checkServerCache(ctx context.Context, cfg *config.Config, lang lsp.Language) Check {
	name := "lsp." + string(lang)
	server := daemon.LanguageServer(cfg, lang, false)

	path, err := exec.LookPath(server.Bin)
	if err != nil {
		return Check{name, Skip, "needs " + server.Bin}
	}

	dir, remove, err := lsp.NeutralDir()
	if err != nil {
		return Check{name, Fail, err.Error()}
	}
	defer remove()

	cmd := exec.CommandContext(ctx, path, server.Args...)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), server.Env...), "npm_config_offline=true")

	out, err := cmd.Output()
	if err != nil {
		return Check{name, Warn, "not in the npx cache, so the first explore call downloads it; run `aidevassist lsp warm`"}
	}

	return Check{name, OK, strings.TrimSpace(string(out))}
}

// checkLoop reports the backend the daemon configuration gives summarize, draft and run_task. A
// project file is not read. It asks nothing.
func checkLoop(cfg *config.Config) Check {
	backend := cfg.String("loop.backend")
	if backend == "route" {
		return Check{"loop", OK, "backend route: summarize, draft and run_task hand the work back to the session"}
	}

	return Check{"loop", OK, "backend " + backend}
}

// checkAdvise reports how the tool advise is set up. It asks no model: that would cost a consult.
func checkAdvise(cfg *config.Config) Check {
	mode := cfg.String("advise.mode")
	if mode == "off" {
		return Check{"advise", Skip, "switched off; `aidevassist config set advise.mode brief` turns it on"}
	}

	if mode == api.LevelFull {
		dir := cfg.String("advise.full.config_dir")
		if dir == "" {
			home, _ := os.UserHomeDir()
			dir = filepath.Join(home, ".claude")
		}

		if _, err := os.Stat(filepath.Join(dir, "projects")); err != nil {
			return Check{"advise", Warn, "mode full finds no transcripts in " + filepath.Join(dir, "projects") + ", so it answers with level brief"}
		}
	}

	return Check{"advise", OK, fmt.Sprintf("mode %s, backend %s, reviewer %s, %d calls per session", mode, cfg.String("advise.backend"), cfg.String("advise.claude_p.model"), cfg.Int("advise.max_calls"))}
}

// checkDecideEgress reports whether requests to the decision endpoint are checked, and why. It asks
// nothing and never names the endpoint.
func checkDecideEgress(cfg *config.Config) Check {
	const name = "decide.egress"

	mode := cfg.String("decide.egress")

	switch {
	case cfg.DecideEgress():
		return Check{name, OK, fmt.Sprintf("active (decide.egress = %s): requests to decide.url are scanned with gitleaks and audited", mode)}
	case cfg.String("decide.backend") == "claude_p":
		return Check{name, Skip, "not active: decide.backend is claude_p, so nothing goes to decide.url"}
	case mode == "off":
		return Check{name, Skip, "not active: decide.egress is off, so requests go to decide.url unchecked"}
	}

	return Check{name, Skip, "not active: decide.egress is auto and decide.url is a loopback address"}
}

// checkCBM starts the graph binary as an MCP server and compares its tool list with what the adapter calls.
func checkCBM(ctx context.Context, bin, root string) Check {
	path, err := exec.LookPath(bin)
	if err != nil {
		return Check{"cbm contract", Skip, bin + " is not installed"}
	}

	f := &cbm.Frontends{Bin: path, StopGrace: time.Second}
	defer f.Close()

	tools, err := f.Tools(ctx, root)
	if err != nil {
		return Check{"cbm contract", Fail, err.Error()}
	}

	var missing []string

	for _, want := range cbm.RequiredTools {
		if !slices.Contains(tools, want) {
			missing = append(missing, want)
		}
	}

	if len(missing) > 0 {
		return Check{"cbm contract", Fail, "tools missing: " + strings.Join(missing, ", ")}
	}

	return Check{"cbm contract", OK, fmt.Sprintf("%d tools, all required ones present", len(tools))}
}
