package daemon

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

// trustNoteKeep is how long after its last affected answer a session counts as told.
const trustNoteKeep = 24 * time.Hour

// noteOf returns the note field of a decision tool's answer, nil for an answer without one.
func noteOf(out any) *string {
	switch o := out.(type) {
	case *api.GateOutput:
		return &o.Note
	case *api.RankOutput:
		return &o.Note
	case *api.JudgeOutput:
		return &o.Note
	case *api.SizeOutput:
		return &o.Note
	}

	return nil
}

// noteTrust puts the trust note into note, the field of an answer that is about to be sent. The note
// holds fixed words, the project file's name and the names of the ignored keys, never anything else
// of the file, which the repository controls. A session is told once per file content.
func (d *Daemon) noteTrust(ctx context.Context, scope api.Scope, eff *api.EffectiveConfig, note *string) {
	// Nothing is remembered for an answer without the field or for a caller that gave up.
	if note == nil || ctx.Err() != nil {
		return
	}

	var keys []string

	for _, e := range eff.Entries {
		if e.Source == api.SourceProjectUntrusted {
			keys = append(keys, e.Key)
		}
	}

	if len(keys) == 0 {
		return
	}

	// A scope that names neither a session nor a process cannot be remembered.
	pid := sessionPID(scope)
	if (scope.SessionID != "" || pid > 0) && !d.trustNoted.first(digest(scope.SessionID, strconv.Itoa(pid), eff.CommonDir, eff.FileSHA256)) {
		return
	}

	*note = fmt.Sprintf("%s is not trusted, so the daemon ignores what it sets for %s. The user can approve the file with `aidevassist trust` in a terminal.",
		filepath.Base(eff.File), strings.Join(keys, ", "))
}
