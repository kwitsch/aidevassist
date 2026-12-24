package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/proc"
)

const defaultStopGrace = 5 * time.Second

// Spec describes a language server process.
type Spec struct {
	Bin  string
	Args []string
	// Serve, when not nil, makes Bin with Args a locate command: it prints the absolute path of the
	// server program and exits, and the server is that program run with Serve. A launcher such as npx
	// then does not stay in memory next to the server.
	Serve []string
	// Root is the workspace folder and the working directory.
	Root string
	// Env is added to the minimal environment of the process (PATH, HOME).
	Env []string
	// Files lists the project's files the server should hear about when they change, relative to Root
	// (see Watched). Without it the server only learns of changes to the files it is asked about.
	Files func(ctx context.Context) ([]string, error)
	// OpenChanged is for a server without file events: changed files are opened instead.
	OpenChanged bool
	// MaxOpenDocs caps documents opened in the server; the least recently used one is closed.
	MaxOpenDocs int
	// InitOptions go into initializationOptions of the initialize request.
	InitOptions any
	// Label is shown in the pool's snapshot, for example the package it comes from.
	Label string
	// StopGrace is the time between SIGTERM and SIGKILL when stopping. Default 5 s.
	StopGrace time.Duration
}

// Position is a place in a file. Line and Char are 0-based, Char in UTF-16 code units.
type Position struct {
	Path string
	Line int
	Char int
}

// Location is a range in a file, reduced to its lines (0-based).
type Location struct {
	Path    string
	Line    int
	EndLine int
}

// Symbol is an entry of a document outline (all positions 0-based, SelChar in UTF-16 units).
type Symbol struct {
	Name    string
	Kind    int
	Line    int
	EndLine int
	SelLine int
	SelChar int
	Depth   int
}

// Call is one end of a call relation.
type Call struct {
	Name string
	Path string
	Line int
}

type doc struct {
	version int
	mtime   time.Time
	size    int64
	used    time.Time
}

// Client is a running language server.
type Client struct {
	spec   Spec
	cmd    *exec.Cmd
	conn   *Conn
	exited chan struct{}

	mu   sync.Mutex
	docs map[string]*doc

	treeMu sync.Mutex
	tree   tree

	// progress holds the tokens of work the server reports as running (project loading).
	pmu      sync.Mutex
	progress map[string]bool
	opened   time.Time

	stopOnce sync.Once
}

type pipes struct {
	io.Reader
	io.Writer
	closers []io.Closer
}

func (p pipes) Close() error {
	var err error

	for _, c := range p.closers {
		err = errors.Join(err, c.Close())
	}

	return err
}

// Start launches the server and performs the initialize handshake. ctx bounds the locate command and the handshake only;
// the server keeps running after Start returns.
func Start(ctx context.Context, spec Spec) (*Client, error) {
	if spec.StopGrace == 0 {
		spec.StopGrace = defaultStopGrace
	}

	if spec.MaxOpenDocs <= 0 {
		spec.MaxOpenDocs = 64
	}

	// The first state of the files is read before the server reads any, so that no change is missed;
	// it runs next to the locate command, which takes longer.
	first := make(chan tree, 1)

	go func() {
		t := tree{at: time.Now()}

		if spec.Files != nil {
			files, err := spec.scan(ctx)
			if err != nil {
				log.Printf("language server for %s: list files: %v", spec.Root, err)
			}

			t.files = files
		}

		first <- t
	}()

	if spec.Serve != nil {
		path, err := locate(ctx, spec)
		if err != nil {
			return nil, err
		}

		spec.Bin, spec.Args = path, spec.Serve
	}

	// The process must outlive the caller's context: Stop ends it.
	cmd := proc.Command(ctx, spec.Bin, spec.Args...)
	cmd.Dir = spec.Root
	// proc.Env: PATH and HOME of this process, then the spec's entries. The daemon, `aidevassist lsp
	// warm` and `aidevassist doctor` all build it this way, so that they work on the same npm and Go caches.
	cmd.Env = proc.Env(spec.Env...)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}

	if err := proc.Start(cmd); err != nil {
		return nil, fmt.Errorf("start %s: %w", spec.Bin, err)
	}

	c := &Client{spec: spec, cmd: cmd, exited: make(chan struct{}), docs: map[string]*doc{}, progress: map[string]bool{}}

	go func() {
		_ = cmd.Wait()
		close(c.exited)
	}()

	c.conn = NewConn(pipes{Reader: stdout, Writer: stdin, closers: []io.Closer{stdin}}, c.handle)

	c.tree = <-first

	if err := c.initialize(ctx); err != nil {
		c.Stop() //nolint:contextcheck // the stop must also run when ctx has ended, which is what fails most starts

		return nil, err
	}

	// A server that dies takes its connection with it.
	go func() {
		<-c.exited
		_ = c.conn.Close()
	}()

	return c, nil
}

// handle answers what servers ask of a client without a UI and tracks their progress reports.
func (c *Client) handle(method string, params json.RawMessage) (any, error) {
	switch method {
	case "$/progress":
		var p struct {
			Token json.RawMessage `json:"token"`
			Value struct {
				Kind string `json:"kind"`
			} `json:"value"`
		}

		if json.Unmarshal(params, &p) == nil {
			c.pmu.Lock()

			switch p.Value.Kind {
			case "begin":
				c.progress[string(p.Token)] = true
			case "end":
				delete(c.progress, string(p.Token))
			}

			c.pmu.Unlock()
		}

		return nil, nil
	case "workspace/configuration":
		var p struct {
			Items []json.RawMessage `json:"items"`
		}

		_ = json.Unmarshal(params, &p)

		return make([]any, len(p.Items)), nil
	case "client/registerCapability", "client/unregisterCapability", "window/workDoneProgress/create", "window/showMessageRequest":
		return nil, nil
	}

	return nil, &RPCError{Code: -32601, Message: "method not found: " + method}
}

func (c *Client) initialize(ctx context.Context) error {
	caps := map[string]any{
		"textDocument": map[string]any{
			"synchronization": map[string]any{"didSave": false},
			"definition":      map[string]any{"linkSupport": true},
			"implementation":  map[string]any{"linkSupport": true},
			"references":      map[string]any{},
			"documentSymbol":  map[string]any{"hierarchicalDocumentSymbolSupport": true},
			"callHierarchy":   map[string]any{},
		},
		"general": map[string]any{"positionEncodings": []string{"utf-16"}},
		"window":  map[string]any{"workDoneProgress": true},
		"workspace": map[string]any{
			"didChangeWatchedFiles": map[string]any{"dynamicRegistration": true, "relativePatternSupport": true},
		},
	}

	params := map[string]any{
		"processId":             os.Getpid(),
		"rootUri":               pathURI(c.spec.Root),
		"workspaceFolders":      []any{map[string]string{"uri": pathURI(c.spec.Root), "name": filepath.Base(c.spec.Root)}},
		"capabilities":          caps,
		"initializationOptions": c.spec.InitOptions,
	}

	if err := c.conn.Call(ctx, "initialize", params, nil); err != nil {
		return fmt.Errorf("initialize %s: %w", c.spec.Bin, err)
	}

	return c.conn.Notify(ctx, "initialized", struct{}{})
}

// PID is the process id of the server.
func (c *Client) PID() int { return c.cmd.Process.Pid }

// Done is closed when the server is gone.
func (c *Client) Done() <-chan struct{} { return c.exited }

// OpenDocuments is the number of documents currently open in the server.
func (c *Client) OpenDocuments() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return len(c.docs)
}

// dead reports whether the server can answer no more: its process is gone, or its connection ended,
// which a broken frame does without ending the process.
func (c *Client) dead() bool {
	select {
	case <-c.exited:
		return true
	case <-c.conn.Done():
		return true
	default:
		return false
	}
}

// Stop shuts the server down: shutdown and exit, then SIGTERM and SIGKILL to its process group.
func (c *Client) Stop() {
	c.stopOnce.Do(func() {
		select {
		case <-c.exited:
		default:
			// The timeout bounds the whole exchange, the writing included: a server that no longer reads
			// must not keep Stop from the signals.
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			if err := c.conn.Call(ctx, "shutdown", nil, nil); err == nil {
				_ = c.conn.Notify(ctx, "exit", nil)

				// A server that was asked to exit gets a moment to do so before the signals.
				select {
				case <-c.exited:
				case <-time.After(time.Second):
				}
			}

			cancel()
		}

		proc.KillGroup(c.cmd, c.exited, c.spec.StopGrace)
		_ = c.conn.Close()
	})
}

// settleAfterOpen is how long a freshly opened document may take to start the server's loading work.
const settleAfterOpen = 150 * time.Millisecond

// ready waits until the server has no work in progress, if a document was opened just now: a
// language server answers project-wide requests such as references from what it has loaded so far.
// It returns early when ctx ends; the request is then sent anyway.
func (c *Client) ready(ctx context.Context) {
	c.pmu.Lock()
	opened := c.opened
	c.pmu.Unlock()

	if opened.IsZero() {
		return
	}

	if wait := settleAfterOpen - time.Since(opened); wait > 0 {
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return
		}
	}

	for {
		c.pmu.Lock()
		busy := len(c.progress) > 0
		c.pmu.Unlock()

		if !busy {
			c.pmu.Lock()
			c.opened = time.Time{}
			c.pmu.Unlock()

			return
		}

		select {
		case <-time.After(25 * time.Millisecond):
		case <-ctx.Done():
			return
		}
	}
}

// sync makes the server's copy of path match the file on disk.
func (c *Client) sync(ctx context.Context, path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	d, open := c.docs[path]
	if open && d.mtime.Equal(info.ModTime()) && d.size == info.Size() {
		d.used = time.Now()

		return nil
	}

	text, err := os.ReadFile(path)
	if err != nil {
		return err
	}

	uri := pathURI(path)

	// The bookkeeping follows the send, here and wherever a document is closed: a notification that
	// was not sent (see unsent) must not count, or the next request would ask the server about a
	// document or a text it never got.
	if open {
		err := c.conn.Notify(ctx, "textDocument/didChange", map[string]any{
			"textDocument":   map[string]any{"uri": uri, "version": d.version + 1},
			"contentChanges": []any{map[string]string{"text": string(text)}},
		})
		if !unsent(err) {
			d.version++
			d.mtime, d.size, d.used = info.ModTime(), info.Size(), time.Now()
		}

		return err
	}

	if err := c.evict(ctx); err != nil {
		return err
	}

	err = c.conn.Notify(ctx, "textDocument/didOpen", map[string]any{
		"textDocument": map[string]any{"uri": uri, "languageId": languageID(path), "version": 1, "text": string(text)},
	})
	if unsent(err) {
		return err
	}

	c.docs[path] = &doc{version: 1, mtime: info.ModTime(), size: info.Size(), used: time.Now()}

	c.pmu.Lock()
	c.opened = time.Now()
	c.pmu.Unlock()

	return err
}

// evict closes the least recently used documents until there is room for one more. A document whose
// didClose was not sent stays open, and the error says that there is no room. c.mu is held.
func (c *Client) evict(ctx context.Context) error {
	for len(c.docs) >= c.spec.MaxOpenDocs {
		var oldest string

		for p, d := range c.docs {
			if oldest == "" || d.used.Before(c.docs[oldest].used) {
				oldest = p
			}
		}

		if err := c.conn.Notify(ctx, "textDocument/didClose", map[string]any{"textDocument": map[string]string{"uri": pathURI(oldest)}}); unsent(err) {
			return err
		}

		delete(c.docs, oldest)
	}

	return nil
}

func pathURI(path string) string { return (&url.URL{Scheme: "file", Path: path}).String() }

func uriPath(uri string) string {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" {
		return ""
	}

	return u.Path
}

type lspPos struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type lspRange struct {
	Start lspPos `json:"start"`
	End   lspPos `json:"end"`
}

func (c *Client) at(path string, line, char int) map[string]any {
	return map[string]any{"textDocument": map[string]string{"uri": pathURI(path)}, "position": lspPos{Line: line, Character: char}}
}

func (c *Client) locations(ctx context.Context, method string, pos Position, extra map[string]any) ([]Location, error) {
	c.refresh(ctx)

	if err := c.sync(ctx, pos.Path); err != nil {
		return nil, err
	}

	c.ready(ctx)

	params := c.at(pos.Path, pos.Line, pos.Char)
	maps.Copy(params, extra)

	var raw json.RawMessage
	if err := c.conn.Call(ctx, method, params, &raw); err != nil {
		return nil, err
	}

	return existing(parseLocations(raw)), nil
}

// Definition returns where the symbol at pos is defined.
func (c *Client) Definition(ctx context.Context, pos Position) ([]Location, error) {
	return c.locations(ctx, "textDocument/definition", pos, nil)
}

// Implementation returns the implementations of the symbol at pos.
func (c *Client) Implementation(ctx context.Context, pos Position) ([]Location, error) {
	return c.locations(ctx, "textDocument/implementation", pos, nil)
}

// References returns the uses of the symbol at pos, without its declaration.
func (c *Client) References(ctx context.Context, pos Position) ([]Location, error) {
	return c.locations(ctx, "textDocument/references", pos, map[string]any{"context": map[string]bool{"includeDeclaration": false}})
}

// parseLocations reads Location, Location[] or LocationLink[]; anything else is no location.
func parseLocations(raw json.RawMessage) []Location {
	var many []json.RawMessage

	if json.Unmarshal(raw, &many) != nil {
		many = []json.RawMessage{raw}
	}

	var out []Location

	for _, item := range many {
		var l struct {
			URI                  string    `json:"uri"`
			Range                lspRange  `json:"range"`
			TargetURI            string    `json:"targetUri"`
			TargetRange          lspRange  `json:"targetRange"`
			TargetSelectionRange *lspRange `json:"targetSelectionRange"`
		}

		if json.Unmarshal(item, &l) != nil {
			continue
		}

		switch {
		case l.URI != "":
			out = append(out, Location{Path: uriPath(l.URI), Line: l.Range.Start.Line, EndLine: l.Range.End.Line})
		case l.TargetURI != "":
			r := l.TargetRange
			if l.TargetSelectionRange != nil {
				r = *l.TargetSelectionRange
			}

			out = append(out, Location{Path: uriPath(l.TargetURI), Line: r.Start.Line, EndLine: r.End.Line})
		}
	}

	return out
}

type docSymbol struct {
	Name           string      `json:"name"`
	Kind           int         `json:"kind"`
	Range          *lspRange   `json:"range"`
	SelectionRange *lspRange   `json:"selectionRange"`
	Children       []docSymbol `json:"children"`
	Location       *struct {
		Range lspRange `json:"range"`
	} `json:"location"`
}

// DocumentSymbols returns the outline of a file, parents before children.
func (c *Client) DocumentSymbols(ctx context.Context, path string) ([]Symbol, error) {
	if err := c.sync(ctx, path); err != nil {
		return nil, err
	}

	var raw []docSymbol
	if err := c.conn.Call(ctx, "textDocument/documentSymbol", map[string]any{"textDocument": map[string]string{"uri": pathURI(path)}}, &raw); err != nil {
		return nil, err
	}

	var out []Symbol

	var walk func(list []docSymbol, depth int)

	walk = func(list []docSymbol, depth int) {
		for _, s := range list {
			sym := Symbol{Name: s.Name, Kind: s.Kind, Depth: depth}

			switch {
			case s.Range != nil:
				sym.Line, sym.EndLine = s.Range.Start.Line, s.Range.End.Line
				sym.SelLine, sym.SelChar = sym.Line, s.Range.Start.Character

				if s.SelectionRange != nil {
					sym.SelLine, sym.SelChar = s.SelectionRange.Start.Line, s.SelectionRange.Start.Character
				}
			case s.Location != nil:
				sym.Line, sym.EndLine = s.Location.Range.Start.Line, s.Location.Range.End.Line
				sym.SelLine, sym.SelChar = sym.Line, s.Location.Range.Start.Character
			}

			out = append(out, sym)
			walk(s.Children, depth+1)
		}
	}

	walk(raw, 0)

	return out, nil
}

type callItem struct {
	Name           string   `json:"name"`
	URI            string   `json:"uri"`
	SelectionRange lspRange `json:"selectionRange"`
}

// Incoming returns the callers of the function at pos.
func (c *Client) Incoming(ctx context.Context, pos Position) ([]Call, error) {
	return c.calls(ctx, pos, "callHierarchy/incomingCalls", "from")
}

// Outgoing returns the functions the one at pos calls.
func (c *Client) Outgoing(ctx context.Context, pos Position) ([]Call, error) {
	return c.calls(ctx, pos, "callHierarchy/outgoingCalls", "to")
}

func (c *Client) calls(ctx context.Context, pos Position, method, end string) ([]Call, error) {
	c.refresh(ctx)

	if err := c.sync(ctx, pos.Path); err != nil {
		return nil, err
	}

	c.ready(ctx)

	var items []json.RawMessage
	if err := c.conn.Call(ctx, "textDocument/prepareCallHierarchy", c.at(pos.Path, pos.Line, pos.Char), &items); err != nil {
		return nil, err
	}

	if len(items) == 0 {
		return nil, nil
	}

	var rels []map[string]json.RawMessage
	if err := c.conn.Call(ctx, method, map[string]json.RawMessage{"item": items[0]}, &rels); err != nil {
		return nil, err
	}

	var out []Call

	for _, rel := range rels {
		var it callItem
		if json.Unmarshal(rel[end], &it) == nil && it.URI != "" {
			out = append(out, Call{Name: it.Name, Path: uriPath(it.URI), Line: it.SelectionRange.Start.Line})
		}
	}

	return out, nil
}
