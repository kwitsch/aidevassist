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
	// EnvSessionID is set by Claude Code for stdio MCP servers.
	EnvSessionID = "CLAUDE_CODE_SESSION_ID"
	// EnvClient names the program that started the wrapper; the opencode plugin sets ClientOpencode.
	EnvClient = "AIDEVASSIST_CLIENT"
	// ClientOpencode is the value of EnvClient in an opencode session.
	ClientOpencode = "opencode"
	// metaSession is the key of _meta in which opencode sends its session with every tool call. The
	// model cannot write it.
	metaSession = "ai.opencode/sessionID"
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
		Depth:       depth(getenv(api.EnvDepth)),
		DecideChild: getenv(api.EnvDecideChild) != "",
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
