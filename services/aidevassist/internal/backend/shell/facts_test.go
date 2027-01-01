package shell

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf16"
	"unsafe"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"mvdan.cc/sh/v3/syntax"
)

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

func lower(t *testing.T, limit *int, to int) {
	t.Helper()

	old := *limit
	*limit = to

	t.Cleanup(func() { *limit = old })
}

var kindNames = map[kind]string{
	call: "call", expansion: "expansion", assignment: "assignment", furtherUse: "further",
	funcDef: "function", localDef: "local", globalDef: "global",
}

// scan reads a script that must parse.
func scan(t *testing.T, src string) *walker {
	t.Helper()

	w, err := parse(context.Background(), []byte(src))
	if err != nil || w == nil {
		t.Fatalf("%.200q: %v, %v; want it read", src, w, err)
	}

	if err := w.settle(); err != nil {
		t.Fatal(err)
	}

	return w
}

// list returns the marks in the order of the file: "call a", "call a in f" for one in the function f, and
// "expansion x in g of f" for one that names a local variable of f.
func list(w *walker) []string {
	marks := slices.Clone(w.marks)
	slices.SortFunc(marks, func(a, b mark) int { return cmp.Compare(a.at, b.at) })

	functions := map[int32]string{}

	for _, m := range marks {
		if m.kind == funcDef {
			functions[m.in] = w.names[m.name]
		}
	}

	out := []string{}

	for _, m := range marks {
		text := kindNames[m.kind] + " " + w.names[m.name]
		if m.fn != none {
			text += " in " + functions[m.fn]
		}

		if m.kind < funcDef && m.in != none {
			text += " of " + functions[m.in]
		}

		out = append(out, text)
	}

	return out
}

func wantList(t *testing.T, src string, want ...string) {
	t.Helper()

	if got := list(scan(t, src)); !slices.Equal(got, want) {
		t.Errorf("%q:\n got %q\nwant %q", src, got, want)
	}
}

func TestCalls(t *testing.T) {
	long := strings.Repeat("x", 256)

	for src, want := range map[string][]string{
		"a | b && c; d & ! e":                              {"call a", "call b", "call c", "call d", "call e"},
		"x $(a) `b` <(c) \"$(d)\"":                         {"call x", "call a", "call b", "call c", "call d"},
		"case x in y) a ;; esac":                           {"call a"},
		"coproc a; coproc N { b; }":                        {"call a", "call b"},
		"if a; then b; elif c; then d; else e; fi":         {"call a", "call b", "call c", "call d", "call e"},
		"while a; do b; done; until c; do d; done":         {"call a", "call b", "call c", "call d"},
		"cat <<E\n$(a)\nE\n":                               {"call cat", "call a"},
		"\"run\" x; 'run' y; \\run; r\"un\"; $'run'; \"\"": {"call run", "call run"},
		"'a b'; \"a;b\"; 'a\nb'":                           {},
		long + "; " + long + "y; $" + long + "y":           {"call " + long},
		"fo\\\no x":                                        {},
		"trap a EXIT; trap 'a' EXIT; trap \"a\" INT EXIT":  {"call trap", "call a", "call trap", "call a", "call trap", "call a"},
		"trap 'a; b' EXIT; trap - EXIT; trap '' INT":       {"call trap", "call trap", "call trap"},
		"trap a; trap -p EXIT; trap -- a EXIT":             {"call trap", "call trap", "call trap", "call a"},
		"trap a b c":                                       {"call trap", "call a"},
		"command a; builtin b; command -v c":               {"call command", "call builtin", "call command"},
		"command trap a EXIT; builtin -- trap a EXIT":      {"call command", "call trap", "call a", "call builtin", "call trap", "call a"},
		"command -p source x.sh; command command trap a E": {"call command", "call source", "call command"},
		"command; command -p; trap; source; .":             {"call command", "call command", "call trap", "call source", "call ."},
		"readonly a; export b; declare c; typeset d":       {},
		// With -v or -V command only says what the words are.
		"command -v trap a EXIT; command -V trap a EXIT; command -pv trap a E; command -p -v trap a E": {
			"call command", "call command", "call command", "call command"},
		"command -- trap a EXIT; command -- -v trap a EXIT": {"call command", "call trap", "call a", "call command"},
		"nameref a":                   {"call nameref"},
		"> x; time; time a; ! { b; }": {"call a", "call b"},
		"() a":                        {"call a"},
		"eval 'a'; read b; unset c; printf -v d; [[ -v e ]]": {
			"call eval", "call read", "call unset", "call printf"},
	} {
		t.Run(src[:min(len(src), 40)], func(t *testing.T) {
			got := list(scan(t, src))
			got = slices.DeleteFunc(got, func(s string) bool { return !strings.HasPrefix(s, "call ") })

			if !slices.Equal(got, want) {
				t.Errorf("%.200q:\n got %q\nwant %q", src, got, want)
			}
		})
	}
}

func TestFunctions(t *testing.T) {
	wantList(t, "f() { a; g() { b; }; c; }; d", "function f", "call a in f", "function g in f", "call b in g", "call c in f", "call d")
	wantList(t, "function f { a; }; function g() { b; }; h() (c)",
		"function f", "call a in f", "function g", "call b in g", "function h", "call c in h")
	wantList(t, "a() b() c() { d; }", "function a", "function b in a", "function c in b", "call d in c")
	wantList(t, "do-it() { :; }; ns::do() { :; }", "function do-it", "call : in do-it", "function ns::do", "call : in ns::do")

	// A function without a name that counts is none: its body belongs to what is around it.
	wantList(t, strings.Repeat("f", 257)+"() { a; }", "call a")
}

func TestVariables(t *testing.T) {
	long := strings.Repeat("x", 256)

	for src, want := range map[string][]string{
		"echo $a ${b} \"$c\" ${!d} ${#e} ${f:-$g} ${h/$i/j} $1 $@ $? ${#}": {
			"call echo", "expansion a", "expansion b", "expansion c", "expansion d", "expansion e", "expansion f", "expansion g", "expansion h", "expansion i"},
		"echo $((a + b * 2)); ((c = d, e++, --f, g += h))": {
			"call echo", "expansion a", "expansion b", "assignment c", "expansion d", "assignment e", "assignment f", "assignment g", "expansion h"},
		"let i=j k++; echo $[l] $((m ? n : -o)) $((\"p\"))": {
			"assignment i", "expansion j", "assignment k", "call echo", "expansion l", "expansion m", "expansion n", "expansion o"},
		"((a -= b, c *= d, e /= f, g %= h))": {
			"assignment a", "expansion b", "assignment c", "expansion d", "assignment e", "expansion f", "assignment g", "expansion h"},
		"((a &= b, c |= d, e ^= f, g <<= h, i >>= j))": {
			"assignment a", "expansion b", "assignment c", "expansion d", "assignment e", "expansion f", "assignment g", "expansion h", "assignment i", "expansion j"},
		"((a % b, c <= d, e == f))":                         {"expansion a", "expansion b", "expansion c", "expansion d", "expansion e", "expansion f"},
		": $" + long + " $" + long + "y; " + long + "y=1 a": {"call :", "expansion " + long, "call a"},
		"for ((i = 0; i < n; i++)); do :; done":             {"assignment i", "expansion i", "expansion n", "assignment i", "call :"},
		"for x in $y; do a; done; select z in q; do b; done": {
			"assignment x", "expansion y", "call a", "assignment z", "call b"},
		": ${s:o:n} ${t:(-u)}": {"call :", "expansion s", "expansion o", "expansion n", "expansion t", "expansion u"},
		"[[ a -eq b && $c == d && x -nt y ]]; [[ e -lt 5 || ( f -ge $g ) ]]": {
			"expansion a", "expansion b", "expansion c", "expansion e", "expansion f", "expansion g"},
		"[[ a -ne b || c -le d || e -gt f ]]; [[ g != h && i > j ]]": {
			"expansion a", "expansion b", "expansion c", "expansion d", "expansion e", "expansion f"},
		"f() { a[i]=1 b[$j]=2 c[n++]=3 d[k+1]=4; }": {
			"function f", "assignment a in f", "assignment b in f", "expansion j in f", "assignment c in f", "assignment n in f", "assignment d in f"},
		"echo ${c[k]} ${d[$l]} $((e[m])) $((g[$((h))]))": {
			"call echo", "expansion c", "expansion d", "expansion l", "expansion e", "expansion g", "expansion h"},
		"((a[1] = 2, b[i]++))":   {"assignment a", "assignment b"},
		"X=1 Y+=$a run":          {"assignment X", "assignment Y", "expansion a", "call run"},
		"f() { X=1; Y=(a $b); }": {"function f", "assignment X in f", "assignment Y in f", "expansion b in f"},
		"a > $b {fd}> c":         {"call a", "expansion b"},
		// The first two list the names that start with pre.
		": ${!pre*} \"${!pre@}\" ${!a[@]} ${!b}": {"call :", "expansion a", "expansion b"},
		"echo $fo\\\no $é":                       {"call echo"},
	} {
		wantList(t, src, want...)
	}
}

func TestSourcePaths(t *testing.T) {
	long := strings.Repeat("x", 4096)
	w := scan(t, "source a.sh; . ./b.sh; source 'my lib.sh' x; . \"$dir/c.sh\"; source; . a.sh; command . d.sh; . "+long+"; . "+long+"y")

	if want := []string{"a.sh", "./b.sh", "my lib.sh", "d.sh", long}; !slices.Equal(w.paths, want) {
		t.Errorf("paths = %.300q", w.paths)
	}

	w = scan(t, "source -- a.sh; . '--' b.sh x; command . -- c.sh; . --; source -- $d; command -v source e.sh; command -V . f.sh")

	if want := []string{"a.sh", "b.sh", "c.sh"}; !slices.Equal(w.paths, want) {
		t.Errorf("behind options: paths = %q, want %q", w.paths, want)
	}
}

// In POSIX mode the parser reads (( as two subshells, and Bash refuses this script.
const posixOnly = "((a); b)\n"

func TestDialects(t *testing.T) {
	// The first line does not matter: this is Bash for a file named sh too.
	wantList(t, "#!/bin/sh\n((x++)); let y=1; time a; coproc b", "assignment x", "assignment y", "call a", "call b")

	if _, err := walk(context.Background(), []byte(posixOnly), syntax.LangBash); !errors.Is(err, errSyntax) {
		t.Fatalf("as Bash: %v, want a syntax error", err)
	}

	wantList(t, posixOnly+"export X=$y; readonly Z", "call a", "call b", "global X", "expansion y", "global Z")
}

func TestFilesThatDoNotParse(t *testing.T) {
	for _, src := range []string{"if", "a(", "f() {", "a\n)", "a \xff", "echo $(b", strings.Repeat("(", 20_000)} {
		if w, err := parse(context.Background(), []byte(src)); w != nil || err != nil {
			t.Errorf("%.20q: %v, %v; want neither", src, w, err)
		}
	}

	if w := scan(t, ""); len(w.marks) != 0 {
		t.Errorf("an empty file has %d marks", len(w.marks))
	}
}

func TestReadingEndsWithTheContext(t *testing.T) {
	text := []byte(strings.Repeat("a $b\n", 3000))

	for looks := 0; ; looks++ {
		w, err := parse(countdownFrom(looks), text)
		if err == nil {
			if len(w.marks) != 6000 || looks < 20 {
				t.Errorf("%d marks after %d looks", len(w.marks), looks)
			}

			break
		}

		if w != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("after %d looks: %v, %v; want the error of the context", looks, w, err)
		}
	}
}

// The walk of a small file is over before its first look; the reader looks at every read.
func TestAContextThatIsOverStopsTheReader(t *testing.T) {
	if w, err := parse(countdownFrom(0), []byte("a")); w != nil || !errors.Is(err, context.Canceled) {
		t.Errorf("%v, %v; want the error of the context", w, err)
	}
}

func TestTheFactsOfAFileAreBounded(t *testing.T) {
	src := []byte(strings.Repeat("a $b\n", 100))
	cost := scan(t, string(src)).cost

	lower(t, &factsLimit, cost)

	if _, err := parse(context.Background(), src); err != nil {
		t.Errorf("at the bound: %v", err)
	}

	factsLimit--

	if w, err := parse(context.Background(), src); w != nil || err == nil || err.Error() != "the shell index needs more than 64 MiB" {
		t.Errorf("above the bound: %v, %v", w, err)
	}
}

func TestDeclarations(t *testing.T) {
	for src, want := range map[string][]string{
		"X=1; X=2; echo $X":      {"global X", "assignment X", "call echo", "expansion X"},
		"X+=1; A[0]=1; B=(x $y)": {"global X", "global A", "global B", "expansion y"},
		"f() { X=1; }":           {"function f", "assignment X in f"},
		"{ X=1; }; $(Y=1)":       {"global X", "global Y"},
		"readonly A=1 B; export C; declare D=1; typeset E": {
			"global A", "global B", "global C", "global D", "global E"},
		"declare -f A; declare -F B; export -p C; declare -p D; export -f E": {},
		"f() { readonly A; export B=1; }":                                    {"function f", "global A in f", "global B in f"},
		"f() { local a b=1; declare c; typeset -r d=1; }": {
			"function f", "local a in f", "local b in f", "local c in f", "local d in f"},
		"f() { declare -g A; declare -gA map; declare -gx X=1; typeset -g Y; }": {
			"function f", "global A in f", "global map in f", "global X in f", "global Y in f"},
		"f() { local x; x=1; echo $x; local x; }": {
			"function f", "local x in f", "assignment x in f of f", "call echo in f", "expansion x in f of f", "further x in f of f"},
		"f() { : $x; local x; }": {"function f", "call : in f", "expansion x in f of f", "local x in f"},
		"f() { local x; export x; readonly x; }; export x": {
			"function f", "local x in f", "further x in f of f", "further x in f of f", "global x"},
		"f() { export x; local x; }": {"function f", "further x in f of f", "local x in f"},
		"f() { local x; g() { export x; : $x; }; }; : $x": {
			"function f", "local x in f", "function g in f", "further x in g of f", "call : in g", "expansion x in g of f", "call :", "expansion x"},
		"f() { local x; g() { local x; : $x; }; : $x; }": {
			"function f", "local x in f", "function g in f", "local x in g", "call : in g", "expansion x in g of g", "call : in f", "expansion x in f of f"},
		"f() { local x; declare -g x=1; }; export x": {"function f", "local x in f", "global x in f", "further x"},
		"f() { local x; }; g() { : $x; }":            {"function f", "local x in f", "function g", "call : in g", "expansion x in g"},
		"local x":                                    {"further x"},
		// Like declare -g, in every rule.
		"f() { local -g x=1; }; echo $x":                       {"function f", "global x in f", "call echo", "expansion x"},
		"f() { local x; local -gr x=1; : $x; }; export x":      {"function f", "local x in f", "global x in f", "call : in f", "expansion x in f of f", "further x"},
		"f() { local -g -p x; }; local -g y; \"local\" -g z=1": {"function f", "global y", "global z"},
		// Bash gives the index as a literal of its own.
		"f() { \"local\" a[0]=1 b[$i]=2 c[1]+=3; : $a; }; \"export\" X[0]=1 Y'[0]'=1": {
			"function f", "local a in f", "local b in f", "expansion i in f", "local c in f", "call : in f", "expansion a in f of f", "global X"},
		"X=1; export X":                          {"global X", "further X"},
		"export X; X=1":                          {"global X", "assignment X"},
		"for i in a; do i=1; done":               {"assignment i", "global i"},
		"X=1 run; X=2":                           {"assignment X", "call run", "global X"},
		"X=1 export Y":                           {"assignment X", "global Y"},
		"export \"A\" 'B' \"C=1\" $D E=1 \"$F\"": {"global A", "global B", "expansion D", "global E", "expansion F"},
		"declare -r $opts A; declare -- B; \"export\" C=$c": {
			"expansion opts", "global A", "global B", "global C", "expansion c"},
		"nameref a; X=1 nameref b": {"call nameref", "assignment X", "call nameref"},
	} {
		wantList(t, src, want...)
	}
}

// A declaring command is a clause for Bash and a plain command for POSIX.
func TestBothDialectsGiveTheSameDeclarations(t *testing.T) {
	for _, src := range []string{
		"export A=1 B C=\"$d\" E+=1 \"F\" 'G=1' H$i; readonly -p J; readonly -a K",
		"f() { export x; local x y=1; readonly y; local -r z; x=1; }; local w; export x",
		"X=1; export X; X=2 run; for i in $X; do readonly i; done",
		"f() { local -g x=1; local y; local -g y; }; local -g z",
		"f() { \"local\" a[0]=1 b[$i]=2 c[1]+=3; echo $a; }; 'export' X[0]=1; \"readonly\" -a Y[$i$j]=1",
	} {
		var got [][]string

		for _, lang := range []syntax.LangVariant{syntax.LangBash, syntax.LangPOSIX} {
			w, err := walk(context.Background(), []byte(src), lang)
			if err != nil {
				t.Fatalf("%q as %s: %v", src, lang, err)
			}

			if err := w.settle(); err != nil {
				t.Fatal(err)
			}

			got = append(got, list(w))
		}

		if !slices.Equal(got[0], got[1]) {
			t.Errorf("%q:\nBash  %q\nPOSIX %q", src, got[0], got[1])
		}
	}
}

func TestFunctionsAreNumberedInPreorder(t *testing.T) {
	w := scan(t, "a() { b() { c() { :; }; }; d() { :; }; }; e() { :; }")

	var got []string
	for _, f := range w.funcs {
		got = append(got, fmt.Sprintf("in %d, last %d, depth %d", f.parent, f.last, f.depth))
	}

	want := []string{"in -1, last 3, depth 0", "in 0, last 2, depth 1", "in 1, last 2, depth 2", "in 0, last 3, depth 1", "in -1, last 4, depth 0"}
	if !slices.Equal(got, want) {
		t.Errorf("functions = %q, want %q", got, want)
	}
}

// h lies in f and is defined behind g, so the order of the file is not the preorder.
func TestTheMarksFollowTheNumbersOfTheFunctions(t *testing.T) {
	w := scan(t, "f() { cat <<E; }; g() { b; }\n$(h() { c; }; d)\nE\ne")

	var got []string
	for _, m := range w.marks {
		got = append(got, fmt.Sprintf("%s %s in %d of %d", kindNames[m.kind], w.names[m.name], m.fn, m.in))
	}

	want := []string{
		"function f in -1 of 0", "call cat in 0 of -1", "function g in -1 of 2", "call b in 2 of -1",
		"function h in 0 of 1", "call c in 1 of -1", "call d in 0 of -1", "call e in -1 of -1",
	}
	if !slices.Equal(got, want) {
		t.Errorf("marks = %q, want %q", got, want)
	}
}

// The first assignment of a variable that no file declares stands for its definition. One to a local variable
// is none, and neither is a declaration.
func TestTheFirstAssignments(t *testing.T) {
	for src, want := range map[string]int32{
		"f() { local x; x=1; }; x=2":          none,
		"f() { local x; x=1; }; g() { x=2; }": 29,
		"x=1 a; x=2; x=3":                     0,
		"f() { x=1; x=2; }; : $x":             6,
	} {
		w := scan(t, src)
		if at := w.first[w.ids["x"]]; at == none && want != none || at != none && w.marks[at].at != want {
			t.Errorf("%q: the first assignment is mark %d, want that at %d", src, at, want)
		}
	}
}

// randomFunctions writes functions inside each other with local variables, uses and exports.
func randomFunctions(r *rand.Rand, b *strings.Builder, depth int) {
	for range 1 + r.IntN(4) {
		name := string(rune('a' + r.IntN(3)))

		switch r.IntN(6) {
		case 0:
			b.WriteString("local " + name + "\n")
		case 1:
			b.WriteString(": $" + name + "\n")
		case 2:
			b.WriteString("export " + name + "\n")
		case 3:
			b.WriteString(name + "=1\n")
		default:
			if depth < 5 {
				fmt.Fprintf(b, "f%d() { :\n", r.IntN(9))
				randomFunctions(r, b, depth+1)
				b.WriteString("}\n")
			}
		}
	}
}

// The pass with the stack must agree with a plain search through the functions around a use.
func TestLocalVariablesAgreeWithAPlainSearch(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))

	for range 300 {
		var b strings.Builder

		randomFunctions(r, &b, 0)

		w := scan(t, b.String())

		for _, m := range w.marks {
			if m.kind == call || m.kind == funcDef || m.kind == localDef {
				continue
			}

			want := int32(none)

			for _, d := range w.marks {
				if d.kind == localDef && d.name == m.name && d.fn <= m.fn && m.fn <= w.funcs[d.fn].last {
					want = max(want, d.fn)
				}
			}

			if m.in != want || m.kind == globalDef && want != none {
				t.Fatalf("%s\n%s %s at %d names the variable of %d, want %d", b.String(), kindNames[m.kind], w.names[m.name], m.at, m.in, want)
			}
		}
	}
}

func TestSettlingEndsWithTheContext(t *testing.T) {
	src := strings.Repeat("f() { local x; : $x; }\nX=1\n", 1000)

	for looks := 0; ; looks++ {
		w, err := walk(context.Background(), []byte(src), syntax.LangBash)
		if err != nil {
			t.Fatal(err)
		}

		w.steps = steps{ctx: countdownFrom(looks)}

		if err := w.settle(); err == nil {
			if looks < 10 {
				t.Errorf("only %d looks", looks)
			}

			break
		} else if !errors.Is(err, context.Canceled) {
			t.Fatalf("after %d looks: %v", looks, err)
		}
	}
}

// factsOf reads a script that must parse.
func factsOf(t *testing.T, src string) *facts {
	t.Helper()

	f, err := extract(context.Background(), []byte(src))
	if err != nil || f.broken {
		t.Fatalf("%.200q: %+v, %v; want it read", src, f, err)
	}

	return f
}

// outline returns the symbols as "name first-last line:column depth".
func outline(f *facts) []string {
	out := []string{}
	for _, s := range f.symbols {
		out = append(out, fmt.Sprintf("%s %d-%d %d:%d %d", f.names[s.name], s.first, s.last, s.line, s.char, s.depth))
	}

	return out
}

func wantOutline(t *testing.T, src string, want ...string) {
	t.Helper()

	if got := outline(factsOf(t, src)); !slices.Equal(got, want) {
		t.Errorf("%.200q:\n got %q\nwant %q", src, got, want)
	}
}

func TestLastLines(t *testing.T) {
	for src, want := range map[string][]string{
		"f() {\n  a\n}\nb\n":                      {"f 0-2 0:0 0"},
		"f() (\n  a\n)\nb\n":                      {"f 0-2 0:0 0"},
		"f() if a; then\n  b\nelse\n  c\nfi\nd\n": {"f 0-4 0:0 0"},
		"f() while a; do\n  b\ndone\nc\n":         {"f 0-2 0:0 0"},
		"f() for i in x; do\n  b\ndone\nc\n":      {"f 0-2 0:0 0"},
		"f() for ((;;)) {\n  b\n}\nc\n":           {"f 0-2 0:0 0"},
		"f() case x in\n  y) a ;;\nesac\nb\n":     {"f 0-2 0:0 0"},
		"f() ((\n  1\n))\na\n":                    {"f 0-2 0:0 0"},
		"f() [[ a &&\n b\n]]\nc\n":                {"f 0-2 0:0 0"},
		"f() [[ a &&\n b ]]\nc\n":                 {"f 0-1 0:0 0"},
		"f() { a; } >x \\\n  2>y\nb\n":            {"f 0-1 0:0 0"},
		"f() {\n  a \"\n\" 'b\n'\n}\n":            {"f 0-4 0:0 0"},
		"function f\n{\n  a\n}\n":                 {"f 0-3 0:9 0"},
		"f() { g() { a; }; h() { b; }; }; i() { :; }": {
			"f 0-0 0:0 0", "g 0-0 0:6 1", "h 0-0 0:18 1", "i 0-0 0:33 0"},
		"X='a\nb'\nY=1\n":                            {"X 0-1 0:0 0", "Y 2-2 2:0 0"},
		"X=$(\n  a\n)\nb\n":                          {"X 0-2 0:0 0"},
		"X=<(\na\n)\nb\n":                            {"X 0-2 0:0 0"},
		"X=${Y:-\n}\nb\n":                            {"X 0-1 0:0 0"},
		"X=$[\n1\n]\nb\n":                            {"X 0-2 0:0 0"},
		"X=`\na\n`\nY=\nb\n":                         {"X 0-2 0:0 0", "Y 3-3 3:0 0"},
		"readonly \\\n  X=1\n":                       {"X 1-1 1:2 0"},
		"export A=1 B=(\n1\n)\nb\n":                  {"A 0-0 0:7 0", "B 0-2 0:11 0"},
		"f() {\n  readonly X\n  g() { local y; }\n}": {"f 0-3 0:0 0", "X 1-1 1:11 1", "g 2-2 2:2 1"},
		posixOnly + "export X='\n'\nb\n":             {"X 1-2 1:7 0"},
	} {
		wantOutline(t, src, want...)
	}
}

func TestPositions(t *testing.T) {
	wantOutline(t, ": é😀; X=1", "X 0-0 0:7 0")
	wantOutline(t, ": a\r\nX=1\r\n", "X 1-1 1:0 0")
	wantOutline(t, strings.Repeat("\n", 262_144)+"X=1", "X 262144-262144 262144:0 0")
	wantOutline(t, strings.Repeat(" ", 16_384)+"X=1", "X 0-0 0:16384 0")

	const line = "a é😀 \t$x \"$y\" ü"

	for _, m := range factsOf(t, line).marks {
		if want := lsp.UTF16Col(line, int(m.at)); int(m.char) != want {
			t.Errorf("the name at byte %d has column %d, want %d", m.at, m.char, want)
		}
	}
}

// wantTheSameWithCarriageReturns compares the facts of a script with those of the same one with \r\n for
// every line break: only the offsets grow, by one byte for every line in front of them.
func wantTheSameWithCarriageReturns(t *testing.T, src string) {
	t.Helper()

	want, got := factsOf(t, src), factsOf(t, strings.ReplaceAll(src, "\n", "\r\n"))

	got.size -= int64(strings.Count(src, "\n"))
	for i := range got.marks {
		got.marks[i].at -= got.marks[i].line
	}

	if reflect.DeepEqual(got, want) {
		return
	}

	lines := func(f *facts) []string {
		out := append(outline(f), f.paths...)
		for _, m := range f.marks {
			out = append(out, fmt.Sprintf("%s %s %d:%d at %d in %d of %d", kindNames[m.kind], f.names[m.name], m.line, m.char, m.at, m.fn, m.in))
		}

		return out
	}

	// The first difference is enough, a script has thousands of lines.
	g, w := lines(got), lines(want)
	for len(g) > 0 && len(w) > 0 && g[0] == w[0] {
		g, w = g[1:], w[1:]
	}

	t.Errorf("%.200q with \\r\\n:\n got %q\nwant %q", src, g[:min(len(g), 5)], w[:min(len(w), 5)])
}

// The parser skips the \r of a \r\n and counts it: a literal in front of it seems to be a byte longer.
func TestNamesInFrontOfACarriageReturn(t *testing.T) {
	const script = "function f\n{\n  g\n}\nreadonly X\n. b.sh\nh\n"

	wantTheSameWithCarriageReturns(t, script)

	src := strings.ReplaceAll(script, "\n", "\r\n")
	wantOutline(t, src, "f 0-3 0:9 0", "X 4-4 4:9 0")
	wantList(t, src, "function f", "call g in f", "global X", "call .", "call h")

	if paths := factsOf(t, src).paths; !slices.Equal(paths, []string{"b.sh"}) {
		t.Errorf("paths = %q", paths)
	}

	for _, src := range []string{
		"'a'\n\"b\"\n. 'my lib.sh'\nsource \"c.sh\"\n",
		"X=1\nY=\nZ+=2\nA[0]=1\n",
		"f() {\n  local x\n  local -r y\n  x=1\n  echo $x\n  export y\n}\n",
		"trap f EXIT\ntrap -- f \\\n  EXIT\ncommand\ncommand trap\n",
		"A=(\n  a\n  $b\n  \"$c\"\n)\nB=(x\n)\n",
		"cat <<E\n$(a)\n$x\nE\nb\n",
		"f() {\n  cat <<-'E'\n\ta\n\tE\n}\nb\n",
		"for i in $a\ndo b\ndone\nfor j\ndo c\ndone\ncase $x\nin y)\n  a\n;;\nesac\n",
		"((a +\n  b\n))\necho $((c\n))\nlet d\n[[ e -eq f\n]]\n",
		"\"export\" X\n\"readonly\" -a Y\nnameref\n",
		"X='a\nb'\nY=\"\n\"\nZ=${W:-\n}\nV=c\n\n\n",
		"fo\\\no\nfunction g\\\nh\n{ :\n}\nreadonly X\\\nY\na \\\n  b\n",
		posixOnly + "export X\nreadonly Y\na\n",
	} {
		wantTheSameWithCarriageReturns(t, src)
	}
}

// Every other byte that the parser skips makes a literal no name.
func TestTextWithSkippedBytesIsNoName(t *testing.T) {
	for _, src := range []string{
		"fo\\\r\noo\r\n", "fo\\\noo\r\n", "a\x00\n", "a\x00\r\n", "'a\r\n'\r\n", "\"a\rb\"\r\n",
	} {
		wantList(t, src)
	}

	if f := factsOf(t, ". 'a\r\nb'\r\n. 'a\r\n'\r\n. a\\\r\nb\r\n"); len(f.paths) != 0 {
		t.Errorf("paths = %q", f.paths)
	}
}

// The parser takes a \r alone for a blank, which Bash takes for a part of the word.
func TestACarriageReturnAloneIsABlank(t *testing.T) {
	for _, src := range []string{"a\r$x \r b\r\nc\r; readonly X\r Y\r\r\n. b.sh\r", "f()\r{ g\r\n}\r\n"} {
		want := factsOf(t, strings.ReplaceAll(strings.ReplaceAll(src, "\r\n", " \n"), "\r", " "))

		if got := factsOf(t, src); !reflect.DeepEqual(got, want) {
			t.Errorf("%q:\n got %+v\nwant %+v", src, got, want)
		}
	}
}

func TestTheScriptsOfTheRepositoryWithCarriageReturns(t *testing.T) {
	root, files := scripts(t)

	for _, file := range files {
		text, err := os.ReadFile(filepath.Join(root, file))
		if err != nil {
			t.Fatal(err)
		}

		t.Run(file, func(t *testing.T) { wantTheSameWithCarriageReturns(t, string(text)) })
	}
}

func installer(t *testing.T) string {
	t.Helper()

	text, err := os.ReadFile("../../../../../install/install.sh")
	if err != nil {
		t.Fatal(err)
	}

	return string(text)
}

func TestEveryNameOfTheInstallerStandsAtItsPlace(t *testing.T) {
	text := installer(t)
	f, lines := factsOf(t, text), strings.Split(text, "\n")

	at := func(line, char int32, name string) {
		units := utf16.Encode([]rune(lines[line]))
		if end := int(char) + width(name); end > len(units) || string(utf16.Decode(units[char:end])) != name {
			t.Errorf("%s does not stand at %d:%d", name, line, char)
		}
	}

	for _, m := range f.marks {
		at(m.line, m.char, f.names[m.name])
	}

	functions := 0

	for _, s := range f.symbols {
		at(s.line, s.char, f.names[s.name])

		if s.fn != none {
			functions++
		}
	}

	if functions != 91 {
		t.Errorf("%d functions, want 91", functions)
	}
}

func TestTheListsOfAFile(t *testing.T) {
	f := factsOf(t, "f() { a; b; a; }\nf() { a $x; }\nx=1; a; x=2")

	texts := func(list []int32) []string {
		out := []string{}
		for _, i := range list {
			out = append(out, fmt.Sprintf("%s %d", kindNames[f.marks[i].kind], f.marks[i].line))
		}

		return out
	}

	uses := func(name string) []string {
		id, ok := f.id(name)
		if !ok {
			return nil
		}

		return texts(f.usesOf(id))
	}

	if !slices.IsSorted(f.names) || !slices.Equal(uses("a"), []string{"call 0", "call 0", "call 1", "call 2"}) ||
		!slices.Equal(uses("x"), []string{"expansion 1", "assignment 2"}) || len(uses("f")) != 0 || uses("none") != nil {
		t.Errorf("names %q, uses of a %q, of x %q", f.names, uses("a"), uses("x"))
	}

	if got := [][]string{texts(f.callsOf(0)), texts(f.callsOf(1))}; !slices.Equal(got[0], []string{"call 0", "call 0", "call 0"}) || !slices.Equal(got[1], []string{"call 1"}) {
		t.Errorf("calls = %q", got)
	}

	id, _ := f.id("f")
	x, _ := f.id("x")

	if !slices.Equal(f.defsOf(id), []int32{0, 1}) || f.global[id] != none || f.global[x] != 2 || f.symbols[2].fn != none || f.symbols[f.funcs[1]].first != 1 {
		t.Errorf("functions f %d, variables %d, symbols %+v", f.defsOf(id), f.global, f.symbols)
	}
}

func TestABrokenFileHasNoFacts(t *testing.T) {
	f, err := extract(context.Background(), []byte("a\nif"))
	if err != nil || !f.broken || f.cost != fileCost || len(f.marks) != 0 {
		t.Errorf("%+v, %v; want a broken file", f, err)
	}
}

func TestExtractingEndsWithTheContext(t *testing.T) {
	text := []byte(strings.Repeat("f() { local x; : $x; }\nX=1\n", 400))

	for looks := 0; ; looks++ {
		f, err := extract(countdownFrom(looks), text)
		if err == nil {
			if len(f.symbols) != 401 || looks < 40 {
				t.Errorf("%d symbols after %d looks", len(f.symbols), looks)
			}

			break
		}

		if f != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("after %d looks: %v, %v; want the error of the context", looks, f, err)
		}
	}
}

// The bounds of the memory rest on the estimate.
func TestTheEstimateIsNotFarBelowTheHeap(t *testing.T) {
	if size := unsafe.Sizeof(mark{}); size+8 != markCost {
		t.Errorf("a mark has %d bytes; with its places in two lists that is not markCost", size)
	}

	names, functions := strings.Builder{}, strings.Builder{}
	for i := range 20_000 {
		fmt.Fprintf(&names, "a%d\n", i)
		fmt.Fprintf(&functions, "f%d() { :; }\n", i)
	}

	for name, c := range map[string]struct {
		text   string
		copies int
	}{
		"calls":     {strings.Repeat("a $x;", 50_000), 1},
		"names":     {names.String(), 1},
		"functions": {functions.String(), 1},
		"a script":  {installer(t), 10},
		"small":     {"X=1\nf() { a; }\n. b.sh\n", 2000},
	} {
		text, all, cost := []byte(c.text), make([]*facts, c.copies), 0

		var before, after runtime.MemStats

		runtime.GC()
		runtime.ReadMemStats(&before)

		for i := range all {
			f, err := extract(context.Background(), text)
			if err != nil {
				t.Fatal(err)
			}

			all[i] = f
			cost += f.cost
		}

		runtime.GC()
		runtime.ReadMemStats(&after)

		if heap := int(after.HeapAlloc) - int(before.HeapAlloc); 2*cost < heap {
			t.Errorf("%s: %d bytes on the heap, estimated %d", name, heap, cost)
		}

		runtime.KeepAlive(all)
		runtime.KeepAlive(text)
	}

	// The lists that a handle makes are a part of the estimate too. References makes all of them, because
	// every file but one uses f without defining it.
	settled(t)

	var sources strings.Builder
	for i := range 65 {
		fmt.Fprintf(&sources, ". %d.sh\n", i)
	}

	roots := map[string]map[string]string{"files that read each other": {}, "small files": {}, "a script and a small file": {"a.sh": installer(t)}}

	for i := range 1300 {
		roots["files that read each other"][fmt.Sprintf("%02d/%d.sh", i/65, i%65)] = sources.String() + "f\n"
		roots["small files"][fmt.Sprintf("%04d.sh", i)] = "f\n"
	}

	for name, files := range roots {
		files["z.sh"] = defined

		h := openHandle(t, files)
		pos := cursor(t, h, "z.sh", "|f()")

		var before, after runtime.MemStats

		runtime.GC()
		runtime.ReadMemStats(&before)

		if _, err := h.References(context.Background(), pos); err != nil {
			t.Fatal(err)
		}

		runtime.GC()
		runtime.ReadMemStats(&after)

		if heap := int(after.HeapAlloc) - int(before.HeapAlloc); 2*h.cost < heap {
			t.Errorf("%s: %d bytes on the heap, estimated %d", name, heap, h.cost)
		}

		runtime.KeepAlive(h)
	}

	runtime.KeepAlive(roots)
}

func TestHereDocuments(t *testing.T) {
	for src, want := range map[string][]string{
		"cat <<E\n$(a) $x\nE\ng":                  {"call cat", "call a", "expansion x", "call g"},
		"cat <<E; g\n$(a) $x\nE\nh":               {"call cat", "call g", "call a", "expansion x", "call h"},
		"cat <<E & g\n$(a) $((x))\nE\n":           {"call cat", "call g", "call a", "expansion x"},
		"cat <<A <<-B; g\n$(a)\nA\n\t$(b)\n\tB\n": {"call cat", "call g", "call a", "call b"},
		"cat <<A; cat <<B; g\n$(a)\nA\n$(b)\nB\n": {"call cat", "call cat", "call g", "call a", "call b"},
		"f() { cat <<E; }; g\n$(a) $x\nE\n": {
			"function f", "call cat in f", "call g", "call a in f", "expansion x in f"},
		"cat <<E; g\nE\nh\n":                        {"call cat", "call g", "call h"},
		"cat <<E; g\n$(a)":                          {"call cat", "call g", "call a"},
		"cat <<'E'; g\n$(a) $x\nE\n":                {"call cat", "call g"},
		"cat <<\"E\"; g\n$(a) $x\nE\n":              {"call cat", "call g"},
		"cat <<E; g\n$(cat <<F; h\n$(a)\nF\n)\nE\n": {"call cat", "call g", "call cat", "call h", "call a"},
		// The first one never gets a body and must not keep the next one waiting for good.
		"`cat <<E`; cat <<F; g\n$(a)\nF\n": {"call cat", "call cat", "call g", "call a"},
		// h stands behind g in the file and lies inside f.
		"f() { local x; cat <<E; }; g() { :; }\n$(h() { echo $x; }; h)\nE\n": {
			"function f", "local x in f", "call cat in f", "function g", "call : in g",
			"function h in f", "call echo in h", "expansion x in h of f", "call h in f"},
	} {
		wantList(t, src, want...)
	}
}

// A body is read behind the statement that ends its line, not at the end of the file: only then the tree of the
// statement can go.
func TestABodyIsReadBehindItsStatement(t *testing.T) {
	w := scan(t, "cat <<E; source b\n$(source a)\nE\nsource c")

	if want := []string{"b", "a", "c"}; !slices.Equal(w.paths, want) {
		t.Errorf("paths = %q, want %q", w.paths, want)
	}
}

func TestLastLinesWithHereDocuments(t *testing.T) {
	for src, want := range map[string][]string{
		"f() { cat <<E; }\na\nE\nh\n":      {"f 0-2 0:0 0"},
		"f() { cat <<E; }; g\na\nE\nh\n":   {"f 0-2 0:0 0"},
		"f() { :; } <<E\na\nE\nh\n":        {"f 0-2 0:0 0"},
		"f() { cat <<E; }\nE\nh\n":         {"f 0-1 0:0 0"},
		"f() { cat <<E; }; g\nE\nh\n":      {"f 0-1 0:0 0"},
		"f() { cat <<E; }; g\na\nb":        {"f 0-2 0:0 0"},
		"f() { cat <<E; }; g\na\nb\n":      {"f 0-2 0:0 0"},
		"f() { cat <<'E'; }; g\na\nE\nh\n": {"f 0-2 0:0 0"},
		"X=$(cat <<E); g\na\nE\nh\n":       {"X 0-2 0:0 0"},
		"f() { g() { cat <<E; }; }; h() { :; }\na\nE\ni\n": {
			"f 0-2 0:0 0", "g 0-2 0:6 1", "h 0-0 0:27 0"},
	} {
		wantOutline(t, src, want...)
	}
}

// The parser puts the commands behind &&, ||, | and |& into the body of a function in front of them. They run
// where the function is defined.
func TestTheBodyOfAFunctionEndsInFrontOfAnOperator(t *testing.T) {
	for src, want := range map[string][]string{
		"f() { a; } && g":               {"function f", "call a in f", "call g"},
		"f() { a; } || g":               {"function f", "call a in f", "call g"},
		"f() { a; } | g":                {"function f", "call a in f", "call g"},
		"f() { a; } |& g":               {"function f", "call a in f", "call g"},
		"f() { a; } & g":                {"function f", "call a in f", "call g"},
		"f() { a; } | g | h":            {"function f", "call a in f", "call g", "call h"},
		"f() { a; } && g || h && i":     {"function f", "call a in f", "call g", "call h", "call i"},
		"f() { a; } | g && h | i":       {"function f", "call a in f", "call g", "call h", "call i"},
		"f() { a; } || g() { b; } && h": {"function f", "call a in f", "function g", "call b in g", "call h"},
		"f() { a; } | g() { b; } | h() { c; }; i": {
			"function f", "call a in f", "function g", "call b in g", "function h", "call c in h", "call i"},
		"f() { a; } >$x && g >$y":           {"function f", "call a in f", "expansion x in f", "call g", "expansion y"},
		"f() (a) && g":                      {"function f", "call a in f", "call g"},
		"f() if a; then b; fi && g":         {"function f", "call a in f", "call b in f", "call g"},
		"function f { a; } && g":            {"function f", "call a in f", "call g"},
		"x && f() { a; } && g":              {"call x", "function f", "call a in f", "call g"},
		"! f() { a; } || g; time f() (b)|h": {"function f", "call a in f", "call g", "function f", "call b in f", "call h"},
		// What lies in the body keeps its operators.
		"f() { a && b | c; } && { g || h; }": {"function f", "call a in f", "call b in f", "call c in f", "call g", "call h"},
		// Inside of a function the right side belongs to that one.
		"o() { f() { a; } && g; h; }; i": {
			"function o", "function f in o", "call a in f", "call g in o", "call h in o", "call i"},
		"f() { g() { a; } && b; c; } || h() { d; } && i": {
			"function f", "function g in f", "call a in g", "call b in f", "call c in f", "function h", "call d in h", "call i"},
		"o() { " + strings.Repeat("f", 257) + "() { a; } && g; }": {"function o", "call a in o", "call g in o"},
		// A variable that is local in f is another one behind it.
		"f() { local x; x=1; } && x=1": {"function f", "local x in f", "assignment x in f of f", "global x"},
		"f() { local x; } && : $x | export x": {
			"function f", "local x in f", "call :", "expansion x", "global x"},
		"o() { f() { local x; } && local x; : $x; }": {
			"function o", "function f in o", "local x in f", "local x in o", "call : in o", "expansion x in o of o"},
		"f() { local x; } || g() { : $x; }": {"function f", "local x in f", "function g", "call : in g", "expansion x in g"},
		// So do the here-documents.
		"f() { cat <<E; } && g\n$(a)\nE\n":               {"function f", "call cat in f", "call g", "call a in f"},
		"f() { a; } <<E && g <<F\n$(b)\nE\n$(c)\nF\n":    {"function f", "call a in f", "call g", "call b in f", "call c"},
		"f() { a; } && cat <<E; h\n$(g() { b; })\nE\n":   {"function f", "call a in f", "call cat", "call h", "function g", "call b in g"},
		"o() { f() { a; } | cat <<E; }; h\n$(b) $x\nE\n": {"function o", "function f in o", "call a in f", "call cat in o", "call h", "call b in o", "expansion x in o"},
	} {
		wantList(t, src, want...)
		wantTheSameWithCarriageReturns(t, src)
	}
}

func TestLastLinesInFrontOfAnOperator(t *testing.T) {
	for src, want := range map[string][]string{
		"f() {\n  a\n} &&\n  g\n":                   {"f 0-2 0:0 0"},
		"f() {\n  a\n} ||\n  g\n":                   {"f 0-2 0:0 0"},
		"f() {\n  a\n} |\n  g |\n  h\n":             {"f 0-2 0:0 0"},
		"f() {\n  a\n} |&\n  g\n":                   {"f 0-2 0:0 0"},
		"f() (\n  a\n) &&\n  g\n":                   {"f 0-2 0:0 0"},
		"f() if a; then\n  b\nfi &&\n  g\n":         {"f 0-2 0:0 0"},
		"f() { a; } \\\n  >x &&\n  g\n":             {"f 0-1 0:0 0"},
		"f() { a; } && {\n  g\n}\n":                 {"f 0-0 0:0 0"},
		"f() {\n  a\n} ||\ng() {\n  b\n} &&\n  h":   {"f 0-2 0:0 0", "g 3-5 3:0 0"},
		"f() { a; } && x=1 &&\n  y='\n'\n":          {"f 0-0 0:0 0", "x 0-0 0:14 0", "y 1-2 1:2 0"},
		"o() {\n  f() {\n    a\n  } &&\n    g\n}\n": {"o 0-5 0:0 0", "f 1-3 1:2 1"},
		"f() { g() { a; } &&\n  b; } ||\nh() { c; } &&\n  i\n": {
			"f 0-1 0:0 0", "g 0-0 0:6 1", "h 2-2 2:0 0"},
		// The end of the right side still counts for what stands around the function.
		"X=$(f() { a; } &&\n  g\n)":                   {"X 0-2 0:0 0", "f 0-0 0:4 0"},
		"o() { f() { a; } && g <<E; }\nE\nh\n":        {"o 0-1 0:0 0", "f 0-0 0:6 1"},
		"f() { cat <<E; } && g\na\nE\nh\n":            {"f 0-2 0:0 0"},
		"f() { a; } <<E && g <<F\nE\nb\nF\n":          {"f 0-1 0:0 0"},
		"f() { a; } && g <<E\nb\nE\n":                 {"f 0-0 0:0 0"},
		"f() { a; } && g <<E; h() { b; }\n$(c)\nE\ni": {"f 0-0 0:0 0", "h 0-0 0:21 0"},
	} {
		wantOutline(t, src, want...)
		wantTheSameWithCarriageReturns(t, src)
	}
}

func TestFunctionsBehindAnOperatorAreSiblings(t *testing.T) {
	var got []string
	for _, f := range scan(t, "a() { b() { :; } && c() { :; }; } || d() { :; } && e").funcs {
		got = append(got, fmt.Sprintf("in %d, last %d, depth %d", f.parent, f.last, f.depth))
	}

	want := []string{"in -1, last 2, depth 0", "in 0, last 1, depth 1", "in 0, last 2, depth 1", "in -1, last 3, depth 0"}
	if !slices.Equal(got, want) {
		t.Errorf("functions = %q, want %q", got, want)
	}
}
