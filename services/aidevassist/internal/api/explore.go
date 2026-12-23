package api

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
	// Client is "mcp" or "cli".
	Client string `json:"client,omitempty"`
	PID    int    `json:"pid,omitempty"`
}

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
	for _, known := range Kinds() {
		if k == known {
			return true
		}
	}

	return false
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
)

// Pos is an exact anchor in a file, 1-based.
type Pos struct {
	Path      string `json:"path"`
	Line      int    `json:"line"`
	Character int    `json:"character,omitempty"`
}

// Budget overrides the per-lens budgets of one call within the daemon's bounds.
type Budget struct {
	TokensPerLens int `json:"tokensPerLens,omitempty"`
	TimeoutMs     int `json:"timeoutMs,omitempty"`
}

// Lens is one question of an explore call.
type Lens struct {
	// ID is chosen by the caller and returned with the result.
	ID     string `json:"id"`
	Kind   Kind   `json:"kind"`
	Query  string `json:"query"`
	Symbol string `json:"symbol,omitempty"`
	At     *Pos   `json:"at,omitempty"`
	// Scope holds globs relative to the root.
	Scope []string `json:"scope,omitempty"`
	// Depth applies to callers, callees and impact: default 1, at most MaxLensDepth.
	Depth int `json:"depth,omitempty"`
	// Base is the base ref of an impact lens over a diff.
	Base string `json:"base,omitempty"`
}

// ExploreInput is the input of the explore tool.
type ExploreInput struct {
	// Root is a working tree inside the session's scope; empty means the session's repository root.
	Root string `json:"root,omitempty"`
	Task string `json:"task" jsonschema:"The whole task, in the words of the user."`
	// Lenses are the searches to run. Empty means the daemon plans them from the task.
	Lenses []Lens  `json:"lenses,omitempty" jsonschema:"Searches to run. Leave them out to let the daemon plan them from the task."`
	Budget *Budget `json:"budget,omitempty"`
}

// ExploreRequest is the body of POST /v1/explore.
type ExploreRequest struct {
	Scope Scope        `json:"scope"`
	Input ExploreInput `json:"input"`
}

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
}
