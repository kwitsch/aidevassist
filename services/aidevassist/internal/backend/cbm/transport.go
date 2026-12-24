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

// toolError is what a tool reports as its error in plain text, not as a JSON payload. The service
// classifies the text like the `error` field of a payload.
type toolError string

func (e toolError) Error() string { return string(e) }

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
	// A descendant that keeps the pipes open must not hold Run back once the tool has exited.
	cmd.WaitDelay = time.Second

	// exec.ErrWaitDelay means just that: the tool exited cleanly and its answer is complete.
	if err := cmd.Run(); err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		// A failing tool prints its error as JSON, on stdout or stderr; the service classifies it.
		for _, buf := range []*bytes.Buffer{&stdout, &stderr} {
			if out := bytes.TrimSpace(buf.Bytes()); len(out) > 0 && out[0] == '{' && json.Valid(out) {
				return out, nil
			}
		}

		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		msg := strings.TrimSpace(stderr.String())
		if _, exited := errors.AsType[*exec.ExitError](err); exited && msg != "" {
			return nil, toolError(fmt.Sprintf("%v: %s", err, msg))
		}

		return nil, fmt.Errorf("%w: %s", err, msg)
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
	root string
	// ready is closed when the start has finished. Until then the frontend is a placeholder in byRoot,
	// so that the start runs outside the lock. cmd, session, exited and ended are written before ready
	// is closed and read only after it; a start that failed has taken the frontend out of byRoot.
	ready   chan struct{}
	cmd     *exec.Cmd
	session *mcp.ClientSession
	exited  chan struct{}
	// ended is closed when the MCP session is over, which the process can outlive.
	ended    chan struct{}
	stopOnce sync.Once
	leases   int
	last     time.Time
	timer    *time.Timer
}

// Open returns a Caller backed by the frontend of root, starting it if needed. A call that finds the
// frontend starting waits for it, as long as its ctx allows.
func (f *Frontends) Open(ctx context.Context, root string) (Caller, func(), error) {
	for {
		f.mu.Lock()

		if f.closed {
			f.mu.Unlock()

			return nil, nil, ErrClosed
		}

		fe := f.byRoot[root]

		switch {
		case fe == nil:
			// The lease is taken with the placeholder: nothing may clear the frontend away before the
			// call that starts it has used it.
			fe = &frontend{root: root, ready: make(chan struct{}), leases: 1, last: time.Now()}

			if f.byRoot == nil {
				f.byRoot = map[string]*frontend{}
			}

			f.byRoot[root] = fe
			f.mu.Unlock()

			if err := f.launch(ctx, fe); err != nil {
				return nil, nil, err
			}

			return sessionCaller{fe.session}, func() { f.release(fe) }, nil
		case !fe.started():
			f.mu.Unlock()

			// Look again afterwards: a start that failed did so with the context of another call.
			select {
			case <-fe.ready:
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			}
		case fe.isDead():
			// Replaced on the next round. Its process is gone, or the watcher of its session stops it.
			delete(f.byRoot, root)
			f.mu.Unlock()
		default:
			fe.leases++

			if fe.timer != nil {
				fe.timer.Stop()
			}

			f.mu.Unlock()

			return sessionCaller{fe.session}, func() { f.release(fe) }, nil
		}
	}
}

// launch starts the placeholder fe outside the lock and closes fe.ready. A frontend that failed to
// start, or that started into a closed set, leaves byRoot.
func (f *Frontends) launch(ctx context.Context, fe *frontend) error {
	err := f.start(ctx, fe)

	f.mu.Lock()

	if err == nil && f.closed {
		err = ErrClosed
	}

	if err != nil && f.byRoot[fe.root] == fe {
		delete(f.byRoot, fe.root)
	}

	f.mu.Unlock()

	// Closed after a failed frontend has left byRoot: one that is found there started is usable.
	close(fe.ready)

	if errors.Is(err, ErrClosed) {
		f.stop(fe)
	}

	return err
}

func (fe *frontend) started() bool {
	select {
	case <-fe.ready:
		return true
	default:
		return false
	}
}

// isDead reports whether a started frontend can no longer answer: its process or its session ended.
func (fe *frontend) isDead() bool {
	select {
	case <-fe.exited:
		return true
	case <-fe.ended:
		return true
	default:
		return false
	}
}

// start runs the process of fe and connects to it. On an error no process is left.
func (f *Frontends) start(ctx context.Context, fe *frontend) error {
	cmd := proc.Command(ctx, f.Bin)
	cmd.Dir = fe.root

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}

	if err := proc.Start(cmd); err != nil {
		return fmt.Errorf("start %s: %w", f.Bin, err)
	}

	fe.cmd, fe.exited, fe.ended = cmd, make(chan struct{}), make(chan struct{})

	go func() { _ = cmd.Wait(); close(fe.exited) }()

	client := mcp.NewClient(&mcp.Implementation{Name: "aidevassist", Version: "0"}, nil)

	session, err := client.Connect(ctx, &mcp.IOTransport{Reader: stdout, Writer: stdin}, nil)
	if err != nil {
		f.stop(fe)

		return fmt.Errorf("handshake with %s: %w", f.Bin, err)
	}

	fe.session = session

	// A session can end while its process lives, on a line that is no JSON for example. Such a process
	// answers nobody, so it is stopped at once and not handed out again.
	go func() {
		_ = session.Wait()
		close(fe.ended)
		f.stop(fe)
	}()

	return nil
}

// stop ends the session and the process of a started frontend. It runs once; later calls wait for it.
func (f *Frontends) stop(fe *frontend) {
	fe.stopOnce.Do(func() {
		if fe.session != nil {
			_ = fe.session.Close()
		}

		grace := f.StopGrace
		if grace <= 0 {
			grace = time.Second
		}

		proc.KillGroup(fe.cmd, fe.exited, grace)
	})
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

// Count is the number of frontends that are live or starting.
func (f *Frontends) Count() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	n := 0

	for _, fe := range f.byRoot {
		if !fe.started() || !fe.isDead() {
			n++
		}
	}

	return n
}

// Snapshot lists the live frontends ordered by root; one that is starting has no process to name yet.
func (f *Frontends) Snapshot() []Info {
	f.mu.Lock()
	defer f.mu.Unlock()

	var out []Info

	for _, fe := range f.byRoot {
		if fe.started() && !fe.isDead() {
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

		wg.Go(func() {
			// A start in progress is waited for; launch refuses it and tells whether there is a process.
			<-fe.ready

			if fe.cmd != nil {
				f.stop(fe)
			}
		})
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

		return nil, toolError(strings.TrimSpace(text.String()))
	}

	return json.RawMessage(text.String()), nil
}

// RequiredTools are the CBM tools the adapter calls; a binary without them breaks the graph lenses.
var RequiredTools = []string{"index_status", "index_repository", "trace_path", "get_code_snippet"}

// Tools starts a frontend in root, lists the tools it offers and closes it again.
func (f *Frontends) Tools(ctx context.Context, root string) ([]string, error) {
	fe := &frontend{root: root}
	if err := f.start(ctx, fe); err != nil {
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
