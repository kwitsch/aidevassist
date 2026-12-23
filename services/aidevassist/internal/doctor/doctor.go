// Package doctor checks an installation: binaries, the socket, the daemon and the CBM contract.
package doctor

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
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

// cacheTimeout bounds all language server checks together. An answer from a warm cache takes a
// second or two; a build that starts because Go's build cache is cold is cut off.
const cacheTimeout = 5 * time.Second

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
	for _, c := range checkServerCaches(cctx, o.Config) {
		add(c)
	}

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

	if err := os.WriteFile(filepath.Join(dir, "fixture.txt"), []byte("doctorFixtureNeedle\n"), 0o600); err != nil {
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
	// No language server knows a .txt file, so this is a text search; unlike the hits of a text lens
	// its hits are not sent to the decision model.
	in := api.ExploreInput{Task: "doctor", Lenses: []api.Lens{{ID: "doctor", Kind: api.KindReferences, Query: "doctorFixtureNeedle"}}}

	out, err := c.Explore(ctx, api.ExploreRequest{Scope: scope, Input: in})
	if err != nil {
		return Check{"explore", Fail, err.Error()}
	}

	if len(out.Lenses) != 1 || len(out.Lenses[0].Evidence) == 0 {
		return Check{"explore", Fail, fmt.Sprintf("the text search did not find the fixture: %+v", out.Lenses)}
	}

	return Check{"explore", OK, "the text search found the fixture"}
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

// checkServerCaches runs checkServerCache for every language at once, in the order of the report.
func checkServerCaches(ctx context.Context, cfg *config.Config) []Check {
	ctx, cancel := context.WithTimeout(ctx, cacheTimeout)
	defer cancel()

	langs := lsp.Languages()
	checks := make([]Check, len(langs))

	var wg sync.WaitGroup

	for i, lang := range langs {
		wg.Go(func() { checks[i] = checkServerCache(ctx, cfg, lang) })
	}

	wg.Wait()

	return checks
}

// checkServerCache asks for the language server the daemon would start, with downloads made impossible.
// A cold cache still works: the first explore call then waits for the download.
func checkServerCache(ctx context.Context, cfg *config.Config, lang lsp.Language) Check {
	name := "lsp." + string(lang)
	// The serve command of Go would start gopls and wait for input, so the version command stands in
	// for it; the one for npx only prints the path of the program.
	server := daemon.LanguageServer(cfg, lang, lang == lsp.Go)

	if _, err := exec.LookPath(server.Bin); err != nil {
		return Check{name, Skip, "needs " + server.Bin}
	}

	var (
		cache, line string
		err         error
	)

	if lang == lsp.Go {
		cache = "Go cache"
		line, err = goVersionOffline(ctx, server)
	} else {
		cache = "npx cache"
		line, err = lsp.Output(ctx, lsp.Spec{Bin: server.Bin, Args: server.Args, Env: append(server.Env, "npm_config_offline=true")})
	}

	switch {
	case err != nil && ctx.Err() != nil:
		return Check{name, Warn, "no answer in time, so it may not be in the " + cache + "; run `aidevassist lsp warm`"}
	case err != nil:
		return Check{name, Warn, "not completely in the " + cache + ", so the first explore call downloads it; run `aidevassist lsp warm`"}
	case lang == lsp.Go:
		return Check{name, OK, "in the Go cache: " + line + "; go run still asks the module proxy at every start, so gopls does not start without the network"}
	}

	return Check{name, OK, "starts without the network: " + line}
}

// goVersionOffline runs the version command of the Go server with nothing but the module cache to
// read from, and returns the last line it prints.
func goVersionOffline(ctx context.Context, server daemon.ServerCommand) (string, error) {
	modcache, err := lsp.Output(ctx, lsp.Spec{Bin: server.Bin, Args: []string{"env", "GOMODCACHE"}, Env: server.Env})
	if err != nil {
		return "", err
	}

	dir, err := os.MkdirTemp("", "aidevassist-doctor-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(dir) }()

	proxy, tmp := filepath.Join(dir, "proxy"), filepath.Join(dir, "tmp")
	if err := errors.Join(os.Mkdir(proxy, 0o700), os.Mkdir(tmp, 0o700)); err != nil {
		return "", err
	}

	if err := offlineProxy(proxy, modcache); err != nil {
		return "", err
	}

	env := append(slices.Clone(server.Env),
		// One entry: with a list, go would ask the checksum database about a cached toolchain.
		"GOPROXY="+(&url.URL{Scheme: "file", Path: proxy}).String(),
		// A GOPRIVATE or GONOPROXY saved with `go env -w` would bypass the proxy.
		"GONOPROXY=none",
		// The modules were checked when they were downloaded.
		"GOSUMDB=off",
		// A go that is killed at the limit does not remove its work directory; dir is removed here.
		"GOTMPDIR="+tmp,
	)

	return lsp.Output(ctx, lsp.Spec{Bin: server.Bin, Args: server.Args, Env: env})
}

// offlineProxy fills dir as a file:// module proxy that serves what modcache already holds: links to
// go's download cache, and the list of the cached toolchains. go asks a proxy for that list when the
// package needs a newer Go than the installed one, and does not keep it in the cache.
func offlineProxy(dir, modcache string) error {
	download := filepath.Join(modcache, "cache", "download")
	if err := linkEntries(dir, download, "golang.org"); err != nil {
		return err
	}

	golang := filepath.Join(dir, "golang.org")
	versions := filepath.Join(golang, "toolchain", "@v")

	if err := os.MkdirAll(versions, 0o700); err != nil {
		return err
	}

	if err := linkEntries(golang, filepath.Join(download, "golang.org"), "toolchain"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}

	cached, err := filepath.Glob(filepath.Join(modcache, "golang.org", "toolchain@v0.0.1-go*."+runtime.GOOS+"-"+runtime.GOARCH))
	if err != nil {
		return err
	}

	var list strings.Builder

	for _, path := range cached {
		_, version, _ := strings.Cut(filepath.Base(path), "@")
		list.WriteString(version + "\n")
	}

	return os.WriteFile(filepath.Join(versions, "list"), []byte(list.String()), 0o600)
}

// linkEntries links every entry of from, except the one named except, into dir.
func linkEntries(dir, from, except string) error {
	entries, err := os.ReadDir(from)
	if err != nil {
		return err
	}

	for _, e := range entries {
		if e.Name() == except {
			continue
		}

		if err := os.Symlink(filepath.Join(from, e.Name()), filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}

	return nil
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
