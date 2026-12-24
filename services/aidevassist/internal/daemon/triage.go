package daemon

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"path"
	"path/filepath"
	"strings"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/projcfg"
)

// triageNear is how many lines from a changed range a finding still counts as near.
const triageNear = 3

// handleTriage answers POST /v1/delegate/triage. Unlike the tools behind serveDelegate it works on a
// root and asks no model: its only child processes are git. It writes nothing.
func (d *Daemon) handleTriage(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeDelegate[api.TriageInput](w, r)
	if !ok {
		return
	}

	ctx := r.Context()

	state, eff, release, err := d.admitDelegate(ctx, "triage", req.Scope)
	if err == nil {
		defer release()

		var out *api.TriageOutput
		if out, err = triage(ctx, state, eff, req.Scope, req.Input); err == nil {
			d.noteTrust(ctx, req.Scope, eff, &out.Note)
			writeJSON(w, http.StatusOK, out)

			return
		}
	}

	writeAdmitError(w, "triage", req.Scope, err)
}

// triage reads the state of the root and says where each finding lies. A failed git command ends the
// call: a partial answer could call a changed file outside.
func triage(ctx context.Context, state *loadedConfig, eff *api.EffectiveConfig, scope api.Scope, in api.TriageInput) (*api.TriageOutput, error) {
	root, err := state.root(ctx, eff, scope, in.Root)
	if err != nil {
		return nil, err
	}

	if err := checkTriage(in); err != nil {
		return nil, err
	}

	head, changes, err := state.git.CommittedLines(ctx, root, in.Base)
	if errors.Is(err, projcfg.ErrNoCommit) || errors.Is(err, projcfg.ErrNoMergeBase) {
		return nil, badRequest("%v: %q", err, in.Base)
	}

	if err != nil {
		return nil, err
	}

	clean, branch, err := state.git.TreeState(ctx, root)
	if err != nil {
		return nil, err
	}

	out := &api.TriageOutput{
		Git:      api.TriageGit{Clean: clean, Branch: branch, Head: head},
		Findings: make([]api.TriagedFinding, 0, len(in.Findings)),
	}

	for i, f := range in.Findings {
		out.Findings = append(out.Findings, api.TriagedFinding{Index: i, Where: whereOf(root, changes, f)})
	}

	return out, nil
}

// checkTriage checks the input against its limits. Its errors name the field and never quote a text.
func checkTriage(in api.TriageInput) error {
	if in.Base == "" {
		return badRequest("base must not be empty")
	}

	if !validBase(in.Base) {
		return badRequest("base must be a branch, tag or commit")
	}

	if n := len(in.Findings); n < 1 || n > api.MaxTriageFindings {
		return badRequest("findings must hold 1 to %d entries, not %d", api.MaxTriageFindings, n)
	}

	for i, f := range in.Findings {
		var problem string

		switch {
		case strings.TrimSpace(f.Source) == "":
			problem = "source must not be blank"
		case len(f.Source) > api.MaxTriageSource:
			problem = fmt.Sprintf("source must have at most %d bytes", api.MaxTriageSource)
		case strings.TrimSpace(f.File) == "":
			problem = "file must not be blank"
		case len(f.File) > api.MaxTriageFile:
			problem = fmt.Sprintf("file must have at most %d bytes", api.MaxTriageFile)
		case f.Line < 0:
			problem = "line must not be negative"
		case strings.TrimSpace(f.Title) == "":
			problem = "title must not be blank"
		case len(f.Title) > api.MaxTriageTitle:
			problem = fmt.Sprintf("title must have at most %d bytes", api.MaxTriageTitle)
		case strings.ContainsAny(f.Title, "\r\n"):
			problem = "title must be one line"
		case len(f.Detail) > api.MaxTriageDetail:
			problem = fmt.Sprintf("detail must have at most %d bytes", api.MaxTriageDetail)
		}

		if problem != "" {
			return badRequest("findings[%d].%s", i, problem)
		}
	}

	return nil
}

// whereOf says where a finding lies against the changes of the working tree root. It looks at the
// name only and opens no file.
func whereOf(root string, changes map[string][]projcfg.LineRange, f api.TriageFinding) string {
	file := f.File

	// An absolute path of a changed file does not leave the root.
	if filepath.IsAbs(file) {
		rel, err := filepath.Rel(root, resolveDir(file))
		if err != nil {
			return api.WhereOutside
		}

		file = rel
	}

	if !filepath.IsLocal(file) {
		return api.WhereOutside
	}

	name := filepath.ToSlash(filepath.Clean(file))
	lines, changed := changes[name]

	switch {
	case !changed && belowChanged(changes, name):
		return api.WhereFile
	case !changed:
		return api.WhereOutside
	case f.Line == 0:
		return api.WhereFile
	}

	// The empty range of a removal has distance 1 to the lines on both sides of it: no line at HEAD
	// was changed there, so it is near and never a hunk.
	nearest := math.MaxInt
	for _, r := range lines {
		nearest = min(nearest, max(r.First-f.Line, f.Line-r.Last))
	}

	switch {
	case nearest <= 0:
		return api.WhereHunk
	case nearest <= triageNear:
		return api.WhereNear
	default:
		return api.WhereFile
	}
}

// resolveDir resolves the symbolic links in the directory of an absolute path, as the root is
// resolved: a reviewer may name the checkout through a link. Only the directories that exist are
// resolved, because the path of a removed file is a finding too, and the last element stays as it
// is: a link in the tree is a path of its own for git.
func resolveDir(file string) string {
	if !filepath.IsAbs(file) {
		return file
	}

	file = filepath.Clean(file)

	// Walk up by cutting the string, so that a long path of directories that do not exist costs
	// one lookup per directory and no rebuilt path.
	for end := strings.LastIndexByte(file, filepath.Separator); end > 0; end = strings.LastIndexByte(file[:end], filepath.Separator) {
		if resolved, err := filepath.EvalSymlinks(file[:end]); err == nil {
			return filepath.Join(resolved, file[end+1:])
		}
	}

	return file
}

// belowChanged says whether a parent directory of name is a changed path. That is a submodule with
// another commit: git names it alone, not the files the commit changed in it.
func belowChanged(changes map[string][]projcfg.LineRange, name string) bool {
	for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
		if _, changed := changes[dir]; changed {
			return true
		}
	}

	return false
}
