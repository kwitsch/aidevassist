package lens

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/rg"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
)

// classParams are langParams with the C3 patterns secrets and **/*.pem.
func classParams(root string) Params {
	p := langParams(root)
	p.Classes = dataclass.Rules{C3: []string{"secrets", "**/*.pem"}}

	return p
}

func TestEverySearchLeavesOutSecretFiles(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.ts": "export function run() {}\n"})
	exclusions := []string{"!/secrets", "!/**/*.pem"}

	// Spare capacity: an append in place would write into the caller's array.
	scope := append(make([]string, 0, 8), "**/*.ts")

	for _, l := range []api.Lens{
		{ID: "text", Kind: api.KindText, Query: "run", Scope: scope},
		{ID: "symbol", Kind: api.KindSymbol, Symbol: "run", Scope: scope},
		{ID: "anchor and fallback", Kind: api.KindDefinition, Symbol: "run", Scope: scope},
		{ID: "declarations", Kind: api.KindOutline, Query: "q", At: &api.Pos{Path: "a.ts", Line: 1}},
	} {
		search := &fakeSearch{res: rg.Result{Hits: []rg.Hit{{Path: "a.ts", Line: 1}}, Total: 1}}
		env := langEnv(search, &fakeProvider{err: errors.New("no server")})

		env.Run(context.Background(), classParams(root), l)

		if len(search.calls) == 0 {
			t.Errorf("%s: no search", l.ID)
		}

		for _, q := range search.calls {
			// The last glob wins in ripgrep, so the exclusions stand behind the scope.
			if n := len(q.Globs) - len(exclusions); n < 1 || !slices.Equal(q.Globs[n:], exclusions) || q.Globs[0] == exclusions[0] {
				t.Errorf("%s: globs = %q", l.ID, q.Globs)
			}
		}

		if env.Search != Searcher(search) {
			t.Errorf("%s: the shared environment changed", l.ID)
		}
	}

	if full := scope[:cap(scope)]; full[1] != "" {
		t.Errorf("the scope of the caller was written to: %q", full)
	}
}

func TestALensOnASecretFileStartsNoBackend(t *testing.T) {
	root := tsRepo(t, map[string]string{"secrets/s.ts": "export const hiddenName = 1\n"})

	if err := os.Symlink("secrets/s.ts", abs(root, "link.ts")); err != nil {
		t.Fatal(err)
	}

	for _, l := range []api.Lens{
		{ID: "outline", Kind: api.KindOutline, Query: "q", At: &api.Pos{Path: "secrets/s.ts", Line: 1}},
		{ID: "outline by scope", Kind: api.KindOutline, Query: "q", Scope: []string{"secrets/s.ts"}},
		{ID: "outline of a link", Kind: api.KindOutline, Query: "q", At: &api.Pos{Path: "link.ts", Line: 1}},
		{ID: "definition", Kind: api.KindDefinition, Query: "q", At: &api.Pos{Path: "secrets/s.ts", Line: 1}},
		{ID: "references of a link", Kind: api.KindReferences, Query: "q", At: &api.Pos{Path: "link.ts", Line: 1}},
		{ID: "impact", Kind: api.KindImpact, Symbol: "hiddenName", At: &api.Pos{Path: "secrets/s.ts", Line: 1}},
		{ID: "text", Kind: api.KindText, Query: "q", At: &api.Pos{Path: "secrets/s.ts", Line: 1}},
	} {
		search, prov, graph := &fakeSearch{}, &fakeProvider{lang: &fakeLanguage{}}, &fakeGraph{}
		env := langEnv(search, prov)
		env.Graph = graph

		got, st := env.Run(context.Background(), classParams(root), l)

		named := "secrets/s.ts"
		if l.At != nil {
			named = l.At.Path
		}

		if want := named + " is C3 (data_classes.c3 pattern secrets)"; got.ID != l.ID || got.Kind != l.Kind || got.Status != api.LensUnresolved || !slices.Equal(got.Gaps, []string{want}) || got.Evidence == nil || len(got.Evidence) != 0 || got.Backends == nil {
			t.Errorf("%s: result = %+v, want the gap %q", l.ID, got, want)
		}

		if len(search.calls)+len(prov.asked)+len(graph.reqs) != 0 || st.LSP {
			t.Errorf("%s: %d searches, %d servers, %d traces", l.ID, len(search.calls), len(prov.asked), len(graph.reqs))
		}
	}
}
