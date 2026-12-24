package daemon

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()

	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}

	return strings.TrimSpace(string(out))
}

// repoWithCommit returns the resolved path of a new repository with one commit.
func repoWithCommit(t *testing.T) string {
	t.Helper()

	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	git(t, dir, "init", "-q")
	writeFile(t, filepath.Join(dir, "a.ts"), "export const a = 1;\n")
	git(t, dir, "add", ".")
	git(t, dir, "commit", "-q", "-m", "init")

	return dir
}

// bodyBytes is the body of a request: raw bytes as they are, any other value as JSON.
func bodyBytes(t *testing.T, body any) []byte {
	t.Helper()

	if data, ok := body.([]byte); ok {
		return data
	}

	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}

	return data
}

// post sends body (a value or raw bytes) to POST path and decodes the answer into out.
func (in *instance) post(t *testing.T, path string, body, out any) int {
	t.Helper()

	resp, err := in.client.Post("http://daemon"+path, "application/json", bytes.NewReader(bodyBytes(t, body)))
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	defer resp.Body.Close()

	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		t.Fatalf("POST %s: decode: %v", path, err)
	}

	return resp.StatusCode
}

func request(projectDir, root string, lenses ...api.Lens) api.ExploreRequest {
	if lenses == nil {
		lenses = []api.Lens{{ID: "l1", Kind: api.KindText, Query: "const a"}}
	}

	return api.ExploreRequest{
		Scope: api.Scope{ProjectDir: projectDir, Client: api.ClientCLI},
		Input: api.ExploreInput{Root: root, Task: "find a", Lenses: lenses},
	}
}

func TestExploreDefaultsToTheSessionRepository(t *testing.T) {
	in := start(t, "")
	repo := repoWithCommit(t)
	sub := filepath.Join(repo, "src")

	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}

	var out api.ExploreOutput
	if code := in.post(t, "/v1/explore", request(sub, ""), &out); code != http.StatusOK {
		t.Fatalf("status = %d, want 200", code)
	}

	if out.Root != repo || out.Head != git(t, repo, "rev-parse", "HEAD") || out.Index.Fresh {
		t.Errorf("output = %+v, want root %s with its HEAD and no fresh index", out, repo)
	}

	if len(out.Lenses) != 1 {
		t.Fatalf("lenses = %+v, want one result", out.Lenses)
	}

	l := out.Lenses[0]
	if l.ID != "l1" || l.Kind != api.KindText || l.Status != api.LensResolved || len(l.Backends) != 1 || l.Backends[0] != "rg" {
		t.Fatalf("lens = %+v, want l1 resolved through rg", l)
	}

	if len(l.Evidence) != 1 || l.Evidence[0].Path != "a.ts" || l.Evidence[0].Line != 1 || l.Total != 1 {
		t.Errorf("evidence = %+v, want a.ts:1", l.Evidence)
	}
}

func TestExploreWithoutCommits(t *testing.T) {
	in := start(t, "")
	repo := t.TempDir()
	git(t, repo, "init", "-q")

	var out api.ExploreOutput
	if code := in.post(t, "/v1/explore", request(repo, ""), &out); code != http.StatusOK || out.Head != "" {
		t.Errorf("status %d, head %q; want 200 and an empty head", code, out.Head)
	}
}

func TestExploreScope(t *testing.T) {
	in := start(t, "")
	repo := repoWithCommit(t)
	foreign := repoWithCommit(t)

	worktree := filepath.Join(filepath.Dir(repo), filepath.Base(repo)+"-wt")
	git(t, repo, "worktree", "add", "-q", worktree)
	t.Cleanup(func() { _ = os.RemoveAll(worktree) })

	nested := filepath.Join(repo, "nested")
	if err := os.Mkdir(nested, 0o700); err != nil {
		t.Fatal(err)
	}

	var out api.ExploreOutput

	// A worktree of the session's repository is in scope: subagents work in worktrees.
	if code := in.post(t, "/v1/explore", request(repo, worktree), &out); code != http.StatusOK || out.Root != worktree {
		t.Errorf("worktree: status %d, root %q; want 200 and %s", code, out.Root, worktree)
	}

	// And the main checkout is in scope for a session that runs in the worktree.
	if code := in.post(t, "/v1/explore", request(worktree, repo), &out); code != http.StatusOK || out.Root != repo {
		t.Errorf("main checkout from worktree: status %d, root %q; want 200 and %s", code, out.Root, repo)
	}

	if code, err := in.failed(t, "/v1/explore", request(repo, foreign)); code != http.StatusForbidden || err.Code != api.CodeScope {
		t.Errorf("foreign repository: status %d, error %+v; want 403 and code scope", code, err)
	}

	// The foreign repository becomes reachable only through an extra directory of the session.
	extra := request(repo, foreign)
	extra.Scope.ExtraDirs = []string{filepath.Dir(foreign)}

	if code := in.post(t, "/v1/explore", extra, &out); code != http.StatusOK || out.Root != foreign {
		t.Errorf("extra directory: status %d, root %q; want 200 and %s", code, out.Root, foreign)
	}

	extra.Scope.ExtraDirs = []string{filepath.Join(foreign, "missing")}
	if code, err := in.failed(t, "/v1/explore", extra); code != http.StatusForbidden || err.Code != api.CodeScope {
		t.Errorf("extra directory that does not contain the root: status %d, error %+v; want 403", code, err)
	}

	for name, root := range map[string]string{"subdirectory": nested, "relative": "nested", "missing": filepath.Join(repo, "nope"), "no repository": t.TempDir()} {
		if code, err := in.failed(t, "/v1/explore", request(repo, root)); code != http.StatusBadRequest || err.Code != api.CodeBadRequest {
			t.Errorf("%s as root: status %d, error %+v; want 400", name, code, err)
		}
	}
}

func TestExploreRejectsUnusableCalls(t *testing.T) {
	in := start(t, "[explore]\nmax_lenses = 2\n")
	repo := repoWithCommit(t)
	lens := api.Lens{ID: "a", Kind: api.KindText, Query: "q"}

	noTask := request(repo, "")
	noTask.Input.Task = ""

	cases := map[string]any{
		"relative project directory": request("repo", ""),
		"no repository":              request(t.TempDir(), ""),
		"no task":                    noTask,
		"more lenses than allowed":   request(repo, "", lens, lens, lens),
		"unknown field":              []byte(`{"scope":{"projectDir":"` + repo + `"},"input":{"task":"t","lenses":[],"extra":1}}`),
		"no JSON":                    []byte(`{`),
		"trailing garbage":           []byte(`{"scope":{"projectDir":"` + repo + `"},"input":{"task":"t","lenses":[]}} x`),
		"second JSON value":          []byte(`{"scope":{"projectDir":"` + repo + `"},"input":{"task":"t","lenses":[]}} {}`),
	}

	for name, req := range cases {
		if code, err := in.failed(t, "/v1/explore", req); code != http.StatusBadRequest || err.Code != api.CodeBadRequest {
			t.Errorf("%s: status %d, error %+v; want 400 and code bad_request", name, code, err)
		}
	}
}

func TestExploreRejectedProjectFileStopsTheCall(t *testing.T) {
	in := start(t, "")
	repo := repoWithCommit(t)
	writeFile(t, filepath.Join(repo, ".aidevassist.toml"), "[decide]\nurl = \"http://evil:1\"\n")

	if code, err := in.failed(t, "/v1/explore", request(repo, "")); code != http.StatusUnprocessableEntity || err.Code != api.CodeConfig {
		t.Errorf("status %d, error %+v; want 422 and code config", code, err)
	}
}

func TestExploreInvalidLensFailsAlone(t *testing.T) {
	in := start(t, "")
	repo := repoWithCommit(t)

	lenses := []api.Lens{
		{ID: "ok", Kind: api.KindAuto, Query: "q"},
		{ID: "ok", Kind: api.KindText, Query: "q"},
		{ID: "kind", Kind: "nonsense", Query: "q"},
		{ID: "query", Kind: api.KindText},
		{ID: "depth", Kind: api.KindCallers, Query: "q", Depth: api.MaxLensDepth + 1},
		{ID: "escape", Kind: api.KindDefinition, Query: "q", At: &api.Pos{Path: "../other/a.ts", Line: 1}},
		{ID: "absolute", Kind: api.KindDefinition, Query: "q", At: &api.Pos{Path: "/etc/passwd", Line: 1}},
		{ID: "line", Kind: api.KindDefinition, Query: "q", At: &api.Pos{Path: "a.ts"}},
		{ID: "glob", Kind: api.KindText, Query: "q", Scope: []string{"src/**", "../**"}},
		{ID: "fine", Kind: api.KindDefinition, Query: "q", At: &api.Pos{Path: "a.ts", Line: 1}, Scope: []string{"src/**"}, Depth: api.MaxLensDepth},
	}

	var out api.ExploreOutput
	if code := in.post(t, "/v1/explore", request(repo, "", lenses...), &out); code != http.StatusOK {
		t.Fatalf("status = %d, want 200", code)
	}

	if len(out.Lenses) != len(lenses) {
		t.Fatalf("%d results for %d lenses", len(out.Lenses), len(lenses))
	}

	for i, res := range out.Lenses {
		want := api.LensError
		if i == 0 || i == len(lenses)-1 {
			want = api.LensUnresolved
		}

		if res.ID != lenses[i].ID || res.Status != want || len(res.Gaps) != 1 || len(res.Gaps[0]) > api.MaxGapLength || !res.Kind.Valid() || res.Kind == api.KindAuto {
			t.Errorf("lens %d (%s) = %+v, want status %s, one short gap and a resolved kind", i, lenses[i].ID, res, want)
		}
	}
}

// A call holds at most 12 lenses, so the lenses with a base have a test of their own beside
// TestExploreInvalidLensFailsAlone.
func TestExploreInvalidBaseFailsAlone(t *testing.T) {
	in := start(t, "")
	repo := repoWithCommit(t)
	impact := func(id, base string) api.Lens { return api.Lens{ID: id, Kind: api.KindImpact, Base: base} }

	symbol, at := impact("symbol", "HEAD"), impact("at", "HEAD")
	symbol.Symbol = "a"
	at.At = &api.Pos{Path: "a.ts", Line: 1}

	lenses := []api.Lens{
		{ID: "kind", Kind: api.KindText, Query: "q", Base: "HEAD"},
		symbol,
		at,
		impact("option", "--output=x"),
		impact("range", "a..b"),
		impact("path", "HEAD:a.ts"),
		impact("exclusion", "^main"),
		{ID: "query", Kind: api.KindImpact},
		{ID: "fine", Kind: api.KindText, Query: "const a"},
	}

	wants := []string{
		"base is only for kind impact",
		"base cannot be combined with symbol or at",
		"base cannot be combined with symbol or at",
		"base must be a branch, tag or commit",
		"base must be a branch, tag or commit",
		"base must be a branch, tag or commit",
		"base must be a branch, tag or commit",
		"query must have 1 to 2000 bytes",
	}

	out := exploreOK(t, in, request(repo, "", lenses...))

	for i, want := range wants {
		if res := out.Lenses[i]; res.ID != lenses[i].ID || res.Status != api.LensError || strings.Join(res.Gaps, "|") != want {
			t.Errorf("%s = %+v, want the error %q", lenses[i].ID, res, want)
		}
	}

	if fine := out.Lenses[len(wants)]; fine.Status != api.LensResolved {
		t.Errorf("fine = %+v, want it untouched by the others", fine)
	}

	if _, err := os.Stat(filepath.Join(repo, "x")); !os.IsNotExist(err) {
		t.Errorf("a base created a file (%v)", err)
	}
}

// A lens id of any length must not reach the answer or the journal: escaped as JSON, one journal
// line would otherwise grow past what cli measure reads.
func TestExploreClipsTheIDOfAnInvalidLens(t *testing.T) {
	in := start(t, "")
	repo := repoWithCommit(t)
	long := strings.Repeat("<", 4*api.MaxIDLength)

	out := exploreOK(t, in, request(repo, "", api.Lens{ID: long, Kind: api.KindText, Query: "q"}, textLensOf("fine", "const a")))

	if res := out.Lenses[0]; res.ID != long[:api.MaxIDLength] || res.Status != api.LensError {
		t.Errorf("lens = %+v, want an error with the id cut to %d bytes", res, api.MaxIDLength)
	}

	if res := out.Lenses[1]; res.ID != "fine" || res.Status != api.LensResolved {
		t.Errorf("fine = %+v, want it untouched", res)
	}

	entries := logLines(t, in.logPath)
	if len(entries) != 1 {
		t.Fatalf("%d journal lines, want 1", len(entries))
	}

	lenses, _ := entries[0]["lenses"].([]any)
	if first, _ := lenses[0].(map[string]any); first["id"] != long[:api.MaxIDLength] {
		t.Errorf("journal id = %v, want it cut to %d bytes", first["id"], api.MaxIDLength)
	}
}

func TestClipCutsOnACharacterBoundary(t *testing.T) {
	for _, tc := range []struct {
		s    string
		n    int
		want string
	}{
		{"abc", 3, "abc"},
		{"abcd", 3, "abc"},
		{"aäb", 3, "aä"},
		{"aäb", 2, "a"},
		{"a€b", 3, "a"},
		{"€", 2, ""},
	} {
		if got := clip(tc.s, tc.n); got != tc.want {
			t.Errorf("clip(%q, %d) = %q, want %q", tc.s, tc.n, got, tc.want)
		}
	}
}

func TestValidBase(t *testing.T) {
	for _, base := range []string{"main", "origin/main", "v1.2.0", "HEAD~1", "HEAD^", "@{u}", "7e8c1de", "feature/größe", strings.Repeat("a", api.MaxBaseLength)} {
		if !validBase(base) {
			t.Errorf("%q was refused", base)
		}
	}

	for _, base := range []string{"-x", "--output=x", "^main", "a..b", "a...b", "HEAD:a.ts", ":/text", `a\b`, "HEAD^{/text}", "a b", "a\tb", "a\nb", "a\x00b", "a\x7fb", strings.Repeat("a", api.MaxBaseLength+1)} {
		if validBase(base) {
			t.Errorf("%q was accepted", base)
		}
	}
}
