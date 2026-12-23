// Package api holds the types shared by the daemon, the session wrapper and the CLI.
package api

// Protocol is the version of the wrapper-to-daemon protocol. A wrapper and a daemon with different
// protocol numbers refuse to talk to each other.
const Protocol = 1

// Build information, set at link time with -ldflags "-X".
var (
	Version = "dev"
	Commit  = "none"
	Date    = "unknown"
)

// Health is the body of GET /v1/health.
type Health struct {
	Version  string `json:"version"`
	Build    string `json:"build"`
	PID      int    `json:"pid"`
	UptimeS  int64  `json:"uptimeS"`
	Protocol int    `json:"protocol"`
}

// BuildInfo is the output of `aidevassist version --json`.
type BuildInfo struct {
	Version  string `json:"version"`
	Commit   string `json:"commit"`
	Date     string `json:"date"`
	Protocol int    `json:"protocol"`
}

// Build returns the build information of this binary.
func Build() BuildInfo {
	return BuildInfo{Version: Version, Commit: Commit, Date: Date, Protocol: Protocol}
}

// Header names of the wrapper-to-daemon protocol.
const (
	HeaderProtocol = "X-Aidevassist-Protocol"
	HeaderBuild    = "X-Aidevassist-Build"
)

// Error codes of the daemon's error body.
const (
	CodeBadRequest = "bad_request"
	CodeConfig     = "config"
	CodeProtocol   = "protocol"
	// CodeScope means the daemon refuses the call: a root outside the session's scope, a nested
	// agent or decision child, or a repeated run_task task that was already handed back.
	CodeScope    = "scope"
	CodeInternal = "internal"
	// CodeUpstream (HTTP 502) means the decision backend failed: an invalid answer, the cooldown, an
	// endpoint status, a timeout or a failed claude child.
	CodeUpstream = "upstream"
)

// Error is the error of a failed daemon request.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ErrorBody is the body of every non-2xx daemon response.
type ErrorBody struct {
	Error Error `json:"error"`
}

// Sources of an effective configuration value.
const (
	SourceDefault          = "default"
	SourceDaemon           = "daemon"
	SourceProject          = "project"
	SourceProjectUntrusted = "project-untrusted"
)

// ConfigEntry is one key of the effective configuration.
type ConfigEntry struct {
	Key    string `json:"key"`
	Value  any    `json:"value"`
	Source string `json:"source"`
	Class  string `json:"class"`
	// Requested is the project's value when it differs from the effective one:
	// a loosening that is not trusted or a tuning value that was clamped.
	Requested any    `json:"requested,omitempty"`
	Note      string `json:"note,omitempty"`
}

// EffectiveConfig is the body of GET /v1/config: the daemon configuration merged with the
// project file of one session.
type EffectiveConfig struct {
	ProjectDir string `json:"projectDir,omitempty"`
	Home       string `json:"home,omitempty"`
	CommonDir  string `json:"commonDir,omitempty"`
	// File and FileSHA256 are set when the project has a configuration file.
	File       string        `json:"file,omitempty"`
	FileSHA256 string        `json:"fileSha256,omitempty"`
	Entries    []ConfigEntry `json:"entries"`
}

// Entry returns the entry of a key.
func (c *EffectiveConfig) Entry(key string) (ConfigEntry, bool) {
	for _, e := range c.Entries {
		if e.Key == key {
			return e, true
		}
	}

	return ConfigEntry{}, false
}

// Status is the body of GET /v1/status.
type Status struct {
	Health
	Connections    int      `json:"connections"`
	ConfigPath     string   `json:"configPath"`
	ConfigLoadedAt string   `json:"configLoadedAt"`
	MissingKeys    []string `json:"missingKeys"`
	TrustStore     string   `json:"trustStore"`
	// RSSKB is the memory of the daemon process itself, without its children.
	RSSKB int `json:"rssKb"`
	// Calls is the number of explore calls being answered, those that wait for a slot included.
	Calls int `json:"calls"`
	// LSPStarts counts the language servers started since the daemon started.
	LSPStarts int `json:"lspStarts"`
	// LSP lists the running language server instances.
	LSP []LSPInstance `json:"lsp"`
	// CBM lists the running code graph frontends (mode `mcp`); CBMCache counts cached graph answers.
	CBM      []CBMInstance `json:"cbm"`
	CBMCache int           `json:"cbmCache"`
	// CBMCacheHits and CBMCacheMisses count the graph questions answered with and without the cache since the daemon started.
	CBMCacheHits   int64 `json:"cbmCacheHits"`
	CBMCacheMisses int64 `json:"cbmCacheMisses"`
	// D1 counts the decision model's requests and verdict cache hits since the daemon started.
	D1 D1Stats `json:"d1"`
	// LensesWaiting is the number of lenses queued for a slot.
	LensesWaiting int `json:"lensesWaiting"`
}

// D1Stats are the counters of the decision model client.
type D1Stats struct {
	Requests int64 `json:"requests"`
	Failures int64 `json:"failures"`
	Hits     int64 `json:"hits"`
	Misses   int64 `json:"misses"`
}

// CBMInstance describes one code graph frontend of the daemon.
type CBMInstance struct {
	Root    string `json:"root"`
	PID     int    `json:"pid"`
	Leases  int    `json:"leases"`
	LastUse string `json:"lastUse"`
}

// LSPInstance describes one language server of the daemon.
type LSPInstance struct {
	// Language is typescript, go or shell.
	Language string `json:"language"`
	Root     string `json:"root"`
	PID      int    `json:"pid,omitempty"`
	State    string `json:"state"`
	Leases   int    `json:"leases"`
	LastUse  string `json:"lastUse"`
	RSSKB    int    `json:"rssKb,omitempty"`
	// Detail names the package the instance comes from.
	Detail string `json:"detail,omitempty"`
}
