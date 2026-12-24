package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
)

// wantNote is the note of the project file of newLoopEnv.
const wantNote = ".aidevassist.toml is not trusted, so the daemon ignores what it sets for loop.backend. The user can approve the file with `aidevassist trust` in a terminal."

// notePaths are the endpoints behind the ten MCP tools.
var notePaths = []string{
	"/v1/explore", "/v1/delegate/gate", "/v1/delegate/rank", "/v1/delegate/judge", "/v1/delegate/size", "/v1/delegate/triage",
	"/v1/delegate/summarize", "/v1/delegate/draft", "/v1/delegate/run_task", "/v1/delegate/advise",
}

func (e *loopEnv) noteScope(session string) api.Scope {
	return api.Scope{ProjectDir: e.repo, Client: api.ClientMCP, PID: 7, SessionID: session}
}

// noteBody is a valid request of path; instructions only matter for the loop tools.
func noteBody(path string, scope api.Scope, instructions string) any {
	switch path {
	case "/v1/explore":
		return api.ExploreRequest{Scope: scope, Input: api.ExploreInput{Task: "find a", Lenses: []api.Lens{{ID: "l1", Kind: api.KindText, Query: "const a"}}}}
	case "/v1/delegate/gate":
		return api.DelegateRequest[api.GateInput]{Scope: scope, Input: sampleGate}
	case "/v1/delegate/rank":
		return api.DelegateRequest[api.RankInput]{Scope: scope, Input: sampleRank}
	case "/v1/delegate/judge":
		return api.DelegateRequest[api.JudgeInput]{Scope: scope, Input: sampleJudge}
	case "/v1/delegate/size":
		return api.DelegateRequest[api.SizeInput]{Scope: scope, Input: sampleSize}
	case "/v1/delegate/triage":
		return api.DelegateRequest[api.TriageInput]{Scope: scope, Input: sampleTriage}
	case "/v1/decide":
		return api.DelegateRequest[api.DecideInput]{Scope: scope, Input: sampleChoice}
	case "/v1/delegate/advise":
		return api.DelegateRequest[api.AdviseInput]{Scope: scope, Input: api.AdviseInput{Stage: api.StagePlan, Question: "q"}}
	default:
		return api.DelegateRequest[api.LoopInput]{Scope: scope, Input: api.LoopInput{Instructions: instructions}}
	}
}

// answerNote posts body to path, wants 200 and returns the answer's note; ok is false without the key.
func (e *loopEnv) answerNote(t *testing.T, path string, body any) (note string, ok bool) {
	t.Helper()

	code, raw := e.post(t, path, body)
	if code != http.StatusOK {
		t.Fatalf("%s: status %d: %s", path, code, raw)
	}

	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%s: answer %s: %v", path, raw, err)
	}

	v, ok := out["note"]
	note, _ = v.(string)

	return note, ok
}

// tellsNote wants the answer of path to carry the note.
func (e *loopEnv) tellsNote(t *testing.T, path string, scope api.Scope) {
	t.Helper()

	if note, _ := e.answerNote(t, path, noteBody(path, scope, "add a test")); note != wantNote {
		t.Errorf("%s (session %q, pid %d): note %q, want %q", path, scope.SessionID, scope.PID, note, wantNote)
	}
}

// tellsNothing wants the answer of path to have no note key. Its instructions differ from those of
// tellsNote: run_task refuses an identical repeat.
func (e *loopEnv) tellsNothing(t *testing.T, path string, scope api.Scope) {
	t.Helper()

	if note, ok := e.answerNote(t, path, noteBody(path, scope, "add another test")); ok {
		t.Errorf("%s (session %q, pid %d): note %q, want none", path, scope.SessionID, scope.PID, note)
	}
}

func TestTrustNoteOnTheFirstAnswerOfEveryTool(t *testing.T) {
	e := newLoopEnv(t, true)

	for _, path := range notePaths {
		scope := e.noteScope(path)
		e.tellsNote(t, path, scope)
		e.tellsNothing(t, path, scope)
	}
}

func TestTrustNoteOncePerSessionAcrossTools(t *testing.T) {
	e := newLoopEnv(t, true)
	one := e.noteScope("s1")

	e.tellsNote(t, "/v1/delegate/gate", one)
	e.tellsNothing(t, "/v1/delegate/rank", one)
	e.tellsNothing(t, "/v1/explore", one)

	// A reload keeps the memory.
	e.d.reload()
	e.tellsNothing(t, "/v1/delegate/gate", one)

	e.tellsNote(t, "/v1/delegate/gate", e.noteScope("s2"))
}

func TestTrustNoteAgainForChangedFileContent(t *testing.T) {
	e := newLoopEnv(t, true)
	file := filepath.Join(e.repo, ".aidevassist.toml")
	scope := e.noteScope("s1")

	e.tellsNote(t, "/v1/delegate/gate", scope)

	writeFile(t, file, loopProjectFile+"\n")
	e.tellsNote(t, "/v1/delegate/gate", scope)
	e.tellsNothing(t, "/v1/delegate/gate", scope)

	// The session was already told about the first content.
	writeFile(t, file, loopProjectFile)
	e.tellsNothing(t, "/v1/delegate/gate", scope)
}

func TestTrustNoteNotForATrustedFile(t *testing.T) {
	e := newLoopEnv(t, true)
	e.grant(t)

	e.tellsNothing(t, "/v1/delegate/gate", e.noteScope("s1"))
}

func TestTrustNoteNotForATuningOnlyFile(t *testing.T) {
	e := newLoopEnv(t, true)
	writeFile(t, filepath.Join(e.repo, ".aidevassist.toml"), "[explore]\ntokens_per_lens = 400\n")

	e.tellsNothing(t, "/v1/delegate/gate", e.noteScope("s1"))
}

func TestTrustNoteWithAnUnreadableTrustStore(t *testing.T) {
	e := newLoopEnv(t, true)
	writeFile(t, e.trustPath, "not a trust store")

	e.tellsNote(t, "/v1/delegate/gate", e.noteScope("s1"))
}

func TestTrustNoteNotUsedUpByAFailedCall(t *testing.T) {
	e := newLoopEnv(t, true)
	scope := e.noteScope("s1")

	code, raw := e.post(t, "/v1/delegate/gate", api.DelegateRequest[api.GateInput]{Scope: scope, Input: api.GateInput{Question: " ", Text: "t"}})
	if code != http.StatusBadRequest || decodeErr(t, raw).Code != api.CodeBadRequest {
		t.Fatalf("blank question: status %d: %s", code, raw)
	}

	e.tellsNote(t, "/v1/delegate/gate", scope)
}

func TestTrustNoteNotOnDecide(t *testing.T) {
	e := newLoopEnv(t, true)
	scope := e.noteScope("s1")

	e.tellsNothing(t, "/v1/decide", scope)
	e.tellsNote(t, "/v1/delegate/gate", scope)
}

func TestNoteTrustNamesKeysOnlyAndForgetsACanceledCall(t *testing.T) {
	e := newLoopEnv(t, true)

	entry := func(key, source string) api.ConfigEntry {
		return api.ConfigEntry{Key: key, Value: "FILE-VALUE", Source: source, Requested: "FILE-REQUEST", Note: "STORE-ERROR"}
	}
	eff := &api.EffectiveConfig{
		File: filepath.Join(e.repo, ".aidevassist.toml"), FileSHA256: "abc", CommonDir: filepath.Join(e.repo, ".git"),
		Entries: []api.ConfigEntry{
			entry("loop.backend", api.SourceProjectUntrusted),
			entry("explore.tokens_per_lens", api.SourceProject),
			entry("other.key", api.SourceProjectUntrusted),
		},
	}
	scope := e.noteScope("s1")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var note string

	e.d.noteTrust(ctx, scope, eff, &note)
	e.d.noteTrust(context.Background(), scope, eff, nil)

	if note != "" || len(e.d.trustNoted.at) != 0 {
		t.Fatalf("canceled call or answer without the field: note %q, %d remembered", note, len(e.d.trustNoted.at))
	}

	e.d.noteTrust(context.Background(), scope, eff, &note)

	const want = ".aidevassist.toml is not trusted, so the daemon ignores what it sets for loop.backend, other.key. The user can approve the file with `aidevassist trust` in a terminal."
	if note != want {
		t.Errorf("note %q, want %q", note, want)
	}
}

func TestTrustNoteReturnsAfterTheWindow(t *testing.T) {
	e := newLoopEnv(t, true)

	if e.d.trustNoted.keep != trustNoteKeep || trustNoteKeep != 24*time.Hour {
		t.Fatalf("keep = %v, trustNoteKeep = %v; want 24h", e.d.trustNoted.keep, trustNoteKeep)
	}

	now := time.Now()
	e.d.trustNoted.now = func() time.Time { return now }
	scope := e.noteScope("s1")

	e.tellsNote(t, "/v1/delegate/gate", scope)

	// Each affected answer extends the window.
	for range 2 {
		now = now.Add(trustNoteKeep - time.Second)
		e.tellsNothing(t, "/v1/delegate/gate", scope)
	}

	now = now.Add(trustNoteKeep)
	e.tellsNote(t, "/v1/delegate/gate", scope)
}

func TestTrustNoteByPIDWithoutASessionID(t *testing.T) {
	e := newLoopEnv(t, true)
	scope := e.noteScope("")

	e.tellsNote(t, "/v1/delegate/gate", scope)
	e.tellsNothing(t, "/v1/delegate/gate", scope)

	scope.PID = 8
	e.tellsNote(t, "/v1/delegate/gate", scope)
}

func TestTrustNoteEveryTimeWithoutAnySessionIdentity(t *testing.T) {
	e := newLoopEnv(t, true)
	scope := e.noteScope("")
	scope.PID = 0

	e.tellsNote(t, "/v1/delegate/gate", scope)
	e.tellsNote(t, "/v1/delegate/gate", scope)
}
