package advise

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// quiet is how long a transcript must not grow to count as written.
const quiet = 300 * time.Millisecond

// checkTranscript accepts the transcript of a main session: a file of this user named *.jsonl below
// <configDir>/projects, not one of a subagent. The path arrives as a tool argument, so it is a
// claim; the check keeps mistakes out. The file itself is only read by Claude Code.
func checkTranscript(configDir, path string) (string, error) {
	if path == "" {
		return "", errors.New("the call names no transcript")
	}

	if configDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}

		configDir = filepath.Join(home, ".claude")
	}

	projects, err := filepath.EvalSymlinks(filepath.Join(configDir, "projects"))
	if err != nil {
		return "", errors.New("no projects directory in Claude Code's configuration")
	}

	if !filepath.IsAbs(path) {
		return "", errors.New("the transcript path is not absolute")
	}

	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", errors.New("the transcript does not exist")
	}

	rel, err := filepath.Rel(projects, resolved)
	if err != nil || !filepath.IsLocal(rel) {
		return "", errors.New("the transcript is outside Claude Code's projects directory")
	}

	if filepath.Ext(resolved) != ".jsonl" || slices.Contains(strings.Split(rel, string(filepath.Separator)), "subagents") {
		return "", errors.New("the file is not the transcript of a main session")
	}

	info, err := os.Lstat(resolved)
	if err != nil {
		return "", errors.New("the transcript cannot be read")
	}

	st, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || !ok || int(st.Uid) != os.Getuid() {
		return "", errors.New("the transcript is not a regular file of this user")
	}

	return resolved, nil
}

// settle waits until the transcript stopped growing, at most limit: Claude Code writes it a moment
// after the conversation.
func settle(ctx context.Context, path string, limit time.Duration) {
	size, since, end := int64(-1), time.Now(), time.Now().Add(limit)

	for time.Now().Before(end) {
		info, err := os.Stat(path)
		if err != nil {
			return
		}

		if info.Size() != size {
			size, since = info.Size(), time.Now()
		} else if time.Since(since) >= quiet {
			return
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(50 * time.Millisecond):
		}
	}
}
