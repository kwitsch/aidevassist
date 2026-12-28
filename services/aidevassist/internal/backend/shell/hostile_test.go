package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mvdan.cc/sh/v3/syntax"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
)

// The tests with hostile input compare two inputs of the same bytes and the same uses: one as deep, as chained
// or as long in one line as it can be, and one that is a sixteenth of that and stands there sixteen times. Work
// in proportion to the input is about the same for both; work that is quadratic in the depth or the links is up
// to sixteen times as much. Where the linear work itself grows with a root, its growth comes on top.
const (
	apart = 16
	limit = 2.5
	// deepLimit is for the clock where a deep stack or a full cache alone make up to twice the time.
	deepLimit = 4
)

// deadline ends the whole run when a test takes too long: work that does not end cannot be stopped.
func deadline(t *testing.T) {
	t.Helper()

	timer := time.AfterFunc(120*time.Second, func() { panic(t.Name() + " takes too long") })
	t.Cleanup(func() { timer.Stop() })
}

// scaled makes an input smaller for the race detector.
func scaled(n int) int {
	if raced {
		return n / 4
	}

	return n
}

// endless is a context that does not end and counts the looks at it.
func endless() *countdown { return countdownFrom(math.MaxInt32) }

func (c *countdown) looked() int { return math.MaxInt32 - int(c.left.Load()) }

// wantSteps compares the looks at the context, one for 1,024 steps of the loops that look. They are the same on
// every machine and with the race detector.
func wantSteps(t *testing.T, growth float64, full, part func(ctx context.Context)) {
	t.Helper()

	count := func(work func(ctx context.Context)) int {
		ctx := endless()
		work(ctx)

		return ctx.looked()
	}

	large, small := count(full), count(part)
	if small == 0 {
		t.Fatal("no loop looks at the context, so there is nothing to compare")
	}

	ratio := float64(large) / float64(small)
	t.Logf("steps: %d and %d looks, ratio %.2f, limit %.1f", large, small, ratio, limit*growth)

	if ratio > limit*growth {
		t.Errorf("%d looks at the context, %d for the harmless form: %.1f times as many", large, small, ratio)
	}
}

// clocked is a part of some work and how many times as long it may take.
type clocked struct {
	name  string
	limit float64
}

// wantTime compares the time, for the work that no look at the context sees. A work returns the time of each of
// its parts for one run, so that what it prepares does not count. The runs take turns and the best ones count;
// when they are too far apart there are more of them, because another process can only make a run slower.
func wantTime(t *testing.T, growth float64, parts []clocked, full, part func() []time.Duration) {
	t.Helper()

	// A collection of garbage looks through the whole stack, which is what is deep here.
	defer debug.SetGCPercent(debug.SetGCPercent(-1))

	// best keeps the shortest time of each part. Work that is too short for the clock runs several times.
	best := func(known []time.Duration, work func() []time.Duration) {
		sums, all, n := make([]time.Duration, len(parts)), time.Duration(0), time.Duration(0)

		for ; all < 2*time.Millisecond; n++ {
			for i, took := range work() {
				sums[i] += took
				all += took
			}
		}

		for i, sum := range sums {
			known[i] = min(known[i], sum/n)
		}
	}

	large, small := slices.Repeat([]time.Duration{math.MaxInt64}, len(parts)), slices.Repeat([]time.Duration{math.MaxInt64}, len(parts))

	// over returns the largest share of a limit that a part takes; above 1 it is over it.
	over := func() (share float64) {
		for i, p := range parts {
			share = max(share, float64(large[i])/float64(small[i])/(p.limit*growth))
		}

		return share
	}

	// Nothing but the work itself makes the best of three runs take twice the limit.
	for i := 0; i < 3 || i < 12 && over() > 1 && over() < 2; i++ {
		best(large, full)
		best(small, part)
	}

	for i, p := range parts {
		ratio, most := float64(large[i])/float64(small[i]), p.limit*growth
		t.Logf("time: %s: %s and %s, ratio %.2f, limit %.1f", p.name, large[i], small[i], ratio, most)

		if ratio > most {
			t.Errorf("%s: %s, %s for the harmless form: %.1f times as long", p.name, large[i], small[i], ratio)
		}
	}
}

// chained is how many links a chain has: the parser refuses more than 10,000 levels.
const chained = 4864

// chain returns a line with n links.
func chain(front, link, end string) func(n int) string { return nest(front, link, end, "") }

// nest returns a line with n times left and right around the middle.
func nest(front, left, middle, right string) func(n int) string {
	return func(n int) string { return front + strings.Repeat(left, n) + middle + strings.Repeat(right, n) + "\n" }
}

func numbered(format string, n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, format, i)
	}

	return b.String()
}

// deepFunctions is a script of functions inside each other; the parser accepts 4,999.
func deepFunctions(depth int, outermost, innermost string) string {
	return "f(){ " + outermost + strings.Repeat("f(){ ", depth-1) + innermost + strings.Repeat("} ", depth) + "\n"
}

func TestHostileFiles(t *testing.T) {
	deadline(t)

	// The looks of the reader would only hide those of the walk.
	old := reading
	t.Cleanup(func() { reading = old })

	reading = func(_ context.Context, text []byte) io.Reader { return bytes.NewReader(text) }

	size := scaled(64 << 10)

	for name, c := range map[string]struct {
		most int // the depth, the links or what stands on one line
		line func(n int) string

		growth float64 // of the linear work, 1 when it is not set
		always bool    // the clock compares it with the race detector too
	}{
		"subshells":              {most: scaled(3008), line: nest("", "( ", "a", " )")},
		"blocks":                 {most: scaled(3008), line: nest("", "{ ", "a; ", "} ")},
		"substitutions":          {most: scaled(3008), line: nest("", "$(", "a", ")")},
		"pipes":                  {most: scaled(chained), line: chain("", "a|", "a")},
		"lists":                  {most: scaled(chained), line: chain("", "a&&", "a")},
		"sums":                   {most: scaled(chained), line: chain("echo $((", "1+", "1))")},
		"assignments in a chain": {most: scaled(chained), line: chain("((", "a=", "1))")},
		"signs":                  {most: scaled(chained), line: chain("((", "- ", "a))")},
		"time":                   {most: scaled(chained), line: chain("", "time ", "a")},
		"negations":              {most: scaled(chained), line: chain("[[ ", "! ", "$a ]]")},
		// Three levels for each link: the parser accepts 3,333.
		"functions behind an operator":     {most: scaled(2944), line: chain("", "f() { a; } || ", "f() { a; }")},
		"functions as bodies":              {most: scaled(chained), line: chain("", "f() ", "{ a; }")},
		"here-documents inside each other": {most: scaled(960), line: func(n int) string { return nest("", "cat <<E; $(", "a", ")")(n) + strings.Repeat("E\n", n) }},
		"one line of calls":                {most: size / 2, line: chain("", "a;", "")},
		// The names are sorted, and here they are sixteen times as many.
		"one line of names":          {most: size / 8, line: func(n int) string { return numbered("a%d;", n) + "\n" }, growth: 2.5},
		"one line of expansions":     {most: size / 3, line: chain(": ", "$a ", "")},
		"assignments":                {most: size / 4, line: chain("", "a=1;", "")},
		"here-documents on one line": {most: size / 8, line: func(n int) string { return strings.Repeat("a<<E;", n) + "\n" + strings.Repeat("E\n", n) }},
		"wide characters":            {most: size / 16, line: chain("", ": 😀 é $a;", "")},
		"source":                     {most: size / 12, line: func(n int) string { return numbered(". d/%d.sh;", n) + "\n" }},
		"local variables of the outermost function, declared in the innermost": {most: scaled(4992), line: func(n int) string {
			return deepFunctions(n, numbered("local a%d;", n/6), strings.Repeat(numbered("export a%d;", n/6), scaled(12)))
		}},
		"local variables of the outermost function, used in the innermost": {most: 4992, line: func(n int) string {
			return deepFunctions(n, numbered("local a%d;", n/6), ": "+strings.Repeat(numbered("$a%d ", n/6), scaled(12))+"; ")
		}, always: true},
	} {
		t.Run(name, func(t *testing.T) {
			line, short := c.line(c.most), c.line(c.most/apart)
			times := max(size/len(line), 1)
			full, part := strings.Repeat(line, times), strings.Repeat(short, times*apart)
			growth := max(c.growth, 1)

			read := func(text string) func(ctx context.Context) {
				return func(ctx context.Context) {
					f, err := extract(ctx, []byte(text))
					if err != nil {
						t.Fatal(err)
					}

					if f.broken || len(f.marks) == 0 {
						t.Fatal("the file does not parse, so this shows nothing")
					}
				}
			}

			wantSteps(t, growth, read(full), read(part))

			// With the race detector the clock would take too long for every row. The steps are compared there; what
			// they do not see in a walk, such as a look at every node above, only a run without it notices.
			if !raced || c.always {
				wantTime(t, growth, []clocked{{"walk", deepLimit}, {"lists", limit}}, behindTheParser(t, full), behindTheParser(t, part))
			}
		})
	}
}

// behindTheParser returns the work of extract without that of the parser, which would hide it from the clock: the
// walk over the trees, and the lists that are made of the marks.
func behindTheParser(t *testing.T, text string) func() []time.Duration {
	t.Helper()

	var trees []*syntax.Stmt

	for stmt, err := range syntax.NewParser().StmtsSeq(strings.NewReader(text)) {
		if err != nil {
			t.Fatal(err)
		}

		trees = append(trees, stmt)
	}

	return func() []time.Duration {
		start := time.Now()
		w := &walker{steps: steps{ctx: context.Background()}, text: []byte(text), ids: map[string]int32{}, known: map[string]bool{}, stack: []frame{{fn: none, span: none}}}

		for _, stmt := range trees {
			syntax.Walk(stmt, w.visit)
			w.drain(false)
		}

		w.drain(true)

		walked := time.Now()

		if err := w.settle(); err != nil {
			t.Fatal(err)
		}

		w.place()

		if f, err := w.build(); err != nil || len(f.marks) == 0 {
			t.Fatal("no marks", err)
		}

		return []time.Duration{walked.Sub(start), time.Since(walked)}
	}
}

// The parser itself refuses what is nested deeper, without a stack that overflows.
func TestTooDeepIsBroken(t *testing.T) {
	t.Parallel()
	deadline(t)

	for name, text := range map[string]string{
		"subshells": nest("", "( ", "a", " )")(20_000), "pipes": chain("", "a|", "a")(20_000), "functions": deepFunctions(5001, "", "a; "),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			if f, err := extract(context.Background(), []byte(text)); err != nil || !f.broken {
				t.Errorf("%+v, %v; want a broken file", f, err)
			}
		})
	}
}

// ending is a context that ends after some looks and notes when that was seen first.
type ending struct {
	*countdown

	seen time.Time
}

func (e *ending) Err() error {
	err := e.countdown.Err()
	if err != nil && e.seen.IsZero() {
		e.seen = time.Now()
	}

	return err
}

// The loops count on over for the end of their work, so it stays with its first answer.
func TestTheStepsStayOver(t *testing.T) {
	ctx := countdownFrom(2)
	work := steps{ctx: ctx}

	for step := 1; step <= 5*looks; step++ {
		if got, want := work.over(), step >= 3*looks; got != want {
			t.Fatalf("step %d: over is %t, want %t", step, got, want)
		}
	}

	if left := ctx.left.Load(); left != -1 || !errors.Is(work.err, context.Canceled) {
		t.Errorf("%d looks behind the end, %v; want none and the error of the context", -1-left, work.err)
	}
}

// wantSoon compares the time from the first look that sees the end of a context to the return with that of the
// whole work. A loop that notes the end and runs on looks no more often, so the looks alone do not show it.
func wantSoon(t *testing.T, what string, whole, rest func() time.Duration) {
	t.Helper()

	all, behind := time.Duration(math.MaxInt64), time.Duration(math.MaxInt64)

	for i := 0; i < 3 || i < 12 && behind > all/8; i++ {
		all, behind = min(all, whole()), min(behind, rest())
	}

	t.Logf("%s: %s in all, %s behind the end of the context, limit %s", what, all, behind, all/8)

	if behind > all/8 {
		t.Errorf("%s goes on for %s behind the end of the context, the whole work takes %s", what, behind, all)
	}
}

// endReader calls end with the last byte. The parser asks for more only behind the last statement, when the walk
// over its tree is done.
type endReader struct {
	io.Reader

	left int
	end  func()
}

func (r *endReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)

	if r.left -= n; n > 0 && r.left == 0 {
		r.end()
	}

	return n, err
}

func TestTheWorkBehindTheParseEndsWithTheContext(t *testing.T) {
	deadline(t)

	text := deepFunctions(scaled(4992), numbered("local a%d;", scaled(8000)), numbered("export a%d;", scaled(8000)))

	old := reading
	t.Cleanup(func() { reading = old })

	// extract itself is asked: a method looks at the context once more at its end, whatever extract did. The
	// context ends after some looks behind the end of the reading.
	ends := func(looks int) (behind int, took time.Duration, err error) {
		ctx := &ending{countdown: endless()}

		var read time.Time

		reading = func(_ context.Context, text []byte) io.Reader {
			return &endReader{bytes.NewReader(text), len(text), func() {
				ctx.left.Store(int64(looks))
				read = time.Now()
			}}
		}

		_, err = extract(ctx, []byte(text))
		if err != nil {
			read = ctx.seen
		}

		return looks - int(ctx.left.Load()), time.Since(read), err
	}

	all, _, err := ends(math.MaxInt32)
	if err != nil || all < 20 {
		t.Fatalf("%d looks behind the reading, %v; the work is too short to show anything", all, err)
	}

	for _, looks := range []int{0, 1, all / 2, all - 1} {
		if behind, _, err := ends(looks); !errors.Is(err, context.Canceled) || behind != looks+1 {
			t.Errorf("the context ended after %d of %d looks: %v after %d looks", looks, all, err, behind)
		}
	}

	took := func(looks int) func() time.Duration {
		return func() time.Duration {
			_, took, _ := ends(looks)

			return took
		}
	}

	wantSoon(t, "extract", took(math.MaxInt32), took(0))

	// A request that ends there leaves no place taken and nothing half read.
	h := openHandle(t, map[string]string{"a.sh": text})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	reading = func(ctx context.Context, text []byte) io.Reader { return &endReader{old(ctx, text), len(text), cancel} }

	if _, err := h.DocumentSymbols(ctx, filepath.Join(h.root, "a.sh")); !errors.Is(err, context.Canceled) || len(places)+len(large) != 0 {
		t.Errorf("%v, %d places taken; want the error of the context", err, len(places)+len(large))
	}

	reading = old

	if got, err := symbols(t, h, "a.sh"); err != nil || len(got) == 0 {
		t.Errorf("the next call: %d symbols, %v", len(got), err)
	}
}

// loaded returns the state of a root with these files, without a file system. Files with the same text share
// their facts.
func loaded(t *testing.T, texts map[string]string) *state {
	t.Helper()

	files, known := make([]file, 0, len(texts)), map[string]*facts{}

	for _, rel := range slices.Sorted(maps.Keys(texts)) {
		text := texts[rel]

		if known[text] == nil {
			f, err := extract(context.Background(), []byte(text))
			if err != nil || f.broken {
				t.Fatalf("%s is not in the index: %v", rel, err)
			}

			known[text] = f
		}

		files = append(files, file{rel: rel, facts: known[text]})
	}

	s, err := newState(context.Background(), "/root", files)
	if err != nil {
		t.Fatal(err)
	}

	return s
}

// asked returns a handle for one request: it has the files of s, but nothing of what requests keep in a state.
func (s *state) asked() *Handle {
	h := NewIndex().Open(&fakeGit{}, s.root, nil)
	h.state = &state{
		root: s.root, files: s.files, index: s.index, cost: s.cost, funcs: s.funcs, vars: s.vars,
		sources: make([]atomic.Pointer[[]int32], len(s.files)), near: make([]atomic.Pointer[near], len(s.files)),
		paths: make([]atomic.Pointer[string], len(s.files)),
	}

	return h
}

// first returns the place of the first mark of a name in a file.
func (s *state) first(t *testing.T, rel, name string) lsp.Position {
	t.Helper()

	f := s.files[s.index[rel]].facts
	id, ok := f.id(name)
	at := slices.IndexFunc(f.marks, func(m mark) bool { return m.name == id })

	if !ok || at < 0 {
		t.Fatalf("%s does not hold %s", rel, name)
	}

	return position(s.asked(), rel, f.marks[at])
}

// oneName is a root whose files all define and use f and X, but for one that only uses them.
func oneName(n int) map[string]string {
	files := map[string]string{"z.sh": "f\n: $X\n"}
	for i := range n {
		files[fmt.Sprintf("%05d.sh", i)] = "f() { f; : $X; }\nX=1\nf\n: $X\n"
	}

	return files
}

// answers says how many results each method has.
type answers struct{ definition, references, incoming, outgoing int }

// question is a place in a root.
type question struct {
	rel, name string
	growth    float64 // of the linear work from a sixteenth of the root to the whole one
	want      func(n int) answers
}

func TestHostileRoots(t *testing.T) {
	deadline(t)

	uses, depth, width := scaled(16_000), scaled(4992), scaled(nearLimit)+1

	for name, c := range map[string]struct {
		most  int
		files func(n int) map[string]string
		ask   []question
	}{
		"one name that every file defines and uses": {scaled(8000), oneName, []question{
			{"00000.sh", "f", apart, func(int) answers { return answers{1, 3, 3, 1} }},
			{"00000.sh", "X", apart, func(int) answers { return answers{1, 3, 0, 0} }},
			// No definition is near, so all of them count.
			{"z.sh", "f", apart, func(n int) answers { return answers{n, 2*n + 1, 2*n + 1, n} }},
			{"z.sh", "X", apart, func(n int) answers { return answers{n, 2*n + 1, 0, 0} }},
		}},
		"files that all read each other": {apart * width, func(n int) map[string]string {
			files, all := map[string]string{"z.sh": "f() { :; }\nX=1"}, numbered(". %d.sh\n", width)
			for i := range n {
				files[fmt.Sprintf("%04d/%d.sh", i/width, i%width)] = all + "g() { f; }\n: $X"
			}

			return files
		}, []question{
			{"0000/0.sh", "f", apart, func(n int) answers { return answers{1, n, n, 0} }},
			{"0000/0.sh", "X", apart, func(n int) answers { return answers{1, n, 0, 0} }},
			{"0000/0.sh", "g", apart, func(int) answers { return answers{1, 0, 0, 1} }},
		}},
		// What a name means in a file is found out once, not for every use: n files are near.
		"a file that uses a name often and reads others": {nearLimit, func(n int) map[string]string {
			files := map[string]string{
				"a.sh": numbered(". %d.sh\n", n) + "main() {\n" + strings.Repeat("f\n", uses) + "}\n" + strings.Repeat(": $X\n", uses),
				"z.sh": "f() { :; }\nX=1",
			}
			for i := range nearLimit {
				files[fmt.Sprintf("%d.sh", i)] = ":"
			}

			return files
		}, []question{
			{"a.sh", "main", 1, func(int) answers { return answers{1, 0, 0, 1} }},
			{"z.sh", "f", 1, func(int) answers { return answers{1, uses, 1, 0} }},
			{"z.sh", "X", 1, func(int) answers { return answers{1, uses, 0, 0} }},
		}},
		// The same number of functions, n of them inside each other.
		"functions inside each other": {depth, func(n int) map[string]string {
			return map[string]string{"a.sh": strings.Repeat("f() { local x; "+strings.Repeat("f() { : $x; f; ", n-1)+strings.Repeat("} ", n)+"\n", depth/n)}
		}, []question{
			{"a.sh", "f", 1, func(n int) answers { return answers{depth, depth - depth/n, depth - depth/n, depth} }},
			{"a.sh", "x", apart, func(n int) answers { return answers{1, n - 1, 0, 0} }},
		}},
		"a function with calls to many names": {scaled(24_000), func(n int) map[string]string {
			return map[string]string{"a.sh": "main() {\n" + numbered("c%d\n", n) + "}\n", "b.sh": numbered("c%d() { :; }\n", n/2)}
		}, []question{
			{"a.sh", "main", apart, func(n int) answers { return answers{1, 0, 0, n / 2} }},
			{"a.sh", "c0", apart, func(int) answers { return answers{1, 1, 1, 0} }},
		}},
	} {
		t.Run(name, func(t *testing.T) {
			full, part := loaded(t, c.files(c.most)), loaded(t, c.files(c.most/apart))

			for _, q := range c.ask {
				for method := range methods(full.asked()) {
					ask := func(s *state, n int) func(ctx context.Context) []time.Duration {
						pos, a := s.first(t, q.rel, q.name), q.want(n)
						want := map[string]int{"Definition": a.definition, "References": a.references, "Incoming": a.incoming, "Outgoing": a.outgoing}[method]

						return func(ctx context.Context) []time.Duration {
							work := methods(s.asked())[method]
							start := time.Now()
							got, err := work(ctx, pos)
							took := time.Since(start)

							if err != nil || got != want {
								t.Fatalf("%s of %s in %s: %d results, %v; want %d", method, q.name, q.rel, got, err, want)
							}

							return []time.Duration{took}
						}
					}

					t.Run(method+" of "+q.name+" in "+q.rel, func(t *testing.T) {
						large, small := ask(full, c.most), ask(part, c.most/apart)

						wantSteps(t, q.growth, func(ctx context.Context) { large(ctx) }, func(ctx context.Context) { small(ctx) })
						// The search for the files that define a name counts no steps, so the clock compares the
						// answers with the race detector too.
						wantTime(t, q.growth, []clocked{{"answer", deepLimit}}, func() []time.Duration { return large(context.Background()) }, func() []time.Duration { return small(context.Background()) })
					})
				}
			}
		})
	}
}

// The end of the context ends an answer soon, whatever the root.
func TestAnAnswerOverAHostileRootEndsWithTheContext(t *testing.T) {
	deadline(t)

	const n = 4000

	s := loaded(t, oneName(n))
	pos := s.first(t, "z.sh", "f")

	for name := range methods(s.asked()) {
		ctx := endless()
		if got, err := methods(s.asked())[name](ctx, pos); err != nil || got < n {
			t.Fatalf("%s: %d results, %v", name, got, err)
		}

		all := ctx.looked()
		if all < 2*n/looks {
			t.Errorf("%s looks at the context %d times, which is too seldom", name, all)
		}

		// Behind the look that sees the end there is only the one at the end of the method.
		for _, after := range []int{0, 1, 2, all / 2, all - 1} {
			ctx := countdownFrom(after)
			got, err := methods(s.asked())[name](ctx, pos)

			if seen := after - int(ctx.left.Load()); got != 0 || !errors.Is(err, context.Canceled) || seen <= after || seen > after+2 {
				t.Errorf("%s ends after %d of %d looks: %d results, %v, %d looks", name, after, all, got, err, seen)
			}
		}

		// The first half of a definition only collects the files, so the end comes in the second one.
		took := func(looks int) func() time.Duration {
			return func() time.Duration {
				h, ctx, start := s.asked(), &ending{countdown: countdownFrom(looks)}, time.Now()

				if _, err := methods(h)[name](ctx, pos); err != nil {
					start = ctx.seen
				}

				return time.Since(start)
			}
		}

		wantSoon(t, name, took(math.MaxInt32), took(all/2))
	}
}
