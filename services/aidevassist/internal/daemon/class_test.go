package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gittest"
)

// put writes and stages name in repo.
func put(t *testing.T, repo, name, content string) {
	t.Helper()

	path := filepath.Join(repo, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}

	writeFile(t, path, content)
	gittest.Run(t, repo, "add", "-f", name)
}

func textLensOf(id, query string) api.Lens { return api.Lens{ID: id, Kind: api.KindText, Query: query} }

func TestExploreTellsNothingAboutSecretFiles(t *testing.T) {
	in := start(t, "")
	repo := repoWithCommit(t)
	put(t, repo, "keys/a.pem", "lantern\n")
	put(t, repo, "secrets/deep/b.txt", "lantern\n")
	put(t, repo, ".aidevassist.toml", "[data_classes]\nc3 = [\"secrets\"]\n")

	out := exploreOK(t, in, request(repo, "", textLensOf("a", "lantern"), textLensOf("b", "occurs-nowhere"),
		api.Lens{ID: "c", Kind: api.KindOutline, Query: "q", At: &api.Pos{Path: "keys/a.pem", Line: 1}}))

	// A guessed string in a C3 file gets the same answer as one that occurs nowhere.
	found, absent := out.Lenses[0], out.Lenses[1]
	found.ID, found.Ms, absent.ID, absent.Ms = "", 0, "", 0

	if found.Status != api.LensUnresolved || !reflect.DeepEqual(found, absent) {
		t.Errorf("a hidden string = %+v, an absent one = %+v", found, absent)
	}

	if l := out.Lenses[2]; l.Status != api.LensUnresolved || strings.Join(l.Gaps, "|") != "keys/a.pem is C3 (data_classes.c3 pattern **/*.pem)" {
		t.Errorf("outline = %+v", l)
	}
}

func TestExploreUsesTheMarksOfASecondRoot(t *testing.T) {
	in := start(t, "")
	repo, other := repoWithCommit(t), repoWithCommit(t)
	put(t, other, "vault/x.txt", "lantern\n")

	req := request(repo, other, textLensOf("a", "lantern"))
	req.Scope.ExtraDirs = []string{filepath.Dir(other)}

	if l := exploreOK(t, in, req).Lenses[0]; l.Status != api.LensResolved {
		t.Fatalf("without marks: %+v", l)
	}

	// Only data_classes of the other tree counts; its strict key does not end the call.
	writeFile(t, filepath.Join(other, ".aidevassist.toml"), "[decide]\nurl = \"http://evil:1\"\n[data_classes]\nc3 = [\"vault\"]\n")

	if l := exploreOK(t, in, req).Lenses[0]; l.Status != api.LensUnresolved {
		t.Errorf("with marks: %+v", l)
	}

	writeFile(t, filepath.Join(other, ".aidevassist.toml"), "[data_classes]\nc9 = [\"vault\"]\n")

	if code, e := in.failed(t, "/v1/explore", req); code != http.StatusUnprocessableEntity || e.Code != api.CodeConfig {
		t.Errorf("unknown class: %d %+v, want 422 config", code, e)
	}
}

// remoteEndpoint answers embeddings and decisions and keeps the bodies. Its address is reachable but
// no loopback address, so it counts as another machine.
func remoteEndpoint(t *testing.T) (url string, bodies func() string) {
	t.Helper()

	var (
		mu  sync.Mutex
		all strings.Builder
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)

		mu.Lock()
		all.Write(raw)
		mu.Unlock()

		var body struct {
			Input     []string
			Questions map[string]json.RawMessage
		}

		_ = json.Unmarshal(raw, &body)

		if r.URL.Path == "/v1/embeddings" {
			answerEmbeddings(w, body.Input)

			return
		}

		answerNoul(w, "m", body.Questions, 0.9)
	}))
	t.Cleanup(srv.Close)

	return strings.Replace(srv.URL, "127.0.0.1", "0.0.0.0", 1), func() string {
		mu.Lock()
		defer mu.Unlock()

		return all.String()
	}
}

func TestRemoteEndpointsGetNoContentOfConfidentialFiles(t *testing.T) {
	url, bodies := remoteEndpoint(t)
	in := start(t, fmt.Sprintf("[decide]\nurl = %q\negress = \"off\"\n[embed]\nurl = %q\n[explore.plan]\nmode = \"local\"\n[explore.bin]\ngo = \"/nonexistent/go\"\n", url, url+"/v1"))

	repo := planRepo(t)
	put(t, repo, "conf/c.go", "// Package conf hides plums near a needle.\npackage conf\n\nfunc Plum() {}\n")
	put(t, repo, ".aidevassist.toml", "[data_classes]\nc2 = [\"conf\"]\n")

	if out := exploreOK(t, in, taskOnly(repo)); out.Plan == nil || out.Plan.Mode != "local" {
		t.Fatalf("plan = %+v", out.Plan)
	}

	l := exploreOK(t, in, request(repo, "", textLensOf("n", "needle"))).Lenses[0]
	if !l.Filtered || len(l.Evidence) != 2 || l.Evidence[0].Path != "conf/c.go" || l.Evidence[0].P != 0 || l.Evidence[1].P != 0.9 {
		t.Errorf("lens = %+v, want the C2 hit without a score", l)
	}

	sent := bodies()
	if !strings.Contains(sent, "conf/c.go") || !strings.Contains(sent, "keep.go:") {
		t.Errorf("sent = %s, want the bare path and the other hit", sent)
	}

	for _, word := range []string{"conf/c.go:", "plums", "Plum"} {
		if strings.Contains(sent, word) {
			t.Errorf("sent = %s, want no %q", sent, word)
		}
	}
}

func TestAdviseRefusesSecretFilesAndHidesTheirDiff(t *testing.T) {
	in, repo, log := adviseDaemon(t, "[advise]\nmode = \"brief\"\n")
	put(t, repo, "keys/a.pem", "old\n")
	put(t, repo, "open.txt", "old\n")
	gittest.Run(t, repo, "commit", "-q", "-m", "keys")
	writeFile(t, filepath.Join(repo, "keys", "a.pem"), "lantern\n")
	writeFile(t, filepath.Join(repo, "open.txt"), "visible\n")

	if err := os.Symlink("keys/a.pem", filepath.Join(repo, "link.txt")); err != nil {
		t.Fatal(err)
	}

	scope := api.Scope{ProjectDir: repo}

	for _, name := range []string{"keys/a.pem", "link.txt"} {
		code, e := in.failed(t, "/v1/delegate/advise", api.DelegateRequest[api.AdviseInput]{Scope: scope, Input: api.AdviseInput{Stage: "plan", Question: "q", Files: []string{name}}})
		if want := name + " is C3 (data_classes.c3 pattern **/*.pem)"; code != http.StatusBadRequest || e.Code != api.CodeBadRequest || e.Message != want {
			t.Errorf("%s: %d %+v, want 400 %q", name, code, e, want)
		}
	}

	if _, err := os.Stat(log); err == nil {
		t.Error("a refused call started a child")
	}

	if out, code := consult(t, in, scope, api.AdviseInput{Stage: "verify", Question: "q", Diff: true, Files: []string{"open.txt"}}); code != http.StatusOK || out.Status != api.AdviseOK {
		t.Fatalf("consult = %d %+v", code, out)
	}

	child, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}

	if s := string(child); !strings.Contains(s, "+visible") || strings.Contains(s, "lantern") || !strings.Contains(s, "--disallowedTools Read(./**/.env*) Read(./**/*.pem)") {
		t.Errorf("child = %s", s)
	}
}

func TestAdviseUsesTheMarksOfItsRoot(t *testing.T) {
	in, repo, _ := adviseDaemon(t, "[advise]\nmode = \"brief\"\n")
	other := repoWithCommit(t)
	writeFile(t, filepath.Join(other, ".aidevassist.toml"), "[data_classes]\nc3 = [\"a.ts\"]\n")

	code, e := in.failed(t, "/v1/delegate/advise", api.DelegateRequest[api.AdviseInput]{
		Scope: api.Scope{ProjectDir: repo, ExtraDirs: []string{filepath.Dir(other)}},
		Input: api.AdviseInput{Stage: "plan", Question: "q", Root: other, Files: []string{"a.ts"}},
	})
	if code != http.StatusBadRequest || e.Message != "a.ts is C3 (data_classes.c3 pattern a.ts)" {
		t.Errorf("%d %+v", code, e)
	}
}

func TestAnExternalAdvisorGetsNoConfidentialFile(t *testing.T) {
	e := newLoopEnv(t, true)
	e.checkDecisions(t, "\n[advise]\nmode = \"brief\"\nbackend = \"external\"\n")
	put(t, e.repo, "docs/c.md", "lantern\n")
	writeFile(t, filepath.Join(e.repo, ".aidevassist.toml"), "[data_classes]\nc2 = [\"docs\"]\n")

	code, raw := e.post(t, "/v1/delegate/advise", api.DelegateRequest[api.AdviseInput]{Scope: api.Scope{ProjectDir: e.repo}, Input: api.AdviseInput{Stage: "plan", Question: "q", Files: []string{"docs/c.md"}}})

	var out api.AdviseOutput
	if err := json.Unmarshal(raw, &out); err != nil || code != http.StatusOK || out.Status != api.AdviseUnavailable || out.Reason != api.AdviseEgress ||
		!strings.Contains(strings.Join(out.Notes, "|"), "blocked by the egress check class: docs/c.md is C2 (data_classes.c2 pattern docs)") {
		t.Errorf("advise: %d %s (%v)", code, raw, err)
	}

	if e.hits.Load() != 0 || e.claudeRan() {
		t.Errorf("%d requests to [llm], claude ran: %v", e.hits.Load(), e.claudeRan())
	}
}

// opencode can send what it gets to any provider: where it answers, or only may step in for a local
// endpoint, no C2 hit is given to the judge, and the gap names opencode.
func TestAJudgeThatMayBeOpencodeSeesNoConfidentialHit(t *testing.T) {
	url, _ := fakeD1(t)

	for role, decide := range map[string]string{
		"backend":  "backend = \"opencode_run\"\n",
		"fallback": fmt.Sprintf("url = %q\nfallback = \"opencode_run\"\n", url),
	} {
		in := start(t, "[decide]\n"+decide+"[decide.opencode_run]\nmodel = \"acme/decide\"\n[explore.bin]\nopencode = \"/nonexistent/opencode\"\n"+collecting)
		repo := d1Repo(t)
		put(t, repo, "conf/c.go", "package conf // needle\n")
		put(t, repo, ".aidevassist.toml", "[data_classes]\nc2 = [\"conf\"]\n")

		l := exploreOK(t, in, request(repo, "", textLensOf("n", "needle"))).Lenses[0]
		if !strings.Contains(strings.Join(l.Gaps, "|"), "1 hits not filtered: C2 files are not sent to opencode") {
			t.Errorf("%s: gaps = %q", role, l.Gaps)
		}

		in.stopAndWait(t) // writes the debug record

		if got := judged(t, in); !strings.Contains(got, "keep.txt:1") || strings.Contains(got, "conf/c.go") {
			t.Errorf("%s: the judge got %q", role, got)
		}
	}
}

// judged returns the items that the relevance filter gave the judge, from the debug records of a
// stopped daemon.
func judged(t *testing.T, in *instance) string {
	t.Helper()

	var items []string

	for _, r := range records(t, in.debugPath()) {
		steps, _ := r["steps"].([]any)
		for _, s := range steps {
			if step, _ := s.(map[string]any); step["kind"] == "filter" {
				items = append(items, fmt.Sprint(step["items"]))
			}
		}
	}

	return strings.Join(items, "\n")
}

// The name is shown only with cfg.DecideExternal: with claude_p no hit is held back.
func TestJudgeName(t *testing.T) {
	const near = "url = \"http://127.0.0.1:1\"\n"

	for role, c := range map[string]struct {
		decide, name string
		external     bool
	}{
		"remote decide.url": {"url = \"http://192.0.2.1:1\"\n", "a remote decide.url", true},
		"opencode backend":  {"backend = \"opencode_run\"\n", "opencode", true},
		"opencode fallback": {near + "fallback = \"opencode_run\"\n", "opencode", true},
		"claude_p":          {"backend = \"claude_p\"\n", "opencode", false},
	} {
		path := filepath.Join(t.TempDir(), "config.toml")
		writeFile(t, path, "[decide]\n"+c.decide)

		cfg, err := config.Load(path)
		if err != nil {
			t.Fatal(err)
		}

		if got := judgeName(cfg); got != c.name || cfg.DecideExternal() != c.external {
			t.Errorf("%s: judgeName = %q, DecideExternal = %v", role, got, cfg.DecideExternal())
		}
	}
}
