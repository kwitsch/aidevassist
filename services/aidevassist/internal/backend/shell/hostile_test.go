package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mvdan.cc/sh/v3/syntax"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
)

// The tests with hostile input compare how often a hostile form and a quarter of it look at the context. A
// quarter of the depth or the links at the same size gives about the same for linear work and four times as much
// for quadratic work; a quarter of the size gives four times and sixteen times as much.
//
// The limit lies between what the code gives and what quadratic work gives that hides behind linear work. The code
// gives up to 1.6 times for the depth and 5.0 times for the size, mostly 1.0 and 4.0; the rest is the rounding of
// small counts. A look at every symbol for every use gives 10.9 times for the size with the race detector.
const (
	apart = 4
	limit = 2.0 // for each unit of size, so 8 times for the whole of a file against a quarter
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
// every machine and with the race detector. growth is how much larger the linear work of full is.
func wantSteps(t *testing.T, what string, growth float64, full, part func(ctx context.Context)) {
	t.Helper()

	count := func(work func(ctx context.Context)) int {
		ctx := endless()
		work(ctx)

		return ctx.looked()
	}

	large, small := count(full), count(part)
	if small == 0 {
		t.Fatalf("%s: no loop looks at the context, so there is nothing to compare", what)
	}

	ratio := float64(large) / float64(small)
	t.Logf("%s: %d and %d looks, ratio %.2f, limit %.1f", what, large, small, ratio, limit*growth)

	if ratio > limit*growth {
		t.Errorf("%s: %d looks at the context, %d for a quarter: %.1f times as many", what, large, small, ratio)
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

// form is a hostile form of a file. A deep one is a line as deep or as chained as it can be, as often as it has
// room. A long one fills the file once, so that a name in it that holds a number has only one definition.
type form struct {
	most int // the depth or the links of a deep form, the parts of a long one
	line func(n int) string
	long bool
}

// texts returns the file, one of the same size with a quarter of the depth, the links or the length of a line, and
// a quarter of the file.
func (f form) texts(size int) (full, flat, small string) {
	line, short := f.line(f.most), f.line(f.most/apart)
	if f.long {
		return line, strings.Repeat(short, apart), short
	}

	times := max(size/apart/len(line), 1)

	return strings.Repeat(line, times*apart), strings.Repeat(short, times*apart*apart), strings.Repeat(line, times)
}

func hostileFiles(size int) map[string]form {
	return map[string]form{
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
		"one line of calls":                {long: true, most: size / 2, line: chain("", "a;", "")},
		"one line of names":                {long: true, most: size / 8, line: func(n int) string { return numbered("a%d;", n) + "\n" }},
		"one line of expansions":           {long: true, most: size / 3, line: chain(": ", "$a ", "")},
		"assignments":                      {long: true, most: size / 4, line: chain("", "a=1;", "")},
		"here-documents on one line":       {long: true, most: size / 8, line: func(n int) string { return strings.Repeat("a<<E;", n) + "\n" + strings.Repeat("E\n", n) }},
		"wide characters":                  {long: true, most: size / 16, line: chain("", ": 😀 é $a;", "")},
		"source":                           {long: true, most: size / 12, line: func(n int) string { return numbered(". d/%d.sh;", n) + "\n" }},
		"local variables of the outermost function, declared in the innermost": {most: scaled(4992), line: func(n int) string {
			return deepFunctions(n, numbered("local a%d;", n/6), strings.Repeat(numbered("export a%d;", n/6), 8))
		}},
		"local variables of the outermost function, used in the innermost": {most: scaled(4992), line: func(n int) string {
			return deepFunctions(n, numbered("local a%d;", n/6), ": "+strings.Repeat(numbered("$a%d ", n/6), 8)+"; ")
		}},
		// Many definitions and uses in one file.
		"functions and their calls": {long: true, most: size / 32, line: func(n int) string { return numbered("f%[1]d() { f%[1]d; a; f%[1]d; b; }\n", n) }},
		"variables and their uses":  {long: true, most: size / 32, line: func(n int) string { return numbered("X%[1]d=1; : $X%[1]d $X%[1]d $X%[1]d\n", n) }},
	}
}

func TestHostileFiles(t *testing.T) {
	t.Parallel()
	deadline(t)

	size := scaled(64 << 10)

	for name, c := range hostileFiles(size) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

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

			full, flat, small := c.texts(size)

			wantSteps(t, "depth", 1, read(full), read(flat))
			wantSteps(t, "size", apart, read(full), read(small))
		})
	}
}

// Node.End and Node.Pos go down to the last or the first child, so they are linear in the depth of a tree, and no
// look at the context sees that. No file of the package names a method End or Pos; the type syntax.Pos is no method.
func TestNoNodeIsAskedForItsPlace(t *testing.T) {
	set := token.NewFileSet()

	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}

	read := 0

	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}

		tree, err := parser.ParseFile(set, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}

		read++

		ast.Inspect(tree, func(n ast.Node) bool {
			s, ok := n.(*ast.SelectorExpr)
			if !ok || s.Sel.Name != "End" && s.Sel.Name != "Pos" {
				return true
			}

			if of, ok := s.X.(*ast.Ident); !ok || of.Name != "syntax" {
				t.Errorf("%s: %s of a node is linear in the depth below it; use closing or a field of the node", set.Position(s.Pos()), s.Sel.Name)
			}

			return true
		})
	}

	if read < 4 {
		t.Errorf("%d files read, so this shows nothing", read)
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

// The largest forms of a use far below its declaration: every step from a use to the functions around it would be
// one of 4,999, for 77,000 uses. Nothing is compared here, the deadline is enough.
func TestTheLargestDepthOfLocalVariables(t *testing.T) {
	t.Parallel()
	deadline(t)

	for name, innermost := range map[string]string{"declared": numbered("export a%d;", 77_000), "used": ": " + numbered("$a%d ", 77_000) + "; "} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f, err := extract(context.Background(), []byte(deepFunctions(4999, numbered("local a%d;", 77_000), innermost)))
			if err != nil || f.broken || len(f.funcs) != 4999 {
				t.Fatalf("%v; want 4,999 functions", err)
			}

			local := 0

			for _, m := range f.marks {
				if (m.kind == furtherUse || m.kind == expansion) && m.fn == 4998 && m.in == 0 {
					local++
				}
			}

			if local != 77_000 {
				t.Errorf("%d uses name a variable of the outermost function, want 77,000", local)
			}
		})
	}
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
	ends := func(looks int) (behind int, err error) {
		ctx := endless()
		reading = func(_ context.Context, text []byte) io.Reader {
			return &endReader{bytes.NewReader(text), len(text), func() { ctx.left.Store(int64(looks)) }}
		}

		_, err = extract(ctx, []byte(text))

		return looks - int(ctx.left.Load()), err
	}

	all, err := ends(math.MaxInt32)
	if err != nil || all < 20 {
		t.Fatalf("%d looks behind the reading, %v; the work is too short to show anything", all, err)
	}

	for _, looks := range []int{0, 1, all / 2, all - 1} {
		if behind, err := ends(looks); !errors.Is(err, context.Canceled) || behind != looks+1 {
			t.Errorf("the context ended after %d of %d looks: %v after %d looks", looks, all, err, behind)
		}
	}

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
	growth    float64 // of the linear work from a quarter of the root to the whole one
	want      func(n int) answers
}

func TestHostileRoots(t *testing.T) {
	t.Parallel()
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
		"files that all read each other": {2 * apart * width, func(n int) map[string]string {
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
		// The same number of functions, n of them inside each other, each on its own line.
		"functions inside each other": {depth, func(n int) map[string]string {
			return map[string]string{"a.sh": strings.Repeat("f() { local x\n"+strings.Repeat("f() { : $x; f\n", n-1)+strings.Repeat("} ", n)+"\n", depth/n)}
		}, []question{
			{"a.sh", "f", 1, func(n int) answers { return answers{depth, depth - depth/n, depth - depth/n, depth} }},
			{"a.sh", "x", apart, func(n int) answers { return answers{1, n - 1, 0, 0} }},
		}},
		"a function with calls to many names": {scaled(100_000), func(n int) map[string]string {
			return map[string]string{"a.sh": "main() {\n" + numbered("c%d\n", n) + "}\n", "b.sh": numbered("c%d() { :; }\n", n/2)}
		}, []question{
			{"a.sh", "main", apart, func(n int) answers { return answers{1, 0, 0, n / 2} }},
			{"a.sh", "c0", apart, func(int) answers { return answers{1, 1, 1, 0} }},
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			full, part := loaded(t, c.files(c.most)), loaded(t, c.files(c.most/apart))

			for _, q := range c.ask {
				for method := range methods(full.asked()) {
					ask := func(s *state, n int) func(ctx context.Context) {
						pos, a := s.first(t, q.rel, q.name), q.want(n)
						want := map[string]int{"Definition": a.definition, "References": a.references, "Incoming": a.incoming, "Outgoing": a.outgoing}[method]

						return func(ctx context.Context) {
							if got, err := methods(s.asked())[method](ctx, pos); err != nil || got != want {
								t.Fatalf("%s of %s in %s: %d results, %v; want %d", method, q.name, q.rel, got, err, want)
							}
						}
					}

					wantSteps(t, method+" of "+q.name+" in "+q.rel, q.growth, ask(full, c.most), ask(part, c.most/apart))
				}
			}
		})
	}
}

// The end of the context ends an answer soon, whatever the root.
func TestAnAnswerOverAHostileRootEndsWithTheContext(t *testing.T) {
	t.Parallel()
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

		// The state keeps the path of every file that got into an answer, so it shows a loop that goes on. The
		// first n steps only find out which files count; the fifth look comes a little behind them.
		h := s.asked()
		if _, err := methods(h)[name](countdownFrom(4), pos); !errors.Is(err, context.Canceled) {
			t.Errorf("%s: %v; want the error of the context", name, err)
		}

		used := 0

		for i := range h.state.paths {
			if h.state.paths[i].Load() != nil {
				used++
			}
		}

		if used == 0 || used > n/2 {
			t.Errorf("%s has used %d of %d files at the end of the context; want some, but not most", name, used, n)
		}
	}
}

// allocated returns the bytes that a work allocates, whether they are free again or not. No other test runs next to
// one that is not parallel.
func allocated(work func()) int {
	var before, after runtime.MemStats

	runtime.ReadMemStats(&before)
	work()
	runtime.ReadMemStats(&after)

	return int(after.TotalAlloc - before.TotalAlloc)
}

// No look at the context sees what a step copies or clears.
func TestTheFilesNearNeedLittleMemory(t *testing.T) {
	const lines, files = 20_000, 8000

	deep := strings.Repeat(strings.Repeat("d", 199)+"/", 17) + "a.sh"

	s := loaded(t, map[string]string{deep: numbered(". d/%d.sh\n", lines/2) + numbered(". ../%d.sh\n", lines/2)})
	if got := allocated(func() { s.sourced(&steps{ctx: context.Background()}, 0) }); got > lines*64 {
		t.Errorf("%d bytes for %d source lines in a directory of %d bytes", got, lines, len(deep))
	}

	texts := map[string]string{"z.sh": defined}
	for i := range files {
		texts[fmt.Sprintf("%d.sh", i)] = ". ./0.sh\nf\n"
	}

	s = loaded(t, texts)
	h, pos := s.asked(), s.first(t, "z.sh", "f")

	got := allocated(func() {
		if locs, err := h.References(context.Background(), pos); err != nil || len(locs) != files {
			t.Errorf("%d references, %v; want %d", len(locs), err, files)
		}
	})
	if got > files*files/2 {
		t.Errorf("%d bytes for the references in %d files", got, files)
	}

	t.Logf("%d bytes for each file", got/files)
}

// The definitions of a name are steps too, also when no function calls anything.
func TestDefinitionsWithoutACallAreCounted(t *testing.T) {
	t.Parallel()

	s := loaded(t, map[string]string{"a.sh": strings.Repeat("f() { a=1; }\n", 4*looks)})
	ctx := endless()

	if got, err := s.asked().Outgoing(ctx, s.first(t, "a.sh", "f")); err != nil || len(got) != 0 || ctx.looked() < 4 {
		t.Errorf("%d callees, %v after %d looks; want none after 4 or more", len(got), err, ctx.looked())
	}
}

// TestTimesOfHostileInput compares times, for work that no look at the context sees, such as a search without one.
// It is for an idle machine: other processes change the ratios.
func TestTimesOfHostileInput(t *testing.T) {
	if os.Getenv("AIDEVASSIST_TIMING") == "" {
		t.Skip("AIDEVASSIST_TIMING is not set")
	}

	for name, size := range map[string]int{
		"pipes": 256 << 10, "functions behind an operator": 256 << 10, "functions and their calls": 1 << 20,
		"local variables of the outermost function, used in the innermost": 256 << 10,
	} {
		full, flat, small := hostileFiles(size)[name].texts(size)
		wantTime(t, name+", depth", 1, behindTheParser(t, full), behindTheParser(t, flat))
		wantTime(t, name+", size", apart, behindTheParser(t, full), behindTheParser(t, small))
	}

	full, part := loaded(t, oneName(20_000)), loaded(t, oneName(20_000/apart))

	for method := range methods(full.asked()) {
		ask := func(s *state) func() []time.Duration {
			pos := s.first(t, "z.sh", "f")

			return func() []time.Duration {
				work, start := methods(s.asked())[method], time.Now()

				if _, err := work(context.Background(), pos); err != nil {
					t.Fatal(err)
				}

				return []time.Duration{time.Since(start)}
			}
		}

		wantTime(t, method, apart, ask(full), ask(part))
	}
}

// wantTime compares each part of two works by the best of some runs, which take turns.
func wantTime(t *testing.T, what string, growth float64, full, part func() []time.Duration) {
	t.Helper()

	// A collection of garbage looks through the whole stack, which is what is deep here. So there is none while
	// one row is measured, and one in front of each row and pair of runs, when nothing is on the stack.
	defer debug.SetGCPercent(debug.SetGCPercent(-1))

	runtime.GC()

	large, small := full(), part()

	for range 10 {
		runtime.GC()

		for i, took := range full() {
			large[i] = min(large[i], took)
		}

		for i, took := range part() {
			small[i] = min(small[i], took)
		}
	}

	for i := range large {
		ratio := float64(large[i]) / float64(small[i])
		t.Logf("%s, part %d: %s and %s, ratio %.2f, limit %.1f", what, i, large[i], small[i], ratio, limit*growth)

		if ratio > limit*growth {
			t.Errorf("%s, part %d: %s, %s for a quarter: %.1f times as long", what, i, large[i], small[i], ratio)
		}
	}
}

// behindTheParser returns the work of extract without that of the parser, which would hide it from the clock: the
// walk over the trees, and the facts that are made of the marks.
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
		w := newWalker(context.Background(), []byte(text))

		for _, stmt := range trees {
			if err := w.statement(stmt); err != nil {
				t.Fatal(err)
			}
		}

		w.drain(true)

		walked := time.Now()

		if f, err := w.facts(); err != nil || len(f.marks) == 0 {
			t.Fatal("no marks", err)
		}

		return []time.Duration{walked.Sub(start), time.Since(walked)}
	}
}
