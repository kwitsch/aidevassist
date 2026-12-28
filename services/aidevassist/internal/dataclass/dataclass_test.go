package dataclass

import (
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestOf(t *testing.T) {
	rules := Rules{
		C2: []string{"docs/contracts/**", "shared"},
		C3: []string{"**/.env*", "secrets", "deploy/*.tfvars", "a/**/z.txt", "shared/keys"},
	}

	for _, c := range []struct {
		path    string
		class   Class
		pattern string
	}{
		{"main.go", C1, ""},
		{".env", C3, "**/.env*"},
		{"app/.env.local", C3, "**/.env*"},
		{"app/env", C1, ""},
		{"secrets", C3, "secrets"},
		{"secrets/a/b.txt", C3, "secrets"},
		{"x/secrets/a.txt", C1, ""},
		{"Secrets/a.txt", C1, ""},
		{"deploy/prod.tfvars", C3, "deploy/*.tfvars"},
		{"deploy/.hidden.tfvars", C3, "deploy/*.tfvars"},
		{"deploy/sub/x.tfvars", C1, ""},
		{"a/z.txt", C3, "a/**/z.txt"},
		{"a/b/c/z.txt", C3, "a/**/z.txt"},
		{"a/b/z.txt/more", C3, "a/**/z.txt"},
		{"docs/contracts/x/y.md", C2, "docs/contracts/**"},
		{"shared/x", C2, "shared"},
		{"shared/keys/k", C3, "shared/keys"},
		{"./x/../secrets//a", C3, "secrets"},
	} {
		if class, pattern := rules.Of(c.path); class != c.class || pattern != c.pattern {
			t.Errorf("Of(%q) = %s, %q; want %s, %q", c.path, class, pattern, c.class, c.pattern)
		}
	}
}

// A project file is foreign input: a long pattern must not stall the daemon.
func TestOfWithManyDoubleStars(t *testing.T) {
	rules := Rules{C3: []string{strings.Repeat("**/", 500) + "x"}}

	if class, _ := rules.Of("a/b/c/d/e/f/g/h/i/j/k/l/m/n"); class != C1 {
		t.Errorf("class = %s, want C1", class)
	}
}

// Alternating ** segments are not collapsed: without memoization each placement is tried again.
func TestOfWithAlternatingDoubleStars(t *testing.T) {
	rules := Rules{C3: []string{strings.Repeat("**/a/", 30) + "b"}}
	segments := strings.Split(strings.Repeat("a/", 30)+"c", "/")

	done := make(chan Class, 1)

	go func() {
		class, _ := rules.Of(strings.Join(segments, "/"))
		done <- class
	}()

	select {
	case class := <-done:
		if class != C1 {
			t.Errorf("class = %s, want C1", class)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Of with alternating ** did not finish within 5s")
	}
}

// The components of a path below which a file is searched are at most 2,048, and a pattern of the length
// that Check allows has at most 512. A match looks at each pair of them about once.
func TestAMatchIsLinearInBothLengths(t *testing.T) {
	segments := strings.Split(strings.Repeat("d/", 2047)+"d", "/")

	for _, pattern := range []string{
		strings.Repeat("**/d/", 200) + "z",
		strings.Repeat("**/", 341) + "z",
		strings.Repeat("d/**/", 200) + "z",
		strings.Repeat("d/", 511) + "z",
	} {
		if err := Check(pattern); err != nil {
			t.Fatal(err)
		}

		m := newMatcher(segments)
		if m.match(pattern) {
			t.Errorf("%.20s... matches", pattern)
		}

		if limit := (strings.Count(pattern, "/") + 1) * (len(segments) + 1); m.steps > limit {
			t.Errorf("%.20s... took %d steps, want at most %d", pattern, m.steps, limit)
		}
	}
}

// slowMatch says what a pattern means, by trying every placement of every **. It is the matcher this
// package had, without its memo.
func slowMatch(pattern, segments []string) bool {
	switch {
	case len(pattern) == 0:
		return true
	case pattern[0] == "**":
		for i := range len(segments) + 1 {
			if slowMatch(pattern[1:], segments[i:]) {
				return true
			}
		}

		return false
	case len(segments) == 0:
		return false
	}

	ok, err := path.Match(pattern[0], segments[0])

	return err == nil && ok && slowMatch(pattern[1:], segments[1:])
}

func TestMatchKeepsTheMeaningOfThePatterns(t *testing.T) {
	// The same patterns in every run.
	random := rand.New(rand.NewPCG(1, 2))

	pick := func(from []string, most int) []string {
		out := make([]string, random.IntN(most+1))
		for i := range out {
			out[i] = from[random.IntN(len(from))]
		}

		return out
	}

	matched := 0

	const rounds = 100_000

	for range rounds {
		// Among them what Check refuses: no component, an empty and a malformed one.
		pattern := strings.Join(pick([]string{"**", "**", "**", "a", "a", "b", "*", "a*", "*b", "[", ""}, 7), "/")
		segments := pick([]string{"a", "a", "b", "ab", "c", "[", ""}, 7)

		want := slowMatch(strings.Split(pattern, "/"), segments)
		if want {
			matched++
		}

		// One matcher tries all patterns of a call, so nothing may be left from the one before.
		m := newMatcher(segments)
		m.match("**/a/**/b")

		if got := m.match(pattern); got != want {
			t.Fatalf("match(%q, %q) = %v, want %v", pattern, segments, got, want)
		}
	}

	if matched < rounds/10 || matched > rounds*9/10 {
		t.Errorf("%d of %d pairs match: the test shows little", matched, rounds)
	}
}

func TestOfUntilStopsBetweenTwoPatterns(t *testing.T) {
	rules := Rules{C2: []string{"x", "docs"}, C3: []string{"y", "secrets"}}

	for _, c := range []struct {
		path    string
		asked   int // how often stop is asked before it returns true
		class   Class
		pattern string
	}{
		{"main.go", 5, C1, ""},
		{"docs/a", 5, C2, "docs"},
		{"secrets/a", 5, C3, "secrets"},
		{"secrets/a", 2, C3, ""}, // unknown is never open
		{"docs/a", 4, C3, ""},
		{"main.go", 1, C3, ""},
	} {
		asked := 0

		class, pattern := rules.OfUntil(c.path, func() bool {
			asked++

			return asked >= c.asked
		})
		if class != c.class || pattern != c.pattern || asked > c.asked {
			t.Errorf("OfUntil(%q) with an end at question %d = %s, %q after %d; want %s, %q", c.path, c.asked, class, pattern, asked, c.class, c.pattern)
		}
	}
}

func TestCheckBoundsTheLength(t *testing.T) {
	longest := strings.Repeat("**/d/", 204) + "aaaa"

	if err := Check(longest); len(longest) != 1024 || err != nil {
		t.Errorf("%d bytes: %v", len(longest), err)
	}

	if err := Check(longest + "a"); err == nil || err.Error() != "must not be longer than 1024 bytes" {
		t.Errorf("one byte more: %v", err)
	}
}

func TestCheck(t *testing.T) {
	for _, ok := range []string{"secrets", "**", "**/.env*", "a/**/b", "deploy/*.tfvars", "with space/x", "*.pem", "é*"} {
		if err := Check(ok); err != nil {
			t.Errorf("Check(%q) = %v", ok, err)
		}
	}

	for _, bad := range []string{
		"", ".", "..", "/abs", "./a", "a/", "a//b", "a/../b", "../a", "!a", " a", "a ", "a\tb", "a\nb",
		"a?", "a,b", "[ab]", "{a}", "(a)", `a\b`, "a**", "**a/b", "a/***",
	} {
		if err := Check(bad); err == nil {
			t.Errorf("Check(%q) accepted the pattern", bad)
		}
	}

	if err := Check("a?.pem"); err == nil || !strings.Contains(err.Error(), "use *") {
		t.Errorf("Check with ? = %v, want a message that names *", err)
	}
}

func TestRefuse(t *testing.T) {
	rules := Rules{C2: []string{"docs"}, C3: []string{"**/*.pem"}}

	for _, c := range []struct {
		min   Class
		paths []string
		want  string
	}{
		{C2, []string{"a.go", "docs/x.md", "k.pem"}, "docs/x.md is C2 (data_classes.c2 pattern docs)"},
		{C3, []string{"a.go", "docs/x.md", "k.pem"}, "k.pem is C3 (data_classes.c3 pattern **/*.pem)"},
		{C2, []string{"a.go"}, ""},
		{C3, nil, ""},
	} {
		if got := rules.Refuse(c.min, c.paths...); got != c.want {
			t.Errorf("Refuse(%s, %q) = %q, want %q", c.min, c.paths, got, c.want)
		}
	}
}

func TestRefuseNamedFollowsLinks(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()

	if err := os.Mkdir(filepath.Join(root, "secrets"), 0o700); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{filepath.Join(root, "secrets", "a.txt"), filepath.Join(root, "plain.txt"), filepath.Join(outside, "o.txt")} {
		if err := os.WriteFile(name, []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	alias := filepath.Join(outside, "alias")

	for link, target := range map[string]string{
		filepath.Join(root, "link.txt"): "secrets/a.txt",
		filepath.Join(root, "dir"):      "secrets",
		filepath.Join(root, "out.txt"):  filepath.Join(outside, "o.txt"),
		alias:                           root,
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}

	rules := Rules{C3: []string{"secrets"}}

	// The root itself may be named through a link.
	for _, dir := range []string{root, alias} {
		for name, refused := range map[string]bool{
			"secrets/a.txt": true, "secrets/missing.txt": true, "link.txt": true, "dir/a.txt": true,
			"plain.txt": false, "out.txt": false, "missing.txt": false,
		} {
			want := ""
			if refused {
				want = name + " is C3 (data_classes.c3 pattern secrets)"
			}

			if got := rules.RefuseNamed(dir, C3, "plain.txt", name); got != want {
				t.Errorf("RefuseNamed(%q) = %q, want %q", name, got, want)
			}
		}
	}
}

func TestRestrictedReturnsANewSlice(t *testing.T) {
	rules := Rules{C2: append(make([]string, 0, 8), "a"), C3: append(make([]string, 0, 8), "b")}

	if got := rules.Restricted(C2); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("Restricted(C2) = %q", got)
	}

	got := rules.Restricted(C3)
	if !slices.Equal(got, []string{"b"}) {
		t.Errorf("Restricted(C3) = %q", got)
	}

	got[0] = "changed"
	if rules.C3[0] != "b" {
		t.Error("Restricted shares the slice of the rules")
	}

	if got := (Rules{}).Restricted(C2); len(got) != 0 {
		t.Errorf("Restricted without patterns = %q", got)
	}
}

func TestClassNames(t *testing.T) {
	if got := C1.String() + C2.String() + C3.String(); got != "C1C2C3" {
		t.Errorf("names = %s", got)
	}
}

// git and Claude Code do not take a plain file for "name/**", the matcher does.
func TestExpandAddsTheBareFormOfATrailingGlobstar(t *testing.T) {
	got := Expand([]string{"secrets/**", "a/**/**", "**", "**/**", "keep/*", "**/x/**"})
	want := []string{"secrets/**", "secrets", "a/**/**", "a", "**", "**/**", "keep/*", "**/x/**", "**/x"}

	if !slices.Equal(got, want) {
		t.Errorf("Expand = %q, want %q", got, want)
	}
}

func TestOfResolvedSeesThroughALink(t *testing.T) {
	root := t.TempDir()

	if err := os.MkdirAll(filepath.Join(root, "secrets"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(root, "secrets", "k.go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink("secrets/k.go", filepath.Join(root, "link.go")); err != nil {
		t.Fatal(err)
	}

	rules := Rules{C3: []string{"secrets"}}

	for name, want := range map[string]Class{"link.go": C3, "secrets/k.go": C3, "open.go": C1} {
		if class, _ := rules.OfResolved(root, name); class != want {
			t.Errorf("OfResolved(%s) = %v, want %v", name, class, want)
		}
	}
}
