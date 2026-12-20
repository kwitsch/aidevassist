package api

// DelegateRequest is the body of POST /v1/delegate/gate, /v1/delegate/rank, /v1/delegate/judge
// and POST /v1/decide.
type DelegateRequest[I any] struct {
	Scope Scope `json:"scope"`
	Input I     `json:"input"`
}

// Verdicts of the gate tool.
const (
	VerdictAccept    = "accept"
	VerdictReject    = "reject"
	VerdictUncertain = "uncertain"
)

// Limits of the delegate tools and of /v1/decide that do not depend on the configuration.
const (
	// MaxInstructionLength bounds a question, criterion, instructions, level and option description, in bytes.
	MaxInstructionLength = 2000
	// MaxRankItems is the largest number of items one rank call scores.
	MaxRankItems = 64
	// MaxItemLength bounds one rank item, in bytes.
	MaxItemLength = 4000
	// MaxRankState bounds the state rank builds (criterion and item lines), in bytes; it stays below
	// the 150000 characters a claude decision child sees uncut.
	MaxRankState = 100_000
	// MaxChoiceOptions is the largest number of options of a choice question.
	MaxChoiceOptions = 255
	// MaxScoreLevels is the largest number of levels of a score question.
	MaxScoreLevels = 10
)

// GateInput is the input of the gate tool.
type GateInput struct {
	Question string `json:"question" jsonschema:"The yes/no question to ask about the text."`
	Text     string `json:"text" jsonschema:"The text the question is about."`
}

// GateOutput is the output of the gate tool. Verdict is accept, reject or uncertain; P is the
// probability of yes.
type GateOutput struct {
	Verdict string  `json:"verdict"`
	P       float64 `json:"p"`
	Model   string  `json:"model"`
}

// RankInput is the input of the rank tool.
type RankInput struct {
	Criterion string   `json:"criterion" jsonschema:"The criterion the items are ranked by."`
	Items     []string `json:"items" jsonschema:"The items to rank: 1 to 64 short texts."`
	Levels    []string `json:"levels,omitempty" jsonschema:"Optional score levels, lowest first: 1 to 10 entries."`
}

// RankedItem is one scored item; Index points into the input items.
type RankedItem struct {
	Index      int     `json:"index"`
	Score      float64 `json:"score"`
	Confidence float64 `json:"confidence"`
}

// RankOutput is the output of the rank tool: the items by score, best first, and the number of levels.
type RankOutput struct {
	Items  []RankedItem `json:"items"`
	Levels int          `json:"levels"`
	Model  string       `json:"model"`
}

// JudgeInput is the input of the judge tool.
type JudgeInput struct {
	Text      string   `json:"text" jsonschema:"The text to judge."`
	Criterion string   `json:"criterion" jsonschema:"What the text is judged on."`
	Rubric    []string `json:"rubric" jsonschema:"The ordered levels of the rubric, lowest first: 1 to 10 entries."`
}

// JudgeOutput is the output of the judge tool; Level is the rubric entry at the rounded score.
type JudgeOutput struct {
	Score      float64 `json:"score"`
	Confidence float64 `json:"confidence"`
	Level      string  `json:"level"`
	Model      string  `json:"model"`
}

// DecideInput is the input of POST /v1/decide: one System One question.
type DecideInput struct {
	State        string            `json:"state" jsonschema:"The text the question is about."`
	Type         string            `json:"type" jsonschema:"The question type: noul, choice or score."`
	Instructions string            `json:"instructions" jsonschema:"The question."`
	Options      map[string]string `json:"options,omitempty" jsonschema:"The options of a choice question: name to description."`
	Levels       []string          `json:"levels,omitempty" jsonschema:"The levels of a score question, lowest first."`
}

// DecideOutput is the System One answer of POST /v1/decide with the model that gave it.
type DecideOutput struct {
	Model         string             `json:"model"`
	Type          string             `json:"type"`
	Noul          *float64           `json:"noul,omitempty"`
	Choice        *string            `json:"choice,omitempty"`
	Confidence    *float64           `json:"confidence,omitempty"`
	Probabilities map[string]float64 `json:"probabilities,omitempty"`
	Score         *float64           `json:"score,omitempty"`
	Legend        map[string]string  `json:"legend,omitempty"`
}
