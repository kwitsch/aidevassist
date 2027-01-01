// Package doctor checks an installation: binaries, the socket, the daemon and the CBM contract.
package doctor

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/cbm"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/daemon"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/egress"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/proc"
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
	// TrustStore is the trust store this CLI writes; empty means it is not compared with the daemon's.
	TrustStore string
}

// binaries are the configured child processes, in the order of the report.
var binaries = []string{"git", "cbm", "npx", "node"}

// checkTimeout bounds one check.
const checkTimeout = 20 * time.Second

// cacheTimeout bounds all language server checks together. An answer from a warm cache takes a
// second or two; a build that starts because Go's build cache is cold is cut off.
const cacheTimeout = 5 * time.Second

// Run executes all checks. It never starts a daemon.
func Run(ctx context.Context, o Options) Report {
	return run(ctx, o, checkTimeout)
}

// run is Run with the given limit for every check. Each check gets the limit for itself: a daemon
// or a binary that does not answer costs its own check the time, not the checks after it.
func run(ctx context.Context, o Options, limit time.Duration) Report {
	var r Report

	add := func(checks ...Check) { r.Checks = append(r.Checks, checks...) }
	timed := func(check func(context.Context) Check) {
		cctx, cancel := context.WithTimeout(ctx, limit)
		defer cancel()

		add(check(cctx))
	}

	sock := checkSocket(o.Socket)
	add(sock)

	client := rpc.New(o.Socket)
	defer client.Close()

	if _, err := os.Stat(o.Socket); err == nil {
		timed(func(cctx context.Context) Check { return checkHealth(cctx, client) })
		timed(func(cctx context.Context) Check { return checkStatus(cctx, client, o.Config.Path(), o.TrustStore) })
		timed(func(cctx context.Context) Check {
			return checkExplore(cctx, client, o.Config.String("explore.bin.git"))
		})
	} else {
		add(Check{"health", Fail, "daemon not reachable: " + sock.Detail}, Check{"status", Skip, "needs the daemon"}, Check{"explore", Skip, "needs the daemon"})
	}

	for _, key := range binaries {
		timed(func(cctx context.Context) Check {
			return checkBinary(cctx, "bin."+key, o.Config.String("explore.bin."+key))
		})
	}

	timed(func(cctx context.Context) Check { return checkClaude(cctx, o.Config) })
	timed(func(cctx context.Context) Check { return checkOpencode(cctx, o.Config) })
	add(checkOpencodeModels(o.Config)...)

	timed(func(cctx context.Context) Check { return checkGo(cctx, o.Config.String("explore.bin.go")) })
	add(checkServerCaches(ctx, o.Config)...)
	add(checkSecretScan(egress.SecretScanner), checkLoop(o.Config), checkAdvise(o.Config), checkDecideEgress(o.Config))
	timed(func(cctx context.Context) Check {
		return checkCBM(cctx, o.Config.String("explore.bin.cbm"), os.TempDir())
	})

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

// checkStatus asks the daemon for its status and compares the files it reads with configPath and
// trustStore, the files this CLI writes (an empty one is not compared). They differ when the shell
// sets XDG_CONFIG_HOME or XDG_STATE_HOME, which the unit does not see.
func checkStatus(ctx context.Context, c *rpc.Client, configPath, trustStore string) Check {
	s, err := c.Status(ctx)
	if err != nil {
		return Check{"status", Fail, err.Error()}
	}

	var differ []string

	if configPath != "" && configPath != s.ConfigPath {
		differ = append(differ, fmt.Sprintf("the daemon reads the configuration %s, `aidevassist config set` in this shell writes %s", s.ConfigPath, configPath))
	}

	if trustStore != "" && trustStore != s.TrustStore {
		differ = append(differ, fmt.Sprintf("the daemon reads the trust store %s, `aidevassist trust` in this shell writes %s", s.TrustStore, trustStore))
	}

	if len(differ) > 0 {
		return Check{"status", Fail, strings.Join(differ, "; ") + "; XDG_CONFIG_HOME or XDG_STATE_HOME of this shell differ from those of the daemon"}
	}

	if len(s.MissingKeys) > 0 {
		return Check{"status", Warn, "required configuration keys are missing: " + strings.Join(s.MissingKeys, ", ")}
	}

	return Check{"status", OK, fmt.Sprintf("config %s, %d connections", s.ConfigPath, s.Connections)}
}

// checkExplore runs a text lens on a throwaway repository: the whole path from the socket to the search.
func checkExplore(ctx context.Context, c *rpc.Client, git string) Check {
	dir, err := os.MkdirTemp("", "aidevassist-doctor-")
	if err != nil {
		return Check{"explore", Fail, err.Error()}
	}
	defer func() { _ = os.RemoveAll(dir) }()

	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		return Check{"explore", Fail, err.Error()}
	}

	if err := prepareFixture(ctx, git, dir); err != nil {
		return Check{"explore", Fail, err.Error()}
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

// prepareFixture makes dir a repository with one committed file that holds the needle. It runs git,
// the binary of explore.bin.git, with nothing of the caller: a fixed environment, so that GIT_DIR
// cannot send the commit into another repository, and no global or system configuration, signing,
// hooks or template, which could make the commit fail.
func prepareFixture(ctx context.Context, git, dir string) error {
	if err := os.WriteFile(filepath.Join(dir, "fixture.txt"), []byte("doctorFixtureNeedle\n"), 0o600); err != nil {
		return err
	}

	template, err := os.MkdirTemp("", "aidevassist-doctor-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(template) }()

	fixed := []string{"-c", "user.name=d", "-c", "user.email=d@d", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}

	for _, args := range [][]string{{"init", "-q", "--template=" + template}, {"add", "."}, {"commit", "-qm", "fixture"}} {
		cmd := exec.CommandContext(ctx, git, append(slices.Clone(fixed), args...)...)
		cmd.Dir = dir
		cmd.Env = proc.Env("GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")

		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("prepare the fixture: git %s: %w: %s", args[0], err, strings.TrimSpace(string(out)))
		}
	}

	return nil
}

// daemonPath turns the ok of a check that ran bin, the value of key, into a warning when bin is not
// an absolute path: this shell found it with its PATH, and the unit gives the daemon another one.
func daemonPath(c Check, key, bin string) Check {
	if c.Status != OK || filepath.IsAbs(bin) {
		return c
	}

	c.Status = Warn
	c.Detail += "; " + key + " is the bare name " + bin + " and the daemon resolves it with its own PATH, so it may start another program or none: set an absolute path with `aidevassist config set " + key + " <path>`"

	return c
}

// probe resolves bin and runs `bin --version`. It returns the check without the daemonPath warning,
// and the whole output of the command when it succeeded.
func probe(ctx context.Context, name, bin string) (Check, string) {
	path, err := exec.LookPath(bin)
	if err != nil {
		return Check{name, Fail, fmt.Sprintf("%s not found: %v", bin, err)}, ""
	}

	out, err := exec.CommandContext(ctx, path, "--version").Output()
	if err != nil {
		return Check{name, Warn, path + " is present but `--version` failed"}, ""
	}

	line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")

	return Check{name, OK, path + ": " + strings.TrimSuffix(line, "\r")}, string(out)
}

// checkBinary resolves bin, the value of the key explore.<name>, and prints the first line of
// `bin --version`.
func checkBinary(ctx context.Context, name, bin string) Check {
	c, _ := probe(ctx, name, bin)

	return daemonPath(c, "explore."+name, bin)
}

// checkClaude checks the binary of claude when a setting needs it.
func checkClaude(ctx context.Context, cfg *config.Config) Check {
	if len(cfg.Selecting("claude_p")) == 0 {
		return Check{"bin.claude", Skip, "no setting selects claude_p"}
	}

	return checkBinary(ctx, "bin.claude", cfg.String("explore.bin.claude"))
}

// versionNumber is a version in the output of `opencode --version`.
var versionNumber = regexp.MustCompile(`(\d+)\.\d+\.\d+`)

// checkOpencode checks the binary of opencode when a setting needs it. The children use options and
// variables that came with version 2.
func checkOpencode(ctx context.Context, cfg *config.Config) Check {
	const name = "bin.opencode"

	if len(cfg.Selecting("opencode_run")) == 0 {
		return Check{name, Skip, "no setting selects opencode_run"}
	}

	bin := cfg.String("explore.bin.opencode")

	c, output := probe(ctx, name, bin)
	if c.Status != OK {
		return c
	}

	found := versionNumber.FindStringSubmatch(output)
	if found == nil {
		return Check{name, Warn, c.Detail + "; no version found, version 2 or newer is needed"}
	}

	if major, err := strconv.Atoi(found[1]); err == nil && major < 2 {
		return Check{name, Fail, c.Detail + "; version 2 or newer is needed"}
	}

	return daemonPath(c, "explore.bin.opencode", bin)
}

// checkOpencodeModels reports the models that the selected settings need. No model is asked. It is not
// part of the report when no setting selects opencode_run.
func checkOpencodeModels(cfg *config.Config) []Check {
	const name = "opencode models"

	if len(cfg.Selecting("opencode_run")) == 0 {
		return nil
	}

	var missing []string

	for _, k := range cfg.Missing() {
		if strings.HasSuffix(k.Name, ".opencode_run.model") {
			missing = append(missing, k.Name)
		}
	}

	if len(missing) > 0 {
		return []Check{{name, Fail, "not set: " + strings.Join(missing, ", ")}}
	}

	return []Check{{name, OK, "the models of the selected settings are set; none was asked"}}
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

	return daemonPath(Check{"bin.go", OK, path + ": " + strings.TrimSpace(string(out))}, "explore.bin.go", bin)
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

	key := "explore.bin.npx"

	if lang == lsp.Go {
		cache, key = "Go cache", "explore.bin.go"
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
		return daemonPath(Check{name, OK, "in the Go cache: " + line + "; go run still asks the module proxy at every start, so gopls does not start without the network"}, key, server.Bin)
	}

	return daemonPath(Check{name, OK, "starts without the network: " + line}, key, server.Bin)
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

	backend := cfg.String("advise.backend")

	if mode == api.LevelFull && backend != "opencode_run" {
		dir := cfg.String("advise.full.config_dir")
		if dir == "" {
			home, _ := os.UserHomeDir()
			dir = filepath.Join(home, ".claude")
		}

		if _, err := os.Stat(filepath.Join(dir, "projects")); err != nil {
			return Check{"advise", Warn, "mode full finds no transcripts in " + filepath.Join(dir, "projects") + ", so it answers with level brief"}
		}
	}

	reviewer := cfg.String("advise.claude_p.model")
	if backend == "opencode_run" || (backend == "external" && cfg.String("advise.fallback") == "opencode_run") {
		reviewer = cfg.String("advise.opencode_run.model")
	}

	return Check{"advise", OK, fmt.Sprintf("mode %s, backend %s, reviewer %s, %d calls per session", mode, backend, reviewer, cfg.Int("advise.max_calls"))}
}

// checkSecretScan builds the secret scanner as the daemon does. The rules are part of the binary, so
// this process gets the same result. It does not see a daemon whose scanner is off after a panic; the
// log of the daemon says that.
func checkSecretScan(build func() (egress.ScanFunc, error)) Check {
	const name = "secret scan"

	if _, err := build(); err != nil {
		return Check{name, Fail, err.Error()}
	}

	return Check{name, OK, "built in, the rules load"}
}

// checkDecideEgress reports whether requests to the decision endpoint are checked, and why. It asks
// nothing and never names the endpoint.
func checkDecideEgress(cfg *config.Config) Check {
	const name = "decide.egress"

	mode := cfg.String("decide.egress")

	switch {
	case cfg.DecideEgress():
		return Check{name, OK, fmt.Sprintf("active (decide.egress = %s): requests to decide.url are scanned for secrets and audited", mode)}
	case cfg.String("decide.backend") == "claude_p" || cfg.String("decide.backend") == "opencode_run":
		return Check{name, Skip, "not active: decide.backend is " + cfg.String("decide.backend") + ", so nothing goes to decide.url"}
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

	return daemonPath(Check{"cbm contract", OK, fmt.Sprintf("%d tools, all required ones present", len(tools))}, "explore.bin.cbm", bin)
}
