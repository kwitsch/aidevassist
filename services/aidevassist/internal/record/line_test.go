package record

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestScanTextHoldsRawBytesAndDecodedLines(t *testing.T) {
	request := `{"api_key":"first","api_key":"sec\u0072et","n":5,"list":["x",{"inner":"y"}]}`

	j := finished(t, Entry{Request: json.RawMessage(request), Response: json.RawMessage(`not json`)}, func(ctx context.Context, _ *Call) {
		Step(ctx, "child", map[string]any{"stdout": `{"password":"p<w","deep":"[\"{\\\"token\\\":\\\"t\\\"}\"]"}` + "\n", "ms": 1})
		Guard(ctx, "guarded text")
	})

	text, ok := j.scanText()
	if !ok {
		t.Fatal("the scan text is over its bound")
	}

	for _, want := range []string{request, "\nnot json\n", "api_key: first\n", "api_key: secret\n", "\nn\n", "\nlist\n", "\nx\n", "inner: y\n", "password: p<w\n", "token: t\n", "guarded text"} {
		if !strings.Contains(text, want) {
			t.Errorf("the scan text lacks %q:\n%s", want, text)
		}
	}

	if m, line := decoded(t, j, ""); strings.Contains(line, "guarded text") || m["request"].(map[string]any)["api_key"] != "secret" || m["response"] != "not json" {
		t.Errorf("line = %s, want the last duplicate member, a string for the broken body and no guarded text", line)
	}
}

func TestLongStringsAreCutAtARune(t *testing.T) {
	long := strings.Repeat("a", maxValue-1) + "é tail"

	raw, err := json.Marshal(map[string]any{"text": long, "list": []string{long}})
	if err != nil {
		t.Fatal(err)
	}

	m, _ := decoded(t, finished(t, Entry{Request: raw, Response: json.RawMessage(`"` + strings.Repeat("b", maxValue) + `"`)}, nil), "")

	got := m["request"].(map[string]any)["text"].(string)
	if len(got) != maxValue-1 || !utf8.ValidString(got) || m["truncated"] != true {
		t.Errorf("%d bytes, truncated %v", len(got), m["truncated"])
	}

	if len(m["response"].(string)) != maxValue {
		t.Error("a value of exactly the limit was cut")
	}
}

func manyStrings(t *testing.T, n int) json.RawMessage {
	t.Helper()

	list := make([]string, n)
	for i := range list {
		list[i] = strings.Repeat("s", 60_000)
	}

	raw, err := json.Marshal(map[string]any{"list": list})
	if err != nil {
		t.Fatal(err)
	}

	return raw
}

func TestALongLineLosesStepsThenResponseThenRequest(t *testing.T) {
	half, whole := manyStrings(t, 9), manyStrings(t, 18)

	marked := func(v any) bool {
		m, ok := v.(map[string]any)

		return ok && m["omittedBytes"] != nil
	}

	j := finished(t, Entry{Request: half, Response: json.RawMessage(`{}`)}, func(ctx context.Context, _ *Call) {
		Step(ctx, "one", half)
		Step(ctx, "two", half)
	})
	m, _ := decoded(t, j, "")

	// The first step still does not fit beside the request.
	steps := m["steps"].([]any)
	if !marked(steps[1]) || !marked(steps[0]) || marked(m["request"]) || marked(m["response"]) || m["truncated"] != true {
		t.Errorf("steps %v %v, request %v, response %v", marked(steps[0]), marked(steps[1]), marked(m["request"]), marked(m["response"]))
	}

	m, _ = decoded(t, finished(t, Entry{Request: half, Response: whole}, nil), "")
	if marked(m["request"]) || !marked(m["response"]) {
		t.Error("the response goes before the request")
	}

	m, _ = decoded(t, finished(t, Entry{Request: whole, Response: whole}, nil), "")
	if !marked(m["request"]) || !marked(m["response"]) {
		t.Error("both have to go")
	}
}

func TestTheCapKeepsTheSizesOfOmittedValues(t *testing.T) {
	big := strings.Repeat("b", MaxCaptured)
	response := json.RawMessage(`"` + big + `"`)

	m, _ := decoded(t, finished(t, Entry{Request: manyStrings(t, 18), Response: response}, func(ctx context.Context, _ *Call) {
		Step(ctx, "child", map[string]any{"stdout": big})
	}), "")

	step := m["steps"].([]any)[0].(map[string]any)
	got := m["response"].(map[string]any)

	if step["omittedBytes"] != float64(len(`{"stdout":""}`)+len(big)) || got["omittedBytes"] != float64(len(response)) {
		t.Errorf("step = %v, response = %v", step, got)
	}

	if m["request"].(map[string]any)["omittedBytes"] == nil {
		t.Error("the line was not too long")
	}
}

func TestAWithheldLineHoldsNoContent(t *testing.T) {
	j := finished(t, Entry{Tool: "gate", Status: 200, Ms: 9, Request: json.RawMessage(`"private"`), Response: json.RawMessage(`"private"`)}, func(ctx context.Context, _ *Call) {
		Step(ctx, "answer", map[string]any{"text": "private", "ms": 4})
	})

	m, line := decoded(t, j, "secret")
	if strings.Contains(line, "private") || m["withheld"] != "secret" || m["tool"] != "gate" || m["ms"] != 9.0 || m["request"] != nil || m["response"] != nil {
		t.Errorf("line = %s", line)
	}

	if step := m["steps"].([]any)[0].(map[string]any); len(step) != 2 || step["kind"] != "answer" || step["ms"] != 4.0 {
		t.Errorf("step = %v, want kind and ms only", step)
	}
}
