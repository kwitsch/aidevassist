package gates

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/backend/d1"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/delegate"
)

const (
	validGate  = "name = \"x\"\ndescription = \"d\"\ntool = \"gate\"\nquestion = \"ok?\"\n"
	validRank  = "name = \"x\"\ndescription = \"d\"\ntool = \"rank\"\ncriterion = \"fits {context}\"\n"
	validJudge = "name = \"x\"\ndescription = \"d\"\ntool = \"judge\"\ncriterion = \"clarity\"\nrubric = [\"lo\", \"hi\"]\n"

	gateList  = "entries for gate: answer-complete, commit-message-matches-diff, question-is-about-the-program"
	rankList  = "entries for rank: relevance-to-task"
	judgeList = "entries for judge: summary-faithfulness"
)

var usual = delegate.Thresholds{Accept: 0.85, Reject: 0.35}

// fakeDecider answers every question with answer and records what was asked.
type fakeDecider struct {
	answer d1.Answer

	calls int
	state string
	qs    map[string]d1.Question
}

func (f *fakeDecider) Ask(_ context.Context, state string, qs map[string]d1.Question) (string, map[string]d1.Answer, error) {
	f.calls++
	f.state, f.qs = state, qs

	answers := make(map[string]d1.Answer, len(qs))
	for id := range qs {
		answers[id] = f.answer
	}

	return "m", answers, nil
}

//go:fix inline
func ptr[T any](v T) *T { return new(v) }

func noul(p float64) *fakeDecider {
	return &fakeDecider{answer: d1.Answer{Type: "noul", Noul: new(p)}}
}

func score(s float64) *fakeDecider {
	return &fakeDecider{answer: d1.Answer{Type: "score", Score: new(s), Confidence: new(0.5)}}
}

// loadOne loads a catalog that holds only the file x.toml.
func loadOne(content string) ([]Entry, error) {
	return load(fstest.MapFS{"catalog/x.toml": {Data: []byte(content)}})
}

func rubricOf(n int) string {
	levels := make([]string, n)
	for i := range levels {
		levels[i] = strconv.Quote("level " + strconv.Itoa(i))
	}

	return "rubric = [" + strings.Join(levels, ", ") + "]"
}

func entry(t *testing.T, name string) Entry {
	t.Helper()

	for _, e := range All() {
		if e.Name == name {
			return e
		}
	}

	t.Fatalf("no entry %s", name)

	return Entry{}
}

func TestShippedCatalog(t *testing.T) {
	want := []Entry{
		{Name: "answer-complete", Tool: "gate", Question: "Does the answer give everything that was asked for?"},
		{Name: "commit-message-matches-diff", Tool: "gate", Question: "Is the commit message about the same change as the diff?"},
		{Name: "question-is-about-the-program", Tool: "gate", Question: "Is this a technical question about a program?"},
		{Name: "relevance-to-task", Tool: "rank", Criterion: "relevance to this task: {context}"},
		{Name: "summary-faithfulness", Tool: "judge", Criterion: "How faithful is the summary to the source text?", Rubric: []string{
			"the summary contradicts the source",
			"the summary adds a claim that the source does not make",
			"every claim of the summary is in the source",
		}},
	}

	got := All()
	if len(got) != len(want) {
		t.Fatalf("%d entries, want %d", len(got), len(want))
	}

	for i, e := range got {
		if e.Description == "" {
			t.Errorf("%s has no description", e.Name)
		}

		raw, err := os.ReadFile("catalog/" + want[i].Name + ".toml")
		if err != nil {
			t.Fatal(err)
		}

		sum := sha256.Sum256(raw)
		if e.Hash != hex.EncodeToString(sum[:])[:12] {
			t.Errorf("%s: hash %q is not the start of the file's SHA-256", e.Name, e.Hash)
		}

		e.Description, e.Hash = "", ""
		if !reflect.DeepEqual(e, want[i]) {
			t.Errorf("entry %d = %+v\nwant %+v", i, e, want[i])
		}
	}
}

// The mechanical part of the question rules in docs/llm-endpoints.md: short, one property per question.
func TestShippedWording(t *testing.T) {
	joined := regexp.MustCompile(`(?i)\b(and|or)\b`)

	for _, e := range All() {
		for _, s := range append([]string{e.Question, e.Criterion}, e.Rubric...) {
			if len(s) > 200 || joined.MatchString(s) {
				t.Errorf("%s: %q has more than 200 bytes, or holds \"and\" or \"or\"", e.Name, s)
			}
		}
	}
}

func TestLoadAcceptsTheLimits(t *testing.T) {
	cases := map[string]string{
		"gate":                       validGate,
		"rank":                       validRank,
		"judge":                      validJudge,
		"description at the limit":   strings.Replace(validGate, `"d"`, strconv.Quote(strings.Repeat("d", 120)), 1),
		"two levels":                 strings.Replace(validJudge, `rubric = ["lo", "hi"]`, rubricOf(2), 1),
		"ten levels":                 strings.Replace(validJudge, `rubric = ["lo", "hi"]`, rubricOf(10), 1),
		"thresholds at the defaults": validGate + "accept = 0.85\nreject = 0.35\n",
		"strictest thresholds":       validGate + "accept = 1\nreject = 0\n",
	}

	for name, content := range cases {
		if es, err := loadOne(content); err != nil || len(es) != 1 || es[0].Name != "x" || len(es[0].Hash) != 12 {
			t.Errorf("%s: %+v, %v; want one entry", name, es, err)
		}
	}
}

func TestLoadRejectsBadEntries(t *testing.T) {
	cases := map[string]struct{ content, want string }{
		"no TOML":                  {"name =", "x.toml"},
		"unknown key":              {validGate + "version = 1\n", "unknown key version"},
		"hash in the file":         {validGate + "hash = \"abc\"\n", "unknown key hash"},
		"other name":               {strings.Replace(validGate, `"x"`, `"y"`, 1), "must equal the file name"},
		"no name":                  {strings.Replace(validGate, "name = \"x\"\n", "", 1), "must equal the file name"},
		"unknown tool":             {strings.Replace(validGate, `"gate"`, `"decide"`, 1), "tool must be"},
		"no tool":                  {strings.Replace(validGate, "tool = \"gate\"\n", "", 1), "tool must be"},
		"no description":           {strings.Replace(validGate, "description = \"d\"\n", "", 1), "description must not be blank"},
		"two-line description":     {strings.Replace(validGate, `"d"`, `"d\ne"`, 1), "description must be one line"},
		"description too long":     {strings.Replace(validGate, `"d"`, strconv.Quote(strings.Repeat("d", 121)), 1), "description is longer than 120 bytes"},
		"gate without question":    {strings.Replace(validGate, "question = \"ok?\"\n", "", 1), "question must not be blank"},
		"blank question":           {strings.Replace(validGate, `"ok?"`, `" "`, 1), "question must not be blank"},
		"two-line question":        {strings.Replace(validGate, `"ok?"`, `"a\nb"`, 1), "question must be one line"},
		"gate with criterion":      {validGate + "criterion = \"c\"\n", "a gate entry takes no"},
		"gate with rubric":         {validGate + "rubric = [\"lo\", \"hi\"]\n", "a gate entry takes no"},
		"rank without criterion":   {strings.Replace(validRank, "criterion = \"fits {context}\"\n", "", 1), "criterion must not be blank"},
		"rank without context":     {strings.Replace(validRank, " {context}", "", 1), "exactly once"},
		"rank with two contexts":   {strings.Replace(validRank, "{context}", "{context} {context}", 1), "exactly once"},
		"two-line criterion":       {strings.Replace(validRank, "fits ", `fits\n`, 1), "criterion must be one line"},
		"rank with question":       {validRank + "question = \"q\"\n", "a rank entry takes no"},
		"rank with rubric":         {validRank + "rubric = [\"lo\", \"hi\"]\n", "a rank entry takes no"},
		"rank with threshold":      {validRank + "accept = 0.9\n", "a rank entry takes no"},
		"judge without criterion":  {strings.Replace(validJudge, "criterion = \"clarity\"\n", "", 1), "criterion must not be blank"},
		"judge with context":       {strings.Replace(validJudge, "clarity", "clarity {context}", 1), "must not hold {context}"},
		"judge with question":      {validJudge + "question = \"q\"\n", "a judge entry takes no"},
		"judge with threshold":     {validJudge + "reject = 0.1\n", "a judge entry takes no"},
		"judge without rubric":     {strings.Replace(validJudge, "rubric = [\"lo\", \"hi\"]\n", "", 1), "rubric must hold 2 to 10 levels"},
		"one level":                {strings.Replace(validJudge, `rubric = ["lo", "hi"]`, rubricOf(1), 1), "rubric must hold 2 to 10 levels"},
		"eleven levels":            {strings.Replace(validJudge, `rubric = ["lo", "hi"]`, rubricOf(11), 1), "rubric must hold 2 to 10 levels"},
		"blank level":              {strings.Replace(validJudge, `"lo"`, `" "`, 1), "rubric[0] must not be blank"},
		"two-line level":           {strings.Replace(validJudge, `"hi"`, `"h\ri"`, 1), "rubric[1] must be one line"},
		"accept above one":         {validGate + "accept = 1.1\n", "accept must lie in 0.85 to 1"},
		"accept below the default": {validGate + "accept = 0.84\n", "accept must lie in 0.85 to 1"},
		"accept not a number":      {validGate + "accept = nan\n", "accept must lie in 0.85 to 1"},
		"reject below zero":        {validGate + "reject = -0.1\n", "reject must lie in 0 to 0.35"},
		"reject above the default": {validGate + "reject = 0.36\n", "reject must lie in 0 to 0.35"},
		"reject not a number":      {validGate + "reject = nan\n", "reject must lie in 0 to 0.35"},
	}

	for name, c := range cases {
		if es, err := loadOne(c.content); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %+v, err %v; want an error with %q", name, es, err, c.want)
		}
	}

	for _, name := range []string{"Bad", "a_b", "a--b", "-a", "a-"} {
		content := strings.Replace(validGate, `"x"`, strconv.Quote(name), 1)
		if _, err := load(fstest.MapFS{"catalog/" + name + ".toml": {Data: []byte(content)}}); err == nil || !strings.Contains(err.Error(), "name must match") {
			t.Errorf("name %q: err = %v, want a refusal", name, err)
		}
	}
}

func TestLoadSortsByName(t *testing.T) {
	named := func(name string) *fstest.MapFile {
		return &fstest.MapFile{Data: []byte(strings.Replace(validGate, `"x"`, strconv.Quote(name), 1))}
	}

	es, err := load(fstest.MapFS{"catalog/a.toml": named("a"), "catalog/a-b.toml": named("a-b"), "catalog/b.toml": named("b")})
	if err != nil || len(es) != 3 || es[0].Name != "a" || es[1].Name != "a-b" || es[2].Name != "b" {
		t.Errorf("entries = %+v, %v; want a, a-b, b", es, err)
	}
}

func TestNotes(t *testing.T) {
	notes := Notes()

	describe := func(name string) string { return name + " (" + entry(t, name).Description + ")" }

	const short = ". Keep the text short (a diff of a few hundred lines at most)."

	want := map[string]string{
		"gate":  " Or pass `catalog` instead of `question`: " + describe("answer-complete") + "; " + describe("commit-message-matches-diff") + "; " + describe("question-is-about-the-program") + short,
		"rank":  " Or pass `catalog` instead of `criterion`: " + describe("relevance-to-task") + short,
		"judge": " Or pass `catalog` instead of `criterion` and `rubric`: " + describe("summary-faithfulness") + short,
	}

	if !reflect.DeepEqual(notes, want) {
		t.Errorf("notes = %q\nwant %q", notes, want)
	}
}

func TestGateAsksTheEntry(t *testing.T) {
	e := entry(t, "answer-complete")
	f := noul(0.9)

	out, err := Gate(context.Background(), f, usual, api.GateInput{Catalog: e.Name, Text: "body"})
	if err != nil {
		t.Fatal(err)
	}

	if want := (api.GateOutput{Verdict: api.VerdictAccept, P: 0.9, Model: "m", Catalog: e.Name, CatalogHash: e.Hash}); *out != want {
		t.Errorf("out = %+v, want %+v", *out, want)
	}

	if want := map[string]d1.Question{"q0": {Type: "noul", Instructions: e.Question}}; f.state != "body" || !reflect.DeepEqual(f.qs, want) {
		t.Errorf("state %q, questions %+v", f.state, f.qs)
	}

	// The daemon's stricter thresholds stay in force.
	out, err = Gate(context.Background(), noul(0.9), delegate.Thresholds{Accept: 0.95, Reject: 0.1}, api.GateInput{Catalog: e.Name, Text: "body"})
	if err != nil || out.Verdict != api.VerdictUncertain {
		t.Errorf("strict daemon: %+v, %v; want uncertain", out, err)
	}
}

func TestRankAsksTheEntry(t *testing.T) {
	e := entry(t, "relevance-to-task")
	f := score(2)

	out, err := Rank(context.Background(), f, api.RankInput{Catalog: e.Name, Context: "fix {context} parsing", Items: []string{"a", "b"}})
	if err != nil {
		t.Fatal(err)
	}

	if out.Catalog != e.Name || out.CatalogHash != e.Hash || out.Levels != 5 || len(out.Items) != 2 {
		t.Errorf("out = %+v", *out)
	}

	if want := "Criterion: relevance to this task: fix {context} parsing\n\nItems:\ni0: a\ni1: b\n"; f.state != want {
		t.Errorf("state = %q, want %q", f.state, want)
	}
}

func TestJudgeAsksTheEntry(t *testing.T) {
	e := entry(t, "summary-faithfulness")
	f := score(2)

	out, err := Judge(context.Background(), f, api.JudgeInput{Catalog: e.Name, Text: "body"})
	if err != nil {
		t.Fatal(err)
	}

	if want := (api.JudgeOutput{Score: 2, Confidence: 0.5, Level: e.Rubric[2], Model: "m", Catalog: e.Name, CatalogHash: e.Hash}); *out != want {
		t.Errorf("out = %+v, want %+v", *out, want)
	}

	if want := map[string]d1.Question{"q0": {Type: "score", Instructions: e.Criterion, Levels: e.Rubric}}; f.state != "body" || !reflect.DeepEqual(f.qs, want) {
		t.Errorf("state %q, questions %+v", f.state, f.qs)
	}
}

func TestOwnQuestionsNameNoEntry(t *testing.T) {
	g, err := Gate(context.Background(), noul(0.9), usual, api.GateInput{Question: "ok?", Text: "t"})
	if err != nil || *g != (api.GateOutput{Verdict: api.VerdictAccept, P: 0.9, Model: "m"}) {
		t.Errorf("gate = %+v, %v", g, err)
	}

	r, err := Rank(context.Background(), score(1), api.RankInput{Criterion: "c", Items: []string{"a"}, Levels: []string{"lo", "hi"}})
	if err != nil || r.Catalog != "" || r.CatalogHash != "" || r.Levels != 2 {
		t.Errorf("rank = %+v, %v", r, err)
	}

	j, err := Judge(context.Background(), score(1), api.JudgeInput{Text: "t", Criterion: "c", Rubric: []string{"lo", "hi"}})
	if err != nil || *j != (api.JudgeOutput{Score: 1, Confidence: 0.5, Level: "hi", Model: "m"}) {
		t.Errorf("judge = %+v, %v", j, err)
	}
}

func TestInputErrors(t *testing.T) {
	gate := func(in api.GateInput) func(delegate.Decider) error {
		return func(d delegate.Decider) error {
			_, err := Gate(context.Background(), d, usual, in)

			return err
		}
	}
	rank := func(in api.RankInput) func(delegate.Decider) error {
		return func(d delegate.Decider) error {
			_, err := Rank(context.Background(), d, in)

			return err
		}
	}
	judge := func(in api.JudgeInput) func(delegate.Decider) error {
		return func(d delegate.Decider) error {
			_, err := Judge(context.Background(), d, in)

			return err
		}
	}

	const (
		answer   = "answer-complete"
		relevant = "relevance-to-task"
		faithful = "summary-faithfulness"
	)

	items := []string{"a"}

	cases := map[string]struct {
		call func(delegate.Decider) error
		want string
	}{
		"gate: unknown name":              {gate(api.GateInput{Catalog: "nope", Text: "t"}), "unknown catalog entry; " + gateList},
		"gate: name of another tool":      {gate(api.GateInput{Catalog: relevant, Text: "t"}), "unknown catalog entry; " + gateList},
		"gate: unknown name and question": {gate(api.GateInput{Catalog: "nope", Question: "q", Text: "t"}), "unknown catalog entry; " + gateList},
		"gate: both":                      {gate(api.GateInput{Catalog: answer, Question: "q", Text: "t"}), "catalog replaces question, set only one; " + gateList},
		"gate: blank question counts":     {gate(api.GateInput{Catalog: answer, Question: " ", Text: "t"}), "catalog replaces question, set only one; " + gateList},
		"gate: blank text":                {gate(api.GateInput{Catalog: answer, Text: " "}), "text must not be blank"},
		"gate: neither":                   {gate(api.GateInput{Text: "t"}), "question must not be blank"},
		"rank: unknown name":              {rank(api.RankInput{Catalog: answer, Items: items}), "unknown catalog entry; " + rankList},
		"rank: criterion":                 {rank(api.RankInput{Catalog: relevant, Criterion: "c", Items: items}), "catalog replaces criterion and levels, set only one; " + rankList},
		"rank: levels":                    {rank(api.RankInput{Catalog: relevant, Levels: []string{"lo", "hi"}, Context: "c", Items: items}), "catalog replaces criterion and levels, set only one; " + rankList},
		"rank: no context":                {rank(api.RankInput{Catalog: relevant, Items: items}), "context must not be blank with a catalog entry"},
		"rank: blank context":             {rank(api.RankInput{Catalog: relevant, Context: " ", Items: items}), "context must not be blank with a catalog entry"},
		"rank: context with a line feed":  {rank(api.RankInput{Catalog: relevant, Context: "a\ni0: b", Items: items}), "context must not contain line breaks"},
		"rank: context with a return":     {rank(api.RankInput{Catalog: relevant, Context: "a\rb", Items: items}), "context must not contain line breaks"},
		"rank: context too long":          {rank(api.RankInput{Catalog: relevant, Context: strings.Repeat("c", 1977), Items: items}), "context is longer than 1976 bytes"},
		"rank: context without catalog":   {rank(api.RankInput{Criterion: "c", Context: "c", Items: items}), "context needs a catalog entry"},
		"rank: neither":                   {rank(api.RankInput{Items: items}), "criterion must not be blank"},
		"judge: unknown name":             {judge(api.JudgeInput{Catalog: "nope", Text: "t"}), "unknown catalog entry; " + judgeList},
		"judge: criterion":                {judge(api.JudgeInput{Catalog: faithful, Criterion: "c", Text: "t"}), "catalog replaces criterion and rubric, set only one; " + judgeList},
		"judge: rubric":                   {judge(api.JudgeInput{Catalog: faithful, Rubric: []string{"lo", "hi"}, Text: "t"}), "catalog replaces criterion and rubric, set only one; " + judgeList},
		"judge: neither":                  {judge(api.JudgeInput{Text: "t"}), "criterion must not be blank"},
	}

	for name, c := range cases {
		f := noul(0.9)
		err := c.call(f)

		var inErr *delegate.InputError
		if !errors.As(err, &inErr) || inErr.Msg != c.want || f.calls != 0 {
			t.Errorf("%s: err %v after %d calls, want the InputError %q without a call", name, err, f.calls, c.want)
		}
	}
}

func TestRankContextAtTheLimit(t *testing.T) {
	f := score(1)

	if _, err := Rank(context.Background(), f, api.RankInput{Catalog: "relevance-to-task", Context: strings.Repeat("c", 1976), Items: []string{"a"}}); err != nil || f.calls != 1 {
		t.Errorf("err %v, %d calls; want the context accepted", err, f.calls)
	}
}

func TestTightenOnlyTightens(t *testing.T) {
	cases := map[string]struct {
		entry  Entry
		daemon delegate.Thresholds
		want   delegate.Thresholds
	}{
		"no thresholds":   {Entry{}, delegate.Thresholds{Accept: 0.7, Reject: 0.4}, delegate.Thresholds{Accept: 0.7, Reject: 0.4}},
		"looser daemon":   {Entry{Accept: new(0.9), Reject: new(0.2)}, usual, delegate.Thresholds{Accept: 0.9, Reject: 0.2}},
		"stricter daemon": {Entry{Accept: new(0.9), Reject: new(0.2)}, delegate.Thresholds{Accept: 0.95, Reject: 0.1}, delegate.Thresholds{Accept: 0.95, Reject: 0.1}},
		"accept only":     {Entry{Accept: new(0.9)}, usual, delegate.Thresholds{Accept: 0.9, Reject: 0.35}},
		"reject only":     {Entry{Reject: new(0.2)}, usual, delegate.Thresholds{Accept: 0.85, Reject: 0.2}},
	}

	for name, c := range cases {
		if got := c.entry.tighten(c.daemon); got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}

// A caller that reorders its list must not change the catalog.
func TestAllReturnsItsOwnList(t *testing.T) {
	slices.Reverse(All())

	if got := All()[0].Name; got != "answer-complete" {
		t.Errorf("first entry = %s after a caller reversed its list", got)
	}
}
