package rpc

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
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

// seen is what a recording daemon got: one entry per request, in order.
type seen struct {
	mu        sync.Mutex
	requests  []string // method and path
	bodies    []string
	protocols []string
}

// recording runs a daemon that records every request and answers it with the text for its path; a
// path without one is an unexpected request.
func recording(t *testing.T, answers map[string]string) (*Client, *seen) {
	t.Helper()

	got := &seen{}

	return serve(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)

		got.mu.Lock()
		got.requests = append(got.requests, r.Method+" "+r.URL.Path)
		got.bodies = append(got.bodies, string(body))
		got.protocols = append(got.protocols, r.Header.Get(api.HeaderProtocol))
		got.mu.Unlock()

		answer, ok := answers[r.URL.Path]
		if !ok {
			http.Error(w, "unexpected request", http.StatusTeapot)

			return
		}

		_, _ = w.Write([]byte(answer))
	}), got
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

// The hint must also find the log with a volatile journal, where `journalctl --user` has no files.
func TestADaemonThatDiesDuringACallNamesTheJournal(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "s.sock")

	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		if conn, err := ln.Accept(); err == nil {
			_, _ = conn.Read(make([]byte, 1))
			_ = conn.Close()
		}
	}()

	if _, err := New(socket).Health(context.Background()); err == nil || !strings.Contains(err.Error(), "journalctl --user-unit aidevassist`") {
		t.Fatalf("Health = %v, want the journal hint", err)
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

func TestDelegateMethodsSendScopeAndInput(t *testing.T) {
	c, got := recording(t, map[string]string{
		"/v1/delegate/gate":   `{"verdict":"accept","p":0.9,"model":"m"}`,
		"/v1/delegate/rank":   `{"items":[{"index":1,"score":2,"confidence":0.5}],"levels":5,"model":"m"}`,
		"/v1/delegate/judge":  `{"score":1,"confidence":0.5,"level":"mid","model":"m"}`,
		"/v1/delegate/size":   `{"size":"M","p":0.75,"confident":true,"probabilities":{"S":0,"M":0.75,"L":0.25,"XL":0},"scale":"task","model":"m","truncated":false}`,
		"/v1/delegate/triage": `{"git":{"clean":true,"branch":"b","head":"abc"},"findings":[{"index":0,"where":"near"}]}`,
		"/v1/decide":          `{"model":"m","type":"noul","noul":0.7}`,
	})

	ctx := context.Background()
	scope := api.Scope{ProjectDir: "/r"}

	gate, err := c.Gate(ctx, api.DelegateRequest[api.GateInput]{Scope: scope, Input: api.GateInput{Question: "q", Text: "t"}})
	if err != nil || *gate != (api.GateOutput{Verdict: api.VerdictAccept, P: 0.9, Model: "m"}) {
		t.Errorf("Gate = %+v, %v", gate, err)
	}

	rank, err := c.Rank(ctx, api.DelegateRequest[api.RankInput]{Scope: scope, Input: api.RankInput{Criterion: "c", Items: []string{"x"}}})
	if err != nil || rank.Levels != 5 || len(rank.Items) != 1 || rank.Items[0].Index != 1 {
		t.Errorf("Rank = %+v, %v", rank, err)
	}

	judge, err := c.Judge(ctx, api.DelegateRequest[api.JudgeInput]{Scope: scope, Input: api.JudgeInput{Text: "t", Criterion: "c", Rubric: []string{"lo"}}})
	if err != nil || judge.Level != "mid" {
		t.Errorf("Judge = %+v, %v", judge, err)
	}

	size, err := c.Size(ctx, api.DelegateRequest[api.SizeInput]{Scope: scope, Input: api.SizeInput{Task: "t", Subsystems: []string{"cli: flags"}, Scale: "task"}})
	if err != nil || size.Size != "M" || size.P != 0.75 || !size.Confident || len(size.Probabilities) != 4 {
		t.Errorf("Size = %+v, %v", size, err)
	}

	triage, err := c.Triage(ctx, api.DelegateRequest[api.TriageInput]{Scope: scope, Input: api.TriageInput{Base: "main", Findings: []api.TriageFinding{{Source: "s", File: "a.go", Line: 3, Title: "t"}}}})
	if err != nil || triage.Git != (api.TriageGit{Clean: true, Branch: "b", Head: "abc"}) ||
		!slices.Equal(triage.Findings, []api.TriagedFinding{{Index: 0, Where: api.WhereNear}}) {
		t.Errorf("Triage = %+v, %v", triage, err)
	}

	decide, err := c.Decide(ctx, api.DelegateRequest[api.DecideInput]{Scope: scope, Input: api.DecideInput{State: "s", Type: "noul", Instructions: "i"}})
	if err != nil || decide.Noul == nil || *decide.Noul != 0.7 {
		t.Errorf("Decide = %+v, %v", decide, err)
	}

	got.mu.Lock()
	defer got.mu.Unlock()

	wantPaths := []string{"POST /v1/delegate/gate", "POST /v1/delegate/rank", "POST /v1/delegate/judge", "POST /v1/delegate/size", "POST /v1/delegate/triage", "POST /v1/decide"}
	if !slices.Equal(got.requests, wantPaths) {
		t.Errorf("paths = %v, want %v", got.requests, wantPaths)
	}

	wantBodies := []string{
		`{"scope":{"projectDir":"/r"},"input":{"question":"q","text":"t"}}`,
		`{"scope":{"projectDir":"/r"},"input":{"criterion":"c","items":["x"]}}`,
		`{"scope":{"projectDir":"/r"},"input":{"text":"t","criterion":"c","rubric":["lo"]}}`,
		`{"scope":{"projectDir":"/r"},"input":{"task":"t","subsystems":["cli: flags"],"scale":"task"}}`,
		`{"scope":{"projectDir":"/r"},"input":{"base":"main","findings":[{"source":"s","file":"a.go","line":3,"title":"t"}]}}`,
		`{"scope":{"projectDir":"/r"},"input":{"state":"s","type":"noul","instructions":"i"}}`,
	}
	if !slices.Equal(got.bodies, wantBodies) {
		t.Errorf("bodies = %q\nwant %q", got.bodies, wantBodies)
	}
}

func TestDelegateKeepsTheUpstreamCode(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":{"code":"upstream","message":"gate: decision model unavailable (cooling down after an error)"}}`))
	})

	_, err := c.Gate(context.Background(), api.DelegateRequest[api.GateInput]{})

	var rpcErr *Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != api.CodeUpstream || rpcErr.Status != http.StatusBadGateway ||
		rpcErr.Message != "gate: decision model unavailable (cooling down after an error)" {
		t.Errorf("err = %#v, want code upstream with status 502", err)
	}
}

func TestLoopMethodsSendScopeAndInput(t *testing.T) {
	const answer = `{"backend":"claude_p","source":"default","path":"/r/.git/aidevassist/out/x.md","bytes":0}`

	c, got := recording(t, map[string]string{"/v1/delegate/summarize": answer, "/v1/delegate/draft": answer})

	ctx := context.Background()
	scope := api.Scope{ProjectDir: "/r"}

	sum, err := c.Summarize(ctx, api.DelegateRequest[api.LoopInput]{Scope: scope, Input: api.LoopInput{Instructions: "i", Files: []string{"a.go"}}})
	if err != nil || sum.Backend != "claude_p" || sum.Path != "/r/.git/aidevassist/out/x.md" {
		t.Errorf("Summarize = %+v, %v", sum, err)
	}

	draft, err := c.Draft(ctx, api.DelegateRequest[api.LoopInput]{Scope: scope, Input: api.LoopInput{Instructions: "j"}})
	if err != nil || draft.Source != "default" {
		t.Errorf("Draft = %+v, %v", draft, err)
	}

	got.mu.Lock()
	defer got.mu.Unlock()

	if want := []string{"POST /v1/delegate/summarize", "POST /v1/delegate/draft"}; !slices.Equal(got.requests, want) {
		t.Errorf("paths = %v, want %v", got.requests, want)
	}

	wantBodies := []string{
		`{"scope":{"projectDir":"/r"},"input":{"instructions":"i","files":["a.go"]}}`,
		`{"scope":{"projectDir":"/r"},"input":{"instructions":"j"}}`,
	}
	if !slices.Equal(got.bodies, wantBodies) {
		t.Errorf("bodies = %q\nwant %q", got.bodies, wantBodies)
	}
}

func TestRunTaskSendsScopeInputAndProtocol(t *testing.T) {
	c, got := recording(t, map[string]string{
		"/v1/delegate/run_task": `{"backend":"claude_p","source":"default","route":"claude","reason":"subagent","bytes":0}`,
	})

	out, err := c.RunTask(context.Background(), api.DelegateRequest[api.LoopInput]{Scope: api.Scope{ProjectDir: "/r"}, Input: api.LoopInput{Instructions: "add a test", Files: []string{"a.go"}}})
	if err != nil || out.Backend != "claude_p" || out.Route != "claude" || out.Reason != "subagent" || out.Path != "" {
		t.Errorf("RunTask = %+v, %v", out, err)
	}

	got.mu.Lock()
	defer got.mu.Unlock()

	if want := []string{"POST /v1/delegate/run_task"}; !slices.Equal(got.requests, want) {
		t.Errorf("requests = %q, want %q", got.requests, want)
	}

	if want := []string{`{"scope":{"projectDir":"/r"},"input":{"instructions":"add a test","files":["a.go"]}}`}; !slices.Equal(got.bodies, want) {
		t.Errorf("bodies = %q, want %q", got.bodies, want)
	}

	if want := []string{strconv.Itoa(api.Protocol)}; !slices.Equal(got.protocols, want) {
		t.Errorf("protocol headers = %q, want %q", got.protocols, want)
	}
}

func TestRejectedNeedsNoAnswerBody(t *testing.T) {
	var path string

	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		path = r.Method + " " + r.URL.Path

		w.WriteHeader(http.StatusNoContent)
	})

	if err := c.Rejected(context.Background(), api.RejectedCall{Tool: "gate", Error: "e"}); err != nil || path != "POST /v1/debug/rejected" {
		t.Errorf("Rejected = %v on %s", err, path)
	}
}

func TestRejectedReturnsTheDaemonsError(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":"bad_request","message":"m"}}`))
	})

	err := c.Rejected(context.Background(), api.RejectedCall{})

	var rpcErr *Error
	if !errors.As(err, &rpcErr) || rpcErr.Status != http.StatusBadRequest || rpcErr.Code != api.CodeBadRequest {
		t.Errorf("err = %#v, want bad_request with status 400", err)
	}
}
