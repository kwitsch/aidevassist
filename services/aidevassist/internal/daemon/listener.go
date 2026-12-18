// Package daemon runs the per-user daemon: listener, lifecycle and HTTP endpoints.
package daemon

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
)

// firstSystemdFD is the first file descriptor systemd passes to an activated service.
const firstSystemdFD = 3

// ErrNoListener means neither a socket path nor a systemd-passed socket is available.
var ErrNoListener = errors.New("no socket: start the daemon through its systemd socket unit or pass --foreground --socket <path>")

// Listen returns the daemon's listener. With a socket path it creates the unix socket itself
// (foreground mode, for CI and containers); without one it takes over the socket that systemd passed.
func Listen(socketPath string) (net.Listener, error) {
	if socketPath != "" {
		return listenPath(socketPath)
	}

	return listenSystemd()
}

func listenPath(socketPath string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(socketPath), 0o700); err != nil {
		return nil, fmt.Errorf("create socket directory: %w", err)
	}

	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", socketPath, err)
	}

	if err := os.Chmod(socketPath, 0o600); err != nil {
		_ = ln.Close()

		return nil, fmt.Errorf("restrict socket permissions: %w", err)
	}

	return ln, nil
}

func listenSystemd() (net.Listener, error) {
	pid, err := strconv.Atoi(os.Getenv("LISTEN_PID"))
	if err != nil || pid != os.Getpid() {
		return nil, ErrNoListener
	}

	if n, err := strconv.Atoi(os.Getenv("LISTEN_FDS")); err != nil || n != 1 {
		return nil, fmt.Errorf("expected exactly one socket from systemd, LISTEN_FDS=%q", os.Getenv("LISTEN_FDS"))
	}

	f := os.NewFile(firstSystemdFD, "systemd-socket")
	defer f.Close() // net.FileListener works on a duplicate

	ln, err := net.FileListener(f)
	if err != nil {
		return nil, fmt.Errorf("take over the systemd socket: %w", err)
	}

	return ln, nil
}
