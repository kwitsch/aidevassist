package api

// Stages of an advise call: when in its work the caller asks.
const (
	StagePlan   = "plan"
	StageStuck  = "stuck"
	StageVerify = "verify"
)

// Results of an advise call. Only AdviseOK holds advice; the other two are answers too, not errors:
// the caller goes on without advice.
const (
	AdviseOK          = "ok"
	AdviseRefused     = "refused"
	AdviseUnavailable = "unavailable"
)

// Reasons of a refused (first block) or unavailable (second block) consult.
const (
	AdviseOff         = "off"
	AdviseLimit       = "limit"
	AdviseSubagent    = "subagent"
	AdviseNotStronger = "not_stronger"
	AdviseBusy        = "busy"
	AdviseNested      = "nested"

	AdviseTimeout  = "timeout"
	AdviseChild    = "child"
	AdviseUpstream = "upstream"
	AdviseEgress   = "egress"
	AdviseEmpty    = "empty"
)

// Context levels of a consult.
const (
	LevelBrief = "brief"
	LevelFull  = "full"
)

// Limits of an advise call.
const (
	MaxAdviseQuestion = 4000
	MaxAdviseContext  = 16000
	MaxAdviseFiles    = 16
)

// AdviseInput is the input of the advise tool. The last five fields are set by the plugin's hook
// (`aidevassist hook advise`), which replaces whatever the model wrote there. They are declared
// because Claude Code drops undeclared keys of a rewritten input.
type AdviseInput struct {
	Root     string   `json:"root,omitempty" jsonschema:"Absolute path of the working tree. Default: the repository of the session."`
	Stage    string   `json:"stage" jsonschema:"plan: before you commit to an approach. stuck: an error keeps coming back or you change the approach. verify: before you call the task done."`
	Question string   `json:"question" jsonschema:"One focused question. Say what you are about to do and what you want checked: the reviewer may not see your latest step."`
	Context  string   `json:"context,omitempty" jsonschema:"What the reviewer needs to know: the task in the user's words, your plan, what you tried, exact error text."`
	Files    []string `json:"files,omitempty" jsonschema:"Files the reviewer should read, relative to the root, at most 16."`
	Diff     bool     `json:"diff,omitempty" jsonschema:"Add git status and the diff of tracked files against HEAD. Use it for verify."`

	SessionID      string `json:"session_id,omitempty" jsonschema:"Set by the aidevassist plugin, leave empty."`
	TranscriptPath string `json:"transcript_path,omitempty" jsonschema:"Set by the aidevassist plugin, leave empty."`
	AgentID        string `json:"agent_id,omitempty" jsonschema:"Set by the aidevassist plugin, leave empty."`
	CallerModel    string `json:"caller_model,omitempty" jsonschema:"Set by the aidevassist plugin, leave empty."`
	ToolUseID      string `json:"tool_use_id,omitempty" jsonschema:"Set by the aidevassist plugin, leave empty."`
}

// AdviseOutput is the answer of the advise tool.
type AdviseOutput struct {
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
	// Message tells the caller what to do with a refused or unavailable consult.
	Message string `json:"message,omitempty"`
	// Verdict is proceed, adjust or stop, empty when the reviewer named none.
	Verdict string `json:"verdict,omitempty"`
	Advice  string `json:"advice,omitempty"`
	Level   string `json:"level,omitempty"`
	Backend string `json:"backend,omitempty"`
	Model   string `json:"model,omitempty"`
	// Path is a file with the question and the complete advice.
	Path string `json:"path,omitempty"`
	// Notes name fallbacks, cut advice and a missing session reference.
	Notes     []string `json:"notes,omitempty"`
	CallsLeft int      `json:"callsLeft"`
	Ms        int64    `json:"ms"`
	// Note says once per session that the project file is not trusted and which keys are ignored.
	Note string `json:"note,omitempty"`
}
