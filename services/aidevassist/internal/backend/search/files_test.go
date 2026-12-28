package search

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/nofollow"
)

// testTree is newTree with a context that lasts as long as the test.
func testTree(t *testing.T, root *os.File, globs scope, exclude func(string) bool) *tree {
	t.Helper()

	tr := newTree(context.Background(), root, globs, exclude)
	t.Cleanup(tr.cancel)

	return tr
}

// selected returns those of names that the rules select in the directory dir.
func selected(t *testing.T, dir string, exclude func(string) bool, globs []string, names ...string) []string {
	t.Helper()

	s, err := parseScope(context.Background(), globs)
	if err != nil {
		t.Fatal(err)
	}

	tr, out := testTree(t, mustRoot(t, dir), s, exclude), []string{}

	for _, name := range names {
		if tr.selects(name) {
			out = append(out, name)
		}
	}

	return out
}

func wantSelected(t *testing.T, got []string, want ...string) {
	t.Helper()

	if !slices.Equal(got, want) {
		t.Errorf("selected %q, want %q", got, want)
	}
}

func TestCleanNames(t *testing.T) {
	long := strings.Repeat("d/", 2047) + "xy" // 4,096 bytes
	names := []string{
		"a", "a//b", "./c", "x/../d", ".gitignore", "sub/.gitattributes", long, // kept
		"../x", "/abs", ".", "", ".git", ".git/config", "sub/.git/hooks/x", "bad\xff.txt", long + "z", strings.Repeat("x", 300_000),
	}

	if got, want := cleanNames(context.Background(), names), []string{"a", "a/b", "c", "d", ".gitignore", "sub/.gitattributes", long}; !slices.Equal(got, want) {
		t.Errorf("cleanNames = %.200q, want %.200q", got, want)
	}
}

func TestOrderIsByComponent(t *testing.T) {
	want := []string{"a", "a/x", "a/x y", "a-b/x", "a.go", "z/1", "z-1.txt", "é"}
	names := []string{"é", "z-1.txt", "a.go", "a/x y", "z/1", "a-b/x", "a", "a/x", "a.go", "a"}

	if got, err := inOrder(context.Background(), names); err != nil || !slices.Equal(got, want) {
		t.Errorf("inOrder = %q, %v; want %q", got, err, want)
	}
}

func TestScopeSelects(t *testing.T) {
	names := []string{"a/one.txt", "b.txt"}

	for _, c := range []struct{ globs, want []string }{
		{nil, names},
		{[]string{"*.txt"}, names},
		{[]string{"a"}, nil},
		{[]string{"a/"}, nil},
		{[]string{"/a"}, nil},
		{[]string{"./a/**"}, nil},
		{[]string{"a/**"}, names[:1]},
		{[]string{"!a"}, names[1:]},
		{[]string{"!a/**"}, names[1:]},
		// The directory itself is excluded, so nothing below it comes back.
		{[]string{"!a", "a/one.txt"}, nil},
		// Here only what lies below was excluded.
		{[]string{"!a/**", "a/one.txt"}, names[:1]},
		{[]string{"*.txt", "!b.txt"}, names[:1]},
		{[]string{"!b.txt", "*.txt"}, names},
		// Comments and blanks are no globs.
		{[]string{"#x", "!", "  "}, names},
	} {
		if got := selected(t, t.TempDir(), nil, c.globs, names...); !slices.Equal(got, c.want) {
			t.Errorf("%q selects %q, want %q", c.globs, got, c.want)
		}
	}
}

func TestHiddenFilesNeedAPositiveGlob(t *testing.T) {
	names := []string{".github/w.yml", ".hidden", "a/.b/c.yml", "a.txt"}

	for _, c := range []struct{ globs, want []string }{
		{nil, names[3:]},
		{[]string{"!*.txt"}, nil},
		{[]string{".github/**"}, names[:1]},
		{[]string{"**/*.yml"}, []string{names[0], names[2]}},
		{[]string{"**"}, names},
	} {
		if got := selected(t, t.TempDir(), nil, c.globs, names...); !slices.Equal(got, c.want) {
			t.Errorf("%q selects %q, want %q", c.globs, got, c.want)
		}
	}
}

func TestIgnoreFiles(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, ".ignore", "# generated\ngen.go\n!.sample\n/out/\n{broken\n!.h\n")

	names := []string{".h/.y", ".h/x", ".sample", "a.go", "gen.go", "out/deep/y", "out/x", "sub/gen.go", "sub/out/x"}

	wantSelected(t, selected(t, dir, nil, nil, names...), ".h/x", ".sample", "a.go", "sub/out/x")
	// A scope lifts no ignore rule.
	wantSelected(t, selected(t, dir, nil, []string{"**/gen.go"}, names...))
	wantSelected(t, selected(t, dir, nil, []string{"**"}, names...), ".h/.y", ".h/x", ".sample", "a.go", "sub/out/x")
}

func TestAByteOrderMarkIsNoPartOfTheFirstRule(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, ".ignore", "\ufeffgen.go\n")
	put(t, dir, "sub/.gitignore", "\ufeff*.log\nb.txt\n")

	for _, name := range []string{"gen.go", "sub/a.log", "sub/b.txt", "sub/c.txt"} {
		put(t, dir, name, "x")
	}

	got, err := walkTree(context.Background(), t, dir, nil, nil, []string{"gen.go"}, []string{"sub"})
	if err != nil {
		t.Fatal(err)
	}

	wantSelected(t, got, "sub/c.txt")
}

func TestPrecedenceOfIgnoreFiles(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, ".ignore", "a.txt\nb.txt\nc.txt\nlast.txt\n!last.txt\nshut/\n")
	put(t, dir, ".rgignore", "sub/b.txt\n!c.txt\n")
	put(t, dir, "sub/.ignore", "!a.txt\n!b.txt\n")
	put(t, dir, "shut/.ignore", "!x.txt\n")
	put(t, dir, "shut/.rgignore", "!x.txt\n")

	wantSelected(t, selected(t, dir, nil, nil, "a.txt", "c.txt", "last.txt", "shut/x.txt", "sub/a.txt", "sub/b.txt"),
		"c.txt",     // .rgignore comes before .ignore
		"last.txt",  // the last matching line of a file
		"sub/a.txt", // the nearest file of one kind; sub/b.txt loses to the .rgignore above
	)
}

func TestIgnoreFilesThatAreNotRead(t *testing.T) {
	outer := t.TempDir()
	put(t, outer, ".ignore", "above.txt\n")

	dir := filepath.Join(outer, "root")
	put(t, dir, ".gitignore", "git.txt\n") // git reads this one for the root
	put(t, dir, "rules", "linked.txt\n")
	put(t, dir, "big/.ignore", "big.txt\n"+strings.Repeat("#", nofollow.MaxSize))
	put(t, dir, "excluded/.ignore", "x.txt\n")
	put(t, dir, "directory/.ignore/x", "")
	link(t, "rules", filepath.Join(dir, ".ignore"))

	names := []string{"above.txt", "big/big.txt", "directory/x.txt", "excluded/x.txt", "git.txt", "linked.txt"}
	exclude := func(rel string) bool { return rel == "excluded/.ignore" }

	wantSelected(t, selected(t, dir, exclude, nil, names...), names...)
}

func TestExcludeComesBeforeEveryOtherRule(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, ".ignore", "!secrets\n!key.pem\n")

	names := []string{"a.txt", "key.pem", "secrets/deep/x.txt", "secrets/x.txt"}
	exclude := func(rel string) bool { return rel == "secrets" || strings.HasSuffix(rel, ".pem") }

	for _, globs := range [][]string{nil, {"**"}, {"**", "key.pem", "secrets/x.txt"}} {
		if got := selected(t, dir, exclude, globs, names...); !slices.Equal(got, names[:1]) {
			t.Errorf("%q selects %q, want %q", globs, got, names[:1])
		}
	}
}

// An Exclude that panics must not leave a directory behind that counts as allowed.
func TestAPanicOfExcludeAllowsNothing(t *testing.T) {
	tr := testTree(t, mustRoot(t, t.TempDir()), scope{}, func(rel string) bool {
		if rel == "d" {
			panic("boom")
		}

		return false
	})

	for i := range 2 {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("call %d: no panic", i)
				}
			}()

			if tr.selects("d/x.txt") {
				t.Errorf("call %d: d/x.txt is selected", i)
			}
		}()
	}
}

func TestGitignoreCountsInAWalkedRepository(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, ".gitignore", "*.log\n!a.log\n")
	put(t, dir, ".ignore", "a.log\n")

	root := mustRoot(t, dir)
	tr := testTree(t, root, scope{}, nil)

	for _, walked := range []bool{false, true} {
		f := &folder{walked: walked}
		tr.readRules(f, ".", root)

		if got := f.ignores[gitKind] != nil; got != walked {
			t.Errorf("walked %v: .gitignore was read = %v", walked, got)
		}

		if rule := f.rule(tr.ctx, "b.log", false); (rule != nil && !rule.not) != walked {
			t.Errorf("walked %v: rule for b.log = %+v", walked, rule)
		}

		// .ignore comes first.
		if rule := f.rule(tr.ctx, "a.log", false); rule == nil || rule.not {
			t.Errorf("walked %v: rule for a.log = %+v", walked, rule)
		}
	}
}
