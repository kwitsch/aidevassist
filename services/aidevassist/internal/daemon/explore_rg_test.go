package daemon

import (
	"bufio"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

func exploreOK(t *testing.T, in *instance, req api.ExploreRequest) api.ExploreOutput {
	t.Helper()

	var out api.ExploreOutput
	if code := in.post(t, "/v1/explore", req, &out); code != http.StatusOK {
		t.Fatalf("status = %d, want 200", code)
	}

	return out
}

func TestExploreSymbolAndTextLensesAnswerFromRg(t *testing.T) {
	in := start(t, "")
	repo := repoWithCommit(t)
	writeFile(t, filepath.Join(repo, "b.ts"), "import { a } from './a';\nconst unrelated = a + 1;\nconst alpha = 2;\n")
	git(t, repo, "add", ".")

	out := exploreOK(t, in, request(repo, "",
		api.Lens{ID: "sym", Kind: api.KindSymbol, Query: "uses of a", Symbol: "a"},
		api.Lens{ID: "txt", Kind: api.KindText, Query: "alpha"},
		api.Lens{ID: "none", Kind: api.KindText, Query: "does-not-occur"},
		api.Lens{ID: "def", Kind: api.KindDefinition, Query: "a"},
		api.Lens{ID: "auto", Kind: api.KindAuto, Query: "alpha"},
	))

	byID := map[string]api.LensResult{}
	for _, l := range out.Lenses {
		byID[l.ID] = l
	}

	// The word match finds a, not alpha or unrelated.
	sym := byID["sym"]
	if sym.Status != api.LensResolved || len(sym.Evidence) != 3 {
		t.Errorf("symbol lens = %+v, want three word matches of a", sym)
	}

	if txt := byID["txt"]; txt.Status != api.LensResolved || len(txt.Evidence) != 1 || txt.Evidence[0].Path != "b.ts" || txt.Evidence[0].Line != 3 {
		t.Errorf("text lens = %+v", txt)
	}

	if none := byID["none"]; none.Status != api.LensUnresolved || len(none.Gaps) != 1 {
		t.Errorf("lens without match = %+v", none)
	}

	if def := byID["def"]; def.Status != api.LensPartial || len(def.Backends) != 1 {
		t.Errorf("definition lens = %+v, want text matches without a TypeScript project", def)
	}

	if auto := byID["auto"]; auto.Kind != api.KindText || auto.Status != api.LensResolved {
		t.Errorf("auto lens = %+v, want a resolved text lens", auto)
	}

	if out.Index.Fresh || out.Index.Reason == "" {
		t.Errorf("index = %+v, want not fresh with a reason", out.Index)
	}

	for i, l := range out.Lenses {
		if l.ID != []string{"sym", "txt", "none", "def", "auto"}[i] {
			t.Errorf("result %d is %s: results must keep the order of the lenses", i, l.ID)
		}
	}
}

func TestExploreEvidenceLimitFromProjectFileAndConfig(t *testing.T) {
	in := start(t, "")
	repo := repoWithCommit(t)
	writeFile(t, filepath.Join(repo, "many.txt"), strings.Repeat("needle\n", 20))
	git(t, repo, "add", ".")

	if l := exploreOK(t, in, request(repo, "", api.Lens{ID: "n", Kind: api.KindText, Query: "needle"})).Lenses[0]; len(l.Evidence) != 8 || l.Total != 20 || !l.Truncated || l.Next != "refine" {
		t.Errorf("default limit: evidence %d total %d truncated %v next %q; want 8, 20, true, refine", len(l.Evidence), l.Total, l.Truncated, l.Next)
	}

	// Tuning keys may be set by the project file, clamped to the key's bounds.
	writeFile(t, filepath.Join(repo, ".aidevassist.toml"), "[explore]\nevidence_per_lens = 2\n")

	if l := exploreOK(t, in, request(repo, "", api.Lens{ID: "n", Kind: api.KindText, Query: "needle"})).Lenses[0]; len(l.Evidence) != 2 || l.Total != 20 {
		t.Errorf("project limit: evidence %d total %d; want 2 and 20", len(l.Evidence), l.Total)
	}
}

func TestExploreMissingRgBinaryFailsTheLensNotTheCall(t *testing.T) {
	in := start(t, "[explore.bin]\nrg = \"/nonexistent/rg\"\n")
	repo := repoWithCommit(t)

	out := exploreOK(t, in, request(repo, "", api.Lens{ID: "a", Kind: api.KindText, Query: "a"}, api.Lens{ID: "b", Kind: api.KindDefinition, Query: "a"}))

	if l := out.Lenses[0]; l.Status != api.LensError || len(l.Gaps) != 1 {
		t.Errorf("text lens = %+v, want an error with a gap", l)
	}

	if l := out.Lenses[1]; l.Status != api.LensUnresolved {
		t.Errorf("definition lens = %+v, want unresolved", l)
	}
}

func TestExploreRunsAllLensesOfACall(t *testing.T) {
	in := start(t, "")
	repo := repoWithCommit(t)

	var lenses []api.Lens
	for i := range 12 {
		lenses = append(lenses, api.Lens{ID: "l" + string(rune('a'+i)), Kind: api.KindText, Query: "const"})
	}

	out := exploreOK(t, in, request(repo, "", lenses...))
	for i, l := range out.Lenses {
		if l.ID != lenses[i].ID || l.Status != api.LensResolved {
			t.Errorf("lens %d = %+v", i, l)
		}
	}
}

func TestExploreConcurrentCalls(t *testing.T) {
	in := start(t, "[explore.limits]\nrg = 1\n")
	repo := repoWithCommit(t)

	var wg sync.WaitGroup

	for range 8 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			out := exploreOK(t, in, request(repo, "", api.Lens{ID: "a", Kind: api.KindText, Query: "const"}, api.Lens{ID: "b", Kind: api.KindText, Query: "export"}))
			for _, l := range out.Lenses {
				if l.Status != api.LensResolved {
					t.Errorf("lens %s = %+v", l.ID, l)
				}
			}
		}()
	}

	wg.Wait()
}

func TestExploreWritesOneJournalLinePerCall(t *testing.T) {
	in := start(t, "")
	repo := repoWithCommit(t)

	req := request(repo, "", api.Lens{ID: "a", Kind: api.KindText, Query: "const"}, api.Lens{ID: "b", Kind: api.KindText, Query: "nothing-here"})
	req.Input.Task = "secret task wording"
	req.Scope.PID = 4242
	exploreOK(t, in, req)

	f, err := os.Open(in.logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	var entries []map[string]any

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if strings.Contains(sc.Text(), "secret task wording") || strings.Contains(sc.Text(), "nothing-here") {
			t.Errorf("the journal holds task or query text: %s", sc.Text())
		}

		var e map[string]any
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatalf("not JSON: %v: %s", err, sc.Text())
		}

		entries = append(entries, e)
	}

	if len(entries) != 1 {
		t.Fatalf("%d journal lines, want 1", len(entries))
	}

	e := entries[0]
	if e["client"] != "cli" || e["pid"] != float64(4242) || e["root"] != repo || e["warm"] != false {
		t.Errorf("entry = %v", e)
	}

	if _, ok := e["cached"]; ok {
		t.Errorf("entry = %v, want no key cached", e)
	}

	lenses, _ := e["lenses"].([]any)
	if len(lenses) != 2 {
		t.Fatalf("lenses = %v", e["lenses"])
	}

	first, _ := lenses[0].(map[string]any)
	if first["id"] != "a" || first["status"] != "resolved" || first["evidence"] != float64(1) || first["backends"] == nil {
		t.Errorf("first lens entry = %v", first)
	}

	if _, ok := e["ms"]; !ok {
		t.Error("entry has no ms")
	}
}

func TestExploreRefusedCallsAreJournaledAsRefused(t *testing.T) {
	in := start(t, "")
	repo, foreign := repoWithCommit(t), repoWithCommit(t)

	in.refused(t, request(repo, foreign))

	data, err := os.ReadFile(in.logPath)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(data), `"error":"scope"`) {
		t.Errorf("journal = %s, want an entry with error scope", data)
	}
}

func TestExploreBudgetTimeoutIsClamped(t *testing.T) {
	cases := []struct {
		name string
		in   *api.Budget
		want int
	}{
		{"none", nil, 20000},
		{"unset", &api.Budget{}, 20000},
		{"below min", &api.Budget{TimeoutMs: 5}, 1000},
		{"above max", &api.Budget{TimeoutMs: 10_000_000}, 120000},
		{"inside", &api.Budget{TimeoutMs: 3000}, 3000},
	}

	for _, c := range cases {
		if got := budgetTimeoutMs(c.in, 20000, 1000, 120000); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
}
