package api

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestKindValid(t *testing.T) {
	for _, k := range Kinds() {
		if !k.Valid() {
			t.Errorf("%q from Kinds() is not valid", k)
		}
	}

	for _, k := range []Kind{"", "bogus", "TEXT", "text "} {
		if k.Valid() {
			t.Errorf("%q is valid, want invalid", k)
		}
	}

	if len(Kinds()) != 11 {
		t.Errorf("Kinds() has %d entries, want 11 (ten kinds and auto)", len(Kinds()))
	}
}

func TestBuildReportsTheProtocol(t *testing.T) {
	b := Build()
	if b.Protocol != Protocol || b.Version != Version || b.Commit != Commit || b.Date != Date {
		t.Errorf("Build() = %+v", b)
	}
}

func TestEffectiveConfigEntry(t *testing.T) {
	c := EffectiveConfig{Entries: []ConfigEntry{{Key: "a", Source: "default"}, {Key: "b", Source: "project"}}}

	if e, ok := c.Entry("b"); !ok || e.Source != "project" {
		t.Errorf("Entry(b) = %+v, %v", e, ok)
	}

	if _, ok := c.Entry("missing"); ok {
		t.Error("Entry(missing) found something")
	}
}

func TestScopeOmitsEmptyOptionalFields(t *testing.T) {
	data, err := json.Marshal(Scope{ProjectDir: "/p"})
	if err != nil {
		t.Fatal(err)
	}

	if got := string(data); got != `{"projectDir":"/p"}` {
		t.Errorf("scope JSON = %s", got)
	}
}

func TestLensStatusAndKindWireNames(t *testing.T) {
	data, err := json.Marshal(LensResult{ID: "x", Kind: KindCallers, Status: LensPartial})
	if err != nil {
		t.Fatal(err)
	}

	if s := string(data); !strings.Contains(s, `"kind":"callers"`) || !strings.Contains(s, `"status":"partial"`) {
		t.Errorf("lens result JSON = %s", s)
	}
}

// wireCase is a value and its JSON.
type wireCase struct {
	v    any
	want string
}

// checkWire checks that every value marshals to exactly its JSON.
func checkWire(t *testing.T, cases map[string]wireCase) {
	t.Helper()

	for name, c := range cases {
		data, err := json.Marshal(c.v)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}

		if string(data) != c.want {
			t.Errorf("%s JSON = %s\nwant %s", name, data, c.want)
		}
	}
}

func TestDelegateWireNames(t *testing.T) {
	half := 0.5
	choice := "a"

	cases := map[string]wireCase{
		"request": {
			DelegateRequest[GateInput]{Scope: Scope{ProjectDir: "/p"}, Input: GateInput{Question: "q", Text: "t"}},
			`{"scope":{"projectDir":"/p"},"input":{"question":"q","text":"t"}}`,
		},
		"gate output":            {GateOutput{Verdict: VerdictAccept, P: 0.9, Model: "m"}, `{"verdict":"accept","p":0.9,"model":"m"}`},
		"rank input":             {RankInput{Criterion: "c", Items: []string{"x"}}, `{"criterion":"c","items":["x"]}`},
		"rank input with levels": {RankInput{Criterion: "c", Items: []string{"x"}, Levels: []string{"lo", "hi"}}, `{"criterion":"c","items":["x"],"levels":["lo","hi"]}`},
		"rank output": {
			RankOutput{Items: []RankedItem{{Index: 1, Score: 2.5, Confidence: 0.5}}, Levels: 5, Model: "m"},
			`{"items":[{"index":1,"score":2.5,"confidence":0.5}],"levels":5,"model":"m"}`,
		},
		"judge input":  {JudgeInput{Text: "t", Criterion: "c", Rubric: []string{"lo"}}, `{"text":"t","criterion":"c","rubric":["lo"]}`},
		"judge output": {JudgeOutput{Score: 1, Confidence: 0.5, Level: "mid", Model: "m"}, `{"score":1,"confidence":0.5,"level":"mid","model":"m"}`},
		"size input":   {SizeInput{Task: "t"}, `{"task":"t"}`},
		"size input with all fields": {
			SizeInput{Task: "t", Subsystems: []string{"api: types"}, Scale: ScaleStep},
			`{"task":"t","subsystems":["api: types"],"scale":"step"}`,
		},
		"size output": {
			SizeOutput{Size: "M", P: 0.75, Confident: true, Probabilities: map[string]float64{"S": 0.25, "M": 0.75}, Scale: ScaleTask, Model: "m"},
			`{"size":"M","p":0.75,"confident":true,"probabilities":{"M":0.75,"S":0.25},"scale":"task","model":"m","truncated":false}`,
		},
		"triage input": {
			TriageInput{Base: "main", Findings: []TriageFinding{{Source: "s", File: "a.go", Title: "t"}}},
			`{"base":"main","findings":[{"source":"s","file":"a.go","title":"t"}]}`,
		},
		"triage input with all fields": {
			TriageInput{Root: "/r", Base: "main", Findings: []TriageFinding{{Source: "s", File: "a.go", Line: 3, Title: "t", Detail: "d"}}},
			`{"root":"/r","base":"main","findings":[{"source":"s","file":"a.go","line":3,"title":"t","detail":"d"}]}`,
		},
		"triage output on a detached HEAD": {
			TriageOutput{Git: TriageGit{Clean: true, Head: "abc"}, Findings: []TriagedFinding{{Index: 0, Where: WhereHunk}}},
			`{"git":{"clean":true,"branch":"","head":"abc"},"findings":[{"index":0,"where":"hunk"}]}`,
		},
		"decide input": {
			DecideInput{State: "s", Type: "choice", Instructions: "i", Options: map[string]string{"a": "first"}},
			`{"state":"s","type":"choice","instructions":"i","options":{"a":"first"}}`,
		},
		"decide score input": {
			DecideInput{State: "s", Type: "score", Instructions: "i", Levels: []string{"lo"}},
			`{"state":"s","type":"score","instructions":"i","levels":["lo"]}`,
		},
		"decide noul output": {DecideOutput{Model: "m", Type: "noul", Noul: &half}, `{"model":"m","type":"noul","noul":0.5}`},
		"decide choice output": {
			DecideOutput{Model: "m", Type: "choice", Choice: &choice, Confidence: &half, Probabilities: map[string]float64{"a": 1}},
			`{"model":"m","type":"choice","choice":"a","confidence":0.5,"probabilities":{"a":1}}`,
		},
		"decide score output": {
			DecideOutput{Model: "m", Type: "score", Confidence: &half, Score: &half, Legend: map[string]string{"0": "lo"}},
			`{"model":"m","type":"score","confidence":0.5,"score":0.5,"legend":{"0":"lo"}}`,
		},
	}

	checkWire(t, cases)
}

func TestCatalogWireNames(t *testing.T) {
	cases := map[string]wireCase{
		"gate input":   {GateInput{Text: "t", Catalog: "c"}, `{"text":"t","catalog":"c"}`},
		"rank input":   {RankInput{Items: []string{"x"}, Catalog: "c", Context: "a task"}, `{"items":["x"],"catalog":"c","context":"a task"}`},
		"judge input":  {JudgeInput{Text: "t", Catalog: "c"}, `{"text":"t","catalog":"c"}`},
		"gate output":  {GateOutput{Verdict: VerdictAccept, P: 0.9, Model: "m", Catalog: "c", CatalogHash: "h"}, `{"verdict":"accept","p":0.9,"model":"m","catalog":"c","catalogHash":"h"}`},
		"rank output":  {RankOutput{Items: []RankedItem{}, Levels: 5, Model: "m", Catalog: "c", CatalogHash: "h"}, `{"items":[],"levels":5,"model":"m","catalog":"c","catalogHash":"h"}`},
		"judge output": {JudgeOutput{Score: 1, Confidence: 0.5, Level: "mid", Model: "m", Catalog: "c", CatalogHash: "h"}, `{"score":1,"confidence":0.5,"level":"mid","model":"m","catalog":"c","catalogHash":"h"}`},
	}

	checkWire(t, cases)
}

func TestDelegateConstants(t *testing.T) {
	if CodeUpstream != "upstream" {
		t.Errorf("CodeUpstream = %q", CodeUpstream)
	}

	if VerdictAccept != "accept" || VerdictReject != "reject" || VerdictUncertain != "uncertain" {
		t.Errorf("verdicts = %q %q %q", VerdictAccept, VerdictReject, VerdictUncertain)
	}

	if ScaleTask != "task" || ScaleStep != "step" {
		t.Errorf("scales = %q %q", ScaleTask, ScaleStep)
	}

	got := [...]int{MaxInstructionLength, MaxRankItems, MaxItemLength, MaxRankState, MaxChoiceOptions, MaxScoreLevels, MaxSizeSubsystems, MaxSubsystemLength, MaxSizeState}
	if want := [...]int{2000, 64, 4000, 100000, 255, 10, 8, 300, 8000}; got != want {
		t.Errorf("limits = %v, want %v", got, want)
	}

	if got, want := [...]int{MaxTriageFindings, MaxTriageSource, MaxTriageFile, MaxTriageTitle, MaxTriageDetail}, [...]int{200, 64, 4096, 300, 4000}; got != want {
		t.Errorf("triage limits = %v, want %v", got, want)
	}

	if WhereHunk != "hunk" || WhereNear != "near" || WhereFile != "file" || WhereOutside != "outside" {
		t.Errorf("places = %q %q %q %q", WhereHunk, WhereNear, WhereFile, WhereOutside)
	}

	if Protocol != 1 {
		t.Errorf("Protocol = %d, want 1", Protocol)
	}
}

func TestLoopShapes(t *testing.T) {
	raw, err := json.Marshal(LoopOutput{Backend: "claude_p", Source: "default"})
	if err != nil || string(raw) != `{"backend":"claude_p","source":"default","bytes":0}` {
		t.Errorf("minimal output = %s (%v)", raw, err)
	}

	raw, err = json.Marshal(LoopOutput{Backend: "external", Source: "daemon", Path: "/r/.git/aidevassist/out/summarize-x.md", Model: "m",
		Judge: &LoopJudge{Verdict: VerdictAccept, Follows: 0.9, Refuses: 0.1, Model: "j"}, Bytes: 3})
	if want := `{"backend":"external","source":"daemon","path":"/r/.git/aidevassist/out/summarize-x.md","model":"m","judge":{"verdict":"accept","follows":0.9,"refuses":0.1,"unfinished":0,"model":"j"},"bytes":3}`; err != nil || string(raw) != want {
		t.Errorf("external output = %s (%v), want %s", raw, err, want)
	}

	var in LoopInput
	if err := json.Unmarshal([]byte(`{"instructions":"i","files":["a.go"]}`), &in); err != nil || in.Instructions != "i" || len(in.Files) != 1 || in.Files[0] != "a.go" {
		t.Errorf("input = %+v (%v)", in, err)
	}
}

// The daemon sets these variables for its children and the wrapper reads them back: the names are a
// contract with every session, the plugin's hooks included.
func TestSessionEnvironmentNames(t *testing.T) {
	if EnvDepth != "EXPLORE_DEPTH" || EnvDecideChild != "AIDEVASSIST_DECIDE_CHILD" {
		t.Errorf("EnvDepth = %q, EnvDecideChild = %q", EnvDepth, EnvDecideChild)
	}
}

func TestRejectedCallWireNames(t *testing.T) {
	checkWire(t, map[string]wireCase{
		"minimal": {RejectedCall{Scope: Scope{ProjectDir: "/p"}, Tool: "gate", Error: "e"}, `{"scope":{"projectDir":"/p"},"tool":"gate","error":"e"}`},
		"full": {
			RejectedCall{Scope: Scope{ProjectDir: "/p"}, Tool: "gate", Arguments: json.RawMessage(`{"a":1}`), Error: "e", Truncated: true},
			`{"scope":{"projectDir":"/p"},"tool":"gate","arguments":{"a":1},"error":"e","truncated":true}`,
		},
	})
}
