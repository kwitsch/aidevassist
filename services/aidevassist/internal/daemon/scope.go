package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
)

// requestError is a failed request with its HTTP status and error code.
type requestError struct {
	status  int
	code    string
	message string
}

func (e *requestError) Error() string { return e.message }

func badRequest(format string, args ...any) *requestError {
	return &requestError{status: http.StatusBadRequest, code: api.CodeBadRequest, message: fmt.Sprintf(format, args...)}
}

func outOfScope(format string, args ...any) *requestError {
	return &requestError{status: http.StatusForbidden, code: api.CodeScope, message: fmt.Sprintf(format, args...)}
}

// resolveRoot returns the working tree a request may work on. The session's own repository root
// (home) is the default. Another root is allowed if it is a working tree of the same repository
// (same git common directory, so worktrees of subagents pass) or the top level of a repository
// below one of the session's extra directories. The daemon enforces this; the wrapper only reports
// the session's directories.
func resolveRoot(ctx context.Context, git projcfg.ExecGit, home, commonDir string, scope api.Scope, root string) (string, error) {
	if root == "" {
		return home, nil
	}

	if !filepath.IsAbs(root) {
		return "", badRequest("root must be an absolute path")
	}

	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", badRequest("root %s cannot be resolved", root)
	}

	top, err := git.Toplevel(ctx, resolved)
	if errors.Is(err, projcfg.ErrNotRepo) {
		return "", badRequest("root %s is not a git repository", root)
	}

	if err != nil {
		return "", err
	}

	if top != resolved {
		return "", badRequest("root %s is not the top level of a working tree (that is %s)", root, top)
	}

	if resolved == home {
		return resolved, nil
	}

	common, err := git.CommonDir(ctx, resolved)
	if err != nil {
		return "", err
	}

	if common == commonDir {
		return resolved, nil
	}

	for _, dir := range scope.ExtraDirs {
		if !filepath.IsAbs(dir) {
			return "", badRequest("extraDirs must hold absolute paths")
		}

		// An extra directory that does not exist grants nothing.
		if extra, err := filepath.EvalSymlinks(dir); err == nil && within(extra, resolved) {
			return resolved, nil
		}
	}

	return "", outOfScope("root %s is outside the session's scope (project %s)", root, home)
}

// within reports whether path is dir or lies below it. Both must be resolved, absolute paths.
func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)

	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// root returns the working tree a call works on (see resolveRoot) and adds the data classes of that
// tree to eff: another tree brings its own marks. A broken project file there ends the call like one
// in the session's tree.
func (s *loadedConfig) root(ctx context.Context, eff *api.EffectiveConfig, scope api.Scope, root string) (string, error) {
	resolved, err := resolveRoot(ctx, s.git, eff.Home, eff.CommonDir, scope, root)
	if err != nil {
		return "", err
	}

	if err := projcfg.AddRoot(eff, s.cfg, resolved); err != nil {
		return "", err
	}

	return resolved, nil
}
