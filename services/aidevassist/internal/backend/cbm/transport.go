package cbm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/proc"
)

// ErrClosed is returned by Open after Close.
var ErrClosed = errors.New("cbm frontends are closed")

// CLI runs one tool per call through `codebase-memory-mcp cli`. It needs no long-lived process,
// at the price of a start per call.
type CLI struct{ Bin string }

// Call implements Caller.
func (c *CLI) Call(ctx context.Context, tool string, args map[string]any) (json.RawMessage, error) {
	payload, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}

	if args == nil {
		payload = []byte("{}")
	}

	var stdout, stderr bytes.Buffer

	cmd := exec.CommandContext(ctx, c.Bin, "cli", "--quiet", tool, string(payload))
	cmd.Stdout, cmd.Stderr = &stdout, &stderr

	if err := cmd.Run(); err != nil {
		// A failing tool prints its error as JSON, on stdout or stderr; the service classifies it.
		for _, buf := range []*bytes.Buffer{&stdout, &stderr} {
			if out := bytes.TrimSpace(buf.Bytes()); len(out) > 0 && out[0] == '{' && json.Valid(out) {
				return out, nil
			}
		}

		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}

	return bytes.TrimSpace(stdout.Bytes()), nil
}

// Info describes one running frontend, for the status.
type Info struct {
	Root    string
	PID     int
	Leases  int
	LastUse time.Time
}

// Frontends keeps one CBM MCP server process per root, started on first use and closed when it has
// been unused for IdleShutdown. Each process runs with the root as its working directory.
type Frontends struct {
	Bin string
	// IdleShutdown closes a frontend that nobody holds for this long; zero keeps them until Close.
	IdleShutdown time.Duration
	// StopGrace is how long a closing frontend gets before it is killed; zero means one second.
	StopGrace time.Duration

	mu     sync.Mutex
	byRoot map[string]*frontend
	closed bool
}

type frontend struct {
	root    string
	cmd     *exec.Cmd
	session *mcp.ClientSession
	exited  chan struct{}
	leases  int
	last    time.Time
	timer   *time.Timer
}

// Open returns a Caller backed by the frontend of root, starting it if needed.
func (f *Frontends) Open(ctx context.Context, root string) (Caller, func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.closed {
		return nil, nil, ErrClosed
	}

	fe := f.byRoot[root]
	if fe != nil && fe.isDead() {
		delete(f.byRoot, root)

		fe = nil
	}

	if fe == nil {
		var err error
		if fe, err = f.start(ctx, root); err != nil {
			return nil, nil, err
		}

		if f.byRoot == nil {
			f.byRoot = map[string]*frontend{}
		}

		f.byRoot[root] = fe
	}

	fe.leases++

	if fe.timer != nil {
		fe.timer.Stop()
	}

	return sessionCaller{fe.session}, func() { f.release(fe) }, nil
}

func (fe *frontend) isDead() bool {
	select {
	case <-fe.exited:
		return true
	default:
		return false
	}
}

func (f *Frontends) start(ctx context.Context, root string) (*frontend, error) {
	cmd := exec.Command(f.Bin)
	cmd.Dir = root

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}

	if err := proc.Start(cmd); err != nil {
		return nil, fmt.Errorf("start %s: %w", f.Bin, err)
	}

	fe := &frontend{root: root, cmd: cmd, exited: make(chan struct{}), last: time.Now()}

	go func() { _ = cmd.Wait(); close(fe.exited) }()

	client := mcp.NewClient(&mcp.Implementation{Name: "aidevassist", Version: "0"}, nil)

	session, err := client.Connect(ctx, &mcp.IOTransport{Reader: stdout, Writer: stdin}, nil)
	if err != nil {
		f.stop(fe)

		return nil, fmt.Errorf("handshake with %s: %w", f.Bin, err)
	}

	fe.session = session

	return fe, nil
}

func (f *Frontends) stop(fe *frontend) {
	if fe.session != nil {
		_ = fe.session.Close()
	}

	grace := f.StopGrace
	if grace <= 0 {
		grace = time.Second
	}

	proc.KillGroup(fe.cmd, fe.exited, grace)
}

func (f *Frontends) release(fe *frontend) {
	f.mu.Lock()
	defer f.mu.Unlock()

	fe.leases--
	fe.last = time.Now()

	if fe.leases == 0 && f.IdleShutdown > 0 && !f.closed {
		fe.timer = time.AfterFunc(f.IdleShutdown, func() { f.reap(fe) })
	}
}

func (f *Frontends) reap(fe *frontend) {
	f.mu.Lock()

	if fe.leases > 0 || f.byRoot[fe.root] != fe {
		f.mu.Unlock()

		return
	}

	delete(f.byRoot, fe.root)
	f.mu.Unlock()

	f.stop(fe)
}

// Count is the number of live frontends.
func (f *Frontends) Count() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	n := 0

	for _, fe := range f.byRoot {
		if !fe.isDead() {
			n++
		}
	}

	return n
}

// Snapshot lists the live frontends ordered by root.
func (f *Frontends) Snapshot() []Info {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []Info

	for _, fe := range f.byRoot {
		if !fe.isDead() {
			out = append(out, Info{Root: fe.root, PID: fe.cmd.Process.Pid, Leases: fe.leases, LastUse: fe.last})
		}
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Root < out[j].Root })

	return out
}

// Close ends all frontends and refuses further Open calls.
func (f *Frontends) Close() {
	f.mu.Lock()
	f.closed = true
	all := f.byRoot
	f.byRoot = nil
	f.mu.Unlock()

	var wg sync.WaitGroup

	for _, fe := range all {
		if fe.timer != nil {
			fe.timer.Stop()
		}

		wg.Add(1)

		go func() { defer wg.Done(); f.stop(fe) }()
	}

	wg.Wait()
}

// sessionCaller adapts an MCP client session.
type sessionCaller struct{ s *mcp.ClientSession }

func (c sessionCaller) Call(ctx context.Context, tool string, args map[string]any) (json.RawMessage, error) {
	res, err := c.s.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return nil, err
	}

	var text strings.Builder

	for _, part := range res.Content {
		if t, ok := part.(*mcp.TextContent); ok {
			text.WriteString(t.Text)
		}
	}

	if res.IsError {
		// CBM reports "project not found" and the like as an error result with a JSON payload;
		// the service classifies it.
		if out := strings.TrimSpace(text.String()); strings.HasPrefix(out, "{") && json.Valid([]byte(out)) {
			return json.RawMessage(out), nil
		}

		return nil, errors.New(strings.TrimSpace(text.String()))
	}

	return json.RawMessage(text.String()), nil
}

// RequiredTools are the CBM tools the adapter calls; a binary without them breaks the graph lenses.
var RequiredTools = []string{"index_status", "index_repository", "trace_path", "get_code_snippet"}

// Tools starts a frontend in root, lists the tools it offers and closes it again.
func (f *Frontends) Tools(ctx context.Context, root string) ([]string, error) {
	f.mu.Lock()
	fe, err := f.start(ctx, root)
	f.mu.Unlock()

	if err != nil {
		return nil, err
	}
	defer f.stop(fe)

	var names []string

	for tool, err := range fe.session.Tools(ctx, nil) {
		if err != nil {
			return nil, fmt.Errorf("list tools of %s: %w", f.Bin, err)
		}

		names = append(names, tool.Name)
	}

	sort.Strings(names)

	return names, nil
}
