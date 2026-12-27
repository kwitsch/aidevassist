package daemon

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/gittest"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/loop"
)

// clockedHandBacks returns a memory whose time the test sets through the returned pointer.
func clockedHandBacks() (*handBacks, *time.Time) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	h := newHandBacks(handBackKeep)
	h.now = func() time.Time { return now }

	return h, &now
}

func TestHandBackWindow(t *testing.T) {
	if handBackKeep != 30*time.Minute {
		t.Errorf("handBackKeep = %v", handBackKeep)
	}

	h, now := clockedHandBacks()
	start := *now
	id := handBackID{1}

	if h.seen(id) {
		t.Fatal("seen before add")
	}

	h.add(id)

	// Asking does not extend the window: the entry expires although it was asked for just before.
	for _, c := range []struct {
		after time.Duration
		want  bool
	}{
		{0, true},
		{handBackKeep - time.Second, true},
		{handBackKeep, false},
	} {
		*now = start.Add(c.after)

		if got := h.seen(id); got != c.want {
			t.Errorf("seen %v after add = %v, want %v", c.after, got, c.want)
		}
	}

	h.add(handBackID{2})

	if len(h.at) != 1 {
		t.Errorf("%d entries, want the expired one dropped", len(h.at))
	}
}

func TestHandBackSizeBound(t *testing.T) {
	if handBackMax != 256 {
		t.Errorf("handBackMax = %d", handBackMax)
	}

	h, now := clockedHandBacks()
	ids := make([]handBackID, handBackMax+1)

	for i := range ids {
		ids[i] = handBackID{byte(i), byte(i >> 8)}
		*now = now.Add(time.Second)
		h.add(ids[i])
	}

	if len(h.at) != handBackMax {
		t.Errorf("%d entries, want %d", len(h.at), handBackMax)
	}

	if h.seen(ids[0]) {
		t.Error("the oldest entry is still there")
	}

	if !h.seen(ids[1]) || !h.seen(ids[handBackMax]) {
		t.Error("a newer entry is gone")
	}
}

func TestHandBackKey(t *testing.T) {
	scope := api.Scope{SessionID: "s1", PID: 7, ProjectDir: "/repo", Client: api.ClientMCP}
	req := loop.Request{Prompt: "add a test", Files: []string{"a.go", "b.go"}, Subagent: true}

	key := func(scope api.Scope, commonDir string, req loop.Request) handBackID {
		t.Helper()

		id, ok := handBackKey(scope, commonDir, req)
		if !ok {
			t.Fatalf("handBackKey(%+v, %q, %+v): not tracked", scope, commonDir, req)
		}

		return id
	}

	base := key(scope, "/repo/.git", req)

	reordered := req
	reordered.Files = []string{"b.go", "a.go", "b.go"}

	if key(scope, "/repo/.git", reordered) != base {
		t.Error("order or duplicates of the files changed the id")
	}

	if !slices.Equal(reordered.Files, []string{"b.go", "a.go", "b.go"}) {
		t.Errorf("handBackKey changed the request's files: %v", reordered.Files)
	}

	same := scope
	same.PID, same.ProjectDir, same.Client = 8, "/repo-wt", api.ClientCLI

	if key(same, "/repo/.git", req) != base {
		t.Error("pid, project directory or client changed the id of a session with an id")
	}

	other := scope
	other.SessionID = "s2"
	prompt := req
	prompt.Prompt = "add a test "
	files := req
	files.Files = []string{"a.go"}

	for name, id := range map[string]handBackID{
		"session":    key(other, "/repo/.git", req),
		"repository": key(scope, "/other/.git", req),
		"prompt":     key(scope, "/repo/.git", prompt),
		"file set":   key(scope, "/repo/.git", files),
	} {
		if id == base {
			t.Errorf("another %s gives the same id", name)
		}
	}

	// Without a session id the process is the session.
	if key(api.Scope{PID: 7}, "/repo/.git", req) == key(api.Scope{PID: 8}, "/repo/.git", req) {
		t.Error("two processes without a session id give the same id")
	}

	draft := req
	draft.Subagent = false

	for name, c := range map[string]struct {
		scope api.Scope
		req   loop.Request
	}{
		"no session and no pid": {api.Scope{}, req},
		"not run_task":          {scope, draft},
	} {
		if _, ok := handBackKey(c.scope, "/repo/.git", c.req); ok {
			t.Errorf("%s: tracked", name)
		}
	}
}

// handsBack posts body to run_task and wants the hand-back (route claude, reason subagent).
func (e *loopEnv) handsBack(t *testing.T, body any) {
	t.Helper()

	code, raw := e.post(t, "/v1/delegate/run_task", body)
	if out := decodeOut(t, raw); code != http.StatusOK || out.Route != loop.RouteClaude || out.Reason != "subagent" {
		t.Errorf("status %d, answer %s; want the hand-back", code, raw)
	}
}

// refusesRepeat posts body to run_task and wants the refusal of a repeated task.
func (e *loopEnv) refusesRepeat(t *testing.T, body any) {
	t.Helper()

	const want = "run_task: this task was already handed back to this session: do the work yourself with your own tools and do not call run_task for it again"

	code, raw := e.post(t, "/v1/delegate/run_task", body)
	if got := decodeErr(t, raw); code != http.StatusForbidden || got.Code != api.CodeScope || got.Message != want {
		t.Errorf("status %d, answer %s; want 403 %s %q", code, raw, api.CodeScope, want)
	}
}

func TestServeRunTaskRefusesARepeatedHandBack(t *testing.T) {
	e := newLoopEnv(t, true)
	body := loopBody(e.repo, "add a test", "a.ts")

	e.handsBack(t, body)
	e.refusesRepeat(t, body)

	// A worktree of the repository is the same repository.
	worktree := filepath.Join(t.TempDir(), "wt")
	gittest.Run(t, e.repo, "worktree", "add", "-q", worktree)
	e.refusesRepeat(t, loopBody(worktree, "add a test", "a.ts"))

	other := loopBody(e.repo, "add a test", "a.ts")
	other.Scope.SessionID = "another-session"

	e.handsBack(t, loopBody(e.repo, "add another test", "a.ts"))
	e.handsBack(t, loopBody(e.repo, "add a test"))
	e.handsBack(t, other)

	if e.claudeRan() {
		t.Error("claude started for run_task")
	}

	if n := e.hits.Load(); n != 0 {
		t.Errorf("[llm] got %d requests, want 0", n)
	}

	// Only run_task is remembered. summarize starts the claude stand-in, so it comes last.
	for range 2 {
		if code, raw := e.post(t, "/v1/delegate/summarize", body); code != http.StatusOK {
			t.Errorf("summarize: status %d: %s", code, raw)
		}
	}
}

func TestServeRunTaskAllowsARepeatAfterTheWindow(t *testing.T) {
	e := newLoopEnv(t, true)
	now := time.Now()
	e.d.handBacks.now = func() time.Time { return now }
	body := loopBody(e.repo, "add a test", "a.ts")

	e.handsBack(t, body)

	now = now.Add(handBackKeep - time.Second)
	e.refusesRepeat(t, body)

	now = now.Add(time.Second)
	e.handsBack(t, body)
	e.refusesRepeat(t, body)
}

func TestServeRunTaskRepeatsAnAcceptedExternalTask(t *testing.T) {
	e := newLoopEnv(t, true)
	e.grant(t)
	body := loopBody(e.repo, "add a test", "a.ts")

	for range 2 {
		code, raw := e.post(t, "/v1/delegate/run_task", body)
		if out := decodeOut(t, raw); code != http.StatusOK || out.Route != "" || out.Path == "" {
			t.Fatalf("status %d, answer %s; want the external answer", code, raw)
		}
	}

	if n := e.hits.Load(); n != 2 {
		t.Errorf("[llm] got %d requests, want 2", n)
	}
}

func TestServeRunTaskRefusesARepeatAfterAFailedExternalAttempt(t *testing.T) {
	e := newLoopEnv(t, true)
	e.grant(t)
	e.llmFail.Store(true)
	body := loopBody(e.repo, "add a test", "a.ts")

	code, raw := e.post(t, "/v1/delegate/run_task", body)
	if out := decodeOut(t, raw); code != http.StatusOK || out.Route != loop.RouteClaude || out.Reason != "subagent" || out.Fallback != "llm_failed" {
		t.Fatalf("status %d, answer %s; want the hand-back after llm_failed", code, raw)
	}

	e.refusesRepeat(t, body)

	if n := e.hits.Load(); n != 1 {
		t.Errorf("[llm] got %d requests, want 1: a repeat sends nothing", n)
	}
}

// A caller that gave up received nothing, so its task is not remembered.
func TestRunLoopForgetsACanceledCall(t *testing.T) {
	e := newLoopEnv(t, true)
	e.grant(t)

	scope := api.Scope{ProjectDir: e.repo, SessionID: "s1"}
	req := loop.Request{Prompt: runTaskLead + "add a test", Files: []string{"a.ts"}, Subagent: true}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	e.llmHook.Store(func(r *http.Request) {
		cancel()
		<-r.Context().Done()
	})

	out, err := e.d.runLoop(ctx, "run_task", scope, req)
	if err != nil || out.Route != loop.RouteClaude || out.Reason != "canceled" {
		t.Fatalf("canceled call = %+v, %v; want route claude with reason canceled", out, err)
	}

	e.llmHook.Store(func(*http.Request) {})

	out, err = e.run(t, "run_task", scope, req)
	if err != nil || out.Route != "" || out.Path == "" {
		t.Fatalf("next call = %+v, %v; want it to run", out, err)
	}
}

func TestHandBackFirst(t *testing.T) {
	h, _ := clockedHandBacks()

	if !h.first(handBackID{1}) {
		t.Fatal("the first call is not new")
	}

	if h.first(handBackID{1}) {
		t.Error("the second call is new")
	}

	if !h.first(handBackID{2}) {
		t.Error("another id is not new")
	}
}

func TestHandBackFirstSlidesTheWindow(t *testing.T) {
	h, now := clockedHandBacks()
	h.keep = time.Hour
	id := handBackID{1}
	h.first(id)

	// Each call comes just before the end of the window that the one before it opened.
	for range 2 {
		*now = now.Add(h.keep - time.Second)

		if h.first(id) {
			t.Fatal("new although asked for within the window")
		}
	}

	*now = now.Add(h.keep)

	if !h.first(id) {
		t.Error("still known after a gap of the whole window")
	}
}

func TestHandBackFirstOnAStoredIDEvictsNothing(t *testing.T) {
	h, now := clockedHandBacks()
	ids := make([]handBackID, handBackMax)

	for i := range ids {
		ids[i] = handBackID{byte(i), byte(i >> 8)}
		*now = now.Add(time.Second)
		h.first(ids[i])
	}

	*now = now.Add(time.Second)

	if h.first(ids[handBackMax-1]) {
		t.Error("a stored id is new")
	}

	if len(h.at) != handBackMax || !h.seen(ids[0]) {
		t.Errorf("%d entries, oldest kept = %v; want nothing evicted", len(h.at), h.seen(ids[0]))
	}
}

func TestHandBackFirstIsAtomic(t *testing.T) {
	h := newHandBacks(handBackKeep)

	var (
		wg     sync.WaitGroup
		firsts atomic.Int32
	)

	for range 64 {
		wg.Go(func() {
			if h.first(handBackID{1}) {
				firsts.Add(1)
			}
		})
	}

	wg.Wait()

	if n := firsts.Load(); n != 1 {
		t.Errorf("%d callers were first, want exactly 1", n)
	}
}

// reserve takes an id for a call that is about to run; forget gives it back when nothing was handed
// back. Unlike first, a refused reserve leaves the window alone.
func TestHandBackReserve(t *testing.T) {
	h, now := clockedHandBacks()
	start := *now
	id := handBackID{1}

	if !h.reserve(id) {
		t.Fatal("the first reserve was refused")
	}

	if h.reserve(id) || !h.seen(id) {
		t.Error("a reserved id was reserved again")
	}

	h.forget(id)

	if h.seen(id) || !h.reserve(id) {
		t.Error("a forgotten id is still remembered")
	}

	*now = start.Add(handBackKeep - time.Second)

	if h.reserve(id) {
		t.Error("reserved again inside the window")
	}

	*now = start.Add(handBackKeep)

	if !h.reserve(id) {
		t.Error("the refused reserve extended the window")
	}

	h.forget(handBackID{2}) // an id that is not stored
}

func TestHandBackReserveIsAtomic(t *testing.T) {
	h := newHandBacks(handBackKeep)

	var (
		wg       sync.WaitGroup
		reserved atomic.Int32
	)

	for range 64 {
		wg.Go(func() {
			if h.reserve(handBackID{1}) {
				reserved.Add(1)
			}
		})
	}

	wg.Wait()

	if n := reserved.Load(); n != 1 {
		t.Errorf("%d callers reserved the id, want exactly 1", n)
	}
}

// Two identical run_task calls at once: one runs and is handed back, the other is refused like a
// repeat, although the first has not answered yet.
func TestRunLoopRefusesTheSameTaskWhileItRuns(t *testing.T) {
	e := newLoopEnv(t, true)
	e.grant(t)
	e.llmFail.Store(true)

	scope := api.Scope{ProjectDir: e.repo, SessionID: "s1"}
	req := loop.Request{Prompt: runTaskLead + "add a test", Files: []string{"a.ts"}, Subagent: true}

	entered, release := make(chan struct{}, 2), make(chan struct{})
	t.Cleanup(func() { close(release) })
	e.llmHook.Store(func(*http.Request) {
		entered <- struct{}{}

		<-release
	})

	type answer struct {
		out *api.LoopOutput
		err error
	}

	call := func() <-chan answer {
		done := make(chan answer, 1)

		go func() {
			out, err := e.run(t, "run_task", scope, req)
			done <- answer{out, err}
		}()

		return done
	}

	first := call()

	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the first call did not reach the external model")
	}

	second := call()

	select {
	case <-entered:
		t.Fatal("the same task ran twice at once")
	case got := <-second:
		var reqErr *requestError
		if !errors.As(got.err, &reqErr) || reqErr.code != api.CodeScope || !strings.Contains(reqErr.message, "already handed back") {
			t.Errorf("second call = %+v, %v; want the refusal of a repeat", got.out, got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the second call did not answer")
	}

	release <- struct{}{}

	if got := <-first; got.err != nil || got.out.Route != loop.RouteClaude || got.out.Reason != "subagent" {
		t.Errorf("first call = %+v, %v; want the hand-back", got.out, got.err)
	}

	if _, err := e.run(t, "run_task", scope, req); err == nil {
		t.Error("the task ran again after its hand-back")
	}
}

// A call that fails hands nothing back, so its reservation must not refuse the next attempt.
func TestRunLoopForgetsAFailedCall(t *testing.T) {
	e := newLoopEnv(t, true)
	scope := api.Scope{ProjectDir: e.repo, SessionID: "s1"}
	req := loop.Request{Prompt: runTaskLead + "add a test", Files: []string{"../outside"}, Subagent: true}

	for i := range 2 {
		if _, err := e.run(t, "run_task", scope, req); !errors.Is(err, loop.ErrInvalidRequest) {
			t.Fatalf("call %d: %v, want the invalid request", i, err)
		}
	}
}

func TestSessionPIDAndDigest(t *testing.T) {
	if got := sessionPID(api.Scope{PID: 7}); got != 7 {
		t.Errorf("without a session id: %d, want 7", got)
	}

	if got := sessionPID(api.Scope{SessionID: "s", PID: 7}); got != 0 {
		t.Errorf("with a session id: %d, want 0", got)
	}

	if digest("ab", "c") == digest("a", "bc") {
		t.Error("the fields run into each other")
	}

	x, y := digest("a", "b"), digest("a", "b")
	if x != y {
		t.Error("the same fields give two digests")
	}
}

// A route answer of run_task is remembered for the same window as every other hand-back.
func TestServeRunTaskRemembersARouteAnswerForTheWindow(t *testing.T) {
	e := newLoopEnv(t, true)
	e.routeBackend(t)

	now := time.Now()
	e.d.handBacks.now = func() time.Time { return now }
	body := loopBody(e.repo, "add a test", "a.ts")
	routes := func() {
		t.Helper()

		code, raw := e.post(t, "/v1/delegate/run_task", body)
		if out := decodeOut(t, raw); code != http.StatusOK || out.Route != loop.RouteClaude || out.Reason != "policy" {
			t.Errorf("status %d, answer %s; want the route answer", code, raw)
		}
	}

	routes()

	now = now.Add(handBackKeep - time.Second)
	e.refusesRepeat(t, body)

	now = now.Add(time.Second)
	routes()
}
