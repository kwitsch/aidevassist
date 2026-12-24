package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gittest"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
)

const triagePath = "/v1/delegate/triage"

func TestWhereOf(t *testing.T) {
	changes := map[string][]projcfg.LineRange{
		"a.go":       {{First: 10, Last: 12}, {First: 40, Last: 40}},
		"two.go":     {{First: 10, Last: 10}, {First: 12, Last: 12}},
		"gap.go":     {{First: 6, Last: 5}}, // lines were removed between 5 and 6
		"bin.dat":    nil,
		"dir/b.go":   {{First: 1, Last: 1}},
		"vendor/sub": nil, // a bumped submodule
	}

	for _, tc := range []struct {
		name string
		file string
		line int
		want string
	}{
		{"first line of a range", "a.go", 10, api.WhereHunk},
		{"inside a range", "a.go", 11, api.WhereHunk},
		{"last line of a range", "a.go", 12, api.WhereHunk},
		{"3 before", "a.go", 7, api.WhereNear},
		{"4 before", "a.go", 6, api.WhereFile},
		{"3 after", "a.go", 15, api.WhereNear},
		{"4 after", "a.go", 16, api.WhereFile},
		{"hunk after near", "two.go", 12, api.WhereHunk},
		{"line before a removal", "gap.go", 5, api.WhereNear},
		{"line after a removal", "gap.go", 6, api.WhereNear},
		{"3 before a removal", "gap.go", 3, api.WhereNear},
		{"4 before a removal", "gap.go", 2, api.WhereFile},
		{"3 after a removal", "gap.go", 8, api.WhereNear},
		{"4 after a removal", "gap.go", 9, api.WhereFile},
		{"no line", "a.go", 0, api.WhereFile},
		{"changed without ranges", "bin.dat", 1, api.WhereFile},
		{"unchanged file", "same.go", 1, api.WhereOutside},
		{"file in a changed submodule", "vendor/sub/x.go", 10, api.WhereFile},
		{"deep in a changed submodule", "/repo/vendor/sub/pkg/x.go", 0, api.WhereFile},
		{"sibling of a changed submodule", "vendor/other.go", 1, api.WhereOutside},
		{"parent directory", "../a.go", 10, api.WhereOutside},
		{"empty name", "", 1, api.WhereOutside},
		{"absolute inside", "/repo/dir/b.go", 1, api.WhereHunk},
		{"absolute outside", "/etc/passwd", 1, api.WhereOutside},
		{"absolute with the root as name prefix", "/repository/a.go", 10, api.WhereOutside},
		{"the root itself", "/repo", 0, api.WhereOutside},
		{"dot prefix", "./a.go", 10, api.WhereHunk},
		{"detour", "x/../a.go", 10, api.WhereHunk},
	} {
		if got := whereOf("/repo", changes, api.TriageFinding{File: tc.file, Line: tc.line}); got != tc.want {
			t.Errorf("%s: %s:%d = %s, want %s", tc.name, tc.file, tc.line, got, tc.want)
		}
	}
}

func TestCheckTriage(t *testing.T) {
	// long returns a text of n bytes that holds the marker of a finding's text.
	long := func(n int) string { return "private" + strings.Repeat("x", n-len("private")) }
	first := func(change func(*api.TriageFinding)) func(*api.TriageInput) {
		return func(in *api.TriageInput) { change(&in.Findings[0]) }
	}
	count := func(n int) func(*api.TriageInput) {
		return func(in *api.TriageInput) {
			f := in.Findings[0]
			in.Findings = nil

			for range n {
				in.Findings = append(in.Findings, f)
			}
		}
	}
	base := func(b string) func(*api.TriageInput) { return func(in *api.TriageInput) { in.Base = b } }

	for _, tc := range []struct {
		name   string
		change func(*api.TriageInput)
		want   string // part of the message; empty for a valid input
	}{
		{"valid", base("origin/main"), ""},
		{"longest base", base(strings.Repeat("a", api.MaxBaseLength)), ""},
		{"empty base", base(""), "base must not be empty"},
		{"option as base", base("-x"), "base must be"},
		{"range as base", base("a..b"), "base must be"},
		{"path as base", base("HEAD:f"), "base must be"},
		{"base too long", base(strings.Repeat("a", api.MaxBaseLength+1)), "base must be"},
		{"no findings", count(0), "findings must"},
		{"200 findings", count(200), ""},
		{"201 findings", count(201), "findings must"},
		{"longest source", first(func(f *api.TriageFinding) { f.Source = long(64) }), ""},
		{"source too long", first(func(f *api.TriageFinding) { f.Source = long(65) }), "findings[0].source"},
		{"blank source", first(func(f *api.TriageFinding) { f.Source = " " }), "findings[0].source"},
		{"blank file", first(func(f *api.TriageFinding) { f.File = " " }), "findings[0].file"},
		{"longest file", first(func(f *api.TriageFinding) { f.File = strings.Repeat("a", api.MaxTriageFile) }), ""},
		{"file too long", first(func(f *api.TriageFinding) { f.File = strings.Repeat("a", api.MaxTriageFile+1) }), "findings[0].file must have at most 4096 bytes"},
		{"no line", first(func(f *api.TriageFinding) { f.Line = 0 }), ""},
		{"negative line", first(func(f *api.TriageFinding) { f.Line = -1 }), "findings[0].line"},
		{"longest title", first(func(f *api.TriageFinding) { f.Title = long(300) }), ""},
		{"title too long", first(func(f *api.TriageFinding) { f.Title = long(301) }), "findings[0].title"},
		{"blank title", first(func(f *api.TriageFinding) { f.Title = "\t" }), "findings[0].title"},
		{"line feed in the title", first(func(f *api.TriageFinding) { f.Title = "private\ntitle" }), "findings[0].title"},
		{"carriage return in the title", first(func(f *api.TriageFinding) { f.Title = "private\rtitle" }), "findings[0].title"},
		{"longest detail", first(func(f *api.TriageFinding) { f.Detail = long(4000) }), ""},
		{"detail too long", first(func(f *api.TriageFinding) { f.Detail = long(4001) }), "findings[0].detail"},
		{"second finding", func(in *api.TriageInput) {
			in.Findings = append(in.Findings, api.TriageFinding{Source: "private-source", Title: "private-title"})
		}, "findings[1].file"},
	} {
		in := api.TriageInput{Base: "main", Findings: []api.TriageFinding{
			{Source: "private-source", File: "private-file", Line: 3, Title: "private-title", Detail: "private-detail"},
		}}
		tc.change(&in)

		err := checkTriage(in)

		if tc.want == "" {
			if err != nil {
				t.Errorf("%s: %v, want no error", tc.name, err)
			}

			continue
		}

		var reqErr *requestError
		if !errors.As(err, &reqErr) || reqErr.code != api.CodeBadRequest || !strings.Contains(reqErr.message, tc.want) || strings.Contains(reqErr.message, "private") {
			t.Errorf("%s: %v, want bad_request with %q and no text of the finding", tc.name, err, tc.want)
		}
	}
}

// numbered returns n lines; the line with the number changed has another text.
func numbered(n, changed int) string {
	var b strings.Builder

	for i := 1; i <= n; i++ {
		if i == changed {
			b.WriteString("changed\n")
		} else {
			fmt.Fprintf(&b, "line %d\n", i)
		}
	}

	return b.String()
}

// branchWithChange returns a repository on the branch feature, which changed line 5 of the 20 lines
// of a.ts since the branch base. b.ts is the same on both.
func branchWithChange(t *testing.T) string {
	t.Helper()

	repo := repoWithCommit(t)
	writeFile(t, filepath.Join(repo, "a.ts"), numbered(20, 0))
	writeFile(t, filepath.Join(repo, "b.ts"), "export const b = 1;\n")
	gittest.CommitAll(t, repo, "base")
	gittest.Run(t, repo, "branch", "base")

	gittest.Run(t, repo, "checkout", "-q", "-b", "feature")
	writeFile(t, filepath.Join(repo, "a.ts"), numbered(20, 5))
	gittest.Run(t, repo, "commit", "-q", "-a", "-m", "change")

	return repo
}

func finding(file string, line int) api.TriageFinding {
	return api.TriageFinding{Source: "code-review", File: file, Line: line, Title: "a title", Detail: "a detail"}
}

func TestTriageThroughTheDaemon(t *testing.T) {
	url, calls := typedD1(t)

	in := start(t, d1Config(url))
	repo := branchWithChange(t)
	head := gittest.Run(t, repo, "rev-parse", "HEAD")

	findings := []api.TriageFinding{
		finding("b.ts", 1), finding("a.ts", 8), finding("a.ts", 5), finding("a.ts", 9), finding("a.ts", 0),
		finding("../a.ts", 5), finding(filepath.Join(repo, "a.ts"), 5), finding("new.ts", 1),
	}
	places := []string{
		api.WhereOutside, api.WhereNear, api.WhereHunk, api.WhereFile, api.WhereFile,
		api.WhereOutside, api.WhereHunk, api.WhereOutside,
	}

	ask := func(clean bool) {
		t.Helper()

		var out api.TriageOutput

		code := in.post(t, triagePath, delegateReq(repo, api.TriageInput{Base: "base", Findings: findings}), &out)
		if want := (api.TriageGit{Clean: clean, Branch: "feature", Head: head}); code != http.StatusOK || out.Git != want || out.Note != "" {
			t.Fatalf("%d %+v, want 200 with %+v", code, out, want)
		}

		if len(out.Findings) != len(places) {
			t.Fatalf("%d findings, want %d", len(out.Findings), len(places))
		}

		for i, got := range out.Findings {
			if want := (api.TriagedFinding{Index: i, Where: places[i]}); got != want {
				t.Errorf("%s:%d = %+v, want %+v", findings[i].File, findings[i].Line, got, want)
			}
		}
	}

	// Stale file times would make a plain git status rewrite the index.
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(repo, "b.ts"), old, old); err != nil {
		t.Fatal(err)
	}

	index := filepath.Join(repo, ".git", "index")

	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}

	ask(true)

	// Uncommitted and untracked changes are no changes of the branch.
	writeFile(t, filepath.Join(repo, "b.ts"), "export const b = 2;\n")
	writeFile(t, filepath.Join(repo, "new.ts"), "export const n = 1;\n")
	ask(false)

	if after, err := os.ReadFile(index); err != nil || !bytes.Equal(before, after) {
		t.Errorf("the index was rewritten (%v)", err)
	}

	if calls.Load() != 0 {
		t.Errorf("%d requests to decide.url, want none", calls.Load())
	}

	for _, path := range []string{in.logPath, in.auditPath(), in.advisePath(), filepath.Join(repo, ".git", "aidevassist", "out")} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: %v, want nothing written", path, err)
		}
	}
}

// A checkout is often named through a symbolic link (a linked home or projects directory). The
// daemon works on the resolved root, so an absolute path of a finding is resolved the same way.
func TestTriageFindsAFileNamedThroughASymlink(t *testing.T) {
	in := start(t, "")
	repo := branchWithChange(t)

	// Since a new base the branch added line 21 of a.ts and removed a file together with its directory.
	if err := os.Mkdir(filepath.Join(repo, "gone"), 0o700); err != nil {
		t.Fatal(err)
	}

	writeFile(t, filepath.Join(repo, "gone", "old.ts"), "export const old = 1;\n")
	gittest.CommitAll(t, repo, "add gone")
	gittest.Run(t, repo, "branch", "-f", "base")
	gittest.Run(t, repo, "rm", "-q", "-r", "gone")
	writeFile(t, filepath.Join(repo, "a.ts"), numbered(20, 5)+"added\n")
	gittest.Run(t, repo, "commit", "-q", "-a", "-m", "remove gone")

	link, elsewhere := filepath.Join(t.TempDir(), "link"), filepath.Join(t.TempDir(), "elsewhere")
	if err := errors.Join(os.Symlink(repo, link), os.Symlink(t.TempDir(), elsewhere)); err != nil {
		t.Fatal(err)
	}

	findings := []api.TriageFinding{
		finding(filepath.Join(link, "a.ts"), 21), finding(filepath.Join(link, "b.ts"), 1),
		finding(filepath.Join(link, "gone", "old.ts"), 1), finding(filepath.Join(elsewhere, "a.ts"), 21),
		finding(filepath.Join(repo, "a.ts"), 21),
	}
	places := []string{api.WhereHunk, api.WhereOutside, api.WhereFile, api.WhereOutside, api.WhereHunk}

	// The session may name its project through the link or not.
	for _, project := range []string{link, repo} {
		var out api.TriageOutput
		if code := in.post(t, triagePath, delegateReq(project, api.TriageInput{Base: "base", Findings: findings}), &out); code != http.StatusOK || len(out.Findings) != len(places) {
			t.Fatalf("project %s: %d %+v", project, code, out)
		}

		for i, got := range out.Findings {
			if got.Where != places[i] {
				t.Errorf("project %s: %s = %s, want %s", project, findings[i].File, got.Where, places[i])
			}
		}
	}
}

// A path with thousands of directories that do not exist is answered at once: the directory that
// exists is found without building the rest of the path again for each step.
func TestResolveDirOfADeepMissingPath(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	link := filepath.Join(dir, "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}

	deep := strings.Repeat("/x", 2000) + "/a.go"

	for file, want := range map[string]string{
		link + "/a.go":        dir + "/a.go",
		link + deep:           dir + deep,
		"/nonexistent" + deep: "/nonexistent" + deep,
		link + "/sub/../a.go": dir + "/a.go",
		"relative/a.go":       "relative/a.go",
	} {
		start := time.Now()

		if got := resolveDir(file); got != want {
			t.Errorf("resolveDir(%.40q...) = %.60q, want %.60q", file, got, want)
		}

		if took := time.Since(start); took > time.Second {
			t.Errorf("resolveDir(%.40q...) took %s", file, took)
		}
	}
}

func TestTriageRoot(t *testing.T) {
	in := start(t, "")
	repo, foreign := branchWithChange(t), repoWithCommit(t)

	linked := filepath.Join(t.TempDir(), "linked")
	gittest.Run(t, repo, "worktree", "add", "-q", "-b", "other", linked)
	writeFile(t, filepath.Join(linked, "b.ts"), "export const b = 3;\n")
	gittest.Run(t, linked, "commit", "-q", "-a", "-m", "other change")

	// A linked worktree answers for its own branch.
	var out api.TriageOutput

	input := api.TriageInput{Root: linked, Base: "feature", Findings: []api.TriageFinding{finding("b.ts", 1), finding("a.ts", 5)}}
	if code := in.post(t, triagePath, delegateReq(repo, input), &out); code != http.StatusOK ||
		out.Git != (api.TriageGit{Clean: true, Branch: "other", Head: gittest.Run(t, linked, "rev-parse", "HEAD")}) ||
		len(out.Findings) != 2 || out.Findings[0].Where != api.WhereHunk || out.Findings[1].Where != api.WhereOutside {
		t.Errorf("linked worktree: %d %+v", code, out)
	}

	// The root is refused before the input is looked at.
	if code, e := in.failed(t, triagePath, delegateReq(repo, api.TriageInput{Root: foreign})); code != http.StatusForbidden || e.Code != api.CodeScope {
		t.Errorf("foreign repository: %d %+v, want 403 scope", code, e)
	}

	req := delegateReq(repo, api.TriageInput{Root: foreign, Base: "HEAD", Findings: sampleTriage.Findings})
	req.Scope.ExtraDirs = []string{filepath.Dir(foreign)}

	if code := in.post(t, triagePath, req, &out); code != http.StatusOK || len(out.Findings) != 1 || out.Findings[0].Where != api.WhereOutside {
		t.Errorf("below an extra directory: %d %+v, want 200", code, out)
	}

	if code, e := in.failed(t, triagePath, delegateReq(repo, api.TriageInput{Root: "linked", Base: "HEAD", Findings: sampleTriage.Findings})); code != http.StatusBadRequest || e.Code != api.CodeBadRequest {
		t.Errorf("relative root: %d %+v, want 400 bad_request", code, e)
	}

	writeFile(t, filepath.Join(linked, ".aidevassist.toml"), "[data_classes]\nc9 = [\"vault\"]\n")

	if code, e := in.failed(t, triagePath, delegateReq(repo, input)); code != http.StatusUnprocessableEntity || e.Code != api.CodeConfig {
		t.Errorf("broken project file of the root: %d %+v, want 422 config", code, e)
	}
}

func TestTriageBaseWithoutChangesToCompareIsABadRequest(t *testing.T) {
	in := start(t, "")
	repo := branchWithChange(t)
	ask := func(dir, base, want string) {
		t.Helper()

		code, e := in.failed(t, triagePath, delegateReq(dir, api.TriageInput{Base: base, Findings: sampleTriage.Findings}))
		if code != http.StatusBadRequest || e.Code != api.CodeBadRequest || e.Message != want {
			t.Errorf("%s: %d %+v, want 400 %q", base, code, e, want)
		}
	}

	ask(repo, "nope", `base names no commit: "nope"`)

	gittest.Run(t, repo, "checkout", "-q", "--orphan", "unrelated")
	ask(repo, "feature", `base and HEAD have no common history: "feature"`)

	writeFile(t, filepath.Join(repo, "a.ts"), "unrelated\n")
	gittest.Run(t, repo, "commit", "-q", "-a", "-m", "unrelated")
	ask(repo, "feature", `base and HEAD have no common history: "feature"`)
}

// A failed git command must never look like an unchanged file.
func TestTriageGitFailureIsInternal(t *testing.T) {
	repo := branchWithChange(t)

	for _, flag := range []string{"--name-only", "--no-optional-locks"} {
		bin := filepath.Join(t.TempDir(), "git")
		writeExec(t, bin, "#!/bin/sh\ncase \"$*\" in\n*"+flag+"*) exit 1 ;;\nesac\nexec git \"$@\"\n")

		in := start(t, fmt.Sprintf("[explore.bin]\ngit = %q\n", bin))

		code, e := in.failed(t, triagePath, delegateReq(repo, api.TriageInput{Base: "base", Findings: []api.TriageFinding{finding("private.ts", 1)}}))
		if code != http.StatusInternalServerError || e.Code != api.CodeInternal || strings.Contains(e.Message, "private") {
			t.Errorf("%s: %d %+v, want 500 internal without a text of the finding", flag, code, e)
		}
	}
}
