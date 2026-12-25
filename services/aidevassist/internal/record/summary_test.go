package record

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

const fixture = `{"v":1,"ts":"2026-12-25T10:00:00Z","tool":"gate","status":200,"ms":100,"request":{},"response":{"verdict":"accept"}}

{"v":1,"ts":"2026-12-25T10:00:01Z","tool":"gate","status":400,"code":"bad_request","ms":2,"response":{"error":{"code":"bad_request","message":"no text"}}}
{"v":1,"ts":"2026-12-25T10:00:02Z","tool":"explore","status":400,"code":"bad_request","ms":300,"truncated":true,"response":{"error":{"code":"bad_request","message":"no text"}}}
{"v":1,"ts":"2026-12-25T10:00:03Z","tool":"gate","rejected":true,"ms":0,"response":"gate: line one\nline two\u001b"}
{"v":1,"ts":"2026-12-25T10:00:04Z","tool":"unknown","rejected":true,"ms":0,"withheld":"secret"}
{"v":1,"ts":"2026-12-25T10:00:05Z","tool":"rank","status":502,"code":"upstream","ms":50,"withheld":"scan_failed"}
   
not json
{"a":1}
`

func TestSummarize(t *testing.T) {
	s, err := Summarize(strings.NewReader(fixture))
	if err != nil {
		t.Fatal(err)
	}

	got, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}

	want := `{"calls":{"explore":1,"gate":2,"rank":1},"errorCodes":{"bad_request":2,"upstream":1},"rejected":{"gate":1,"unknown":1},"p50Ms":50,"p95Ms":300,` +
		`"errorMessages":[{"message":"no text","count":2},{"message":"gate: line one\nline two\u001b","count":1}],"withheld":2,"truncated":1,"skipped":2}`
	if string(got) != want {
		t.Errorf("summary = %s\nwant      %s", got, want)
	}
}

func TestSummarizeNothing(t *testing.T) {
	s, err := Summarize(strings.NewReader("\n\n"))
	if err != nil {
		t.Fatal(err)
	}

	if got, _ := json.Marshal(s); string(got) != `{"calls":{},"errorCodes":{},"rejected":{},"p50Ms":0,"p95Ms":0,"errorMessages":[],"withheld":0,"truncated":0,"skipped":0}` {
		t.Errorf("summary = %s", got)
	}
}

func TestSummarizeSkipsAnOverLongLine(t *testing.T) {
	record := `{"v":1,"ts":"2026-12-25T10:00:00Z","tool":"gate","status":200,"ms":1}` + "\n"
	// Over the bound of obs.ReadLine, 4 MB.
	long := strings.Replace(record, `"tool":"gate"`, `"tool":"gate","request":"`+strings.Repeat("x", 4<<20)+`"`, 1)

	s, err := Summarize(strings.NewReader(long + record))
	if err != nil || s.Skipped != 1 || s.Calls["gate"] != 1 {
		t.Errorf("summary = %+v, %v; want one skipped and one call", s, err)
	}
}

func TestSummarizeKeepsTenMessages(t *testing.T) {
	var b strings.Builder
	for i := range 12 {
		fmt.Fprintf(&b, "{\"v\":1,\"ts\":\"2026-12-25T10:00:00Z\",\"tool\":\"gate\",\"rejected\":true,\"response\":\"m%02d\"}\n", 11-i)
	}

	s, err := Summarize(strings.NewReader(b.String()))
	if err != nil || len(s.ErrorMessages) != 10 || s.ErrorMessages[0].Message != "m00" || s.ErrorMessages[9].Message != "m09" {
		t.Errorf("messages = %+v, %v; want ten, ties by message", s.ErrorMessages, err)
	}
}

func TestSummaryTable(t *testing.T) {
	s := Summary{
		Calls: map[string]int{"gate": 2, "explore": 1}, ErrorCodes: map[string]int{"config": 1}, Rejected: map[string]int{"gate": 3}, P50Ms: 5, P95Ms: 9,
		ErrorMessages: []ErrorMessage{{Message: "gate: line one\nline two\t\x1b[31m", Count: 3}}, Withheld: 1, Truncated: 2, Skipped: 4,
	}

	var b strings.Builder
	if err := s.WriteTable(&b); err != nil {
		t.Fatal(err)
	}

	var rows []string
	for line := range strings.Lines(b.String()) {
		name, value, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		rows = append(rows, name+"="+strings.TrimLeft(value, " "))
	}

	want := []string{
		"calls.explore=1", "calls.gate=2", "errorCodes.config=1", "rejected.gate=3", "p50Ms=5", "p95Ms=9",
		`errorMessages.1=3 "gate: line one\nline two\t\x1b[31m"`, "withheld=1", "truncated=2", "skipped=4",
	}
	if strings.Join(rows, "|") != strings.Join(want, "|") {
		t.Errorf("rows = %q\nwant   %q", rows, want)
	}
}

type broken struct{}

var errBroken = errors.New("broken")

func (broken) Read([]byte) (int, error) { return 0, errBroken }

func TestSummarizeReturnsTheReadError(t *testing.T) {
	if _, err := Summarize(broken{}); !errors.Is(err, errBroken) {
		t.Errorf("err = %v", err)
	}
}
