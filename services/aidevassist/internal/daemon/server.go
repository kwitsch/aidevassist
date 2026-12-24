package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/advise"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/cbm"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/claudep"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/d1"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/embed"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/rg"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/egress"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/lens"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/loop"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/obs"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/plan"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/sched"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/trust"
)

const (
	readHeaderTimeout = 5 * time.Second
	idleCheckInterval = 200 * time.Millisecond
)

// Options configure a daemon.
type Options struct {
	// ConfigPath is the daemon configuration file. A missing file means defaults.
	ConfigPath string
	// TrustPath is the trust store file.
	TrustPath string
	// LogPath is the explore journal (JSONL). Empty disables it.
	LogPath string
	// AuditPath is the egress audit (JSONL). Empty disables it, and then every outside call is blocked.
	AuditPath string
	// AdvisePath is the journal of the advise tool (JSONL). Empty disables it.
	AdvisePath string
	// Reload asks for a configuration reload with every value received (SIGHUP).
	Reload <-chan struct{}
}

// Daemon is the per-user daemon.
type Daemon struct {
	opts  Options
	start time.Time
	trust *trust.Store
	state atomic.Pointer[loadedConfig]
	idle  idleTracker
	log   *obs.Log
	// audit is the egress audit; nil when Options.AuditPath is empty.
	audit *obs.Log
	pool  *lsp.Pool
	cbm   *cbm.Frontends // nil in cli mode
	graph *cbm.Service
	// lenses and calls schedule work over all connections. Their sizes are read at start: a
	// reload does not resize them, so that the limits stay global while old and new calls overlap.
	lenses *sched.Sched
	calls  *sched.Keyed
	// children limits claude children over everything that starts them (loop.claude_p.max_children).
	children *sched.Sched
	// handBacks refuses repeated run_task tasks; it lives here so that a reload keeps it.
	handBacks *handBacks
	// trustNoted holds the sessions already told about an untrusted project file; a reload keeps it.
	trustNoted *handBacks
	// decisions counts decision requests and verdict cache lookups; it lives here so that a reload keeps it.
	decisions d1.Counters
	// advice counts the consults per session, advisors limits their claude children: a consult must
	// not wait for concept lenses or loops, because Claude Code waits only two minutes for a tool.
	advice    *advise.Sessions
	advisors  *sched.Sched
	adviseLog *obs.Log
	// running counts the explore calls being answered.
	running atomic.Int32
}

type loadedConfig struct {
	cfg *config.Config
	at  time.Time
	// lenses holds the backends of this configuration, so that a call keeps the one it started with.
	lenses *lens.Env
	// d1 is the decision model client; its verdict cache lives as long as the configuration.
	d1 *d1.Client
	// loop runs the generative calls of this configuration.
	loop *loop.Loop
	// planner chooses the lenses of an explore call that brings none.
	planner *plan.Planner
	advisor *advise.Advisor
}

// embedTimeout bounds the embedding of one repository map.
const embedTimeout = 30 * time.Second

func newLoadedConfig(cfg *config.Config, at time.Time, pool *lsp.Pool, graph *cbm.Service, children, advisors *sched.Sched, store projcfg.Trust, audit *obs.Log, decisions *d1.Counters) *loadedConfig {
	judge := &d1.Client{
		Counters:  decisions,
		URL:       cfg.String("decide.url"),
		TokenFile: cfg.String("decide.token_file"),
		Timeout:   time.Duration(cfg.Int("decide.timeout_ms")) * time.Millisecond,
		Model:     cfg.String("decide.model"),
		Limit:     int(cfg.Int("explore.limits.d1")),
		Backend:   cfg.String("decide.backend"),
		Fallback:  cfg.String("decide.fallback") == d1.BackendClaudeP,
		// Always built; no child starts until a decision needs one. Its slots are the concept lenses'.
		Claude: &claudep.Runner{
			Bin:       cfg.String("explore.bin.claude"),
			Model:     cfg.String("decide.claude_p.model"),
			BudgetUSD: cfg.Float("loop.claude_p.max_budget_usd"),
			Limit:     children,
			Grace:     2 * time.Second,
		},
	}

	// One gate per configuration, like the client, so that all tools share its scan queue.
	if cfg.DecideEgress() {
		gate := &egress.Gate{Gitleaks: cfg.String("explore.bin.gitleaks"), Audit: audit, Model: cfg.String("decide.model")}
		judge.Check = gate.CheckText
	}

	// One runner serves concept lenses and generative loops: same binary, model, budget and slots.
	concept := &claudep.Runner{
		Bin:       cfg.String("explore.bin.claude"),
		Model:     cfg.String("loop.claude_p.model"),
		BudgetUSD: cfg.Float("loop.claude_p.max_budget_usd"),
		Limit:     children,
		Grace:     2 * time.Second,
	}

	planner := &plan.Planner{
		Git:    projcfg.ExecGit{Bin: cfg.String("explore.bin.git")},
		Claude: concept,
		Embed:  &embed.Client{URL: cfg.String("embed.url"), Model: cfg.String("embed.model"), Timeout: embedTimeout},
		Decide: judge,

		EmbedRemote:  cfg.EmbedRemote(),
		DecideRemote: cfg.DecideRemote(),
	}

	return &loadedConfig{cfg: cfg, at: at, d1: judge, planner: planner, advisor: newAdvisor(cfg, advisors, judge, store, audit), loop: newLoop(cfg, concept, judge, store, audit), lenses: &lens.Env{
		Search:  rg.Searcher{Bin: cfg.String("explore.bin.rg")},
		LSP:     lens.PoolProvider{Pool: pool},
		Graph:   graph,
		Git:     projcfg.ExecGit{Bin: cfg.String("explore.bin.git")},
		Judge:   judge,
		Concept: concept,
		Slots:   make(chan struct{}, cfg.Int("explore.limits.rg")),
	}}
}

// newPool builds the language server pool. Its limits and the server commands are read once: a
// reload does not change running servers, and the next start of the daemon applies new values.
func newPool(cfg *config.Config) *lsp.Pool {
	ms := func(key string) time.Duration { return time.Duration(cfg.Int(key)) * time.Millisecond }

	return lsp.NewPool(lsp.PoolConfig{
		Max:              int(cfg.Int("explore.limits.lsp_instances")),
		IdleShutdown:     ms("explore.lsp.idle_shutdown_ms"),
		ColdStartTimeout: ms("explore.lsp.cold_start_timeout_ms"),
		Spec:             func(lang lsp.Language, root string) lsp.Spec { return languageServerSpec(cfg, lang, root) },
	})
}

// newGraph builds the code graph service. Like the language server pool it reads its settings once.
// In mode `mcp` it keeps one CBM process per root, in mode `cli` it starts one per call and holds
// no state; the returned Frontends is nil then.
func newGraph(cfg *config.Config) (*cbm.Service, *cbm.Frontends) {
	bin := cfg.String("explore.bin.cbm")
	svc := &cbm.Service{
		Stamper:   cbm.GitStamper{Bin: cfg.String("explore.bin.git")},
		Reindex:   cfg.Bool("explore.cbm.reindex_on_stale"),
		MaxTokens: int(cfg.Int("explore.cbm.max_output_tokens")),
	}

	if cfg.String("explore.cbm.mode") == "cli" {
		cli := &cbm.CLI{Bin: bin}
		svc.Open = func(context.Context, string) (cbm.Caller, func(), error) { return cli, func() {}, nil }

		return svc, nil
	}

	fronts := &cbm.Frontends{Bin: bin, IdleShutdown: time.Duration(cfg.Int("explore.cbm.idle_shutdown_ms")) * time.Millisecond}
	svc.Open = fronts.Open

	return svc, fronts
}

// New loads the configuration and returns a daemon. An invalid configuration file is an error:
// the daemon does not start with settings it would have to guess.
func New(opts Options) (*Daemon, error) {
	cfg, err := config.Load(opts.ConfigPath)
	if err != nil {
		return nil, err
	}

	now := time.Now()
	d := &Daemon{opts: opts, start: now, trust: trust.Open(opts.TrustPath), log: obs.Open(opts.LogPath), pool: newPool(cfg)}
	// obs.Open("") writes nothing and reports success, so an empty path must stay nil: the gate
	// blocks every outside call without an audit.
	if opts.AuditPath != "" {
		d.audit = obs.Open(opts.AuditPath)
	}

	d.graph, d.cbm = newGraph(cfg)
	d.lenses = sched.New(int(cfg.Int("explore.limits.lenses_global")))
	d.calls = sched.NewKeyed(int(cfg.Int("explore.limits.calls_per_conn")))
	d.children = sched.New(int(cfg.Int("loop.claude_p.max_children")))
	d.advice, d.advisors, d.adviseLog = advise.NewSessions(), sched.New(maxAdvisors), obs.Open(opts.AdvisePath)
	d.handBacks = newHandBacks()
	d.trustNoted = newHandBacks()
	d.trustNoted.keep = trustNoteKeep
	d.state.Store(newLoadedConfig(cfg, now, d.pool, d.graph, d.children, d.advisors, d.trust, d.audit, &d.decisions))
	d.idle.since = now

	return d, nil
}

func (d *Daemon) config() *config.Config { return d.state.Load().cfg }

// reload replaces the configuration. Requests that already run keep the one they started with.
// An invalid file leaves the current configuration in place.
func (d *Daemon) reload() {
	cfg, err := config.Load(d.opts.ConfigPath)
	if err != nil {
		log.Printf("reload: keeping the current configuration: %v", err)

		return
	}

	d.state.Store(newLoadedConfig(cfg, time.Now(), d.pool, d.graph, d.children, d.advisors, d.trust, d.audit, &d.decisions))
	log.Printf("reload: configuration loaded from %s", d.opts.ConfigPath)
}

// Handler returns the daemon's HTTP handler.
func (d *Daemon) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", d.handleHealth)
	mux.HandleFunc("GET /v1/status", d.handleStatus)
	mux.HandleFunc("GET /v1/config", d.handleConfig)
	mux.HandleFunc("POST /v1/explore", d.handleExplore)
	mux.HandleFunc("POST /v1/delegate/gate", serveDelegate(d, "gate", d.gate))
	mux.HandleFunc("POST /v1/delegate/rank", serveDelegate(d, "rank", d.rank))
	mux.HandleFunc("POST /v1/delegate/judge", serveDelegate(d, "judge", d.judge))
	mux.HandleFunc("POST /v1/delegate/size", serveDelegate(d, "size", d.size))
	mux.HandleFunc("POST /v1/delegate/triage", d.handleTriage)
	mux.HandleFunc("POST /v1/delegate/summarize", serveLoop(d, "summarize", summarizeLead, false))
	mux.HandleFunc("POST /v1/delegate/draft", serveLoop(d, "draft", draftLead, false))
	mux.HandleFunc("POST /v1/delegate/run_task", serveLoop(d, "run_task", runTaskLead, true))
	mux.HandleFunc("POST /v1/delegate/advise", d.handleAdvise)
	mux.HandleFunc("POST /v1/decide", serveDelegate(d, "decide", d.decide))

	return checkProtocol(mux)
}

// checkProtocol refuses clients that speak another protocol version. A wrapper of a session that
// started before an update must not misread the new daemon's answers. Requests without the header
// (curl) pass.
func checkProtocol(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(api.HeaderBuild, api.Commit)
		w.Header().Set(api.HeaderProtocol, strconv.Itoa(api.Protocol))

		if got := r.Header.Get(api.HeaderProtocol); got != "" && got != strconv.Itoa(api.Protocol) {
			writeError(w, http.StatusConflict, api.CodeProtocol,
				fmt.Sprintf("client protocol %s, daemon protocol %d: update in progress, restart the session", got, api.Protocol))

			return
		}

		next.ServeHTTP(w, r)
	})
}

func (d *Daemon) health() api.Health {
	return api.Health{
		Version:  api.Version,
		Build:    api.Commit,
		PID:      os.Getpid(),
		UptimeS:  int64(time.Since(d.start).Seconds()),
		Protocol: api.Protocol,
	}
}

func (d *Daemon) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, d.health())
}

func (d *Daemon) handleStatus(w http.ResponseWriter, _ *http.Request) {
	state := d.state.Load()
	missing := []string{}

	for _, k := range state.cfg.Missing() {
		missing = append(missing, k.Name)
	}

	hits, misses := d.graph.CacheLookups()

	writeJSON(w, http.StatusOK, api.Status{
		Health:         d.health(),
		Connections:    d.idle.connections(),
		ConfigPath:     state.cfg.Path(),
		ConfigLoadedAt: state.at.UTC().Format(time.RFC3339),
		MissingKeys:    missing,
		TrustStore:     d.trust.Path(),
		RSSKB:          lsp.RSSKB(os.Getpid()),
		Calls:          int(d.running.Load()),
		LSPStarts:      d.pool.Starts(),
		LSP:            d.instances(),
		CBM:            d.frontends(),
		CBMCache:       d.graph.CacheSize(),
		CBMCacheHits:   hits,
		CBMCacheMisses: misses,
		D1:             d1Stats(state.d1),
		LensesWaiting:  d.lenses.Waiting(),
	})
}

func (d *Daemon) instances() []api.LSPInstance {
	out := []api.LSPInstance{}

	for _, i := range d.pool.Snapshot() {
		out = append(out, api.LSPInstance{Language: string(i.Language), Root: i.Root, PID: i.PID, State: i.State, Leases: i.Leases, LastUse: i.LastUse.UTC().Format(time.RFC3339), RSSKB: i.RSSKB, Detail: i.Detail})
	}

	return out
}

func (d *Daemon) cbmCount() int {
	if d.cbm == nil {
		return 0
	}

	return d.cbm.Count()
}

func (d *Daemon) frontends() []api.CBMInstance {
	out := []api.CBMInstance{}

	if d.cbm == nil {
		return out
	}

	for _, i := range d.cbm.Snapshot() {
		out = append(out, api.CBMInstance{Root: i.Root, PID: i.PID, Leases: i.Leases, LastUse: i.LastUse.UTC().Format(time.RFC3339)})
	}

	return out
}

func (d *Daemon) handleConfig(w http.ResponseWriter, r *http.Request) {
	projectDir := r.URL.Query().Get("projectDir")
	if projectDir != "" && !filepath.IsAbs(projectDir) {
		writeError(w, http.StatusBadRequest, api.CodeBadRequest, "projectDir must be an absolute path")

		return
	}

	cfg := d.config()

	eff, err := projcfg.Resolve(r.Context(), cfg, d.trust, projcfg.ExecGit{Bin: cfg.String("explore.bin.git")}, projectDir)

	var cfgErr *projcfg.Error

	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, eff)
	case errors.As(err, &cfgErr):
		writeError(w, http.StatusUnprocessableEntity, api.CodeConfig, err.Error())
	case errors.Is(err, projcfg.ErrNotRepo):
		writeError(w, http.StatusBadRequest, api.CodeBadRequest, err.Error())
	default:
		log.Printf("config: %v", err)
		writeError(w, http.StatusInternalServerError, api.CodeInternal, err.Error())
	}
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)

	if err := json.NewEncoder(w).Encode(body); err != nil {
		log.Printf("write response: %v", err)
	}
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, api.ErrorBody{Error: api.Error{Code: code, Message: message}})
}

// Serve answers requests on ln until ctx is done or the daemon has been idle for
// daemon.idle_exit_ms, then drains running requests. It reports readiness to systemd once the
// listener is active.
func (d *Daemon) Serve(ctx context.Context, ln net.Listener) error {
	// Language servers end with the daemon, however it ends.
	defer d.pool.Close() //nolint:contextcheck // runs after ctx is done; the shutdown of each server has its own limit

	if d.cbm != nil {
		defer d.cbm.Close()
	}

	srv := &http.Server{Handler: d.Handler(), ReadHeaderTimeout: readHeaderTimeout, ConnState: d.idle.track, ConnContext: tagConn}
	failed := make(chan error, 1)

	go func() { failed <- srv.Serve(&peerListener{Listener: ln, check: sameUser}) }()

	notify(ctx, "READY=1")
	log.Printf("aidevassist %s (%s) serving, protocol %d", api.Version, api.Commit, api.Protocol)

	if err := d.wait(ctx, failed); err != nil {
		return err
	}

	notify(ctx, "STOPPING=1")

	timeout := time.Duration(d.config().Int("daemon.drain_timeout_ms")) * time.Millisecond

	// ctx is usually done by now; the drain has its own limit.
	drain, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()

	if err := srv.Shutdown(drain); err != nil {
		return fmt.Errorf("drain: %w", err)
	}

	if err := <-failed; !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", err)
	}

	return nil
}

// wait blocks until the daemon should stop. It returns an error only if serving failed.
func (d *Daemon) wait(ctx context.Context, failed <-chan error) error {
	ticker := time.NewTicker(idleCheckInterval)
	defer ticker.Stop()

	for {
		select {
		case err := <-failed:
			return fmt.Errorf("serve: %w", err)
		case <-ctx.Done():
			log.Print("stopping: signal")

			return nil
		case <-d.opts.Reload:
			d.reload()
		case now := <-ticker.C:
			limit := time.Duration(d.config().Int("daemon.idle_exit_ms")) * time.Millisecond
			// A running language server or code graph frontend is warm state worth keeping: their own
			// idle shutdowns come first.
			if limit > 0 && d.idle.idleFor(now) >= limit && d.pool.Count() == 0 && d.cbmCount() == 0 {
				log.Printf("stopping: no connection for %s", limit)

				return nil
			}
		}
	}
}

// idleTracker counts open connections and remembers when the last one closed.
type idleTracker struct {
	mu    sync.Mutex
	conns int
	since time.Time
}

func (t *idleTracker) track(_ net.Conn, state http.ConnState) {
	t.mu.Lock()
	defer t.mu.Unlock()

	switch state {
	case http.StateNew:
		t.conns++
	case http.StateClosed, http.StateHijacked:
		t.conns--
		if t.conns == 0 {
			t.since = time.Now()
		}
	}
}

func (t *idleTracker) connections() int {
	t.mu.Lock()
	defer t.mu.Unlock()

	return t.conns
}

// idleFor returns how long the daemon has had no connection, zero while one is open.
func (t *idleTracker) idleFor(now time.Time) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.conns > 0 {
		return 0
	}

	return now.Sub(t.since)
}

// notify sends a state to systemd. Without NOTIFY_SOCKET (foreground mode) it does nothing. The
// state goes out whether ctx is done or not: STOPPING=1 follows the end of ctx.
func notify(ctx context.Context, state string) {
	path := os.Getenv("NOTIFY_SOCKET")
	if path == "" {
		return
	}

	conn, err := (&net.Dialer{}).DialContext(context.WithoutCancel(ctx), "unixgram", path)
	if err != nil {
		log.Printf("sd_notify %s: %v", state, err)

		return
	}
	defer conn.Close()

	if _, err := conn.Write([]byte(state)); err != nil {
		log.Printf("sd_notify %s: %v", state, err)
	}
}
