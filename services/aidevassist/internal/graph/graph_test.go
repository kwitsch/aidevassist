package graph

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
)

var _ Server = (*lsp.Client)(nil)

// memory is a server with a fixed graph, by the names of the functions. It records each question.
type memory struct {
	start    []lsp.Call
	failing  error // of Prepare
	in, out  map[string][]lsp.Call
	errs     map[string]error
	during   func(name string) // runs while a question is under way
	prepared int
	asked    []string // callees with a ">" in front
}

func (m *memory) Prepare(context.Context, lsp.Position) ([]lsp.Call, error) {
	m.prepared++

	return m.start, m.failing
}

func (m *memory) Callers(_ context.Context, of lsp.Call) ([]lsp.Call, error) {
	m.asked = append(m.asked, of.Name)

	return m.answer(of.Name, m.in)
}

func (m *memory) Callees(_ context.Context, of lsp.Call) ([]lsp.Call, error) {
	m.asked = append(m.asked, ">"+of.Name)

	return m.answer(of.Name, m.out)
}

func (m *memory) answer(name string, calls map[string][]lsp.Call) ([]lsp.Call, error) {
	if m.during != nil {
		m.during(name)
	}

	if err := m.errs[name]; err != nil {
		return nil, err
	}

	return calls[name], nil
}

// at is a function in a file below the root.
func at(rel string, line int, name string) lsp.Call {
	return lsp.Call{Name: name, Path: "/root/" + rel, Line: line, Kind: lsp.KindFunction}
}

// functions returns functions by their names, each in a file of its own: the order of the names is that of the
// paths. One whose name begins with Test is a Go test in a test file.
func functions(names string) []lsp.Call {
	var out []lsp.Call

	for name := range strings.FieldsSeq(names) {
		rel := name + ".go"
		if strings.HasPrefix(name, "Test") {
			rel = name + "_test.go"
		}

		out = append(out, at(rel, 1, name))
	}

	return out
}

// graphOf makes a graph from lists of names.
func graphOf(lists map[string]string) map[string][]lsp.Call {
	out := map[string][]lsp.Call{}
	for name, calls := range lists {
		out[name] = functions(calls)
	}

	return out
}

// callersOf is a server with the start a and these callers.
func callersOf(lists map[string]string) *memory {
	return &memory{start: functions("a"), in: graphOf(lists)}
}

// numbered returns the names f000000, f000001 and so on.
func numbered(n int) string {
	var out strings.Builder
	for i := range n {
		fmt.Fprintf(&out, "f%06d ", i)
	}

	return out.String()
}

// hops writes hits as "name1 other2", with their hops.
func hops(hits []Hit) string {
	out := make([]string, 0, len(hits))
	for _, h := range hits {
		out = append(out, fmt.Sprintf("%s%d", h.Name, h.Hop))
	}

	return strings.Join(out, " ")
}

func walked(ctx context.Context, t *testing.T, m *memory, q Query) Result {
	t.Helper()

	q.Root = "/root"

	res, err := Walk(ctx, m, lsp.Position{}, q)
	if err != nil {
		t.Fatal(err)
	}

	return res
}

// wantWalk compares the hits with their hops, the questions and what is missing.
func wantWalk(ctx context.Context, t *testing.T, m *memory, q Query, hits, asked string, missing Missing) Result {
	t.Helper()

	res := walked(ctx, t, m, q)
	if got := hops(res.Hits); got != hits {
		t.Errorf("hits = %q, want %q", got, hits)
	}

	if got := strings.Join(m.asked, " "); got != asked {
		t.Errorf("asked = %q, want %q", got, asked)
	}

	if res.Missing != missing {
		t.Errorf("missing = %+v, want %+v", res.Missing, missing)
	}

	return res
}

func lower(t *testing.T, limit *int, to int) {
	t.Helper()

	old := *limit
	*limit = to

	t.Cleanup(func() { *limit = old })
}

func TestTheShapesOfAGraph(t *testing.T) {
	for name, c := range map[string]struct {
		graph       map[string]string
		hits, asked string
	}{
		"a chain":                     {map[string]string{"a": "b", "b": "c", "c": "d", "d": "e"}, "b1 c2 d3", "a b c"},
		"a cycle over the start":      {map[string]string{"a": "b", "b": "a"}, "b1 a2", "a b"},
		"a cycle behind the start":    {map[string]string{"a": "b", "b": "c", "c": "b"}, "b1 c2", "a b c"},
		"a function calls itself":     {map[string]string{"a": "a"}, "a1", "a"},
		"a caller calls itself":       {map[string]string{"a": "b", "b": "b"}, "b1", "a b"},
		"a diamond, the smallest hop": {map[string]string{"a": "b c", "b": "d", "c": "d b"}, "b1 c1 d2", "a b c d"},
		"no callers":                  {map[string]string{}, "", "a"},
	} {
		t.Run(name, func(t *testing.T) {
			res := wantWalk(context.Background(), t, callersOf(c.graph), Query{Depth: 3, Requests: 10}, c.hits, c.asked, Missing{})
			if want := len(strings.Fields(c.asked)); res.Requests != want || res.Tests != 0 {
				t.Errorf("%d requests and %d tests, want %d and none", res.Requests, res.Tests, want)
			}

			// The same graph the other way round.
			other := &memory{start: functions("a"), out: graphOf(c.graph)}
			asked := ">" + strings.ReplaceAll(c.asked, " ", " >")
			wantWalk(context.Background(), t, other, Query{Dir: Out, Depth: 3, Requests: 10}, c.hits, asked, Missing{})
		})
	}
}

func TestTheDepth(t *testing.T) {
	for depth, want := range map[int][2]string{
		-1: {"", ""}, 0: {"", ""}, 1: {"b1", "a"}, 2: {"b1 c2", "a b"}, 3: {"b1 c2 d3", "a b c"}, 4: {"b1 c2 d3", "a b c"},
	} {
		m := callersOf(map[string]string{"a": "b", "b": "c", "c": "d", "d": "e"})
		wantWalk(context.Background(), t, m, Query{Depth: depth, Requests: 10}, want[0], want[1], Missing{})
	}
}

func TestTheStart(t *testing.T) {
	over, cancel := context.WithCancel(context.Background())
	cancel()

	broken := errors.New("broken")

	for name, c := range map[string]struct {
		ctx      context.Context
		m        *memory
		want     error
		prepared int
	}{
		"no function":  {context.Background(), &memory{}, ErrNoFunction, 1},
		"an error":     {context.Background(), &memory{start: functions("a"), failing: broken}, broken, 1},
		"no time left": {over, callersOf(nil), context.Canceled, 0},
	} {
		res, err := Walk(c.ctx, c.m, lsp.Position{}, Query{Root: "/root", Depth: 1, Requests: 1})
		if !errors.Is(err, c.want) || res.Hits != nil || c.m.prepared != c.prepared || len(c.m.asked) != 0 {
			t.Errorf("%s: %+v, %v after %d and %d questions; want %v", name, res, err, c.m.prepared, len(c.m.asked), c.want)
		}
	}

	// Both entries are asked. One that turns up as a hit is not asked again.
	two := &memory{start: functions("a b"), in: graphOf(map[string]string{"a": "c", "b": "c a", "c": "d"})}
	wantWalk(context.Background(), t, two, Query{Depth: 2, Requests: 10}, "a1 c1 d2", "a b c", Missing{})
}

func TestWhatTellsSymbolsApart(t *testing.T) {
	script, twice := at("p.sh", 0, "p.sh"), at("x.go", 3, "x")
	script.Kind, twice.Char = lsp.KindFile, 9

	m := &memory{start: functions("a"), in: map[string][]lsp.Call{"a": {
		at("z.go", 3, "x"), at("x.go", 5, "x"), at("x.go", 3, "y"), at("x.go", 3, "x"), at("p.sh", 0, "p.sh"), script, twice,
	}}}

	res := wantWalk(context.Background(), t, m, Query{Depth: 2, Requests: 10}, "p.sh1 p.sh1 x1 x1 y1 x1 x1", "a p.sh x x y x x", Missing{})

	want := []lsp.Call{script, at("p.sh", 0, "p.sh"), at("x.go", 3, "x"), twice, at("x.go", 3, "y"), at("x.go", 5, "x"), at("z.go", 3, "x")}
	for i, h := range res.Hits {
		if h.Call != want[i] {
			t.Errorf("hit %d = %+v, want %+v", i, h.Call, want[i])
		}
	}
}

// Two methods of one name on one line, as in func (T) M() { g() }; func (U) M() { g() }.
func TestTwoFunctionsOfOneNameOnOneLine(t *testing.T) {
	first, second := at("m.go", 3, "M"), at("m.go", 3, "M")
	first.Char, second.Char = 9, 32

	m := &memory{start: []lsp.Call{first}, in: map[string][]lsp.Call{"M": {second, first, second}}}

	// The start is not asked again, the other one is.
	res := wantWalk(context.Background(), t, m, Query{Depth: 2, Requests: 9}, "M1 M1", "M M", Missing{})
	if len(res.Hits) == 2 && (res.Hits[0].Call != first || res.Hits[1].Call != second) {
		t.Errorf("hits = %+v, want them in the order of their columns", res.Hits)
	}
}

func TestCodeComesBeforeTests(t *testing.T) {
	outside := at("", 1, "outside")
	outside.Path = "/else/a_test.go"

	m := &memory{start: functions("a"), in: map[string][]lsp.Call{"a": {at("b_test.go", 1, "helper"), at("d.go", 1, "d"), outside, at("c.go", 2, "c")}}}
	test := func(rel string) bool { return strings.HasSuffix(rel, "_test.go") }

	wantWalk(context.Background(), t, m, Query{Depth: 2, Requests: 3, Test: test}, "outside1 c1 d1 helper1", "a c d",
		Missing{Hop: 2, Unasked: 1, Ended: ErrRequests})
}

func TestTheRequestsAreBounded(t *testing.T) {
	if MaxRequests != 200 || symbolLimit != 5000 || nameLimit != 256 || maxDepth != 3 || lookEvery != 1024 {
		t.Error("the bounds are not those of the spec")
	}

	// A graph twice as large asks no question more.
	for _, n := range []int{1000, 2000} {
		m := callersOf(map[string]string{"a": numbered(n)})
		res := walked(context.Background(), t, m, Query{Depth: 2, Requests: 201})

		if want := (Missing{Hop: 2, Unasked: n - 199, Ended: ErrRequests}); res.Missing != want || len(res.Hits) != n || res.Requests != 200 || len(m.asked) != 200 {
			t.Errorf("%d callers: %d hits, %d requests, %d questions, missing %+v; want %+v", n, len(res.Hits), res.Requests, len(m.asked), res.Missing, want)
		}
	}

	// All callers are there when nobody asks further.
	m := callersOf(map[string]string{"a": numbered(1000)})
	if res := walked(context.Background(), t, m, Query{Depth: 1, Requests: 1}); len(res.Hits) != 1000 || res.Missing != (Missing{}) {
		t.Errorf("%d hits, missing %+v; want 1000 and nothing", len(res.Hits), res.Missing)
	}

	for _, requests := range []int{0, -1} {
		res := wantWalk(context.Background(), t, callersOf(map[string]string{"a": "b"}), Query{Depth: 2, Requests: requests}, "", "", Missing{Hop: 1, Unasked: 1, Ended: ErrRequests})
		if res.Requests != 0 {
			t.Errorf("%d requests, want none", res.Requests)
		}
	}
}

func TestTheSymbolsAreBounded(t *testing.T) {
	lower(t, &symbolLimit, 3)

	// Reached exactly. Known symbols behind the last new one do not count.
	wantWalk(context.Background(), t, callersOf(map[string]string{"a": "b c d b"}), Query{Depth: 1, Requests: 9}, "b1 c1 d1", "a", Missing{})
	wantWalk(context.Background(), t, callersOf(map[string]string{"a": "b c d e f"}), Query{Depth: 1, Requests: 9}, "b1 c1 d1", "a", Missing{Hop: 1, Unasked: 1, Ended: ErrSymbols})

	// In the middle of the answer about b; c is behind it.
	wantWalk(context.Background(), t, callersOf(map[string]string{"a": "b c", "b": "d e"}), Query{Depth: 2, Requests: 9}, "b1 c1 d2", "a b", Missing{Hop: 2, Unasked: 2, Ended: ErrSymbols})
}

func TestALargeAnswer(t *testing.T) {
	m := callersOf(map[string]string{"a": numbered(100_000)})

	res := walked(context.Background(), t, m, Query{Depth: 3, Requests: 9})
	if want := (Missing{Hop: 1, Unasked: 1, Ended: ErrSymbols}); len(res.Hits) != 5000 || res.Missing != want || res.Requests != 1 {
		t.Errorf("%d hits, %d requests, missing %+v; want 5000, 1 and %+v", len(res.Hits), res.Requests, res.Missing, want)
	}

	same := &memory{start: functions("a"), in: map[string][]lsp.Call{"a": slices.Repeat(functions("b"), 100_000)}}
	wantWalk(context.Background(), t, same, Query{Depth: 1, Requests: 9}, "b1", "a", Missing{})
}

func TestTheLengthOfAName(t *testing.T) {
	x := strings.Repeat("x", 256)

	for name, want := range map[string]string{x: x, x + "x": x, x[:255] + "ä": x[:255], x[:254] + "ä": x[:254] + "ä"} {
		m := &memory{start: functions("a"), in: map[string][]lsp.Call{"a": {at("b.go", 1, name)}}}
		if res := walked(context.Background(), t, m, Query{Depth: 1, Requests: 1}); len(res.Hits) != 1 || res.Hits[0].Name != want {
			t.Errorf("a name of %d bytes becomes %+v, want one of %d bytes", len(name), res.Hits, len(want))
		}
	}

	// Two names at one place that agree up to there are one.
	m := &memory{start: functions("a"), in: map[string][]lsp.Call{"a": {at("b.go", 1, x+"1"), at("b.go", 1, x+"2")}}}
	if res := walked(context.Background(), t, m, Query{Depth: 1, Requests: 1}); len(res.Hits) != 1 {
		t.Errorf("%d hits, want one", len(res.Hits))
	}

	// A start with a long name that calls itself is still the start.
	own := []lsp.Call{at("a.go", 1, x+"1")}
	m = &memory{start: own, in: map[string][]lsp.Call{x + "1": own}}
	wantWalk(context.Background(), t, m, Query{Depth: 2, Requests: 9}, x+"1", x+"1", Missing{})
}

// countdown is a context that is over after a number of looks at it.
type countdown struct {
	context.Context

	left atomic.Int64
}

func countdownFrom(looks int) *countdown {
	c := &countdown{Context: context.Background()}
	c.left.Store(int64(looks))

	return c
}

func (c *countdown) Err() error {
	if c.left.Add(-1) < 0 {
		return context.Canceled
	}

	return nil
}

// The looks are: at the start, before the question about a, before and after Follow for b and for c, before the
// questions about b and about c.
func TestTheContextEndsAtEachLook(t *testing.T) {
	calls := map[string]string{"a": "b c", "b": "d", "c": "e"}
	all := func(context.Context, string) bool { return true }

	if _, err := Walk(countdownFrom(0), callersOf(calls), lsp.Position{}, Query{Root: "/root", Depth: 2, Requests: 9, Follow: all}); !errors.Is(err, context.Canceled) {
		t.Errorf("without a look: %v, want the error of the context", err)
	}

	for looks, c := range []struct {
		hits, asked  string
		hop, unasked int
	}{
		1: {"", "", 1, 1},
		2: {"b1 c1", "a", 2, 2},
		3: {"b1 c1", "a", 2, 2},
		4: {"b1 c1", "a", 2, 2},
		5: {"b1 c1", "a", 2, 2},
		6: {"b1 c1", "a", 2, 2},
		7: {"b1 c1 d2", "a b", 2, 1},
		8: {"b1 c1 d2 e2", "a b c", 0, 0},
	} {
		if looks == 0 {
			continue
		}

		missing := Missing{Hop: c.hop, Unasked: c.unasked}
		if c.hop > 0 {
			missing.Ended = context.Canceled
		}

		t.Run(strconv.Itoa(looks), func(t *testing.T) {
			res := wantWalk(countdownFrom(looks), t, callersOf(calls), Query{Depth: 2, Requests: 9, Follow: all}, c.hits, c.asked, missing)
			if want := len(strings.Fields(c.asked)); res.Requests != want {
				t.Errorf("%d requests, want %d", res.Requests, want)
			}
		})
	}
}

func TestTheContextEndsWhileAnAnswerIsTaken(t *testing.T) {
	ended := Missing{Hop: 1, Unasked: 1, Ended: context.Canceled}

	// Two looks come before the answer.
	for looks, c := range map[int]struct {
		hits    int
		missing Missing
	}{2: {1024, ended}, 3: {2048, ended}, 4: {3000, Missing{}}} {
		m := callersOf(map[string]string{"a": numbered(3000)})

		res := walked(countdownFrom(looks), t, m, Query{Depth: 1, Requests: 9})
		if len(res.Hits) != c.hits || res.Missing != c.missing {
			t.Errorf("after %d looks: %d hits, missing %+v; want %d and %+v", looks, len(res.Hits), res.Missing, c.hits, c.missing)
		}
	}
}

// The looks are: at the start, two while 3,000 entries of Prepare are read, before the first question.
func TestTheContextEndsWhileTheStartsAreRead(t *testing.T) {
	for looks, ended := range map[int]error{1: context.Canceled, 2: context.Canceled, 3: context.Canceled, 4: ErrRequests} {
		m := &memory{start: functions(numbered(3000))}

		wantWalk(countdownFrom(looks), t, m, Query{Depth: 1}, "", "", Missing{Hop: 1, Unasked: 3000, Ended: ended})
	}
}

func TestTheContextEndsAroundAQuestion(t *testing.T) {
	calls := map[string]string{"a": "b c", "b": "d", "c": "e"}
	gone := fmt.Errorf("%w: files changed", lsp.ErrGone)

	for name, c := range map[string]struct {
		err      error // of the question about b
		hits     string
		unasked  int
		requests int
	}{
		"behind an answer":               {nil, "b1 c1 d2", 1, 2},
		"during a question":              {fmt.Errorf("callers: %w", context.Canceled), "b1 c1", 2, 2},
		"with another error":             {errors.New("broken"), "b1 c1", 2, 2},
		"when the state is gone as well": {gone, "b1 c1", 2, 1},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			m := callersOf(calls)
			m.errs = map[string]error{"b": c.err}
			m.during = func(name string) {
				if name == "b" {
					cancel()
				}
			}

			res := wantWalk(ctx, t, m, Query{Depth: 2, Requests: 9}, c.hits, "a b", Missing{Hop: 2, Unasked: c.unasked, Ended: context.Canceled})
			if res.Requests != c.requests {
				t.Errorf("%d requests, want %d", res.Requests, c.requests)
			}
		})
	}
}

func TestAFailedQuestionDoesNotEndTheWalk(t *testing.T) {
	for _, failure := range []error{&lsp.RPCError{Code: -32000, Message: "no package"}, errors.New("broken")} {
		m := callersOf(map[string]string{"a": "b c d", "d": "e", "e": "f"})
		m.errs = map[string]error{"b": failure, "c": errors.New("the second one")}

		res := wantWalk(context.Background(), t, m, Query{Depth: 3, Requests: 9}, "b1 c1 d1 e2 f3", "a b c d e", Missing{Hop: 2, Failed: 2, Failure: failure})
		if res.Requests != 5 {
			t.Errorf("%d requests, want 5", res.Requests)
		}
	}
}

// The hop is the first one that can lack symbols, and what failed is not unasked.
func TestAFailureKeepsItsHopWhenTheWalkEndsLater(t *testing.T) {
	failure := errors.New("broken")
	m := &memory{start: functions("a b"), in: graphOf(map[string]string{"b": "c d e"}), errs: map[string]error{"a": failure}}

	wantWalk(context.Background(), t, m, Query{Depth: 2, Requests: 3}, "c1 d1 e1", "a b c",
		Missing{Hop: 1, Unasked: 2, Ended: ErrRequests, Failed: 1, Failure: failure})
}

func TestAStateThatIsGoneEndsTheWalk(t *testing.T) {
	gone := fmt.Errorf("%w: files changed", lsp.ErrGone)
	m := callersOf(map[string]string{"a": "b c d", "b": "e", "d": "f"})
	m.errs = map[string]error{"c": gone}

	res := wantWalk(context.Background(), t, m, Query{Depth: 3, Requests: 9}, "b1 c1 d1 e2", "a b c", Missing{Hop: 2, Unasked: 2, Ended: gone})
	if res.Requests != 2 {
		t.Errorf("%d requests, want 2: the refused one does not count", res.Requests)
	}
}
