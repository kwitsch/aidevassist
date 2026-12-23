package daemon

import (
	"slices"
	"testing"
	"time"

	"github.com/kwitsch/aidevassist/services/aidevassist/internal/api"
	"github.com/kwitsch/aidevassist/services/aidevassist/internal/loop"
)

// clockedHandBacks returns a memory whose time the test sets through the returned pointer.
func clockedHandBacks() (*handBacks, *time.Time) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	h := newHandBacks()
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
