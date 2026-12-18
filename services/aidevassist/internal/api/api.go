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
