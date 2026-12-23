// Package flow holds the session commands of `aidevassist flow`: deterministic steps of a
// build-task run that a session starts through its Bash tool. They use no daemon.
package flow

const severityMinor = "minor"

// Plan is the output of plan_load.
type Plan struct {
	Status      string    `json:"status"` // "ok" or "invalid"
	Plan        string    `json:"plan"`
	SHA256      string    `json:"sha256"`
	Bytes       int       `json:"bytes"`
	Constraints string    `json:"constraints"`
	Toolchain   Toolchain `json:"toolchain"`
	Tasks       []Task    `json:"tasks"`
	Waves       [][]int   `json:"waves"`
	Findings    []Finding `json:"findings"`
}

// Toolchain holds the check commands of a plan; a line that says none is nil (Setup: empty).
type Toolchain struct {
	Setup    []string `json:"setup"`
	Test     *string  `json:"test"`
	Lint     *string  `json:"lint"`
	Format   *string  `json:"format"`
	Coverage *string  `json:"coverage"`
}

// Task is one entry of the plan's task block with its computed wave.
type Task struct {
	ID         int      `json:"id"`
	Title      string   `json:"title"`
	Files      []string `json:"files"`
	Consumes   []string `json:"consumes"`
	Produces   []string `json:"produces"`
	Complexity string   `json:"complexity"`
	Wave       int      `json:"wave"`
}

// Finding is one problem of the plan.
type Finding struct {
	Severity string `json:"severity"` // "blocking" or "minor"
	Check    string `json:"check"`
	Detail   string `json:"detail"`
	Line     int    `json:"line,omitempty"` // 1-based
}
