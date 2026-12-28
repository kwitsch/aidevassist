package shell

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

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

var kindNames = map[kind]string{call: "call", expansion: "expansion", assignment: "assignment", funcDef: "function"}

// scan reads a script that must parse.
func scan(t *testing.T, src string) *walker {
	t.Helper()

	w, err := parse(context.Background(), []byte(src))
	if err != nil || w == nil {
		t.Fatalf("%.200q: %v, %v; want it read", src, w, err)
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
	for src, want := range map[string][]string{
		"echo $a ${b} \"$c\" ${!d} ${#e} ${f:-$g} ${h/$i/j} $1 $@ $? ${#}": {
			"call echo", "expansion a", "expansion b", "expansion c", "expansion d", "expansion e", "expansion f", "expansion g", "expansion h", "expansion i"},
		"echo $((a + b * 2)); ((c = d, e++, --f, g += h))": {
			"call echo", "expansion a", "expansion b", "assignment c", "expansion d", "assignment e", "assignment f", "assignment g", "expansion h"},
		"let i=j k++; echo $[l] $((m ? n : -o)) $((\"p\"))": {
			"assignment i", "expansion j", "assignment k", "call echo", "expansion l", "expansion m", "expansion n", "expansion o"},
		"for ((i = 0; i < n; i++)); do :; done": {"assignment i", "expansion i", "expansion n", "assignment i", "call :"},
		"for x in $y; do a; done; select z in q; do b; done": {
			"assignment x", "expansion y", "call a", "assignment z", "call b"},
		": ${s:o:n} ${t:(-u)}": {"call :", "expansion s", "expansion o", "expansion n", "expansion t", "expansion u"},
		"[[ a -eq b && $c == d && x -nt y ]]; [[ e -lt 5 || ( f -ge $g ) ]]": {
			"expansion a", "expansion b", "expansion c", "expansion e", "expansion f", "expansion g"},
		"f() { a[i]=1 b[$j]=2 c[n++]=3 d[k+1]=4; }": {
			"function f", "assignment a in f", "assignment b in f", "expansion j in f", "assignment c in f", "assignment n in f", "assignment d in f"},
		"echo ${c[k]} ${d[$l]} $((e[m])) $((g[$((h))]))": {
			"call echo", "expansion c", "expansion d", "expansion l", "expansion e", "expansion g", "expansion h"},
		"((a[1] = 2, b[i]++))":   {"assignment a", "assignment b"},
		"X=1 Y+=$a run":          {"assignment X", "assignment Y", "expansion a", "call run"},
		"f() { X=1; Y=(a $b); }": {"function f", "assignment X in f", "assignment Y in f", "expansion b in f"},
		"a > $b {fd}> c":         {"call a", "expansion b"},
		"echo $fo\\\no $é":       {"call echo"},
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
}

// In POSIX mode the parser reads (( as two subshells, and Bash refuses this script.
const posixOnly = "((a); b)\n"

func TestDialects(t *testing.T) {
	// The first line does not matter: this is Bash for a file named sh too.
	wantList(t, "#!/bin/sh\n((x++)); let y=1; time a; coproc b", "assignment x", "assignment y", "call a", "call b")

	if _, err := walk(context.Background(), []byte(posixOnly), syntax.LangBash); !errors.Is(err, errSyntax) {
		t.Fatalf("as Bash: %v, want a syntax error", err)
	}

	wantList(t, posixOnly+"export X=$y; readonly Z", "call a", "call b", "expansion y")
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
