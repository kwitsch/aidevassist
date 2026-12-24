package api

import "slices"

// Scope describes the session a request comes from. The wrapper and the CLI fill it in; the daemon
// derives the allowed repository roots from it and enforces them.
type Scope struct {
	// ProjectDir is the session's project directory (CLAUDE_PROJECT_DIR or the working directory), absolute.
	ProjectDir string `json:"projectDir"`
	// ExtraDirs are additional working directories of the session, absolute.
	ExtraDirs []string `json:"extraDirs,omitempty"`
	// Depth is the nesting level of explore calls (EXPLORE_DEPTH); above zero the daemon starts no child agents.
	Depth int `json:"depth,omitempty"`
	// DecideChild is true when the caller runs inside a decision child (AIDEVASSIST_DECIDE_CHILD);
	// the daemon refuses its decision requests.
	DecideChild bool `json:"decideChild,omitempty"`
	// SessionID is CLAUDE_CODE_SESSION_ID of the wrapper. It can be older than the conversation
	// (after /clear or /resume), so it only serves to count calls and to identify the session for
	// the run_task hand-back memory.
	SessionID string `json:"sessionId,omitempty"`
	// Client is "mcp" or "cli".
	Client string `json:"client,omitempty"`
	PID    int    `json:"pid,omitempty"`
}

// Environment variables the daemon sets for the agents it starts. The session wrapper reads them
// into the Scope.
const (
	// EnvDepth marks a child so that its own explore calls start no further agents.
	EnvDepth = "EXPLORE_DEPTH"
	// EnvDecideChild marks a decision child; the daemon refuses a decision request from such a child.
	EnvDecideChild = "AIDEVASSIST_DECIDE_CHILD"
)

// Clients of the daemon.
const (
	ClientMCP = "mcp"
	ClientCLI = "cli"
)

// Kind is the type of a lens.
type Kind string

// Lens kinds. KindAuto lets the daemon choose.
const (
	KindDefinition      Kind = "definition"
	KindReferences      Kind = "references"
	KindImplementations Kind = "implementations"
	KindCallers         Kind = "callers"
	KindCallees         Kind = "callees"
	KindImpact          Kind = "impact"
	KindSymbol          Kind = "symbol"
	KindOutline         Kind = "outline"
	KindText            Kind = "text"
	KindConcept         Kind = "concept"
	KindAuto            Kind = "auto"
)

// Kinds lists every lens kind.
func Kinds() []Kind {
	return []Kind{
		KindDefinition, KindReferences, KindImplementations, KindCallers, KindCallees, KindImpact,
		KindSymbol, KindOutline, KindText, KindConcept, KindAuto,
	}
}

// Valid reports whether k is a known lens kind.
func (k Kind) Valid() bool {
	return slices.Contains(Kinds(), k)
}

// LensStatus is the outcome of one lens.
type LensStatus string

// Lens statuses.
const (
	LensResolved   LensStatus = "resolved"
	LensPartial    LensStatus = "partial"
	LensUnresolved LensStatus = "unresolved"
	LensError      LensStatus = "error"
)

// Limits of an explore request that do not depend on the configuration.
const (
	MaxLensDepth   = 3
	MaxIDLength    = 64
	MaxQueryLength = 2000
	MaxTaskLength  = 4000
	MaxGapLength   = 120
	MaxBaseLength  = 256
)

// Pos is an exact anchor in a file, 1-based.
type Pos struct {
	Path      string `json:"path" jsonschema:"File, relative to the root."`
	Line      int    `json:"line" jsonschema:"Line, counted from 1."`
	Character int    `json:"character,omitempty" jsonschema:"Column, counted from 1. Default: where symbol stands on the line, else the first character."`
}

// Budget overrides the per-lens budgets of one call within the daemon's bounds.
type Budget struct {
	TokensPerLens int `json:"tokensPerLens,omitempty" jsonschema:"Evidence of one lens is cut to about this many tokens."`
	TimeoutMs     int `json:"timeoutMs,omitempty" jsonschema:"Time limit of one lens in milliseconds."`
}

// Lens is one question of an explore call.
type Lens struct {
	// ID is chosen by the caller and returned with the result.
	ID     string `json:"id" jsonschema:"Your name for this lens; the result carries it."`
	Kind   Kind   `json:"kind" jsonschema:"What to look for. impact follows callers over several hops, concept asks a small agent, auto means symbol when symbol is set, else text."`
	Query  string `json:"query" jsonschema:"For text the literal text to find, for concept the question; for the other kinds the name when symbol is not set. With base it may be empty."`
	Symbol string `json:"symbol,omitempty" jsonschema:"Exact name of the function, type or constant, when you know it."`
	At     *Pos   `json:"at,omitempty" jsonschema:"Exact place of the symbol; for outline the file."`
	// Scope holds globs relative to the root.
	Scope []string `json:"scope,omitempty" jsonschema:"Globs relative to the root that limit the search."`
	// Depth applies to callers, callees and impact: default 1, at most MaxLensDepth.
	Depth int `json:"depth,omitempty" jsonschema:"Hops, at most 3: callers and callees default to 1, impact to 3."`
	// Base is the base ref of an impact lens over a diff: the lens follows the callers of what
	// changed since the merge base with HEAD.
	Base string `json:"base,omitempty" jsonschema:"Only for impact, instead of symbol and at: a branch, tag or commit such as main. The lens then follows the callers of everything changed since the merge base with HEAD, uncommitted and untracked files included."`
}

// ExploreInput is the input of the explore tool.
type ExploreInput struct {
	// Root is a working tree inside the session's scope; empty means the session's repository root.
	Root string `json:"root,omitempty" jsonschema:"Absolute path of the working tree to search. Default: the repository of the session. A subagent in its own worktree must pass that worktree, or it searches the files of the main session."`
	Task string `json:"task" jsonschema:"The whole task, in the words of the user."`
	// Lenses are the searches to run. Empty means the daemon plans them from the task.
	Lenses []Lens  `json:"lenses,omitempty" jsonschema:"Searches to run. Leave them out to let the daemon plan them from the task."`
	Budget *Budget `json:"budget,omitempty" jsonschema:"Overrides the budgets of the configuration, within its bounds."`
}

// ExploreRequest is the body of POST /v1/explore.
type ExploreRequest = DelegateRequest[ExploreInput]

// Evidence is one finding of a lens: a place in a file, never source text.
type Evidence struct {
	// Path is relative to the root.
	Path        string   `json:"path"`
	Line        int      `json:"line"`
	EndLine     int      `json:"endLine,omitempty"`
	Symbol      string   `json:"symbol,omitempty"`
	Role        string   `json:"role"`
	Via         string   `json:"via"`
	ConfirmedBy []string `json:"confirmedBy,omitempty"`
	Hop         int      `json:"hop,omitempty"`
	P           float64  `json:"p,omitempty"`
	Note        string   `json:"note,omitempty"`
}

// LensResult is the result of one lens.
type LensResult struct {
	ID string `json:"id"`
	// Kind is the resolved kind, never KindAuto.
	Kind     Kind       `json:"kind"`
	Status   LensStatus `json:"status"`
	Backends []string   `json:"backends"`
	Evidence []Evidence `json:"evidence"`
	// More names the declarations of an outline that Evidence does not show: name:line, separated by
	// spaces. It holds names and lines only, never source text, and ends with " …" when it was cut.
	More string `json:"more,omitempty" jsonschema:"Further declarations of an outlined file that the evidence does not show, as name:line separated by spaces."`
	// Total is the number of findings before truncation.
	Total     int  `json:"total"`
	Truncated bool `json:"truncated"`
	// Filtered is false when the decision model took no part.
	Filtered bool     `json:"filtered"`
	Gaps     []string `json:"gaps"`
	// Next is a hint for the caller: "subagent" or "refine".
	Next string `json:"next,omitempty"`
	Ms   int64  `json:"ms"`
}

// IndexState says whether the code graph index matches the working tree.
type IndexState struct {
	Fresh  bool   `json:"fresh"`
	Reason string `json:"reason,omitempty"`
}

// DaemonInfo is diagnostic information about the daemon that answered.
type DaemonInfo struct {
	Version string `json:"version"`
	// Warm is false when the call had to cold-start a language server for the root.
	Warm bool `json:"warm"`
}

// Plan says how the daemon chose the lenses of a call that brought none.
type Plan struct {
	// Mode is explore.plan.mode: claude_p or local.
	Mode string `json:"mode"`
	// Lenses are the searches it chose; the results carry their ids.
	Lenses []Lens `json:"lenses"`
	Ms     int64  `json:"ms"`
}

// ExploreOutput is the output of the explore tool.
type ExploreOutput struct {
	Root string `json:"root"`
	// Head is the commit the root's HEAD points to, empty in a repository without commits.
	Head   string       `json:"head"`
	Index  IndexState   `json:"index"`
	Lenses []LensResult `json:"lenses"`
	// Plan is set when the daemon planned the lenses.
	Plan   *Plan      `json:"plan,omitempty"`
	Daemon DaemonInfo `json:"daemon"`
	// Note says once per session that the project file is not trusted and which keys are ignored.
	Note string `json:"note,omitempty"`
}
