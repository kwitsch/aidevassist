// Package search is the text search backend: it searches the files that git lists in the process and
// returns places in files, never source text.
package search

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sync"
)

const (
	// maxScan bounds how many matches one search counts. Beyond it the search stops and Total is a lower
	// bound.
	maxScan = 5000
	// groupSize is how many files of the list a worker takes at once.
	groupSize = 16
	// aheadLimit is how many groups behind the first unfinished one can be handed out.
	aheadLimit = 64
)

// places bounds the groups that are worked on at once over all searches of the process, and with them the
// files in memory.
var places = make(chan struct{}, runtime.GOMAXPROCS(0))

// buffers hold one file each. A worker has one only while it has a place.
var buffers = sync.Pool{New: func() any { return new([]byte) }}

// Git lists the files of a working tree; projcfg.ExecGit implements it.
type Git interface {
	Listing(ctx context.Context, dir string) (files, repos []string, err error)
}

// Searcher searches the working trees that Git lists.
type Searcher struct{ Git Git }

// Query is one search.
type Query struct {
	Root    string // absolute; paths of hits are relative to it
	Pattern string // always a literal
	// Word only accepts matches that are whole words.
	Word bool
	// Globs narrow the search to files that match one of them: gitignore syntax relative to Root, with
	// braces. A leading ! excludes, and the last match wins.
	Globs []string
	// Limit is the number of hits to return; further hits are only counted.
	Limit int
	// Exclude names the files and directories that are never opened and never counted. It decides
	// before every other rule and is called from several goroutines. Nil excludes nothing.
	Exclude func(rel string) bool
	// Skip names the files whose matches are counted in Result.Skipped and are no hits. Nil keeps all.
	Skip func(rel string) bool
}

// Hit is one matching line.
type Hit struct {
	Path string
	Line int
}

// Result of a search. Hits are ordered by path, component by component, and line.
type Result struct {
	Hits []Hit
	// Total counts all matches seen; it is a lower bound when Truncated and the scan limit was reached.
	Total     int
	Truncated bool
	// Skipped counts the matches of Total that Query.Skip left out.
	Skipped int
}

// Search runs q. A search without matches is a result, not an error. A file or directory that cannot be
// read is skipped; everything else that keeps the search from covering what q selects is an error, and
// then the result is empty.
func (s Searcher) Search(ctx context.Context, q Query) (res Result, err error) {
	defer func() {
		if v := recover(); v != nil {
			res, err = Result{}, panicked(v)
		}
	}()

	if !filepath.IsAbs(q.Root) {
		return Result{}, fmt.Errorf("text search: root %q is not absolute", q.Root)
	}

	m, err := newMatcher(q.Pattern, q.Word)
	if err != nil {
		return Result{}, fmt.Errorf("text search: %w", err)
	}

	globs, err := parseScope(ctx, q.Globs)
	if err != nil {
		return Result{}, err
	}

	files, repos, err := s.Git.Listing(ctx, q.Root)
	if err != nil {
		return Result{}, err
	}

	root, err := openRoot(q.Root)
	if err != nil {
		return Result{}, fmt.Errorf("text search: %w", err)
	}
	defer root.Close()

	t := newTree(ctx, root, globs, q.Exclude)
	defer t.cancel()

	names, err := t.names(files, repos)
	if err != nil {
		return Result{}, err
	}

	run := newScan(t, m, names)
	if err := run.wait(); err != nil {
		return Result{}, err
	}

	return run.merge(q), nil
}

// panicked logs a recovered panic with its stack and returns the error of the search. The daemon goes on.
func panicked(v any) error {
	log.Printf("text search: panic: %v\n%s", v, debug.Stack())

	return errors.New("the text search failed with an internal error")
}

// fileHits are the matching lines of one file.
type fileHits struct {
	rel   string
	lines []int
}

// groupHits is the result of one group of files.
type groupHits struct {
	files []fileHits
	total int
}

// scan hands the list out in groups. Its fields above mu do not change while the workers run.
type scan struct {
	tree    *tree
	matcher *matcher
	names   []string

	mu     sync.Mutex
	moved  *sync.Cond   // front has grown, or the search is over
	groups []*groupHits // the finished groups, in the order of the list; nil for the others
	handed int          // the groups handed out: always the first ones
	front  int          // the finished groups at the front
	total  int          // the matches in these
}

func newScan(t *tree, m *matcher, names []string) *scan {
	s := &scan{tree: t, matcher: m, names: names, groups: make([]*groupHits, (len(names)+groupSize-1)/groupSize)}
	s.moved = sync.NewCond(&s.mu)

	// The end of the search wakes the workers that wait in next. Search always ends the context of the tree.
	context.AfterFunc(t.ctx, func() {
		s.mu.Lock()
		defer s.mu.Unlock()

		s.moved.Broadcast()
	})

	return s
}

// wait runs the workers to their end. A context that is over then is an error, whatever was found.
func (s *scan) wait() error {
	var wg sync.WaitGroup

	for range min(runtime.GOMAXPROCS(0), len(s.groups)) {
		wg.Go(s.work)
	}

	wg.Wait()

	return s.tree.failure()
}

// work searches groups until none is left. A panic ends this worker and the search, not the daemon.
func (s *scan) work() {
	o := &opener{tree: s.tree}
	defer o.close()

	defer func() {
		if v := recover(); v != nil {
			s.tree.fail(panicked(v))
		}
	}()

	for s.group(o) {
	}
}

// group searches the next group, with a place that it gives back. It returns false when there is no group
// left or the search is over.
//
// The place comes after the group, so that nobody holds a place while it waits in next. No deadlock is
// possible: who holds a place never waits for a group, at most for another holder that computes the state
// of a directory. So every place comes back, the worker with the first unfinished group gets one, and the
// workers in next wait for that group only.
func (s *scan) group(o *opener) bool {
	n, ok := s.next()
	if !ok {
		return false
	}

	select {
	case places <- struct{}{}:
	case <-s.tree.ctx.Done():
		return false
	}

	defer func() { <-places }()

	buf, _ := buffers.Get().(*[]byte)
	defer buffers.Put(buf)

	found := &groupHits{}

	for _, rel := range s.names[n*groupSize : min((n+1)*groupSize, len(s.names))] {
		if s.tree.over() {
			return false
		}

		if !s.tree.selects(rel) {
			continue
		}

		data, ok := o.read(rel, *buf)
		*buf = data

		if !ok {
			continue
		}

		if lines := s.matcher.lines(s.tree.ctx, data, maxScan-found.total); len(lines) > 0 {
			found.files = append(found.files, fileHits{rel: rel, lines: lines})
			found.total += len(lines)
		}

		if found.total == maxScan {
			break // the merge reads no further
		}
	}

	s.finish(n, found)

	return true
}

// next hands out a group. There is none after an error, and none when the finished groups at the front
// already hold as many matches as the merge reads. It waits while aheadLimit groups behind the first
// unfinished one are handed out: that one can be slow, and the results of the others are in memory.
func (s *scan) next() (n int, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for s.handed > s.front+aheadLimit && s.handed < len(s.groups) && !s.tree.over() {
		s.moved.Wait()
	}

	if s.tree.over() || s.total >= maxScan || s.handed == len(s.groups) {
		return 0, false
	}

	s.handed++

	return s.handed - 1, true
}

// finish stores the result of a group.
func (s *scan) finish(n int, found *groupHits) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.groups[n] = found

	for s.front < len(s.groups) && s.groups[s.front] != nil {
		s.total += s.groups[s.front].total
		s.front++
	}

	s.moved.Broadcast()
}

// merge counts the matches in the order of the list, so that the result does not depend on which worker
// was faster. It runs in one goroutine, and so does q.Skip.
func (s *scan) merge(q Query) (res Result) {
	for _, group := range s.groups[:s.front] {
		for _, file := range group.files {
			skip := q.Skip != nil && q.Skip(file.rel)

			for _, line := range file.lines {
				res.Total++

				switch {
				case skip:
					res.Skipped++
				case len(res.Hits) < q.Limit:
					res.Hits = append(res.Hits, Hit{Path: file.rel, Line: line})
				default:
					res.Truncated = true
				}

				if res.Total >= maxScan {
					// Behind skipped matches there may be hits that were never read.
					res.Truncated = res.Truncated || res.Total > q.Limit || res.Skipped > 0

					return res
				}
			}
		}
	}

	return res
}

// opener reads the files of one worker. It keeps the handle of the last directory, because the next files
// of the list mostly lie in the same one.
type opener struct {
	tree *tree
	rel  string
	dir  *os.File // nil when rel cannot be opened
}

func (o *opener) read(rel string, buf []byte) (data []byte, ok bool) {
	dir := o.directory(path.Dir(rel))
	if dir == nil {
		return buf, false
	}

	data, err := readFile(dir, path.Base(rel), buf)
	if err != nil {
		o.tree.unread(err)
	}

	return data, err == nil
}

func (o *opener) directory(rel string) *os.File {
	if rel == "." {
		return o.tree.root
	}

	if rel != o.rel {
		o.close()

		dir, err := openDir(o.tree.root, rel)
		if err != nil {
			o.tree.unread(err)
		}

		o.rel, o.dir = rel, dir
	}

	return o.dir
}

// close closes the directory; the root belongs to Search.
func (o *opener) close() {
	if o.dir != nil {
		o.dir.Close()
	}

	o.rel, o.dir = "", nil
}
