package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/cbm"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gittest"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/graph"
)

// question is what a group asks about every symbol.
type question struct {
	dir   graph.Direction
	depth int
}

var questions = []question{{graph.In, 1}, {graph.In, 2}, {graph.In, 3}, {graph.Out, 1}}

func (q question) direction() string {
	if q.dir == graph.Out {
		return "callees"
	}

	return "callers"
}

func (q question) String() string { return fmt.Sprintf("%s %d", q.direction(), q.depth) }

// walkedOnce is one walk about a symbol.
type walkedOnce struct {
	res graph.Result
	err error
}

func (w walkedOnce) complete() bool { return w.err == nil && w.res.Missing == graph.Missing{} }

// why says what a walk lacks.
func (w walkedOnce) why() string {
	if w.err != nil {
		return w.err.Error()
	}

	m := w.res.Missing

	return fmt.Sprintf("from hop %d on: %d not asked, %d failed: %v", m.Hop, m.Unasked, m.Failed, errors.Join(m.Ended, m.Failure))
}

// symbols lists the hits, whatever their order and hop.
func (w walkedOnce) symbols() []string {
	var out []string
	for _, h := range w.res.Hits {
		out = append(out, fmt.Sprintf("%s:%d %s %v", h.Path, h.Line, h.Name, h.Kind == lsp.KindFile))
	}

	slices.Sort(out)

	return out
}

// compared is the comparison for one language.
type compared struct {
	cfg  *config.Config
	root string
	lang lsp.Language
}

// server starts a language server in a pool of its own.
func (c *compared) server(t *testing.T) (srv *lsp.Client, end func()) {
	t.Helper()

	pool := newPool(c.cfg)
	t.Cleanup(pool.Close)

	lease, _, err := pool.Acquire(t.Context(), c.lang, c.root)
	if err != nil {
		t.Fatalf("the language server: %v", err)
	}

	// The TypeScript server knows the calls in a project only when a file of it is open: one of each project that the
	// tsconfig.json of this repository refers to.
	if c.lang == lsp.TypeScript {
		for _, rel := range []string{"plugins/aidevassist/src/mod/commit.ts", "plugins/aidevassist/src/mod/commit.test.ts", "development/explore-training/src/score.ts"} {
			if _, err := lease.DocumentSymbols(t.Context(), filepath.Join(c.root, rel)); err != nil {
				t.Fatal(err)
			}
		}
	}

	return lease.Client, func() {
		lease.Release()
		pool.Close()
	}
}

// code starts a frontend of CBM and lets it look at the index.
func (c *compared) code(t *testing.T) (svc *cbm.Service, end func()) {
	t.Helper()

	svc, fronts := newGraph(c.cfg)
	end = func() {
		if fronts != nil {
			fronts.Close()
		}
	}

	t.Cleanup(end)

	if gap, err := svc.Prepare(t.Context(), c.root); err != nil || gap != "" {
		// A frontend that ends at its start takes its message with it. The command line of CBM says it again.
		_, why := (&cbm.CLI{Bin: c.cfg.String("explore.bin.cbm")}).Call(t.Context(), "index_status", map[string]any{"project": cbm.ProjectName(c.root), "format": "json"})
		t.Fatalf("CBM cannot be had: %v %s; its command line says: %v", err, gap, why)
	}

	return svc, end
}

func (c *compared) walk(ctx context.Context, srv *lsp.Client, s subject, q question) walkedOnce {
	res, err := graph.Walk(ctx, srv, lsp.Position{Path: filepath.Join(c.root, s.rel), Line: s.sym.SelLine, Char: s.sym.SelChar},
		graph.Query{Root: c.root, Dir: q.dir, Depth: q.depth, Requests: graph.MaxRequests, Test: testFile})

	return walkedOnce{res, err}
}

func (c *compared) trace(ctx context.Context, svc *cbm.Service, s subject, q question, limit int) (cbm.Result, error) {
	dir := cbm.Inbound
	if q.dir == graph.Out {
		dir = cbm.Outbound
	}

	return svc.Trace(ctx, c.root, cbm.Request{Name: s.name, Path: s.rel, Container: s.container, StrictFile: true, Dir: dir, Depth: q.depth, Limit: limit})
}

// sample draws the functions of the repository that CBM knows, and counts those it does not know.
func (c *compared) sample(t *testing.T) (known []subject, unknown int) {
	t.Helper()

	srv, endServer := c.server(t)
	defer endServer()

	ext := ".go"
	if c.lang == lsp.TypeScript {
		ext = ".ts"
	}

	var all []subject

	for _, rel := range sources(strings.Split(gittest.Run(t, c.root, "ls-files", "-z"), "\x00"), ext) {
		path := filepath.Join(c.root, rel)

		outline, err := srv.DocumentSymbols(t.Context(), path)
		if err != nil {
			t.Fatalf("the outline of %s: %v", rel, err)
		}

		found, err := choose(c.lang, rel, outline, func(sym lsp.Symbol) ([]lsp.Call, error) {
			return srv.Prepare(t.Context(), lsp.Position{Path: path, Line: sym.SelLine, Char: sym.SelChar})
		})
		if err != nil {
			t.Fatal(err)
		}

		all = append(all, found...)
	}

	svc, endCBM := c.code(t)
	defer endCBM()

	for _, s := range draw(all) {
		if len(known) == sampleFull+warmUpSize {
			break
		}

		_, err := c.trace(t.Context(), svc, s, question{graph.In, 1}, 1)

		switch {
		case errors.Is(err, cbm.ErrNotFound):
			unknown++
		case err != nil:
			t.Fatalf("CBM about %s in %s: %v", s.sym.Name, s.rel, err)
		default:
			known = append(known, s)
		}
	}

	return known, unknown
}

// group holds the measurements of one question.
type group struct {
	q                    question
	first, repeated      [2][]time.Duration // of the walk and of CBM
	walks                []walkedOnce       // the first one of each symbol
	incomplete           []string
	requests, mostOfWalk int
	// The hits, from the run with the large limit.
	theirs []cbm.Result
}

const (
	ofWalk = iota
	ofCBM
)

func (g *group) note(s subject, w walkedOnce) {
	if !w.complete() {
		g.incomplete = append(g.incomplete, s.name+": "+w.why())
	}
}

// sameHits fails the test when two complete walks of one question differ: then a server had not loaded.
func (g *group) sameHits(t *testing.T, s subject, a, b walkedOnce) {
	t.Helper()

	if x, y := a.symbols(), b.symbols(); a.complete() && b.complete() && !slices.Equal(x, y) {
		t.Errorf("%s of %s in %s: two walks, %d and %d hits, and not the same", g.q, s.sym.Name, s.rel, len(x), len(y))
	}
}

// measure asks both sides one question about every symbol, twice, with processes of its own. warm is the symbol of the
// warm-up.
func (c *compared) measure(t *testing.T, q question, sample []subject, warm subject) *group {
	t.Helper()

	srv, endServer := c.server(t)
	defer endServer()

	svc, endCBM := c.code(t)
	defer endCBM()

	g, limit := &group{q: q}, int(c.cfg.Int("explore.evidence_per_lens"))

	ask := func(s subject, walkFirst bool) (w walkedOnce, took [2]time.Duration) {
		sides := []func(){
			func() { w = c.walk(t.Context(), srv, s, q) },
			func() {
				if _, err := c.trace(t.Context(), svc, s, q, limit); err != nil {
					t.Fatalf("CBM about %s in %s: %v", s.sym.Name, s.rel, err)
				}
			},
		}

		order := []int{ofWalk, ofCBM}
		if !walkFirst {
			slices.Reverse(order)
		}

		for _, side := range order {
			begin := time.Now()

			sides[side]()

			took[side] = time.Since(begin)
		}

		return w, took
	}

	atStart, _ := ask(warm, true)
	g.note(warm, atStart)

	for i, s := range sample {
		w, took := ask(s, i%2 == 0)
		g.note(s, w)

		g.walks = append(g.walks, w)
		g.requests += w.res.Requests
		g.mostOfWalk = max(g.mostOfWalk, w.res.Requests)

		for side := range took {
			g.first[side] = append(g.first[side], took[side])
		}
	}

	for i, s := range sample {
		w, took := ask(s, i%2 == 0)
		g.note(s, w)
		g.sameHits(t, s, g.walks[i], w)

		for side := range took {
			g.repeated[side] = append(g.repeated[side], took[side])
		}
	}

	atEnd := c.walk(t.Context(), srv, warm, q)
	g.note(warm, atEnd)
	g.sameHits(t, warm, atStart, atEnd)

	return g
}

// warmest asks the walk all questions about all symbols, so that the cache of the server on disk is warm, and returns
// for each question the symbol of the warm-up with the most hits.
func (c *compared) warmest(t *testing.T, sample, warm []subject) []subject {
	t.Helper()

	srv, end := c.server(t)
	defer end()

	out := make([]subject, 0, len(questions))

	for _, q := range questions {
		for _, s := range sample {
			c.walk(t.Context(), srv, s, q)
		}

		most, best := -1, subject{}

		for _, s := range warm {
			if n := len(c.walk(t.Context(), srv, s, q).res.Hits); n > most {
				most, best = n, s
			}
		}

		out = append(out, best)
	}

	return out
}

// allHits asks CBM for all hits of all questions, in a run of its own: the times are those with the limit of the lenses.
func (c *compared) allHits(t *testing.T, sample []subject, groups []*group) {
	t.Helper()

	svc, end := c.code(t)
	defer end()

	svc.MaxTokens = 20_000

	for _, g := range groups {
		for _, s := range sample {
			res, err := c.trace(t.Context(), svc, s, g.q, 5000)
			if err != nil {
				t.Fatalf("CBM about %s in %s: %v", s.sym.Name, s.rel, err)
			}

			g.theirs = append(g.theirs, res)
		}
	}
}

// table writes a Markdown table.
func table(head string, rows []string) string {
	line := "|" + strings.Repeat(" --- |", strings.Count(head, "|")-1)

	return "\n" + strings.Join(slices.Concat([]string{head, line}, rows), "\n")
}

func times(values []time.Duration) string {
	ms := func(d time.Duration) string { return strconv.FormatFloat(float64(d.Microseconds())/1000, 'f', 1, 64) }

	return ms(percentile(values, 50)) + " / " + ms(percentile(values, 95)) + " / " + ms(slices.Max(values))
}

func (c *compared) timeTable(groups []*group) string {
	var rows []string

	for _, g := range groups {
		// A walk that failed or ended early is fast: its group cannot hold.
		verdict := "held"

		switch {
		case percentile(g.first[ofWalk], 95) > percentile(g.first[ofCBM], 95):
			verdict = "missed"
		case len(g.incomplete) > 0:
			verdict = "not judged"
		}

		rows = append(rows, fmt.Sprintf("| %s %s | %d | %s | %s | %s | %s | %d / %d | %d | %s |", c.lang, g.q, len(g.walks),
			times(g.first[ofWalk]), times(g.first[ofCBM]), times(g.repeated[ofWalk]), times(g.repeated[ofCBM]), g.requests, g.mostOfWalk, len(g.incomplete), verdict))
	}

	return table("| Question | Symbols | Walk, first: p50 / p95 / max, ms | CBM, first | Walk, repeated | CBM, repeated | Requests: all / most of a walk | Walks not complete | p95 of the first answer |", rows)
}

// hitTables returns the counts of the hits, and each hit that only CBM has.
func (c *compared) hitTables(sample []subject, groups []*group) (counts, onlyCBM string) {
	var rows, lines []string

	for _, g := range groups {
		both, code, tests, notAsked, theirs := 0, 0, 0, 0, 0

		var cut []string

		for i, s := range sample {
			n, ours, others := match(c.root, g.walks[i].res.Hits, g.theirs[i].Hits)
			both, theirs, notAsked = both+n, theirs+len(others), notAsked+g.walks[i].res.Tests

			for _, p := range ours {
				if testFile(p.rel) {
					tests++
				} else {
					code++
				}
			}

			if g.theirs[i].Truncated {
				cut = append(cut, s.name)
			}

			for _, h := range others {
				p, _ := placeOf(c.root, h.Path, h.Name)
				lines = append(lines, fmt.Sprintf("| %s | %s in %s | %s | %d | %s | %d | %s |", c.lang, s.sym.Name, s.rel, g.q.direction(), g.q.depth, p.rel, h.Line, h.Name))
			}
		}

		rows = append(rows, fmt.Sprintf("| %s %s | %d | %d | %d | %d | %d | %s |", c.lang, g.q, both, theirs, code, tests, notAsked, strings.Join(cut, ", ")))
	}

	return table("| Question | Both | Only CBM | Only the walk, code | Only the walk, tests | Test functions not asked | Cut answers of CBM |", rows),
		table("| Language | Symbol | Direction | Depth | Path | Line | Name |", lines)
}

// TestTheWalkAgainstCBM asks the walk and CBM the same questions about functions of this repository and prints the
// times and the hits as Markdown tables. It runs only when AIDEVASSIST_LIVE_CBM names a codebase-memory-mcp binary,
// with -timeout 30m; /go or /typescript behind its name takes one language.
//
// It takes the environment that it is given. CBM allows one daemon per account. While the installed service uses CBM
// with another cache directory, CBM refuses to start: that service must have been idle for
// explore.cbm.idle_shutdown_ms. The test then fails with the text of CBM; it never stops a process of somebody else.
//
// A time, or a hit that only one side has, never fails it. Two complete walks with different hits do.
func TestTheWalkAgainstCBM(t *testing.T) {
	bin := os.Getenv("AIDEVASSIST_LIVE_CBM")
	if bin == "" {
		t.Skip("AIDEVASSIST_LIVE_CBM names no codebase-memory-mcp binary")
	}

	cfg := loadConfig(t, "[explore.bin]\ncbm = "+strconv.Quote(bin)+"\n")
	root := gittest.Run(t, ".", "rev-parse", "--show-toplevel")

	// This writes the index anew. With a stale one, as in a fresh clone, git reads every file again for each question
	// to CBM, which then looks 100 ms slower than it is.
	gittest.Run(t, root, "status")


	for _, lang := range []lsp.Language{lsp.Go, lsp.TypeScript} {
		t.Run(string(lang), func(t *testing.T) {
			c := &compared{cfg: cfg, root: root, lang: lang}

			known, unknown := c.sample(t)

			sample, warm := split(known)
			if len(sample) < sampleMin {
				t.Fatalf("%d symbols that CBM knows, want at least %d", len(sample), sampleMin)
			}

			warmest := c.warmest(t, sample, warm)

			var groups []*group
			for i, q := range questions {
				groups = append(groups, c.measure(t, q, sample, warmest[i]))
			}

			c.allHits(t, sample, groups)

			warmed := ""
			if lang == lsp.Go {
				warmed = ", so the disk cache of gopls was warm"
			}

			t.Logf("CBM did not know %d of the %d symbols that were drawn. One pass over the questions came before the groups%s.", unknown, unknown+len(known), warmed)
			t.Log(c.timeTable(groups))

			for _, g := range groups {
				for _, reason := range g.incomplete {
					t.Logf("not complete, %s: %s", g.q, reason)
				}
			}

			counts, onlyCBM := c.hitTables(sample, groups)
			t.Log(counts)
			t.Log(onlyCBM)
		})
	}
}
