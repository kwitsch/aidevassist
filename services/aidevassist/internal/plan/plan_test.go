package plan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/d1"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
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
	word  string
	err   error
	n     int
	texts []string
}

func (f *fakeEmbed) Embed(_ context.Context, texts []string) ([][]float64, error) {
	f.n, f.texts = len(texts), texts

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
	word   string
	err    error
	calls  int
	states []string
}

func (f *fakeDecide) Ask(_ context.Context, state string, qs map[string]d1.Question) (string, map[string]d1.Answer, error) {
	f.calls++
	f.states = append(f.states, state)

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
	for _, f := range describe(dir, append(git.files, "link.go", "gone.go"), dataclass.Rules{}) {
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

	got, err := (&Planner{Git: git, Claude: claude}).Plan(context.Background(), ModeClaudeP, root, "stop {{FILES}} jobs", 3, dataclass.Rules{})
	if err != nil {
		t.Fatal(err)
	}

	if len(got) != 3 || got[0].Kind != api.KindOutline || got[0].At.Path != "a.go" || got[1].Symbol != "Run" || got[1].Scope[0] != "a/**" || got[2].Query != "jobs" || got[2].ID != "l3" {
		t.Errorf("lenses = %+v", got)
	}

	if !strings.Contains(claude.user, "stop {{FILES}} jobs") || !strings.Contains(claude.user, "a.go | Package a runs jobs. | Run") || !strings.Contains(claude.user, "at most 3") {
		t.Errorf("prompt = %s", claude.user)
	}

	if !strings.Contains(claude.user, "When you outline files, only an outlined file that such a search hits brings its test, and hits in tests of other files are left out, unless `scope` names tests") {
		t.Errorf("the prompt does not say which tests are added: %s", claude.user)
	}

	if strings.Contains(claude.user, "secretBody") {
		t.Error("the prompt holds code")
	}
}

func TestClaudePlanErrors(t *testing.T) {
	root, git := repo(t, map[string]string{"a.go": "package a\n"})

	for name, claude := range map[string]*fakeClaude{"child failed": {err: errors.New("exit 1")}, "no usable lens": {answer: `{"lenses":[]}`}, "no JSON": {answer: `nope`}} {
		if _, err := (&Planner{Git: git, Claude: claude}).Plan(context.Background(), ModeClaudeP, root, "t", 3, dataclass.Rules{}); err == nil {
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

	got, err := (&Planner{Git: git, Claude: claude, Embed: &fakeEmbed{word: last}}).Plan(context.Background(), ModeClaudeP, t.TempDir(), "t", 3, dataclass.Rules{})
	if err != nil || len(got) != 1 {
		t.Fatalf("lenses %+v, err %v: want the most similar file kept", got, err)
	}

	if n := strings.Count(claude.user, ".go\n"); n > maxFiles+1 {
		t.Errorf("%d files in the prompt", n)
	}

	if _, err := (&Planner{Git: git, Claude: claude, Embed: &fakeEmbed{err: errors.New("down")}}).Plan(context.Background(), ModeClaudeP, t.TempDir(), "t", 3, dataclass.Rules{}); err == nil {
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

	got, err := (&Planner{Git: git, Embed: &fakeEmbed{word: "Similar"}, Decide: decide}).Plan(context.Background(), ModeLocal, root, "t", 12, dataclass.Rules{})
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

	if short, _ := (&Planner{Git: git, Embed: &fakeEmbed{word: "Similar"}, Decide: decide}).Plan(context.Background(), ModeLocal, root, "t", 2, dataclass.Rules{}); len(short) != 2 {
		t.Errorf("limit 2: %d lenses", len(short))
	}
}

func TestLocalPlanWithoutADecisionModelUsesSimilarity(t *testing.T) {
	root, git := localRepo(t)

	got, err := (&Planner{Git: git, Embed: &fakeEmbed{word: "Similar"}, Decide: &fakeDecide{err: errors.New("cooling down")}}).Plan(context.Background(), ModeLocal, root, "t", 12, dataclass.Rules{})
	if err != nil || got[0].At.Path != "f40.go" {
		t.Errorf("lenses %+v, err %v", got, err)
	}

	if _, err := (&Planner{Git: git, Embed: &fakeEmbed{err: errors.New("down")}}).Plan(context.Background(), ModeLocal, root, "t", 12, dataclass.Rules{}); err == nil {
		t.Error("want an error without embeddings")
	}
}

// numberedRepo has n Go files, f00.go first, that hold body unless special names them. The fake
// embedder finds a file less similar the later it comes.
func numberedRepo(t *testing.T, n int, body string, special map[string]string) (string, fakeGit) {
	t.Helper()

	files := map[string]string{}
	for i := range n {
		files[fmt.Sprintf("f%02d.go", i)] = body
	}

	maps.Copy(files, special)

	return repo(t, files)
}

func paths(lenses []api.Lens) []string {
	var out []string
	for _, l := range lenses {
		out = append(out, l.At.Path)
	}

	return out
}

// inBody is a text that adds nothing to the map line of its file.
const inBody = "package a\n\t// quokka and wombat\n"

func TestLocalPlanFindsAFileByTheWordsOfTheTask(t *testing.T) {
	const task = "The quokka must greet the wombat"

	for body, want := range map[string]bool{inBody: true, "package a\n": false} {
		root, git := numberedRepo(t, 40, "package a\n", map[string]string{"f39.go": body})

		got, err := (&Planner{Git: git, Embed: &fakeEmbed{word: "none"}, Decide: &fakeDecide{word: "none"}}).Plan(context.Background(), ModeLocal, root, task, 12, dataclass.Rules{})
		if err != nil || len(got) != picked || slices.Contains(paths(got), "f39.go") != want {
			t.Errorf("text %q: outlined %v, err %v; want f39.go among them: %v", body, paths(got), err, want)
		}
	}
}

func TestLocalPlanIsUnchangedWhenNoWordMatches(t *testing.T) {
	var lenses [2][]api.Lens

	for i, body := range []string{"", "\tmarmot burrow\n"} {
		root, git := numberedRepo(t, 60, body, nil)

		var err error
		if lenses[i], err = (&Planner{Git: git, Embed: &fakeEmbed{word: "f40"}, Decide: &fakeDecide{word: "f03"}}).Plan(context.Background(), ModeLocal, root, "The quokka must greet the wombat", 12, dataclass.Rules{}); err != nil {
			t.Fatal(err)
		}
	}

	if !reflect.DeepEqual(lenses[0], lenses[1]) {
		t.Errorf("without text %v, with text %v", paths(lenses[0]), paths(lenses[1]))
	}
}

func TestTheTextOfAFileStaysInTheDaemon(t *testing.T) {
	var embeds [2]*fakeEmbed

	var decides [2]*fakeDecide

	for i, body := range []string{"package a\n", inBody} {
		root, git := numberedRepo(t, 60, "package a\n", map[string]string{"f59.go": body})
		embeds[i], decides[i] = &fakeEmbed{word: "none"}, &fakeDecide{word: "none"}

		if _, err := (&Planner{Git: git, Embed: embeds[i], Decide: decides[i]}).Plan(context.Background(), ModeLocal, root, "The quokka must greet the wombat", 12, dataclass.Rules{}); err != nil {
			t.Fatal(err)
		}
	}

	if !slices.Equal(embeds[0].texts, embeds[1].texts) || !slices.Equal(decides[0].states, decides[1].states) {
		t.Error("the text of a file changed what an endpoint gets")
	}

	if strings.Contains(strings.Join(decides[1].states, "\n"), "f59.go") {
		t.Error("the decision model was asked about a file that is not among the most similar")
	}
}

func TestLocalPlanWithoutADecisionModelStillUsesTheWords(t *testing.T) {
	root, git := numberedRepo(t, 60, "package a\n", map[string]string{"f59.go": inBody})

	got, err := (&Planner{Git: git, Embed: &fakeEmbed{word: "none"}, Decide: &fakeDecide{err: errors.New("cooling down")}}).Plan(context.Background(), ModeLocal, root, "The quokka must greet the wombat", 12, dataclass.Rules{})
	if err != nil || len(got) != picked {
		t.Fatalf("outlined %v, err %v", paths(got), err)
	}

	// Both lead one ranking: the tie goes to the similar file.
	if first := paths(got)[:2]; !slices.Equal(first, []string{"f00.go", "f59.go"}) {
		t.Errorf("first files = %v", first)
	}
}

func TestDescribeKeepsTheTextOfOutlinedFilesOnly(t *testing.T) {
	root, git := repo(t, map[string]string{
		"a.go":     "package a\n",
		"big.go":   strings.Repeat("x", maxText+10),
		"page.css": "body {}\n",
		"key.go":   "package key\n",
	})

	dir, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()

	got := map[string]int{}
	for _, f := range describe(dir, git.files, dataclass.Rules{C3: []string{"key.go"}}) {
		got[f.Path] = len(f.text)
	}

	if want := map[string]int{"a.go": len("package a\n"), "big.go": 200_000, "page.css": 0}; !maps.Equal(got, want) {
		t.Errorf("bytes of text = %v, want %v", got, want)
	}
}

func TestPlanNeedsSourceFiles(t *testing.T) {
	root, git := repo(t, map[string]string{"README.md": "# x\n"})

	for _, mode := range []string{ModeClaudeP, ModeLocal, "other"} {
		if _, err := (&Planner{Git: git}).Plan(context.Background(), mode, root, "t", 3, dataclass.Rules{}); err == nil {
			t.Errorf("%s: want an error", mode)
		}
	}
}

func classifiedRepo(t *testing.T) (string, fakeGit, dataclass.Rules) {
	t.Helper()

	root, git := repo(t, map[string]string{
		"a.go":      "// Package a runs jobs.\npackage a\nfunc Run() {}\n",
		"conf/c.go": "// Package conf hides plums.\npackage conf\nfunc Plum() {}\n",
		"keys/s.go": "// Package keys hides pits.\npackage keys\nfunc Pit() {}\n",
	})

	return root, git, dataclass.Rules{C2: []string{"conf"}, C3: []string{"keys"}}
}

func TestARemoteEndpointGetsOnlyThePathOfAConfidentialFile(t *testing.T) {
	root, git, rules := classifiedRepo(t)

	for _, embedRemote := range []bool{false, true} {
		for _, decideRemote := range []bool{false, true} {
			embed, decide := &fakeEmbed{word: "a.go"}, &fakeDecide{word: "a.go"}
			planner := &Planner{Git: git, Embed: embed, Decide: decide, EmbedRemote: embedRemote, DecideRemote: decideRemote}

			lenses, err := planner.Plan(context.Background(), ModeLocal, root, "t", 12, rules)
			if err != nil || len(lenses) != 2 {
				t.Fatalf("lenses = %+v, %v; want a.go and conf/c.go", lenses, err)
			}

			for name, c := range map[string]struct {
				sent   string
				remote bool
			}{
				"embed":  {strings.Join(embed.texts, "\n") + "\n", embedRemote},
				"decide": {strings.Join(decide.states, "\n") + "\n", decideRemote},
			} {
				if strings.Contains(c.sent, "conf/c.go\n") != c.remote || strings.Contains(c.sent, "conf/c.go | Package conf hides plums. | Plum\n") == c.remote {
					t.Errorf("%s, remote %v: sent\n%s", name, c.remote, c.sent)
				}

				if !strings.Contains(c.sent, "a.go | Package a runs jobs. | Run\n") || strings.Contains(c.sent, "keys") || strings.Contains(c.sent, "Pit") {
					t.Errorf("%s: sent\n%s", name, c.sent)
				}
			}
		}
	}
}

func TestTheClaudePlannerSeesConfidentialButNoSecretFiles(t *testing.T) {
	root, git, rules := classifiedRepo(t)
	claude := &fakeClaude{answer: `{"lenses":[{"kind":"outline","target":"keys/s.go"},{"kind":"outline","target":"conf/c.go"}]}`}

	got, err := (&Planner{Git: git, Claude: claude, EmbedRemote: true, DecideRemote: true}).Plan(context.Background(), ModeClaudeP, root, "t", 3, rules)
	if err != nil || len(got) != 1 || got[0].At.Path != "conf/c.go" {
		t.Errorf("lenses = %+v, %v; want no outline of a C3 file", got, err)
	}

	if !strings.Contains(claude.user, "conf/c.go | Package conf hides plums. | Plum") || strings.Contains(claude.user, "keys/s.go") || strings.Contains(claude.user, "Pit") {
		t.Errorf("prompt = %s", claude.user)
	}
}

func TestTheOpencodePlannerGetsOnlyThePathOfAConfidentialFile(t *testing.T) {
	root, git, rules := classifiedRepo(t)
	claude, opencode := &fakeClaude{}, &fakeClaude{answer: `{"lenses":[{"kind":"outline","target":"conf/c.go"}]}`}

	got, err := (&Planner{Git: git, Claude: claude, Opencode: opencode}).Plan(context.Background(), ModeOpencode, root, "t", 3, rules)
	if err != nil || len(got) != 1 || got[0].At.Path != "conf/c.go" || claude.user != "" {
		t.Errorf("lenses = %+v, %v; claude got %q", got, err, claude.user)
	}

	if !strings.Contains(opencode.user, "conf/c.go\n") || strings.Contains(opencode.user, "plums") || strings.Contains(opencode.user, "Plum") || strings.Contains(opencode.user, "keys") ||
		!strings.Contains(opencode.user, "a.go | Package a runs jobs. | Run") {
		t.Errorf("prompt = %s", opencode.user)
	}
}
