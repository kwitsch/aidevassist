// Package plan turns a task into the lenses of an explore call. Two planners read the same map of the
// repository (path, first comment and declared names of every source file, never code): one asks a
// claude or opencode child for searches, the other ranks the files with the embedding and decision endpoints and,
// inside the daemon, by the words of the task in their text.
// C3 files are not in the map, and a remote endpoint gets only the path of a C2 file.
package plan

import (
	"context"
	_ "embed" // the planner prompt
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/d1"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/dataclass"
)

// Modes of explore.plan.mode.
const (
	ModeOff      = "off"
	ModeClaudeP  = "claude_p"
	ModeOpencode = "opencode_run"
	ModeLocal    = "local"
)

const (
	// maxFiles bounds the map a planner reads.
	maxFiles = 800
	// judged is how many files, best embedding first, the decision model looks at, and how many
	// files count in the lexical ranking.
	judged = 48
	// perQuestion is how many files share one decision request.
	perQuestion = 16
	// picked is how many files the local planner outlines.
	picked = 10
	// rankOffset damps the first places when rankings are merged (reciprocal rank fusion).
	rankOffset = 10
)

//go:embed planner.md
var prompt string

// Git lists the files git tracks below a root.
type Git interface {
	Files(ctx context.Context, dir string) ([]string, error)
}

// Claude answers a prompt without tools in the shape of a JSON schema; *claudep.Runner and the opencode runner implement it.
type Claude interface {
	Structured(ctx context.Context, system, user string, schema []byte) (json.RawMessage, error)
}

// Embedder turns texts into vectors; *embed.Client implements it.
type Embedder interface {
	Embed(ctx context.Context, texts []string) ([][]float64, error)
}

// Decider asks System One questions; *d1.Client implements it.
type Decider interface {
	Ask(ctx context.Context, state string, qs map[string]d1.Question) (string, map[string]d1.Answer, error)
}

// Planner plans explore calls.
type Planner struct {
	Git    Git
	Claude Claude
	// Opencode plans in ModeOpencode. It gets only the path of a C2 file.
	Opencode Claude
	Embed    Embedder
	Decide   Decider
	// EmbedRemote and DecideRemote are true when the endpoint, or what answers for it, is not on this
	// machine and not Claude.
	EmbedRemote, DecideRemote bool
}

// Plan returns 1 to limit lenses for the task in the working tree root. rules are its data classes.
func (p *Planner) Plan(ctx context.Context, mode, root, task string, limit int, rules dataclass.Rules) ([]api.Lens, error) {
	tracked, err := p.Git.Files(ctx, root)
	if err != nil {
		return nil, fmt.Errorf("list the files: %w", err)
	}

	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()

	files := describe(dir, tracked, rules)
	if len(files) == 0 {
		return nil, errors.New("the repository tracks no source file")
	}

	switch mode {
	case ModeClaudeP:
		return p.ask(ctx, p.Claude, false, files, task, limit)
	case ModeOpencode:
		return p.ask(ctx, p.Opencode, true, files, task, limit)
	case ModeLocal:
		return p.local(ctx, files, task, limit)
	}

	return nil, fmt.Errorf("unknown plan mode %q", mode)
}

const schema = `{"type":"object","required":["lenses"],"additionalProperties":false,"properties":{"lenses":{"type":"array","minItems":1,"items":` +
	`{"type":"object","required":["kind","target"],"additionalProperties":false,"properties":{"kind":{"enum":["outline","symbol","text"]},` +
	`"target":{"type":"string","minLength":1},"scope":{"type":"array","items":{"type":"string"}}}}}}}`

// ask has a model plan the searches. external is true when the model is not Claude: it gets the path
// of a C2 file only.
func (p *Planner) ask(ctx context.Context, model Claude, external bool, files []File, task string, limit int) ([]api.Lens, error) {
	if len(files) > maxFiles {
		scores, err := p.similar(ctx, files, task)
		if err != nil {
			return nil, fmt.Errorf("%d source files are more than a plan can read (%d), and choosing them failed: %w", len(files), maxFiles, err)
		}

		files = best(files, scores, maxFiles)
	}

	rows := make([]string, len(files))
	for i, f := range files {
		rows[i] = f.row(external)
	}

	text := strings.NewReplacer("{{TASK}}", task, "{{MAX_LENSES}}", strconv.Itoa(limit), "{{FILES}}", strings.Join(rows, "\n")).Replace(prompt)

	raw, err := model.Structured(ctx, "You plan code searches. Answer with JSON only.", text, []byte(schema))
	if err != nil {
		return nil, err
	}

	return parse(raw, files, limit)
}

// parse checks the plan of a model: unknown kinds, outlines of files that do not exist, empty
// targets and repetitions are dropped.
func parse(raw []byte, files []File, limit int) ([]api.Lens, error) {
	var body struct {
		Lenses []struct {
			Kind   api.Kind `json:"kind"`
			Target string   `json:"target"`
			Scope  []string `json:"scope"`
		} `json:"lenses"`
	}

	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, errors.New("the plan is not the expected JSON")
	}

	var out []api.Lens

	seen := map[string]bool{}

	for _, l := range body.Lenses {
		target := strings.TrimSpace(l.Target)
		id := string(l.Kind) + " " + target

		if target == "" || len(target) > api.MaxQueryLength || seen[id] || len(out) == limit {
			continue
		}

		lens := api.Lens{ID: "l" + strconv.Itoa(len(out)+1), Kind: l.Kind, Query: target, Scope: l.Scope}

		switch l.Kind {
		case api.KindOutline:
			if !slices.ContainsFunc(files, func(f File) bool { return f.Path == target }) {
				continue
			}

			lens = outline(len(out)+1, target)
		case api.KindSymbol:
			lens.Symbol = target
		case api.KindText:
		default:
			continue
		}

		seen[id] = true

		out = append(out, lens)
	}

	if len(out) == 0 {
		return nil, errors.New("the plan holds no usable lens")
	}

	return out, nil
}

func outline(n int, file string) api.Lens {
	return api.Lens{ID: "l" + strconv.Itoa(n), Kind: api.KindOutline, Query: "structure of " + file, At: &api.Pos{Path: file, Line: 1}}
}

// local outlines the files that rank best for the task: by the similarity of their map line, by the
// decision model's opinion on the most similar ones, and by the words of the task in their text.
// Without the decision model the other two rankings decide.
func (p *Planner) local(ctx context.Context, files []File, task string, limit int) ([]api.Lens, error) {
	files = slices.DeleteFunc(files, func(f File) bool { return !outlined(f.Path) })
	if len(files) == 0 {
		return nil, errors.New("the repository tracks no file an outline can show")
	}

	similarity, err := p.similar(ctx, files, task)
	if err != nil {
		return nil, err
	}

	all := files
	files = best(all, similarity, judged)
	total := make([]float64, len(files))

	// files is ordered by similarity now, so the index is the place.
	for i := range files {
		total[i] = 1 / float64(rankOffset+i+1)
	}

	if opinions, err := p.opinions(ctx, files, task); err != nil {
		log.Printf("plan: ranking without the opinion of the decision model: it failed")
	} else {
		for place, i := range order(opinions) {
			total[i] += 1 / float64(rankOffset+place+1)
		}
	}

	files, total = addLexical(files, total, all, task)

	var out []api.Lens
	for i, f := range best(files, total, min(picked, limit)) {
		out = append(out, outline(i+1, f.Path))
	}

	return out, nil
}

// addLexical adds the places of the lexical ranking of all files to the totals of the candidates. A
// file it finds that is no candidate yet becomes one.
func addLexical(files []File, total []float64, all []File, task string) ([]File, []float64) {
	scores := lexical(all, task)

	for place, i := range order(scores)[:min(judged, len(all))] {
		if scores[i] <= 0 {
			break
		}

		at := slices.IndexFunc(files, func(f File) bool { return f.Path == all[i].Path })
		if at < 0 {
			at = len(files)
			files, total = append(files, all[i]), append(total, 0)
		}

		total[at] += 1 / float64(rankOffset+place+1)
	}

	return files, total
}

// similar scores every file by the cosine similarity of its map line to the task.
func (p *Planner) similar(ctx context.Context, files []File, task string) ([]float64, error) {
	texts := []string{"search_query: " + task}
	for _, f := range files {
		texts = append(texts, "search_document: "+f.row(p.EmbedRemote))
	}

	vectors, err := p.Embed.Embed(ctx, texts)
	if err != nil {
		return nil, err
	}

	if len(vectors) != len(texts) {
		return nil, errors.New("the embedding endpoint answered another number of texts")
	}

	out := make([]float64, len(files))
	for i := range files {
		out[i] = cosine(vectors[0], vectors[i+1])
	}

	return out, nil
}

// opinions asks the decision model per file whether it implements what the task is about.
func (p *Planner) opinions(ctx context.Context, files []File, task string) ([]float64, error) {
	out := make([]float64, 0, len(files))

	for part := range slices.Chunk(files, perQuestion) {
		var state strings.Builder

		state.WriteString("Task: " + task + "\n\nFiles of the repository (path | what it is | names it declares):\n")

		qs := make(map[string]d1.Question, len(part))

		for i, f := range part {
			fmt.Fprintf(&state, "f%d: %s\n", i, f.row(p.DecideRemote))

			qs["q"+strconv.Itoa(i)] = d1.Question{Type: "noul", Instructions: fmt.Sprintf("Does file f%d implement the behavior the task is about?", i)}
		}

		_, answers, err := p.Decide.Ask(ctx, state.String(), qs)
		if err != nil {
			return nil, err
		}

		for i := range part {
			a := answers["q"+strconv.Itoa(i)]
			if a.Noul == nil {
				return nil, errors.New("the decision model left out a file")
			}

			out = append(out, *a.Noul)
		}
	}

	return out, nil
}

// order returns the indexes of scores, best first; ties keep their order.
func order(scores []float64) []int {
	out := make([]int, len(scores))
	for i := range out {
		out[i] = i
	}

	slices.SortStableFunc(out, func(a, b int) int {
		switch {
		case scores[a] > scores[b]:
			return -1
		case scores[a] < scores[b]:
			return 1
		}

		return 0
	})

	return out
}

// best returns the n files with the highest scores, best first.
func best(files []File, scores []float64, n int) []File {
	out := make([]File, 0, n)
	for _, i := range order(scores)[:min(n, len(files))] {
		out = append(out, files[i])
	}

	return out
}

func cosine(a, b []float64) float64 {
	var dot, na, nb float64

	for i := range min(len(a), len(b)) {
		dot += a[i] * b[i]
		na += a[i] * a[i]
		nb += b[i] * b[i]
	}

	if na == 0 || nb == 0 {
		return 0
	}

	return dot / math.Sqrt(na*nb)
}
