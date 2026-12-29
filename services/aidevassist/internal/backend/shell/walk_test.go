package shell

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/graph"
)

var _ graph.Server = (*Handle)(nil)

func TestTheKindAndTheColumnOfACall(t *testing.T) {
	h := openHandle(t, map[string]string{
		"a.sh": "f() { :; }\n  main() { f; g; }\n: é; function g { f; }\nf\n",
		"b.sh": "b.sh() { k; }; k\nk() { :; }\n",
	})
	in := func(rel string, line, char int, name string, kind int) lsp.Call {
		return lsp.Call{Name: name, Path: filepath.Join(h.root, rel), Line: line, Char: char, Kind: kind}
	}

	for _, c := range []struct {
		rel, text string
		ask       func(context.Context, lsp.Position) ([]lsp.Call, error)
		want      []lsp.Call
	}{
		{"a.sh", "|f()", h.Incoming, []lsp.Call{in("a.sh", 0, 0, "a.sh", lsp.KindFile), in("a.sh", 1, 2, "main", lsp.KindFunction), in("a.sh", 2, 14, "g", lsp.KindFunction)}},
		{"a.sh", "|main", h.Outgoing, []lsp.Call{in("a.sh", 0, 0, "f", lsp.KindFunction), in("a.sh", 2, 14, "g", lsp.KindFunction)}},
		{"b.sh", "|k()", h.Incoming, []lsp.Call{in("b.sh", 0, 0, "b.sh", lsp.KindFile), in("b.sh", 0, 0, "b.sh", lsp.KindFunction)}},
	} {
		got, err := c.ask(context.Background(), cursor(t, h, c.rel, c.text))
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s in %s: %+v, %v; want %+v", c.text, c.rel, got, err, c.want)
		}
	}
}

// Nothing calls a script and its calls are not asked. Its entry stands at line 0, column 0, where each of these
// scripts has a call of its own.
func TestTheEntryOfAScriptHasNoCallersAndNoCallees(t *testing.T) {
	for _, content := range []string{"k\nk() { :; }", "k\nk() { g; }\ng() { :; }"} {
		h := openHandle(t, map[string]string{"a.sh": content})
		script := lsp.Call{Name: "a.sh", Path: filepath.Join(h.root, "a.sh"), Kind: lsp.KindFile}

		found, err := h.Incoming(context.Background(), cursor(t, h, "a.sh", "|k()"))
		if err != nil || !slices.Equal(found, []lsp.Call{script}) {
			t.Fatalf("the callers of k in %q: %+v, %v; want the script", content, found, err)
		}

		for name, ask := range map[string]func(context.Context, lsp.Call) ([]lsp.Call, error){"callers": h.Callers, "callees": h.Callees} {
			if got, err := ask(context.Background(), script); err != nil || len(got) != 0 {
				t.Errorf("the %s of the script %q: %+v, %v; want none", name, content, got, err)
			}
		}
	}
}

// The entry stands at the first column of the name, wherever in the name or in front of it the position is.
func TestPrepareNamesTheFunctionAtAPlace(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": "main() { f; jq; }\nX=1; : $X\nexport Y=1\nfunction f { :; }\n# main\n  g() { :; }\nfunction \\\n  far { :; }\n"})

	for text, name := range map[string]string{
		"|main()": "|main()", "ma|in()": "|main()", "{ |f;": "{ |f;", "; |jq": "; |jq", "; j|q": "; |jq",
		"|function f": "function |f", "func|tion f": "function |f", "| g()": " |g()", "\n|  g()": " |g()", "|function \\": "|far",
		"|X=1": "", "$|X": "", "|export Y": "", "# |main": "", "main() |{": "",
	} {
		pos := cursor(t, h, "a.sh", text)

		var entries []lsp.Call

		if name != "" {
			at := cursor(t, h, "a.sh", name)
			word := strings.TrimRight(name[strings.Index(name, "|")+1:], "();")
			entries = []lsp.Call{{Name: word, Path: at.Path, Line: at.Line, Char: at.Char, Kind: lsp.KindFunction}}
		}

		got, err := h.Prepare(context.Background(), pos)
		if err != nil || !slices.Equal(got, entries) {
			t.Errorf("%q: %+v, %v; want %+v", text, got, err, entries)

			continue
		}

		for _, entry := range got {
			sameAtItsPlace(t, h, entry, pos)
		}
	}
}

// sameAtItsPlace checks that an entry is answered as the position that it was prepared for.
func sameAtItsPlace(t *testing.T, h *Handle, entry lsp.Call, pos lsp.Position) {
	t.Helper()

	for name, ask := range map[string]struct {
		entry func(context.Context, lsp.Call) ([]lsp.Call, error)
		place func(context.Context, lsp.Position) ([]lsp.Call, error)
	}{"callers": {h.Callers, h.Incoming}, "callees": {h.Callees, h.Outgoing}} {
		got, err := ask.entry(context.Background(), entry)
		want, wantErr := ask.place(context.Background(), pos)

		if err != nil || wantErr != nil || !slices.Equal(got, want) {
			t.Errorf("the %s of %s: %+v, %v; at its place %+v, %v", name, entry.Name, got, err, want, wantErr)
		}
	}
}

// A recursive function calls itself: the walk knows it as its start and does not ask it again.
func TestAWalkAsksARecursiveStartOnce(t *testing.T) {
	h := openHandle(t, map[string]string{
		"a.sh": "recurse() {\n  recurse\n}\n", "b.sh": "function again {\n  again\n}\n", "c.sh": "  blank() {\n  blank\n}\n",
	})

	for _, at := range [][2]string{
		{"a.sh", "|recurse()"}, {"a.sh", "rec|urse()"}, {"b.sh", "function |again"}, {"b.sh", "|function again"},
		{"b.sh", "function ag|ain"}, {"c.sh", "|  blank()"}, {"c.sh", "  bl|ank()"},
	} {
		for _, dir := range []graph.Direction{graph.In, graph.Out} {
			res, err := graph.Walk(context.Background(), h, cursor(t, h, at[0], at[1]),
				graph.Query{Root: h.root, Dir: dir, Depth: 3, Requests: 1})
			if err != nil || res.Missing != (graph.Missing{}) || res.Requests != 1 || len(res.Hits) != 1 {
				t.Errorf("%q, direction %d: %+v, %v; want one hit after one request, complete", at[1], dir, res, err)
			}
		}
	}
}

func TestPrepareEndsWithTheContext(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": defined})

	for looks := 0; ; looks++ {
		got, err := h.x.Open(h.git, h.root, nil).Prepare(countdownFrom(looks), cursor(t, h, "a.sh", "|f()"))
		if err == nil {
			if len(got) != 1 || looks == 0 {
				t.Errorf("%d entries after %d looks", len(got), looks)
			}

			break
		}

		if got != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("after %d looks: %+v, %v; want the error of the context only", looks, got, err)
		}
	}
}

func TestAnEntryOfEveryFunctionOfThisRepository(t *testing.T) {
	h, asked := repository(t), 0

	s, err := h.files(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	for _, f := range s.files {
		for _, sym := range f.facts.symbols {
			if sym.fn == none {
				continue
			}

			pos := lsp.Position{Path: filepath.Join(h.root, f.rel), Line: int(sym.line), Char: int(sym.char)}

			entries, err := h.Prepare(context.Background(), pos)
			if err != nil || len(entries) != 1 || entries[0].Name != f.facts.names[sym.name] {
				t.Fatalf("%s:%d: %+v, %v", f.rel, pos.Line+1, entries, err)
			}

			asked++

			sameAtItsPlace(t, h, entries[0], pos)
		}
	}

	if asked < 83 {
		t.Errorf("only %d functions", asked)
	}
}

func TestAStartInAFileThatIsNotInTheIndex(t *testing.T) {
	h := openHandle(t, map[string]string{"a.sh": "f() { :; }", "x.sh": "g() { f; }\ng", "broken.sh": "if", "hidden.sh": "if", "secret.sh": defined})
	git, _ := h.git.(*fakeGit)
	git.files = []string{"a.sh", "broken.sh", "secret.sh"}
	h.exclude = func(_ context.Context, rel string) bool { return rel == "secret.sh" }

	for rel, text := range map[string]string{
		"x.sh":      "x.sh is not among the files that git lists",
		"broken.sh": "shell syntax error in broken.sh",
		"hidden.sh": "shell syntax error in hidden.sh",
		"secret.sh": "cannot read secret.sh for the shell index",
		"none.sh":   "cannot read none.sh for the shell index",
		"../o.sh":   "cannot read ../o.sh for the shell index",
	} {
		pos := lsp.Position{Path: filepath.Join(h.root, rel)}

		_, err := h.Prepare(context.Background(), pos)
		wantError(t, err, text)

		_, err = graph.Walk(context.Background(), h, pos, graph.Query{Root: h.root, Depth: 2, Requests: graph.MaxRequests})
		wantError(t, err, text)
	}
}

// Counted by hand in install/install.sh: config_check is called by configure_repair and configure_missing, both by
// configure, and that by main. No other script of the repository calls one of them.
func TestAWalkOverTheScriptsOfThisRepository(t *testing.T) {
	h := repository(t)
	git, _ := h.git.(*fakeGit)

	res, err := graph.Walk(context.Background(), h, cursor(t, h, "install/install.sh", "\n|config_check() {"),
		graph.Query{Root: h.root, Depth: 3, Requests: graph.MaxRequests})
	if err != nil {
		t.Fatal(err)
	}

	var got []string

	for _, hit := range res.Hits {
		rel, err := filepath.Rel(h.root, hit.Path)
		if err != nil {
			t.Fatal(err)
		}

		got = append(got, fmt.Sprintf("%s %s %d/%d", rel, hit.Name, hit.Hop, hit.Kind))

		// The place of a hit is that of its name.
		if at := cursor(t, h, rel, "\n|"+hit.Name+"() {"); at.Line != hit.Line || at.Char != hit.Char {
			t.Errorf("%s stands at %d:%d, the hit says %d:%d", hit.Name, at.Line, at.Char, hit.Line, hit.Char)
		}
	}

	want := "install/install.sh configure_repair 1/12, install/install.sh configure_missing 1/12, install/install.sh configure 2/12, install/install.sh main 3/12"
	if strings.Join(got, ", ") != want || res.Missing != (graph.Missing{}) || res.Requests != 4 {
		t.Errorf("hits %q after %d requests, missing %+v; want %q", got, res.Requests, res.Missing, want)
	}

	if n := git.calls.Load(); n != 1 {
		t.Errorf("the files were listed %d times, want once", n)
	}
}
