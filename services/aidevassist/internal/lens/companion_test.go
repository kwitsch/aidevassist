package lens

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/rg"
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

func paths(evs []api.Evidence) []string {
	out := []string{}
	for _, e := range evs {
		out = append(out, e.Path)
	}

	return out
}

// A hit in a source file brings its sibling test, then the manifest and the agent docs of the
// package that owns it, as evidence with role companion.
func TestCompanionsFollowSourceHits(t *testing.T) {
	root := t.TempDir()
	touch(t, root, "pkg/src/a.ts", "pkg/src/a.test.ts", "pkg/package.json", "pkg/CLAUDE.md", "pkg/README.md", "package.json")

	got := companions(Params{Root: root}, []api.Evidence{{Path: "pkg/src/a.ts", Line: 3, Role: "match", Via: "rg"}})

	want := []string{"pkg/src/a.test.ts", "pkg/package.json", "pkg/CLAUDE.md"}
	if !reflect.DeepEqual(paths(got), want) {
		t.Fatalf("companions = %v, want %v", paths(got), want)
	}

	if got[0].Role != "companion" || got[0].Via != "fs" || got[0].Note == "" {
		t.Errorf("companion = %+v", got[0])
	}
}

func TestCompanionsForGoAndSkipping(t *testing.T) {
	root := t.TempDir()
	touch(t, root, "internal/x/x.go", "internal/x/x_test.go", "go.mod", "AGENTS.md", "internal/x/y.go")

	// x.go and y.go; the test file itself is not a source, an existing hit is not repeated.
	hits := []api.Evidence{{Path: "internal/x/x.go"}, {Path: "internal/x/x_test.go"}, {Path: "internal/x/y.go"}}

	got := paths(companions(Params{Root: root}, hits))
	if want := []string{"go.mod", "AGENTS.md"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("companions = %v, want %v", got, want)
	}
}

func TestCompanionsIgnoreSymlinksAndEscapes(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	touch(t, root, "p/a.ts")
	touch(t, outside, "secret.test.ts")

	if err := os.Symlink(filepath.Join(outside, "secret.test.ts"), filepath.Join(root, "p/a.test.ts")); err != nil {
		t.Fatal(err)
	}

	if got := companions(Params{Root: root}, []api.Evidence{{Path: "p/a.ts"}, {Path: "../escape.ts"}}); len(got) != 0 {
		t.Fatalf("companions = %v", got)
	}
}

// A companion is evidence like every other: a C3 file is not named.
func TestCompanionsLeaveOutSecretFiles(t *testing.T) {
	root := t.TempDir()
	touch(t, root, "pkg/a.go", "pkg/a_test.go", "go.mod", "AGENTS.md", "CLAUDE.md")

	p := Params{Root: root, Classes: dataclass.Rules{C2: []string{"go.mod"}, C3: []string{"AGENTS.md", "**/*_test.go"}}}

	got := paths(companions(p, []api.Evidence{{Path: "pkg/a.go", Line: 1, Role: "match", Via: "rg"}}))
	if want := []string{"go.mod", "CLAUDE.md"}; !reflect.DeepEqual(got, want) {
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

	if got := companions(Params{Root: root}, evs); len(got) != maxCompanions {
		t.Fatalf("got %d companions, want %d", len(got), maxCompanions)
	}
}

// The lens run attaches companions after the filter and the budget.
func TestRunAddsCompanions(t *testing.T) {
	root := t.TempDir()
	touch(t, root, "a.go", "a_test.go")

	f := &fakeSearch{res: rg.Result{Hits: []rg.Hit{{Path: "a.go", Line: 1}}, Total: 1}}
	p := params
	p.Root = root

	got, _ := newEnv(f).Run(context.Background(), p, api.Lens{ID: "l", Kind: api.KindText, Query: "x"})
	if !reflect.DeepEqual(paths(got.Evidence), []string{"a.go", "a_test.go"}) {
		t.Fatalf("evidence = %v", paths(got.Evidence))
	}
}

// Hits come in rg's file order, often many in one file; the evidence spreads over files first.
func TestEvidenceSpreadsOverFiles(t *testing.T) {
	var hits []rg.Hit

	for i := 1; i <= 6; i++ {
		hits = append(hits, rg.Hit{Path: "a.go", Line: i})
	}

	hits = append(hits, rg.Hit{Path: "b.go", Line: 1}, rg.Hit{Path: "c.go", Line: 1}, rg.Hit{Path: "c.go", Line: 2})
	f := &fakeSearch{res: rg.Result{Hits: hits, Total: 9}}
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
