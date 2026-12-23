// Package front is the session side of the binary: it determines the scope of a session and hands
// requests to the daemon. It holds no domain logic; the daemon checks everything it is told here.
package front

import (
	"path/filepath"
	"strconv"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

// Environment variables that describe a session.
const (
	// EnvProjectDir is set by Claude Code for hooks and stdio MCP servers.
	EnvProjectDir = "CLAUDE_PROJECT_DIR"
	// EnvDepth is set by the daemon for the agents it starts, so that they cannot start more.
	EnvDepth = "EXPLORE_DEPTH"
	// EnvDecideChild is set by the daemon for its decision children, whose decision requests it
	// refuses. It repeats claudep.EnvDecideChild because the wrapper imports no domain package.
	EnvDecideChild = "AIDEVASSIST_DECIDE_CHILD"
	// EnvSessionID is set by Claude Code for stdio MCP servers.
	EnvSessionID = "CLAUDE_CODE_SESSION_ID"
)

// Scope builds the scope of the calling session: the project directory from CLAUDE_PROJECT_DIR,
// else the working directory, the nesting depth from EXPLORE_DEPTH, and whether the session is a
// decision child (AIDEVASSIST_DECIDE_CHILD set to any value).
func Scope(getenv func(string) string, cwd, client string, pid int) api.Scope {
	dir := getenv(EnvProjectDir)
	if !filepath.IsAbs(dir) {
		dir = cwd
	}

	return api.Scope{
		ProjectDir:  filepath.Clean(dir),
		Depth:       depth(getenv(EnvDepth)),
		DecideChild: getenv(EnvDecideChild) != "",
		SessionID:   getenv(EnvSessionID),
		Client:      client,
		PID:         pid,
	}
}

// depth parses EXPLORE_DEPTH. A value that is set but unreadable counts as nested: the variable
// exists to stop recursion, so a doubt must not lift the limit.
func depth(value string) int {
	if value == "" {
		return 0
	}

	n, err := strconv.Atoi(value)
	if err != nil || n < 0 {
		return 1
	}

	return n
}
