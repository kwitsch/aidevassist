# Plan: session data collection for the daemon

Goal: with `debug.collect = true` the daemon writes one JSON line per `POST` call (request, response, internal steps) to its state directory, scanned for secrets before the write; the session wrapper reports calls it refused itself; `aidevassist cli debug` summarizes the records. With the option off, which is the default, nothing changes.

Spec: `spec.md` (decided; this plan repeats what an implementer needs).

Conventions for every task:

- Go paths without a prefix are below `services/aidevassist/`. Go commands run in `services/aidevassist`; `git` commands run at the top of the checkout. The module path is `github.com/kwitsch/aidevassist/services/aidevassist`, written `MOD` in the import lists below: replace it.
- Write the test first, see it fail for the stated reason, then implement. No task needs TypeScript or a plugin change, and no task adds a module.
- `go test -race` may not run on the developer's machine; CI runs it. Use plain `go test` when it does not.
- Before each commit: `gofmt -l .` prints nothing, `go vet ./...` and `golangci-lint run` report nothing. Fix a finding; a `//nolint` needs its linter and a reason.
- Commit messages have no `Co-authored-by:` trailer and no `Generated with` footer. No task pushes, opens a pull request or switches the branch.
- Everything is English. No log line of the new code holds record content.

## Global Constraints

- `debug.collect` default: `false`.
- `debug.max_mb` default `100`, bounds 1 to 10000; 1 MB = 1048576 bytes.
- `debug.keep_days` default `30`, bounds 1 to 365.
- All three keys: class `Strict`.
- Directory: `$XDG_STATE_HOME/aidevassist/debug` (default `~/.local/state/aidevassist/debug`), mode 0700.
- Segment files: mode 0600, name `calls-<YYYYMMDDTHHMMSSZ>-<n>.jsonl`, time in UTC.
- Record format version `v`: `1`.
- Cut per text value after the scan: 65536 bytes.
- Cut per record (encoded line) after the scan: 1048576 bytes.
- Captured values per call before the scan: at most 16777216 bytes.
- Queue: at most 64 records and 33554432 bytes of uncut values.
- Segment limit: `max_mb / 10`, at least 1 MB; also ends when the UTC day changes.
- Shutdown flush limit: 2 s.
- Wrapper report time limit: 1 s; wait for outstanding reports when the MCP server ends: at most 1 s in total.
- Session id in the record header: only in UUID form, 8-4-4-4-12 hex digits, upper or lower case.
- Request body limit: `maxRequestBody` (1048576), also for `/v1/debug/rejected`.
- Dropped-record log: at most once a minute and at shutdown.
- Protocol number (`api.Protocol`): unchanged.
- No new module dependency.
- All text (code, docs, comments) in English.

## Verification toolchain

- Setup: `cd services/aidevassist && go mod download` (source: go.mod)
- Test: `cd services/aidevassist && go test -count=1 ./...` (CI adds -race)
- Lint: `cd services/aidevassist && go vet ./... && golangci-lint run` (golangci-lint 2.16.0 must be on PATH; it type-checks and also reports gofmt and goimports)
- Format check: none (Go formatting is part of Lint; Markdown is checked by dprint in CI, which is not installed here)
- Coverage: none

### Task 1: Configuration keys debug.*

Files: change `internal/config/schema.go`; test `internal/config/config_test.go`, `internal/projcfg/projcfg_test.go`.

Consumes: nothing. Produces: `debug.* keys` (`debug.collect` bool, `debug.max_mb` int64, `debug.keep_days` int64, read with `cfg.Bool` and `cfg.Int`).

Requirements: R1.1, R1.2; the listing part of R1.3 follows from the schema.

1. Append to `internal/config/config_test.go`:

   ```go
   func TestDebugKeys(t *testing.T) {
   	cfg, err := Load(filepath.Join(t.TempDir(), "absent.toml"))
   	if err != nil {
   		t.Fatal(err)
   	}

   	if cfg.Bool("debug.collect") || cfg.Int("debug.max_mb") != 100 || cfg.Int("debug.keep_days") != 30 {
   		t.Errorf("defaults = %v, %d, %d", cfg.Bool("debug.collect"), cfg.Int("debug.max_mb"), cfg.Int("debug.keep_days"))
   	}

   	for name, high := range map[string]int64{"debug.max_mb": 10000, "debug.keep_days": 365} {
   		k, _ := Lookup(name)
   		if k.Class != Strict || k.Min != 1 || k.Max != high {
   			t.Errorf("%s = %+v, want strict with bounds 1..%d", name, k, high)
   		}

   		for value, ok := range map[int64]bool{0: false, 1: true, high: true, high + 1: false} {
   			if err := InRange(k, value); (err == nil) != ok {
   				t.Errorf("%s = %d: %v", name, value, err)
   			}
   		}
   	}

   	if k, _ := Lookup("debug.collect"); k.Class != Strict || k.Kind != KindBool {
   		t.Errorf("debug.collect = %+v", k)
   	}
   }
   ```

2. In the table of `internal/projcfg/projcfg_test.go` that holds the row `"strict egress"` add:

   ```go
   "strict collect":    {"[debug]\ncollect = true\n", "debug.collect: strict key"},
   "strict max_mb":     {"[debug]\nmax_mb = 5\n", "debug.max_mb: strict key"},
   "strict keep_days":  {"[debug]\nkeep_days = 5\n", "debug.keep_days: strict key"},
   ```

3. Run `go test ./internal/config ./internal/projcfg`. Expected: `TestDebugKeys` panics or fails because the keys are unknown, the new rows fail with `unknown key`.
4. In `internal/config/schema.go`, directly after the row `daemon.drain_timeout_ms`, add:

   ```go
   {Name: "debug.collect", Class: Strict, Kind: KindBool, Default: false},
   {Name: "debug.max_mb", Class: Strict, Kind: KindInt, Default: int64(100), Min: 1, Max: 10000},
   {Name: "debug.keep_days", Class: Strict, Kind: KindInt, Default: int64(30), Min: 1, Max: 365},
   ```

5. Run `go test ./internal/config ./internal/projcfg ./internal/configui ./cmd/aidevassist`. Expected: `ok` for all four.
6. Commit: `git add services/aidevassist/internal/config services/aidevassist/internal/projcfg && git commit -m "Configuration keys debug.collect, debug.max_mb and debug.keep_days"`.

### Task 2: Export obs.Percentile and obs.ReadLine

Files: change `internal/obs/report.go`; test `internal/obs/report_test.go`.

Consumes: nothing. Produces: `obs.Percentile`, signature `Percentile(v []int64, p float64) int64`; `obs.ReadLine`, signature `ReadLine(br *bufio.Reader, buf []byte) (line []byte, long bool, err error)`.

Requirement: R8.4, first half.

1. Append to `internal/obs/report_test.go` (add `bufio` and `io` to its imports):

   ```go
   func TestPercentileIsNearestRank(t *testing.T) {
   	if got := Percentile(nil, 0.5); got != 0 {
   		t.Errorf("empty set = %d, want 0", got)
   	}

   	if p50, p95 := Percentile([]int64{30, 10, 20}, 0.5), Percentile([]int64{30, 10, 20}, 0.95); p50 != 20 || p95 != 30 {
   		t.Errorf("p50 %d, p95 %d; want 20 and 30", p50, p95)
   	}
   }

   func TestReadLineReturnsTheLastLineWithEOF(t *testing.T) {
   	br := bufio.NewReader(strings.NewReader("a\nb"))

   	if line, long, err := ReadLine(br, nil); string(line) != "a" || long || err != nil {
   		t.Errorf("first line = %q, %v, %v", line, long, err)
   	}

   	if line, long, err := ReadLine(br, nil); string(line) != "b" || long || !errors.Is(err, io.EOF) {
   		t.Errorf("last line = %q, %v, %v", line, long, err)
   	}
   }
   ```

2. Run `go test ./internal/obs`. Expected: build failure, `undefined: Percentile` and `undefined: ReadLine`.
3. In `internal/obs/report.go` rename `percentile` to `Percentile` and `readLine` to `ReadLine`: both declarations, the first word of both doc comments, the call in the loop of `Summarize` and the three calls behind `rep.P50Ms`.
4. Run `go test ./internal/obs`. Expected: `ok`.
5. Commit: `git add services/aidevassist/internal/obs && git commit -m "obs: export Percentile and ReadLine"`.

### Task 3: Package record: the capture of one call and its line

Files: create `internal/record/record.go`, `internal/record/line.go`, `internal/record/record_test.go`, `internal/record/line_test.go`; change `.golangci.yml` (in `services/aidevassist`).

Consumes: nothing.

Produces for later tasks:

- `record.Entry`: struct `Entry` with the fields below, `record.Gates{Accept, Reject float64}`
- `record.Omitted{Bytes int64}` and `record.Marker(n int64) json.RawMessage`, both `{"omittedBytes": n}`; `record.MaxCaptured`
- `record.NewCall`, `record.WithCall`, `(*Call).SetRequest(body []byte)`
- `record.Step(ctx, kind, data)`, `record.Guard(ctx, text)`
- inside the package: `(*Call).finish(e Entry) (*job, bool)`, `(*job).scanText() string`, `(*job).encode(withheld string) ([]byte, error)`

Requirements: R2.1, R2.3 (first half), R2.4, R2.7 (text), R2.8, R2.9, section 3.

`SetRequest` exists because values count in the order they are captured: the daemon hands over the request before the steps. `finish` takes `Entry.Request` only when `SetRequest` was not called. In an `Entry` that is submitted, `Request` and `Response` are the raw bytes as received or sent and need not be valid JSON.

1. Write `internal/record/record_test.go`:

   ```go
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

   	if strings.Contains(j.scanText(), "late") {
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
   ```

2. Write `internal/record/line_test.go`:

   ```go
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

   	text := j.scanText()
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
   ```

   `Step(ctx, "one", half)` hands over a `json.RawMessage` of an object, which encodes as itself.

3. Run `go test ./internal/record`. Expected: build failure, `undefined: Entry` and others.
4. Write `internal/record/record.go`:

   ```go
   // Package record collects the calls of the daemon as JSON lines (debug.collect): what was asked,
   // what was answered and the steps in between. A record is scanned for secrets before it is cut and
   // written; what does not pass is written without its content.
   package record

   import (
   	"context"
   	"encoding/json"
   	"log"
   	"regexp"
   	"slices"
   	"strconv"
   	"sync"
   	"time"
   )

   // MaxCaptured bounds the values of one call before the scan, in bytes.
   const MaxCaptured = 16 << 20

   const formatVersion = 1

   // Gates are the thresholds of the daemon at the time of a call.
   type Gates struct {
   	Accept float64 `json:"accept"`
   	Reject float64 `json:"reject"`
   }

   // Entry is one record: one line of a segment. In an entry that is submitted, Request and Response
   // are the raw bytes of the bodies, which need not be valid JSON; V, Seq, Code, Steps and Withheld
   // are set by this package.
   type Entry struct {
   	V           int               `json:"v"`
   	Time        time.Time         `json:"ts"`
   	Version     string            `json:"version"`
   	Commit      string            `json:"commit"`
   	Session     string            `json:"session,omitempty"`
   	PID         int               `json:"pid,omitempty"`
   	Depth       int               `json:"depth,omitempty"`
   	Client      string            `json:"client,omitempty"`
   	DecideChild bool              `json:"decideChild,omitempty"`
   	Seq         int64             `json:"seq"`
   	Tool        string            `json:"tool"`
   	Rejected    bool              `json:"rejected,omitempty"`
   	Status      int               `json:"status,omitempty"`
   	Code        string            `json:"code,omitempty"`
   	Ms          int64             `json:"ms"`
   	Gates       Gates             `json:"gates"`
   	Request     json.RawMessage   `json:"request,omitempty"`
   	Response    json.RawMessage   `json:"response,omitempty"`
   	Steps       []json.RawMessage `json:"steps,omitempty"`
   	Truncated   bool              `json:"truncated,omitempty"`
   	Withheld    string            `json:"withheld,omitempty"`
   }

   // The names a header may hold. The package imports no other package of the daemon, so they stand
   // here a second time; a test of internal/daemon compares them with internal/api.
   var (
   	tools       = []string{"explore", "gate", "rank", "judge", "size", "triage", "summarize", "draft", "run_task", "advise", "decide"}
   	clients     = []string{"mcp", "cli"}
   	codes       = []string{"bad_request", "config", "protocol", "scope", "internal", "upstream"}
   	sessionForm = regexp.MustCompile(`^[0-9A-Fa-f]{8}(-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12}$`)
   )

   // restrict leaves no free text of the caller in the header: a withheld record keeps the header.
   func (e *Entry) restrict() {
   	if !slices.Contains(tools, e.Tool) {
   		e.Tool = "unknown"
   	}

   	if !slices.Contains(clients, e.Client) {
   		e.Client = ""
   	}

   	if !sessionForm.MatchString(e.Session) {
   		e.Session = ""
   	}

   	if !slices.Contains(codes, e.Code) {
   		e.Code = ""
   	}
   }

   // Omitted stands in a step for a value that was left out.
   type Omitted struct {
   	Bytes int64 `json:"omittedBytes"`
   }

   // Marker is the JSON of Omitted, for a request or response that was left out.
   func Marker(n int64) json.RawMessage {
   	return json.RawMessage(`{"omittedBytes":` + strconv.FormatInt(n, 10) + `}`)
   }

   var markerForm = regexp.MustCompile(`^\{"omittedBytes":[0-9]+\}$`)

   // step is one captured step. data is nil when the value did not fit; omitted is its size then.
   type step struct {
   	kind    string
   	ms      int64
   	data    []byte
   	omitted int64
   }

   // Call collects the values of one call. It is safe for concurrent use.
   type Call struct {
   	mu         sync.Mutex
   	done       bool
   	used       int64
   	truncated  bool
   	unscanned  bool // a guarded text did not fit, so the record cannot be cleared
   	hasRequest bool
   	request    []byte
   	steps      []step
   	guards     []string
   }

   // NewCall returns an empty call.
   func NewCall() *Call { return &Call{} }

   type callKey struct{}

   // WithCall returns a context whose steps and guarded texts go to c.
   func WithCall(ctx context.Context, c *Call) context.Context {
   	return context.WithValue(ctx, callKey{}, c)
   }

   func callOf(ctx context.Context) *Call {
   	c, _ := ctx.Value(callKey{}).(*Call)

   	return c
   }

   // fits takes n bytes of the cap. It needs mu.
   func (c *Call) fits(n int) bool {
   	if c.used+int64(n) > MaxCaptured {
   		return false
   	}

   	c.used += int64(n)

   	return true
   }

   // hold returns raw, or a marker when raw does not fit. It needs mu.
   func (c *Call) hold(raw []byte) []byte {
   	if c.fits(len(raw)) {
   		return raw
   	}

   	c.truncated = true

   	return Marker(int64(len(raw)))
   }

   // SetRequest captures the request. The first value counts; without a call the request of the
   // submitted entry is taken.
   func (c *Call) SetRequest(body []byte) {
   	c.mu.Lock()
   	defer c.mu.Unlock()

   	if c.done || c.hasRequest {
   		return
   	}

   	c.request, c.hasRequest = c.hold(body), true
   }

   // Step captures one step of the call in ctx. data encodes as a JSON object and is encoded at once.
   // Without a call, and after the call was submitted, it does nothing.
   func Step(ctx context.Context, kind string, data any) {
   	c := callOf(ctx)
   	if c == nil {
   		return
   	}

   	var fields map[string]json.RawMessage

   	raw, err := json.Marshal(data)
   	if err == nil {
   		err = json.Unmarshal(raw, &fields)
   	}

   	if err != nil || fields == nil {
   		// The error can quote the value.
   		log.Printf("debug records: a step %s could not be encoded", kind)

   		return
   	}

   	s := step{kind: kind, data: raw}
   	if ms, ok := fields["ms"]; ok && json.Unmarshal(ms, &s.ms) != nil {
   		s.ms = 0
   	}

   	marked := false
   	for _, v := range fields {
   		marked = marked || markerForm.Match(v)
   	}

   	c.mu.Lock()
   	defer c.mu.Unlock()

   	if c.done {
   		return
   	}

   	c.truncated = c.truncated || marked

   	if !c.fits(len(raw)) {
   		s.data, s.omitted, c.truncated = nil, int64(len(raw)), true
   	}

   	c.steps = append(c.steps, s)
   }

   // Guard adds a text to the scan of the record that is never written: the uncut form of something
   // the record holds only cut.
   func Guard(ctx context.Context, text string) {
   	c := callOf(ctx)
   	if c == nil {
   		return
   	}

   	c.mu.Lock()
   	defer c.mu.Unlock()

   	switch {
   	case c.done:
   	case c.fits(len(text)):
   		c.guards = append(c.guards, text)
   	default:
   		c.unscanned = true
   	}
   }

   // finish ends the capture and returns what the writer needs, or false when the call was finished
   // before.
   func (c *Call) finish(e Entry) (*job, bool) {
   	c.mu.Lock()
   	defer c.mu.Unlock()

   	if c.done {
   		return nil, false
   	}

   	c.done = true

   	if !c.hasRequest {
   		c.request = c.hold(e.Request)
   	}

   	e.Code = ""
   	if e.Status >= 400 {
   		e.Code = errorCode(e.Response)
   	}

   	response := c.hold(e.Response)

   	e.V, e.Time, e.Truncated = formatVersion, e.Time.UTC(), e.Truncated || c.truncated
   	e.Request, e.Response, e.Steps, e.Withheld = nil, nil, nil, ""
   	e.restrict()

   	j := &job{entry: e, request: c.request, response: response, steps: c.steps, guards: c.guards, unscanned: c.unscanned, size: c.used}
   	c.request, c.steps, c.guards = nil, nil, nil

   	return j, true
   }

   func errorCode(body []byte) string {
   	var b struct {
   		Error struct {
   			Code string `json:"code"`
   		} `json:"error"`
   	}

   	if json.Unmarshal(body, &b) != nil {
   		return ""
   	}

   	return b.Error.Code
   }
   ```

5. Write `internal/record/line.go`:

   ```go
   package record

   import (
   	"bytes"
   	"encoding/json"
   	"strings"
   	"unicode/utf8"
   )

   const (
   	// maxValue bounds one written string, maxLine one written record, in bytes.
   	maxValue = 64 << 10
   	maxLine  = 1 << 20
   )

   // job is a finished call on its way to the file. Its values are uncut.
   type job struct {
   	entry             Entry
   	request, response []byte
   	steps             []step
   	guards            []string
   	unscanned         bool
   	size              int64
   }

   // scanText is everything the scan has to clear: the values as raw bytes, because a scanner may need
   // their form, then decoded with one line per string, because escapes hide a secret, then the
   // guarded texts.
   func (j *job) scanText() string {
   	values := [][]byte{j.request, j.response}

   	for _, s := range j.steps {
   		if s.data != nil {
   			values = append(values, s.data)
   		}
   	}

   	var b strings.Builder

   	for _, v := range values {
   		b.Write(v)
   		b.WriteByte('\n')
   	}

   	for _, v := range values {
   		if json.Valid(v) {
   			writeStrings(&b, v)
   		} else {
   			b.Write(v)
   			b.WriteByte('\n')
   		}
   	}

   	for _, text := range j.guards {
   		b.WriteString(text)
   		b.WriteByte('\n')
   	}

   	return b.String()
   }

   // writeStrings writes one line per string of the valid JSON raw: "key: value" for a string member,
   // the key alone for any other member, the string for anything else. It walks over the tokens, so
   // that every member of a duplicate key counts. A string that is JSON itself is decoded too.
   func writeStrings(b *strings.Builder, raw []byte) {
   	dec := json.NewDecoder(bytes.NewReader(raw))
   	dec.UseNumber()

   	var (
   		objects []bool // the open containers; true for an object
   		key     string
   		named   bool // key is set and waits for its value
   	)

   	line := func(text string) {
   		b.WriteString(text)
   		b.WriteByte('\n')
   	}

   	for {
   		token, err := dec.Token()
   		if err != nil {
   			return // the end: raw is valid
   		}

   		text, isText := token.(string)
   		delim, isDelim := token.(json.Delim)

   		if isText && !named && len(objects) > 0 && objects[len(objects)-1] {
   			key, named = text, true

   			continue
   		}

   		switch {
   		case isDelim && (delim == '}' || delim == ']'):
   			objects = objects[:len(objects)-1]
   		case isText && named:
   			line(key + ": " + text)
   		case isText:
   			line(text)
   		case named:
   			line(key)
   		}

   		named = false

   		if isDelim && (delim == '{' || delim == '[') {
   			objects = append(objects, delim == '{')
   		}

   		if inner := strings.TrimSpace(text); isText && inner != "" && strings.ContainsRune(`{["`, rune(inner[0])) && json.Valid([]byte(inner)) {
   			writeStrings(b, []byte(inner))
   		}
   	}
   }

   // encode returns the line of the record without its line break. With a withheld reason it holds no
   // request, no response and of each step only kind and ms.
   func (j *job) encode(withheld string) ([]byte, error) {
   	e := j.entry
   	e.Withheld = withheld

   	var (
   		cut bool
   		err error
   	)

   	if withheld == "" {
   		if e.Request, err = written(j.request, &cut); err != nil {
   			return nil, err
   		}

   		if e.Response, err = written(j.response, &cut); err != nil {
   			return nil, err
   		}
   	}

   	for _, s := range j.steps {
   		var raw json.RawMessage

   		switch {
   		case withheld != "":
   			raw, err = json.Marshal(bareStep{Kind: s.kind, Ms: s.ms})
   		case s.data == nil:
   			raw, err = omittedStep(s, s.omitted)
   		default:
   			raw, err = writtenStep(s, &cut)
   		}

   		if err != nil {
   			return nil, err
   		}

   		e.Steps = append(e.Steps, raw)
   	}

   	e.Truncated = e.Truncated || cut

   	return j.fit(e)
   }

   // fit replaces whole values until the line fits: the steps from the last one, then the response,
   // then the request.
   func (j *job) fit(e Entry) ([]byte, error) {
   	line, err := json.Marshal(e)
   	if err != nil || len(line) <= maxLine {
   		return line, err
   	}

   	over := len(line) - maxLine
   	if !e.Truncated {
   		e.Truncated, over = true, over+len(`"truncated":true,`)
   	}

   	replace := func(value *json.RawMessage, marker json.RawMessage) {
   		if over > 0 && len(marker) < len(*value) {
   			over -= len(*value) - len(marker)
   			*value = marker
   		}
   	}

   	for i := len(e.Steps) - 1; i >= 0; i-- {
   		marker, err := omittedStep(j.steps[i], int64(len(j.steps[i].data)))
   		if err != nil {
   			return nil, err
   		}

   		replace(&e.Steps[i], marker)
   	}

   	replace(&e.Response, Marker(int64(len(j.response))))
   	replace(&e.Request, Marker(int64(len(j.request))))

   	// Only thousands of steps are left to be too long.
   	for {
   		if line, err = json.Marshal(e); err != nil || len(line) <= maxLine || len(e.Steps) == 0 {
   			return line, err
   		}

   		e.Steps = e.Steps[:len(e.Steps)/2]
   	}
   }

   // bareStep is a step without its data.
   type bareStep struct {
   	Kind  string `json:"kind"`
   	Ms    int64  `json:"ms"`
   	Bytes int64  `json:"omittedBytes,omitempty"`
   }

   func omittedStep(s step, n int64) (json.RawMessage, error) {
   	return json.Marshal(bareStep{Kind: s.kind, Ms: s.ms, Bytes: n})
   }

   func writtenStep(s step, cut *bool) (json.RawMessage, error) {
   	var fields map[string]any
   	if err := decode(s.data, &fields); err != nil {
   		return nil, err
   	}

   	for name, v := range fields {
   		fields[name] = shorten(v, cut)
   	}

   	fields["kind"], fields["ms"] = s.kind, s.ms

   	return json.Marshal(fields)
   }

   // written is raw with cut strings; raw that is not valid JSON becomes a string.
   func written(raw []byte, cut *bool) (json.RawMessage, error) {
   	var v any = string(raw)

   	if json.Valid(raw) {
   		if err := decode(raw, &v); err != nil {
   			return nil, err
   		}
   	}

   	return json.Marshal(shorten(v, cut))
   }

   // decode keeps numbers as they were written.
   func decode(raw []byte, v any) error {
   	dec := json.NewDecoder(bytes.NewReader(raw))
   	dec.UseNumber()

   	return dec.Decode(v)
   }

   // shorten cuts every string of v at a rune and sets cut when it did.
   func shorten(v any, cut *bool) any {
   	switch x := v.(type) {
   	case string:
   		x = strings.ToValidUTF8(x, "\uFFFD")
   		if len(x) <= maxValue {
   			return x
   		}

   		*cut = true

   		end := maxValue
   		for end > 0 && !utf8.RuneStart(x[end]) {
   			end--
   		}

   		return x[:end]
   	case []any:
   		for i := range x {
   			x[i] = shorten(x[i], cut)
   		}
   	case map[string]any:
   		for name := range x {
   			x[name] = shorten(x[name], cut)
   		}
   	}

   	return v
   }
   ```

   Note on `written`: `decode(raw, &v)` with `v` of type `any` holding a string replaces the value, because the target is `*any`.

6. In `services/aidevassist/.golangci.yml`, rule `wrapper`, after the entry for `internal/obs` add:

   ```yaml
   - pkg: github.com/kwitsch/aidevassist/services/aidevassist/internal/record
     desc: the session wrapper must not import domain packages
   ```

7. Run `go test ./internal/record`. Expected: `ok`. Run `golangci-lint run`. Expected: `0 issues.`
8. Commit: `git add services/aidevassist/internal/record services/aidevassist/.golangci.yml && git commit -m "record: capture of one call, scan text and line"`.

### Task 4: Package record: the writer

Files: create `internal/record/writer.go`, `internal/record/writer_test.go`, `internal/record/recordtest/recordtest.go`.

Consumes: `record.Entry`, `record.NewCall`, `record.WithCall`, `record.Step`, `record.Guard`.

Produces:

- `record.Writer`: `NewWriter(dir string) *Writer`, `(*Writer).Configure(limits Limits, scan ScanFunc)`, `(*Writer).Submit(e Entry, c *Call)`, `(*Writer).Close(ctx context.Context)`, `Limits{MaxBytes int64; Keep time.Duration}`, `ScanFunc`
- `record.ErrSecret`
- `record.IsSegment`, signature `IsSegment(name string) bool`: whether a file name is that of a segment
- `recordtest.Run`, signature `Run(t *testing.T, f func(ctx context.Context)) Result` with `Result{Steps []map[string]any; Scanned string}` and `(Result).Kind(kind string) []map[string]any`: for the tests of the packages that add steps

Requirements: R2.2, R2.3 (Configure), R2.5, R2.6, R2.7 (outcomes), R2.10 to R2.13, section 9.

1. Write `internal/record/writer_test.go`:

   ```go
   package record

   import (
   	"bytes"
   	"context"
   	"encoding/json"
   	"errors"
   	"fmt"
   	"log"
   	"os"
   	"path/filepath"
   	"regexp"
   	"strings"
   	"sync/atomic"
   	"testing"
   	"time"
   )

   // clock is a settable time.
   type clock struct{ atomic.Int64 }

   func newClock() *clock {
   	c := &clock{}
   	c.Store(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC).UnixNano())

   	return c
   }

   func (c *clock) now() time.Time { return time.Unix(0, c.Load()) }

   func (c *clock) add(d time.Duration) { c.Add(int64(d)) }

   func clean(context.Context, string) error { return nil }

   var month = Limits{MaxBytes: 100 << 20, Keep: 30 * 24 * time.Hour}

   func closeWriter(w *Writer) {
   	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
   	defer cancel()

   	w.Close(ctx)
   }

   // open returns a writer on a directory that does not exist yet.
   func open(t *testing.T, now func() time.Time) *Writer {
   	t.Helper()

   	w := newWriter(filepath.Join(t.TempDir(), "debug"), now)
   	t.Cleanup(func() { closeWriter(w) })

   	return w
   }

   // settle waits until the writer has nothing to do.
   func settle(t *testing.T, w *Writer) {
   	t.Helper()

   	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
   		w.mu.Lock()
   		idle := len(w.queue) == 0 && !w.busy && !w.configured
   		w.mu.Unlock()

   		if idle {
   			return
   		}

   		if time.Now().After(deadline) {
   			t.Fatal("the writer does not come to rest")
   		}
   	}
   }

   func segments(t *testing.T, dir string) []string {
   	t.Helper()

   	paths, err := filepath.Glob(filepath.Join(dir, "calls-*.jsonl"))
   	if err != nil {
   		t.Fatal(err)
   	}

   	return paths
   }

   // stored returns the records of dir and the whole text.
   func stored(t *testing.T, dir string) ([]map[string]any, string) {
   	t.Helper()

   	var (
   		out  []map[string]any
   		text strings.Builder
   	)

   	for _, path := range segments(t, dir) {
   		raw, err := os.ReadFile(path)
   		if err != nil {
   			t.Fatal(err)
   		}

   		text.Write(raw)
   	}

   	for line := range strings.Lines(text.String()) {
   		var m map[string]any
   		if err := json.Unmarshal([]byte(line), &m); err != nil {
   			t.Fatalf("line %.100q: %v", line, err)
   		}

   		out = append(out, m)
   	}

   	return out, text.String()
   }

   func call(request string) Entry { return Entry{Tool: "gate", Request: json.RawMessage(request)} }

   func captureLog(t *testing.T) *bytes.Buffer {
   	t.Helper()

   	var buf bytes.Buffer

   	log.SetOutput(&buf)
   	t.Cleanup(func() { log.SetOutput(os.Stderr) })

   	return &buf
   }

   func TestRecordsAreWrittenWithPrivateModes(t *testing.T) {
   	w := open(t, newClock().now)
   	w.Configure(month, clean)

   	settle(t, w)

   	if _, err := os.Stat(w.dir); !errors.Is(err, os.ErrNotExist) {
   		t.Errorf("Configure made the directory: %v", err)
   	}

   	w.Submit(call(`{"a":1}`), nil)
   	w.Submit(call(`{"a":2}`), nil)
   	closeWriter(w)

   	got, _ := stored(t, w.dir)
   	if len(got) != 2 || got[0]["seq"] != 1.0 || got[1]["seq"] != 2.0 || got[0]["v"] != 1.0 {
   		t.Fatalf("records = %v", got)
   	}

   	paths := segments(t, w.dir)
   	if len(paths) != 1 || filepath.Base(paths[0]) != "calls-20261225T120000Z-1.jsonl" || !IsSegment(filepath.Base(paths[0])) {
   		t.Fatalf("segments = %v", paths)
   	}

   	dir, _ := os.Stat(w.dir)
   	file, _ := os.Stat(paths[0])

   	if dir.Mode().Perm() != 0o700 || file.Mode().Perm() != 0o600 {
   		t.Errorf("modes %v and %v, want 0700 and 0600", dir.Mode(), file.Mode())
   	}
   }

   func TestSegmentsEndBySizeAndByDay(t *testing.T) {
   	c := newClock()
   	w := open(t, c.now)
   	w.Configure(Limits{MaxBytes: 5 << 20, Keep: month.Keep}, clean) // a tenth is below the least segment, 1 MB

   	big := string(manyStrings(t, 15))
   	for range 3 {
   		w.Submit(call(big), nil)
   		settle(t, w)
   	}

   	if n := len(segments(t, w.dir)); n != 2 {
   		t.Fatalf("%d segments after three records of 900 kB, want 2", n)
   	}

   	c.add(24 * time.Hour)
   	w.Submit(call(`{}`), nil)
   	settle(t, w)

   	if n := len(segments(t, w.dir)); n != 3 {
   		t.Errorf("%d segments on the next day, want 3", n)
   	}
   }

   func TestTheDirectoryStaysBelowItsLimit(t *testing.T) {
   	w := open(t, newClock().now)
   	w.Configure(Limits{MaxBytes: 3 << 20, Keep: month.Keep}, clean)

   	big := string(manyStrings(t, 15))
   	for range 12 {
   		w.Submit(call(big), nil)
   		settle(t, w)
   	}

   	var total int64

   	for _, path := range segments(t, w.dir) {
   		info, err := os.Stat(path)
   		if err != nil {
   			t.Fatal(err)
   		}

   		total += info.Size()
   	}

   	// One segment ends with the record that reaches 1 MB, so it holds less than 2 MB.
   	if total > 5<<20 {
   		t.Errorf("%d bytes, want at most 3 MB and one segment", total)
   	}
   }

   func TestRetentionRemovesOldSegmentsOnly(t *testing.T) {
   	w := open(t, newClock().now)

   	if err := os.MkdirAll(w.dir, 0o700); err != nil {
   		t.Fatal(err)
   	}

   	for name, size := range map[string]int{
   		"calls-20261101T000000Z-1.jsonl": 10, // older than 30 days
   		"calls-20261220T000000Z-1.jsonl": 600,
   		"calls-20261221T000000Z-2.jsonl": 600,
   		"notes.txt":                      5000,
   		"calls-20200101.jsonl":           5000,
   	} {
   		if err := os.WriteFile(filepath.Join(w.dir, name), make([]byte, size), 0o600); err != nil {
   			t.Fatal(err)
   		}
   	}

   	left := func() string {
   		entries, err := os.ReadDir(w.dir)
   		if err != nil {
   			t.Fatal(err)
   		}

   		var names []string
   		for _, e := range entries {
   			names = append(names, e.Name())
   		}

   		return strings.Join(names, " ")
   	}

   	w.Configure(month, nil)
   	settle(t, w)

   	if got := left(); got != "calls-20200101.jsonl calls-20261220T000000Z-1.jsonl calls-20261221T000000Z-2.jsonl notes.txt" {
   		t.Errorf("after the age rule: %s", got)
   	}

   	w.Configure(Limits{MaxBytes: 1000, Keep: month.Keep}, nil)
   	settle(t, w)

   	if got := left(); got != "calls-20200101.jsonl calls-20261221T000000Z-2.jsonl notes.txt" {
   		t.Errorf("after the size rule: %s", got)
   	}
   }

   // hanging is a scan that waits for release or for its context.
   func hanging() (scan ScanFunc, started chan struct{}, release func()) {
   	started = make(chan struct{}, 100)
   	open := make(chan struct{})

   	return func(ctx context.Context, _ string) error {
   		started <- struct{}{}

   		select {
   		case <-open:
   			return nil
   		case <-ctx.Done():
   			return ctx.Err()
   		}
   	}, started, func() { close(open) }
   }

   func TestAFullQueueDropsWithoutBlocking(t *testing.T) {
   	logged := captureLog(t)
   	scan, started, release := hanging()
   	w := open(t, newClock().now)
   	w.Configure(month, scan)
   	w.Submit(call(`{"n":0}`), nil)
   	<-started

   	begin := time.Now()

   	for i := range maxQueued + 3 {
   		w.Submit(call(fmt.Sprintf(`{"n":%d}`, i+1)), nil)
   	}

   	if took := time.Since(begin); took > time.Second {
   		t.Errorf("Submit blocked for %v", took)
   	}

   	release()
   	closeWriter(w)

   	if got, _ := stored(t, w.dir); len(got) != maxQueued+1 {
   		t.Errorf("%d records, want %d", len(got), maxQueued+1)
   	}

   	if text := logged.String(); !strings.Contains(text, "3 records dropped") {
   		t.Errorf("log = %q", text)
   	}
   }

   func TestTheQueueIsBoundedInBytes(t *testing.T) {
   	scan, started, release := hanging()
   	w := open(t, newClock().now)
   	w.Configure(month, scan)
   	w.Submit(call(`0`), nil)
   	<-started

   	big := `"` + strings.Repeat("a", 15<<20) + `"`
   	for range 3 {
   		w.Submit(call(big), nil)
   	}

   	release()
   	closeWriter(w)

   	if got, _ := stored(t, w.dir); len(got) != 3 {
   		t.Errorf("%d records, want the first and two of 15 MB", len(got))
   	}
   }

   // likeGitleaks finds the secret only next to its key.
   func likeGitleaks(_ context.Context, text string) error {
   	if regexp.MustCompile(`(?m)api_key"?: ?"?TOPSECRETVALUE`).MatchString(text) {
   		return fmt.Errorf("%w: rule 1", ErrSecret)
   	}

   	return nil
   }

   // secret is what the test scans look for.
   const secret = "TOPSECRETVALUE"

   func holdsSecret(_ context.Context, text string) error {
   	if strings.Contains(text, secret) {
   		return ErrSecret
   	}

   	return nil
   }

   func TestAFindingOrAFailedScanWithholdsTheContent(t *testing.T) {
   	long := strings.Repeat("a", maxValue-5) + secret
   	padded := strings.TrimSuffix(string(manyStrings(t, 20)), "}") + `,"last":"` + secret + `"}`

   	for name, c := range map[string]struct {
   		scan  ScanFunc
   		entry Entry
   		guard string
   		want  any
   	}{
   		"clean":                   {holdsSecret, call(`{"a":"b"}`), "", nil},
   		"secret":                  {holdsSecret, call(`{"a":"` + secret + `"}`), "", "secret"},
   		"across the value cut":    {holdsSecret, call(`{"a":"` + long + `"}`), "", "secret"},
   		"behind the record cut":   {holdsSecret, call(padded), "", "secret"},
   		"guarded text":            {holdsSecret, call(`{}`), "diff " + secret, "secret"},
   		"only with its key":       {likeGitleaks, call(`{"api\u005fkey":"` + secret + `"}`), "", "secret"},
   		"in a JSON string":        {likeGitleaks, call(`{"stdout":"{\"api_key\" : \"` + secret + `\"}"}`), "", "secret"},
   		"first duplicate member":  {likeGitleaks, call(`{"api\u005fkey":"` + secret + `","api_key":"x"}`), "", "secret"},
   		"failed scan":             {func(context.Context, string) error { return errors.New("no gitleaks") }, call(`{"a":"` + secret + `"}`), "", "scan_failed"},
   		"no scan":                 {nil, call(`{"a":"` + secret + `"}`), "", "scan_failed"},
   		"guarded text over 16 MB": {clean, call(`{}`), secret + strings.Repeat("g", MaxCaptured), "scan_failed"},
   		"secret as tool name":     {holdsSecret, Entry{Tool: secret, Rejected: true, Session: "ghp_" + strings.Repeat("a", 36), Request: json.RawMessage(`{"tool":"` + secret + `"}`)}, "", "secret"},
   	} {
   		t.Run(name, func(t *testing.T) {
   			captureLog(t)

   			w := open(t, newClock().now)
   			w.Configure(month, c.scan)

   			cl := NewCall()
   			if c.guard != "" {
   				Guard(WithCall(context.Background(), cl), c.guard)
   			}

   			w.Submit(c.entry, cl)
   			closeWriter(w)

   			got, text := stored(t, w.dir)
   			if len(got) != 1 || got[0]["withheld"] != c.want || got[0]["seq"] != 1.0 {
   				t.Fatalf("records = %.300s", text)
   			}

   			if strings.Contains(text, "TOPS") || strings.Contains(text, "ghp_") {
   				t.Errorf("a part of the secret is in the file: %.300s", text)
   			}

   			if (got[0]["request"] == nil) != (c.want != nil) {
   				t.Errorf("request = %v", got[0]["request"])
   			}
   		})
   	}
   }

   func TestAPanicDropsOneRecord(t *testing.T) {
   	logged := captureLog(t)
   	w := open(t, newClock().now)
   	w.Configure(month, func(_ context.Context, text string) error {
   		if strings.Contains(text, "boom") {
   			panic("boom with content")
   		}

   		return nil
   	})
   	w.Submit(call(`"boom"`), nil)
   	w.Submit(call(`"fine"`), nil)
   	closeWriter(w)

   	if got, _ := stored(t, w.dir); len(got) != 1 || got[0]["request"] != "fine" {
   		t.Errorf("records = %v", got)
   	}

   	if strings.Contains(logged.String(), "content") {
   		t.Errorf("the log quotes the panic: %s", logged)
   	}
   }

   func TestAnUnwritableDirectoryNeverBlocksSubmit(t *testing.T) {
   	captureLog(t)

   	file := filepath.Join(t.TempDir(), "file")
   	if err := os.WriteFile(file, nil, 0o600); err != nil {
   		t.Fatal(err)
   	}

   	w := newWriter(filepath.Join(file, "debug"), newClock().now)
   	w.Configure(month, clean)

   	begin := time.Now()

   	for range 10 {
   		w.Submit(call(`{}`), nil)
   	}

   	closeWriter(w)

   	if took := time.Since(begin); took > 5*time.Second {
   		t.Errorf("took %v", took)
   	}
   }

   func TestCloseWithAHangingScanDropsWhatIsLeft(t *testing.T) {
   	logged := captureLog(t)
   	scan, started, _ := hanging()
   	w := open(t, newClock().now)
   	w.Configure(month, scan)

   	for range 3 {
   		w.Submit(call(`{}`), nil)
   	}

   	<-started

   	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
   	defer cancel()

   	begin := time.Now()
   	w.Close(ctx)

   	if took := time.Since(begin); took > 2*time.Second {
   		t.Errorf("Close took %v", took)
   	}

   	<-w.done

   	if got, _ := stored(t, w.dir); len(got) != 0 {
   		t.Errorf("unscanned records were written: %v", got)
   	}

   	if !strings.Contains(logged.String(), "3 records dropped") {
   		t.Errorf("log = %q", logged)
   	}
   }

   func TestConfigureReturnsDuringAHangingScan(t *testing.T) {
   	scan, started, release := hanging()
   	w := open(t, newClock().now)
   	w.Configure(month, scan)
   	w.Submit(call(`"old"`), nil)
   	<-started
   	w.Submit(call(`"new"`), nil)

   	begin := time.Now()
   	w.Configure(month, clean)
   	w.Configure(month, func(context.Context, string) error { return ErrSecret })

   	if took := time.Since(begin); took > time.Second {
   		t.Errorf("Configure waited %v", took)
   	}

   	release()
   	closeWriter(w)

   	if got, _ := stored(t, w.dir); len(got) != 2 || got[0]["withheld"] != nil || got[1]["withheld"] != "secret" {
   		t.Errorf("records = %v, want the queued one processed with the last settings", got)
   	}
   }

   func TestDroppedRecordsAreLoggedOnceAMinute(t *testing.T) {
   	logged := captureLog(t)
   	c := newClock()
   	w := &Writer{now: c.now}

   	for range 3 {
   		w.dropped++
   		w.reportDropped()
   	}

   	if n := strings.Count(logged.String(), "dropped"); n != 1 {
   		t.Errorf("%d log lines within a minute, want 1", n)
   	}

   	c.add(time.Minute)
   	w.reportDropped()

   	if !strings.Contains(logged.String(), "2 records dropped") {
   		t.Errorf("log = %q", logged)
   	}
   }
   ```

2. Run `go test ./internal/record`. Expected: build failure, `undefined: Writer`.
3. Write `internal/record/writer.go`:

   ```go
   package record

   import (
   	"cmp"
   	"context"
   	"encoding/json"
   	"errors"
   	"io/fs"
   	"log"
   	"os"
   	"path/filepath"
   	"regexp"
   	"slices"
   	"strconv"
   	"sync"
   	"time"

   	"MOD/internal/obs"
   )

   const (
   	maxQueued      = 64
   	maxQueuedBytes = 32 << 20
   	// minSegment is the least size limit of a segment; a tenth of the directory's limit is the usual one.
   	minSegment = 1 << 20
   	stampForm  = "20060102T150405Z"
   )

   // Reasons of a record without content.
   const (
   	withheldSecret = "secret"
   	withheldFailed = "scan_failed"
   )

   var segmentForm = regexp.MustCompile(`^calls-([0-9]{8}T[0-9]{6}Z)-([0-9]+)\.jsonl$`)

   // IsSegment reports whether name is the file name of a segment.
   func IsSegment(name string) bool { return segmentForm.MatchString(name) }

   // Limits bound the directory.
   type Limits struct {
   	MaxBytes int64
   	Keep     time.Duration
   }

   // ScanFunc looks for secrets in text. nil clears it, an error matching ErrSecret is a finding, any
   // other error a failed scan.
   type ScanFunc func(ctx context.Context, text string) error

   // ErrSecret is wrapped by a ScanFunc for a finding.
   var ErrSecret = errors.New("the record holds a secret")

   // Writer writes records to the segments of one directory. One goroutine does all the work, so that
   // no caller waits for a scan or a file.
   type Writer struct {
   	dir    string
   	now    func() time.Time
   	wake   chan struct{}
   	done   chan struct{}
   	ctx    context.Context
   	cancel context.CancelFunc

   	mu          sync.Mutex
   	limits      Limits
   	scan        ScanFunc
   	configured  bool // the goroutine has yet to apply the limits
   	queue       []*job
   	queuedBytes int64
   	closed      bool // no further records
   	stopped     bool // the time is up: write nothing more
   	busy        bool // the goroutine works on something
   	committed   bool // and that is no record that Close may still drop
   	seq         int64
   	dropped     int64 // since the last log line
   	lastLog     time.Time

   	// The current segment and the counter of segments; only the goroutine uses them.
   	path  string
   	day   string
   	size  int64
   	count int
   }

   // NewWriter returns a writer for dir. The directory is made with the first record.
   func NewWriter(dir string) *Writer { return newWriter(dir, time.Now) }

   func newWriter(dir string, now func() time.Time) *Writer {
   	ctx, cancel := context.WithCancel(context.Background())
   	w := &Writer{dir: dir, now: now, wake: make(chan struct{}, 1), done: make(chan struct{}), ctx: ctx, cancel: cancel}

   	go w.run()

   	return w
   }

   func (w *Writer) signal() {
   	select {
   	case w.wake <- struct{}{}:
   	default: // the goroutine has a signal to read
   	}
   }

   // Configure stores the settings for the records that are taken from the queue from now on, and has
   // the goroutine apply the limits to the directory. It waits for nothing.
   func (w *Writer) Configure(limits Limits, scan ScanFunc) {
   	w.mu.Lock()
   	w.limits, w.scan, w.configured = limits, scan, true
   	w.mu.Unlock()

   	w.signal()
   }

   // Submit ends the call c, which may be nil, and queues its record. It never blocks: a full queue
   // drops the record.
   func (w *Writer) Submit(e Entry, c *Call) {
   	if c == nil {
   		c = NewCall()
   	}

   	j, ok := c.finish(e)
   	if !ok {
   		return
   	}

   	w.mu.Lock()

   	w.seq++
   	j.entry.Seq = w.seq

   	if w.closed || len(w.queue) >= maxQueued || w.queuedBytes+j.size > maxQueuedBytes {
   		w.dropped++
   	} else {
   		w.queue = append(w.queue, j)
   		w.queuedBytes += j.size
   	}

   	w.mu.Unlock()

   	w.signal()
   }

   // Close takes no further records and writes the queued ones until ctx is done; the rest is dropped.
   func (w *Writer) Close(ctx context.Context) {
   	w.mu.Lock()
   	w.closed = true
   	w.mu.Unlock()

   	w.signal()

   	select {
   	case <-w.done:
   	case <-ctx.Done():
   	}

   	w.mu.Lock()

   	w.stopped = true
   	w.dropped += int64(len(w.queue))
   	w.queue, w.queuedBytes = nil, 0

   	if w.busy && !w.committed {
   		w.dropped++
   	}

   	dropped := w.dropped
   	w.dropped = 0
   	w.mu.Unlock()

   	w.cancel()
   	w.signal()

   	if dropped > 0 {
   		log.Printf("debug records: %d records dropped", dropped)
   	}
   }

   // task is one piece of work: a record, or without one the retention.
   type task struct {
   	job    *job
   	limits Limits
   	scan   ScanFunc
   }

   func (w *Writer) run() {
   	defer close(w.done)

   	for {
   		t, ok := w.next()
   		if !ok {
   			return
   		}

   		w.handle(t)
   	}
   }

   // next waits for the next task. It reads the settings together with the record.
   func (w *Writer) next() (task, bool) {
   	for {
   		w.reportDropped()

   		w.mu.Lock()

   		t, work := task{limits: w.limits, scan: w.scan}, true

   		switch {
   		case w.stopped:
   			w.mu.Unlock()

   			return task{}, false
   		case w.configured:
   			w.configured = false
   		case len(w.queue) > 0:
   			t.job, w.queue[0] = w.queue[0], nil
   			w.queue = w.queue[1:]
   			w.queuedBytes -= t.job.size
   		case w.closed:
   			w.mu.Unlock()

   			return task{}, false
   		default:
   			work = false
   		}

   		w.busy, w.committed = work, t.job == nil
   		w.mu.Unlock()

   		if work {
   			return t, true
   		}

   		<-w.wake
   	}
   }

   // reportDropped logs the number of dropped records, at most once a minute.
   func (w *Writer) reportDropped() {
   	w.mu.Lock()

   	n, now := w.dropped, w.now()
   	if n == 0 || (!w.lastLog.IsZero() && now.Sub(w.lastLog) < time.Minute) {
   		w.mu.Unlock()

   		return
   	}

   	w.dropped, w.lastLog = 0, now
   	w.mu.Unlock()

   	log.Printf("debug records: %d records dropped", n)
   }

   func (w *Writer) handle(t task) {
   	defer func() {
   		r := recover()

   		w.mu.Lock()

   		if r != nil && t.job != nil && !w.stopped {
   			w.dropped++
   		}

   		w.busy = false
   		w.mu.Unlock()

   		if r != nil {
   			// The value of the panic can quote the record.
   			log.Printf("debug records: panic of type %T", r)
   		}
   	}()

   	if t.job == nil {
   		w.prune(t.limits)

   		return
   	}

   	withheld := w.check(t)
   	if !w.commit() {
   		return
   	}

   	line, err := t.job.encode(withheld)
   	if err != nil {
   		log.Print("debug records: a record could not be encoded")

   		return
   	}

   	w.write(line, t.limits)
   }

   // check scans the record and returns the reason to withhold its content.
   func (w *Writer) check(t task) string {
   	if t.job.unscanned || t.scan == nil {
   		return withheldFailed
   	}

   	err := t.scan(w.ctx, t.job.scanText())

   	switch {
   	case err == nil:
   		return ""
   	case errors.Is(err, ErrSecret):
   		return withheldSecret
   	default:
   		log.Print("debug records: the secret scan failed, the content of a record is withheld")

   		return withheldFailed
   	}
   }

   // commit reports whether the scanned record may still be written: Close has counted it as dropped
   // when its time was up during the scan.
   func (w *Writer) commit() bool {
   	w.mu.Lock()
   	defer w.mu.Unlock()

   	w.committed = !w.stopped

   	return w.committed
   }

   func (w *Writer) write(line []byte, limits Limits) {
   	now := w.now().UTC()

   	if day := now.Format(time.DateOnly); w.path == "" || day != w.day || w.size >= max(limits.MaxBytes/10, minSegment) {
   		w.prune(limits)

   		w.count++
   		w.path = filepath.Join(w.dir, "calls-"+now.Format(stampForm)+"-"+strconv.Itoa(w.count)+".jsonl")
   		w.day, w.size = day, 0
   	}

   	if err := obs.Open(w.path).Write(json.RawMessage(line)); err != nil {
   		log.Printf("debug records: %v", err)

   		return
   	}

   	w.size += int64(len(line)) + 1
   }

   // prune removes the segments older than limits.Keep, then the oldest ones until the rest holds at
   // most limits.MaxBytes. The age is that of the name. Other files stay.
   func (w *Writer) prune(limits Limits) {
   	entries, err := os.ReadDir(w.dir)
   	if err != nil {
   		if !errors.Is(err, fs.ErrNotExist) {
   			log.Printf("debug records: %v", err)
   		}

   		return
   	}

   	type segment struct {
   		name string
   		at   time.Time
   		n    int
   		size int64
   	}

   	var (
   		found []segment
   		total int64
   	)

   	for _, e := range entries {
   		m := segmentForm.FindStringSubmatch(e.Name())
   		if m == nil || !e.Type().IsRegular() {
   			continue
   		}

   		at, timeErr := time.Parse(stampForm, m[1])
   		n, numErr := strconv.Atoi(m[2])
   		info, infoErr := e.Info()

   		// A name that is no time, or a file that is gone.
   		if errors.Join(timeErr, numErr, infoErr) != nil {
   			continue
   		}

   		found = append(found, segment{e.Name(), at, n, info.Size()})
   		total += info.Size()
   	}

   	slices.SortFunc(found, func(a, b segment) int { return cmp.Or(a.at.Compare(b.at), cmp.Compare(a.n, b.n)) })

   	for _, s := range found {
   		expired := limits.Keep > 0 && w.now().Sub(s.at) > limits.Keep
   		if !expired && (limits.MaxBytes <= 0 || total <= limits.MaxBytes) {
   			return
   		}

   		path := filepath.Join(w.dir, s.name)
   		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
   			log.Printf("debug records: %v", err)

   			continue
   		}

   		total -= s.size

   		if path == w.path {
   			w.path = ""
   		}
   	}
   }
   ```

   `obs.Log.Write` marshals the `json.RawMessage`; the line comes from `json.Marshal`, so it stays byte for byte the same and its measured length holds.

4. Write `internal/record/recordtest/recordtest.go`:

   ```go
   // Package recordtest shows tests which steps and guarded texts code captures.
   package recordtest

   import (
   	"context"
   	"encoding/json"
   	"os"
   	"path/filepath"
   	"testing"
   	"time"

   	"MOD/internal/record"
   )

   // Result is what one call captured.
   type Result struct {
   	Steps []map[string]any
   	// Scanned is the text the secret scan got, guarded texts included.
   	Scanned string
   }

   // Kind returns the steps of one kind.
   func (r Result) Kind(kind string) []map[string]any {
   	var out []map[string]any

   	for _, s := range r.Steps {
   		if s["kind"] == kind {
   			out = append(out, s)
   		}
   	}

   	return out
   }

   // Run runs f with a context that holds a call, writes its record and reads it again.
   func Run(t *testing.T, f func(ctx context.Context)) Result {
   	t.Helper()

   	var out Result

   	dir := t.TempDir()
   	w := record.NewWriter(dir)
   	w.Configure(record.Limits{MaxBytes: 1 << 30, Keep: 24 * time.Hour}, func(_ context.Context, text string) error {
   		out.Scanned = text

   		return nil
   	})

   	c := record.NewCall()
   	f(record.WithCall(context.Background(), c))
   	w.Submit(record.Entry{Time: time.Now(), Tool: "explore"}, c)

   	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
   	defer cancel()

   	w.Close(ctx)

   	paths, err := filepath.Glob(filepath.Join(dir, "calls-*.jsonl"))
   	if err != nil || len(paths) != 1 {
   		t.Fatalf("segments = %v, %v; want one", paths, err)
   	}

   	raw, err := os.ReadFile(paths[0])
   	if err != nil {
   		t.Fatal(err)
   	}

   	var line struct {
   		Steps []map[string]any `json:"steps"`
   	}

   	if err := json.Unmarshal(raw, &line); err != nil {
   		t.Fatal(err)
   	}

   	out.Steps = line.Steps

   	return out
   }
   ```

   If `golangci-lint` reports `contextcheck` or `gosec` here or in `newWriter`, the root context is on purpose: records outlive the request.

5. Run `go test ./internal/record/...`. Expected: `ok` for `record`, `no test files` for `recordtest`. Run `golangci-lint run`. Expected: `0 issues.`
6. Commit: `git add services/aidevassist/internal/record && git commit -m "record: writer with queue, scan, segments and retention"`.

### Task 5: Package record: the summary

Files: create `internal/record/summary.go`, `internal/record/summary_test.go`.

Consumes: `record.Entry`, `obs.Percentile`, `obs.ReadLine`. Produces: `record.Summarize`, signature `Summarize(r io.Reader) (Summary, error)` with `(Summary).WriteTable(w io.Writer) error`.

Requirements: R8.3, R8.4, the reading rules of R8.2.

1. Write `internal/record/summary_test.go`:

   ```go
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
   	s, err := Summarize(strings.NewReader(strings.ReplaceAll(fixture, "\n   ", "\n")))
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
   ```

   The fixture is a raw string whose lines start in column one of the file; when you copy it, remove the three spaces of the list indentation (the line that holds only white space stays). The `ReplaceAll` keeps the test right either way.

2. Run `go test ./internal/record -run Summar`. Expected: build failure, `undefined: Summarize`.
3. Write `internal/record/summary.go`:

   ```go
   package record

   import (
   	"bufio"
   	"bytes"
   	"cmp"
   	"encoding/json"
   	"errors"
   	"fmt"
   	"io"
   	"maps"
   	"slices"
   	"strconv"
   	"text/tabwriter"

   	"MOD/internal/obs"
   )

   // maxMessages is the number of error messages a summary lists.
   const maxMessages = 10

   // ErrorMessage is an error text and how often it occurs.
   type ErrorMessage struct {
   	Message string `json:"message"`
   	Count   int    `json:"count"`
   }

   // Summary counts records. Calls, P50Ms and P95Ms leave out the refusals of the wrapper, which
   // Rejected counts.
   type Summary struct {
   	Calls         map[string]int `json:"calls"`
   	ErrorCodes    map[string]int `json:"errorCodes"`
   	Rejected      map[string]int `json:"rejected"`
   	P50Ms         int64          `json:"p50Ms"`
   	P95Ms         int64          `json:"p95Ms"`
   	ErrorMessages []ErrorMessage `json:"errorMessages"`
   	Withheld      int            `json:"withheld"`
   	Truncated     int            `json:"truncated"`
   	// Skipped counts the lines that are no records.
   	Skipped int `json:"skipped"`
   }

   // Summarize reads records, one per line. Blank lines are ignored.
   func Summarize(r io.Reader) (Summary, error) {
   	s := Summary{Calls: map[string]int{}, ErrorCodes: map[string]int{}, Rejected: map[string]int{}, ErrorMessages: []ErrorMessage{}}

   	var (
   		took     []int64
   		messages = map[string]int{}
   		line     []byte
   		last     bool
   	)

   	br := bufio.NewReaderSize(r, 64<<10)

   	for !last {
   		var (
   			long bool
   			err  error
   		)

   		line, long, err = obs.ReadLine(br, line)
   		if last = errors.Is(err, io.EOF); err != nil && !last {
   			return s, fmt.Errorf("read the records: %w", err)
   		}

   		if !long && len(bytes.TrimSpace(line)) == 0 {
   			continue
   		}

   		var e Entry
   		if long || json.Unmarshal(line, &e) != nil || e.V != formatVersion {
   			s.Skipped++

   			continue
   		}

   		if e.Rejected {
   			s.Rejected[e.Tool]++
   		} else {
   			s.Calls[e.Tool]++
   			took = append(took, e.Ms)
   		}

   		if e.Code != "" {
   			s.ErrorCodes[e.Code]++
   		}

   		if e.Withheld != "" {
   			s.Withheld++
   		}

   		if e.Truncated {
   			s.Truncated++
   		}

   		if m := e.message(); m != "" {
   			messages[m]++
   		}
   	}

   	s.P50Ms, s.P95Ms = obs.Percentile(took, 0.5), obs.Percentile(took, 0.95)

   	for m, n := range messages {
   		s.ErrorMessages = append(s.ErrorMessages, ErrorMessage{m, n})
   	}

   	slices.SortFunc(s.ErrorMessages, func(a, b ErrorMessage) int {
   		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Message, b.Message))
   	})

   	s.ErrorMessages = s.ErrorMessages[:min(len(s.ErrorMessages), maxMessages)]

   	return s, nil
   }

   // message is the error text of a record, empty when it holds none.
   func (e *Entry) message() string {
   	if e.Rejected {
   		var text string
   		if json.Unmarshal(e.Response, &text) != nil {
   			return ""
   		}

   		return text
   	}

   	var body struct {
   		Error struct {
   			Message string `json:"message"`
   		} `json:"error"`
   	}

   	if e.Status < 400 || json.Unmarshal(e.Response, &body) != nil {
   		return ""
   	}

   	return body.Error.Message
   }

   // WriteTable prints one row per number, name and value. The names are the JSON names, nested ones
   // with a dot.
   func (s Summary) WriteTable(w io.Writer) error {
   	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)

   	row := func(name string, value any) { fmt.Fprintf(tw, "%s\t%v\n", name, value) }

   	counts := func(name string, m map[string]int) {
   		for _, key := range slices.Sorted(maps.Keys(m)) {
   			row(name+"."+key, m[key])
   		}
   	}

   	counts("calls", s.Calls)
   	counts("errorCodes", s.ErrorCodes)
   	counts("rejected", s.Rejected)
   	row("p50Ms", s.P50Ms)
   	row("p95Ms", s.P95Ms)

   	for i, m := range s.ErrorMessages {
   		row("errorMessages."+strconv.Itoa(i+1), strconv.Itoa(m.Count)+" "+strconv.Quote(m.Message))
   	}

   	row("withheld", s.Withheld)
   	row("truncated", s.Truncated)
   	row("skipped", s.Skipped)

   	return tw.Flush()
   }
   ```

   If `recvcheck` objects to the pointer receiver of `message` beside others, make it a function `message(e *Entry) string`.

4. Run `go test ./internal/record`. Expected: `ok`.
5. Commit: `git add services/aidevassist/internal/record && git commit -m "record: summary of the records"`.

### Task 6: egress.Gate.Scan

Files: create `internal/egress/scan.go`, `internal/egress/scan_test.go`.

Consumes: nothing. Produces: `egress.Gate.Scan`, the method `(*Gate).Scan(ctx context.Context, text string) error` together with `egress.ErrSecret`.

Requirement: R5.1.

1. Write `internal/egress/scan_test.go`:

   ```go
   package egress

   import (
   	"context"
   	"errors"
   	"os"
   	"path/filepath"
   	"testing"

   	"MOD/internal/obs"
   )

   func TestScan(t *testing.T) {
   	good, _ := fakeGitleaks(t, "exit 0")
   	bad, _ := fakeGitleaks(t, "exit 1")

   	canceled, cancel := context.WithCancel(context.Background())
   	cancel()

   	for name, c := range map[string]struct {
   		ctx    context.Context
   		bin    string
   		text   string
   		secret bool
   		ok     bool
   	}{
   		"clean":   {context.Background(), good, "a text", false, true},
   		"finding": {context.Background(), good, "key " + secretMarker, true, false},
   		"marker":  {context.Background(), good, "x // gitleaks:allow", true, false},
   		"failing": {context.Background(), bad, "a text", false, false},
   		"missing": {context.Background(), "/nonexistent/gitleaks", "a text", false, false},
   		"ctx":     {canceled, good, "a text", false, false},
   	} {
   		t.Run(name, func(t *testing.T) {
   			audit := filepath.Join(t.TempDir(), "egress.jsonl")
   			g := &Gate{Gitleaks: c.bin, Audit: obs.Open(audit)}

   			err := g.Scan(c.ctx, c.text)
   			if (err == nil) != c.ok || errors.Is(err, ErrSecret) != c.secret {
   				t.Errorf("err = %v, want ok %v, secret %v", err, c.ok, c.secret)
   			}

   			if _, err := os.Stat(audit); !errors.Is(err, os.ErrNotExist) {
   				t.Errorf("the scan wrote an audit line: %v", err)
   			}
   		})
   	}
   }
   ```

2. Run `go test ./internal/egress -run TestScan`. Expected: build failure, `g.Scan undefined`.
3. Write `internal/egress/scan.go`:

   ```go
   package egress

   import (
   	"context"
   	"errors"
   )

   // ErrSecret is the result of Scan for a text with a secret or with the inline marker that would hide
   // one from gitleaks.
   var ErrSecret = errors.New("the text holds a secret")

   // Scan looks for secrets in a text that stays on this machine. It returns nil for a clean text, an
   // error matching ErrSecret for a finding and another error when the scan failed. Unlike CheckText it
   // writes no audit line, because nothing leaves.
   func (g *Gate) Scan(ctx context.Context, text string) error {
   	if g.checkMarker(text, nil) != nil {
   		return ErrSecret
   	}

   	b := g.scanSecrets(ctx, text, nil)

   	switch {
   	case b == nil:
   		return nil
   	case b.Reason == reasonSecret:
   		return ErrSecret
   	default:
   		return b
   	}
   }
   ```

4. Run `go test ./internal/egress`. Expected: `ok`.
5. Commit: `git add services/aidevassist/internal/egress && git commit -m "egress: Scan for texts that stay on this machine"`.

### Task 7: Step decision

Files: change `internal/backend/d1/d1.go`; create `internal/backend/d1/step_test.go`.

Consumes: `record.Step`, `recordtest.Run`. Produces: `step decision`.

Requirements: section 6 row `decision`, R6.3.

1. Write `internal/backend/d1/step_test.go`:

   ```go
   package d1

   import (
   	"context"
   	"net/http"
   	"strings"
   	"sync/atomic"
   	"testing"
   	"time"

   	"MOD/internal/record/recordtest"
   )

   func TestDecisionStep(t *testing.T) {
   	var calls atomic.Int32

   	good, down := server(t, nil, &calls), refusing(t, http.StatusInternalServerError, "", &calls)
   	t.Cleanup(good.Close)

   	bin, _ := claudeStandIn(t, "", oneAnswer)

   	for name, c := range map[string]struct {
   		client  *Client
   		state   string
   		before  int // calls before the recorded one
   		backend any
   		model   string
   		failed  bool
   	}{
   		"endpoint":  {&Client{URL: good.URL, Timeout: 5 * time.Second, Model: "asked"}, "state", 0, "endpoint", "", false},
   		"claude_p":  {&Client{Timeout: 5 * time.Second, Backend: BackendClaudeP, Claude: decider(bin)}, "state", 0, "claude_p", "claude-haiku-5-5", false},
   		"fallback":  {&Client{URL: down.URL, Timeout: 5 * time.Second, Fallback: true, Claude: decider(bin)}, "state", 0, "fallback", "claude-haiku-5-5", false},
   		"in status cooldown": {&Client{URL: down.URL, Timeout: 5 * time.Second, Cooldown: time.Minute, Fallback: true, Claude: decider(bin)}, "state", 1, "fallback", "claude-haiku-5-5", false},
   		"failed endpoint": {&Client{URL: down.URL, Timeout: 5 * time.Second, Model: "asked"}, "state", 0, "endpoint", "asked", true},
   		"cooldown":  {&Client{URL: down.URL, Timeout: 5 * time.Second, Cooldown: time.Minute, Model: "asked"}, "state", 1, nil, "asked", true},
   		"blocked":   {&Client{URL: good.URL, Timeout: 5 * time.Second, Model: "asked", Check: func(context.Context, string) error { return errBlocked }}, "state", 0, nil, "asked", true},
   		"too long":  {&Client{Timeout: 5 * time.Second, Model: "asked", Backend: BackendClaudeP, Claude: decider(bin)}, strings.Repeat("x", MaxStateRunes+1), 0, nil, "asked", true},
   	} {
   		t.Run(name, func(t *testing.T) {
   			for range c.before {
   				_, _, _ = c.client.Ask(context.Background(), "earlier", yesNo)
   			}

   			var (
   				model   string
   				answers map[string]Answer
   				err     error
   			)

   			got := recordtest.Run(t, func(ctx context.Context) { model, answers, err = c.client.Ask(ctx, c.state, yesNo) }).Kind("decision")
   			if len(got) != 1 {
   				t.Fatalf("%d decision steps, want 1", len(got))
   			}

   			step := got[0]
   			if (err != nil) != c.failed || step["backend"] != c.backend || (c.model != "" && step["model"] != c.model) {
   				t.Errorf("err = %v, step = %.300v", err, step)
   			}

   			if step["state"] == "" || step["questions"].(map[string]any)["q0"] == nil {
   				t.Errorf("step = %.300v, want state and questions", step)
   			}

   			if c.failed {
   				if step["error"] != err.Error() || step["answers"] != nil {
   					t.Errorf("error = %v, want %v and no answers", step["error"], err)
   				}

   				return
   			}

   			answer, _ := step["answers"].(map[string]any)["q0"].(map[string]any)
   			if step["error"] != nil || step["model"] != model || answer["noul"] != *answers["q0"].Noul {
   				t.Errorf("step = %v, want the answer %v of %s", step, answers, model)
   			}
   		})
   	}
   }
   ```

   Run `gofmt -w` on the file. The stand-in `server` answers every question with 0.5 as model `m1`.

2. Run `go test ./internal/backend/d1 -run TestDecisionStep`. Expected: FAIL with `0 decision steps, want 1`.
3. In `internal/backend/d1/d1.go` import `MOD/internal/record`. Rename the method `request` to `answer`, change its results to `(resp *wireResponse, backend string, err error)` and put this new `request` in front of it:

   ```go
   // The backend a decision step names.
   const (
   	askedEndpoint = "endpoint"
   	askedFallback = "fallback"
   )

   // decisionStep is what a debug record holds of one request.
   type decisionStep struct {
   	State     string                  `json:"state"`
   	Questions map[string]wireQuestion `json:"questions"`
   	Answers   map[string]Answer       `json:"answers,omitempty"`
   	Model     string                  `json:"model,omitempty"`
   	// Backend is endpoint, claude_p or fallback, empty when none was asked.
   	Backend string `json:"backend,omitempty"`
   	Error   string `json:"error,omitempty"`
   	Ms      int64  `json:"ms"`
   }

   // request answers body, see answer, and adds the step to the debug record of the call.
   func (c *Client) request(ctx context.Context, body wireRequest) (*wireResponse, error) {
   	start := time.Now()
   	resp, backend, err := c.answer(ctx, body)

   	step := decisionStep{State: body.State, Questions: body.Questions, Model: body.Model, Backend: backend, Ms: time.Since(start).Milliseconds()}
   	if err != nil {
   		step.Error = err.Error()
   	} else {
   		step.Answers, step.Model = resp.Answers, resp.Model
   	}

   	record.Step(ctx, "decision", step)

   	return resp, err
   }
   ```

4. The body of `answer` keeps every line that decides something; only its returns change (keep the existing comments and start its doc comment with `answer answers body ...; backend names who was asked, "" when nobody was`):

   ```go
   func (c *Client) answer(ctx context.Context, body wireRequest) (resp *wireResponse, backend string, err error) {
   	tooLong := utf8.RuneCountInString(body.State) > MaxStateRunes
   	if tooLong && c.Backend == BackendClaudeP {
   		return nil, "", ErrStateTooLong
   	}

   	// Whether Claude may answer for the endpoint.
   	stepIn := c.Fallback && c.Backend != BackendClaudeP && !tooLong

   	c.mu.Lock()
   	closed := c.closed(stepIn)
   	c.mu.Unlock()

   	if closed {
   		return nil, "", ErrCoolingDown
   	}

   	if c.Backend != BackendClaudeP && c.Check != nil {
   		if err := c.clearText(ctx, payload(body)); err != nil {
   			return nil, "", err
   		}
   	}

   	c.mu.Lock()
   	// The cooldown may have changed during the check.
   	if c.closed(stepIn) {
   		c.mu.Unlock()

   		return nil, "", ErrCoolingDown
   	}

   	c.Counters.requests.Add(1)
   	viaClaude := time.Now().Before(c.downTill)
   	c.mu.Unlock()

   	if viaClaude {
   		return c.fallback(ctx, body, time.Now().Add(c.Timeout), "")
   	}

   	if c.Backend == BackendClaudeP {
   		resp, err := c.ask(ctx, body, time.Now().Add(c.Timeout))
   		if errors.Is(err, claudep.ErrSlotWait) {
   			// No child ran before the deadline: that says nothing about the backend.
   			return nil, "", err
   		}

   		// Neither does a caller that gave up.
   		if err != nil && ctx.Err() == nil {
   			c.fail(false)
   		}

   		return resp, BackendClaudeP, err
   	}

   	select {
   	case c.sem <- struct{}{}:
   	case <-ctx.Done():
   		return nil, "", ctx.Err()
   	}

   	start := time.Now()
   	resp, err = c.post(ctx, body)
   	<-c.sem

   	if err == nil {
   		return resp, askedEndpoint, nil
   	}

   	var se *StatusError

   	isStatus := errors.As(err, &se) && se.Code >= 400 && se.Code <= 599

   	// A caller that gave up says nothing about the endpoint.
   	if ctx.Err() == nil {
   		if isStatus && se.refused() {
   			// Counted, but the backend stays open.
   			c.Counters.failures.Add(1)
   		} else {
   			c.fail(isStatus)
   		}
   	}

   	if stepIn && isStatus {
   		return c.fallback(ctx, body, start.Add(c.Timeout), askedEndpoint)
   	}

   	return nil, askedEndpoint, err
   }
   ```

   `c.ask` returns a nil response with every error, so `return resp, BackendClaudeP, err` returns what it returned before.

5. `fallback` gets a last parameter and the second result:

   ```go
   // fallback answers through Claude after the endpoint failed with a status. A failed answer counts
   // as a failure and closes the fallback for its own cooldown; the endpoint's cooldown stays as it is.
   // asked is the backend that was asked before; it stays the result when no child runs here.
   func (c *Client) fallback(ctx context.Context, body wireRequest, deadline time.Time, asked string) (resp *wireResponse, backend string, err error) {
   	c.mu.Lock()
   	open := time.Now().Before(c.fallbackDownTill)
   	c.mu.Unlock()

   	if open {
   		return nil, asked, ErrCoolingDown
   	}

   	resp, err = c.ask(ctx, body, deadline)

   	// As for the backend: a call that got no child slot says nothing about Claude.
   	if errors.Is(err, claudep.ErrSlotWait) {
   		return nil, asked, err
   	}

   	if err != nil && ctx.Err() == nil {
   		c.Counters.failures.Add(1)

   		c.mu.Lock()
   		c.fallbackDownTill = time.Now().Add(c.cooldown())
   		c.mu.Unlock()
   	}

   	return resp, askedFallback, err
   }
   ```

6. Run `go test ./internal/backend/d1`. Expected: `ok`, the old tests included.
7. Commit: `git add services/aidevassist/internal/backend/d1 && git commit -m "d1: debug step decision"`.

### Task 8: Step child

Files: change `internal/backend/claudep/claudep.go`; create `internal/backend/claudep/step_test.go`.

Consumes: `record.Step`, `record.Omitted`, `recordtest.Run`. Produces: `step child`.

Requirements: section 6 row `child`, R6.3.

1. Write `internal/backend/claudep/step_test.go`:

   ```go
   package claudep

   import (
   	"context"
   	"errors"
   	"fmt"
   	"os"
   	"strings"
   	"testing"
   	"time"

   	"MOD/internal/record/recordtest"
   	"MOD/internal/sched"
   )

   func TestChildStep(t *testing.T) {
   	const private = "value-of-the-environment"

   	good, _ := fake(t, "echo answer")
   	failing, _ := fake(t, "echo partial; echo broken >&2; exit 3")
   	loud, _ := fake(t, fmt.Sprintf("head -c %d /dev/zero | tr '\\0' x", maxOutput+10))

   	full := runner(good)
   	full.Limit = sched.New(1)

   	release, err := full.Limit.Acquire(context.Background(), nil)
   	if err != nil {
   		t.Fatal(err)
   	}
   	defer release()

   	for name, c := range map[string]struct {
   		runner *Runner
   		stdout any
   		failed bool
   	}{
   		"success":      {runner(good), "answer\n", false},
   		"exit error":   {runner(failing), "partial\n", true},
   		"failed start": {runner("/nonexistent/claude"), "", true},
   		"slot wait":    {full, "", true},
   		"cut stdout":   {runner(loud), map[string]any{"omittedBytes": float64(maxOutput)}, false},
   	} {
   		t.Run(name, func(t *testing.T) {
   			var (
   				out []byte
   				err error
   			)

   			env := []string{"PATH=" + os.Getenv("PATH"), "PRIVATE=" + private}

   			got := recordtest.Run(t, func(ctx context.Context) {
   				ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
   				if name == "slot wait" {
   					cancel()
   				}
   				defer cancel()

   				out, err = c.runner.run(ctx, t.TempDir(), env, []string{"-p", "--model", "haiku"}, "the prompt")
   			})

   			steps := got.Kind("child")
   			if len(steps) != 1 {
   				t.Fatalf("%d child steps, want 1", len(steps))
   			}

   			step := steps[0]
   			if fmt.Sprint(step["args"]) != "[-p --model haiku]" || step["stdin"] != "the prompt" || fmt.Sprint(step["stdout"]) != fmt.Sprint(c.stdout) {
   				t.Errorf("step = %.300v", step)
   			}

   			if (err != nil) != c.failed || (step["error"] != nil) != c.failed || (c.failed && (step["error"] != err.Error() || out != nil)) {
   				t.Errorf("err = %v, output %.50q, step error %v", err, out, step["error"])
   			}

   			if name == "slot wait" && !errors.Is(err, ErrSlotWait) {
   				t.Errorf("err = %v, want ErrSlotWait", err)
   			}

   			if strings.Contains(got.Scanned, private) {
   				t.Error("the environment of the child is in the record")
   			}
   		})
   	}
   }
   ```

   `sched.Acquire` returns an error for a context that is done while the only slot is taken.

2. Run `go test ./internal/backend/claudep -run TestChildStep`. Expected: FAIL with `0 child steps, want 1`.
3. In `internal/backend/claudep/claudep.go` import `MOD/internal/record`. Replace `run` by:

   ```go
   // childStep is what a debug record holds of one child. It never holds the environment.
   type childStep struct {
   	Args  []string `json:"args"`
   	Stdin string   `json:"stdin"`
   	// Stdout is the text, or record.Omitted when it reached maxOutput and is therefore cut.
   	Stdout any    `json:"stdout"`
   	Error  string `json:"error,omitempty"`
   	Ms     int64  `json:"ms"`
   }

   // run runs one child, see child, and adds the step to the debug record of the call.
   func (r *Runner) run(ctx context.Context, dir string, env, args []string, stdin string) ([]byte, error) {
   	start := time.Now()
   	out, err := r.child(ctx, dir, env, args, stdin)

   	step := childStep{Args: append([]string{}, args...), Stdin: stdin, Stdout: string(out), Ms: time.Since(start).Milliseconds()}
   	if len(out) >= maxOutput {
   		step.Stdout = record.Omitted{Bytes: maxOutput}
   	}

   	if err != nil {
   		step.Error = err.Error()
   	}

   	record.Step(ctx, "child", step)

   	if err != nil {
   		return nil, err
   	}

   	return out, nil
   }
   ```

4. The old body of `run` becomes `child` with the same parameters and results and its old doc comment, whose first words become `child acquires a child slot, ...`; add the sentence `What the child printed is returned with an error too.` Change exactly two returns, both after `proc.Wait`: `return nil, cause` becomes `return out.Bytes(), cause`, and `return nil, fmt.Errorf("claude: %w%s", err, tail(errb.String()))` becomes `return out.Bytes(), fmt.Errorf("claude: %w%s", err, tail(errb.String()))`. `proc.Wait` returns only after `cmd.Wait`, so the buffer is not written any more.
5. Run `go test ./internal/backend/claudep`. Expected: `ok`.
6. Commit: `git add services/aidevassist/internal/backend/claudep && git commit -m "claudep: debug step child"`.

### Task 9: Step filter

Files: change `internal/lens/filter.go`; create `internal/lens/step_test.go`.

Consumes: `record.Step`, `recordtest.Run`. Produces: `step filter`.

Requirements: section 6 row `filter`, R6.3.

1. Write `internal/lens/step_test.go`:

   ```go
   package lens

   import (
   	"context"
   	"errors"
   	"fmt"
   	"testing"

   	"MOD/internal/api"
   	"MOD/internal/backend/rg"
   	"MOD/internal/record/recordtest"
   )

   func TestFilterStep(t *testing.T) {
   	hits := rg.Result{Hits: []rg.Hit{{Path: "a.go", Line: 1}, {Path: "b.go", Line: 2}}, Total: 2}

   	filtered := func(j *fakeJudge) (map[string]any, api.LensResult) {
   		t.Helper()

   		e, p := judged(&fakeSearch{res: hits}, j)

   		var res api.LensResult

   		got := recordtest.Run(t, func(ctx context.Context) {
   			res, _ = e.Run(ctx, p, api.Lens{ID: "l", Kind: api.KindText, Query: "parse"})
   		}).Kind("filter")
   		if len(got) != 1 {
   			t.Fatalf("%d filter steps, want 1", len(got))
   		}

   		return got[0], res
   	}

   	step, res := filtered(&fakeJudge{scores: map[string]float64{"a.go:1": 0.95, "b.go:2": 0.1}})
   	if step["query"] != "parse" || len(step["items"].([]any)) != 2 || fmt.Sprint(step["scores"]) != "[0.95 0.1]" || step["reject"] != 0.35 || fmt.Sprint(step["dropped"]) != "[1]" || step["error"] != nil {
   		t.Errorf("step = %v", step)
   	}

   	if len(res.Evidence) != 1 || !res.Filtered {
   		t.Errorf("result = %+v", res)
   	}

   	step, res = filtered(&fakeJudge{err: errors.New("decision model: status 500")})
   	if step["error"] != "decision model: status 500" || step["scores"] != nil || fmt.Sprint(step["dropped"]) != "[]" || res.Filtered || len(res.Evidence) != 2 {
   		t.Errorf("failed judge: step = %v, result = %+v", step, res)
   	}
   }
   ```

2. Run `go test ./internal/lens -run TestFilterStep`. Expected: FAIL with `0 filter steps, want 1`.
3. In `internal/lens/filter.go` import `time` and `MOD/internal/record`, and add:

   ```go
   // filterStep is what a debug record holds of one filter.
   type filterStep struct {
   	Query  string    `json:"query"`
   	Items  []string  `json:"items"`
   	Scores []float64 `json:"scores,omitempty"`
   	Reject float64   `json:"reject"`
   	// Dropped are indices into Items.
   	Dropped []int  `json:"dropped"`
   	Error   string `json:"error,omitempty"`
   	Ms      int64  `json:"ms"`
   }

   func recordFilter(ctx context.Context, query string, items []string, scores []float64, reject float64, err error, took time.Duration) {
   	step := filterStep{Query: query, Items: items, Scores: scores, Reject: reject, Dropped: []int{}, Ms: took.Milliseconds()}

   	if err != nil {
   		step.Error = err.Error()
   	} else {
   		for i, s := range scores {
   			if s <= reject {
   				step.Dropped = append(step.Dropped, i)
   			}
   		}
   	}

   	record.Step(ctx, "filter", step)
   }
   ```

4. In `filter` replace the lines from `scores, hits, err := e.Judge.Score(...)` to the end of the block `if err != nil || len(scores) != len(items) { ... }` by:

   ```go
   	start := time.Now()
   	scores, hits, err := e.Judge.Score(ctx, p.Task, l.Query, items)
   	took := time.Since(start)
   	st.VerdictHits += hits
   	st.VerdictMisses += len(items) - hits

   	if err == nil && len(scores) != len(items) {
   		err = fmt.Errorf("decision model answered %d scores for %d items", len(scores), len(items))
   	}

   	recordFilter(ctx, l.Query, items, scores, p.Reject, err, took)

   	if err != nil {
   		res.Gaps = append(res.Gaps, clip("not filtered: "+reason(err, p.Timeout)))

   		return res
   	}
   ```

5. Run `go test ./internal/lens`. Expected: `ok`.
6. Commit: `git add services/aidevassist/internal/lens && git commit -m "lens: debug step filter"`.

### Task 10: Step external and the guarded diff

Files: change `internal/loop/loop.go`, `internal/advise/advise.go`; create `internal/loop/step_test.go`, `internal/advise/guard_test.go`.

Consumes: `record.Step`, `record.Guard`, `recordtest.Run`. Produces: `step external`, `guarded diff`.

Requirements: section 6 row `external`, R6.2, R6.3.

1. Write `internal/loop/step_test.go`:

   ```go
   package loop

   import (
   	"context"
   	"net/http"
   	"strings"
   	"testing"

   	"MOD/internal/api"
   	"MOD/internal/egress"
   	"MOD/internal/record/recordtest"
   )

   func TestExternalStep(t *testing.T) {
   	f := newFixture(t, answered, egress.BackendExternal)

   	ask := func() (map[string]any, *api.LoopOutput, string) {
   		t.Helper()

   		var out *api.LoopOutput

   		got := recordtest.Run(t, func(ctx context.Context) {
   			var err error
   			if out, err = f.l.Run(ctx, f.eff(egress.BackendExternal), summarizeReq); err != nil {
   				t.Fatal(err)
   			}
   		})

   		steps := got.Kind("external")
   		if len(steps) != 1 {
   			t.Fatalf("%d external steps, want 1", len(steps))
   		}

   		return steps[0], out, got.Scanned
   	}

   	step, out, scanned := ask()
   	if step["prompt"] != "Summarize" || step["answer"] != externalAnswer || step["model"] != "real-model" || step["error"] != nil || out.Text != externalAnswer {
   		t.Errorf("step = %v, output = %+v", step, out)
   	}

   	if strings.Contains(scanned, "package a") || strings.Contains(scanned, loopToken) {
   		t.Error("the appended file or the token is in the record")
   	}

   	f.llm.set(func(m *llmMock) { m.status = http.StatusBadRequest })

   	step, out, _ = ask()
   	if step["error"] == nil || step["answer"] != nil || step["model"] != "m1" || out.Fallback != "llm_failed" {
   		t.Errorf("failed request: step = %v, output = %+v", step, out)
   	}
   }
   ```

2. Write `internal/advise/guard_test.go`:

   ```go
   package advise

   import (
   	"context"
   	"strings"
   	"testing"

   	"MOD/internal/record/recordtest"
   )

   // The reviewer gets a cut diff; the scan of the debug record gets all of it.
   func TestTheUncutDiffIsGuarded(t *testing.T) {
   	r := &fakeReviewer{}
   	a := advisor(r)
   	a.Git = &fakeGit{status: " M a.go", diff: strings.Repeat("h", 60) + "CUTAWAY" + strings.Repeat("t", 60)}

   	got := recordtest.Run(t, func(ctx context.Context) {
   		a.Run(ctx, NewSessions(), call(func(c *Call) { c.In.Diff = true }))
   	})

   	if !strings.Contains(got.Scanned, "CUTAWAY") {
   		t.Error("the scan did not get the uncut diff")
   	}

   	if len(r.got) != 1 || strings.Contains(r.got[0].Input, "CUTAWAY") {
   		t.Error("the prompt holds the part that was cut away")
   	}
   }
   ```

3. Run `go test ./internal/loop ./internal/advise`. Expected: FAIL with `0 external steps, want 1` and `the scan did not get the uncut diff`.
4. In `internal/loop/loop.go` import `MOD/internal/record` and replace `ask` by:

   ```go
   // externalStep is what a debug record holds of one request to llm.url: not the files appended to it.
   type externalStep struct {
   	Prompt string `json:"prompt"`
   	Answer string `json:"answer,omitempty"`
   	Model  string `json:"model,omitempty"`
   	Error  string `json:"error,omitempty"`
   	Ms     int64  `json:"ms"`
   }

   // ask sends the cleared bytes, see chat, and adds the step to the debug record of the call.
   func (l *Loop) ask(ctx context.Context, cleared *egress.Cleared) (*llm.Reply, error) {
   	start := time.Now()
   	reply, err := l.chat(ctx, cleared)

   	step := externalStep{Prompt: cleared.Text, Model: l.Gate.Model, Ms: time.Since(start).Milliseconds()}
   	if err != nil {
   		step.Error = err.Error()
   	} else {
   		step.Answer = reply.Content
   		if reply.Model != "" {
   			step.Model = reply.Model
   		}
   	}

   	record.Step(ctx, "external", step)

   	return reply, err
   }

   // chat sends the cleared bytes with their fixed framing to llm.url as one user message.
   func (l *Loop) chat(ctx context.Context, cleared *egress.Cleared) (*llm.Reply, error) {
   	client, err := llm.New(l.LLM.URL, l.LLM.TokenFile)
   	if err != nil {
   		return nil, err
   	}

   	client.MaxTokens, client.Timeout = l.LLM.MaxTokens, llmTimeout

   	return client.Chat(ctx, llm.Request{Model: l.Gate.Model, ReasoningEffort: l.LLM.Effort, Messages: []llm.Message{{Role: "user", Content: externalPrompt(cleared)}}})
   }
   ```

5. In `internal/advise/advise.go` import `MOD/internal/record` and put into `changes`, directly before the line `cut, was := delegate.CutMiddle(diff, a.DiffBytes)`:

   ```go
   // The record of the call holds the cut diff: a secret across the cut must still be found.
   record.Guard(ctx, diff)
   ```

6. Run `go test ./internal/loop ./internal/advise`. Expected: `ok` for both.
7. Commit: `git add services/aidevassist/internal/loop services/aidevassist/internal/advise && git commit -m "loop, advise: debug step external and the guarded diff"`.

### Task 11: api.RejectedCall and rpc.Client.Rejected

Files: create `internal/api/debug.go`; change `internal/api/api_test.go`, `internal/rpc/rpc.go`, `internal/rpc/rpc_test.go`.

Consumes: nothing. Produces: `api.RejectedCall`; `rpc.Client.Rejected`, the method `(*Client).Rejected(ctx context.Context, req api.RejectedCall) error`.

Requirements: R7.1, R7.3 (client).

1. Append to `internal/api/api_test.go`:

   ```go
   func TestRejectedCallWireNames(t *testing.T) {
   	checkWire(t, map[string]wireCase{
   		"minimal": {RejectedCall{Scope: Scope{ProjectDir: "/p"}, Tool: "gate", Error: "e"}, `{"scope":{"projectDir":"/p"},"tool":"gate","error":"e"}`},
   		"full": {
   			RejectedCall{Scope: Scope{ProjectDir: "/p"}, Tool: "gate", Arguments: json.RawMessage(`{"a":1}`), Error: "e", Truncated: true},
   			`{"scope":{"projectDir":"/p"},"tool":"gate","arguments":{"a":1},"error":"e","truncated":true}`,
   		},
   	})
   }
   ```

2. Append to `internal/rpc/rpc_test.go`:

   ```go
   func TestRejectedNeedsNoAnswerBody(t *testing.T) {
   	var path string

   	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
   		path = r.Method + " " + r.URL.Path

   		w.WriteHeader(http.StatusNoContent)
   	})

   	if err := c.Rejected(context.Background(), api.RejectedCall{Tool: "gate", Error: "e"}); err != nil || path != "POST /v1/debug/rejected" {
   		t.Errorf("Rejected = %v on %s", err, path)
   	}
   }

   func TestRejectedReturnsTheDaemonsError(t *testing.T) {
   	c := serve(t, func(w http.ResponseWriter, _ *http.Request) {
   		w.WriteHeader(http.StatusBadRequest)
   		_, _ = w.Write([]byte(`{"error":{"code":"bad_request","message":"m"}}`))
   	})

   	err := c.Rejected(context.Background(), api.RejectedCall{})

   	var rpcErr *Error
   	if !errors.As(err, &rpcErr) || rpcErr.Status != http.StatusBadRequest || rpcErr.Code != api.CodeBadRequest {
   		t.Errorf("err = %#v, want bad_request with status 400", err)
   	}
   }
   ```

3. Run `go test ./internal/api ./internal/rpc`. Expected: build failures, `undefined: RejectedCall`.
4. Write `internal/api/debug.go`:

   ```go
   package api

   import "encoding/json"

   // RejectedCall is the body of POST /v1/debug/rejected: a tool call that the session wrapper refused
   // itself, so that the daemon never saw it. Truncated says that a size marker stands for the
   // arguments or the error.
   type RejectedCall struct {
   	Scope     Scope           `json:"scope"`
   	Tool      string          `json:"tool"`
   	Arguments json.RawMessage `json:"arguments,omitempty"`
   	Error     string          `json:"error"`
   	Truncated bool            `json:"truncated,omitempty"`
   }
   ```

5. In `internal/rpc/rpc.go` add after `Advise`:

   ```go
   // Rejected reports a call the wrapper refused: POST /v1/debug/rejected. The answer has no body.
   func (c *Client) Rejected(ctx context.Context, req api.RejectedCall) error {
   	return c.do(ctx, http.MethodPost, "/v1/debug/rejected", req, nil)
   }
   ```

   and in `do`, directly before `if err := json.Unmarshal(data, out); err != nil {`:

   ```go
   if out == nil {
   	return nil
   }
   ```

   Add to `do` the doc comment `// do sends in, if any, and decodes the answer into out; a nil out expects no body.`

6. Run `go test ./internal/api ./internal/rpc`. Expected: `ok` for both.
7. Commit: `git add services/aidevassist/internal/api services/aidevassist/internal/rpc && git commit -m "api, rpc: report of a refused call"`.

### Task 12: The wrapper reports its refusals

Files: create `internal/front/report.go`, `internal/front/report_test.go`; change `internal/front/server.go`, `internal/front/delegate.go`, `internal/front/server_test.go`, `internal/front/delegate_test.go`, `cmd/aidevassist/mcp.go`, `cmd/aidevassist/mcp_test.go`.

Consumes: `api.RejectedCall`; `rpc.Client.Rejected`, the method `(*Client).Rejected(ctx context.Context, req api.RejectedCall) error`; `debug.* keys`.

Produces: `front.NewServer`, now `NewServer(d, scope, advise, catalog, report) (*mcp.Server, func())`.

Requirements: R7.3 (interface), R7.4, R7.5.

1. In `internal/front/server_test.go`: give `fakeDaemon` the fields

   ```go
   // rejected holds the reports of refused calls; rejectErr answers them, rejectHang waits for their context.
   rejected   []api.RejectedCall
   rejectErr  error
   rejectHang bool
   ```

   and the method

   ```go
   func (f *fakeDaemon) Rejected(ctx context.Context, req api.RejectedCall) error {
   	f.mu.Lock()
   	f.rejected = append(f.rejected, req)
   	f.mu.Unlock()

   	if f.rejectHang {
   		<-ctx.Done()

   		return ctx.Err()
   	}

   	return f.rejectErr
   }
   ```

   Give `sessionOptions` the fields `report bool` and `wait *func()` (comment: `wait receives the wait function of the server`), and in `openSession` replace the call of `NewServer` by:

   ```go
   server, wait := NewServer(d, o.scope, o.advise, o.catalog, o.report)
   if o.wait != nil {
   	*o.wait = wait
   }
   ```

   In `internal/front/delegate_test.go` make `TestNewServerBuildsEverySchema`:

   ```go
   func TestNewServerBuildsEverySchema(t *testing.T) {
   	if server, wait := NewServer(delegateFake(), api.Scope{ProjectDir: "/repo"}, true, nil, false); server == nil || wait == nil {
   		t.Fatal("NewServer returned nil")
   	}
   }
   ```

2. Write `internal/front/report_test.go`:

   ```go
   package front

   import (
   	"context"
   	"encoding/json"
   	"errors"
   	"strings"
   	"testing"
   	"time"

   	"github.com/modelcontextprotocol/go-sdk/mcp"

   	"MOD/internal/api"
   	"MOD/internal/rpc"
   )

   var reportScope = api.Scope{ProjectDir: "/repo", Client: api.ClientMCP, PID: 7, SessionID: "s"}

   // misspelt is a call the schema refuses.
   var misspelt = map[string]any{"question": "q", "txt": "a text"}

   func reporting(t *testing.T, d *fakeDaemon, on bool) (*mcp.ClientSession, func()) {
   	t.Helper()

   	var wait func()

   	s := openSession(t, d, sessionOptions{scope: reportScope, report: on, wait: &wait, advise: true, version: legacyProtocol, roots: []string{"file:///work/a"}})

   	return s, wait
   }

   func TestRefusalsAreReportedOnce(t *testing.T) {
   	d := delegateFake()
   	s, wait := reporting(t, d, true)

   	res := callTool(t, s, GateTool, misspelt)
   	if !res.IsError {
   		t.Fatal("the misspelt call was accepted")
   	}

   	if _, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: "no_such_tool", Arguments: map[string]any{"a": 1}}); err == nil {
   		t.Fatal("the unknown tool was accepted")
   	}

   	wait()

   	if len(d.rejected) != 2 {
   		t.Fatalf("%d reports, want 2: %+v", len(d.rejected), d.rejected)
   	}

   	byTool := map[string]api.RejectedCall{}
   	for _, r := range d.rejected {
   		byTool[r.Tool] = r
   	}

   	gate := byTool[GateTool]
   	if gate.Scope.PID != 7 || gate.Scope.SessionID != "s" || gate.Scope.ExtraDirs != nil || gate.Error != res.Content[0].(*mcp.TextContent).Text || gate.Truncated {
   		t.Errorf("report = %+v", gate)
   	}

   	var args map[string]any
   	if err := json.Unmarshal(gate.Arguments, &args); err != nil || args["txt"] != "a text" {
   		t.Errorf("arguments = %s, %v", gate.Arguments, err)
   	}

   	if unknown := byTool["no_such_tool"]; !strings.Contains(unknown.Error, "no_such_tool") {
   		t.Errorf("report = %+v", unknown)
   	}

   	// After wait began nothing is reported any more.
   	callTool(t, s, GateTool, misspelt)
   	wait()

   	if len(d.rejected) != 2 {
   		t.Errorf("%d reports after wait", len(d.rejected))
   	}
   }

   func TestNoReportWithTheSwitchOffOrAfterTheDaemonWasAsked(t *testing.T) {
   	off := delegateFake()
   	s, wait := reporting(t, off, false)
   	callTool(t, s, GateTool, misspelt)
   	wait()

   	failing := delegateFake()
   	failing.err = &rpc.Error{Status: 502, Code: api.CodeUpstream, Message: "down"}
   	s, wait = reporting(t, failing, true)

   	for _, name := range []string{GateTool, TriageTool, SummarizeTool} {
   		if !callTool(t, s, name, validDelegateArgs[name]).IsError {
   			t.Errorf("%s: want a tool error", name)
   		}
   	}

   	callTool(t, s, AdviseTool, map[string]any{"stage": "plan", "question": "q"})
   	callTool(t, s, ToolName, validArgs)
   	wait()

   	if len(off.rejected)+len(failing.rejected) != 0 {
   		t.Errorf("reports = %+v, %+v; want none", off.rejected, failing.rejected)
   	}
   }

   func TestAFailingReportChangesNothing(t *testing.T) {
   	d := delegateFake()
   	want, _ := reporting(t, d, false)
   	text := callTool(t, want, GateTool, misspelt).Content[0].(*mcp.TextContent).Text

   	d.rejectErr = errors.New("daemon gone")
   	s, wait := reporting(t, d, true)

   	if res := callTool(t, s, GateTool, misspelt); !res.IsError || res.Content[0].(*mcp.TextContent).Text != text {
   		t.Errorf("result = %+v, want %q", res.Content, text)
   	}

   	wait()
   }

   func TestAHangingReportDelaysNothing(t *testing.T) {
   	d := delegateFake()
   	d.rejectHang = true
   	s, wait := reporting(t, d, true)

   	begin := time.Now()
   	callTool(t, s, GateTool, misspelt)

   	if took := time.Since(begin); took > 700*time.Millisecond {
   		t.Errorf("the result took %v", took)
   	}

   	begin = time.Now()
   	wait()

   	if took := time.Since(begin); took > 1500*time.Millisecond {
   		t.Errorf("wait took %v, want at most 1 s", took)
   	}
   }

   func TestOversizedReportsAreMarked(t *testing.T) {
   	big := json.RawMessage(`"` + strings.Repeat("a", maxReport) + `"`)

   	got, ok := fitted(api.RejectedCall{Tool: "gate", Arguments: big, Error: "e"})
   	if !ok || !got.Truncated || string(got.Arguments) != `{"omittedBytes":1048578}` || got.Error != "e" {
   		t.Errorf("arguments: %v, %.100s", ok, got.Arguments)
   	}

   	got, ok = fitted(api.RejectedCall{Tool: "gate", Arguments: big, Error: strings.Repeat("e", maxReport)})
   	if !ok || !got.Truncated || got.Error != `{"omittedBytes":1048576}` {
   		t.Errorf("error: %v, %.100s", ok, got.Error)
   	}

   	if _, ok = fitted(api.RejectedCall{Tool: strings.Repeat("t", maxReport)}); ok {
   		t.Error("a report that stays too large is not sent")
   	}

   	small := api.RejectedCall{Tool: "gate", Arguments: json.RawMessage(`{}`), Error: "e"}
   	if got, ok = fitted(small); !ok || got.Truncated || string(got.Arguments) != `{}` {
   		t.Errorf("small = %+v", got)
   	}
   }
   ```

   `d.rejected` is read after `wait`, which returns only when the reports are done.

3. In `cmd/aidevassist/mcp_test.go` add (imports `net`, `net/http`, `slices`, `sync`, `time`):

   ```go
   // One request at the start gives the switches of advise and of the reports.
   func TestMCPReadsBothSwitchesWithOneRequest(t *testing.T) {
   	for name, c := range map[string]struct {
   		collect string
   		reports int
   	}{"on": {"true", 1}, "off": {"false", 0}} {
   		t.Run(name, func(t *testing.T) {
   			var (
   				mu   sync.Mutex
   				seen []string
   			)

   			socket := filepath.Join(t.TempDir(), "d.sock")

   			ln, err := net.Listen("unix", socket)
   			if err != nil {
   				t.Fatal(err)
   			}

   			srv := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
   				mu.Lock()
   				seen = append(seen, r.URL.Path)
   				mu.Unlock()

   				if r.URL.Path != "/v1/config" {
   					w.WriteHeader(http.StatusNoContent)

   					return
   				}

   				_, _ = w.Write([]byte(`{"entries":[{"key":"advise.mode","value":"brief"},{"key":"debug.collect","value":` + c.collect + `}]}`))
   			})}

   			go func() { _ = srv.Serve(ln) }()

   			t.Cleanup(func() { _ = srv.Close() })

   			ctx := t.Context()

   			t.Setenv("CLAUDE_PROJECT_DIR", gitRepo(t, ""))

   			serverSide, clientSide := mcp.NewInMemoryTransports()
   			done := make(chan error, 1)

   			go func() { done <- serveMCP(ctx, socket, serverSide, io.Discard) }()

   			s, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, clientSide, nil)
   			if err != nil {
   				t.Fatal(err)
   			}

   			list, err := s.ListTools(ctx, nil)
   			if err != nil || !slices.ContainsFunc(list.Tools, func(tool *mcp.Tool) bool { return tool.Name == front.AdviseTool }) {
   				t.Errorf("advise is not listed (%v)", err)
   			}

   			if !callTool(t, s, front.GateTool, map[string]any{"question": "q", "txt": "t"}).IsError {
   				t.Error("the misspelt call was accepted")
   			}

   			_ = s.Close()

   			// serveMCP waits for the report before it returns.
   			if err := <-done; err != nil {
   				t.Errorf("serveMCP: %v", err)
   			}

   			mu.Lock()
   			defer mu.Unlock()

   			count := func(path string) (n int) {
   				for _, p := range seen {
   					if p == path {
   						n++
   					}
   				}

   				return n
   			}

   			if count("/v1/config") != 1 || count("/v1/debug/rejected") != c.reports || len(seen) != 1+c.reports {
   				t.Errorf("requests = %v, want one for the configuration and %d reports", seen, c.reports)
   			}
   		})
   	}
   }
   ```

4. Run `go test ./internal/front ./cmd/aidevassist`. Expected: build failures (`too many arguments in call to NewServer`, `undefined: fitted`).
5. Write `internal/front/report.go`:

   ```go
   package front

   import (
   	"context"
   	"encoding/json"
   	"strconv"
   	"strings"
   	"sync"
   	"sync/atomic"
   	"time"

   	"github.com/modelcontextprotocol/go-sdk/mcp"

   	"MOD/internal/api"
   )

   const (
   	// maxReport is the largest body of a report: the body limit of the daemon.
   	maxReport = 1 << 20
   	// reportTimeout bounds one report, and the wait for all of them when the session ends.
   	reportTimeout = time.Second
   )

   type askedKey struct{}

   // markAsked notes in ctx that the daemon is asked: it records the call itself then.
   func markAsked(ctx context.Context) {
   	if asked, ok := ctx.Value(askedKey{}).(*atomic.Bool); ok {
   		asked.Store(true)
   	}
   }

   // reporter tells the daemon about calls that the server refused before the daemon was asked: an
   // unknown tool, or an input that does not match the schema.
   type reporter struct {
   	send  func(context.Context, api.RejectedCall) error
   	scope api.Scope

   	mu     sync.Mutex
   	closed bool
   	wg     sync.WaitGroup
   }

   // middleware watches the tool calls. It changes neither result nor error.
   func (r *reporter) middleware(next mcp.MethodHandler) mcp.MethodHandler {
   	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
   		call, ok := req.(*mcp.CallToolRequest)
   		if !ok || call.Params == nil {
   			return next(ctx, method, req)
   		}

   		asked := &atomic.Bool{}

   		res, err := next(context.WithValue(ctx, askedKey{}, asked), method, req)
   		if text, refused := refusal(res, err); refused && !asked.Load() {
   			r.report(ctx, api.RejectedCall{Scope: r.scope, Tool: call.Params.Name, Arguments: call.Params.Arguments, Error: text})
   		}

   		return res, err
   	}
   }

   // refusal returns the error text of a failed call.
   func refusal(res mcp.Result, err error) (string, bool) {
   	if err != nil {
   		return err.Error(), true
   	}

   	out, ok := res.(*mcp.CallToolResult)
   	if !ok || out == nil || !out.IsError {
   		return "", false
   	}

   	var texts []string

   	for _, c := range out.Content {
   		if text, ok := c.(*mcp.TextContent); ok {
   			texts = append(texts, text.Text)
   		}
   	}

   	return strings.Join(texts, "\n"), true
   }

   // report sends the report in the background, with a limit of its own.
   func (r *reporter) report(ctx context.Context, call api.RejectedCall) {
   	r.mu.Lock()
   	defer r.mu.Unlock()

   	if r.closed {
   		return
   	}

   	r.wg.Go(func() {
   		call, ok := fitted(call)
   		if !ok {
   			return
   		}

   		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), reportTimeout)
   		defer cancel()

   		// The report only helps debugging: that it failed is of no use to the caller of the tool.
   		_ = r.send(ctx, call)
   	})
   }

   // wait returns when the outstanding reports are finished, at the latest after reportTimeout. No
   // report starts after it began.
   func (r *reporter) wait() {
   	r.mu.Lock()
   	r.closed = true
   	r.mu.Unlock()

   	done := make(chan struct{})

   	go func() {
   		r.wg.Wait()
   		close(done)
   	}()

   	select {
   	case <-done:
   	case <-time.After(reportTimeout):
   	}
   }

   // fitted replaces the arguments, then the error by a size marker until the body is within the limit
   // of the daemon. ok is false when even that is not enough.
   func fitted(call api.RejectedCall) (out api.RejectedCall, ok bool) {
   	fits := func() bool {
   		body, err := json.Marshal(call)

   		return err == nil && len(body) <= maxReport
   	}

   	marker := func(n int) string { return `{"omittedBytes":` + strconv.Itoa(n) + `}` }

   	if fits() {
   		return call, true
   	}

   	call.Truncated = true

   	if len(call.Arguments) > 0 {
   		call.Arguments = json.RawMessage(marker(len(call.Arguments)))
   	}

   	if fits() {
   		return call, true
   	}

   	call.Error = marker(len(call.Error))

   	return call, fits()
   }
   ```

6. In `internal/front/delegate.go`, function `handler`, make `markAsked(ctx)` the first statement of the returned function, before `var zero O`, and add to the doc comment of `handler`: `It marks the call as one the daemon was asked about, see reporter.`
7. In `internal/front/server.go`: add to the interface `Daemon` the line `Rejected(ctx context.Context, req api.RejectedCall) error`; change the signature to

   ```go
   func NewServer(d Daemon, scope api.Scope, advise bool, catalog map[string]string, report bool) (server *mcp.Server, wait func()) {
   ```

   with `server = mcp.NewServer(...)` instead of `:=`, replace `return server` at its end by

   ```go
   	if !report {
   		return server, func() {}
   	}

   	r := &reporter{send: d.Rejected, scope: scope}
   	server.AddReceivingMiddleware(r.middleware)

   	return server, r.wait
   ```

   and add to its doc comment: `With report the server tells the daemon about calls it refused itself; wait returns when those reports are done, at the latest after a second.`

8. In `cmd/aidevassist/mcp.go` replace `adviseOn` by:

   ```go
   // switches asks the daemon once whether the tool advise is switched on and whether it wants reports
   // of refused calls (debug.collect). A tool that only refuses would waste context, so advise is left
   // out when it is off or the daemon does not answer in time; then nothing is reported either.
   func switches(ctx context.Context, c *rpc.Client, stderr io.Writer) (advise, report bool) {
   	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
   	defer cancel()

   	cfg, err := c.Config(ctx)
   	if err != nil {
   		fmt.Fprintf(stderr, "aidevassist mcp: the tool advise is not offered: %v\n", err)

   		return false, false
   	}

   	mode, ok := cfg.Entry("advise.mode")
   	collect, _ := cfg.Entry("debug.collect")

   	return ok && mode.Value != "off", collect.Value == true
   }
   ```

   and in `serveMCP` replace the line that builds and runs the server by:

   ```go
   	advise, report := switches(ctx, c, stderr)
   	server, wait := front.NewServer(c, scope, advise, gates.Notes(), report)

   	err = server.Run(ctx, t)

   	// Before the client is closed.
   	wait()
   ```

   Adjust the doc comment of `serveMCP`: `once at the start for the switches of advise and debug.collect`.

9. Run `go test ./internal/front ./internal/rpc ./cmd/aidevassist`. Expected: `ok` for all three. Run `golangci-lint run`. Expected: `0 issues.`
10. Commit: `git add services/aidevassist/internal/front services/aidevassist/cmd/aidevassist/mcp.go services/aidevassist/cmd/aidevassist/mcp_test.go && git commit -m "front: report calls refused before the daemon"`.

### Task 13: Steps answer and journal

Files: change `internal/daemon/journal.go`, `internal/daemon/explore.go`, `internal/daemon/loop.go`, `internal/daemon/advise.go`; create `internal/daemon/step_test.go`.

Consumes: `record.Step`, `recordtest.Run`. Produces: `steps answer and journal`.

Requirements: section 6 rows `answer` and `journal`, R6.1, R6.3.

1. Write `internal/daemon/step_test.go`:

   ```go
   package daemon

   import (
   	"bytes"
   	"context"
   	"fmt"
   	"net/http"
   	"net/http/httptest"
   	"os"
   	"path/filepath"
   	"testing"

   	"MOD/internal/api"
   	"MOD/internal/record/recordtest"
   )

   // stepsOf sends one request to the handler of d with a call in its context.
   func stepsOf(t *testing.T, d *Daemon, path string, body any) recordtest.Result {
   	t.Helper()

   	return recordtest.Run(t, func(ctx context.Context) {
   		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(bodyBytes(t, body))).WithContext(ctx)
   		d.Handler().ServeHTTP(httptest.NewRecorder(), req)
   	})
   }

   func TestJournalStepOfExplore(t *testing.T) {
   	e := newLoopEnv(t, true)

   	got := stepsOf(t, e.d, "/v1/explore", api.ExploreRequest{Scope: api.Scope{ProjectDir: "relative", PID: 9}, Input: api.ExploreInput{Task: "four"}}).Kind("journal")
   	if len(got) != 1 || got[0]["error"] != api.CodeBadRequest || got[0]["taskBytes"] != 4.0 || got[0]["pid"] != 9.0 {
   		t.Errorf("journal steps = %v", got)
   	}
   }

   func TestAnswerStepOfALoop(t *testing.T) {
   	e := newLoopEnv(t, true)

   	got := stepsOf(t, e.d, "/v1/delegate/summarize", loopBody(e.repo, "the parser", "a.ts")).Kind("answer")
   	if len(got) != 1 || got[0]["text"] != "a summary" || got[0]["ms"] != 0.0 {
   		t.Errorf("answer steps = %v", got)
   	}

   	// A route result has no text of its own.
   	if got := stepsOf(t, e.d, "/v1/delegate/run_task", loopBody(e.repo, "the parser")).Kind("answer"); len(got) != 0 {
   		t.Errorf("answer steps of a route = %v", got)
   	}
   }

   func TestStepsOfAdvise(t *testing.T) {
   	dir := t.TempDir()
   	bin, _ := scriptedClaude(t, "#!/bin/sh\ncat >/dev/null\n"+`echo '{"is_error":false,"structured_output":{"verdict":"adjust","advice":"look at main.go"}}'`+"\n")
   	writeFile(t, filepath.Join(dir, "config.toml"), withoutRealBinaries(fmt.Sprintf("[advise]\nmode = \"brief\"\n[explore.bin]\nclaude = %q\n", bin)))

   	journal := filepath.Join(dir, "advise.jsonl")

   	d, err := New(Options{ConfigPath: filepath.Join(dir, "config.toml"), TrustPath: filepath.Join(dir, "trust.json"), AdvisePath: journal})
   	if err != nil {
   		t.Fatal(err)
   	}

   	t.Cleanup(d.pool.Close)

   	got := stepsOf(t, d, "/v1/delegate/advise", api.DelegateRequest[api.AdviseInput]{Scope: api.Scope{ProjectDir: repoWithCommit(t)}, Input: api.AdviseInput{Stage: "plan", Question: "why?"}})

   	if a := got.Kind("answer"); len(a) != 1 || a[0]["text"] != "look at main.go" {
   		t.Errorf("answer steps = %v", a)
   	}

   	if j := got.Kind("journal"); len(j) != 1 || j[0]["stage"] != "plan" || j[0]["verdict"] != "adjust" || j[0]["questionBytes"] != 4.0 {
   		t.Errorf("journal steps = %v", j)
   	}

   	if raw, err := os.ReadFile(journal); err != nil || bytes.Contains(raw, []byte("look at")) || bytes.Contains(raw, []byte("kind")) {
   		t.Errorf("journal = %s, %v; want it as before", raw, err)
   	}
   }
   ```

2. Run `go test ./internal/daemon -run 'Step'`. Expected: FAIL, no `journal` and `answer` steps.
3. `internal/daemon/journal.go`: import `context` and `MOD/internal/record`; the signature becomes `func (d *Daemon) journal(ctx context.Context, req api.ExploreRequest, out *api.ExploreOutput, tr *trace, err error, took time.Duration)`; directly before `if err := d.log.Write(e); err != nil {` add `record.Step(ctx, "journal", e)` and an empty line. Add to its doc comment: `The entry is a step of the debug record too.`
4. `internal/daemon/explore.go`: the call becomes `d.journal(r.Context(), req, out, tr, err, time.Since(start))`.
5. `internal/daemon/loop.go`: import `MOD/internal/record`; as first statement inside `if out.Text != "" {` of `runLoop` add `record.Step(ctx, "answer", answerStep{Text: out.Text})` and an empty line. After `runLoop` add:

   ```go
   // answerStep is what a debug record holds of an answer whose text goes to an out file.
   type answerStep struct {
   	Text string `json:"text"`
   }
   ```

6. `internal/daemon/advise.go`: import `MOD/internal/record`; as first statement inside `if res.Full != "" {` add `record.Step(ctx, "answer", answerStep{Text: res.Full})` and an empty line; directly before `if err := d.adviseLog.Write(entry); err != nil {` add an empty line, `record.Step(ctx, "journal", entry)` and an empty line.
7. Run `go test ./internal/daemon`. Expected: `ok`, the journal tests unchanged.
8. Commit: `git add services/aidevassist/internal/daemon && git commit -m "daemon: debug steps answer and journal"`.

### Task 14: Capture in the daemon and the endpoint /v1/debug/rejected

Files: create `internal/daemon/record.go`, `internal/daemon/record_test.go`; change `internal/daemon/server.go`, `internal/daemon/delegate.go`, `internal/daemon/server_test.go`.

Consumes: `debug.* keys`, `record.Entry`, `record.Marker`, `record.MaxCaptured`, `record.NewCall`, `record.WithCall`, `record.Writer`, `record.ErrSecret`, `egress.Gate.Scan` (the method `(*Gate).Scan(ctx context.Context, text string) error` with `egress.ErrSecret` for a finding), `api.RejectedCall`, `step decision`, `step child`, `step filter`, `step external`, `guarded diff`, `steps answer and journal`.

Produces: `daemon.Options.DebugPath`.

Requirements: R1.3, R1.4 (option), section 4, R7.2, acceptance criteria 1 to 7.

1. In `internal/daemon/server_test.go`, function `start`, add `DebugPath: filepath.Join(state, "debug")` to the `Options`, and below `configValue` add:

   ```go
   // debugPath is the directory of the debug records.
   func (in *instance) debugPath() string { return filepath.Join(filepath.Dir(in.logPath), "debug") }
   ```

2. Write `internal/daemon/record_test.go`:

   ```go
   package daemon

   import (
   	"bytes"
   	"context"
   	"encoding/json"
   	"errors"
   	"fmt"
   	"io"
   	"net"
   	"net/http"
   	"net/http/httptest"
   	"os"
   	"path/filepath"
   	"slices"
   	"strings"
   	"testing"
   	"time"

   	"MOD/internal/api"
   	"MOD/internal/gittest"
   	"MOD/internal/record"
   )

   const (
   	collecting  = "[debug]\ncollect = true\n"
   	testSession = "0a1b2c3d-1111-2222-3333-444455556666"
   	testSecret  = "AKIA_FAKE_SECRET"
   )

   // records returns the records of a directory in order.
   func records(t *testing.T, dir string) []map[string]any {
   	t.Helper()

   	paths, err := filepath.Glob(filepath.Join(dir, "calls-*.jsonl"))
   	if err != nil {
   		t.Fatal(err)
   	}

   	var out []map[string]any
   	for _, path := range paths {
   		out = append(out, logLines(t, path)...)
   	}

   	return out
   }

   // recorded stops the daemon, which writes what is queued, and returns the records.
   func (in *instance) recorded(t *testing.T) []map[string]any {
   	t.Helper()
   	in.stopAndWait(t)

   	return records(t, in.debugPath())
   }

   // send posts raw bytes and returns status and body.
   func (in *instance) send(t *testing.T, path string, body []byte, header http.Header) (int, string) {
   	t.Helper()

   	req, err := http.NewRequest(http.MethodPost, "http://daemon"+path, bytes.NewReader(body))
   	if err != nil {
   		t.Fatal(err)
   	}

   	if header != nil {
   		req.Header = header
   	}

   	resp, err := in.client.Do(req)
   	if err != nil {
   		t.Fatalf("POST %s: %v", path, err)
   	}
   	defer resp.Body.Close()

   	raw, err := io.ReadAll(resp.Body)
   	if err != nil {
   		t.Fatal(err)
   	}

   	return resp.StatusCode, string(raw)
   }

   func (in *instance) noRecords(t *testing.T) {
   	t.Helper()

   	if _, err := os.Stat(in.debugPath()); !errors.Is(err, os.ErrNotExist) {
   		t.Errorf("%s: %v, want no such directory", in.debugPath(), err)
   	}
   }

   func TestCollectingChangesNoAnswer(t *testing.T) {
   	url, _ := typedD1(t)
   	scanner, _ := decideScanner(t)
   	config := d1Config(url) + fmt.Sprintf("[explore.bin]\ngitleaks = %q\n", scanner)
   	off, on := start(t, config), start(t, config+collecting)
   	repo := repoWithCommit(t)

   	oversized := []byte(`{"scope":{"projectDir":"/r"},"input":{"text":"` + strings.Repeat("a", maxRequestBody) + `"}}`)

   	type request struct {
   		path   string
   		body   []byte
   		header http.Header
   		status int
   	}

   	cases := []request{
   		{"/v1/delegate/gate", bodyBytes(t, delegateReq(repo, sampleGate)), nil, 200},
   		{"/v1/delegate/gate", []byte(`{"scope":{},"nope":1}`), nil, 400},
   		{"/v1/delegate/gate", []byte(`not json`), nil, 400},
   		{"/v1/delegate/gate", nil, nil, 400},
   		{"/v1/delegate/gate", oversized, nil, 400},
   		{"/v1/delegate/gate", bodyBytes(t, childReq(repo, sampleGate)), nil, 403},
   		{"/v1/delegate/gate", bodyBytes(t, delegateReq(repo, sampleGate)), http.Header{api.HeaderProtocol: {"999"}}, 409},
   		{"/v1/debug/rejected", []byte(`{"scope":{"projectDir":"/r"},"tool":"gate","error":"e"}`), nil, 204},
   		{"/v1/debug/rejected", []byte(`{"tool":"gate","error":"e","more":1}`), nil, 400},
   		{"/v1/debug/rejected", []byte(`{"tool":"gate","error":"e"} x`), nil, 400},
   		{"/v1/debug/rejected", oversized, nil, 400},
   		{"/v1/debug/rejected", []byte(`{"tool":"gate","error":"e"}`), http.Header{api.HeaderProtocol: {"999"}}, 409},
   	}

   	for i, c := range cases {
   		wantStatus, wantBody := off.send(t, c.path, c.body, c.header)
   		status, body := on.send(t, c.path, c.body, c.header)

   		if status != wantStatus || body != wantBody || status != c.status {
   			t.Errorf("case %d %s: %d %.200q with the option on, %d %.200q off, want status %d", i, c.path, status, body, wantStatus, wantBody, c.status)
   		}
   	}

   	off.stopAndWait(t)
   	off.noRecords(t)

   	got := on.recorded(t)
   	if len(got) != 8 {
   		t.Fatalf("%d records, want seven calls and one refusal", len(got))
   	}

   	if r := got[0]; r["tool"] != "gate" || r["status"] != 200.0 || r["client"] != "cli" || r["pid"] != 7.0 || r["request"].(map[string]any)["input"] == nil ||
   		r["response"].(map[string]any)["verdict"] != "accept" || r["gates"].(map[string]any)["accept"] != 0.85 || r["code"] != nil || r["withheld"] != nil {
   		t.Errorf("gate = %v", r)
   	}

   	if got[1]["code"] != "bad_request" || got[2]["request"] != "not json" || got[3]["request"] != "" || got[5]["code"] != "scope" || got[5]["decideChild"] != true {
   		t.Errorf("records = %v", got[1:6])
   	}

   	if r := got[4]; r["truncated"] != true || r["request"].(map[string]any)["omittedBytes"] != float64(len(oversized)) || r["pid"] != nil {
   		t.Errorf("oversized = %.300v", r)
   	}

   	if r := got[6]; r["status"] != 409.0 || r["code"] != "protocol" || r["request"].(map[string]any)["input"] == nil {
   		t.Errorf("protocol = %v", r)
   	}

   	if r := got[7]; r["rejected"] != true || r["tool"] != "gate" || r["status"] != nil || r["ms"] != 0.0 || r["response"] != "e" {
   		t.Errorf("refusal = %v", r)
   	}

   	info, err := os.Stat(on.debugPath())
   	if err != nil || info.Mode().Perm() != 0o700 {
   		t.Errorf("directory mode = %v, %v", info, err)
   	}
   }

   // Every kind of step reaches the records, and the text of an out file with it.
   func TestRecordsHoldTheSteps(t *testing.T) {
   	url, _ := typedD1(t)
   	scanner, _ := decideScanner(t)

   	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
   		_, _ = w.Write([]byte(`{"model":"real-model","choices":[{"message":{"role":"assistant","content":"` + externalAnswer + `"}}]}`))
   	}))
   	t.Cleanup(llm.Close)

   	claude, _ := scriptedClaude(t, "#!/bin/sh\ncat >/dev/null\n"+`echo '{"is_error":false,"structured_output":{"verdict":"adjust","advice":"look at main.go"}}'`+"\n")

   	in := start(t, d1Config(url)+fmt.Sprintf("[loop]\nbackend = \"external\"\n[llm]\nurl = %q\nmodels = [\"m1\"]\n[advise]\nmode = \"brief\"\n[explore.bin]\nclaude = %q\ngitleaks = %q\n", llm.URL, claude, scanner)+collecting)
   	repo := d1Repo(t)

   	exploreOK(t, in, request(repo, "", textLensOf("n", "needle")))

   	var out api.LoopOutput
   	if code := in.post(t, "/v1/delegate/summarize", loopBody(repo, "the parser", "a.ts"), &out); code != http.StatusOK || out.Path == "" {
   		t.Fatalf("summarize: %d %+v", code, out)
   	}

   	advice, code := consult(t, in, api.Scope{ProjectDir: repo, SessionID: "not-a-uuid", PID: 5}, api.AdviseInput{Stage: "plan", Question: "q", SessionID: testSession, Diff: true})
   	if code != http.StatusOK || advice.Status != api.AdviseOK {
   		t.Fatalf("advise: %d %+v", code, advice)
   	}

   	kinds := func(r map[string]any) []string {
   		var names []string

   		steps, _ := r["steps"].([]any)
   		for _, s := range steps {
   			names = append(names, s.(map[string]any)["kind"].(string))
   		}

   		return names
   	}

   	got := in.recorded(t)
   	if len(got) != 3 {
   		t.Fatalf("%d records, want 3", len(got))
   	}

   	for i, want := range [][]string{{"decision", "filter", "journal"}, {"external", "decision", "answer"}, {"child", "answer", "journal"}} {
   		for _, kind := range want {
   			if !slices.Contains(kinds(got[i]), kind) {
   				t.Errorf("record %d has the steps %v, want %s", i, kinds(got[i]), kind)
   			}
   		}
   	}

   	if raw := fmt.Sprint(got[1]["steps"]); !strings.Contains(raw, externalAnswer) {
   		t.Errorf("steps = %s, want the text of the out file", raw)
   	}

   	if got[2]["session"] != testSession || got[2]["pid"] != 5.0 {
   		t.Errorf("advise header = %v %v", got[2]["session"], got[2]["pid"])
   	}
   }

   // A secret in the part of the diff that is cut away for the reviewer withholds the record.
   func TestASecretInTheCutDiffWithholdsTheRecord(t *testing.T) {
   	scanner, _ := decideScanner(t)
   	claude, _ := scriptedClaude(t, "#!/bin/sh\ncat >/dev/null\n"+`echo '{"is_error":false,"structured_output":{"verdict":"adjust","advice":"fine"}}'`+"\n")
   	in := start(t, fmt.Sprintf("[advise]\nmode = \"brief\"\n[advise.brief]\ndiff_bytes = 1000\n[explore.bin]\nclaude = %q\ngitleaks = %q\n", claude, scanner)+collecting)

   	repo := repoWithCommit(t)
   	writeFile(t, filepath.Join(repo, "a.ts"), strings.Repeat("// line\n", 300)+"// "+testSecret+"\n"+strings.Repeat("// line\n", 300))

   	out, _ := consult(t, in, api.Scope{ProjectDir: repo, SessionID: testSession}, api.AdviseInput{Stage: "verify", Question: "q", Diff: true})
   	if out.Status != api.AdviseOK {
   		t.Fatalf("advise = %+v", out)
   	}

   	got := in.recorded(t)
   	if len(got) != 1 || got[0]["withheld"] != "secret" || got[0]["request"] != nil || got[0]["session"] != testSession {
   		t.Errorf("records = %v", got)
   	}

   	if raw := fmt.Sprint(got); strings.Contains(raw, "AKIA") {
   		t.Error("a part of the secret is in the record")
   	}
   }

   func TestAMissingScannerWithholdsAndChangesNoAnswer(t *testing.T) {
   	url, _ := typedD1(t)
   	in := start(t, d1Config(url)+"[explore.bin]\ngitleaks = \"/nonexistent/gitleaks\"\n"+collecting)

   	var out api.GateOutput
   	if code := in.post(t, "/v1/delegate/gate", delegateReq(repoWithCommit(t), sampleGate), &out); code != http.StatusOK || out.Verdict != api.VerdictAccept {
   		t.Errorf("gate: %d %+v", code, out)
   	}

   	if got := in.recorded(t); len(got) != 1 || got[0]["withheld"] != "scan_failed" || got[0]["status"] != 200.0 {
   		t.Errorf("records = %v", got)
   	}
   }

   func TestAnUnwritableDirectoryChangesNoAnswer(t *testing.T) {
   	url, _ := typedD1(t)
   	scanner, _ := decideScanner(t)
   	in := start(t, d1Config(url)+fmt.Sprintf("[explore.bin]\ngitleaks = %q\n", scanner)+collecting)

   	if err := os.MkdirAll(filepath.Dir(in.debugPath()), 0o700); err != nil {
   		t.Fatal(err)
   	}

   	writeFile(t, in.debugPath(), "a file, not a directory")

   	var out api.GateOutput
   	if code := in.post(t, "/v1/delegate/gate", delegateReq(repoWithCommit(t), sampleGate), &out); code != http.StatusOK || out.Verdict != api.VerdictAccept {
   		t.Errorf("gate: %d %+v", code, out)
   	}
   }

   func TestAProjectFileCannotSwitchCollectingOn(t *testing.T) {
   	in := start(t, "")
   	repo := gittest.Repo(t)
   	writeFile(t, filepath.Join(repo, ".aidevassist.toml"), collecting)

   	if code, e := in.failed(t, "/v1/delegate/gate", delegateReq(repo, sampleGate)); code != http.StatusUnprocessableEntity || e.Code != api.CodeConfig {
   		t.Errorf("status %d, %+v; want 422 config", code, e)
   	}

   	in.stopAndWait(t)
   	in.noRecords(t)
   }

   // A rejected project file is an error of a recorded call.
   func TestAConfigRefusalIsRecorded(t *testing.T) {
   	scanner, _ := decideScanner(t)
   	in := start(t, fmt.Sprintf("[explore.bin]\ngitleaks = %q\n", scanner)+collecting)
   	repo := gittest.Repo(t)
   	writeFile(t, filepath.Join(repo, ".aidevassist.toml"), "[debug]\nmax_mb = 1\n")

   	in.failed(t, "/v1/delegate/gate", delegateReq(repo, sampleGate))

   	if got := in.recorded(t); len(got) != 1 || got[0]["code"] != "config" || got[0]["status"] != 422.0 {
   		t.Errorf("records = %v", got)
   	}
   }

   func TestReloadSwitchesCollecting(t *testing.T) {
   	scanner, _ := decideScanner(t)
   	bins := withoutRealBinaries(fmt.Sprintf("[explore.bin]\ngitleaks = %q\n", scanner))
   	in := start(t, bins)

   	switchTo := func(toml string, want bool) {
   		t.Helper()
   		writeFile(t, in.configPath, toml)

   		in.reload <- struct{}{}

   		for deadline := time.Now().Add(3 * time.Second); in.configValue(t, "debug.collect") != any(want); time.Sleep(20 * time.Millisecond) {
   			if time.Now().After(deadline) {
   				t.Fatalf("debug.collect did not become %v", want)
   			}
   		}
   	}

   	in.send(t, "/v1/delegate/gate", []byte(`"before"`), nil)
   	switchTo(bins+collecting, true)
   	in.send(t, "/v1/delegate/gate", []byte(`"while"`), nil)
   	switchTo(bins, false)
   	in.send(t, "/v1/delegate/gate", []byte(`"after"`), nil)

   	if got := in.recorded(t); len(got) != 1 || got[0]["request"] != "while" {
   		t.Errorf("records = %v, want only the call while the option was on", got)
   	}
   }

   // The log names the directory at start and at each reload, but only while the option is on.
   func TestTheLogNamesTheRecordDirectory(t *testing.T) {
   	dir := t.TempDir()
   	config, debugPath := filepath.Join(dir, "config.toml"), filepath.Join(dir, "debug")

   	writeFile(t, config, collecting)

   	logged := captureLog(t)

   	d, err := New(Options{ConfigPath: config, DebugPath: debugPath})
   	if err != nil {
   		t.Fatal(err)
   	}

   	t.Cleanup(d.pool.Close)
   	t.Cleanup(func() { d.closeRecorder(context.Background()) })

   	if text := logged(); strings.Count(text, debugPath) != 1 {
   		t.Errorf("log at start = %q, want one line that names %s", text, debugPath)
   	}

   	logged = captureLog(t)

   	d.reload()

   	if text := logged(); strings.Count(text, debugPath) != 1 {
   		t.Errorf("log at a reload = %q, want one line that names %s", text, debugPath)
   	}

   	writeFile(t, config, "")

   	logged = captureLog(t)

   	d.reload()

   	off, err := New(Options{ConfigPath: config, DebugPath: debugPath})
   	if err != nil {
   		t.Fatal(err)
   	}

   	t.Cleanup(off.pool.Close)
   	t.Cleanup(func() { off.closeRecorder(context.Background()) })

   	if text := logged(); strings.Contains(text, debugPath) {
   		t.Errorf("log with the option off = %q, want no line that names %s", text, debugPath)
   	}
   }

   func TestARefusalWithASecretKeepsOnlyItsHeader(t *testing.T) {
   	scanner, _ := decideScanner(t)
   	in := start(t, fmt.Sprintf("[explore.bin]\ngitleaks = %q\n", scanner)+collecting)

   	calls := []api.RejectedCall{
   		{Scope: api.Scope{SessionID: testSession, Client: api.ClientMCP, PID: 3}, Tool: "explore", Arguments: json.RawMessage(`{"lense": [1]}`), Error: "unexpected \"lense\"", Truncated: true},
   		{Scope: api.Scope{SessionID: "ghp_" + strings.Repeat("a", 36), Client: "other"}, Tool: testSecret, Error: "unknown tool"},
   	}

   	for _, c := range calls {
   		if code, body := in.send(t, "/v1/debug/rejected", bodyBytes(t, c), nil); code != http.StatusNoContent || body != "" {
   			t.Errorf("answer = %d %q, want 204 without a body", code, body)
   		}
   	}

   	got := in.recorded(t)
   	if len(got) != 2 {
   		t.Fatalf("records = %v", got)
   	}

   	if r := got[0]; r["tool"] != "explore" || r["session"] != testSession || r["truncated"] != true || r["response"] != calls[0].Error ||
   		fmt.Sprint(r["request"]) != "map[arguments:map[lense:[1]] tool:explore]" {
   		t.Errorf("refusal = %v", r)
   	}

   	if r := got[1]; r["tool"] != "unknown" || r["withheld"] != "secret" || r["session"] != nil || r["client"] != nil || strings.Contains(fmt.Sprint(r), "AKIA") || strings.Contains(fmt.Sprint(r), "ghp_") {
   		t.Errorf("refusal with a secret = %v", r)
   	}
   }

   // The record package holds the names a second time, because it imports nothing of the daemon.
   func TestTheRecordKnowsEveryName(t *testing.T) {
   	dir := t.TempDir()
   	w := record.NewWriter(dir)
   	w.Configure(record.Limits{MaxBytes: 1 << 30, Keep: time.Hour}, func(context.Context, string) error { return nil })

   	d, err := New(Options{ConfigPath: filepath.Join(t.TempDir(), "absent.toml")})
   	if err != nil {
   		t.Fatal(err)
   	}

   	t.Cleanup(d.pool.Close)

   	var names []string

   	for _, p := range d.posts() {
   		if p.tool != "" {
   			names = append(names, p.tool)
   		}
   	}

   	codes := []string{api.CodeBadRequest, api.CodeConfig, api.CodeProtocol, api.CodeScope, api.CodeInternal, api.CodeUpstream}

   	for i, name := range names {
   		body := bodyBytes(t, api.ErrorBody{Error: api.Error{Code: codes[i%len(codes)]}})
   		client := []string{api.ClientMCP, api.ClientCLI}[i%2]
   		w.Submit(record.Entry{Tool: name, Client: client, Status: 500, Response: body}, nil)
   	}

   	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
   	defer cancel()

   	w.Close(ctx)

   	got := records(t, dir)
   	if len(got) != 11 {
   		t.Fatalf("%d records, want one per tool", len(got))
   	}

   	for i, r := range got {
   		if r["tool"] != names[i] || r["code"] != codes[i%len(codes)] || r["client"] == nil {
   			t.Errorf("record = %v, want tool %s and code %s", r, names[i], codes[i%len(codes)])
   		}
   	}
   }

   // slowDaemon returns a daemon, not serving, whose secret scan takes the given seconds.
   func slowDaemon(t *testing.T, seconds string) (d *Daemon, debugPath string) {
   	t.Helper()

   	dir := t.TempDir()
   	scanner := filepath.Join(dir, "gitleaks")
   	writeExec(t, scanner, "#!/bin/sh\ncat >/dev/null\nsleep "+seconds+"\nexit 0\n")

   	config := filepath.Join(dir, "config.toml")
   	writeFile(t, config, withoutRealBinaries(fmt.Sprintf("[daemon]\ndrain_timeout_ms = 1000\n[explore.bin]\ngitleaks = %q\n", scanner)+collecting))

   	debugPath = filepath.Join(dir, "debug")

   	d, err := New(Options{ConfigPath: config, TrustPath: filepath.Join(dir, "trust.json"), DebugPath: debugPath})
   	if err != nil {
   		t.Fatal(err)
   	}

   	return d, debugPath
   }

   func queueOne(d *Daemon) {
   	d.Handler().ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/delegate/gate", strings.NewReader(`{}`)))
   }

   func TestQueuedRecordsAreWrittenWhenServingFails(t *testing.T) {
   	d, dir := slowDaemon(t, "0.5")

   	ln, err := net.Listen("unix", filepath.Join(t.TempDir(), "d.sock"))
   	if err != nil {
   		t.Fatal(err)
   	}

   	_ = ln.Close()

   	queueOne(d)

   	if err := d.Serve(context.Background(), ln); err == nil || !strings.HasPrefix(err.Error(), "serve:") {
   		t.Errorf("Serve = %v, want the error of the listener", err)
   	}

   	if got := records(t, dir); len(got) != 1 {
   		t.Errorf("%d records, want 1", len(got))
   	}
   }

   func TestQueuedRecordsAreWrittenOnStopAndAfterAFailedDrain(t *testing.T) {
   	for name, c := range map[string]struct {
   		hang bool
   		scan string // seconds
   	}{
   		"stop": {false, "0.5"},
   		// Longer than the drain of 1 s, shorter than drain and flush together.
   		"drain": {true, "1.5"},
   	} {
   		t.Run(name, func(t *testing.T) {
   			d, dir := slowDaemon(t, c.scan)
   			socket := filepath.Join(t.TempDir(), "d.sock")

   			ln, err := net.Listen("unix", socket)
   			if err != nil {
   				t.Fatal(err)
   			}

   			ctx, stop := context.WithCancel(context.Background())
   			defer stop()

   			done := make(chan error, 1)

   			go func() { done <- d.Serve(ctx, ln) }()

   			if c.hang {
   				conn, err := net.Dial("unix", socket)
   				if err != nil {
   					t.Fatal(err)
   				}
   				defer conn.Close()

   				// The body never comes, so the request is still running when the drain ends.
   				if _, err := io.WriteString(conn, "POST /v1/delegate/gate HTTP/1.1\r\nHost: d\r\nContent-Length: 10\r\n\r\n"); err != nil {
   					t.Fatal(err)
   				}

   				time.Sleep(200 * time.Millisecond)
   			}

   			queueOne(d)
   			stop()

   			if err := <-done; (err != nil) != c.hang || (c.hang && !strings.HasPrefix(err.Error(), "drain:")) {
   				t.Errorf("Serve = %v", err)
   			}

   			if got := records(t, dir); len(got) != 1 {
   				t.Errorf("%d records, want 1", len(got))
   			}
   		})
   	}
   }
   ```

   Details for `TestTheRecordKnowsEveryName`: `posts` returns a map, so build `names` once as shown and compare by index. The entry of `/v1/debug/rejected` has the tool `""`.

3. Run `go test ./internal/daemon`. Expected: build failure, `unknown field DebugPath` and `d.posts undefined`.
4. In `internal/daemon/delegate.go` split `decodeDelegate`: its body becomes `decodeBody`, which works for any request type, and `decodeDelegate` calls it. The doc comment moves to `decodeBody` with the first words `decodeBody reads a request body of type T:`.

   ```go
   func decodeBody[T any](w http.ResponseWriter, r *http.Request) (T, bool) {
   	var req T

   	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBody))
   	if err == nil {
   		dec := json.NewDecoder(bytes.NewReader(data))
   		dec.DisallowUnknownFields()
   		err = dec.Decode(&req)

   		// Trailing whitespace is valid; any further value is not.
   		if err == nil && dec.Decode(&struct{}{}) != io.EOF {
   			err = errors.New("unexpected data after the request object")
   		}
   	}

   	if err != nil {
   		writeError(w, http.StatusBadRequest, api.CodeBadRequest, "invalid request body: "+err.Error())

   		return req, false
   	}

   	return req, true
   }

   // decodeDelegate is decodeBody for an api.DelegateRequest[I].
   func decodeDelegate[I any](w http.ResponseWriter, r *http.Request) (api.DelegateRequest[I], bool) {
   	return decodeBody[api.DelegateRequest[I]](w, r)
   }
   ```

5. Write `internal/daemon/record.go`:

   ```go
   package daemon

   import (
   	"bytes"
   	"context"
   	"encoding/json"
   	"errors"
   	"fmt"
   	"io"
   	"log"
   	"net/http"
   	"time"

   	"MOD/internal/api"
   	"MOD/internal/config"
   	"MOD/internal/egress"
   	"MOD/internal/record"
   )

   const (
   	// recordFlush bounds the write of queued records when the daemon stops.
   	recordFlush = 2 * time.Second
   	// rejectedPath takes the reports of calls that a wrapper refused itself.
   	rejectedPath = "/v1/debug/rejected"
   )

   // configureRecorder applies the debug keys. The limits apply with the option off too.
   func (d *Daemon) configureRecorder(cfg *config.Config) {
   	if d.recorder == nil {
   		return
   	}

   	limits := record.Limits{MaxBytes: cfg.Int("debug.max_mb") << 20, Keep: time.Duration(cfg.Int("debug.keep_days")) * 24 * time.Hour}
   	d.recorder.Configure(limits, recordScan(cfg.String("explore.bin.gitleaks")))

   	if cfg.Bool("debug.collect") {
   		log.Printf("debug.collect is on: every call is recorded in %s", d.opts.DebugPath)
   	}
   }

   // recordScan is the secret scan of the records. It does not depend on egress.gitleaks, which is about
   // data that leaves the machine.
   func recordScan(gitleaks string) record.ScanFunc {
   	gate := &egress.Gate{Gitleaks: gitleaks}

   	return func(ctx context.Context, text string) error {
   		err := gate.Scan(ctx, text)
   		if errors.Is(err, egress.ErrSecret) {
   			return fmt.Errorf("%w: %w", record.ErrSecret, err)
   		}

   		return err
   	}
   }

   // closeRecorder writes the queued records. ctx is usually done by then; the flush has its own limit.
   func (d *Daemon) closeRecorder(ctx context.Context) {
   	if d.recorder == nil {
   		return
   	}

   	flush, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordFlush)
   	defer cancel()

   	d.recorder.Close(flush)
   }

   // handleRejected answers POST /v1/debug/rejected. The record itself is written by recorded.
   func (d *Daemon) handleRejected(w http.ResponseWriter, r *http.Request) {
   	if _, ok := decodeBody[api.RejectedCall](w, r); ok {
   		w.WriteHeader(http.StatusNoContent)
   	}
   }

   // recorded writes a debug record of every POST request to one of posts while debug.collect is on. It
   // changes neither status nor body of an answer. With the option off next gets the request as it is.
   func (d *Daemon) recorded(posts map[string]post, next http.Handler) http.Handler {
   	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
   		cfg := d.config()

   		p, known := posts[r.URL.Path]
   		if !known || r.Method != http.MethodPost || d.recorder == nil || !cfg.Bool("debug.collect") {
   			next.ServeHTTP(w, r)

   			return
   		}

   		start := time.Now()

   		// On w itself, not on the copying writer: the reader closes the connection of a request that is
   		// too large through it.
   		body, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBody))

   		e := record.Entry{
   			Time: start, Version: api.Version, Commit: api.Commit, Tool: p.tool,
   			Gates: record.Gates{Accept: cfg.Float("gates.accept"), Reject: cfg.Float("gates.reject")},
   		}
   		call := record.NewCall()

   		if _, tooLarge := errors.AsType[*http.MaxBytesError](readErr); tooLarge {
   			size := r.ContentLength
   			if size < 0 {
   				size = int64(len(body))
   			}

   			e.Truncated = true

   			call.SetRequest(record.Marker(size))
   		} else {
   			call.SetRequest(body)
   			readHeader(&e, body)
   		}

   		inner := r.WithContext(record.WithCall(r.Context(), call))
   		inner.Body = &replay{data: bytes.NewReader(body), err: readErr}

   		out := &copied{ResponseWriter: w, status: http.StatusOK}
   		next.ServeHTTP(out, inner)

   		if r.URL.Path == rejectedPath {
   			if out.status == http.StatusNoContent {
   				d.submitRefusal(e, body)
   			}

   			return
   		}

   		e.Ms, e.Status, e.Response = time.Since(start).Milliseconds(), out.status, out.body.Bytes()
   		if out.left {
   			e.Response, e.Truncated = record.Marker(out.size), true
   		}

   		d.recorder.Submit(e, call)
   	})
   }

   // readHeader fills the header from the scope of a request body. A body that does not parse leaves it
   // empty.
   func readHeader(e *record.Entry, body []byte) {
   	var head struct {
   		Scope api.Scope       `json:"scope"`
   		Input json.RawMessage `json:"input"`
   	}

   	if json.Unmarshal(body, &head) != nil {
   		return
   	}

   	e.Session, e.Client, e.PID, e.Depth, e.DecideChild = head.Scope.SessionID, head.Scope.Client, head.Scope.PID, head.Scope.Depth, head.Scope.DecideChild

   	// The session the plugin's hook names is newer than that of the wrapper.
   	var in struct {
   		SessionID string `json:"session_id"`
   	}

   	if e.Tool == "advise" && json.Unmarshal(head.Input, &in) == nil && in.SessionID != "" {
   		e.Session = in.SessionID
   	}
   }

   // submitRefusal records a call that a wrapper refused. body is a valid api.RejectedCall; its scope is
   // in the header already.
   func (d *Daemon) submitRefusal(e record.Entry, body []byte) {
   	var in api.RejectedCall
   	if json.Unmarshal(body, &in) != nil {
   		return
   	}

   	tool, toolErr := json.Marshal(in.Tool)
   	text, textErr := json.Marshal(in.Error)

   	if errors.Join(toolErr, textErr) != nil {
   		return
   	}

   	// Put together by hand: the scan gets the arguments byte for byte as they came.
   	request := append([]byte(`{"tool":`), tool...)
   	if len(in.Arguments) > 0 {
   		request = append(append(request, `,"arguments":`...), in.Arguments...)
   	}

   	request = append(request, '}')

   	e.Tool, e.Rejected, e.Truncated = in.Tool, true, in.Truncated
   	e.Request, e.Response = request, text

   	d.recorder.Submit(e, nil)
   }

   // replay is a body that was read before: the bytes, then the error the read ended with.
   type replay struct {
   	data *bytes.Reader
   	err  error
   }

   func (b *replay) Read(p []byte) (int, error) {
   	if b.data.Len() == 0 && b.err != nil {
   		return 0, b.err
   	}

   	return b.data.Read(p)
   }

   func (b *replay) Close() error { return nil }

   // copied copies status and body of an answer. A successful body over record.MaxCaptured is only
   // counted; that of an error is kept, because the record needs its code.
   type copied struct {
   	http.ResponseWriter

   	status int
   	wrote  bool
   	body   bytes.Buffer
   	size   int64
   	left   bool
   }

   func (c *copied) WriteHeader(status int) {
   	if !c.wrote {
   		c.status, c.wrote = status, true
   	}

   	c.ResponseWriter.WriteHeader(status)
   }

   func (c *copied) Write(p []byte) (int, error) {
   	c.wrote = true
   	c.size += int64(len(p))

   	if c.status < http.StatusBadRequest && c.size > record.MaxCaptured {
   		c.left, c.body = true, bytes.Buffer{}
   	} else {
   		c.body.Write(p)
   	}

   	return c.ResponseWriter.Write(p)
   }

   // Unwrap lets http.ResponseController find the writer of the server.
   func (c *copied) Unwrap() http.ResponseWriter { return c.ResponseWriter }
   ```

6. In `internal/daemon/server.go`:
   - import `MOD/internal/record`;
   - `Options` gets, after `AdvisePath`:

     ```go
     // DebugPath is the directory of the debug records (debug.collect). Empty disables them.
     DebugPath string
     ```

   - `Daemon` gets, after `running`:

     ```go
     // recorder writes the debug records; nil when Options.DebugPath is empty.
     recorder *record.Writer
     ```

   - in `New`, directly before `d.idle.since = now`:

     ```go
     	if opts.DebugPath != "" {
     		d.recorder = record.NewWriter(opts.DebugPath)
     	}

     	d.configureRecorder(cfg)
     ```

   - in `reload`, after the `log.Printf("reload: configuration loaded from ...")`: `d.configureRecorder(cfg)`;
   - in `Serve`, directly after the block `if d.cbm != nil { ... }`:

     ```go
     // After the drain, on every way out.
     defer d.closeRecorder(ctx)
     ```

   - replace `Handler` by:

     ```go
     // post is the handler of one POST route and the tool name of its debug record.
     type post struct {
     	tool   string
     	handle http.HandlerFunc
     }

     // posts are the POST routes by path. The route for refused calls has no tool: the report names it.
     func (d *Daemon) posts() map[string]post {
     	return map[string]post{
     		"/v1/explore":            {"explore", d.handleExplore},
     		"/v1/delegate/gate":      {"gate", serveDelegate(d, "gate", d.gate)},
     		"/v1/delegate/rank":      {"rank", serveDelegate(d, "rank", d.rank)},
     		"/v1/delegate/judge":     {"judge", serveDelegate(d, "judge", d.judge)},
     		"/v1/delegate/size":      {"size", serveDelegate(d, "size", d.size)},
     		"/v1/delegate/triage":    {"triage", d.handleTriage},
     		"/v1/delegate/summarize": {"summarize", serveLoop(d, "summarize", summarizeLead, false)},
     		"/v1/delegate/draft":     {"draft", serveLoop(d, "draft", draftLead, false)},
     		"/v1/delegate/run_task":  {"run_task", serveLoop(d, "run_task", runTaskLead, true)},
     		"/v1/delegate/advise":    {"advise", d.handleAdvise},
     		"/v1/decide":             {"decide", serveDelegate(d, "decide", d.decide)},
     		rejectedPath:             {"", d.handleRejected},
     	}
     }

     // Handler returns the daemon's HTTP handler.
     func (d *Daemon) Handler() http.Handler {
     	mux := http.NewServeMux()
     	mux.HandleFunc("GET /v1/health", d.handleHealth)
     	mux.HandleFunc("GET /v1/status", d.handleStatus)
     	mux.HandleFunc("GET /v1/config", d.handleConfig)

     	posts := d.posts()
     	for path, p := range posts {
     		mux.HandleFunc("POST "+path, p.handle)
     	}

     	return d.recorded(posts, checkProtocol(mux))
     }
     ```

7. Run `go test ./internal/daemon ./internal/doctor ./cmd/aidevassist`. Expected: `ok` for all three. Run `golangci-lint run`. Expected: `0 issues.`
8. Commit: `git add services/aidevassist/internal/daemon && git commit -m "daemon: debug records of every call and the endpoint for refused ones"`.

### Task 15: aidevassist cli debug and the record directory of the daemon

Files: create `cmd/aidevassist/debug.go`, `cmd/aidevassist/debug_test.go`; change `cmd/aidevassist/cli.go`, `cmd/aidevassist/main.go`, `cmd/aidevassist/main_test.go`.

Consumes: `record.Summarize`, signature `Summarize(r io.Reader) (Summary, error)` with `(Summary).WriteTable(w io.Writer) error`; `record.IsSegment`, signature `IsSegment(name string) bool`; `daemon.Options.DebugPath`.

Produces: `aidevassist cli debug`.

Requirements: R1.4 (value), R7.6, R8.1, R8.2, acceptance criterion 8.

1. In `TestDaemonOptionsUseTheXDGPaths` of `cmd/aidevassist/main_test.go` add to the condition ` || opts.DebugPath != "/xdg/state/aidevassist/debug"`.
2. Write `cmd/aidevassist/debug_test.go`:

   ```go
   package main

   import (
   	"encoding/json"
   	"net"
   	"os"
   	"path/filepath"
   	"strings"
   	"sync/atomic"
   	"testing"

   	"MOD/internal/record"
   )

   const (
   	gateRecord     = `{"v":1,"ts":"2026-12-25T10:00:00Z","tool":"gate","status":200,"ms":10}`
   	rejectedRecord = `{"v":1,"ts":"2026-12-25T10:00:01Z","tool":"explore","rejected":true,"ms":0,"response":"no \"lense\""}`
   )

   func segment(t *testing.T, dir, name, content string) {
   	t.Helper()

   	if err := os.MkdirAll(dir, 0o700); err != nil {
   		t.Fatal(err)
   	}

   	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
   		t.Fatal(err)
   	}
   }

   func TestCLIDebugSummarizesEverySegment(t *testing.T) {
   	dir := t.TempDir()

   	// The first segment ends within a record: only that line is lost.
   	segment(t, dir, "calls-20261224T100000Z-1.jsonl", gateRecord+"\n"+gateRecord+"\n"+gateRecord[:30])
   	segment(t, dir, "calls-20261225T100000Z-2.jsonl", rejectedRecord+"\n"+gateRecord+"\n")
   	segment(t, dir, "notes.txt", gateRecord+"\n")

   	// A segment that is gone when it is opened: the name is listed, the file is not there.
   	if err := os.Symlink(filepath.Join(dir, "gone"), filepath.Join(dir, "calls-20261225T090000Z-1.jsonl")); err != nil {
   		t.Fatal(err)
   	}

   	t.Setenv("AIDEVASSIST_SOCKET", filepath.Join(t.TempDir(), "none.sock"))

   	var got record.Summary
   	if err := json.Unmarshal([]byte(mustRun(t, "cli", "debug", "--dir", dir)), &got); err != nil {
   		t.Fatal(err)
   	}

   	if got.Calls["gate"] != 3 || got.Rejected["explore"] != 1 || got.Skipped != 1 || got.P95Ms != 10 {
   		t.Errorf("summary = %+v", got)
   	}

   	table := mustRun(t, "cli", "debug", "--dir", dir, "--format", "table")
   	for _, want := range []string{"calls.gate ", "rejected.explore ", `1 "no \"lense\""`, "skipped "} {
   		if !strings.Contains(table, want) {
   			t.Errorf("the table lacks %q:\n%s", want, table)
   		}
   	}
   }

   func TestCLIDebugReadsTheDirectoryOfTheDaemonByDefault(t *testing.T) {
   	home(t)

   	opts, err := daemonOptions()
   	if err != nil {
   		t.Fatal(err)
   	}

   	if code, _, stderr := exec1(t, "cli", "debug"); code != exitFailure || !strings.Contains(stderr, "read the debug records") {
   		t.Errorf("no directory: exit %d, stderr %q", code, stderr)
   	}

   	if err := os.MkdirAll(opts.DebugPath, 0o700); err != nil {
   		t.Fatal(err)
   	}

   	if out := mustRun(t, "cli", "debug"); !strings.Contains(out, `"calls":{}`) || !strings.Contains(out, `"p50Ms":0`) {
   		t.Errorf("an empty directory = %s, want an all-zero summary", out)
   	}

   	segment(t, opts.DebugPath, "calls-20261225T100000Z-1.jsonl", gateRecord+"\n")

   	if out := mustRun(t, "cli", "debug"); !strings.Contains(out, `"calls":{"gate":1}`) {
   		t.Errorf("summary = %s", out)
   	}
   }

   func TestCLIDebugFailsOnAnUnreadableSegment(t *testing.T) {
   	dir := t.TempDir()
   	if err := os.Mkdir(filepath.Join(dir, "calls-20261225T100000Z-1.jsonl"), 0o700); err != nil {
   		t.Fatal(err)
   	}

   	if code, stdout, stderr := exec1(t, "cli", "debug", "--dir", dir); code != exitFailure || stdout != "" || stderr == "" {
   		t.Errorf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
   	}
   }

   func TestCLIDebugUsage(t *testing.T) {
   	if code, _, stderr := exec1(t, "cli", "debug", "extra"); code != exitUsage || !strings.Contains(stderr, "aidevassist cli debug [--dir <dir>] [--format json|table]") {
   		t.Errorf("exit %d, stderr %q", code, stderr)
   	}

   	if _, stdout, _ := exec1(t, "help"); !strings.Contains(stdout, "cli debug [--dir <dir>] [--format json|table]") {
   		t.Errorf("help = %q", stdout)
   	}
   }

   // Unlike the MCP server the CLI reports no refusal: a bad input makes no connection at all.
   func TestCLIWithABadInputContactsNoDaemon(t *testing.T) {
   	socket := filepath.Join(t.TempDir(), "d.sock")

   	ln, err := net.Listen("unix", socket)
   	if err != nil {
   		t.Fatal(err)
   	}

   	var connections atomic.Int32

   	stopped := make(chan struct{})

   	go func() {
   		defer close(stopped)

   		for {
   			conn, err := ln.Accept()
   			if err != nil {
   				return
   			}

   			connections.Add(1)

   			_ = conn.Close()
   		}
   	}()

   	withStdin(t, `{"question":"q","txt":"t"}`)

   	if code, _, stderr := exec1(t, "cli", "gate", "--socket", socket); code != exitFailure || !strings.Contains(stderr, "txt") {
   		t.Errorf("exit %d, stderr %q", code, stderr)
   	}

   	_ = ln.Close()
   	<-stopped

   	if n := connections.Load(); n != 0 {
   		t.Errorf("%d connections, want none", n)
   	}
   }
   ```

3. Run `go test ./cmd/aidevassist`. Expected: the tests of `cli debug` fail with the usage exit code 2, and `TestDaemonOptionsUseTheXDGPaths` fails because `DebugPath` is empty.
4. Write `cmd/aidevassist/debug.go`:

   ```go
   package main

   import (
   	"errors"
   	"fmt"
   	"io"
   	"io/fs"
   	"os"
   	"path/filepath"

   	"MOD/internal/config"
   	"MOD/internal/record"
   )

   // debugDir is the name of the record directory in the state directory: the daemon writes it and
   // `cli debug` reads it.
   const debugDir = "debug"

   // cliDebug summarizes the debug records of dir without the daemon.
   func cliDebug(dir string) (any, error) {
   	if dir == "" {
   		state, err := config.StateDir()
   		if err != nil {
   			return nil, err
   		}

   		dir = filepath.Join(state, debugDir)
   	}

   	entries, err := os.ReadDir(dir)
   	if err != nil {
   		return nil, fmt.Errorf("read the debug records: %w", err)
   	}

   	r := &segmentReader{}
   	defer r.close()

   	for _, e := range entries {
   		if record.IsSegment(e.Name()) {
   			r.paths = append(r.paths, filepath.Join(dir, e.Name()))
   		}
   	}

   	return record.Summarize(r)
   }

   // segmentReader reads files one after another with a line break behind each, so that a file without a
   // final one does not spoil the first line of the next. A file that is gone is passed over: the daemon
   // removes old segments at any time.
   type segmentReader struct {
   	paths []string
   	file  *os.File
   }

   func (r *segmentReader) Read(p []byte) (int, error) {
   	if len(p) == 0 {
   		return 0, nil
   	}

   	for r.file == nil {
   		if len(r.paths) == 0 {
   			return 0, io.EOF
   		}

   		f, err := os.Open(r.paths[0])
   		r.paths = r.paths[1:]

   		if errors.Is(err, fs.ErrNotExist) {
   			continue
   		}

   		if err != nil {
   			return 0, err
   		}

   		r.file = f
   	}

   	n, err := r.file.Read(p)
   	if errors.Is(err, io.EOF) {
   		r.close()

   		p[0] = '\n'

   		return 1, nil
   	}

   	return n, err
   }

   func (r *segmentReader) close() {
   	if r.file != nil {
   		r.file.Close()
   		r.file = nil
   	}
   }
   ```

   `os.File.Read` returns `io.EOF` only together with 0 bytes.

5. In `cmd/aidevassist/cli.go`:
   - append a last line to `cliUsage`: `       aidevassist cli debug [--dir <dir>] [--format json|table]   (summarizes the debug records, no daemon)`;
   - append `"debug"` to `cliCommands`;
   - after the flag `journal` add `dir := flags.String("dir", "", "directory of the debug records (default: debug in the daemon's state directory)")`, and make the help of `format` `output of measure and debug: json or table`;
   - in the switch, after `case "measure":` and its line, add

     ```go
     case "debug":
     	out, err = cliDebug(*dir)
     ```

   - replace the condition of the table output by

     ```go
     if table, ok := out.(interface{ WriteTable(io.Writer) error }); ok && *format == "table" {
     	err = table.WriteTable(stdout)
     } else {
     ```

6. In `cmd/aidevassist/main.go` add to `usage`, after the two lines of `cli measure`:

   ```text
   cli debug [--dir <dir>] [--format json|table]
                                           summarize the debug records (debug.collect): calls, errors, refusals, latency
   ```

   aligned like the lines of `cli measure`, and to the options of `daemonOptions` the line `DebugPath:  filepath.Join(stateDir, debugDir),`.
7. Run `go test ./cmd/aidevassist`. Expected: `ok`. Run `golangci-lint run`. Expected: `0 issues.`
8. Commit: `git add services/aidevassist/cmd/aidevassist && git commit -m "cli debug: summary of the debug records"`.

### Task 16: Documentation

Files: change `docs/daemon.md`, `docs/advise.md`, `docs/explore.md`.

Consumes: nothing. Produces: nothing.

Requirements: section 10. This task changes no behavior; the commands in step 5 are its check.

1. `docs/daemon.md`:
   - Endpoint table, after the row of `POST /v1/decide`, padded to the width of the table:

     ```text
     | `POST /v1/debug/rejected`         | a call the wrapper refused; used with `debug.collect`, see [Session data](#session-data)   |
     ```

   - In the paragraph on `SIGTERM` below "Start and stop" append: `Queued debug records get up to 2 s more, see [Session data](#session-data).`
   - In the code block below "Explore" add after the last `cli measure` line: `aidevassist cli debug --format table   # summary of the debug records, no daemon needed, see Session data`
   - Step 5 of the list below "Explore" ends with `never the task or query text.`: make it `never the task or query text, unless debug.collect is on, see [Session data](#session-data).` with `debug.collect` in backticks. The journal file itself does not change; the sentence is about what is kept on disk.
   - "Delegate": `For these five the daemon writes nothing: no journal line and nothing under ...` becomes `For these five the daemon writes nothing (unless debug.collect is on, see [Session data](#session-data)): no journal line and nothing under ...`, `debug.collect` in backticks.
   - The triage paragraph: `The tool writes nothing and sends nothing` becomes `The tool writes nothing (unless debug.collect is on, see [Session data](#session-data)) and sends nothing`, `debug.collect` in backticks.
   - "Run task": after `it stores no text of the task, and a restart or idle exit forgets them` insert ` (the debug records hold it when debug.collect is on, see [Session data](#session-data))`, `debug.collect` in backticks.
   - The last sentence of the audit paragraph (`No audit line, log message or block reason contains payload text ...`) stays; append: `This holds with debug.collect on too.`, `debug.collect` in backticks.
   - Append this section at the end of the file:

     ````markdown
     ## Session data

     With `debug.collect = true` the daemon keeps what a session sent, what it got back and the steps in between, so that you can debug a session and improve the tools with real data. It is off by default, and then the daemon writes nothing of this and the session wrapper sends no extra request.

     | Key               | Default | Meaning                                                              |
     | ----------------- | ------- | -------------------------------------------------------------------- |
     | `debug.collect`   | `false` | record every `POST` call                                             |
     | `debug.max_mb`    | `100`   | size limit of the directory in MB (1048576 bytes each), 1 to 10000   |
     | `debug.keep_days` | `30`    | days a segment is kept, 1 to 365                                     |

     All three keys are `strict`: a project file that sets one is rejected as a whole (`config`), so no repository can switch the collection on. A reload applies a change. While the option is on, the daemon logs the directory at start and at each reload. An MCP session reads the switch once at its start.

     ```bash
     aidevassist config set debug.collect true
     systemctl --user reload aidevassist.service
     aidevassist cli debug --format table
     jq -c 'select(.session == "<id>")' ~/.local/state/aidevassist/debug/*.jsonl
     ```

     The records are JSON lines in `$XDG_STATE_HOME/aidevassist/debug` (default `~/.local/state/aidevassist/debug`; directory 0700, files 0600), in segments `calls-<YYYYMMDDTHHMMSSZ>-<n>.jsonl` (UTC). A segment ends at a tenth of `debug.max_mb` (at least 1 MB) and at the end of the UTC day. The daemon removes segments older than `debug.keep_days`, then the oldest ones until the directory is within `debug.max_mb`: at its start, at a reload and with each new segment, also with the option off. The current segment comes on top of the limit. Nothing is removed while the daemon does not run. Removing the directory with `rm -r` is always safe.

     ### Record format

     | Field               | Content                                                                                                                                                              |
     | ------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
     | `v`                 | format version, 1                                                                                                                                                    |
     | `ts`                | arrival of the call, UTC                                                                                                                                             |
     | `version`, `commit` | the daemon's build                                                                                                                                                   |
     | `session`           | `scope.sessionId`, for `advise` the `session_id` of the input when it is set; only an id in UUID form, else left out                                                 |
     | `pid`, `depth`      | from the scope, left out when 0                                                                                                                                      |
     | `client`            | `mcp` or `cli`                                                                                                                                                       |
     | `decideChild`       | true for a call from a decision child                                                                                                                                |
     | `seq`               | counter of the daemon process; a gap means dropped records                                                                                                           |
     | `tool`              | `explore`, `gate`, `rank`, `judge`, `size`, `triage`, `summarize`, `draft`, `run_task`, `advise` or `decide`; `unknown` for a refused call of another name           |
     | `rejected`          | true for a call the session wrapper refused, so that it never reached a tool of the daemon                                                                           |
     | `status`, `code`    | HTTP status and, from 400 on, the error code; none for a refused call                                                                                                |
     | `ms`                | duration of the call                                                                                                                                                 |
     | `gates`             | `gates.accept` and `gates.reject` of that moment                                                                                                                     |
     | `request`           | the request body; a body that is not JSON is a string. For a refused call `{"tool", "arguments"}` as they were sent                                                  |
     | `response`          | the response body; for a refused call the error text                                                                                                                 |
     | `steps`             | what happened in between, each with `kind` and `ms`                                                                                                                  |
     | `truncated`         | true when a value was cut or replaced by its size, `{"omittedBytes": n}`                                                                                             |
     | `withheld`          | `secret` or `scan_failed`: the record holds no request, no response and of each step only `kind` and `ms`                                                            |

     | Step       | Content                                                                                                                                                      |
     | ---------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------ |
     | `decision` | one question to the decision model: `state`, `questions`, `answers`, `model`, `backend` (`endpoint`, `claude_p`, `fallback`; none when nobody was asked)     |
     | `child`    | one `claude -p` child: `args`, `stdin`, `stdout`; never its environment                                                                                      |
     | `filter`   | the relevance filter of a lens: `query`, `items`, `scores`, `reject`, `dropped` (indices into `items`)                                                       |
     | `external` | one request to `llm.url`: `prompt` without the appended files, `answer`, `model`                                                                             |
     | `answer`   | the text of an out file                                                                                                                                      |
     | `journal`  | the line written to the explore or advise journal                                                                                                            |

     A failed step has `error`. A string holds at most 64 KiB, a record at most 1 MiB; of one call at most 16 MiB are looked at. A slow disk or scan never delays a call: when the queue (64 records or 32 MiB) is full, a record is dropped, and the log holds the number. A failure of the recorder changes no answer.

     Reads (`GET`) are not recorded. When an MCP client calls an unknown tool or sends arguments that do not match the schema, the wrapper answers by itself; with the option on it then reports the call in the background to `POST /v1/debug/rejected`. The daemon answers that request with 204 whether it records or not.

     ### Content protection and its limits

     Records hold repository content: diffs and status of advise briefs, the file digests of the planner, locations and symbols, code that callers pass and code that model answers quote. Content of the class C2 is among it. Do not share the files unreviewed, and do not feed them to a remote model without a review.

     Not recorded are what a child reads with its own tools, the files appended to a request to `llm.url`, requests to `embed.url`, inputs that `aidevassist cli` refuses itself, and the session commands `flow plan_load`, `flow verify` and `flow merge`.

     Before a record is written, all of it is scanned for secrets with gitleaks (`explore.bin.gitleaks`), uncut and also with `egress.gitleaks = false`. A finding or a `gitleaks:allow` marker gives `withheld: "secret"`; a missing or failing gitleaks gives `withheld: "scan_failed"`. The limits:

     - Secrets are scanned, confidential text is not.
     - Protection of C3 content in the output of models is best effort, see [Data classes](#data-classes).
     - The end of a child's stderr, the endpoint's reason in a decision error and the planner's file digests are scanned only as cut.

     Audit lines and log messages still hold no payload text, nothing new leaves the machine, and out files are unchanged.

     ### Summary

     `aidevassist cli debug [--dir <dir>] [--format json|table]` reads the directory without the daemon: `calls` and `rejected` per tool, `errorCodes`, `p50Ms` and `p95Ms` (without refused calls), the ten most frequent `errorMessages`, and the number of `withheld`, `truncated` and `skipped` (unreadable) lines.
     ````

2. `docs/advise.md`, item 4 below "How the pieces fit": after `but no question, advice or file name` insert ` (unless debug.collect is on, see [Session data](daemon.md#session-data))`, `debug.collect` in backticks.
3. `docs/explore.md`, four places:
   - the list of subcommands (line 128): after `` `cli health|explore|measure` `` insert `` , `cli debug` ``;
   - the table of `cli` commands, after the row of `cli measure`, padded to the width of the table:

     ```text
     | `cli debug [--dir <dir>] [--format json\|table]`                                                  | summarizes the session data, no daemon; see [daemon.md](daemon.md#session-data)                            |
     ```

   - the endpoint table of section 7.1, after the row of `POST /v1/explore`: a row with `` `POST /v1/debug/rejected` ``, ``a call the wrapper refused itself; recorded while `debug.collect` is on, answered with 204, see [daemon.md](daemon.md#session-data)`` and `yes`, padded to the width of the table;
   - section 13: `It holds no task and no query text.` becomes `It holds no task and no query text (unless debug.collect is on, see [Session data](daemon.md#session-data)).`, `debug.collect` in backticks.
4. Table cells are padded so that the bars line up, as dprint writes them; count characters, not bytes. When `dprint` is available, run `dprint fmt docs/daemon.md docs/advise.md docs/explore.md`.
5. Check at the top of the checkout:
   - `grep -c -e 'debug.collect' -e 'cli debug' -e '/v1/debug/rejected' docs/explore.md` prints at least `3`;
   - `grep -c 'debug.collect' docs/daemon.md` prints at least `8`, and `grep -c 'debug.collect' docs/advise.md` prints `1`;
   - this command prints nothing (every table has rows of one width):

     ```bash
     python3 - docs/daemon.md docs/advise.md docs/explore.md <<'EOF'
     import sys
     for name in sys.argv[1:]:
         width = None
         for n, line in enumerate(open(name, encoding="utf-8"), 1):
             line = line.rstrip("\n")
             if not line.startswith("|"):
                 width = None
                 continue
             if width is not None and len(line) != width:
                 print(name, n, len(line), width)
             width = width or len(line)
     EOF
     ```

6. Commit: `git add docs && git commit -m "docs: session data of the daemon"`.

## Live test for the pull request

Not a task: the controlling session runs it after the last merge and states in the pull request what was done and seen.

1. Build the binary into a scratch directory. Start `aidevassist daemon --foreground --socket <scratch>/d.sock` with a scratch `XDG_CONFIG_HOME` and `XDG_STATE_HOME`, `debug.collect = true` and a real gitleaks.
2. In a real stdio MCP session (`aidevassist mcp --socket <scratch>/d.sock`) send a good `explore` call, one with a misspelt field, a `gate` call and a `gate` call whose text holds a test secret that gitleaks detects.
3. `jq -c '[.tool,.session,.status,.code,.ms]' "$XDG_STATE_HOME"/aidevassist/debug/*.jsonl` shows one line per call; the misspelt one has `rejected: true`; the one with the secret has `withheld: "secret"` and `grep -r` for the secret below `debug/` finds nothing. `stat -c %a` gives `700` and `600`.
4. `aidevassist cli debug` shows the calls per tool, the error codes and the refusal.
5. Repeat with the option off: no `debug` directory appears.

## Machine-readable tasks

```json
[
  {
    "id": 1,
    "title": "Configuration keys debug.*",
    "files": ["services/aidevassist/internal/config/schema.go", "services/aidevassist/internal/config/config_test.go", "services/aidevassist/internal/projcfg/projcfg_test.go"],
    "consumes": [],
    "produces": ["debug.* keys"],
    "complexity": "trivial"
  },
  {
    "id": 2,
    "title": "Export obs.Percentile and obs.ReadLine",
    "files": ["services/aidevassist/internal/obs/report.go", "services/aidevassist/internal/obs/report_test.go"],
    "consumes": [],
    "produces": ["obs.Percentile", "obs.ReadLine"],
    "complexity": "trivial"
  },
  {
    "id": 3,
    "title": "Package record: the capture of one call and its line",
    "files": ["services/aidevassist/internal/record/record.go", "services/aidevassist/internal/record/line.go", "services/aidevassist/internal/record/record_test.go", "services/aidevassist/internal/record/line_test.go", "services/aidevassist/.golangci.yml"],
    "consumes": [],
    "produces": ["record.Entry", "record.Omitted", "record.Marker", "record.MaxCaptured", "record.NewCall", "record.WithCall", "record.Step", "record.Guard"],
    "complexity": "complex"
  },
  {
    "id": 4,
    "title": "Package record: the writer",
    "files": ["services/aidevassist/internal/record/writer.go", "services/aidevassist/internal/record/writer_test.go", "services/aidevassist/internal/record/recordtest/recordtest.go"],
    "consumes": ["record.Entry", "record.NewCall", "record.WithCall", "record.Step", "record.Guard"],
    "produces": ["record.Writer", "record.ErrSecret", "record.IsSegment", "recordtest.Run"],
    "complexity": "complex"
  },
  {
    "id": 5,
    "title": "Package record: the summary",
    "files": ["services/aidevassist/internal/record/summary.go", "services/aidevassist/internal/record/summary_test.go"],
    "consumes": ["record.Entry", "obs.Percentile", "obs.ReadLine"],
    "produces": ["record.Summarize"],
    "complexity": "standard"
  },
  {
    "id": 6,
    "title": "egress.Gate.Scan",
    "files": ["services/aidevassist/internal/egress/scan.go", "services/aidevassist/internal/egress/scan_test.go"],
    "consumes": [],
    "produces": ["egress.Gate.Scan"],
    "complexity": "standard"
  },
  {
    "id": 7,
    "title": "Step decision",
    "files": ["services/aidevassist/internal/backend/d1/d1.go", "services/aidevassist/internal/backend/d1/step_test.go"],
    "consumes": ["record.Step", "recordtest.Run"],
    "produces": ["step decision"],
    "complexity": "standard"
  },
  {
    "id": 8,
    "title": "Step child",
    "files": ["services/aidevassist/internal/backend/claudep/claudep.go", "services/aidevassist/internal/backend/claudep/step_test.go"],
    "consumes": ["record.Step", "record.Omitted", "recordtest.Run"],
    "produces": ["step child"],
    "complexity": "standard"
  },
  {
    "id": 9,
    "title": "Step filter",
    "files": ["services/aidevassist/internal/lens/filter.go", "services/aidevassist/internal/lens/step_test.go"],
    "consumes": ["record.Step", "recordtest.Run"],
    "produces": ["step filter"],
    "complexity": "standard"
  },
  {
    "id": 10,
    "title": "Step external and the guarded diff",
    "files": ["services/aidevassist/internal/loop/loop.go", "services/aidevassist/internal/loop/step_test.go", "services/aidevassist/internal/advise/advise.go", "services/aidevassist/internal/advise/guard_test.go"],
    "consumes": ["record.Step", "record.Guard", "recordtest.Run"],
    "produces": ["step external", "guarded diff"],
    "complexity": "standard"
  },
  {
    "id": 11,
    "title": "api.RejectedCall and rpc.Client.Rejected",
    "files": ["services/aidevassist/internal/api/debug.go", "services/aidevassist/internal/api/api_test.go", "services/aidevassist/internal/rpc/rpc.go", "services/aidevassist/internal/rpc/rpc_test.go"],
    "consumes": [],
    "produces": ["api.RejectedCall", "rpc.Client.Rejected"],
    "complexity": "trivial"
  },
  {
    "id": 12,
    "title": "The wrapper reports its refusals",
    "files": ["services/aidevassist/internal/front/report.go", "services/aidevassist/internal/front/report_test.go", "services/aidevassist/internal/front/server.go", "services/aidevassist/internal/front/delegate.go", "services/aidevassist/internal/front/server_test.go", "services/aidevassist/internal/front/delegate_test.go", "services/aidevassist/cmd/aidevassist/mcp.go", "services/aidevassist/cmd/aidevassist/mcp_test.go"],
    "consumes": ["api.RejectedCall", "rpc.Client.Rejected", "debug.* keys"],
    "produces": ["front.NewServer"],
    "complexity": "complex"
  },
  {
    "id": 13,
    "title": "Steps answer and journal",
    "files": ["services/aidevassist/internal/daemon/journal.go", "services/aidevassist/internal/daemon/explore.go", "services/aidevassist/internal/daemon/loop.go", "services/aidevassist/internal/daemon/advise.go", "services/aidevassist/internal/daemon/step_test.go"],
    "consumes": ["record.Step", "recordtest.Run"],
    "produces": ["steps answer and journal"],
    "complexity": "standard"
  },
  {
    "id": 14,
    "title": "Capture in the daemon and the endpoint /v1/debug/rejected",
    "files": ["services/aidevassist/internal/daemon/record.go", "services/aidevassist/internal/daemon/record_test.go", "services/aidevassist/internal/daemon/server.go", "services/aidevassist/internal/daemon/delegate.go", "services/aidevassist/internal/daemon/server_test.go"],
    "consumes": ["debug.* keys", "record.Entry", "record.Marker", "record.MaxCaptured", "record.NewCall", "record.WithCall", "record.Writer", "record.ErrSecret", "egress.Gate.Scan", "api.RejectedCall", "step decision", "step child", "step filter", "step external", "guarded diff", "steps answer and journal"],
    "produces": ["daemon.Options.DebugPath"],
    "complexity": "complex"
  },
  {
    "id": 15,
    "title": "aidevassist cli debug and the record directory of the daemon",
    "files": ["services/aidevassist/cmd/aidevassist/debug.go", "services/aidevassist/cmd/aidevassist/debug_test.go", "services/aidevassist/cmd/aidevassist/cli.go", "services/aidevassist/cmd/aidevassist/main.go", "services/aidevassist/cmd/aidevassist/main_test.go"],
    "consumes": ["record.Summarize", "record.IsSegment", "daemon.Options.DebugPath"],
    "produces": ["aidevassist cli debug"],
    "complexity": "standard"
  },
  {
    "id": 16,
    "title": "Documentation",
    "files": ["docs/daemon.md", "docs/advise.md", "docs/explore.md"],
    "consumes": [],
    "produces": [],
    "complexity": "standard"
  }
]
```
