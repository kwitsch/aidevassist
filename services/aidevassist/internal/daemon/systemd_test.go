package daemon

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestListenSystemdRejectsWrongSocketCount(t *testing.T) {
	t.Setenv("LISTEN_PID", strconv.Itoa(os.Getpid()))

	for _, fds := range []string{"", "0", "2", "x"} {
		t.Setenv("LISTEN_FDS", fds)

		_, err := Listen("")
		if err == nil || !strings.Contains(err.Error(), "exactly one socket") {
			t.Errorf("LISTEN_FDS=%q: err = %v, want the socket count error", fds, err)
		}
	}
}

func TestListenSystemdIgnoresSocketsForAnotherProcess(t *testing.T) {
	t.Setenv("LISTEN_PID", strconv.Itoa(os.Getpid()+1))
	t.Setenv("LISTEN_FDS", "1")

	if _, err := Listen(""); err == nil || !strings.Contains(err.Error(), ErrNoListener.Error()) {
		t.Errorf("err = %v, want %v", err, ErrNoListener)
	}
}

func TestNotifySendsTheStateToSystemd(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notify.sock")

	conn, err := net.ListenPacket("unixgram", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	t.Setenv("NOTIFY_SOCKET", path)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	buf := make([]byte, 64)

	// The daemon reports that it stops after its context has ended.
	for _, state := range []string{"READY=1", "STOPPING=1"} {
		notify(ctx, state)

		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))

		n, _, err := conn.ReadFrom(buf)
		if err != nil || string(buf[:n]) != state {
			t.Errorf("got %q, %v; want %s", buf[:n], err, state)
		}

		cancel()
	}
}

func TestNotifyWithoutASocketDoesNothing(t *testing.T) {
	t.Setenv("NOTIFY_SOCKET", "")

	notify(context.Background(), "READY=1") // must not panic or block

	// An unreachable socket is logged, not fatal.
	t.Setenv("NOTIFY_SOCKET", filepath.Join(t.TempDir(), "missing.sock"))

	notify(context.Background(), "READY=1")
}
