package dataclass

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func never() bool { return false }

// countResolutions counts the calls that follow links from the root of the file system on.
func countResolutions(t *testing.T) *int {
	t.Helper()

	old, n := evalSymlinks, new(int)
	evalSymlinks = func(name string) (string, error) {
		*n++

		return old(name)
	}

	t.Cleanup(func() { evalSymlinks = old })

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

	names = append(names, "missing/x.sh")
	tree, n := Rules{C3: []string{"secrets"}}.Below(root), countResolutions(t)

	for range 2 {
		for _, name := range names {
			if class, _ := tree.OfUntil(name, never); class != C1 {
				t.Fatalf("%s is %s", name, class)
			}
		}
	}

	if *n != 3 {
		t.Errorf("%d resolutions, want one for the root and one for each of the two directories", *n)
	}

	// Without a pattern nothing depends on where a path leads.
	*n = 0
	if class, _ := (Rules{}).Below(root).OfUntil("a", never); class != C1 || *n != 0 {
		t.Errorf("without a pattern: %s after %d resolutions", class, *n)
	}
}

func TestATreeEndsWithItsCaller(t *testing.T) {
	root := t.TempDir()

	if err := os.Mkdir(filepath.Join(root, "secrets"), 0o755); err != nil {
		t.Fatal(err)
	}

	for name, target := range map[string]string{"link": "secrets", "plain": "."} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}

	rules := Rules{C2: []string{"x", "y"}, C3: []string{"z", "secrets"}}

	for name, want := range map[string]Class{"link": C3, "plain": C1, "missing": C1} {
		for looks := 1; ; looks++ {
			tree, n, asked := rules.Below(root), countResolutions(t), 0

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
				t.Errorf("%s with an end at look %d: %s, %q after %d looks and %d resolutions; want C3 without a pattern", name, looks, class, pattern, asked, *n)
			}

			// Nothing is kept of a path that was not decided.
			if again, _ := tree.OfUntil(name, never); again != want {
				t.Errorf("%s is %s behind an end at look %d, want %s", name, again, looks, want)
			}
		}
	}
}
