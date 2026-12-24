package daemon

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/sched"
)

func TestSessionKey(t *testing.T) {
	a, b := &net.UnixConn{}, &net.UnixConn{}
	onA, onB := tagConn(context.Background(), a), tagConn(context.Background(), b)

	same := []struct {
		name       string
		one, other any
	}{
		{"one session id over two connections", sessionKey(onA, api.Scope{SessionID: "s", PID: 1}), sessionKey(onB, api.Scope{SessionID: "s", PID: 2})},
		{"one process without a session id over two connections", sessionKey(onA, api.Scope{PID: 7}), sessionKey(onB, api.Scope{PID: 7})},
		{"one connection without any identity", sessionKey(onA, api.Scope{}), sessionKey(onA, api.Scope{})},
	}
	for _, tc := range same {
		if tc.one != tc.other {
			t.Errorf("%s: keys %#v and %#v differ", tc.name, tc.one, tc.other)
		}
	}

	differ := []struct {
		name       string
		one, other any
	}{
		{"two session ids on one connection", sessionKey(onA, api.Scope{SessionID: "s"}), sessionKey(onA, api.Scope{SessionID: "t"})},
		{"two processes on one connection", sessionKey(onA, api.Scope{PID: 7}), sessionKey(onA, api.Scope{PID: 8})},
		{"two connections without any identity", sessionKey(onA, api.Scope{}), sessionKey(onB, api.Scope{})},
		{"a session id that reads like a process id", sessionKey(onA, api.Scope{SessionID: "7"}), sessionKey(onA, api.Scope{PID: 7})},
	}
	for _, tc := range differ {
		if tc.one == tc.other {
			t.Errorf("%s: both have the key %#v", tc.name, tc.one)
		}
	}
}

// The wrapper opens one connection per concurrent request (the test client opens one per request
// too), so the call slots of a session must not hang on the connection.
func TestCallSlotsAreSharedByTheSessionOverConnections(t *testing.T) {
	entered, release := make(chan struct{}, 8), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		entered <- struct{}{}

		<-release

		_ = json.NewEncoder(w).Encode(map[string]any{"model": "fake", "answers": map[string]any{"q0": map[string]any{"type": "noul", "noul": 0.9}}})
	}))
	t.Cleanup(srv.Close)
	// A failed test leaves calls in the endpoint; they end before the server closes.
	t.Cleanup(func() { close(release) })

	in := start(t, d1Config(srv.URL)+"\n[explore.limits]\ncalls_per_conn = 1\n")
	repo := repoWithCommit(t)

	var wg sync.WaitGroup

	ask := func(scope api.Scope, text string) {
		wg.Go(func() {
			var out api.GateOutput

			scope.ProjectDir = repo
			if code := in.post(t, "/v1/delegate/gate", api.DelegateRequest[api.GateInput]{Scope: scope, Input: gateWith(text)}, &out); code != http.StatusOK {
				t.Errorf("%s: status %d", text, code)
			}
		})
	}

	waitEntered := func(what string) {
		t.Helper()

		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s did not reach the decision endpoint", what)
		}
	}

	for _, tc := range []struct {
		name          string
		first, second api.Scope
		other         api.Scope
	}{
		{"session id", api.Scope{SessionID: "a", PID: 1}, api.Scope{SessionID: "a", PID: 2}, api.Scope{SessionID: "b", PID: 1}},
		{"process id", api.Scope{PID: 11}, api.Scope{PID: 11}, api.Scope{PID: 12}},
	} {
		ask(tc.first, tc.name+" first")
		waitEntered("the first call")

		ask(tc.second, tc.name+" second")

		select {
		case <-entered:
			t.Errorf("%s: two calls of one session ran at once with one call slot", tc.name)
		case <-time.After(200 * time.Millisecond):
		}

		// Another session is not held up.
		ask(tc.other, tc.name+" other")
		waitEntered("the call of another session")

		release <- struct{}{}
		release <- struct{}{}

		waitEntered("the waiting call")

		release <- struct{}{}

		wg.Wait()
	}
}

func TestAcquireLensChargesTheWaitToTheTimeout(t *testing.T) {
	g := sched.New(1)
	hold, _ := g.Acquire(context.Background(), "x")

	go func() {
		time.Sleep(80 * time.Millisecond)
		hold()
	}()

	rel, waited, left, err := acquireLens(context.Background(), g, "a", time.Second)
	if err != nil {
		t.Fatal(err)
	}

	defer rel()

	if waited < 60*time.Millisecond || left > time.Second-waited+5*time.Millisecond || left <= 0 {
		t.Errorf("waited %v, left %v: the wait must come off the lens timeout", waited, left)
	}
}

func TestAcquireLensGivesUpAtTheTimeout(t *testing.T) {
	g := sched.New(1)
	hold, _ := g.Acquire(context.Background(), "x")

	defer hold()

	start := time.Now()
	_, waited, _, err := acquireLens(context.Background(), g, "a", 50*time.Millisecond)

	if err == nil || time.Since(start) > time.Second || waited < 40*time.Millisecond {
		t.Errorf("err %v after %v (waited %v), want a timeout near 50 ms", err, time.Since(start), waited)
	}
}
