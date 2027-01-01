package record

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
)

const uuid = "0a1b2c3d-1111-2222-3333-44445555ABCD"

// finished submits e with what f captured and returns the job.
func finished(t *testing.T, e Entry, f func(ctx context.Context, c *Call)) *job {
	t.Helper()

	c := NewCall()
	if f != nil {
		f(WithCall(context.Background(), c), c)
	}

	j, ok := c.finish(e)
	if !ok {
		t.Fatal("the call was finished before")
	}

	return j
}

// decoded is the line of j as a map.
func decoded(t *testing.T, j *job, withheld string) (map[string]any, string) {
	t.Helper()

	line, err := j.encode(withheld)
	if err != nil {
		t.Fatal(err)
	}

	var m map[string]any
	if err := json.Unmarshal(line, &m); err != nil {
		t.Fatalf("the line is not valid JSON: %v", err)
	}

	if len(line) > maxLine {
		t.Errorf("the line has %d bytes", len(line))
	}

	return m, string(line)
}

func TestStepAndGuardWithoutACallDoNothing(_ *testing.T) {
	Step(context.Background(), "child", map[string]any{"ms": 1})
	Guard(context.Background(), "text")
}

func TestStepEncodesAtOnceAndStopsAfterTheCall(t *testing.T) {
	data := map[string]any{"ms": 7, "text": "before"}

	c := NewCall()
	ctx := WithCall(context.Background(), c)
	Step(ctx, "answer", data)

	data["text"] = "after"

	j, _ := c.finish(Entry{Tool: "gate"})
	Step(ctx, "late", map[string]any{"text": "late"})
	Guard(ctx, "late guard")

	m, line := decoded(t, j, "")

	steps := m["steps"].([]any)
	if len(steps) != 1 || steps[0].(map[string]any)["kind"] != "answer" || steps[0].(map[string]any)["ms"] != 7.0 || !strings.Contains(line, "before") || strings.Contains(line, "after") {
		t.Errorf("line = %s", line)
	}

	if text, _ := j.scanText(); strings.Contains(text, "late") {
		t.Error("a step or a guarded text after the call reached the record")
	}

	if _, ok := c.finish(Entry{}); ok {
		t.Error("a call was finished twice")
	}
}

func TestConcurrentStepsAreAllKept(t *testing.T) {
	j := finished(t, Entry{Tool: "gate"}, func(ctx context.Context, _ *Call) {
		var wg sync.WaitGroup
		for range 50 {
			wg.Go(func() {
				Step(ctx, "child", map[string]any{"ms": 1})
				Guard(ctx, "g")
			})
		}

		wg.Wait()
	})

	if len(j.steps) != 50 || len(j.guards) != 50 {
		t.Errorf("%d steps and %d guarded texts, want 50 of each", len(j.steps), len(j.guards))
	}
}

func TestHeaderHoldsOnlyKnownNames(t *testing.T) {
	token := "ghp_" + strings.Repeat("a1B2", 9)

	for name, c := range map[string]struct {
		in   Entry
		want map[string]any
	}{
		"known":       {Entry{Tool: "run_task", Client: "mcp", Session: uuid}, map[string]any{"tool": "run_task", "client": "mcp", "session": uuid}},
		"lower case":  {Entry{Tool: "decide", Client: "cli", Session: strings.ToLower(uuid)}, map[string]any{"tool": "decide", "client": "cli", "session": strings.ToLower(uuid)}},
		"unknown":     {Entry{Tool: token, Client: token, Session: token}, map[string]any{"tool": "unknown", "client": nil, "session": nil}},
		"with a tail": {Entry{Tool: "gate", Session: uuid + "\n"}, map[string]any{"tool": "gate", "session": nil}},
		"long":        {Entry{Tool: "gate", Session: strings.Repeat("a", 2<<20), Client: strings.Repeat("b", 2<<20)}, map[string]any{"session": nil, "client": nil}},
		"opencode":    {Entry{Tool: "explore", Client: "mcp", Session: "ses_5f3aK2pQz"}, map[string]any{"client": "mcp", "session": "ses_5f3aK2pQz"}},
		"no opencode": {Entry{Tool: "explore", Session: "ses_free text"}, map[string]any{"session": nil}},
		"long id":     {Entry{Tool: "explore", Session: "ses_" + strings.Repeat("a", 65)}, map[string]any{"session": nil}},
	} {
		m, line := decoded(t, finished(t, c.in, nil), "")
		for field, want := range c.want {
			if m[field] != want {
				t.Errorf("%s: %s = %v, want %v", name, field, m[field], want)
			}
		}

		if strings.Contains(line, token) {
			t.Errorf("%s: the token is in the line", name)
		}
	}
}

func TestCodeComesFromAFailedResponseOnly(t *testing.T) {
	body := func(code string) json.RawMessage {
		return json.RawMessage(`{"error":{"code":"` + code + `","message":"m"}}`)
	}

	for name, c := range map[string]struct {
		in   Entry
		want any
	}{
		"error":        {Entry{Status: 422, Response: body("config")}, "config"},
		"success":      {Entry{Status: 200, Response: body("config")}, nil},
		"unknown code": {Entry{Status: 500, Response: body("ghp_secret")}, nil},
	} {
		if m, _ := decoded(t, finished(t, c.in, nil), "secret"); m["code"] != c.want {
			t.Errorf("%s: code = %v, want %v", name, m["code"], c.want)
		}
	}
}

func TestTheCapReplacesWholeValues(t *testing.T) {
	big := strings.Repeat("a", MaxCaptured)
	request, response := `{"text":"`+big+`"}`, `{"error":{"code":"config","message":"`+big+`"}}`

	j := finished(t, Entry{Tool: "gate", Session: uuid, Status: 422, Response: json.RawMessage(response)}, func(ctx context.Context, c *Call) {
		c.SetRequest([]byte(request))
		Step(ctx, "answer", map[string]any{"text": big, "ms": 3})
	})

	m, _ := decoded(t, j, "")
	if m["truncated"] != true || m["session"] != uuid || m["code"] != "config" {
		t.Errorf("header = %v", m)
	}

	if got := m["request"].(map[string]any)["omittedBytes"]; got != float64(len(request)) {
		t.Errorf("request = %v", got)
	}

	if got := m["response"].(map[string]any)["omittedBytes"]; got != float64(len(response)) {
		t.Errorf("response = %v", got)
	}

	step := m["steps"].([]any)[0].(map[string]any)
	if step["kind"] != "answer" || step["ms"] != 3.0 || step["omittedBytes"] == nil || step["text"] != nil {
		t.Errorf("step = %v", step)
	}

	if guarded := finished(t, Entry{}, func(ctx context.Context, _ *Call) { Guard(ctx, big+"a") }); !guarded.unscanned {
		t.Error("a guarded text over the cap was dropped without a word")
	}
}

// The marker a caller put into a step counts as a replacement too.
func TestAMarkerInAStepSetsTruncated(t *testing.T) {
	j := finished(t, Entry{}, func(ctx context.Context, _ *Call) {
		Step(ctx, "child", map[string]any{"stdout": Omitted{Bytes: 5}, "ms": 1})
	})

	if m, line := decoded(t, j, ""); m["truncated"] != true || !strings.Contains(line, `"stdout":{"omittedBytes":5}`) {
		t.Errorf("line = %s", line)
	}
}
