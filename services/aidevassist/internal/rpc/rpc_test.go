package rpc

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

// serve runs handler on a unix socket and returns a client for it.
func serve(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()

	socket := filepath.Join(t.TempDir(), "d.sock")

	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}

	srv := &http.Server{Handler: handler, ReadHeaderTimeout: time.Second}

	go func() { _ = srv.Serve(ln) }()

	c := New(socket)

	t.Cleanup(func() {
		c.Close()
		_ = srv.Close()
	})

	return c
}

func TestRequestsCarryTheProtocolNumber(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(api.HeaderProtocol) != strconv.Itoa(api.Protocol) || r.Method != http.MethodGet || r.URL.Path != "/v1/health" {
			http.Error(w, "unexpected request", http.StatusTeapot)

			return
		}

		_, _ = w.Write([]byte(`{"version":"v1","protocol":1,"pid":7}`))
	})

	health, err := c.Health(context.Background())
	if err != nil || health.Version != "v1" || health.PID != 7 {
		t.Errorf("Health = %+v, %v", health, err)
	}
}

func TestExploreSendsScopeAndInput(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/explore" || r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "unexpected request", http.StatusTeapot)

			return
		}

		_, _ = w.Write([]byte(`{"root":"/r","lenses":[{"id":"a","status":"unresolved"}]}`))
	})

	out, err := c.Explore(context.Background(), api.ExploreRequest{Scope: api.Scope{ProjectDir: "/r"}})
	if err != nil || out.Root != "/r" || len(out.Lenses) != 1 || out.Lenses[0].Status != api.LensUnresolved {
		t.Errorf("Explore = %+v, %v", out, err)
	}
}

func TestDaemonErrorsKeepTheirCode(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"scope","message":"outside"}}`))
	})

	_, err := c.Explore(context.Background(), api.ExploreRequest{})

	var rpcErr *Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != api.CodeScope || rpcErr.Status != http.StatusForbidden || rpcErr.Message != "outside" {
		t.Errorf("err = %#v, want code scope with status 403", err)
	}
}

func TestAnswerWithoutErrorBody(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "boom", http.StatusBadGateway) })

	_, err := c.Health(context.Background())

	var rpcErr *Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != api.CodeInternal || rpcErr.Status != http.StatusBadGateway {
		t.Errorf("err = %#v, want code internal with status 502", err)
	}
}

func TestMissingSocketIsUnavailable(t *testing.T) {
	c := New(filepath.Join(t.TempDir(), "none.sock"))

	if _, err := c.Health(context.Background()); !errors.Is(err, ErrUnavailable) {
		t.Errorf("err = %v, want ErrUnavailable", err)
	}
}

func TestCancelEndsTheCall(t *testing.T) {
	started := make(chan struct{})
	released := make(chan struct{})

	c := serve(t, func(_ http.ResponseWriter, r *http.Request) {
		// Like the daemon, read the body first: the server watches the connection only after that.
		_, _ = io.Copy(io.Discard, r.Body)

		close(started)
		<-r.Context().Done() // the daemon sees the cancellation through the request context
		close(released)
	})

	ctx, cancel := context.WithCancel(context.Background())

	go func() {
		<-started
		cancel()
	}()

	if _, err := c.Explore(ctx, api.ExploreRequest{}); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}

	select {
	case <-released:
	case <-time.After(5 * time.Second):
		t.Error("the server did not see the cancellation")
	}
}

func TestDefaultSocket(t *testing.T) {
	t.Setenv(EnvSocket, "")
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/1000")

	if got, err := DefaultSocket(); err != nil || got != "/run/user/1000/aidevassist/daemon.sock" {
		t.Errorf("DefaultSocket = %q, %v", got, err)
	}

	t.Setenv(EnvSocket, "/tmp/x.sock")

	if got, err := DefaultSocket(); err != nil || got != "/tmp/x.sock" {
		t.Errorf("with %s: DefaultSocket = %q, %v", EnvSocket, got, err)
	}

	t.Setenv(EnvSocket, "")
	t.Setenv("XDG_RUNTIME_DIR", "")

	if _, err := DefaultSocket(); err == nil {
		t.Error("DefaultSocket without XDG_RUNTIME_DIR returned no error")
	}
}

func TestErrorTextHasCodeAndMessage(t *testing.T) {
	err := &Error{Status: 403, Code: "scope", Message: "outside"}
	if err.Error() != "scope: outside" {
		t.Errorf("Error() = %q", err.Error())
	}
}
