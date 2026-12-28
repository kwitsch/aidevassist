package lens

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/cbm"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/lsp"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/search"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
)

// A repository decides how many results a backend finds, how deep their files lie and how many patterns the
// project file has. What a lens does with them behind the backend ends with its time too.

// The time of the lens is over in the moment the backend answers. Which places are in C3 files is not known then.
func TestALensWhoseTimeEndsBehindTheBackendGivesNoPartOfTheAnswer(t *testing.T) {
	root := diffRepo(t,
		map[string]string{"package.json": "{}", "a.ts": "function run() {}\n", "a.test.ts": "x\n", "b.md": "# x\n", "secrets/s.ts": "x\n"},
		map[string]string{"a.ts": "function run() { x() }\n"})

	located := func(end func()) *fakeLanguage {
		return &fakeLanguage{end: end,
			syms:  []lsp.Symbol{{Name: "run", Kind: kindFunction}},
			locs:  []lsp.Location{{Path: abs(root, "a.ts")}, {Path: abs(root, "secrets/s.ts")}},
			calls: []lsp.Call{{Name: "run", Path: abs(root, "a.ts")}, {Name: "hidden", Path: abs(root, "secrets/s.ts")}},
		}
	}
	language := func(end func()) *Env { return langEnv(&fakeSearch{}, &fakeProvider{lang: located(end)}) }
	graph := func(end func()) *Env {
		return graphEnv(&fakeGraph{end: end, res: cbm.Result{Total: 30, Truncated: true, Hits: []cbm.Hit{graphHit(root, "x", "a.ts", 1, 1), graphHit(root, "hidden", "secrets/s.ts", 1, 1)}}}, nil)
	}
	text := func(end func()) *Env {
		return langEnv(&fakeSearch{end: end, res: search.Result{Total: 2, Hits: []search.Hit{{Path: "a.ts", Line: 1}, {Path: "secrets/s.ts", Line: 1}}}}, nil)
	}
	at := &api.Pos{Path: "a.ts", Line: 1}

	for name, c := range map[string]struct {
		env  func(end func()) *Env
		lens api.Lens
	}{
		"definition":      {language, api.Lens{Kind: api.KindDefinition, Query: "q", At: at}},
		"references":      {language, api.Lens{Kind: api.KindReferences, Query: "q", At: at}},
		"implementations": {language, api.Lens{Kind: api.KindImplementations, Query: "q", At: at}},
		"callers":         {language, api.Lens{Kind: api.KindCallers, Query: "q", At: at}},
		"callees":         {language, api.Lens{Kind: api.KindCallees, Query: "q", At: at}},
		"outline":         {language, api.Lens{Kind: api.KindOutline, Query: "q", At: at}},
		"graph":           {graph, api.Lens{Kind: api.KindImpact, Symbol: "run"}},
		"callers with a cross-check": {func(end func()) *Env {
			env := graph(nil)
			env.LSP = &fakeProvider{lang: located(end)}

			return env
		}, api.Lens{Kind: api.KindCallers, Symbol: "run", Depth: 2, Query: "q", At: at}},
		"impact with a base": {func(end func()) *Env {
			env := graph(end)
			env.Git = projcfg.ExecGit{Bin: "git"}

			return env
		}, api.Lens{Kind: api.KindImpact, Base: "base"}},
		"text":   {text, api.Lens{Kind: api.KindText, Query: "run"}},
		"symbol": {text, api.Lens{Kind: api.KindSymbol, Symbol: "run"}},
		"concept": {func(end func()) *Env {
			return &Env{Concept: &fakeConcept{end: end, found: []Finding{{Path: "a.ts", Line: 1}, {Path: "secrets/s.ts", Line: 1}}}}
		}, api.Lens{Kind: api.KindConcept, Query: "q"}},
	} {
		c.lens.ID = "l"

		// With enough time the lens answers, so the end below comes from the time alone.
		p := classParams(root)
		p.Timeout = diffParams(root).Timeout

		if got, _ := c.env(nil).Run(context.Background(), p, c.lens); got.Status == api.LensError || len(got.Evidence) == 0 {
			t.Fatalf("%s: %+v, want an answer", name, got)
		}

		ctx, cancel := context.WithCancel(context.Background())

		got, _ := c.env(cancel).Run(ctx, p, c.lens)
		if got.Status != api.LensError || len(got.Evidence) != 0 || got.Total != 0 || got.More != "" || !slices.ContainsFunc(got.Gaps, func(gap string) bool { return strings.Contains(gap, context.Canceled.Error()) }) {
			t.Errorf("%s: %+v, want the error of the context and no place", name, got)
		}

		if leaks(t, got, "C3 files were dropped") || leaks(t, got, "secrets") || leaks(t, got, "hidden") {
			t.Errorf("%s: %+v names what was not decided", name, got)
		}

		cancel()
	}
}

// A verdict that was found in time stays, so a diff keeps the places of the symbols it had traced.
func TestADiffKeepsThePlacesItHadDecidedInTime(t *testing.T) {
	root := twoChanged(t)
	first := cbm.Result{Total: 2, Hits: []cbm.Hit{graphHit(root, "m", "m.go", 1, 1), graphHit(root, "hidden", "secrets/s.go", 1, 1)}}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	p := diffParams(root)
	p.Classes = classParams(root).Classes

	got, _ := diffEnv(&endingGraph{first: first, end: cancel}, twoOutlined(root), &fakeSearch{}).Run(ctx, p, diffLens)
	if got.Status != api.LensPartial || len(got.Evidence) != 1 || got.Evidence[0].Path != "m.go" || !slices.Contains(got.Gaps, "1 results in C3 files were dropped (pattern secrets)") {
		t.Errorf("result = %+v, want the place in m.go only", got)
	}
}

// endingGraph answers the first trace and ends the context with the second one.
type endingGraph struct {
	first cbm.Result
	end   func()
	asked int
}

func (g *endingGraph) Trace(ctx context.Context, _ string, _ cbm.Request) (cbm.Result, error) {
	if g.asked++; g.asked == 1 {
		return g.first, nil
	}

	g.end()

	return cbm.Result{}, ctx.Err()
}

func TestTheClassesOfTheResultsEndWithTheContext(t *testing.T) {
	var found []api.Evidence
	for i := range 3000 {
		found = append(found, api.Evidence{Path: fmt.Sprintf("/r/%d.sh", i), Line: 1})
	}

	many := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("other%d", i)
		}

		return out
	}

	for name, c := range map[string]struct {
		rules dataclass.Rules
		looks int64
	}{
		"many files":    {dataclass.Rules{C3: []string{"secrets"}}, 1000},
		"many patterns": {dataclass.Rules{C3: many(10_000)}, 15_000},
	} {
		p := langParams("/r")
		p.Classes = c.rules

		ctx := countdownFrom(c.looks)

		got := finishEvidence(ctx, emptyResult("l", api.KindReferences), p, found, "none")
		if got.Status != api.LensError || len(got.Evidence) != 0 || got.Total != 0 || !slices.Equal(got.Gaps, []string{context.Canceled.Error()}) {
			t.Errorf("%s: %+v, want the error of the context only", name, got)
		}

		if n := ctx.looks.Load(); n != c.looks {
			t.Errorf("%s: %d looks at a context that ends at look %d", name, n, c.looks)
		}
	}

	// Only C3 decides here: the patterns of C2, which a project can add too, cost nothing.
	looks := func(rules dataclass.Rules) int64 {
		p := langParams("/r")
		p.Classes = rules

		ctx := countdownFrom(0)
		if got := finishEvidence(ctx, emptyResult("l", api.KindReferences), p, found, "none"); got.Total != 3000 {
			t.Fatalf("result = %+v", got)
		}

		return ctx.looks.Load()
	}

	if with, without := looks(dataclass.Rules{C2: many(10_000), C3: []string{"secrets"}}), looks(dataclass.Rules{C3: []string{"secrets"}}); with != without {
		t.Errorf("%d looks with patterns of C2, %d without", with, without)
	}
}

func TestTheFilesOfADiffEndWithTheContext(t *testing.T) {
	files := make([]projcfg.ChangedFile, 3000)
	for i := range files {
		files[i] = projcfg.ChangedFile{Path: fmt.Sprintf("%d.go", i), Deleted: true}
	}

	var (
		res api.LensResult
		st  Stats
	)

	ctx := countdownFrom(1000)
	syms, partial := (&Env{}).changedSymbols(ctx, classParams(t.TempDir()), files, &res, &st)

	// The files it had looked at are deleted ones; the rest was not read, and no gap calls one of them C3.
	if len(syms) != 0 || !partial || !res.Truncated || len(res.Gaps) != 2 || !strings.HasSuffix(res.Gaps[0], " changed files were not read: context canceled") || !strings.HasSuffix(res.Gaps[1], " deleted files: what used them is not traced") {
		t.Fatalf("symbols %+v, partial %v, result %+v", syms, partial, res)
	}

	var unread, deleted int
	if _, err := fmt.Sscan(res.Gaps[0], &unread); err != nil {
		t.Fatal(err)
	}

	if _, err := fmt.Sscan(res.Gaps[1], &deleted); err != nil {
		t.Fatal(err)
	}

	if n := ctx.looks.Load(); unread+deleted != len(files) || deleted == 0 || n > 1010 {
		t.Errorf("%d files unread and %d deleted of %d after %d looks", unread, deleted, len(files), n)
	}
}

// Whether the file that a lens names is C3 is not known when the time is over, so no backend starts.
func TestANamedFileThatWasNotDecidedFailsTheLens(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.ts": "x\n"})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	prov := &fakeProvider{lang: &fakeLanguage{}}

	got, _ := langEnv(&fakeSearch{}, prov).Run(ctx, classParams(root), api.Lens{ID: "l", Kind: api.KindOutline, Query: "q", At: &api.Pos{Path: "a.ts", Line: 1}})
	if got.Status != api.LensError || !slices.Equal(got.Gaps, []string{context.Canceled.Error()}) || len(prov.asked) != 0 {
		t.Errorf("result = %+v after %d servers, want the error of the context", got, len(prov.asked))
	}
}

func TestCompanionsEndWithTheContext(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.ts": "x\n", "a.test.ts": "x\n"})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	for _, want := range []int{1, 0} {
		if got := companions(ctx, classParams(root), []api.Evidence{{Path: "a.ts"}}); len(got) != want {
			t.Errorf("companions = %+v, want %d", got, want)
		}

		cancel()
	}
}

func TestNoHitGoesToARemoteJudgeWhenItsClassIsNotKnown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	judge := &fakeJudge{}
	p := langParams("/r")
	p.Classes, p.RemoteJudge = dataclass.Rules{C2: []string{"docs"}}, true
	in := api.LensResult{Kind: api.KindText, Status: api.LensResolved, Evidence: []api.Evidence{{Path: "docs/a.md", Line: 1, Via: backendText}}}

	got := (&Env{Judge: judge}).filter(ctx, p, api.Lens{ID: "l"}, in, &Stats{})
	if len(judge.asked) != 0 || len(got.Evidence) != 1 || got.Filtered || !slices.Equal(got.Gaps, []string{"not filtered: context canceled"}) {
		t.Errorf("result = %+v after %q were sent", got, judge.asked)
	}
}

// The server can report as many callers in C3 files as it likes. They are compared with what is there already.
func TestManySecretCallersOfACrossCheckAreCountedOnce(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.ts": "function run() {}\n"})
	lang := &fakeLanguage{}

	for i := range 40_000 {
		lang.calls = append(lang.calls, lsp.Call{Name: fmt.Sprintf("hidden%d", i%20_000), Path: abs(root, "secrets/s.ts"), Line: i % 20_000})
	}

	p := classParams(root)
	p.Timeout = diffParams(root).Timeout

	got, _ := graphEnv(&fakeGraph{res: cbm.Result{Total: 1, Hits: []cbm.Hit{graphHit(root, "open", "src/f.ts", 1, 1)}}}, &fakeProvider{lang: lang}).Run(context.Background(), p,
		api.Lens{ID: "c", Kind: api.KindCallers, Query: "q", Symbol: "run", Depth: 2, At: &api.Pos{Path: "a.ts", Line: 1}})

	if want := []string{"20000 results in C3 files were dropped (pattern secrets)"}; got.Status != api.LensResolved || got.Total != 1 || !slices.Equal(got.Gaps, want) {
		t.Errorf("result = %+v, want %q", got, want)
	}
}

// The class of the file that a lens names is asked again behind the backend: it can have become a link meanwhile.
func TestAFileThatBecomesALinkAfterTheLensWasAcceptedIsC3(t *testing.T) {
	root := tsRepo(t, map[string]string{"a.ts": "export function open() {}\n", "secrets/s.ts": "export function hidden() {}\n"})
	lang := &fakeLanguage{err: context.DeadlineExceeded, end: func() {
		if err := errors.Join(os.Remove(abs(root, "a.ts")), os.Symlink("secrets/s.ts", abs(root, "a.ts"))); err != nil {
			t.Error(err)
		}
	}}

	got, _ := langEnv(&fakeSearch{}, &fakeProvider{lang: lang}).Run(context.Background(), classParams(root), api.Lens{ID: "l", Kind: api.KindOutline, Query: "q", At: &api.Pos{Path: "a.ts", Line: 1}})
	if len(got.Evidence) != 0 || got.More != "" || !slices.Contains(got.Gaps, "1 results in C3 files were dropped (pattern secrets)") || leaks(t, got, "hidden") {
		t.Errorf("result = %+v, want nothing of the C3 file", got)
	}
}
