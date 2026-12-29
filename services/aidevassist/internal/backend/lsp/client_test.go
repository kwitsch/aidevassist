package lsp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp/lsptest"
)

// fakeServer is the scripted language server, built once for all tests of the package.
var fakeServer string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "aidevassist-fakelsp-")
	if err != nil {
		panic(err)
	}

	defer func() { _ = os.RemoveAll(dir) }()

	if fakeServer, err = lsptest.Build(dir); err != nil {
		panic(err)
	}

	m.Run()
}

type logged struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	// Time is when the message arrived, in microseconds of the Unix time.
	Time int64 `json:"time"`
}

func readLog(t *testing.T, path string) []logged {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}

	var out []logged

	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		var l logged
		if json.Unmarshal([]byte(line), &l) == nil {
			out = append(out, l)
		}
	}

	return out
}

func methods(entries []logged) []string {
	var out []string
	for _, e := range entries {
		out = append(out, e.Method)
	}

	return out
}

func count(entries []logged, method string) int {
	n := 0

	for _, e := range entries {
		if e.Method == method {
			n++
		}
	}

	return n
}

// startFake starts the scripted server for a fresh root with one file and returns client, root and log path.
func startFake(t *testing.T, script map[string]any, mutate func(*lsp.Spec)) (*lsp.Client, string, string) {
	t.Helper()

	root := t.TempDir()
	write(t, filepath.Join(root, "a.ts"), "export function é() {}\nconst x = é();\n")

	env, logPath := lsptest.Script(t, script)
	spec := lsp.Spec{Bin: fakeServer, Args: []string{"--stdio"}, Root: root, Env: env, MaxOpenDocs: 8, StopGrace: time.Second}

	if mutate != nil {
		mutate(&spec)
	}

	c, err := lsp.Start(context.Background(), spec)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	t.Cleanup(c.Stop)

	return c, root, logPath
}

func loc(uri string, line, endLine int) map[string]any {
	return map[string]any{"uri": uri, "range": map[string]any{"start": map[string]int{"line": line, "character": 0}, "end": map[string]int{"line": endLine, "character": 1}}}
}

func TestStartHandshakeAndStop(t *testing.T) {
	c, root, logPath := startFake(t, map[string]any{}, nil)

	if c.PID() == 0 {
		t.Error("no pid")
	}

	c.Stop()

	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Done() not closed after Stop")
	}

	log := readLog(t, logPath)
	if got := methods(log); len(got) < 4 || got[0] != "initialize" || got[1] != "initialized" || got[len(got)-2] != "shutdown" || got[len(got)-1] != "exit" {
		t.Errorf("messages = %v, want initialize, initialized, ..., shutdown, exit", got)
	}

	if !strings.Contains(string(log[0].Params), `"workDoneProgress":true`) {
		t.Errorf("initialize params = %s, want the workDoneProgress capability (servers report project loading through it)", log[0].Params)
	}

	if !strings.Contains(string(log[0].Params), "file://"+root) {
		t.Errorf("initialize params = %s, want rootUri of %s", log[0].Params, root)
	}
}

func TestDefinitionOpensTheDocumentAndConvertsPositions(t *testing.T) {
	other := filepath.Join(t.TempDir(), "b.ts")
	write(t, other, "")

	c, dir, logPath := startFake(t, map[string]any{"results": map[string]any{
		"textDocument/definition": []any{loc("file://"+other, 4, 6)},
	}}, nil)

	// "const x = é();" — the é starts at byte 10 and UTF-16 unit 10 on line 1.
	locs, err := c.Definition(context.Background(), lsp.Position{Path: filepath.Join(dir, "a.ts"), Line: 1, Char: 10})
	if err != nil {
		t.Fatal(err)
	}

	if len(locs) != 1 || locs[0].Path != other || locs[0].Line != 4 || locs[0].EndLine != 6 {
		t.Errorf("locations = %+v", locs)
	}

	log := readLog(t, logPath)
	open, def := -1, -1

	for i, e := range log {
		switch e.Method {
		case "textDocument/didOpen":
			open = i
		case "textDocument/definition":
			def = i
		}
	}

	if open < 0 || def < open {
		t.Errorf("messages = %v, want didOpen before definition", methods(log))
	}

	if p := string(log[def].Params); !strings.Contains(p, `"line":1`) || !strings.Contains(p, `"character":10`) {
		t.Errorf("definition params = %s", p)
	}
}

func TestLocationShapes(t *testing.T) {
	x := filepath.Join(t.TempDir(), "x.ts")
	write(t, x, "")

	link := []any{map[string]any{"targetUri": "file://" + x, "targetRange": map[string]any{"start": map[string]int{"line": 2}, "end": map[string]int{"line": 5}}, "targetSelectionRange": map[string]any{"start": map[string]int{"line": 3}, "end": map[string]int{"line": 3}}}}

	for name, result := range map[string]any{"single": loc("file://"+x, 2, 5), "array": []any{loc("file://"+x, 2, 5)}, "links": link, "null": nil, "empty": []any{}} {
		c, dir, _ := startFake(t, map[string]any{"results": map[string]any{"textDocument/references": result}}, nil)

		locs, err := c.References(context.Background(), lsp.Position{Path: filepath.Join(dir, "a.ts")})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		want := 1
		if name == "null" || name == "empty" {
			want = 0
		}

		if len(locs) != want {
			t.Errorf("%s: %d locations, want %d", name, len(locs), want)
		}

		if name == "links" && (locs[0].Line != 3) {
			t.Errorf("link: line %d, want the selection range line 3", locs[0].Line)
		}
	}
}

func TestUnchangedDocumentIsOpenedOnceChangedOneIsSynced(t *testing.T) {
	c, dir, logPath := startFake(t, map[string]any{}, nil)
	path := filepath.Join(dir, "a.ts")
	pos := lsp.Position{Path: path}

	for range 3 {
		if _, err := c.Implementation(context.Background(), pos); err != nil {
			t.Fatal(err)
		}
	}

	if n := count(readLog(t, logPath), "textDocument/didOpen"); n != 1 {
		t.Fatalf("%d didOpen for an unchanged file, want 1", n)
	}

	write(t, path, "// changed and longer\n")

	if _, err := c.Implementation(context.Background(), pos); err != nil {
		t.Fatal(err)
	}

	log := readLog(t, logPath)
	if count(log, "textDocument/didChange") != 1 || count(log, "textDocument/didOpen") != 1 {
		t.Errorf("messages = %v, want one didChange and still one didOpen", methods(log))
	}
}

func TestOpenDocumentsAreCapped(t *testing.T) {
	c, dir, logPath := startFake(t, map[string]any{}, func(s *lsp.Spec) { s.MaxOpenDocs = 2 })

	for _, name := range []string{"1.ts", "2.ts", "3.ts"} {
		path := filepath.Join(dir, name)
		write(t, path, "x\n")

		if _, err := c.Definition(context.Background(), lsp.Position{Path: path}); err != nil {
			t.Fatal(err)
		}
	}

	if c.OpenDocuments() != 2 || count(readLog(t, logPath), "textDocument/didClose") != 1 {
		t.Errorf("%d documents open, %d didClose; want 2 and 1", c.OpenDocuments(), count(readLog(t, logPath), "textDocument/didClose"))
	}
}

func TestMissingFileIsAnError(t *testing.T) {
	c, dir, _ := startFake(t, map[string]any{}, nil)

	if _, err := c.Definition(context.Background(), lsp.Position{Path: filepath.Join(dir, "missing.ts")}); err == nil {
		t.Error("want an error for a file that does not exist")
	}
}

func TestDocumentSymbolsHierarchicalAndFlat(t *testing.T) {
	rng := func(l1, l2 int) map[string]any {
		return map[string]any{"start": map[string]int{"line": l1, "character": 0}, "end": map[string]int{"line": l2, "character": 0}}
	}
	sel := func(l, ch int) map[string]any {
		return map[string]any{"start": map[string]int{"line": l, "character": ch}, "end": map[string]int{"line": l, "character": ch + 1}}
	}

	hier := []any{map[string]any{"name": "Cls", "kind": 5, "range": rng(0, 9), "selectionRange": sel(0, 6), "children": []any{
		map[string]any{"name": "m", "kind": 6, "range": rng(2, 4), "selectionRange": sel(2, 2)},
	}}}

	c, dir, _ := startFake(t, map[string]any{"results": map[string]any{"textDocument/documentSymbol": hier}}, nil)

	syms, err := c.DocumentSymbols(context.Background(), filepath.Join(dir, "a.ts"))
	if err != nil {
		t.Fatal(err)
	}

	if len(syms) != 2 || syms[0].Name != "Cls" || syms[0].Depth != 0 || syms[0].SelChar != 6 || syms[0].EndLine != 9 || syms[1].Name != "m" || syms[1].Depth != 1 || syms[1].SelLine != 2 {
		t.Errorf("hierarchical symbols = %+v", syms)
	}

	flat := []any{map[string]any{"name": "f", "kind": 12, "location": loc("file:///x/a.ts", 3, 5)}}

	c2, dir2, _ := startFake(t, map[string]any{"results": map[string]any{"textDocument/documentSymbol": flat}}, nil)

	syms, err = c2.DocumentSymbols(context.Background(), filepath.Join(dir2, "a.ts"))
	if err != nil || len(syms) != 1 || syms[0].Name != "f" || syms[0].Line != 3 || syms[0].EndLine != 5 {
		t.Errorf("flat symbols = %+v, %v", syms, err)
	}
}

func TestCallHierarchy(t *testing.T) {
	item := map[string]any{"name": "target", "kind": 12, "uri": "file:///r/t.ts", "range": map[string]any{"start": map[string]int{"line": 1}, "end": map[string]int{"line": 2}}, "selectionRange": map[string]any{"start": map[string]int{"line": 1}, "end": map[string]int{"line": 1}}}
	caller := map[string]any{"name": "caller", "kind": 12, "uri": "file:///r/c.ts", "range": map[string]any{"start": map[string]int{"line": 7}, "end": map[string]int{"line": 9}}, "selectionRange": map[string]any{"start": map[string]int{"line": 7}, "end": map[string]int{"line": 7}}}

	c, dir, logPath := startFake(t, map[string]any{"results": map[string]any{
		"textDocument/prepareCallHierarchy": []any{item},
		"callHierarchy/incomingCalls":       []any{map[string]any{"from": caller, "fromRanges": []any{}}},
		"callHierarchy/outgoingCalls":       []any{map[string]any{"to": caller, "fromRanges": []any{}}},
	}}, nil)

	pos := lsp.Position{Path: filepath.Join(dir, "a.ts"), Line: 1}

	in, err := c.Incoming(context.Background(), pos)
	if err != nil || len(in) != 1 || in[0].Name != "caller" || in[0].Path != "/r/c.ts" || in[0].Line != 7 {
		t.Errorf("incoming = %+v, %v", in, err)
	}

	out, err := c.Outgoing(context.Background(), pos)
	if err != nil || len(out) != 1 || out[0].Name != "caller" {
		t.Errorf("outgoing = %+v, %v", out, err)
	}

	// The item from prepareCallHierarchy is passed back to the server untouched.
	for _, e := range readLog(t, logPath) {
		if e.Method == "callHierarchy/incomingCalls" && !strings.Contains(string(e.Params), `"name":"target"`) {
			t.Errorf("incomingCalls params = %s", e.Params)
		}
	}
}

func TestNoCallHierarchyItemMeansNoCalls(t *testing.T) {
	c, dir, _ := startFake(t, map[string]any{}, nil)

	if calls, err := c.Incoming(context.Background(), lsp.Position{Path: filepath.Join(dir, "a.ts")}); err != nil || len(calls) != 0 {
		t.Errorf("calls = %+v, %v", calls, err)
	}
}

func TestStartFailures(t *testing.T) {
	env, _ := lsptest.Script(t, map[string]any{"failInit": true})
	bin := fakeServer

	if _, err := lsp.Start(context.Background(), lsp.Spec{Bin: bin, Root: t.TempDir(), Env: env, StopGrace: time.Second}); err == nil || !strings.Contains(err.Error(), "init failed on purpose") {
		t.Errorf("failing initialize: err = %v", err)
	}

	if _, err := lsp.Start(context.Background(), lsp.Spec{Bin: "/nonexistent/server", Root: t.TempDir()}); err == nil {
		t.Error("want an error for a missing binary")
	}

	slowEnv, _ := lsptest.Script(t, map[string]any{"initDelayMs": 3000})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	started := time.Now()
	if _, err := lsp.Start(ctx, lsp.Spec{Bin: bin, Root: t.TempDir(), Env: slowEnv, StopGrace: time.Second}); err == nil || time.Since(started) > 2500*time.Millisecond {
		t.Errorf("slow start: err = %v after %v, want a timeout error well before the server answers", err, time.Since(started))
	}
}

func TestServerDeathEndsTheClient(t *testing.T) {
	c, dir, _ := startFake(t, map[string]any{"exitAfterInit": true}, nil)

	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Done() not closed after the server died")
	}

	if _, err := c.Definition(context.Background(), lsp.Position{Path: filepath.Join(dir, "a.ts")}); err == nil {
		t.Error("request to a dead server succeeded")
	}
}

func TestStopEndsTheWholeProcessGroup(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	c, _, _ := startFake(t, map[string]any{"childPidFile": pidFile}, nil)

	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("the server did not start its child: %v", err)
	}

	pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	if syscall.Kill(pid, 0) != nil {
		t.Fatal("the child is not running before Stop")
	}

	c.Stop()

	// The grandchild must not survive Stop.
	waitUntil(t, func() bool { return syscall.Kill(pid, 0) != nil })
}

func TestRequestsWaitForTheServerToFinishLoadingAfterAFreshOpen(t *testing.T) {
	c, dir, _ := startFake(t, map[string]any{"progressMs": 600, "results": map[string]any{"textDocument/references": []any{loc("file:///t/x.ts", 1, 1)}}}, nil)
	pos := lsp.Position{Path: filepath.Join(dir, "a.ts")}

	started := time.Now()
	if _, err := c.References(context.Background(), pos); err != nil {
		t.Fatal(err)
	}

	if took := time.Since(started); took < 550*time.Millisecond {
		t.Errorf("first request took %v, want it to wait for the 600 ms of loading", took)
	}

	// The document is open now and the server is idle: no more waiting.
	started = time.Now()
	if _, err := c.References(context.Background(), pos); err != nil || time.Since(started) > 300*time.Millisecond {
		t.Errorf("second request took %v (%v), want no wait", time.Since(started), err)
	}
}

func TestWaitingForLoadingEndsWithTheContext(t *testing.T) {
	c, dir, _ := startFake(t, map[string]any{"progressMs": 5000}, nil)

	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()

	started := time.Now()
	// The request still goes out when the wait is cut short by the deadline; here the deadline also
	// ends the request itself.
	_, _ = c.References(ctx, lsp.Position{Path: filepath.Join(dir, "a.ts")})

	if time.Since(started) > 2*time.Second {
		t.Errorf("took %v, the context deadline was ignored", time.Since(started))
	}
}

func TestStartRunsTheProgramThatTheLocateCommandPrints(t *testing.T) {
	bin := fakeServer
	root := t.TempDir()
	seen := filepath.Join(t.TempDir(), "seen")
	locate := func(script string) lsp.Spec {
		return lsp.Spec{Bin: "sh", Args: []string{"-c", script}, Serve: []string{"--stdio"}, Root: root, StopGrace: time.Second}
	}

	c, err := lsp.Start(context.Background(), locate("echo a notice; { pwd; ls -A; } >'"+seen+"'; echo '"+bin+"'"))
	if err != nil {
		t.Fatal(err)
	}

	defer c.Stop()

	// The server itself is the pool's process, not a wrapper around it.
	cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", c.PID()))
	if err != nil || string(cmdline) != bin+"\x00--stdio\x00" {
		t.Errorf("cmdline = %q, %v", cmdline, err)
	}

	// A repository must not decide where the server comes from, for example with an .npmrc.
	data, err := os.ReadFile(seen)
	if err != nil {
		t.Fatal(err)
	}

	dir, content, _ := strings.Cut(strings.TrimSpace(string(data)), "\n")
	if dir == root || content != "package.json" {
		t.Errorf("the locate command ran in %q with the files %q; want a directory with an empty package.json", dir, content)
	}

	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s is left behind: %v", dir, err)
	}

	for name, tc := range map[string]struct{ script, want string }{
		"no output":     {"true", "printed no absolute path"},
		"relative path": {"echo server", "printed no absolute path"},
		"failure":       {"echo no such package >&2; exit 3", "exit status 3: no such package"},
	} {
		if _, err := lsp.Start(context.Background(), locate(tc.script)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}

func TestStartEndsALocateCommandWithTheContext(t *testing.T) {
	root := t.TempDir()

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	begin := time.Now()

	_, err := lsp.Start(ctx, lsp.Spec{Bin: "sh", Args: []string{"-c", "sleep 60 & echo $! >'" + filepath.Join(root, "pid") + "'; wait"}, Serve: []string{}, Root: root, StopGrace: time.Second})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(begin) > 10*time.Second {
		t.Fatalf("Start = %v after %s, want the deadline", err, time.Since(begin))
	}

	data, err := os.ReadFile(filepath.Join(root, "pid"))
	if err != nil {
		t.Fatal(err)
	}

	pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	waitUntil(t, func() bool { return syscall.Kill(pid, 0) != nil })
}

// The server gets PATH, HOME and the entries of its spec, in this order, and nothing else of the
// caller: another variable could name another npm or Go cache than the daemon's.
func TestServerEnvironmentIsPathHomeAndTheSpecsEntries(t *testing.T) {
	t.Setenv("npm_config_cache", "/elsewhere")

	c, _, _ := startFake(t, map[string]any{}, nil)

	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", c.PID()))
	if err != nil {
		t.Fatal(err)
	}

	got := strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
	if len(got) != 4 || got[0] != "PATH="+os.Getenv("PATH") || got[1] != "HOME="+os.Getenv("HOME") ||
		!strings.HasPrefix(got[2], "FAKE_LSP_SCRIPT=") || !strings.HasPrefix(got[3], "FAKE_LSP_LOG=") {
		t.Errorf("environment = %q, want PATH, HOME and the two entries of the spec", got)
	}
}

func TestOutputReturnsTheLastLine(t *testing.T) {
	t.Setenv("npm_config_cache", "/elsewhere")

	script := `echo a notice; echo "cache=$npm_config_cache extra=$EXTRA files=$(ls -A)"`

	got, err := lsp.Output(context.Background(), lsp.Spec{Bin: "sh", Args: []string{"-c", script}, Env: []string{"EXTRA=x"}})
	if err != nil || got != "cache= extra=x files=package.json" {
		t.Errorf("Output = %q, %v", got, err)
	}
}

// A locate command that is ended with its context gets the default grace to clean up, as a server does.
func TestOutputGivesTheCommandTheDefaultGraceToEnd(t *testing.T) {
	dir := t.TempDir()
	ready, marker := filepath.Join(dir, "ready"), filepath.Join(dir, "cleaned")
	script := "trap 'sleep 0.3; echo yes >" + marker + "; exit 0' TERM; echo yes >" + ready + "; sleep 60 & wait"

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)

	go func() {
		_, err := lsp.Output(ctx, lsp.Spec{Bin: "sh", Args: []string{"-c", script}})
		done <- err
	}()

	// The command is ended once it can tell: its trap is set.
	waitUntil(t, func() bool {
		_, err := os.Stat(ready)

		return err == nil
	})
	cancel()

	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("Output = %v, want the cancellation", err)
	}

	if _, err := os.Stat(marker); err != nil {
		t.Errorf("the command was killed without a grace: %v", err)
	}
}

// A server that no longer reads its input must hold neither a request beyond its context nor Stop.
func TestServerThatStoppedReadingHoldsNeitherRequestsNorStop(t *testing.T) {
	c, root, _ := startFake(t, map[string]any{"stallAfterInit": true}, nil)

	// More than a pipe takes: the message cannot be written while the server does not read.
	big := filepath.Join(root, "big.ts")
	write(t, big, strings.Repeat("export const x = 1;\n", 20000))

	within := func(what string, limit time.Duration, fn func()) {
		t.Helper()

		done := make(chan struct{})

		go func() { fn(); close(done) }()

		select {
		case <-done:
		case <-time.After(limit):
			t.Fatalf("%s is held by a server that does not read", what)
		}
	}

	for _, path := range []string{big, filepath.Join(root, "a.ts")} {
		within("a request", 3*time.Second, func() {
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()

			if _, err := c.DocumentSymbols(ctx, path); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("DocumentSymbols(%s) = %v, want the deadline", filepath.Base(path), err)
			}
		})
	}

	within("Stop", 8*time.Second, c.Stop)

	select {
	case <-c.Done():
	default:
		t.Error("Stop left the server running")
	}
}

func waitUntil(t *testing.T, ok func() bool) {
	t.Helper()

	for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the condition did not come true within 5 s")
		}
	}
}
