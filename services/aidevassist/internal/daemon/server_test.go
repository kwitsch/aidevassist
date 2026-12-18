package daemon

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

func TestHealthOverUnixSocket(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "run", "daemon.sock")

	ln, err := Listen(socket)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}

	info, err := os.Stat(socket)
	if err != nil {
		t.Fatalf("stat socket: %v", err)
	}

	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("socket mode = %o, want 600", perm)
	}

	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)

	go func() { done <- Serve(ctx, ln) }()

	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}}

	resp, err := client.Get("http://daemon/v1/health")
	if err != nil {
		t.Fatalf("GET /v1/health: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	var health api.Health
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if health.Protocol != api.Protocol || health.PID != os.Getpid() {
		t.Errorf("health = %+v, want protocol %d and pid %d", health, api.Protocol, os.Getpid())
	}

	client.CloseIdleConnections()
	stop()

	if err := <-done; err != nil {
		t.Errorf("Serve after cancel: %v", err)
	}
}

func TestHealthRejectsOtherMethods(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "daemon.sock")

	ln, err := Listen(socket)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}

	ctx, stop := context.WithCancel(context.Background())
	defer stop()

	go func() { _ = Serve(ctx, ln) }()

	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}}
	defer client.CloseIdleConnections()

	resp, err := client.Post("http://daemon/v1/health", "application/json", nil)
	if err != nil {
		t.Fatalf("POST /v1/health: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", resp.StatusCode)
	}
}

func TestListenWithoutSocketFails(t *testing.T) {
	t.Setenv("LISTEN_PID", "")
	t.Setenv("LISTEN_FDS", "")

	if _, err := Listen(""); err == nil {
		t.Fatal("Listen without a socket path and without systemd succeeded")
	}
}
