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
	"strings"
	"sync"
	"sync/atomic"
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

// Call is one end of a call relation. Line and Char are 0-based and those of the name, Char in UTF-16 units. It is
// comparable, and it holds the state of the server that named it, which Callers and Callees go on from.
type Call struct {
	Name string
	Path string
	Line int
	Char int
	// Kind is a symbol kind of the protocol.
	Kind int

	from state
}

// state is what an entry holds on to: the document that Prepare opened, and how many changes the server had been
// told by then.
type state struct {
	doc  *doc
	told int64
}

// ErrGone is the error of Prepare, Callers and Callees, wrapped with the reason, when the server is no longer in
// the state that the walk goes on from.
var ErrGone = errors.New("the state that the walk started from is gone")

var errLoad = errors.New("the language server cannot load the workspace")

type doc struct {
	fileStamp

	version int
	used    time.Time
	closed  bool // it is no longer in docs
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
	// listed is tree.files for sync, which must not wait for treeMu: a refresh holds it while it calls sync.
	listed atomic.Pointer[map[string]fileStamp]

	// progress holds the tokens of work the server reports as running (project loading), broken those of a
	// workspace that it cannot load, which end only when the error is repaired.
	pmu      sync.Mutex
	progress map[string]bool
	broken   map[string]bool
	opened   time.Time

	// told counts the changes that the server was told, telling those that it is being told (see tell).
	told, telling atomic.Int64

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

	// A copy: what the locate command prints changes spec meanwhile.
	go func(spec Spec) {
		t := tree{at: time.Now()}

		if spec.Files != nil {
			files, err := spec.scan(ctx)
			if err != nil {
				log.Printf("language server for %s: list files: %v", spec.Root, err)
			}

			t.files = files
		}

		first <- t
	}(spec)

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

	c := &Client{spec: spec, cmd: cmd, exited: make(chan struct{}), docs: map[string]*doc{}, progress: map[string]bool{}, broken: map[string]bool{}}

	go func() {
		_ = cmd.Wait()
		close(c.exited)
	}()

	c.conn = NewConn(pipes{Reader: stdout, Writer: stdin, closers: []io.Closer{stdin}}, c.handle)

	c.know(<-first)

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
				Kind  string `json:"kind"`
				Title string `json:"title"`
			} `json:"value"`
		}

		if json.Unmarshal(params, &p) == nil {
			c.pmu.Lock()

			switch p.Value.Kind {
			case "begin":
				if p.Value.Title == loadFailed {
					c.broken[string(p.Token)] = true
				} else {
					c.progress[string(p.Token)] = true
				}
			case "end":
				delete(c.progress, string(p.Token))
				delete(c.broken, string(p.Token))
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

const (
	// pollEvery is the time between two looks at what the server reports.
	pollEvery = 25 * time.Millisecond
	// lookEvery is how many entries of an answer are read between two looks at the context.
	lookEvery = 1024
	// maxPath is the length of the longest path of Linux: an entry with a longer one names no file.
	maxPath = 4096
	// maxStarts is how many functions one name can mean: an answer of Prepare with more is an error.
	maxStarts = 100
	// loadFailed is the title of the work that gopls reports, until the error is repaired, for a workspace that
	// it cannot load.
	loadFailed = "Error loading workspace"

	startClosed = "the file of the start was closed"
)

// ready waits until the server has no work in progress, and before that until a document or a change that
// it was told of just now had the time to start some: a language server answers project-wide requests such
// as references from what it has loaded so far. It does not wait for a workspace that does not load, nor for a
// server that is dead, whose work never ends. When ctx has ended it returns its error, and the request must not
// be sent.
func (c *Client) ready(ctx context.Context) error {
	c.pmu.Lock()
	opened := c.opened
	c.pmu.Unlock()

	if !opened.IsZero() {
		if err := pause(ctx, settleAfterOpen-time.Since(opened)); err != nil {
			return err
		}
	}

	for !c.idle(opened) && !c.dead() {
		select {
		case <-time.After(pollEvery):
		case <-ctx.Done():
			return ctx.Err()
		case <-c.exited:
		case <-c.conn.Done():
		}
	}

	return ctx.Err()
}

// idle reports whether the server has no work in progress. It then forgets opened, unless something was opened
// or told since: the question about that one has to wait for its own time.
func (c *Client) idle(opened time.Time) bool {
	c.pmu.Lock()
	defer c.pmu.Unlock()

	if len(c.progress) > 0 {
		return false
	}

	if c.opened.Equal(opened) {
		c.opened = time.Time{}
	}

	return true
}

// pause waits for d and returns the error of ctx when that has ended.
func pause(ctx context.Context, d time.Duration) error {
	if d > 0 {
		select {
		case <-time.After(d):
		case <-ctx.Done():
		}
	}

	return ctx.Err()
}

// settle starts the time that ready gives the server to begin its work.
func (c *Client) settle() {
	c.pmu.Lock()
	c.opened = time.Now()
	c.pmu.Unlock()
}

// tell begins a telling, a change that the server is told, and returns what ends it. A question then sees one
// that lies inside of it, one that overlaps it and one that it lies inside of.
func (c *Client) tell() (end func()) {
	c.telling.Add(1)
	c.told.Add(1)

	return func() {
		c.told.Add(1)
		c.telling.Add(-1)
	}
}

// loads reports whether the server did not say that the workspace cannot be loaded.
func (c *Client) loads() bool {
	c.pmu.Lock()
	defer c.pmu.Unlock()

	return len(c.broken) == 0
}

func gone(reason string) error { return fmt.Errorf("%w: %s", ErrGone, reason) }

// alive returns ErrGone when the server is dead.
func (c *Client) alive() error {
	if c.dead() {
		return gone("the language server ended")
	}

	return nil
}

// same returns why the server is not in the state any more, nil when it is. Whether the workspace loads is asked
// apart (see loads). use counts the look as a use of the document.
func (c *Client) same(st state, use bool) error {
	if err := c.alive(); err != nil {
		return err
	}

	if st.doc == nil {
		return gone("the entry comes from no answer")
	}

	c.mu.Lock()

	closed := st.doc.closed
	if use && !closed {
		st.doc.used = time.Now()
	}

	c.mu.Unlock()

	if closed {
		return gone(startClosed)
	}

	if c.telling.Load() != 0 || c.told.Load() != st.told {
		return gone("files changed")
	}

	return nil
}

// holds is same for an entry: it can not be asked further either while the workspace does not load.
func (c *Client) holds(st state, use bool) error {
	if err := c.same(st, use); err != nil {
		return err
	}

	if !c.loads() {
		return gone("the workspace does not load")
	}

	return nil
}

// Prepare returns the functions that the name at pos means, with the state of the server that Callers and
// Callees go on from. It opens the file of pos.
func (c *Client) Prepare(ctx context.Context, pos Position) ([]Call, error) {
	if err := c.refresh(ctx); err != nil {
		return nil, err
	}

	if err := c.sync(ctx, pos.Path); err != nil {
		return nil, err
	}

	told, err := c.settled(ctx)
	if err != nil {
		return nil, err
	}

	// The wait ends with the server too, and what that reported last says nothing about the workspace.
	if err := c.alive(); err != nil {
		return nil, err
	}

	if !c.loads() {
		return nil, errLoad
	}

	c.mu.Lock()
	st := state{doc: c.docs[pos.Path], told: told}
	c.mu.Unlock()

	if st.doc == nil {
		return nil, gone(startClosed)
	}

	const method = "textDocument/prepareCallHierarchy"

	var items []json.RawMessage

	err = c.conn.Call(ctx, method, c.at(pos.Path, pos.Line, pos.Char), &items)

	// The look at the state waits for a request that is being sent, which an ended context must not.
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	switch lost := c.same(st, false); {
	case lost != nil:
		return nil, lost
	case !c.loads():
		return nil, errLoad
	case err != nil:
		return nil, err
	case len(items) > maxStarts:
		return nil, fmt.Errorf("%s: an answer with %d entries", method, len(items))
	}

	out := make([]Call, 0, len(items))

	for _, item := range items {
		call, ok := readCall(item, st)
		if !ok {
			return nil, unreadable(method)
		}

		out = append(out, call)
	}

	return out, nil
}

// settled waits until no telling is under way and the server is ready, and returns the count of changes that
// this holds for. A change that was told meanwhile makes it wait again.
func (c *Client) settled(ctx context.Context) (told int64, err error) {
	for {
		for c.telling.Load() != 0 {
			if err := pause(ctx, pollEvery); err != nil {
				return 0, err
			}
		}

		told = c.told.Load()

		if err := c.ready(ctx); err != nil {
			return 0, err
		}

		if c.telling.Load() == 0 && c.told.Load() == told {
			return told, nil
		}
	}
}

// Callers returns the callers of an entry of an earlier answer. It opens no document. The error is ErrGone when the
// state that the entry comes from is gone.
func (c *Client) Callers(ctx context.Context, of Call) ([]Call, error) {
	return c.follow(ctx, of, "callHierarchy/incomingCalls", "from")
}

// Callees returns the functions that an entry of an earlier answer calls, as Callers does.
func (c *Client) Callees(ctx context.Context, of Call) ([]Call, error) {
	return c.follow(ctx, of, "callHierarchy/outgoingCalls", "to")
}

func (c *Client) follow(ctx context.Context, of Call, method, end string) ([]Call, error) {
	if err := c.holds(of.from, true); err != nil {
		return nil, err
	}

	if err := c.ready(ctx); err != nil {
		return nil, err
	}

	if err := c.holds(of.from, false); err != nil {
		return nil, err
	}

	at := lspPos{Line: of.Line, Character: of.Char}
	place := lspRange{Start: at, End: at}
	item := map[string]any{"name": of.Name, "kind": of.Kind, "uri": pathURI(of.Path), "range": place, "selectionRange": place}

	var rels []map[string]json.RawMessage

	err := c.conn.Call(ctx, method, map[string]any{"item": item}, &rels)

	// As in Prepare.
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	switch lost := c.holds(of.from, false); {
	case lost != nil:
		return nil, lost
	case err != nil:
		return nil, err
	}

	out, skipped, err := entries(ctx, rels, end, of.from)
	if err == nil && skipped {
		return nil, unreadable(method)
	}

	return out, err
}

func unreadable(method string) error {
	return errors.New(method + ": an entry of the answer cannot be read")
}

// entries reads the ends of an answer. skipped says that one could not be read.
func entries(ctx context.Context, rels []map[string]json.RawMessage, end string, from state) (out []Call, skipped bool, err error) {
	for i, rel := range rels {
		if i%lookEvery == 0 && ctx.Err() != nil {
			return nil, false, ctx.Err()
		}

		call, ok := readCall(rel[end], from)
		if !ok {
			skipped = true

			continue
		}

		out = append(out, call)
	}

	return out, skipped, nil
}

// sync makes the server's copy of path match the file on disk.
func (c *Client) sync(ctx context.Context, path string) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	// The document keeps this stamp from before the reading: when the file changes meanwhile, the next look sees it.
	info, err := os.Stat(path)
	if err != nil {
		return err
	}

	d, open := c.docs[path]
	if open && d.is(info) {
		d.used = time.Now()

		return nil
	}

	text, err := os.ReadFile(path)
	if err != nil {
		return err
	}

	now, err := os.Stat(path)
	moved := err != nil || !fileStamp{info.ModTime(), info.Size()}.is(now)

	uri := pathURI(path)

	// The bookkeeping follows the send, here and wherever a document is closed: a notification that
	// was not sent (see unsent) must not count, or the next request would ask the server about a
	// document or a text it never got.
	if open {
		defer c.tell()()

		err := c.conn.Notify(ctx, "textDocument/didChange", map[string]any{
			"textDocument":   map[string]any{"uri": uri, "version": d.version + 1},
			"contentChanges": []any{map[string]string{"text": string(text)}},
		})
		if !unsent(err) {
			d.version++
			d.fileStamp, d.used = fileStamp{info.ModTime(), info.Size()}, time.Now()
			c.settle()
		}

		return err
	}

	if err := c.evict(ctx); err != nil {
		return err
	}

	// So far the server has the text that it read from the disk, and it reads a file only once. A text that was read
	// while the file changed can be another one.
	if moved || c.news(path, info) {
		defer c.tell()()
	}

	err = c.conn.Notify(ctx, "textDocument/didOpen", map[string]any{
		"textDocument": map[string]any{"uri": uri, "languageId": languageID(path), "version": 1, "text": string(text)},
	})
	if unsent(err) {
		return err
	}

	c.docs[path] = &doc{version: 1, fileStamp: fileStamp{info.ModTime(), info.Size()}, used: time.Now()}

	c.settle()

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

		if err := c.closeForRoom(ctx, oldest); unsent(err) {
			return err
		}
	}

	return nil
}

// closeForRoom closes an open document. The server then reads the file from the disk again, which tells it of one that
// changed or is gone. c.mu is held.
func (c *Client) closeForRoom(ctx context.Context, path string) error {
	if info, err := os.Stat(path); err != nil || !c.docs[path].is(info) {
		defer c.tell()()
	}

	return c.closeOpen(ctx, path)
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
	_ = c.refresh(ctx)

	if err := c.sync(ctx, pos.Path); err != nil {
		return nil, err
	}

	if err := c.ready(ctx); err != nil {
		return nil, err
	}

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
	Kind           int      `json:"kind"`
	URI            string   `json:"uri"`
	SelectionRange lspRange `json:"selectionRange"`
}

// readCall reads an entry of an answer. ok is false for one without a file, or with a path that no file has.
func readCall(raw json.RawMessage, from state) (call Call, ok bool) {
	var it callItem
	if json.Unmarshal(raw, &it) != nil || it.URI == "" {
		return Call{}, false
	}

	// The path is a part of the URI, whose rest must not stay in memory with it.
	at, path := it.SelectionRange.Start, strings.Clone(uriPath(it.URI))

	return Call{Name: it.Name, Path: path, Line: at.Line, Char: at.Character, Kind: it.Kind, from: from}, len(path) <= maxPath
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
	_ = c.refresh(ctx)

	if err := c.sync(ctx, pos.Path); err != nil {
		return nil, err
	}

	if err := c.ready(ctx); err != nil {
		return nil, err
	}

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

	out, _, err := entries(ctx, rels, end, state{})

	return out, err
}
