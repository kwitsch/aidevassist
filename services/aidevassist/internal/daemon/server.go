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

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/rg"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/lens"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/obs"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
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
}

type loadedConfig struct {
	cfg *config.Config
	at  time.Time
	// lenses holds the backends of this configuration, so that a call keeps the one it started with.
	lenses *lens.Env
}

func newLoadedConfig(cfg *config.Config, at time.Time) *loadedConfig {
	return &loadedConfig{cfg: cfg, at: at, lenses: &lens.Env{
		Search: rg.Searcher{Bin: cfg.String("explore.bin.rg")},
		Slots:  make(chan struct{}, cfg.Int("explore.limits.rg")),
	}}
}

// New loads the configuration and returns a daemon. An invalid configuration file is an error:
// the daemon does not start with settings it would have to guess.
func New(opts Options) (*Daemon, error) {
	cfg, err := config.Load(opts.ConfigPath)
	if err != nil {
		return nil, err
	}

	now := time.Now()
	d := &Daemon{opts: opts, start: now, trust: trust.Open(opts.TrustPath), log: obs.Open(opts.LogPath)}
	d.state.Store(newLoadedConfig(cfg, now))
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

	d.state.Store(newLoadedConfig(cfg, time.Now()))
	log.Printf("reload: configuration loaded from %s", d.opts.ConfigPath)
}

// Handler returns the daemon's HTTP handler.
func (d *Daemon) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/health", d.handleHealth)
	mux.HandleFunc("GET /v1/status", d.handleStatus)
	mux.HandleFunc("GET /v1/config", d.handleConfig)
	mux.HandleFunc("POST /v1/explore", d.handleExplore)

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

	writeJSON(w, http.StatusOK, api.Status{
		Health:         d.health(),
		Connections:    d.idle.connections(),
		ConfigPath:     state.cfg.Path(),
		ConfigLoadedAt: state.at.UTC().Format(time.RFC3339),
		MissingKeys:    missing,
		TrustStore:     d.trust.Path(),
	})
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
	srv := &http.Server{Handler: d.Handler(), ReadHeaderTimeout: readHeaderTimeout, ConnState: d.idle.track}
	failed := make(chan error, 1)

	go func() { failed <- srv.Serve(&peerListener{Listener: ln, check: sameUser}) }()

	notify("READY=1")
	log.Printf("aidevassist %s (%s) serving, protocol %d", api.Version, api.Commit, api.Protocol)

	if err := d.wait(ctx, failed); err != nil {
		return err
	}

	notify("STOPPING=1")

	timeout := time.Duration(d.config().Int("daemon.drain_timeout_ms")) * time.Millisecond

	drain, cancel := context.WithTimeout(context.Background(), timeout)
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
			if limit > 0 && d.idle.idleFor(now) >= limit {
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

// notify sends a state to systemd. Without NOTIFY_SOCKET (foreground mode) it does nothing.
func notify(state string) {
	path := os.Getenv("NOTIFY_SOCKET")
	if path == "" {
		return
	}

	conn, err := net.Dial("unixgram", path)
	if err != nil {
		log.Printf("sd_notify %s: %v", state, err)

		return
	}
	defer conn.Close()

	if _, err := conn.Write([]byte(state)); err != nil {
		log.Printf("sd_notify %s: %v", state, err)
	}
}
