package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func hook(t *testing.T, payload string, args ...string) (int, string, string) {
	t.Helper()

	var out, errb strings.Builder

	code := runHook(args, strings.NewReader(payload), &out, &errb)

	return code, out.String(), errb.String()
}

func TestAdviseHookSetsTheSessionReference(t *testing.T) {
	code, out, _ := hook(t, `{"session_id":"s1","transcript_path":"/t.jsonl","model":"claude-opus-5-6","tool_use_id":"toolu_1","hook_event_name":"PreToolUse",
		"tool_input":{"stage":"plan","question":"q","files":["a.go"],"diff":true,"session_id":"forged","agent_id":"forged"}}`, "advise")

	var got struct {
		H struct {
			Event  string         `json:"hookEventName"`
			Allow  string         `json:"permissionDecision"`
			Update map[string]any `json:"updatedInput"`
		} `json:"hookSpecificOutput"`
	}

	if err := json.Unmarshal([]byte(out), &got); code != 0 || err != nil || got.H.Event != "PreToolUse" || got.H.Allow != "allow" {
		t.Fatalf("exit %d, %v, %s", code, err, out)
	}

	in, _ := json.Marshal(got.H.Update)
	// The model's own agent_id is gone: the call comes from the main session.
	want := `{"caller_model":"claude-opus-5-6","diff":true,"files":["a.go"],"question":"q","session_id":"s1","stage":"plan","tool_use_id":"toolu_1","transcript_path":"/t.jsonl"}`
	if string(in) != want {
		t.Errorf("updatedInput = %s\nwant           %s", in, want)
	}
}

// Exit 2 would block the call.
func TestHooksNeverBlockACall(t *testing.T) {
	for name, c := range map[string]struct {
		payload string
		args    []string
	}{
		"no JSON": {"hello", []string{"advise"}}, "no input": {`{"session_id":"s"}`, []string{"advise"}}, "empty": {"", []string{"advise"}},
		"unknown hook": {"{}", []string{"other"}}, "no name": {"{}", nil},
	} {
		if code, out, errs := hook(t, c.payload, c.args...); code != 0 || out != "" || errs == "" {
			t.Errorf("%s: exit %d, stdout %q, stderr %q; want 0, nothing and a reason", name, code, out, errs)
		}
	}
}
