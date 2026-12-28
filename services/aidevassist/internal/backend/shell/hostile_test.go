package shell

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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
		return n / 16
	}

	return n
}

// wantLinear runs work for a size and for four times that size. Short times say nothing.
func wantLinear(t *testing.T, size int, work func(size int)) {
	t.Helper()

	took := func(size int) time.Duration {
		start := time.Now()

		work(size)

		return time.Since(start)
	}

	small, large := took(size/4), took(size)
	if raced || large < time.Second {
		return
	}

	if large > 10*small || large > 20*time.Second {
		t.Errorf("%s for the whole input, %s for a quarter of it", large, small)
	}
}

// chained is how many links a chain has: the parser refuses more than 10,000 levels.
const chained = 4900

func chain(front, link, end string) func(size int) string {
	line := front + strings.Repeat(link, chained) + end + "\n"

	return func(size int) string { return strings.Repeat(line, max(size/len(line), 1)) }
}

func repeated(part string) func(size int) string {
	return func(size int) string { return strings.Repeat(part, max(size/len(part), 1)) }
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

	for name, script := range map[string]func(size int) string{
		"subshells":              repeated(strings.Repeat("( ", 3000) + "a" + strings.Repeat(" )", 3000) + "\n"),
		"blocks":                 repeated(strings.Repeat("{ ", 3000) + "a; " + strings.Repeat("} ", 3000) + "\n"),
		"substitutions":          repeated(strings.Repeat("$(", 3000) + "a" + strings.Repeat(")", 3000) + "\n"),
		"pipes":                  chain("", "a|", "a"),
		"lists":                  chain("", "a&&", "a"),
		"sums":                   chain("echo $((", "1+", "1))"),
		"assignments in a chain": chain("((", "a=", "1))"),
		"signs":                  chain("((", "- ", "a))"),
		"time":                   chain("", "time ", "a"),
		"negations":              chain("[[ ", "! ", "$a ]]"),
		// Three levels for each link: the parser accepts 3,333.
		"functions behind an operator": repeated(strings.Repeat("f() { a; } || ", 2999) + "f() { a; }\n"),
		"functions as bodies":          chain("", "f() ", "{ a; }"),
		"one line of calls":            repeated("a;"),
		"one line of names":            func(size int) string { return numbered("a%d;", size/8) },
		"one line of expansions":       repeated("$a "),
		"assignments":                  repeated("a=1;"),
		"here-documents on one line": func(size int) string {
			return strings.Repeat("a<<E;", size/7) + "\n" + strings.Repeat("E\n", size/7)
		},
		"here-documents inside each other": repeated(strings.Repeat("cat <<E; $(", 1000) + "a" + strings.Repeat(")", 1000) + "\n" + strings.Repeat("E\n", 1000)),
		"wide characters":                  repeated(": 😀 é $a;"),
		"source":                           func(size int) string { return numbered(". d/%d.sh;", size/12) },
		"local variables of the outermost function, declared in the innermost": func(size int) string {
			n := size * 77_000 / (2 << 20)

			return deepFunctions(min(n, scaled(4999)), numbered("local a%d;", n), numbered("export a%d;", n))
		},
		"local variables of the outermost function, used in the innermost": func(size int) string {
			n := size * 77_000 / (2 << 20)

			return deepFunctions(min(n, scaled(4999)), numbered("local a%d;", n), ": "+numbered("$a%d ", n)+"; ")
		},
	} {
		t.Run(name, func(t *testing.T) {
			wantLinear(t, scaled(2<<20), func(size int) {
				f, err := extract(context.Background(), []byte(script(size)))
				if err != nil {
					t.Fatal(err)
				}

				if f.broken || len(f.marks) == 0 {
					t.Error("the file does not parse, so this shows nothing")
				}
			})
		})
	}
}

// The parser itself refuses what is nested deeper, without a stack that overflows.
func TestTooDeepIsBroken(t *testing.T) {
	deadline(t)

	for _, text := range []string{strings.Repeat("(", 1<<20), strings.Repeat("a|", 1<<20) + "a", deepFunctions(5001, "", "a; ")} {
		if f, err := extract(context.Background(), []byte(text)); err != nil || !f.broken {
			t.Errorf("%.20q: %+v, %v; want a broken file", text, f, err)
		}
	}
}

// endReader calls end when the parser has read everything.
type endReader struct {
	io.Reader

	end func()
}

func (r endReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if errors.Is(err, io.EOF) {
		r.end()
	}

	return n, err
}

func TestTheWorkBehindTheParseEndsWithTheContext(t *testing.T) {
	deadline(t)

	h := openHandle(t, map[string]string{"a.sh": deepFunctions(scaled(4999), numbered("local a%d;", scaled(70_000)), numbered("export a%d;", scaled(70_000)))})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	old := reading
	t.Cleanup(func() { reading = old })

	reading = func(ctx context.Context, text []byte) io.Reader { return endReader{old(ctx, text), cancel} }

	if _, err := h.DocumentSymbols(ctx, filepath.Join(h.root, "a.sh")); !errors.Is(err, context.Canceled) || len(places)+len(large) != 0 {
		t.Errorf("%v, %d places taken; want the error of the context", err, len(places)+len(large))
	}

	reading = old

	if got, err := symbols(t, h, "a.sh"); err != nil || len(got) == 0 {
		t.Errorf("the next call: %d symbols, %v", len(got), err)
	}
}

// loaded returns a handle whose files are these, without a file system.
func loaded(t *testing.T, texts map[string]string) *Handle {
	t.Helper()

	var files []file

	for _, rel := range slices.Sorted(maps.Keys(texts)) {
		f, err := extract(context.Background(), []byte(texts[rel]))
		if err != nil || f.broken {
			t.Fatalf("%s is not in the index: %v", rel, err)
		}

		files = append(files, file{rel: rel, facts: f})
	}

	h := NewIndex().Open(&fakeGit{}, "/root", nil)

	s, err := newState(context.Background(), h.root, files)
	if err != nil {
		t.Fatal(err)
	}

	h.state = s

	return h
}

func TestHostileRoots(t *testing.T) {
	deadline(t)

	// Each root names the file and the place where all four methods are asked.
	for name, c := range map[string]struct {
		size  int
		files func(size int) map[string]string
		rel   string
		names []string // marks of the file whose places are asked
	}{
		"one name that every file defines and uses": {8000, func(size int) map[string]string {
			files := map[string]string{}
			for i := range size {
				files[fmt.Sprintf("%05d.sh", i)] = "f() { f; : $X; }\nX=1\nf\n: $X\n"
			}

			return files
		}, "00000.sh", []string{"f", "X"}},
		"files that all read each other": {8000, func(size int) map[string]string {
			files, all := map[string]string{"z.sh": "f() { :; }\nX=1"}, numbered(". %d.sh\n", 65)
			for i := range size {
				files[fmt.Sprintf("%04d/%d.sh", i/65, i%65)] = all + "g() { f; }\n: $X"
			}

			return files
		}, "0000/0.sh", []string{"f", "X", "g"}},
		"functions inside each other": {4999, func(size int) map[string]string {
			return map[string]string{"a.sh": "f() { local x; " + strings.Repeat("f() { : $x; f; ", size-1) + strings.Repeat("} ", size)}
		}, "a.sh", []string{"f", "x"}},
		"a function with calls to 100,000 names": {100_000, func(size int) map[string]string {
			return map[string]string{"a.sh": "main() {\n" + numbered("c%d\n", size) + "}\n", "b.sh": numbered("c%d() { :; }\n", size*2/5)}
		}, "a.sh", []string{"main", "c0"}},
	} {
		t.Run(name, func(t *testing.T) {
			wantLinear(t, scaled(c.size), func(size int) {
				h := loaded(t, c.files(size))
				f := h.state.files[h.state.index[c.rel]].facts

				for _, wanted := range c.names {
					id, _ := f.id(wanted)
					at := slices.IndexFunc(f.marks, func(m mark) bool { return m.name == id })
					pos := position(h, c.rel, f.marks[at])

					for method, ask := range methods(h) {
						if _, err := ask(context.Background(), pos); err != nil {
							t.Errorf("%s of %s: %v", method, wanted, err)
						}
					}
				}
			})
		})
	}
}

// The end of the context ends an answer soon, whatever the root.
func TestAnAnswerOverAHostileRootEndsWithTheContext(t *testing.T) {
	deadline(t)

	files, all := map[string]string{"z.sh": "f() { :; }"}, numbered(". %d.sh\n", 65)
	for i := range scaled(8000) {
		files[fmt.Sprintf("%04d/%d.sh", i/65, i%65)] = all + "f"
	}

	h := loaded(t, files)
	pos := position(h, "z.sh", h.state.files[h.state.index["z.sh"]].facts.marks[0])

	for _, looks := range []int{0, 1, 2, 5} {
		for name, ask := range methods(h) {
			ctx := countdownFrom(looks)
			if n, err := ask(ctx, pos); err == nil && looks == 0 || err != nil && (n != 0 || !errors.Is(err, context.Canceled)) {
				t.Errorf("%s after %d looks: %d results, %v", name, looks, n, err)
			}
		}
	}
}
