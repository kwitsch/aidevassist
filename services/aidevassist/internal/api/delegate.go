package api

// DelegateRequest is the body of POST /v1/delegate/gate, /v1/delegate/rank, /v1/delegate/judge,
// /v1/delegate/size, /v1/delegate/triage, /v1/delegate/summarize, /v1/delegate/draft,
// /v1/delegate/run_task, /v1/delegate/advise and POST /v1/decide; with ExploreInput it is the body
// of POST /v1/explore.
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

// Scales of the size tool.
const (
	ScaleTask = "task"
	ScaleStep = "step"
)

// Places of a finding of the triage tool against the changes of a branch.
const (
	WhereHunk    = "hunk"
	WhereNear    = "near"
	WhereFile    = "file"
	WhereOutside = "outside"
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
	// the 150000 characters over which a claude decision child is refused.
	MaxRankState = 100_000
	// MaxChoiceOptions is the largest number of options of a choice question.
	MaxChoiceOptions = 255
	// MinScoreLevels is the smallest number of levels of a score question.
	MinScoreLevels = 2
	// MaxScoreLevels is the largest number of levels of a score question.
	MaxScoreLevels = 10
	// MaxSizeSubsystems is the largest number of subsystem lines one size call takes.
	MaxSizeSubsystems = 8
	// MaxSubsystemLength bounds one subsystem line, in bytes.
	MaxSubsystemLength = 300
	// MaxSizeState is how much of the state size builds is kept, in bytes; a longer one is cut in the middle.
	MaxSizeState = 8000
	// MaxTriageFindings is the largest number of findings one triage call takes.
	MaxTriageFindings = 200
	// MaxTriageSource bounds the source of a finding, in bytes.
	MaxTriageSource = 64
	// MaxTriageFile bounds the file of a finding, in bytes: the longest path Linux takes.
	MaxTriageFile = 4096
	// MaxTriageTitle bounds the title of a finding, in bytes.
	MaxTriageTitle = 300
	// MaxTriageDetail bounds the detail of a finding, in bytes.
	MaxTriageDetail = 4000
)

// GateInput is the input of the gate tool. Catalog names an entry of the gate catalog and replaces
// Question.
type GateInput struct {
	Question string `json:"question,omitempty" jsonschema:"The yes/no question to ask about the text. Leave it out with catalog."`
	Text     string `json:"text" jsonschema:"The text the question is about."`
	Catalog  string `json:"catalog,omitempty" jsonschema:"Name of a catalog entry; it replaces the question."`
}

// GateOutput is the output of the gate tool. Verdict is accept, reject or uncertain; P is the
// probability of yes. Catalog and CatalogHash name the catalog entry that was asked.
type GateOutput struct {
	Verdict     string  `json:"verdict"`
	P           float64 `json:"p"`
	Model       string  `json:"model"`
	Catalog     string  `json:"catalog,omitempty"`
	CatalogHash string  `json:"catalogHash,omitempty"`
	// Note says once per session that the project file is not trusted and which keys are ignored.
	Note string `json:"note,omitempty"`
}

// RankInput is the input of the rank tool. Catalog names an entry of the gate catalog and replaces
// Criterion and Levels; Context is what the entry's criterion refers to.
type RankInput struct {
	Criterion string   `json:"criterion,omitempty" jsonschema:"The criterion the items are ranked by. Leave it out with catalog."`
	Items     []string `json:"items" jsonschema:"The items to rank: 1 to 64 short texts."`
	Levels    []string `json:"levels,omitempty" jsonschema:"Optional score levels, lowest first: 2 to 10 entries. Not allowed with catalog."`
	Catalog   string   `json:"catalog,omitempty" jsonschema:"Name of a catalog entry; it replaces the criterion and the levels."`
	Context   string   `json:"context,omitempty" jsonschema:"Only with catalog, required there: what the entry ranks for, in one line (for relevance-to-task: the task)."`
}

// RankedItem is one scored item; Index points into the input items.
type RankedItem struct {
	Index      int     `json:"index"`
	Score      float64 `json:"score"`
	Confidence float64 `json:"confidence"`
}

// RankOutput is the output of the rank tool: the items by score, best first, and the number of levels.
// Catalog and CatalogHash name the catalog entry that was asked.
type RankOutput struct {
	Items       []RankedItem `json:"items"`
	Levels      int          `json:"levels"`
	Model       string       `json:"model"`
	Catalog     string       `json:"catalog,omitempty"`
	CatalogHash string       `json:"catalogHash,omitempty"`
	// Note says once per session that the project file is not trusted and which keys are ignored.
	Note string `json:"note,omitempty"`
}

// JudgeInput is the input of the judge tool. Catalog names an entry of the gate catalog and replaces
// Criterion and Rubric.
type JudgeInput struct {
	Text      string   `json:"text" jsonschema:"The text to judge."`
	Criterion string   `json:"criterion,omitempty" jsonschema:"What the text is judged on. Leave it out with catalog."`
	Rubric    []string `json:"rubric,omitempty" jsonschema:"The ordered levels of the rubric, lowest first: 2 to 10 entries. Leave it out with catalog."`
	Catalog   string   `json:"catalog,omitempty" jsonschema:"Name of a catalog entry; it replaces the criterion and the rubric."`
}

// JudgeOutput is the output of the judge tool; Level is the rubric entry at the rounded score.
// Catalog and CatalogHash name the catalog entry that was asked.
type JudgeOutput struct {
	Score       float64 `json:"score"`
	Confidence  float64 `json:"confidence"`
	Level       string  `json:"level"`
	Model       string  `json:"model"`
	Catalog     string  `json:"catalog,omitempty"`
	CatalogHash string  `json:"catalogHash,omitempty"`
	// Note says once per session that the project file is not trusted and which keys are ignored.
	Note string `json:"note,omitempty"`
}

// SizeInput is the input of the size tool.
type SizeInput struct {
	Task       string   `json:"task" jsonschema:"The task in the user's words, or the title, files and interfaces of a plan task."`
	Subsystems []string `json:"subsystems,omitempty" jsonschema:"Optional parts the task touches, one line each (name and focus): at most 8 entries of at most 300 bytes."`
	Scale      string   `json:"scale,omitempty" jsonschema:"task (default) for S, M, L or XL; step for trivial, standard or complex."`
}

// SizeOutput is the output of the size tool: the picked option, its probability P, and the
// probability of every option. Confident says that P is at least 0.5, Truncated that the state was cut.
type SizeOutput struct {
	Size          string             `json:"size"`
	P             float64            `json:"p"`
	Confident     bool               `json:"confident"`
	Probabilities map[string]float64 `json:"probabilities"`
	Scale         string             `json:"scale"`
	Model         string             `json:"model"`
	Truncated     bool               `json:"truncated"`
	// Note says once per session that the project file is not trusted and which keys are ignored.
	Note string `json:"note,omitempty"`
}

// TriageInput is the input of the triage tool.
type TriageInput struct {
	Root     string          `json:"root,omitempty" jsonschema:"Absolute path of the working tree the findings are about. Default: the repository of the session. A subagent in its own worktree must pass that worktree."`
	Base     string          `json:"base" jsonschema:"A branch, tag or commit such as origin/main. The changes are the commits of HEAD since the merge base with it."`
	Findings []TriageFinding `json:"findings" jsonschema:"The findings, 1 to 200."`
}

// TriageFinding is one finding of a code review.
type TriageFinding struct {
	Source string `json:"source" jsonschema:"The review that reported it, at most 64 bytes."`
	File   string `json:"file" jsonschema:"The file, relative to the root."`
	Line   int    `json:"line,omitempty" jsonschema:"Line at HEAD, counted from 1. Leave it out when the finding names none."`
	Title  string `json:"title" jsonschema:"One line of at most 300 bytes."`
	Detail string `json:"detail,omitempty" jsonschema:"At most 4000 bytes."`
}

// TriageGit is the state of the checkout. Branch is empty on a detached HEAD.
type TriageGit struct {
	Clean  bool   `json:"clean"`
	Branch string `json:"branch"`
	Head   string `json:"head"`
}

// TriagedFinding says where the finding at Index of the input lies: one of the Where constants.
type TriagedFinding struct {
	Index int    `json:"index"`
	Where string `json:"where"`
}

// TriageOutput is the output of the triage tool: every finding of the input, in its order.
type TriageOutput struct {
	Git      TriageGit        `json:"git"`
	Findings []TriagedFinding `json:"findings"`
	// Note says once per session that the project file is not trusted and which keys are ignored.
	Note string `json:"note,omitempty"`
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

// LoopInput is the input of the summarize, draft and run_task tools.
type LoopInput struct {
	Instructions string   `json:"instructions" jsonschema:"What to do: the summary's focus, the draft's task, or the task to carry out."`
	Files        []string `json:"files,omitempty" jsonschema:"Repository files to work from, relative to the repository root."`
}

// LoopJudge is the judge's verdict on an external answer: the probabilities that it follows the
// instructions, that it refuses or only announces the work, and that it breaks off or holds
// placeholders.
type LoopJudge struct {
	Verdict    string  `json:"verdict"`
	Follows    float64 `json:"follows"`
	Refuses    float64 `json:"refuses"`
	Unfinished float64 `json:"unfinished"`
	Model      string  `json:"model"`
}

// LoopOutput is the output of the summarize, draft and run_task tools. Backend is claude_p,
// opencode_run or external: the backend that answered, or the last one tried; or route, when loop.backend hands every
// call to the controlling session and no model runs. Source is the source of the effective
// loop.backend (default, daemon, project, project-untrusted). Route "claude" means the controlling
// session does the work; Reason is policy (backend route), subagent (run_task hands the call over
// instead of running a claude_p child), timeout, canceled, failed, no_model or the egress block
// reason, Check the egress check that blocked. Fallback (llm_failed, judge_rejected, judge_failed, instructions_too_long) says
// why the loop.fallback child ran (or was due, or for run_task why the call was handed over) after external;
// instructions_too_long means that the instructions leave the judge no room for an answer, so nothing
// was sent and Bytes is 0. Model is the external model that answered and Judge the judge verdict on
// its answer. Bytes counts the cleared bytes sent to llm.url (0 when nothing was sent). Check together
// with the fallback judge_failed means that the task was sent and only the judge's request was
// blocked: the answer is not returned and the loop.fallback child does not run.
type LoopOutput struct {
	Backend  string     `json:"backend"`
	Source   string     `json:"source"`
	Path     string     `json:"path,omitempty" jsonschema:"Absolute path of the file under .git/aidevassist/out/ that holds the full answer; read the answer from there."`
	Text     string     `json:"text,omitempty" jsonschema:"The answer, present only when the out file could not be written."`
	Route    string     `json:"route,omitempty"`
	Reason   string     `json:"reason,omitempty"`
	Check    string     `json:"check,omitempty"`
	Fallback string     `json:"fallback,omitempty"`
	Model    string     `json:"model,omitempty"`
	Judge    *LoopJudge `json:"judge,omitempty"`
	Bytes    int        `json:"bytes"`
	// Note says once per session that the project file is not trusted and which keys are ignored.
	Note string `json:"note,omitempty"`
}
