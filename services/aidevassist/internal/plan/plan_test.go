package plan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/d1"
)

type fakeGit struct {
	files []string
	err   error
}

func (f fakeGit) Files(context.Context, string) ([]string, error) { return f.files, f.err }

type fakeClaude struct {
	answer string
	err    error
	user   string
}

func (f *fakeClaude) Structured(_ context.Context, _, user string, _ []byte) (json.RawMessage, error) {
	f.user = user

	return json.RawMessage(f.answer), f.err
}

// fakeEmbed gives a text that mentions word the vector of the query and every other text a worse one.
type fakeEmbed struct {
	word string
	err  error
	n    int
}

func (f *fakeEmbed) Embed(_ context.Context, texts []string) ([][]float64, error) {
	f.n = len(texts)

	out := make([][]float64, len(texts))
	for i, t := range texts {
		out[i] = []float64{1, float64(i) / 100}
		if i == 0 || strings.Contains(t, f.word) {
			out[i] = []float64{1, 0}
		}
	}

	return out, f.err
}

// fakeDecide says yes to the files whose line mentions word.
type fakeDecide struct {
	word  string
	err   error
	calls int
}

func (f *fakeDecide) Ask(_ context.Context, state string, qs map[string]d1.Question) (string, map[string]d1.Answer, error) {
	f.calls++

	out := map[string]d1.Answer{}

	for row := range strings.SplitSeq(state, "\n") {
		if id, text, ok := strings.Cut(row, ": "); ok && strings.HasPrefix(id, "f") {
			if _, asked := qs["q"+id[1:]]; asked {
				p := 0.1
				if strings.Contains(text, f.word) {
					p = 0.9
				}

				out["q"+id[1:]] = d1.Answer{Type: "noul", Noul: &p}
			}
		}
	}

	return "m", out, f.err
}

func repo(t *testing.T, files map[string]string) (root string, git fakeGit) {
	t.Helper()

	root = t.TempDir()

	for name, content := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}

		git.files = append(git.files, name)
	}

	slices.Sort(git.files)

	return root, git
}

func TestDescribe(t *testing.T) {
	root, git := repo(t, map[string]string{
		"a.go":        "// Package a runs jobs. More text.\npackage a\n\nfunc Run() {}\n\nfunc (j *Job) Stop() {}\n\ntype Job struct{}\n",
		"a_test.go":   "package a\n",
		"README.md":   "# secret plan\n",
		"b.ts":        "export const one = 1;\nexport async function two() {}\n  const inner = 2;\n",
		"run.sh":      "#!/bin/bash\n# Installs it\nmain() {\n}\n",
		"c.py":        "\"\"\"Reads files.\"\"\"\nclass Reader:\n    def inner(self): pass\ndef load(): pass\n",
		"bin.dat":     "\x00\x01func Fake() {}",
		"test/x.ts":   "export const t = 1;\n",
		"plain/x.yml": "on: push\n",
	})

	if err := os.Symlink("/etc/passwd", filepath.Join(root, "link.go")); err != nil {
		t.Fatal(err)
	}

	dir, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()

	var got []string
	for _, f := range describe(dir, append(git.files, "link.go", "gone.go")) {
		got = append(got, f.String())
	}

	want := []string{
		"a.go | Package a runs jobs. | Run Stop Job", "b.ts | one two", "bin.dat", "c.py | Reads files. | Reader load",
		"plain/x.yml", "run.sh | Installs it | main", "link.go", "gone.go",
	}
	if !slices.Equal(got, want) {
		t.Errorf("map =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestLongEntriesAreCut(t *testing.T) {
	var many []string
	for i := range maxNames + 5 {
		many = append(many, fmt.Sprintf("n%d", i))
	}

	f := File{Path: "a.go", Summary: summary("// " + strings.Repeat("ü", 200)), Names: many}
	if s := f.String(); !strings.HasSuffix(s, "n13 …") || len(f.Summary) > maxSummary+len("…") {
		t.Errorf("entry = %q", s)
	}
}

func TestClaudePlan(t *testing.T) {
	root, git := repo(t, map[string]string{"a.go": "// Package a runs jobs.\npackage a\nfunc Run() {\n\tsecretBody()\n}\n"})
	claude := &fakeClaude{answer: `{"lenses":[{"kind":"outline","target":"a.go"},{"kind":"outline","target":"../x.go"},{"kind":"symbol","target":" Run ","scope":["a/**"]},` +
		`{"kind":"symbol","target":"Run"},{"kind":"concept","target":"x"},{"kind":"text","target":""},{"kind":"text","target":"jobs"},{"kind":"text","target":"over the limit"}]}`}

	got, err := (&Planner{Git: git, Claude: claude}).Plan(context.Background(), ModeClaudeP, root, "stop {{FILES}} jobs", 3)
	if err != nil {
		t.Fatal(err)
	}

	if len(got) != 3 || got[0].Kind != api.KindOutline || got[0].At.Path != "a.go" || got[1].Symbol != "Run" || got[1].Scope[0] != "a/**" || got[2].Query != "jobs" || got[2].ID != "l3" {
		t.Errorf("lenses = %+v", got)
	}

	if !strings.Contains(claude.user, "stop {{FILES}} jobs") || !strings.Contains(claude.user, "a.go | Package a runs jobs. | Run") || !strings.Contains(claude.user, "at most 3") {
		t.Errorf("prompt = %s", claude.user)
	}

	if strings.Contains(claude.user, "secretBody") {
		t.Error("the prompt holds code")
	}
}

func TestClaudePlanErrors(t *testing.T) {
	root, git := repo(t, map[string]string{"a.go": "package a\n"})

	for name, claude := range map[string]*fakeClaude{"child failed": {err: errors.New("exit 1")}, "no usable lens": {answer: `{"lenses":[]}`}, "no JSON": {answer: `nope`}} {
		if _, err := (&Planner{Git: git, Claude: claude}).Plan(context.Background(), ModeClaudeP, root, "t", 3); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestAMapTooLargeForClaudeIsReducedBySimilarity(t *testing.T) {
	git := fakeGit{}
	for i := range maxFiles + 50 {
		git.files = append(git.files, fmt.Sprintf("f%04d.go", i))
	}

	last := git.files[len(git.files)-1]
	claude := &fakeClaude{answer: `{"lenses":[{"kind":"outline","target":"` + last + `"}]}`}

	got, err := (&Planner{Git: git, Claude: claude, Embed: &fakeEmbed{word: last}}).Plan(context.Background(), ModeClaudeP, t.TempDir(), "t", 3)
	if err != nil || len(got) != 1 {
		t.Fatalf("lenses %+v, err %v: want the most similar file kept", got, err)
	}

	if n := strings.Count(claude.user, ".go\n"); n > maxFiles+1 {
		t.Errorf("%d files in the prompt", n)
	}

	if _, err := (&Planner{Git: git, Claude: claude, Embed: &fakeEmbed{err: errors.New("down")}}).Plan(context.Background(), ModeClaudeP, t.TempDir(), "t", 3); err == nil {
		t.Error("want an error: a map that was cut blindly would hide files")
	}
}

func localRepo(t *testing.T) (string, fakeGit) {
	t.Helper()

	files := map[string]string{"notes.dat": "x"}
	for i := range 60 {
		files[fmt.Sprintf("f%02d.go", i)] = "package a\n"
	}

	files["f40.go"] = "package a\nfunc Similar() {}\n"
	files["f03.go"] = "package a\nfunc Judged() {}\n"

	return repo(t, files)
}

func TestLocalPlanMergesBothRankings(t *testing.T) {
	root, git := localRepo(t)
	decide := &fakeDecide{word: "Judged"}

	got, err := (&Planner{Git: git, Embed: &fakeEmbed{word: "Similar"}, Decide: decide}).Plan(context.Background(), ModeLocal, root, "t", 12)
	if err != nil {
		t.Fatal(err)
	}

	first := []string{got[0].At.Path, got[1].At.Path, got[2].At.Path}
	if len(got) != picked || !slices.Contains(first, "f40.go") || !slices.Contains(first, "f03.go") || got[0].Kind != api.KindOutline {
		t.Errorf("lenses = %+v, want the similar and the judged file in front", got)
	}

	if decide.calls != judged/perQuestion {
		t.Errorf("%d decision requests, want %d", decide.calls, judged/perQuestion)
	}

	if short, _ := (&Planner{Git: git, Embed: &fakeEmbed{word: "Similar"}, Decide: decide}).Plan(context.Background(), ModeLocal, root, "t", 2); len(short) != 2 {
		t.Errorf("limit 2: %d lenses", len(short))
	}
}

func TestLocalPlanWithoutADecisionModelUsesSimilarity(t *testing.T) {
	root, git := localRepo(t)

	got, err := (&Planner{Git: git, Embed: &fakeEmbed{word: "Similar"}, Decide: &fakeDecide{err: errors.New("cooling down")}}).Plan(context.Background(), ModeLocal, root, "t", 12)
	if err != nil || got[0].At.Path != "f40.go" {
		t.Errorf("lenses %+v, err %v", got, err)
	}

	if _, err := (&Planner{Git: git, Embed: &fakeEmbed{err: errors.New("down")}}).Plan(context.Background(), ModeLocal, root, "t", 12); err == nil {
		t.Error("want an error without embeddings")
	}
}

func TestPlanNeedsSourceFiles(t *testing.T) {
	root, git := repo(t, map[string]string{"README.md": "# x\n"})

	for _, mode := range []string{ModeClaudeP, ModeLocal, "other"} {
		if _, err := (&Planner{Git: git}).Plan(context.Background(), mode, root, "t", 3); err == nil {
			t.Errorf("%s: want an error", mode)
		}
	}
}
