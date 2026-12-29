// Package graph follows calls over several hops: breadth first, from one function, over the call hierarchy of a
// language server or of the shell index. An answer is complete as far as the server has loaded the projects, or it
// says what is missing.
package graph

import (
	"cmp"
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
)

// MaxRequests is the largest number of questions for calls of one walk.
const MaxRequests = 200

const (
	maxDepth  = 3
	nameLimit = 256  // bytes of a name
	lookEvery = 1024 // entries of an answer between two looks at the context
)

// symbolLimit bounds the hits of one walk. Only tests change it.
var symbolLimit = 5000

// What Walk returns, or a walk names as the reason of its end.
var (
	// ErrNoFunction is the error of Walk when the server names no function at the start.
	ErrNoFunction = errors.New("no function stands at the start of the walk")
	// ErrRequests ends a walk that has no question left and a symbol to ask.
	ErrRequests = errors.New("the walk used up its requests")
	// ErrSymbols ends a walk in front of the hit above the bound.
	ErrSymbols = errors.New("the walk found more than 5000 symbols")
)

// Server answers the questions of a walk: *lsp.Client and *shell.Handle.
type Server interface {
	// Prepare returns the functions that the name at pos means, none for any other place.
	Prepare(ctx context.Context, pos lsp.Position) ([]lsp.Call, error)
	// Callers and Callees go on from an entry of an earlier answer of the same server. The error is
	// lsp.ErrGone when the state that the entry comes from is gone.
	Callers(ctx context.Context, of lsp.Call) ([]lsp.Call, error)
	Callees(ctx context.Context, of lsp.Call) ([]lsp.Call, error)
}

// Direction says which calls a walk follows.
type Direction int

// The two directions.
const (
	In  Direction = iota // callers
	Out                  // callees
)

// Query is what a walk is asked. It has no defaults: a Depth of 0 gives no hits, and Requests of 0 ends the walk with
// ErrRequests.
type Query struct {
	// Root is absolute. Nothing outside of it is followed.
	Root string
	Dir  Direction
	// Depth is the number of hops, at most 3.
	Depth int
	// Requests bounds the questions for calls, up to MaxRequests.
	Requests int
	// Follow says whether the walk may go on from a file, relative to Root; nil: from every file. Its answer counts for
	// nothing when ctx has ended.
	Follow func(ctx context.Context, rel string) bool
	// Test names the test files: their hits come after those in code and are asked last. nil: no file is a test.
	Test func(rel string) bool
}

// Result holds each symbol once, with its smallest hop, by hop, code before tests, path, line, name and column.
type Result struct {
	Hits []Hit
	// Requests is the number of questions for calls, without one that ended in lsp.ErrGone.
	Requests int
	// Tests is the number of hits in front of the last hop that are Go test functions, whose callers were not asked.
	// The callers of the last hop are not asked anyway, so its tests are not counted.
	Tests   int
	Missing Missing
}

// Hit is a symbol of the walk, as the server named it but for a name that was too long.
type Hit struct {
	lsp.Call

	// Hop is the number of calls between it and the start.
	Hop int
}

// Missing says what a walk lacks. Its zero value says that the walk is complete as far as the server has loaded the
// projects.
type Missing struct {
	// Hop is the first hop that can lack symbols. One behind it can have a larger hop than its real one.
	Hop int
	// Unasked counts the symbols whose calls were not asked for, or whose answer was not taken to its end.
	Unasked int
	// Ended is what ended the walk early: the error of the context, lsp.ErrGone, ErrRequests or ErrSymbols.
	Ended error
	// Failed counts the symbols whose question failed, Failure is the first of these errors.
	Failed  int
	Failure error
}

// Walk follows the calls from the function at start, in the goroutine of its caller and with one question at a time.
// The error says that there is no start: ErrNoFunction, that of Prepare, or that of a context that had ended before.
// Whatever goes wrong later is in Missing.
func Walk(ctx context.Context, srv Server, start lsp.Position, q Query) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}

	level, err := srv.Prepare(ctx, start)
	if err != nil {
		return Result{}, err
	}

	if len(level) == 0 {
		return Result{}, ErrNoFunction
	}

	w := &walk{
		q: q, question: srv.Callers, limit: min(max(q.Requests, 0), MaxRequests),
		starts: map[symbol]bool{}, known: map[symbol]bool{}, tests: map[string]bool{},
	}
	if q.Dir == Out {
		w.question = srv.Callees
	}

	for i, c := range level {
		// When the time is over, ask says so before the first question.
		if i > 0 && i%lookEvery == 0 && ctx.Err() != nil {
			break
		}

		w.starts[symbolOf(c)] = true
	}

	last := 0 // where the hits of the last hop begin

	for h := range min(q.Depth, maxDepth) {
		if h > 0 {
			hits := w.res.Hits[last:]
			last = len(w.res.Hits)
			level = w.pick(ctx, h+1, hits)
		}

		if len(level) == 0 {
			break
		}

		w.ask(ctx, h+1, level)
		slices.SortFunc(w.res.Hits[last:], w.compare)

		if w.over() {
			break
		}
	}

	return w.res, nil
}

// symbol is what tells two symbols apart. Two methods of one name can stand on one line. A script and a function with
// the name of its file on line 1 are two.
type symbol struct {
	path   string
	line   int
	char   int
	name   string
	script bool
}

func symbolOf(c lsp.Call) symbol {
	return symbol{path: c.Path, line: c.Line, char: c.Char, name: cut(c.Name), script: c.Kind == lsp.KindFile}
}

// cut returns the first 256 bytes of a longer name, without a part of a character. The rest of it does not stay in
// memory.
func cut(name string) string {
	if len(name) <= nameLimit {
		return name
	}

	end := nameLimit
	for end > 0 && !utf8.RuneStart(name[end]) {
		end--
	}

	return strings.Clone(name[:end])
}

// walk is one walk under way.
type walk struct {
	q        Query
	question func(ctx context.Context, of lsp.Call) ([]lsp.Call, error)
	limit    int // of the requests
	starts   map[symbol]bool
	known    map[symbol]bool // the hits
	tests    map[string]bool // the paths of the hits, and whether they are test files
	res      Result
}

// end names what ends the walk. unasked symbols of the level were not asked, or not to the end.
func (w *walk) end(err error, hop, unasked int) {
	w.lack(hop)

	w.res.Missing.Ended, w.res.Missing.Unasked = err, unasked
}

// over reports whether something ended the walk.
func (w *walk) over() bool { return w.res.Missing.Ended != nil }

// lack says that a hop can lack symbols.
func (w *walk) lack(hop int) {
	if w.res.Missing.Hop == 0 {
		w.res.Missing.Hop = hop
	}
}

// ask asks the symbols of a level one after the other and takes the answers; the new hits get the hop.
func (w *walk) ask(ctx context.Context, hop int, level []lsp.Call) {
	for i, of := range level {
		unasked := len(level) - i

		if err := ctx.Err(); err != nil {
			w.end(err, hop, unasked)

			return
		}

		if w.res.Requests == w.limit {
			w.end(ErrRequests, hop, unasked)

			return
		}

		answer, err := w.question(ctx, of)

		gone := errors.Is(err, lsp.ErrGone)
		if !gone {
			w.res.Requests++
		}

		if err == nil {
			if err := w.take(ctx, hop, answer); err != nil {
				w.end(err, hop, unasked)

				return
			}

			continue
		}

		if ended := ctx.Err(); ended != nil {
			err, gone = ended, true
		}

		if gone {
			w.end(err, hop, unasked)

			return
		}

		w.lack(hop)

		if w.res.Missing.Failed++; w.res.Missing.Failed == 1 {
			w.res.Missing.Failure = err
		}
	}
}

// take adds what is new in an answer. An error ends the walk; what was taken before it stays.
func (w *walk) take(ctx context.Context, hop int, answer []lsp.Call) error {
	for i, c := range answer {
		if i > 0 && i%lookEvery == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}

		c.Name = cut(c.Name)

		s := symbolOf(c)
		if w.known[s] {
			continue
		}

		if len(w.res.Hits) >= symbolLimit {
			return ErrSymbols
		}

		w.known[s] = true
		w.res.Hits = append(w.res.Hits, Hit{Call: c, Hop: hop})

		if _, seen := w.tests[c.Path]; !seen && w.q.Test != nil {
			rel, ok := w.q.relative(c.Path)
			w.tests[c.Path] = ok && w.q.Test(rel)
		}
	}

	return nil
}

// compare orders the hits of a hop.
func (w *walk) compare(a, b Hit) int {
	return cmp.Or(
		first(!w.tests[a.Path], !w.tests[b.Path]),
		strings.Compare(a.Path, b.Path),
		cmp.Compare(a.Line, b.Line),
		strings.Compare(a.Name, b.Name),
		cmp.Compare(a.Char, b.Char),
		first(a.Kind == lsp.KindFile, b.Kind == lsp.KindFile),
	)
}

// first orders what has a property before what has it not.
func first(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return -1
	}

	return 1
}

// relative returns a path relative to the root. ok is false for one that is not below it.
func (q *Query) relative(path string) (rel string, ok bool) {
	if path == "" {
		return "", false
	}

	rel, err := filepath.Rel(q.Root, path)

	return rel, err == nil && filepath.IsLocal(rel)
}
