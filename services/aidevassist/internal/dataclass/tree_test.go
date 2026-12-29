package dataclass

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func never() bool { return false }

// countLooks counts the files and directories that are looked at.
func countLooks(t *testing.T) *int {
	t.Helper()

	old, n := lstat, new(int)
	lstat = func(name string) (os.FileInfo, error) {
		*n++

		return old(name)
	}

	t.Cleanup(func() { lstat = old })

	return n
}

// plainly is the class of a path by the rules alone: every path resolved from the root of the file system on.
func plainly(r Rules, root, name string) (Class, string) {
	class, pattern := r.Of(name)

	base, err := filepath.EvalSymlinks(root)
	if err != nil {
		return class, pattern
	}

	target, err := filepath.EvalSymlinks(filepath.Join(base, name))
	if err != nil {
		return class, pattern
	}

	if rel, err := filepath.Rel(base, target); err == nil && filepath.IsLocal(rel) {
		if c, p := r.Of(rel); c > class {
			return c, p
		}
	}

	return class, pattern
}

func TestATreeSeesThroughEveryLink(t *testing.T) {
	outside := t.TempDir()
	root := filepath.Join(outside, "root")

	for _, dir := range []string{"secrets/deep", "docs", "open/deep"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	for _, name := range []string{"secrets/k", "secrets/deep/k", "docs/d", "open/o", "open/deep/o", "../out"} {
		if err := os.WriteFile(filepath.Join(root, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	for name, target := range map[string]string{
		"file": "secrets/k", "dir": "secrets", "open/up": "../secrets/deep", "twice": "file", "through": "dir/deep/k", "secrets/out": "../open/o",
		"c2": "docs/d", "away": "../out", "back": "../root/secrets", "gone": "nowhere", "loop": "loop", "top": ".", "absolute": filepath.Join(root, "secrets"), "../alias": "root",
	} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}

	rules := Rules{C2: []string{"docs"}, C3: []string{"secrets"}}
	hidden := 0

	for _, dir := range []string{root, filepath.Join(outside, "alias"), filepath.Join(outside, "missing")} {
		tree := rules.Below(dir)

		for _, name := range []string{
			"secrets/k", "secrets/missing", "secrets/out", "secrets", "docs/d", "docs", "open/o", "open/deep/o", "open", "file", "dir/k", "dir/deep/k", "dir/missing", "dir",
			"open/up/k", "open/up", "twice", "through", "c2", "away", "back/k", "back/deep/k", "gone", "gone/x", "loop", "loop/x", "top/secrets/k", "top/top/file", "absolute/k",
			"open/o/x", "missing", "missing/x", ".", "", "..", "../out", "../root/secrets/k", "./open/../secrets/k", "open//o", "/open/o", "/dir/k",
		} {
			class, pattern := plainly(rules, dir, name)
			if first, _, _ := strings.Cut(name, "/"); first == "loop" && filepath.Base(dir) != "missing" {
				class, pattern = C3, "" // it never comes to an end
			}

			if class == C3 {
				hidden++
			}

			// The second answer is the kept one.
			for range 2 {
				if c, p := tree.OfUntil(name, never); c != class || p != pattern {
					t.Errorf("OfUntil(%q) below %s = %s, %q; want %s, %q", name, filepath.Base(dir), c, p, class, pattern)
				}
			}
		}
	}

	if hidden < 30 {
		t.Errorf("only %d paths are C3: the test shows little", hidden)
	}
}

// To resolve a path takes time by the square of its depth. The places of an answer mostly share directories.
func TestATreeResolvesEachDirectoryOnce(t *testing.T) {
	root := t.TempDir()
	deep := strings.TrimSuffix(strings.Repeat("d/", 200), "/")

	if err := os.MkdirAll(filepath.Join(root, deep), 0o755); err != nil {
		t.Fatal(err)
	}

	names := make([]string, 0, 201)

	for i := range 200 {
		names = append(names, fmt.Sprintf("%s/%d.sh", deep, i))

		if err := os.WriteFile(filepath.Join(root, names[i]), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	names = append(names, "missing/x.sh", "missing/y.sh")
	tree, n := Rules{C3: []string{"secrets"}}.Below(root), countLooks(t)

	for range 2 {
		for _, name := range names {
			if class, _ := tree.OfUntil(name, never); class != C1 {
				t.Fatalf("%s is %s", name, class)
			}
		}
	}

	// The components of the root, those of the two directories below it, and the files.
	if want := strings.Count(root, "/") + 200 + 1 + 200; *n != want {
		t.Errorf("%d looks, want %d: each directory once", *n, want)
	}

	// Without a pattern nothing depends on where a path leads.
	*n = 0
	if class, _ := (Rules{}).Below(root).OfUntil("a", never); class != C1 || *n != 0 {
		t.Errorf("without a pattern: %s after %d looks", class, *n)
	}
}

func TestATreeEndsWithItsCaller(t *testing.T) {
	root := t.TempDir()

	if err := os.Mkdir(filepath.Join(root, "secrets"), 0o755); err != nil {
		t.Fatal(err)
	}

	for name, target := range map[string]string{"link": "secrets", "plain": ".", "dir": "secrets"} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}

	rules := Rules{C2: []string{"x", "y"}, C3: []string{"z", "secrets"}}

	for name, want := range map[string]Class{"link": C3, "plain": C1, "dir/x": C1, "missing": C1} {
		for looks := 1; ; looks++ {
			tree, n, asked := rules.Below(root), countLooks(t), 0

			class, pattern := tree.OfUntil(name, func() bool {
				asked++

				return asked >= looks
			})
			if asked < looks {
				if class != want || looks < 5 {
					t.Errorf("%s is %s after %d looks, want %s", name, class, asked, want)
				}

				// What was found in time stays true.
				if again, p := tree.OfUntil(name, func() bool { return true }); again != class || p != pattern {
					t.Errorf("%s is %s, %q afterwards; want %s, %q", name, again, p, class, pattern)
				}

				break
			}

			if class != C3 || pattern != "" || asked != looks || looks <= 5 && *n != 0 {
				t.Errorf("%s with an end at look %d: %s, %q after %d questions and %d looks; want C3 without a pattern", name, looks, class, pattern, asked, *n)
			}

			// Nothing is kept of a path that was not decided.
			if again, _ := tree.OfUntil(name, never); again != want {
				t.Errorf("%s is %s behind an end at look %d, want %s", name, again, looks, want)
			}
		}
	}
}

// A chain leads to a secret file. Up to 40 links its class is that of the file. Behind more of them it is C3 whatever
// the file is, and so is everything in a directory behind such a chain.
func TestAChainOfLinksIsFollowedToItsBound(t *testing.T) {
	root := t.TempDir()

	for _, dir := range []string{"docs", "open"} {
		if err := errors.Join(os.Mkdir(filepath.Join(root, dir), 0o755), os.WriteFile(filepath.Join(root, dir, "f"), nil, 0o600)); err != nil {
			t.Fatal(err)
		}
	}

	link := func(prefix, target string) {
		for i := 1; i <= 41; i++ {
			name := fmt.Sprintf("%s%d", prefix, i)
			if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
				t.Fatal(err)
			}

			target = name
		}
	}

	link("doc", "docs/f")
	link("file", "open/f")
	link("dir", "open")

	tree := Rules{C2: []string{"docs"}, C3: []string{"secrets"}}.Below(root)

	for name, want := range map[string]Class{
		"doc40": C2, "doc41": C3, "file40": C1, "file41": C3, "dir40/f": C1, "dir41": C3, "dir41/f": C3, "dir41/missing": C3,
	} {
		if class, _ := tree.OfUntil(name, never); class != want {
			t.Errorf("%s is %s, want %s", name, class, want)
		}

		// Linux says the same about what can be opened.
		if _, err := os.Stat(filepath.Join(root, name)); errors.Is(err, syscall.ELOOP) != strings.Contains(name, "41") {
			t.Errorf("%s: %v", name, err)
		}
	}

	if at, known := tree.dirs["dir41"]; known {
		t.Errorf("dir41 leads to %q, want nothing kept", at)
	}

	// The verdict is one, also when the time is over.
	if class, pattern := tree.OfUntil("file41", func() bool { t.Error("asked again"); return true }); class != C3 || pattern != "" {
		t.Errorf("file41 is %s, %q", class, pattern)
	}

	if got := (Rules{C3: []string{"secrets"}}).RefuseNamed(root, C3, "file41"); got != "file41 counts as C3 (more than 40 links)" {
		t.Errorf("refused with %q", got)
	}
}

// Each link is a question to the caller, wherever on the way it stands.
func TestTheWayOverLinksEndsWithItsCaller(t *testing.T) {
	outside := t.TempDir()
	root := filepath.Join(outside, "root")

	if err := errors.Join(os.MkdirAll(filepath.Join(outside, "real", "open"), 0o755), os.Symlink("real", root)); err != nil {
		t.Fatal(err)
	}

	for name, target := range map[string]string{"dir": "up", "up": "open", "open/file": "last", "open/last": "missing", "loop": "loop"} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}

	for name, c := range map[string]struct {
		way   string
		links int
	}{"the root": {".", 1}, "a directory": {"dir", 3}, "a file": {"dir/file", 5}, "a loop": {"loop", 41}} {
		for last := 1; ; last++ {
			tree, asked := (Rules{C2: []string{"none"}}).Below(root), 0

			class, _ := tree.OfUntil(c.way, func() bool {
				asked++

				return asked == last
			})
			if asked < last {
				// One question for the pattern, one in front of the way; the link behind the bound is not asked for.
				if want := 2 + c.links; name != "a loop" && asked != want && asked != want+1 || name == "a loop" && asked != want {
					t.Errorf("%s: %d questions, want %d", name, asked, want)
				}

				break
			}

			if class != C3 || asked != last || len(tree.verdicts) != 0 {
				t.Errorf("%s with an end at question %d: %s after %d, %d verdicts kept", name, last, class, asked, len(tree.verdicts))
			}

			for rel, at := range tree.dirs {
				if want, err := filepath.EvalSymlinks(filepath.Join(root, rel)); err != nil || at != want {
					t.Errorf("%s with an end at question %d: %s leads to %q, want %q, %v", name, last, rel, at, want, err)
				}
			}
		}
	}
}

// follow says what filepath.EvalSymlinks says, for every way of at most 40 links.
func TestFollowEqualsEvalSymlinks(t *testing.T) {
	random := rand.New(rand.NewPCG(5, 6))
	one := func(of ...string) string { return of[random.IntN(len(of))] }
	led, missing, refused := 0, 0, 0

	for range 300 {
		base, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}

		names := []string{"a", "b", "c", "d"}
		part := func() string { return one(append(names, "a", "b", "..", "..", ".", "", "none")...) }
		way := func() string {
			parts := make([]string, 1+random.IntN(4))
			for i := range parts {
				parts[i] = part()
			}

			return strings.Join(parts, "/")
		}

		dirs := []string{base}

		for range 12 {
			dir := dirs[random.IntN(len(dirs))]
			name := filepath.Join(dir, one(names...))

			if _, err := os.Lstat(name); err == nil {
				continue
			}

			switch random.IntN(5) {
			case 0:
				err = os.WriteFile(name, nil, 0o600)
			case 1, 2:
				err = os.Mkdir(name, 0o755)
				dirs = append(dirs, name)
			case 3:
				err = os.Symlink(base+"/"+way(), name)
			default:
				target := way()
				if target == "" {
					target = "."
				}

				err = os.Symlink(target, name)
			}

			if err != nil {
				t.Fatal(err)
			}
		}

		for range 40 {
			// EvalSymlinks gets the path as it is: Join would take the .. away in front of the links.
			name := way()
			want, wantErr := filepath.EvalSymlinks(base + "/" + name)

			got, err := follow(base, name, never)
			if errors.Is(err, errRefused) {
				refused++

				if wantErr == nil || !strings.Contains(wantErr.Error(), "too many links") {
					t.Fatalf("%s is refused; EvalSymlinks: %q, %v", name, want, wantErr)
				}

				continue
			}

			if got != want || (err == nil) != (wantErr == nil) {
				t.Fatalf("%s leads to %q, %v; want %q, %v", name, got, err, want, wantErr)
			}

			if err == nil {
				led++
			} else {
				missing++
			}
		}
	}

	if led < 1000 || missing < 1000 || refused < 20 {
		t.Errorf("%d ways end, %d do not, %d are refused: the test shows little", led, missing, refused)
	}
}
