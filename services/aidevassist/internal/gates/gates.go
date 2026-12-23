// Package gates holds the gate catalog: named, tested questions for the tools gate, rank and judge.
// The entries are embedded in the binary, so neither a project file nor the configuration can add or
// change one. Gate, Rank and Judge put an entry's texts into the input and leave the asking to
// package delegate.
package gates

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/BurntSushi/toml"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/config"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/delegate"
)

// The tools an entry can belong to.
const (
	toolGate  = "gate"
	toolRank  = "rank"
	toolJudge = "judge"
)

const (
	// maxDescription bounds a description, in bytes: it is part of every session's tool list.
	maxDescription = 120
	// hashDigits is how much of the file's SHA-256 names a version of an entry.
	hashDigits = 12
	// contextMark is where the criterion of a rank entry takes the caller's context.
	contextMark = "{context}"
)

//go:embed catalog/*.toml
var files embed.FS

var namePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// replaced names the caller's fields that an entry of a tool replaces, as error messages say it.
var replaced = map[string]string{
	toolGate:  "question",
	toolRank:  "criterion and levels",
	toolJudge: "criterion and rubric",
}

// Entry is one named question of the catalog.
type Entry struct {
	Name        string   `toml:"name" json:"name"`
	Description string   `toml:"description" json:"description"`
	Tool        string   `toml:"tool" json:"tool"`
	Question    string   `toml:"question" json:"question,omitempty"`
	Criterion   string   `toml:"criterion" json:"criterion,omitempty"`
	Rubric      []string `toml:"rubric" json:"rubric,omitempty"`
	Accept      *float64 `toml:"accept" json:"accept,omitempty"`
	Reject      *float64 `toml:"reject" json:"reject,omitempty"`
	Hash        string   `toml:"-" json:"hash"`
}

// shipped loads the embedded catalog once. The files cannot change after the build and a unit test
// loads them, so a released binary never panics here.
var shipped = sync.OnceValue(func() []Entry {
	entries, err := load(files)
	if err != nil {
		panic(fmt.Sprintf("gate catalog: %v", err))
	}

	return entries
})

// All returns the shipped entries by name.
func All() []Entry { return slices.Clone(shipped()) }

// Notes returns, per tool, the sentence about its entries for the MCP tool description.
func Notes() map[string]string {
	fields := map[string]string{toolGate: "`question`", toolRank: "`criterion`", toolJudge: "`criterion` and `rubric`"}
	listed := map[string][]string{}

	for _, e := range shipped() {
		listed[e.Tool] = append(listed[e.Tool], fmt.Sprintf("%s (%s)", e.Name, e.Description))
	}

	notes := make(map[string]string, len(listed))
	for tool, entries := range listed {
		notes[tool] = fmt.Sprintf(" Or pass `catalog` instead of %s: %s. Keep the text short (a diff of a few hundred lines at most).",
			fields[tool], strings.Join(entries, "; "))
	}

	return notes
}

// Gate is delegate.Gate with in.Catalog resolved. An entry can only tighten t.
func Gate(ctx context.Context, d delegate.Decider, t delegate.Thresholds, in api.GateInput) (*api.GateOutput, error) {
	if in.Catalog == "" {
		return delegate.Gate(ctx, d, t, in)
	}

	e, err := find(toolGate, in.Catalog, in.Question != "")
	if err != nil {
		return nil, err
	}

	in.Question = e.Question

	out, err := delegate.Gate(ctx, d, e.tighten(t), in)
	if err != nil {
		return nil, err
	}

	out.Catalog, out.CatalogHash = e.Name, e.Hash

	return out, nil
}

// Rank is delegate.Rank with in.Catalog resolved; in.Context goes into the entry's criterion.
func Rank(ctx context.Context, d delegate.Decider, in api.RankInput) (*api.RankOutput, error) {
	if in.Catalog == "" {
		if in.Context != "" {
			return nil, invalid("context needs a catalog entry")
		}

		return delegate.Rank(ctx, d, in)
	}

	e, err := find(toolRank, in.Catalog, in.Criterion != "" || len(in.Levels) > 0)
	if err != nil {
		return nil, err
	}

	if err := e.checkContext(in.Context); err != nil {
		return nil, err
	}

	in.Criterion = strings.Replace(e.Criterion, contextMark, in.Context, 1)

	out, err := delegate.Rank(ctx, d, in)
	if err != nil {
		return nil, err
	}

	out.Catalog, out.CatalogHash = e.Name, e.Hash

	return out, nil
}

// Judge is delegate.Judge with in.Catalog resolved.
func Judge(ctx context.Context, d delegate.Decider, in api.JudgeInput) (*api.JudgeOutput, error) {
	if in.Catalog == "" {
		return delegate.Judge(ctx, d, in)
	}

	e, err := find(toolJudge, in.Catalog, in.Criterion != "" || len(in.Rubric) > 0)
	if err != nil {
		return nil, err
	}

	in.Criterion, in.Rubric = e.Criterion, e.Rubric

	out, err := delegate.Judge(ctx, d, in)
	if err != nil {
		return nil, err
	}

	out.Catalog, out.CatalogHash = e.Name, e.Hash

	return out, nil
}

func invalid(format string, args ...any) error {
	return &delegate.InputError{Msg: fmt.Sprintf(format, args...)}
}

// find returns the entry name of tool. own says that the caller also set its own question. The
// errors list the tool's entries and leave out the unknown name, which may be as long as the body.
func find(tool, name string, own bool) (Entry, error) {
	var (
		found Entry
		names []string
	)

	for _, e := range shipped() {
		if e.Tool != tool {
			continue
		}

		names = append(names, e.Name)

		if e.Name == name {
			found = e
		}
	}

	list := fmt.Sprintf("entries for %s: %s", tool, strings.Join(names, ", "))

	switch {
	case found.Name == "":
		return Entry{}, invalid("unknown catalog entry; %s", list)
	case own:
		return Entry{}, invalid("catalog replaces %s, set only one; %s", replaced[tool], list)
	}

	return found, nil
}

// checkContext checks the caller's context before it goes into the criterion, so that an error names
// the field the caller set. A line break could forge item lines of the state.
func (e Entry) checkContext(s string) error {
	if strings.TrimSpace(s) == "" {
		return invalid("context must not be blank with a catalog entry")
	}

	if strings.ContainsAny(s, "\r\n") {
		return invalid("context must not contain line breaks")
	}

	if n := api.MaxInstructionLength - len(e.Criterion) + len(contextMark); len(s) > n {
		return invalid("context is longer than %d bytes", n)
	}

	return nil
}

// tighten merges the entry's thresholds into the daemon's: the result is never looser than t.
func (e Entry) tighten(t delegate.Thresholds) delegate.Thresholds {
	if e.Accept != nil {
		t.Accept = max(t.Accept, *e.Accept)
	}

	if e.Reject != nil {
		t.Reject = min(t.Reject, *e.Reject)
	}

	return t
}

// load reads and checks catalog/*.toml and returns the entries by name.
func load(fsys fs.FS) ([]Entry, error) {
	paths, err := fs.Glob(fsys, "catalog/*.toml")
	if err != nil {
		return nil, err
	}

	entries := make([]Entry, 0, len(paths))

	for _, p := range paths {
		e, err := read(fsys, p)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}

		entries = append(entries, e)
	}

	slices.SortFunc(entries, func(a, b Entry) int { return strings.Compare(a.Name, b.Name) })

	return entries, nil
}

func read(fsys fs.FS, p string) (Entry, error) {
	var e Entry

	data, err := fs.ReadFile(fsys, p)
	if err != nil {
		return e, err
	}

	meta, err := toml.Decode(string(data), &e)
	if err != nil {
		return e, err
	}

	if unknown := meta.Undecoded(); len(unknown) > 0 {
		return e, fmt.Errorf("unknown key %s", unknown[0])
	}

	if e.Name != strings.TrimSuffix(path.Base(p), ".toml") {
		return e, fmt.Errorf("name %q must equal the file name", e.Name)
	}

	if err := e.check(); err != nil {
		return e, err
	}

	sum := sha256.Sum256(data)
	e.Hash = hex.EncodeToString(sum[:])[:hashDigits]

	return e, nil
}

// check applies the structural rules of an entry. The rules for good wording are a unit test.
func (e Entry) check() error {
	if !namePattern.MatchString(e.Name) {
		return fmt.Errorf("name must match %s", namePattern)
	}

	if err := oneLine("description", e.Description); err != nil {
		return err
	}

	if len(e.Description) > maxDescription {
		return fmt.Errorf("description is longer than %d bytes", maxDescription)
	}

	switch e.Tool {
	case toolGate:
		return e.checkGate()
	case toolRank:
		return e.checkRank()
	case toolJudge:
		return e.checkJudge()
	default:
		return errors.New("tool must be gate, rank or judge")
	}
}

func (e Entry) checkGate() error {
	if e.Criterion != "" || e.Rubric != nil {
		return errors.New("a gate entry takes no criterion or rubric")
	}

	if err := oneLine("question", e.Question); err != nil {
		return err
	}

	if lo := defaultOf("gates.accept"); e.Accept != nil && !within(*e.Accept, lo, 1) {
		return fmt.Errorf("accept must lie in %g to 1", lo)
	}

	if hi := defaultOf("gates.reject"); e.Reject != nil && !within(*e.Reject, 0, hi) {
		return fmt.Errorf("reject must lie in 0 to %g", hi)
	}

	return nil
}

func (e Entry) checkRank() error {
	if e.Question != "" || e.Rubric != nil || e.Accept != nil || e.Reject != nil {
		return errors.New("a rank entry takes no question, rubric, accept or reject")
	}

	if err := oneLine("criterion", e.Criterion); err != nil {
		return err
	}

	if strings.Count(e.Criterion, contextMark) != 1 {
		return fmt.Errorf("the criterion of a rank entry must hold %s exactly once", contextMark)
	}

	return nil
}

func (e Entry) checkJudge() error {
	if e.Question != "" || e.Accept != nil || e.Reject != nil {
		return errors.New("a judge entry takes no question, accept or reject")
	}

	if err := oneLine("criterion", e.Criterion); err != nil {
		return err
	}

	if strings.Contains(e.Criterion, contextMark) {
		return fmt.Errorf("the criterion of a judge entry must not hold %s", contextMark)
	}

	if n := len(e.Rubric); n < api.MinScoreLevels || n > api.MaxScoreLevels {
		return fmt.Errorf("rubric must hold %d to %d levels", api.MinScoreLevels, api.MaxScoreLevels)
	}

	for i, level := range e.Rubric {
		if err := oneLine(fmt.Sprintf("rubric[%d]", i), level); err != nil {
			return err
		}
	}

	return nil
}

func oneLine(field, s string) error {
	if strings.TrimSpace(s) == "" {
		return fmt.Errorf("%s must not be blank", field)
	}

	if strings.ContainsAny(s, "\r\n") {
		return fmt.Errorf("%s must be one line", field)
	}

	return nil
}

// within is false for NaN.
func within(v, lo, hi float64) bool { return v >= lo && v <= hi }

// defaultOf returns the default of a number key of the daemon configuration.
func defaultOf(name string) float64 {
	key, _ := config.Lookup(name)
	v, _ := key.Default.(float64)

	return v
}
