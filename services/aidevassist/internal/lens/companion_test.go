package lens

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/search"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
)

func touch(t *testing.T, root string, rels ...string) {
	t.Helper()

	for _, rel := range rels {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// sideTests returns the companions within a time that is long enough.
func sideTests(t *testing.T, p Params, evs []api.Evidence) []api.Evidence {
	t.Helper()

	got, err := companions(context.Background(), p, evs)
	if err != nil {
		t.Fatal(err)
	}

	return got
}

func paths(evs []api.Evidence) []string {
	out := []string{}
	for _, e := range evs {
		out = append(out, e.Path)
	}

	return out
}

// A hit in a source file brings its sibling test as evidence with role companion; the manifest
// and the agent docs next to it are not companions.
func TestCompanionsFollowSourceHits(t *testing.T) {
	root := t.TempDir()
	touch(t, root, "pkg/src/a.ts", "pkg/src/a.test.ts", "pkg/package.json", "pkg/CLAUDE.md", "pkg/README.md", "package.json")

	got := sideTests(t, Params{Root: root}, []api.Evidence{{Path: "pkg/src/a.ts", Line: 3, Role: "match", Via: "text"}})

	want := []string{"pkg/src/a.test.ts"}
	if !reflect.DeepEqual(paths(got), want) {
		t.Fatalf("companions = %v, want %v", paths(got), want)
	}

	if got[0].Role != "companion" || got[0].Via != "fs" || got[0].Note == "" {
		t.Errorf("companion = %+v", got[0])
	}
}

// A hit in a package with go.mod and AGENTS.md brings exactly the sibling test.
func TestCompanionsAreSiblingTestsOnly(t *testing.T) {
	root := t.TempDir()
	touch(t, root, "internal/x/x.go", "internal/x/x_test.go", "go.mod", "AGENTS.md")

	got := paths(sideTests(t, Params{Root: root}, []api.Evidence{{Path: "internal/x/x.go"}}))
	if want := []string{"internal/x/x_test.go"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("companions = %v, want %v", got, want)
	}
}

func TestCompanionsForGoAndSkipping(t *testing.T) {
	root := t.TempDir()
	touch(t, root, "internal/x/x.go", "internal/x/x_test.go", "go.mod", "AGENTS.md", "internal/x/y.go")

	// x.go and y.go; the test file itself is not a source, an existing hit is not repeated.
	hits := []api.Evidence{{Path: "internal/x/x.go"}, {Path: "internal/x/x_test.go"}, {Path: "internal/x/y.go"}}

	got := paths(sideTests(t, Params{Root: root}, hits))
	if want := []string{}; !reflect.DeepEqual(got, want) {
		t.Fatalf("companions = %v, want %v", got, want)
	}
}

// With a focus only its files bring their test, also when many other files come first.
func TestCompanionsStayInTheFocus(t *testing.T) {
	root := t.TempDir()
	touch(t, root, "a.go", "a_test.go", "b.go", "b_test.go", "z.go", "z_test.go")

	hits := []api.Evidence{{Path: "a.go"}, {Path: "b.go"}}
	for i := range maxCompanionSources {
		hits = append(hits, api.Evidence{Path: fmt.Sprintf("m%d.go", i)})
	}

	hits = append(hits, api.Evidence{Path: "z.go"})

	got := paths(sideTests(t, Params{Root: root, Focus: map[string]bool{"a.go": true, "z.go": true}}, hits))
	if want := []string{"a_test.go", "z_test.go"}; !reflect.DeepEqual(got, want) {
		t.Errorf("with a focus: companions = %v, want %v", got, want)
	}

	got = paths(sideTests(t, Params{Root: root}, hits[:2]))
	if want := []string{"a_test.go", "b_test.go"}; !reflect.DeepEqual(got, want) {
		t.Errorf("without a focus: companions = %v, want %v", got, want)
	}
}

func TestCompanionsIgnoreSymlinksAndEscapes(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	touch(t, root, "p/a.ts")
	touch(t, outside, "secret.test.ts")

	if err := os.Symlink(filepath.Join(outside, "secret.test.ts"), filepath.Join(root, "p/a.test.ts")); err != nil {
		t.Fatal(err)
	}

	if got := sideTests(t, Params{Root: root}, []api.Evidence{{Path: "p/a.ts"}, {Path: "../escape.ts"}}); len(got) != 0 {
		t.Fatalf("companions = %v", got)
	}
}

// A companion is evidence like every other: a C3 file is not named.
func TestCompanionsLeaveOutSecretFiles(t *testing.T) {
	root := t.TempDir()
	touch(t, root, "pkg/a.go", "pkg/a_test.go", "pkg/b.go", "pkg/b_test.go")

	p := Params{Root: root, Timeout: time.Second, Classes: dataclass.Rules{C2: []string{"pkg/b_test.go"}, C3: []string{"**/a_test.go"}}}
	hits := []api.Evidence{{Path: "pkg/a.go", Line: 1, Role: "match", Via: "text"}, {Path: "pkg/b.go", Line: 1, Role: "match", Via: "text"}}

	got := paths(sideTests(t, p, hits))
	if want := []string{"pkg/b_test.go"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("companions = %v, want %v", got, want)
	}
}

func TestCompanionsAreCapped(t *testing.T) {
	root := t.TempDir()

	var evs []api.Evidence

	for _, n := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		touch(t, root, "s/"+n+".ts", "s/"+n+".test.ts")

		evs = append(evs, api.Evidence{Path: "s/" + n + ".ts"})
	}

	if got := sideTests(t, Params{Root: root}, evs); len(got) != maxCompanions {
		t.Fatalf("got %d companions, want %d", len(got), maxCompanions)
	}
}

// The lens run attaches companions after the filter and the budget.
func TestRunAddsCompanions(t *testing.T) {
	root := t.TempDir()
	touch(t, root, "a.go", "a_test.go")

	f := &fakeSearch{res: search.Result{Hits: []search.Hit{{Path: "a.go", Line: 1}}, Total: 1}}
	p := params
	p.Root = root

	got, _ := newEnv(f).Run(context.Background(), p, api.Lens{ID: "l", Kind: api.KindText, Query: "x"})
	if !reflect.DeepEqual(paths(got.Evidence), []string{"a.go", "a_test.go"}) {
		t.Fatalf("evidence = %v", paths(got.Evidence))
	}
}

// Hits come in the order of the paths, often many in one file; the evidence spreads over files first.
func TestEvidenceSpreadsOverFiles(t *testing.T) {
	var hits []search.Hit

	for i := 1; i <= 6; i++ {
		hits = append(hits, search.Hit{Path: "a.go", Line: i})
	}

	hits = append(hits, search.Hit{Path: "b.go", Line: 1}, search.Hit{Path: "c.go", Line: 1}, search.Hit{Path: "c.go", Line: 2})
	f := &fakeSearch{res: search.Result{Hits: hits, Total: 9}}
	p := params
	p.EvidenceLimit = 4

	got, _ := newEnv(f).Run(context.Background(), p, api.Lens{ID: "l", Kind: api.KindText, Query: "x"})

	want := []string{"a.go", "a.go", "b.go", "c.go"}
	if !reflect.DeepEqual(paths(got.Evidence), want) {
		t.Fatalf("evidence = %v, want %v", paths(got.Evidence), want)
	}

	if !got.Truncated || f.calls[0].Limit != 4*spreadFactor {
		t.Errorf("truncated %v, query limit %d", got.Truncated, f.calls[0].Limit)
	}
}
