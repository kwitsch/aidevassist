// Package cbm is the adapter to codebase-memory-mcp (CBM), the code graph. It answers transitive
// caller and callee questions that a language server cannot, keeps the index in step with the
// working tree and caches answers in memory.
package cbm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// Errors a caller can tell apart.
var (
	ErrNotIndexed = errors.New("project is not indexed")
	ErrNotFound   = errors.New("symbol not found in the code graph")
)

const (
	defaultMaxCache = 256
	maxCandidates   = 3
)

// Caller runs one CBM tool and returns its JSON payload.
type Caller interface {
	Call(ctx context.Context, tool string, args map[string]any) (json.RawMessage, error)
}

// Stamp identifies the state of a working tree.
type Stamp struct {
	// Key changes whenever HEAD or a modified file changes.
	Key string
	// Newest is the latest change time of HEAD or of a modified file.
	Newest time.Time
}

// Stamper reads the stamp of a root.
type Stamper interface {
	Stamp(ctx context.Context, root string) (Stamp, error)
}

// Direction of a trace.
type Direction string

// The two directions CBM knows.
const (
	Inbound  Direction = "inbound"
	Outbound Direction = "outbound"
)

// Request is one trace.
type Request struct {
	// Name is a symbol name; Path (relative to the root, optional) narrows an ambiguous name.
	Name string
	Path string
	// Container is the class or receiver type of Name (optional); it picks among several symbols.
	Container string
	// StrictFile accepts only a symbol that lies in Path.
	StrictFile bool
	Dir        Direction
	Depth      int
	Limit      int
}

// Hit is one symbol of the trace. Path is absolute as CBM reports it.
type Hit struct {
	Name    string
	Path    string
	Line    int
	EndLine int
	Hop     int
}

// Result of a trace.
type Result struct {
	Hits []Hit
	// Total is the number of different symbols that CBM answered with, also those above Limit. For an answer that
	// CBM cut it is the whole number that CBM names beside the rows, when that is larger: a lower bound.
	Total int
	// Truncated is true when there are more hits than Limit, or when CBM cut an answer at MaxTokens.
	Truncated bool
	Gaps      []string
	// Cached is true when the answer came from the cache.
	Cached bool
}

// Service answers graph questions for any root.
type Service struct {
	// Open hands out a Caller for a root; release must be called when done.
	Open    func(ctx context.Context, root string) (Caller, func(), error)
	Stamper Stamper
	// Reindex lets the service rebuild a missing or stale index.
	Reindex   bool
	MaxTokens int
	// MaxCache bounds the answer cache; zero means 256.
	MaxCache int

	mu    sync.Mutex
	cache map[string]Result
	order []string
	fresh map[string]freshness
	locks map[string]chan struct{}
	// hits and misses count the questions answered with and without the cache.
	hits, misses int64
}

// freshness is the tree state for which this process last built the index or found it fresh.
type freshness struct {
	key string
	// indexedAt is the build time of that index: an index with a later one was rebuilt from outside.
	indexedAt time.Time
}

const staleGap = "code graph index is stale: the working tree changed after it was built"

// ProjectName is the CBM project name of a root: the absolute path with `/` turned into `-`.
func ProjectName(root string) string {
	return strings.TrimPrefix(strings.ReplaceAll(filepath.Clean(root), "/", "-"), "-")
}

// CacheSize is the number of cached answers.
func (s *Service) CacheSize() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return len(s.cache)
}

// CacheLookups returns how many questions were answered from the cache and how many were not.
func (s *Service) CacheLookups() (hits, misses int64) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.hits, s.misses
}

func (s *Service) count(hit bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if hit {
		s.hits++
	} else {
		s.misses++
	}
}

// Prepare makes sure the root is indexed and not stale, building the index when Reindex allows it.
// It answers a gap when the index is stale and rebuilding is off, and ErrNotIndexed when there is
// no index and building is off. The check runs once per root and working tree state, and on every
// call while the index is stale.
func (s *Service) Prepare(ctx context.Context, root string) (string, error) {
	stamp, err := s.Stamper.Stamp(ctx, root)
	if err != nil {
		return "", fmt.Errorf("working tree state: %w", err)
	}

	c, release, err := s.Open(ctx, root)
	if err != nil {
		return "", err
	}
	defer release()

	return s.ensureFresh(ctx, c, root, ProjectName(root), stamp)
}

// Trace returns the callers or callees of a symbol with their hop distance.
func (s *Service) Trace(ctx context.Context, root string, r Request) (res Result, err error) {
	// Every question is a hit or a miss; one that fails was not answered from the cache.
	defer func() { s.count(res.Cached) }()

	stamp, err := s.Stamper.Stamp(ctx, root)
	if err != nil {
		return Result{}, fmt.Errorf("working tree state: %w", err)
	}

	key := fmt.Sprintf("%s|%s|%s|%s|%s|%t|%s|%d|%d", root, stamp.Key, r.Name, r.Path, r.Container, r.StrictFile, r.Dir, r.Depth, r.Limit)
	if hit, ok := s.cached(key); ok {
		hit.Cached = true

		return hit, nil
	}

	c, release, err := s.Open(ctx, root)
	if err != nil {
		return Result{}, err
	}
	defer release()

	project := ProjectName(root)

	gap, err := s.ensureFresh(ctx, c, root, project, stamp)
	if err != nil {
		return Result{}, err
	}

	res, err = s.trace(ctx, c, project, root, r)
	if err != nil {
		return Result{}, err
	}

	if gap != "" {
		// Not kept: a rebuild of the index from outside ends the gap and leaves the stamp as it is.
		res.Gaps = append(res.Gaps, gap)

		return res, nil
	}

	s.store(key, res)

	return res, nil
}

func (s *Service) cached(key string) (Result, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	res, ok := s.cache[key]

	return res, ok
}

func (s *Service) store(key string, res Result) {
	s.mu.Lock()
	defer s.mu.Unlock()

	limit := s.MaxCache
	if limit <= 0 {
		limit = defaultMaxCache
	}

	if s.cache == nil {
		s.cache = map[string]Result{}
	}

	if _, ok := s.cache[key]; !ok {
		for len(s.order) >= limit {
			delete(s.cache, s.order[0])
			s.order = s.order[1:]
		}

		s.order = append(s.order, key)
	}

	s.cache[key] = res
}

// lockRoot serializes the freshness checks of a root. The lock is a channel with one slot, so that a
// call waiting behind another call's reindex gives up when its ctx ends.
func (s *Service) lockRoot(ctx context.Context, root string) (unlock func(), err error) {
	s.mu.Lock()

	if s.locks == nil {
		s.locks = map[string]chan struct{}{}
	}

	if s.locks[root] == nil {
		s.locks[root] = make(chan struct{}, 1)
	}

	l := s.locks[root]
	s.mu.Unlock()

	select {
	case l <- struct{}{}:
		return func() { <-l }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// ensureFresh makes sure the index matches the stamp, or says why not. One check per root and stamp;
// a stale index that is not rebuilt is not remembered, so every call looks at it again.
func (s *Service) ensureFresh(ctx context.Context, c Caller, root, project string, st Stamp) (string, error) {
	unlock, err := s.lockRoot(ctx, root)
	if err != nil {
		return "", err
	}
	defer unlock()

	s.mu.Lock()
	f, known := s.fresh[root]
	s.mu.Unlock()

	if known && f.key == st.Key {
		return "", nil
	}

	var status struct {
		Status    string `json:"status"`
		IndexedAt string `json:"indexed_at"`
	}

	var at time.Time

	needIndex := false

	switch err := s.call(ctx, c, "index_status", map[string]any{"project": project, "format": "json"}, &status); {
	case errors.Is(err, ErrNotIndexed):
		if !s.Reindex {
			return "", err
		}

		needIndex = true
	case err != nil:
		return "", err
	default:
		var perr error

		at, perr = time.Parse(time.RFC3339, status.IndexedAt)
		// The times do not show a tree that went back: a switch to an older commit, a stash, a checkout
		// of a file. The index this process built or confirmed for another tree state is therefore
		// stale for this one, unless it was rebuilt since; without such a record the times decide.
		moved := known && !at.After(f.indexedAt)

		if status.Status != "ready" || perr != nil || at.Before(st.Newest) || moved {
			if !s.Reindex {
				return staleGap, nil
			}

			needIndex = true
		}
	}

	if needIndex {
		if err := s.call(ctx, c, "index_repository", map[string]any{"repo_path": root, "mode": "fast"}, nil); err != nil {
			return "", fmt.Errorf("reindex: %w", err)
		}

		// Not before the build time of the new index, which the answer does not name.
		at = time.Now()
	}

	s.mu.Lock()
	if s.fresh == nil {
		s.fresh = map[string]freshness{}
	}

	s.fresh[root] = freshness{key: st.Key, indexedAt: at}
	s.mu.Unlock()

	return "", nil
}

type table struct {
	Groups []struct {
		Prefix string              `json:"qn_prefix"`
		Rows   [][]json.RawMessage `json:"rows"`
	} `json:"groups"`
}

type traceResp struct {
	Status      string `json:"status"`
	Suggestions []struct {
		QN   string `json:"qualified_name"`
		File string `json:"file_path"`
	} `json:"suggestions"`
	Callers *table `json:"callers"`
	Callees *table `json:"callees"`
	// Truncated says that CBM cut the answer at max_output_tokens. A cut answer keeps the whole number of its side
	// beside the rows.
	Truncated    bool `json:"truncated"`
	CallersTotal int  `json:"callers_total"`
	CalleesTotal int  `json:"callees_total"`
}

type node struct {
	qn   string
	name string
	hop  int
}

func (s *Service) trace(ctx context.Context, c Caller, project, root string, r Request) (Result, error) {
	var res Result

	names, gaps, first, err := s.candidates(ctx, c, project, root, r)
	if err != nil {
		return res, err
	}

	res.Gaps = gaps

	best := map[string]node{}

	var order []string

	// whole is the largest number of symbols that a cut answer names.
	whole := 0

	// An unambiguous name was answered by the probe already.
	var answers []*traceResp
	if first != nil {
		answers = append(answers, first)
	}

	for _, n := range names {
		resp, err := s.traceOne(ctx, c, project, n, r)
		if err != nil {
			return res, err
		}

		answers = append(answers, resp)
	}

	for _, resp := range answers {
		if resp.Truncated {
			res.Truncated, whole = true, max(whole, totalOf(resp, r.Dir))
		}

		for _, nd := range nodesOf(resp, r.Dir) {
			if old, ok := best[nd.qn]; !ok {
				best[nd.qn] = nd
				order = append(order, nd.qn)
			} else if nd.hop < old.hop {
				best[nd.qn] = nd
			}
		}
	}

	all := make([]node, 0, len(order))
	for _, qn := range order {
		all = append(all, best[qn])
	}

	sort.SliceStable(all, func(i, j int) bool { return all[i].hop < all[j].hop })

	res.Total = max(len(all), whole)

	if r.Limit > 0 && len(all) > r.Limit {
		all, res.Truncated = all[:r.Limit], true
	}

	missing := 0

	for _, nd := range all {
		h, err := s.locate(ctx, c, project, nd)
		if errors.Is(err, ErrNotFound) {
			missing++

			continue
		}

		// A lookup that failed says nothing about the symbol; the answer would be cut short and cached.
		if err != nil {
			return res, err
		}

		res.Hits = append(res.Hits, h)
	}

	if missing > 0 {
		res.Gaps = append(res.Gaps, fmt.Sprintf("%d graph symbols without a source location were dropped", missing))
	}

	return res, nil
}

// candidates turns the requested name into the qualified names to trace.
func (s *Service) candidates(ctx context.Context, c Caller, project, root string, r Request) (names, gaps []string, first *traceResp, err error) {
	var resp traceResp

	if err = s.call(ctx, c, "trace_path", s.traceArgs(project, r.Name, r), &resp); err != nil {
		return nil, nil, nil, err
	}

	if resp.Status != "ambiguous" {
		if r.StrictFile {
			if err = s.checkFile(ctx, c, project, root, r); err != nil {
				return nil, nil, nil, err
			}
		}

		return nil, nil, &resp, nil
	}

	var all, narrowed []string

	for _, sg := range resp.Suggestions {
		all = append(all, sg.QN)

		if r.Path != "" && sameFile(sg.File, r.Path, root) {
			narrowed = append(narrowed, sg.QN)
		}
	}

	if len(narrowed) > 0 {
		names, gaps = inFile(narrowed, r)

		return names, gaps, nil, nil
	}

	if len(all) == 0 || r.StrictFile {
		return nil, nil, nil, ErrNotFound
	}

	gap := fmt.Sprintf("%q matches %d symbols; results of the first %d are merged", r.Name, len(all), min(len(all), maxCandidates))

	return all[:min(len(all), maxCandidates)], []string{gap}, nil, nil
}

// inFile picks among the symbols of the file: those of the container, when one matches. A strict
// request names what the limit cuts off.
func inFile(narrowed []string, r Request) (names, gaps []string) {
	if r.Container != "" {
		suffix := "." + r.Container + "." + r.Name

		var own []string

		for _, qn := range narrowed {
			if strings.HasSuffix(qn, suffix) {
				own = append(own, qn)
			}
		}

		if len(own) > 0 {
			narrowed = own
		}
	}

	if r.StrictFile && len(narrowed) > maxCandidates {
		gaps = []string{fmt.Sprintf("%q matches %d symbols in the file; results of the first %d are merged", r.Name, len(narrowed), maxCandidates)}
	}

	return narrowed[:min(len(narrowed), maxCandidates)], gaps
}

// checkFile makes sure that the unambiguous symbol of a name lies in the file of the request. The
// trace names no file, so the snippet of the name is asked for it. The snippet lookup may ignore the
// case of the name, so of an ambiguous answer only the exact name counts.
func (s *Service) checkFile(ctx context.Context, c Caller, project, root string, r Request) error {
	var sn struct {
		File        string `json:"file_path"`
		Status      string `json:"status"`
		Suggestions []struct {
			Name string `json:"name"`
			File string `json:"file_path"`
		} `json:"suggestions"`
	}

	args := map[string]any{"project": project, "qualified_name": r.Name, "max_lines": 1, "format": "json"}
	if err := s.call(ctx, c, "get_code_snippet", args, &sn); err != nil {
		return err
	}

	var files []string

	if sn.Status == "ambiguous" {
		for _, sg := range sn.Suggestions {
			if sg.Name == r.Name {
				files = append(files, sg.File)
			}
		}
	} else if sn.File != "" {
		files = []string{sn.File}
	}

	other := func(file string) bool { return !sameFile(file, r.Path, root) }
	if len(files) == 0 || slices.ContainsFunc(files, other) {
		return ErrNotFound
	}

	return nil
}

func sameFile(graphPath, want, root string) bool {
	graphPath = strings.TrimPrefix(graphPath, root+"/")

	return filepath.Clean(graphPath) == filepath.Clean(want)
}

func (s *Service) traceArgs(project, name string, r Request) map[string]any {
	args := map[string]any{
		"project":       project,
		"function_name": name,
		"direction":     string(r.Dir),
		"depth":         r.Depth,
		"format":        "json",
	}
	if s.MaxTokens > 0 {
		args["max_output_tokens"] = s.MaxTokens
	}

	return args
}

func (s *Service) traceOne(ctx context.Context, c Caller, project, name string, r Request) (*traceResp, error) {
	var resp traceResp
	if err := s.call(ctx, c, "trace_path", s.traceArgs(project, name, r), &resp); err != nil {
		return nil, err
	}

	return &resp, nil
}

// totalOf is the whole number that an answer names for a direction, zero when it names none.
func totalOf(resp *traceResp, dir Direction) int {
	if dir == Outbound {
		return resp.CalleesTotal
	}

	return resp.CallersTotal
}

func nodesOf(resp *traceResp, dir Direction) []node {
	t := resp.Callers
	if dir == Outbound {
		t = resp.Callees
	}

	if t == nil {
		return nil
	}

	var out []node

	for _, g := range t.Groups {
		for _, row := range g.Rows {
			if len(row) < 2 {
				continue
			}

			var (
				n   string
				hop int
			)
			if json.Unmarshal(row[0], &n) != nil || json.Unmarshal(row[1], &hop) != nil {
				continue
			}

			qn := n
			if g.Prefix != "" {
				qn = g.Prefix + "." + n
			}

			out = append(out, node{qn: qn, name: n, hop: hop})
		}
	}

	return out
}

func (s *Service) locate(ctx context.Context, c Caller, project string, n node) (Hit, error) {
	var sn struct {
		File    string `json:"file_path"`
		Start   int    `json:"start_line"`
		OrigEnd int    `json:"original_end_line"`
	}

	args := map[string]any{"project": project, "qualified_name": n.qn, "max_lines": 1, "format": "json"}
	if err := s.call(ctx, c, "get_code_snippet", args, &sn); err != nil {
		return Hit{}, err
	}

	if sn.File == "" || sn.Start < 1 {
		return Hit{}, ErrNotFound
	}

	h := Hit{Name: n.name, Path: sn.File, Line: sn.Start, Hop: n.hop}
	if sn.OrigEnd > sn.Start {
		h.EndLine = sn.OrigEnd
	}

	return h, nil
}

// call runs a tool and decodes its payload. A payload with an `error` field becomes an error.
func (s *Service) call(ctx context.Context, c Caller, tool string, args map[string]any, out any) error {
	raw, err := c.Call(ctx, tool, args)
	if err != nil {
		if text, ok := errors.AsType[toolError](err); ok {
			return toolFailure(tool, string(text))
		}

		return fmt.Errorf("cbm %s: %w", tool, err)
	}

	var e struct {
		Error string `json:"error"`
	}

	if json.Unmarshal(raw, &e) == nil && e.Error != "" {
		return toolFailure(tool, e.Error)
	}

	if out == nil {
		return nil
	}

	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("cbm %s: unreadable answer: %w", tool, err)
	}

	return nil
}

// toolFailure turns the error text of a tool into an error. CBM answers an unknown project with
// "project not found or not indexed", trace_path an unknown name with "function not found" and
// get_code_snippet with "symbol not found"; any other text, "not found" or not, is a failed tool.
func toolFailure(tool, text string) error {
	switch {
	case strings.Contains(text, "project not found"):
		return fmt.Errorf("%w: %s", ErrNotIndexed, text)
	case strings.Contains(text, "function not found"), strings.Contains(text, "symbol not found"):
		return fmt.Errorf("%w: %s", ErrNotFound, text)
	}

	return fmt.Errorf("cbm %s: %s", tool, text)
}
