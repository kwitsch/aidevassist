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
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

const (
	drainTimeout      = 30 * time.Second
	readHeaderTimeout = 5 * time.Second
)

// NewHandler returns the daemon's HTTP handler. start is the time the daemon came up.
func NewHandler(start time.Time) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /v1/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		health := api.Health{
			Version:  api.Version,
			Build:    api.Commit,
			PID:      os.Getpid(),
			UptimeS:  int64(time.Since(start).Seconds()),
			Protocol: api.Protocol,
		}

		if err := json.NewEncoder(w).Encode(health); err != nil {
			log.Printf("health: write response: %v", err)
		}
	})

	return mux
}

// Serve answers requests on ln until ctx is done, then drains running requests.
// It reports readiness to systemd once the listener is active.
func Serve(ctx context.Context, ln net.Listener) error {
	srv := &http.Server{Handler: NewHandler(time.Now()), ReadHeaderTimeout: readHeaderTimeout}
	failed := make(chan error, 1)

	go func() { failed <- srv.Serve(ln) }()

	if err := notifyReady(); err != nil {
		log.Printf("sd_notify: %v", err)
	}

	select {
	case err := <-failed:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}

	drain, cancel := context.WithTimeout(context.Background(), drainTimeout)
	defer cancel()

	if err := srv.Shutdown(drain); err != nil {
		return fmt.Errorf("drain: %w", err)
	}

	if err := <-failed; !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", err)
	}

	return nil
}

// notifyReady sends READY=1 to systemd. Without NOTIFY_SOCKET (foreground mode) it does nothing.
func notifyReady() error {
	path := os.Getenv("NOTIFY_SOCKET")
	if path == "" {
		return nil
	}

	conn, err := net.Dial("unixgram", path)
	if err != nil {
		return fmt.Errorf("connect to NOTIFY_SOCKET: %w", err)
	}
	defer conn.Close()

	if _, err := conn.Write([]byte("READY=1")); err != nil {
		return fmt.Errorf("write READY=1: %w", err)
	}

	return nil
}
