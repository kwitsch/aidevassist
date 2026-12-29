package shell

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
)

// cursor returns the position of the mark "|" in text, which stands in the file rel without it. The text is ASCII.
func cursor(t *testing.T, h *Handle, rel, text string) lsp.Position {
	t.Helper()

	path := filepath.Join(h.root, rel)

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	before, after, _ := strings.Cut(text, "|")

	at := strings.Index(string(content), before+after)
	if at < 0 {
		t.Fatalf("%s does not hold %q", rel, before+after)
	}

	front := string(content)[:at+len(before)]

	return lsp.Position{Path: path, Line: strings.Count(front, "\n"), Char: len(front) - strings.LastIndex(front, "\n") - 1}
}

// locations returns places as "a.sh:1 b.sh:3-5", with lines from 1 and the last one when it is another.
func locations(t *testing.T, h *Handle, locs []lsp.Location) string {
	t.Helper()

	var out []string

	for _, l := range locs {
		rel, err := filepath.Rel(h.root, l.Path)
		if err != nil {
			t.Errorf("location %+v: %v", l, err)
		}

		place := fmt.Sprintf("%s:%d", rel, l.Line+1)
		if l.EndLine != l.Line {
			place += fmt.Sprintf("-%d", l.EndLine+1)
		}

		out = append(out, place)
	}

	return strings.Join(out, " ")
}

func wantDefinition(t *testing.T, h *Handle, rel, text, want string) {
	t.Helper()

	locs, err := h.Definition(context.Background(), cursor(t, h, rel, text))
	if got := locations(t, h, locs); err != nil || got != want {
		t.Errorf("the definition of %q in %s is %q, %v; want %q", text, rel, got, err, want)
	}
}

const defined = "f() { :; }\n"

func TestDefinitionsOfACall(t *testing.T) {
	for name, c := range map[string]struct {
		files           map[string]string
		rel, text, want string
	}{
		"the same file":   {map[string]string{"a.sh": defined + "f", "b.sh": defined}, "a.sh", "\n|f", "a.sh:1"},
		"twice in a file": {map[string]string{"a.sh": defined + defined + "x; f"}, "a.sh", "x; |f", "a.sh:1 a.sh:2"},
		"on a definition": {map[string]string{"a.sh": defined + defined, "b.sh": defined}, "a.sh", "|f()", "a.sh:1 a.sh:2"},
		"other files":     {map[string]string{"a.sh": defined, "b.sh": defined, "c.sh": "f"}, "c.sh", "|f", "a.sh:1 b.sh:1"},
		"none":            {map[string]string{"a.sh": "jq", "b.sh": defined}, "a.sh", "|jq", ""},
		"source":          {map[string]string{"a.sh": defined, "b.sh": defined, "c.sh": ". ./b.sh\nf"}, "c.sh", "\n|f", "b.sh:1"},
		"source over two files": {
			map[string]string{"a.sh": defined, "c.sh": ". d/l.sh\nf", "d/l.sh": "source m.sh", "d/m.sh": defined}, "c.sh", "\n|f", "d/m.sh:1"},
		"the nearest step": {
			map[string]string{"a.sh": defined, "b.sh": ". a.sh", "c.sh": ". b.sh\n. e.sh\n. d.sh\nf", "d.sh": defined, "e.sh": defined}, "c.sh", "\n|f", "d.sh:1 e.sh:1"},
		"relative to the root": {
			map[string]string{"a.sh": defined, "d/c.sh": ". lib/b.sh\nf", "lib/b.sh": defined}, "d/c.sh", "\n|f", "lib/b.sh:1"},
		"relative to the file first": {
			map[string]string{"d/c.sh": ". lib/b.sh\nf", "d/lib/b.sh": defined, "lib/b.sh": defined}, "d/c.sh", "\n|f", "d/lib/b.sh:1"},
		"with ..":         {map[string]string{"a.sh": defined, "b.sh": defined, "d/c.sh": ". ../b.sh\nf"}, "d/c.sh", "\n|f", "b.sh:1"},
		"out of the root": {map[string]string{"a.sh": defined, "b.sh": defined, "c.sh": ". ../b.sh/../../b.sh\n. /etc/x.sh\nf"}, "c.sh", "\n|f", "a.sh:1 b.sh:1"},
		"a cycle":         {map[string]string{"a.sh": ". b.sh\nf", "b.sh": ". a.sh\n. b.sh", "c.sh": defined}, "a.sh", "\n|f", "c.sh:1"},
	} {
		t.Run(name, func(t *testing.T) { wantDefinition(t, openHandle(t, c.files), c.rel, c.text, c.want) })
	}
}

func TestAnAbsoluteSourcePath(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": defined, "b.sh": defined, "c.sh": ""})
	put(t, h.root, "c.sh", ". "+h.root+"/b.sh\nf")
	wantDefinition(t, h, "c.sh", "\n|f", "b.sh:1")
}

// Where a path leads is what path.Join says, though sourced does not join it.
func TestWhereASourcePathLeads(t *testing.T) {
	texts := map[string]string{}
	for _, rel := range []string{"a.sh", "..a.sh", "d/a.sh", "d/..a.sh", "d/e/a.sh", "d/e/f/a.sh", "d/e/f/b.sh", "x/a.sh"} {
		texts[rel] = ":"
	}

	s, found := loaded(t, texts), 0

	for from, f := range s.files {
		for _, name := range []string{
			"a.sh", "./a.sh", ".//a.sh", "b.sh", "../a.sh", "..//a.sh", "../../a.sh", "../.././a.sh", "../../../a.sh", "../../../../a.sh",
			"e/../a.sh", "e/f/../../a.sh", "e//f/a.sh", "../x/a.sh", "../d/a.sh", "../../x/a.sh", "x/a.sh", "d/e/a.sh", "..a.sh", "./..a.sh", "../..a.sh",
			"..", "../..", "../../../..", ".", "./", "a.sh/", "a.sh/..", "a.sh/../a.sh", "../none.sh", "/a.sh", "/root/d/a.sh", "/root/./d//e/../a.sh", "/root/../a.sh",
		} {
			var want []int32

			to, ok := s.index[path.Join(path.Dir(f.rel), name)]
			if !ok {
				to, ok = s.index[path.Clean(name)]
			}

			if path.IsAbs(name) {
				rel, _ := filepath.Rel(s.root, name)
				to, ok = s.index[rel]
			}

			if ok && to != i32(from) {
				want = append(want, to)
				found++
			}

			state := s.asked().state
			state.files = slices.Clone(s.files)
			state.files[from].facts = &facts{paths: []string{name}}

			if got := state.sourced(&steps{ctx: context.Background()}, i32(from)); !slices.Equal(got, want) {
				t.Errorf("%s in %s leads to %d, want %d", name, f.rel, got, want)
			}
		}
	}

	if found < 80 {
		t.Errorf("only %d paths lead to a file", found)
	}
}

func TestLevelTwoIsBounded(t *testing.T) {
	for n, want := range map[int]string{64: "l63.sh:1", 65: "l63.sh:1 z.sh:1"} {
		files, script := map[string]string{"z.sh": defined, "l63.sh": defined}, strings.Builder{}

		for i := range n {
			rel := fmt.Sprintf("l%02d.sh", i)
			if i != 63 {
				files[rel] = "a"
			}

			// Paths that lead to no file, to the file itself or to the same one again do not count.
			fmt.Fprintf(&script, ". %s\n. ./%s\n. none.sh\n. c.sh\n", rel, rel)
		}

		files["c.sh"] = script.String() + "f"
		wantDefinition(t, openHandle(t, files), "c.sh", "\n|f", want)
	}

	// The first step fits, the second does not: the first one still counts.
	files, script := map[string]string{"b.sh": defined, "c.sh": ". b.sh\n. d.sh\nf\ng", "z.sh": defined + "g() { :; }"}, strings.Builder{}

	for i := range 70 {
		rel := fmt.Sprintf("l%02d.sh", i)
		files[rel] = "g() { :; }"
		script.WriteString(". " + rel + "\n")
	}

	files["d.sh"] = "g() { :; }\n" + script.String()
	h := openHandle(t, files)
	wantDefinition(t, h, "c.sh", "\n|f", "b.sh:1")
	wantDefinition(t, h, "c.sh", "\n|g", "d.sh:1")
}

func TestDefinitionsOfAVariable(t *testing.T) {
	for name, c := range map[string]struct {
		files           map[string]string
		rel, text, want string
	}{
		"global":               {map[string]string{"a.sh": "X=1\nX=2\n: $X", "b.sh": "X=1"}, "a.sh", "$|X", "a.sh:1"},
		"on the definition":    {map[string]string{"a.sh": "X=1", "b.sh": "X=1"}, "a.sh", "|X", "a.sh:1"},
		"another file":         {map[string]string{"a.sh": ": $X", "b.sh": "f() { export X; }", "c.sh": "readonly X"}, "a.sh", "$|X", "b.sh:1 c.sh:1"},
		"source":               {map[string]string{"a.sh": ". c.sh\n: $X", "b.sh": "X=1", "c.sh": "X=1"}, "a.sh", "$|X", "c.sh:1"},
		"local":                {map[string]string{"a.sh": "x=0\nf() {\nlocal x\n: $x\n}\necho $x"}, "a.sh", ": $|x", "a.sh:3"},
		"local, on it":         {map[string]string{"a.sh": "x=0\nf() {\nlocal x\n: $x\n}\necho $x"}, "a.sh", "local |x", "a.sh:3"},
		"global next to local": {map[string]string{"a.sh": "x=0\nf() {\nlocal x\n: $x\n}\necho $x"}, "a.sh", "echo $|x", "a.sh:1"},
		"local of another one": {map[string]string{"a.sh": "f(){ local x; x=1; }\ng(){ echo $x; }"}, "a.sh", "echo $|x", ""},
		"the first assignment": {map[string]string{"a.sh": "f() {\nx=1\nx=2\n}\n: $x", "b.sh": "f() { x=1; }"}, "a.sh", "$|x", "a.sh:2"},
		"not when a file declares it": {
			map[string]string{"a.sh": "f() { x=1; }\n: $x", "b.sh": "x=1"}, "a.sh", "$|x", "b.sh:1"},
		"a loop": {map[string]string{"a.sh": "for i in 1; do\n: $i\ndone"}, "a.sh", "$|i", "a.sh:1"},
		"none":   {map[string]string{"a.sh": "read x; echo $x"}, "a.sh", "$|x", ""},
		"a function and a variable of one name": {
			map[string]string{"a.sh": "x=1\nx() { :; }\necho $x\ny; x"}, "a.sh", "y; |x", "a.sh:2"},
	} {
		t.Run(name, func(t *testing.T) { wantDefinition(t, openHandle(t, c.files), c.rel, c.text, c.want) })
	}
}

// The line is that of the name.
func TestTheLastLineOfADefinition(t *testing.T) {
	for text, c := range map[string]struct{ at, want string }{
		"f() {\n  :\n}\nf":                     {"\n|f", "a.sh:1-3"},
		"function \\\nf {\n  :\n} && f":        {"&& |f", "a.sh:2-4"},
		"X='a\nb'\n: $X":                       {": $|X", "a.sh:1-2"},
		"export Y=1 X=(1\n2)\n: $X":            {": $|X", "a.sh:1-2"},
		"f() {\nlocal x=$(\ng\n)\n: $x\n}":     {": $|x", "a.sh:2-4"},
		"f() {\n\"local\" y x='a\nb'\n: $x\n}": {": $|x", "a.sh:2-3"},
		"f() {\nx='a\nb'\n}\n: $x":             {": $|x", "a.sh:2-3"},
		"x='\n' g\n: $x":                       {": $|x", "a.sh:1-2"},
		"for x in 1 \\\n  2; do\n: $x\ndone":   {": $|x", "a.sh:1"},
		"((x = 1 +\n1))\n: $x":                 {": $|x", "a.sh:1"},
		"f() { :\n}; f() { :\n:\n}\nf":         {"\n|f", "a.sh:1-2 a.sh:2-4"},
	} {
		h := openHandle(t, map[string]string{"a.sh": text})
		wantDefinition(t, h, "a.sh", c.at, c.want)
	}

	// A use has one line, whatever is around it.
	h := openHandle(t, map[string]string{"a.sh": "f() {\n  :\n}\nX=$(\nf\n)\nexport X=(\n)\nX='\n'"})
	wantReferences(t, h, "a.sh", "|f()", "a.sh:5")
	wantReferences(t, h, "a.sh", "|X=$", "a.sh:7 a.sh:9")
}

func TestTheNameAtAPosition(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": "function f { :; }\nreadonly A=1 B=2\n export C=1\ndeclare D=1; typeset E\n# f\nfoo; bar\nfoo() { bar() { :; }; }\n"})

	for text, want := range map[string]string{
		"|function f": "a.sh:1", "function| f": "a.sh:1", "|readonly A": "a.sh:2", "readonly A=1 |B": "a.sh:2", "| export C": "a.sh:3", "|declare D": "a.sh:4",
		"# |f": "", "|foo;": "a.sh:7", "fo|o;": "a.sh:7", "foo|;": "", "foo; |bar": "a.sh:7", "| bar() {": "",
	} {
		wantDefinition(t, h, "a.sh", text, want)
	}

	for _, pos := range []lsp.Position{{Line: 100}, {Line: -1}, {Char: 1 << 40, Line: 4}} {
		pos.Path = filepath.Join(h.root, "a.sh")

		if locs, err := h.Definition(context.Background(), pos); err != nil || len(locs) != 0 {
			t.Errorf("%+v: %+v, %v; want nothing", pos, locs, err)
		}
	}
}

// A word behind the name of the first symbol of a line names nothing, unless a use or a definition stands there.
func TestAWordBehindTheNameOfASymbolNamesNothing(t *testing.T) {
	const text = "log() { printf %s \"deploy done\"; }\nCC=${CC:-gcc}\nREQUIRED=\"curl jq\"\nmain() { log; } # runs log\n" +
		"export  X=1 # one\n  function  f  { :; } # f\nfunction \\\ng { :; } # g\nreadonly \\\n  Y=1 # y\nZ=1; export W=2\n"

	h := openHandle(t, map[string]string{"a.sh": text, "b.sh": "log; f; g; : $CC $REQUIRED $X $Y $Z $W"})

	for at, want := range map[string]string{
		"\"|deploy done": "", "deploy |done": "", "log(|) {": "", "log|() {": "", "|log() {": "a.sh:1",
		":-|gcc}": "", "=|${CC": "", "$|{CC:-": "", "${|CC:-": "a.sh:2", "|CC=": "a.sh:2",
		"\"|curl jq": "", "curl |jq": "", "REQUIRED|=": "", "|REQUIRED=": "a.sh:3",
		"# |runs log": "", "runs |log": "", "}| # runs": "", "{ |log; }": "a.sh:1",
		// In front of the name everything names the symbol.
		"|export  X": "a.sh:5", "ex|port  X": "a.sh:5", "export|  X": "a.sh:5", "export | X": "a.sh:5", "export  |X": "a.sh:5", "X|=1 #": "", "X=1 # |one": "",
		"|  function  f": "a.sh:6", "  |function  f": "a.sh:6", "function | f": "a.sh:6", "f | {": "", "} # |f": "",
		// The name can stand on a later line than the start.
		"|function \\": "a.sh:8", "function |\\": "a.sh:8", "} # |g": "", "| Y=1": "", "|readonly \\": "a.sh:10", "read|only \\": "a.sh:10", "Y=1 # |y": "",
		// Only the first symbol of a line counts for what stands in front of it.
		"|Z=1": "a.sh:11", "; |export W": "", "export |W": "a.sh:11",
	} {
		wantDefinition(t, h, "a.sh", at, want)
	}

	wantReferences(t, h, "a.sh", "\"|deploy", "")
	wantReferences(t, h, "a.sh", ":-|gcc", "")
	wantReferences(t, h, "a.sh", "curl |jq", "")
	wantReferences(t, h, "a.sh", "|export  X", "b.sh:1")
	wantCalls(t, h, "a.sh", "\"|deploy", "", "")
	wantCalls(t, h, "a.sh", "log|() {", "", "")
}

// Only the words of a declaration stand for it, and the blanks at the beginning of its line. Any other word in front
// of it says nothing about it.
func TestAWordInFrontOfADeclarationNamesNothing(t *testing.T) {
	for _, c := range []struct{ text, at, want string }{
		{"case $1 in\n  deploy) TARGET=prod ;;\nesac", "|deploy)", ""},
		{"case $1 in\n  deploy) TARGET=prod ;;\nesac", "|  deploy)", ""},
		{"case $1 in\n  deploy) TARGET=prod ;;\nesac", "deploy)| TARGET", ""},
		{"case $1 in\n  deploy) TARGET=prod ;;\nesac", "|TARGET", "a.sh:2"},
		{"[ \"$ovr\" = \"setsock\" ] && m=x", "|setsock", ""},
		{"[ \"$ovr\" = \"setsock\" ] && m=x", "|[ ", ""},
		{"[ \"$ovr\" = \"setsock\" ] && m=x", "] &|& m", ""},
		{"[ \"$ovr\" = \"setsock\" ] && m=x", "&&| m", ""},
		{"echo curl; export X=1", "|curl", ""},
		{"echo curl; export X=1", ";| export", ""},
		{"echo curl; export X=1", "|export", "a.sh:1"},
		{"echo curl; export X=1", "expor|t X", "a.sh:1"},
		{"echo curl; function f { :; }", "|curl", ""},
		{"echo curl; function f { :; }", "|function", "a.sh:1"},
		{"echo curl; function f { :; }", "function| f", "a.sh:1"},
		{"if a; then f() { :; }; fi", "|if a", ""},
		{"if a; then f() { :; }; fi", "|then", ""},
		{"\t \tdeclare -r  X=1", "\t| \tdeclare", "a.sh:1"},
		{"\t \tdeclare -r  X=1", "|-r  X", "a.sh:1"},
		{"\t \tdeclare -r  X=1", "-r | X", "a.sh:1"},
		{"\t X=1", "\t| X", "a.sh:1"},
		{"f() {\n  local -g X=1\n}", "|  local", "a.sh:2"},
		{"f() {\n  local -g X=1\n}", "|-g", "a.sh:2"},
		// The quotes of a command belong to it.
		{"  \"export\" X=1", "|  \"export", "a.sh:1"},
		{"  \"export\" X=1", "  |\"export", "a.sh:1"},
		{"a; 'export' X=1", "; |'export", "a.sh:1"},
		{"a; 'export' X=1", ";| 'export", ""},
		// An assignment in front of the command is none of its words.
		{"A=curl export X=1", "=|curl", ""},
		{"A=curl export X=1", "|export", "a.sh:1"},
		// The command stands for its first name, and for none when another symbol lies between them.
		{"export X=1 Y=2", "|export", "a.sh:1"},
		{"export X=1 \\\n  Y=2", "|export", "a.sh:1"},
		{"export X=1 \\\n  Y=2", "\n|  Y", ""},
		{"export X=1 \\\n  Y=2", "\n  |Y", "a.sh:2"},
		{"export $(g() { :; }) X=1", "|export", ""},
		{"export $(\ng() { :; }\n) X=1\nh() { :; }", "|g()", "a.sh:2"},
		{"export $(\ng() { :; }\n) X=1\nh() { :; }", "|) X", ""},
		{"export $(\ng() { :; }\n) X=1\nh() { :; }", "|h()", "a.sh:4"},
		// The start of B is in front of that of g, which stands between the two names.
		{"export A=$(\n  function g { :; }\n) B=2\nh() { :; }", "|function", "a.sh:2"},
		// A line that goes on is a line; the blanks in front of its first word count.
		{"a &&\n  X=1", "\n | X", "a.sh:2"},
		{"é😀; export X=1", "|export", "a.sh:1"},
	} {
		h := openHandle(t, map[string]string{"a.sh": c.text})
		pos := cursor(t, h, "a.sh", c.at)

		if front, _, _ := strings.Cut(c.text, "export"); strings.Contains(c.text, "é") {
			pos.Char = lsp.UTF16Col(c.text, len(front))
		}

		locs, err := h.Definition(context.Background(), pos)
		if got := locations(t, h, locs); err != nil || got != c.want {
			t.Errorf("%q at %q: %q, %v; want %q", c.text, c.at, got, err, c.want)
		}
	}
}

// An ignored script is read when a request names it, and only then.
func TestAFileThatIsNotListed(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": defined + "g", "x.sh": "g() { :; }\nf"})
	git, _ := h.git.(*fakeGit)
	git.files = []string{"a.sh"}

	wantDefinition(t, h, "a.sh", "|g", "")
	wantDefinition(t, h, "x.sh", "\n|f", "a.sh:1")
	wantDefinition(t, h, "x.sh", "|g", "x.sh:1")
	wantDefinition(t, h, "a.sh", "|g", "")

	if n := git.calls.Load(); n != 1 {
		t.Errorf("%d git calls, want 1", n)
	}

	put(t, h.root, "broken.sh", "if")
	_, err := h.Definition(context.Background(), lsp.Position{Path: filepath.Join(h.root, "broken.sh")})
	wantError(t, err, "shell syntax error in broken.sh")

	_, err = h.Definition(context.Background(), lsp.Position{Path: filepath.Join(h.root, "none.sh")})
	wantError(t, err, "cannot read none.sh for the shell index")

	// A root above a bound has no definitions, whatever file is named.
	lower(t, &fileLimit, 0)
	_, err = h.x.Open(git, h.root, nil).Definition(context.Background(), cursor(t, h, "x.sh", "\n|f"))
	wantError(t, err, "more than 20000 shell files")
}

func TestTheResultsAreBounded(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": defined + defined + defined, "b.sh": "f"})

	lower(t, &resultLimit, 3)
	wantDefinition(t, h, "b.sh", "|f", "a.sh:1 a.sh:2 a.sh:3")

	resultLimit = 2
	_, err := h.Definition(context.Background(), cursor(t, h, "b.sh", "|f"))
	wantError(t, err, "more than 50000 places")
}

func TestADefinitionEndsWithTheContext(t *testing.T) {
	files, script := map[string]string{}, strings.Builder{}

	for i := range 60 {
		files[fmt.Sprintf("l%02d.sh", i)] = strings.Repeat(". l00.sh; f\n", 100)
		fmt.Fprintf(&script, ". l%02d.sh\n", i)
	}

	files["c.sh"], files["z.sh"] = script.String()+"f", strings.Repeat(defined, 2000)
	h := openHandle(t, files)
	pos := cursor(t, h, "c.sh", "\n|f")

	for looks := 0; ; looks++ {
		if _, err := h.files(context.Background()); err != nil {
			t.Fatal(err)
		}

		// Nothing is computed twice, so every round gets a state of its own.
		fresh, err := newState(context.Background(), h.root, h.state.files)
		if err != nil {
			t.Fatal(err)
		}

		h.state = fresh

		locs, err := h.Definition(countdownFrom(looks), pos)
		if err == nil {
			if len(locs) != 2000 || looks < 3 {
				t.Errorf("%d places after %d looks", len(locs), looks)
			}

			break
		}

		if locs != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("after %d looks: %d places, %v", looks, len(locs), err)
		}
	}
}

// What a request that was cut off has found of the files of level 2 must not stay: without its last file z.sh
// counts too.
func TestAnEndedRequestLeavesNoPartOfTheFilesNear(t *testing.T) {
	missing := numbered(". none%d.sh\n", 2*looks)
	s := loaded(t, map[string]string{
		"a.sh": missing + ". b.sh\nf", "b.sh": missing + ". c.sh\n", "c.sh": missing + ". d.sh\n", "d.sh": defined, "z.sh": defined,
	})
	pos := s.first(t, "a.sh", "f")

	for looks := 0; ; looks++ {
		h := s.asked()
		_, err := h.Definition(countdownFrom(looks), pos)

		locs, again := h.Definition(context.Background(), pos)
		if got := locations(t, h, locs); again != nil || got != "d.sh:1" {
			t.Fatalf("behind a request that ended after %d looks: %q, %v; want d.sh:1", looks, got, again)
		}

		if err == nil {
			if looks < 6 {
				t.Errorf("only %d looks", looks)
			}

			break
		}
	}
}

// Requests of one handle can run at the same time, those for a file that is not listed too.
func TestDefinitionsAtTheSameTime(t *testing.T) {
	h := openHandle(t, map[string]string{
		"a.sh": ". b.sh\nf", "b.sh": defined, "c.sh": "f", "x.sh": ". b.sh\nf", "y.sh": "f() { f; }",
	})
	git, _ := h.git.(*fakeGit)
	git.files = []string{"a.sh", "b.sh", "c.sh"}

	var wg sync.WaitGroup

	for range 4 {
		for rel, want := range map[string]string{"a.sh": "b.sh:1", "c.sh": "b.sh:1", "x.sh": "b.sh:1", "y.sh": "y.sh:1"} {
			pos := cursor(t, h, rel, "|f")

			wg.Go(func() {
				locs, err := h.Definition(context.Background(), pos)
				if got := locations(t, h, locs); err != nil || got != want {
					t.Errorf("the definition of f in %s is %q, %v; want %q", rel, got, err, want)
				}
			})
		}
	}

	wg.Wait()
	wantUse(t, h, "x.sh", "y.sh")

	if n := git.calls.Load(); n != 1 {
		t.Errorf("%d git calls, want 1", n)
	}
}

func wantReferences(t *testing.T, h *Handle, rel, text, want string) {
	t.Helper()

	locs, err := h.References(context.Background(), cursor(t, h, rel, text))
	if got := locations(t, h, locs); err != nil || got != want {
		t.Errorf("the references of %q in %s are %q, %v; want %q", text, rel, got, err, want)
	}
}

// calls returns callers or callees as "f a.sh:1", with the lines of the answer.
func calls(t *testing.T, h *Handle, list []lsp.Call) string {
	t.Helper()

	var out []string

	for _, c := range list {
		rel, err := filepath.Rel(h.root, c.Path)
		if err != nil {
			t.Error(err)
		}

		out = append(out, fmt.Sprintf("%s %s:%d", c.Name, rel, c.Line))
	}

	return strings.Join(out, ", ")
}

func wantCalls(t *testing.T, h *Handle, rel, text, callers, callees string) {
	t.Helper()

	pos := cursor(t, h, rel, text)

	in, err := h.Incoming(context.Background(), pos)
	if got := calls(t, h, in); err != nil || got != callers {
		t.Errorf("the callers of %q in %s are %q, %v; want %q", text, rel, got, err, callers)
	}

	out, err := h.Outgoing(context.Background(), pos)
	if got := calls(t, h, out); err != nil || got != callees {
		t.Errorf("the callees of %q in %s are %q, %v; want %q", text, rel, got, err, callees)
	}
}

func TestReferences(t *testing.T) {
	functions := map[string]string{
		"a.sh": "f() { f; }\nf; f\n", "b.sh": "f\n", "c.sh": defined + "f\n", "d.sh": ". c.sh\nf\n", "e.sh": ". b.sh\nf\n",
	}

	for name, c := range map[string]struct {
		files           map[string]string
		rel, text, want string
	}{
		"a function":                               {functions, "a.sh", "|f()", "a.sh:1 a.sh:2 a.sh:2 b.sh:1 e.sh:2"},
		"one behind source":                        {functions, "c.sh", "|f()", "b.sh:1 c.sh:2 d.sh:2 e.sh:2"},
		"a call of two":                            {functions, "b.sh", "|f", "a.sh:1 a.sh:2 a.sh:2 b.sh:1 c.sh:2 d.sh:2 e.sh:2"},
		"a global variable":                        {map[string]string{"a.sh": "X=1\nX=2\necho $X\nexport X\nf() { local X; X=3; }", "b.sh": ": $X", "c.sh": "X=1; : $X"}, "a.sh", "|X=1", "a.sh:2 a.sh:3 a.sh:4 b.sh:1"},
		"a local variable":                         {map[string]string{"a.sh": "f() {\nlocal x=1\nx=2\n: $x\nlocal x\n}\necho $x", "b.sh": "f() { local x; x=1; }"}, "a.sh", "local |x=", "a.sh:3 a.sh:4 a.sh:5"},
		"next to a local one":                      {map[string]string{"a.sh": "f() {\nlocal x=1\nx=2\n: $x\n}\necho $x\n: $x"}, "a.sh", "echo $|x", "a.sh:6 a.sh:7"},
		"a first assignment":                       {map[string]string{"a.sh": "f() {\nx=1\nx=2\n}\n: $x", "b.sh": ": $x"}, "a.sh", "$|x", "a.sh:3 a.sh:5"},
		"a call without one":                       {map[string]string{"a.sh": "jq; X=1", "b.sh": "jq $X\nx() { jq; }"}, "a.sh", "|jq", "a.sh:1 b.sh:1 b.sh:2"},
		"a variable without one":                   {map[string]string{"a.sh": "jq $HOME", "b.sh": ": $HOME\nf() { HOME=1; }", "c.sh": "f() { local HOME; : $HOME; }", "d.sh": ": $HOME"}, "a.sh", "$|HOME", "a.sh:1 d.sh:1"},
		"nothing at the place":                     {functions, "a.sh", "f() { f; |}", ""},
		"a function, not the variable of its name": {map[string]string{"a.sh": "x() { x=1; : $x; }\nx"}, "a.sh", "|x()", "a.sh:2"},
	} {
		t.Run(name, func(t *testing.T) { wantReferences(t, openHandle(t, c.files), c.rel, c.text, c.want) })
	}
}

func TestCallersAndCallees(t *testing.T) {
	h := openHandle(t, map[string]string{
		"a.sh": "f() { :; }\nmain() { f; f; jq; g; h; }\nf\ng() { h() { f; }; h; }\nr() { r; }\nX=1; : $X",
		"b.sh": "x() { f; }\nf",
		"c.sh": "g() { :; }",
		"d.sh": "g; k",
		"e.sh": "k() { :; }\ntrapped() { trap k EXIT; g; }",
	})

	// b.sh has a function on line 1 next to a call outside of functions: both have line 0.
	wantCalls(t, h, "a.sh", "|f()", "a.sh a.sh:0, main a.sh:1, h a.sh:3, b.sh b.sh:0, x b.sh:0", "")
	wantCalls(t, h, "a.sh", "|main", "", "f a.sh:0, g a.sh:3, h a.sh:3")
	wantCalls(t, h, "a.sh", "|r()", "r a.sh:4", "r a.sh:4")
	wantCalls(t, h, "a.sh", "; |g", "main a.sh:1, d.sh d.sh:0, trapped e.sh:1", "h a.sh:3")
	wantCalls(t, h, "a.sh", "|h()", "main a.sh:1, g a.sh:3", "f a.sh:0")
	wantCalls(t, h, "a.sh", "|X", "", "")
	wantCalls(t, h, "a.sh", "$|X", "", "")
	wantCalls(t, h, "a.sh", "|jq", "main a.sh:1", "")
	wantCalls(t, h, "e.sh", "|k()", "d.sh d.sh:0, trapped e.sh:1", "")
	wantCalls(t, h, "e.sh", "|trapped", "", "g a.sh:3, g c.sh:0, k e.sh:0")
}

// Path, line, name and whether it is a script tell the ends of a call apart, so two that share them are one entry.
func TestCallersAndCalleesHoldNoEntryTwice(t *testing.T) {
	h := openHandle(t, map[string]string{
		"a.sh": "if x; then g() { f; }; else g() { f; g; }; fi\nf() { g; }",
		// The script and its function b.sh are both b.sh on line 1, and they are two entries; x is another one.
		"b.sh": "b.sh() { k; }; k; x() { k; }\nk() { :; }",
		"c.sh": "l\nc.sh() { l; }\nl() { :; }",
	})

	wantCalls(t, h, "a.sh", "|f()", "g a.sh:0", "g a.sh:0")
	wantCalls(t, h, "a.sh", "|g()", "g a.sh:0, f a.sh:1", "g a.sh:0, f a.sh:1")
	wantCalls(t, h, "b.sh", "|k()", "b.sh b.sh:0, b.sh b.sh:0, x b.sh:0", "")
	wantCalls(t, h, "c.sh", "|l()", "c.sh c.sh:0, c.sh c.sh:1", "")
}

// The callees of a name are those of all its definitions, however many files they are in.
func TestCalleesOfAFunctionInTwoFiles(t *testing.T) {
	h := openHandle(t, map[string]string{
		"a.sh": ". g.sh\nf() { g; a; }", "b.sh": ". g.sh\nf() { g; b; }", "c.sh": "f",
		"g.sh": "g() { :; }", "z.sh": "g() { :; }\na() { :; }\nb() { :; }",
	})

	wantCalls(t, h, "c.sh", "|f", "c.sh c.sh:0", "g g.sh:0, a z.sh:1, b z.sh:2")
}

func TestAFunctionThatIsDefinedTwice(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": "if x; then\nf() { a; }\nelse\nf() { b; a; }\nfi\na() { :; }\nb() { :; }\nmain() { f; }"})

	wantDefinition(t, h, "a.sh", "main() { |f", "a.sh:2 a.sh:4")
	wantCalls(t, h, "a.sh", "main() { |f", "main a.sh:7", "a a.sh:5, b a.sh:6")
}

func TestImplementationIsAnError(t *testing.T) {
	_, err := openHandle(t, nil).Implementation(context.Background(), lsp.Position{})
	wantError(t, err, "the shell index has no implementations")
}

func TestEveryAnswerIsBounded(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": "main() { f; g; }\nf() { :; }\ng() { :; }", "b.sh": "f\nx() { f; }"})

	lower(t, &resultLimit, 3)
	wantReferences(t, h, "a.sh", "|f()", "a.sh:1 b.sh:1 b.sh:2")
	wantCalls(t, h, "a.sh", "|f()", "main a.sh:0, b.sh b.sh:0, x b.sh:1", "")

	resultLimit = 1

	for name, text := range map[string]string{"References": "|f()", "Incoming": "|f()", "Outgoing": "|main"} {
		_, err := methods(h)[name](context.Background(), cursor(t, h, "a.sh", text))
		wantError(t, err, "more than 50000 places")
	}
}

// methods returns the four methods that need the whole root, with the number of their results.
func methods(h *Handle) map[string]func(context.Context, lsp.Position) (int, error) {
	places := func(ask func(context.Context, lsp.Position) ([]lsp.Location, error)) func(context.Context, lsp.Position) (int, error) {
		return func(ctx context.Context, pos lsp.Position) (int, error) {
			got, err := ask(ctx, pos)

			return len(got), err
		}
	}
	ends := func(ask func(context.Context, lsp.Position) ([]lsp.Call, error)) func(context.Context, lsp.Position) (int, error) {
		return func(ctx context.Context, pos lsp.Position) (int, error) {
			got, err := ask(ctx, pos)

			return len(got), err
		}
	}

	return map[string]func(context.Context, lsp.Position) (int, error){
		"Definition": places(h.Definition), "References": places(h.References), "Incoming": ends(h.Incoming), "Outgoing": ends(h.Outgoing),
	}
}

func TestEveryAnswerEndsWithTheContext(t *testing.T) {
	files := map[string]string{"main.sh": "f() {\n" + strings.Repeat("f; g $x\n", 1500) + "}\ng() { :; }"}
	for i := range 1500 {
		files[fmt.Sprintf("%04d.sh", i)] = fmt.Sprintf("x%d() { f; }", i)
	}

	h := openHandle(t, files)
	if _, err := h.files(context.Background()); err != nil {
		t.Fatal(err)
	}

	pos := cursor(t, h, "main.sh", "|f()")

	for name, ask := range methods(h) {
		for looks := 0; ; looks++ {
			n, err := ask(countdownFrom(looks), pos)
			if err == nil {
				if n == 0 || looks < 2 && name != "Definition" {
					t.Errorf("%s: %d results after %d looks", name, n, looks)
				}

				break
			}

			if n != 0 || !errors.Is(err, context.Canceled) {
				t.Fatalf("%s after %d looks: %d results, %v", name, looks, n, err)
			}
		}
	}
}

// position returns the place of a mark.
func position(h *Handle, rel string, m mark) lsp.Position {
	return lsp.Position{Path: filepath.Join(h.root, rel), Line: int(m.line), Char: int(m.char)}
}

// An answer has up to 50,000 places and a path up to 4,096 bytes.
func TestThePlacesInOneFileShareItsPath(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": defined + "f\nf\n"})

	locs, err := h.References(context.Background(), cursor(t, h, "a.sh", "|f()"))
	if err != nil || len(locs) != 2 || unsafe.StringData(locs[0].Path) != unsafe.StringData(locs[1].Path) {
		t.Errorf("%+v, %v; want two places with one string", locs, err)
	}
}
