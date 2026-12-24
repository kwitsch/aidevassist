// Package daemon runs the per-user daemon: listener, lifecycle and HTTP endpoints.
package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

// firstSystemdFD is the first file descriptor systemd passes to an activated service.
const firstSystemdFD = 3

// ErrNoListener means neither a socket path nor a systemd-passed socket is available.
var ErrNoListener = errors.New("no socket: start the daemon through its systemd socket unit or pass --foreground --socket <path>")

// ErrAlreadyRunning means another foreground daemon holds the lock of the socket path.
var ErrAlreadyRunning = errors.New("another daemon already serves this socket")

// Listen returns the daemon's listener. With a socket path it creates the unix socket itself
// (foreground mode, for CI and containers); without one it takes over the socket that systemd passed.
func Listen(socketPath string) (net.Listener, error) {
	if socketPath != "" {
		return listenPath(socketPath)
	}

	return listenSystemd()
}

// listenPath creates the socket for foreground mode. systemd guarantees a single daemon per unit;
// here a lock file next to the socket does, held until the listener closes.
func listenPath(socketPath string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(socketPath), 0o700); err != nil {
		return nil, fmt.Errorf("create socket directory: %w", err)
	}

	lock, err := os.OpenFile(socketPath+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}

	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()

		return nil, fmt.Errorf("%w: %s", ErrAlreadyRunning, socketPath)
	}

	// With the lock held, an existing socket file was left behind by a daemon that was killed.
	if err := os.Remove(socketPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		lock.Close()

		return nil, fmt.Errorf("remove stale socket: %w", err)
	}

	// The context covers the call alone, which does not wait; the listener lives until it is closed.
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "unix", socketPath)
	if err != nil {
		lock.Close()

		return nil, fmt.Errorf("listen on %s: %w", socketPath, err)
	}

	if err := os.Chmod(socketPath, 0o600); err != nil {
		_ = ln.Close()
		lock.Close()

		return nil, fmt.Errorf("restrict socket permissions: %w", err)
	}

	return &lockedListener{Listener: ln, lock: lock}, nil
}

type lockedListener struct {
	net.Listener
	lock *os.File
}

func (l *lockedListener) Close() error {
	err := l.Listener.Close()
	l.lock.Close() // releases the lock

	return err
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

// peerListener closes connections whose peer fails the check before they reach the HTTP server.
type peerListener struct {
	net.Listener
	check func(net.Conn) error
}

func (l *peerListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}

		if err := l.check(conn); err != nil {
			log.Printf("connection rejected: %v", err)
			conn.Close()

			continue
		}

		return conn, nil
	}
}

// sameUser accepts only unix-socket peers that run as the daemon's own user.
func sameUser(conn net.Conn) error {
	unix, ok := conn.(*net.UnixConn)
	if !ok {
		return fmt.Errorf("not a unix socket connection: %T", conn)
	}

	raw, err := unix.SyscallConn()
	if err != nil {
		return fmt.Errorf("read peer credentials: %w", err)
	}

	var (
		cred    *syscall.Ucred
		credErr error
	)

	if err := raw.Control(func(fd uintptr) {
		cred, credErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return fmt.Errorf("read peer credentials: %w", err)
	}

	if credErr != nil {
		return fmt.Errorf("read peer credentials: %w", credErr)
	}

	if int(cred.Uid) != os.Getuid() {
		return fmt.Errorf("peer uid %d is not the daemon's uid %d", cred.Uid, os.Getuid())
	}

	return nil
}
