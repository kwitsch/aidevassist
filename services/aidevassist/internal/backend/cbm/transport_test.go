package cbm

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The test binary doubles as a fake CBM: with CBM_FAKE set it serves MCP on stdio.
func TestMain(m *testing.M) {
	switch os.Getenv("CBM_FAKE") {
	case "1":
		runFake()

		return
	case "slow":
		time.Sleep(400 * time.Millisecond)
		runFake()

		return
	case "hang":
		// A frontend that never answers the handshake.
		time.Sleep(time.Minute)

		return
	}

	os.Exit(m.Run())
}

type echoArgs struct {
	Name string `json:"name,omitempty"`
}

func runFake() {
	srv := mcp.NewServer(&mcp.Implementation{Name: "fake-cbm", Version: "0"}, nil)

	mcp.AddTool(srv, &mcp.Tool{Name: "whoami"}, func(_ context.Context, _ *mcp.CallToolRequest, a echoArgs) (*mcp.CallToolResult, any, error) {
		cwd, _ := os.Getwd()
		b, _ := json.Marshal(map[string]any{"cwd": cwd, "pid": os.Getpid(), "name": a.Name})

		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}, nil, nil
	})
	mcp.AddTool(srv, &mcp.Tool{Name: "fail"}, func(context.Context, *mcp.CallToolRequest, echoArgs) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "tool broke"}}}, nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{Name: "failjson"}, func(context.Context, *mcp.CallToolRequest, echoArgs) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: `{"error":"project not found or not indexed"}`}}}, nil, nil
	})

	mcp.AddTool(srv, &mcp.Tool{Name: "get_code_snippet"}, func(context.Context, *mcp.CallToolRequest, echoArgs) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "symbol not found. Use search_graph first"}}}, nil, nil
	})

	// garbage breaks the protocol; the process then outlives its session.
	var lingers atomic.Bool

	mcp.AddTool(srv, &mcp.Tool{Name: "garbage"}, func(context.Context, *mcp.CallToolRequest, echoArgs) (*mcp.CallToolResult, any, error) {
		lingers.Store(true)

		_, _ = os.Stdout.WriteString("this line is no JSON\n")

		return &mcp.CallToolResult{}, nil, nil
	})

	_ = srv.Run(context.Background(), &mcp.StdioTransport{})

	if lingers.Load() {
		time.Sleep(time.Minute)
	}
}

func fakeEnv(t *testing.T) {
	t.Helper()
	t.Setenv("CBM_FAKE", "1")
}

func newFrontends(t *testing.T, idle time.Duration) *Frontends {
	t.Helper()
	fakeEnv(t)

	f := &Frontends{Bin: os.Args[0], IdleShutdown: idle, StopGrace: time.Second}
	t.Cleanup(f.Close)

	return f
}

func whoami(t *testing.T, c Caller) (cwd string, pid int) {
	t.Helper()

	raw, err := c.Call(context.Background(), "whoami", map[string]any{"name": "x"})
	if err != nil {
		t.Fatal(err)
	}

	var out struct {
		Cwd string `json:"cwd"`
		Pid int    `json:"pid"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}

	return out.Cwd, out.Pid
}

func TestFrontendRunsInRootAndIsSharedPerRoot(t *testing.T) {
	f := newFrontends(t, time.Minute)
	a, b := t.TempDir(), t.TempDir()

	ca, rel1, err := f.Open(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}

	cwd, pid1 := whoami(t, ca)
	if resolved, _ := filepath.EvalSymlinks(a); cwd != resolved && cwd != a {
		t.Fatalf("cwd = %q, want %q", cwd, a)
	}

	ca2, rel2, err := f.Open(context.Background(), a)
	if err != nil {
		t.Fatal(err)
	}

	if _, pid2 := whoami(t, ca2); pid2 != pid1 {
		t.Fatalf("same root got two processes: %d, %d", pid1, pid2)
	}

	cb, rel3, err := f.Open(context.Background(), b)
	if err != nil {
		t.Fatal(err)
	}

	if _, pidB := whoami(t, cb); pidB == pid1 {
		t.Fatal("different roots must not share a process")
	}

	if f.Count() != 2 {
		t.Fatalf("Count = %d, want 2", f.Count())
	}

	rel1()
	rel2()
	rel3()
}

func TestFrontendToolErrorBecomesError(t *testing.T) {
	f := newFrontends(t, time.Minute)

	c, rel, err := f.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer rel()

	if _, err := c.Call(context.Background(), "fail", nil); err == nil || !strings.Contains(err.Error(), "tool broke") {
		t.Fatalf("err = %v, want the tool's message", err)
	}
}

// The real CBM reports "project not found" as an error result with a JSON payload; the service needs
// the payload to tell a missing index from a broken tool.
func TestFrontendKeepsJSONPayloadOfAnErrorResult(t *testing.T) {
	f := newFrontends(t, time.Minute)

	c, rel, err := f.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer rel()

	raw, err := c.Call(context.Background(), "failjson", nil)
	if err != nil || !strings.Contains(string(raw), "project not found") {
		t.Fatalf("raw = %s, err = %v; want the JSON payload", raw, err)
	}
}

func TestIdleFrontendIsClosedAndLeasedOneIsKept(t *testing.T) {
	f := newFrontends(t, 100*time.Millisecond)

	c, rel, err := f.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	_, pid := whoami(t, c)

	time.Sleep(300 * time.Millisecond)

	if f.Count() != 1 {
		t.Fatal("a leased frontend must stay open")
	}

	rel()

	deadline := time.Now().Add(3 * time.Second)
	for f.Count() != 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}

	if f.Count() != 0 {
		t.Fatal("idle frontend was not closed")
	}

	waitGone(t, pid)
}

func waitGone(t *testing.T, pid int) {
	t.Helper()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err != nil {
			return
		}

		time.Sleep(20 * time.Millisecond)
	}

	t.Fatalf("process %d still alive", pid)
}

func TestCloseEndsAllFrontendsAndRefusesNewOnes(t *testing.T) {
	f := newFrontends(t, time.Minute)

	c, rel, err := f.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	_, pid := whoami(t, c)

	rel()
	f.Close()
	waitGone(t, pid)

	if f.Count() != 0 {
		t.Fatalf("Count = %d after Close", f.Count())
	}

	if _, _, err := f.Open(context.Background(), t.TempDir()); err == nil {
		t.Fatal("Open after Close must fail")
	}
}

func TestFrontendRestartsAfterItsProcessDied(t *testing.T) {
	f := newFrontends(t, time.Minute)
	root := t.TempDir()

	c, rel, err := f.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}

	_, pid := whoami(t, c)
	rel()

	_ = syscall.Kill(pid, syscall.SIGKILL)
	waitGone(t, pid)

	var pid2 int

	for range 50 {
		c2, rel2, err := f.Open(context.Background(), root)
		if err == nil {
			if raw, cerr := c2.Call(context.Background(), "whoami", nil); cerr == nil {
				var o struct{ Pid int }
				_ = json.Unmarshal(raw, &o)
				pid2 = o.Pid
			}

			rel2()

			if pid2 != 0 {
				break
			}
		}

		time.Sleep(50 * time.Millisecond)
	}

	if pid2 == 0 || pid2 == pid {
		t.Fatalf("no new process after the old one died: %d -> %d", pid, pid2)
	}
}

func TestOpenReportsMissingBinary(t *testing.T) {
	f := &Frontends{Bin: "/nonexistent/cbm"}
	defer f.Close()

	if _, _, err := f.Open(context.Background(), t.TempDir()); err == nil {
		t.Fatal("want an error")
	}
}

func TestCLICallerRunsToolAndReturnsPayload(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "cbm")
	script := "#!/bin/sh\necho \"$@\" > " + filepath.Join(dir, "args") + "\necho '{\"ok\":true}'\n"

	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	raw, err := (&CLI{Bin: bin}).Call(context.Background(), "index_status", map[string]any{"project": "p"})
	if err != nil || strings.TrimSpace(string(raw)) != `{"ok":true}` {
		t.Fatalf("raw = %s, err = %v", raw, err)
	}

	args, _ := os.ReadFile(filepath.Join(dir, "args"))
	if got := strings.TrimSpace(string(args)); got != `cli --quiet index_status {"project":"p"}` {
		t.Fatalf("args = %q", got)
	}
}

func TestCLICallerKeepsToolErrorPayloadOfFailingExit(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "cbm")

	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho '{\"error\":\"project not found or not indexed\"}'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	raw, err := (&CLI{Bin: bin}).Call(context.Background(), "index_status", nil)
	if err != nil || !strings.Contains(string(raw), "project not found") {
		t.Fatalf("raw = %s, err = %v; a JSON error payload must reach the service", raw, err)
	}
}

// The real CBM prints the JSON error of a failing tool on stderr.
func TestCLICallerKeepsToolErrorPayloadFromStderr(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "cbm")

	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho '{\"error\":\"function not found\"}' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	raw, err := (&CLI{Bin: bin}).Call(context.Background(), "trace_path", nil)
	if err != nil || !strings.Contains(string(raw), "function not found") {
		t.Fatalf("raw = %s, err = %v; the stderr JSON payload must reach the service", raw, err)
	}
}

func TestCLICallerReportsPlainFailure(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "cbm")

	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho oops >&2\nexit 2\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	if _, err := (&CLI{Bin: bin}).Call(context.Background(), "x", nil); err == nil || !strings.Contains(err.Error(), "oops") {
		t.Fatalf("err = %v, want stderr in it", err)
	}
}

// CBM 0.13 reports an unknown symbol of get_code_snippet as plain text, through both transports.
func TestPlainTextToolErrorReachesTheServiceForBothTransports(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "cbm")

	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho 'symbol not found. Use search_graph first' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	front, rel, err := newFrontends(t, time.Minute).Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer rel()

	for name, c := range map[string]Caller{"mcp": front, "cli": &CLI{Bin: bin}} {
		if err := (&Service{}).call(context.Background(), c, "get_code_snippet", nil, nil); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: err = %v, want ErrNotFound", name, err)
		}
	}
}

// A descendant of the tool that keeps the pipes open must not hold the call back.
func TestCLICallerDoesNotWaitForDescendantsThatKeepThePipes(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "cbm")

	if err := os.WriteFile(bin, []byte("#!/bin/sh\nsleep 6 &\necho '{\"ok\":true}'\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	type answer struct {
		raw json.RawMessage
		err error
	}

	done := make(chan answer, 1)

	go func() {
		raw, err := (&CLI{Bin: bin}).Call(context.Background(), "index_status", nil)
		done <- answer{raw, err}
	}()

	select {
	case a := <-done:
		if a.err != nil || string(a.raw) != `{"ok":true}` {
			t.Errorf("raw = %s, err = %v; want the answer of the tool that exited cleanly", a.raw, a.err)
		}
	case <-time.After(4 * time.Second):
		t.Error("the call waited for a descendant of the tool")
	}
}

// The status and the other roots must not wait for a frontend that is starting, and a call waiting
// for that start gives up with its own context.
func TestStartingFrontendBlocksNeitherTheStatusNorWaiters(t *testing.T) {
	t.Setenv("CBM_FAKE", "hang")

	f := &Frontends{Bin: os.Args[0], StopGrace: time.Second}
	t.Cleanup(f.Close)

	root := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)

	defer cancel()

	starter := make(chan error, 1)

	go func() {
		_, _, err := f.Open(ctx, root)
		starter <- err
	}()

	within := func(what string, fn func()) {
		t.Helper()

		done := make(chan struct{})

		go func() { fn(); close(done) }()

		select {
		case <-done:
		case <-time.After(time.Second):
			t.Errorf("%s waited for the start of a frontend", what)
		}
	}

	// Count names the starting frontend, so that the daemon does not exit under it.
	for deadline := time.Now().Add(time.Second); f.Count() != 1 && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}

	within("Count", func() {
		if got := f.Count(); got != 1 {
			t.Errorf("Count = %d, want the starting frontend", got)
		}
	})
	within("Snapshot", func() {
		if got := f.Snapshot(); len(got) != 0 {
			t.Errorf("Snapshot = %+v, want no frontend that has no process yet", got)
		}
	})
	within("a second Open", func() {
		short, stop := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer stop()

		if _, _, err := f.Open(short, root); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("waiting Open: err = %v, want its own deadline", err)
		}
	})

	if err := <-starter; err == nil {
		t.Error("the handshake with a silent frontend must fail")
	}

	if f.Count() != 0 {
		t.Errorf("Count = %d after the failed start", f.Count())
	}
}

func TestConcurrentOpensShareOneFrontend(t *testing.T) {
	f := newFrontends(t, time.Minute)
	root := t.TempDir()
	pids := make(chan int, 6)

	for range cap(pids) {
		go func() {
			var who struct{ Pid int }

			c, rel, err := f.Open(context.Background(), root)
			if err == nil {
				defer rel()

				var raw json.RawMessage
				if raw, err = c.Call(context.Background(), "whoami", nil); err == nil {
					err = json.Unmarshal(raw, &who)
				}
			}

			if err != nil {
				t.Error(err)
			}

			pids <- who.Pid
		}()
	}

	first := <-pids
	for range cap(pids) - 1 {
		if pid := <-pids; pid != first {
			t.Errorf("pids %d and %d, want one frontend", first, pid)
		}
	}

	if f.Count() != 1 {
		t.Errorf("Count = %d, want 1", f.Count())
	}
}

// The start runs with the context of the call that began it; a call that waited for it must not fail
// with that context.
func TestWaiterStartsTheFrontendItselfWhenTheStarterGaveUp(t *testing.T) {
	t.Setenv("CBM_FAKE", "slow")

	f := &Frontends{Bin: os.Args[0], StopGrace: time.Second}
	t.Cleanup(f.Close)

	root := t.TempDir()
	short, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)

	defer cancel()

	starter := make(chan error, 1)

	go func() {
		_, _, err := f.Open(short, root)
		starter <- err
	}()

	for deadline := time.Now().Add(time.Second); f.Count() != 1 && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}

	c, rel, err := f.Open(context.Background(), root)
	if err != nil {
		t.Fatalf("waiting Open: %v", err)
	}
	defer rel()

	whoami(t, c)

	if err := <-starter; err == nil {
		t.Error("the starter's deadline is shorter than the start")
	}
}

// A line on stdout that is no JSON ends the MCP session; the process goes on and answers nobody.
func TestFrontendWhoseSessionEndedIsStoppedAndReplaced(t *testing.T) {
	f := newFrontends(t, time.Minute)
	root := t.TempDir()

	c, rel, err := f.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}

	_, pid := whoami(t, c)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_, _ = c.Call(ctx, "garbage", nil)

	cancel()
	rel()

	waitGone(t, pid)

	c2, rel2, err := f.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	defer rel2()

	if _, pid2 := whoami(t, c2); pid2 == pid {
		t.Fatalf("the frontend %d with the ended session was handed out again", pid)
	}

	if f.Count() != 1 {
		t.Errorf("Count = %d, want the new frontend only", f.Count())
	}
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()

	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.email=t@t", "-c", "user.name=t", "-c", "commit.gpgsign=false"}, args...)...)

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestGitStampTracksHeadAndDirtyFiles(t *testing.T) {
	dir := t.TempDir()
	git(t, dir, "init", "-q")

	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "one")

	g := GitStamper{Bin: "git"}

	clean, err := g.Stamp(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}

	again, _ := g.Stamp(context.Background(), dir)
	if clean.Key != again.Key {
		t.Fatal("an unchanged tree must keep its key")
	}

	if clean.Newest.IsZero() {
		t.Fatal("Newest must be the HEAD commit time")
	}

	future := time.Now().Add(time.Hour).Truncate(time.Second)
	if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n// edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.Chtimes(filepath.Join(dir, "a.go"), future, future); err != nil {
		t.Fatal(err)
	}

	dirty, err := g.Stamp(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}

	if dirty.Key == clean.Key {
		t.Fatal("a modified file must change the key")
	}

	if !dirty.Newest.Equal(future) {
		t.Fatalf("Newest = %v, want the modified file's mtime %v", dirty.Newest, future)
	}

	if err := os.WriteFile(filepath.Join(dir, "new.go"), []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	untracked, _ := g.Stamp(context.Background(), dir)
	if untracked.Key == dirty.Key {
		t.Fatal("an untracked file must change the key")
	}
}

func TestGitStampOutsideARepositoryStillWorks(t *testing.T) {
	st, err := (GitStamper{Bin: "git"}).Stamp(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("a root without git is not an error: %v", err)
	}

	if st.Key == "" {
		t.Fatal("key must not be empty")
	}
}

func TestFrontendsToolsListsAndClosesTheFrontend(t *testing.T) {
	f := newFrontends(t, time.Minute)

	tools, err := f.Tools(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	if len(tools) == 0 || !slices.IsSorted(tools) {
		t.Errorf("tools = %v", tools)
	}

	if f.Count() != 0 {
		t.Error("Tools must not leave a frontend running")
	}
}
