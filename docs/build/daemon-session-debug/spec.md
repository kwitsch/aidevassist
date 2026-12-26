# Spec: session data collection for the daemon

Paths are relative to the checkout; Go paths without a prefix are below `services/aidevassist/`.

## Global constraints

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

## 1. Configuration

R1.1 Add to `schema` in `internal/config/schema.go`:

```go
{Name: "debug.collect", Class: Strict, Kind: KindBool, Default: false},
{Name: "debug.max_mb", Class: Strict, Kind: KindInt, Default: int64(100), Min: 1, Max: 10000},
{Name: "debug.keep_days", Class: Strict, Kind: KindInt, Default: int64(30), Min: 1, Max: 365},
```

R1.2 A project file that sets any `debug.*` key is rejected as a whole (error code `config`), by the existing rule for strict keys.

R1.3 A reload (`SIGHUP`) applies a change of the three keys. `config show` and `config edit` list them from the schema.

R1.4 `daemon.Options` gets `DebugPath string` (the record directory; empty disables collection and retention). `daemonOptions` in `cmd/aidevassist/main.go` sets it to `filepath.Join(stateDir, "debug")`.

## 2. Package `internal/record`

R2.1 It imports the standard library and `internal/obs` only. `.golangci.yml`, depguard rule `wrapper`, denies `internal/record` to `front` and `rpc`.

R2.2 Interface:

```go
type Entry struct { ... }                 // the single record type, section 3
type Limits struct { MaxBytes int64; Keep time.Duration }
type ScanFunc func(ctx context.Context, text string) error
var ErrSecret error                       // ScanFunc wraps it for a finding

func NewWriter(dir string) *Writer
func (w *Writer) Configure(limits Limits, scan ScanFunc)
func (w *Writer) Submit(e Entry, c *Call)  // never blocks; c may be nil
func (w *Writer) Close(ctx context.Context)

func NewCall() *Call
func WithCall(ctx context.Context, c *Call) context.Context
func Step(ctx context.Context, kind string, data any)
func Guard(ctx context.Context, text string)

func Summarize(r io.Reader) (Summary, error)
func (s Summary) WriteTable(w io.Writer) error
```

R2.3 `Step` and `Guard` do nothing when `ctx` holds no call. Both are safe for concurrent use and do nothing after the call was submitted. `Step` encodes `data` (a value that encodes as a JSON object) when it is called, so later changes of `data` do not reach the record.

`Configure` only stores the settings and signals the writer goroutine; it waits for neither a scan nor a file operation, so it returns at once also during a hanging scan. The writer reads the stored settings when it takes a record from the queue: records already queued at a `Configure` are processed with the new limits and the new `ScanFunc`, only the record being processed keeps the old ones. Of several calls before the writer reads them, the last one counts. Records queued before collection was switched off are still written.

R2.4 Per-call cap: the captured values are request, response, step data and guarded texts, counted in the order they are captured. A request or response that does not fit under the cap is replaced as a whole by `{"omittedBytes": n}` and sets `truncated: true`. The header fields are read from the request, and `code` from the response, before that replacement; for this the body of a response with status 400 or above is held outside the cap until `code` is read. A step value that would exceed 16777216 bytes in total is dropped as a whole and replaced by `{"omittedBytes": n}` (the step keeps `kind` and `ms`). A guarded text that does not fit is not dropped silently: the record is withheld with `withheld: "scan_failed"`.

R2.5 `Submit` with a full queue (64 records or 33554432 bytes) drops the new record and counts it.

R2.6 One writer goroutine processes records in order: scan, then cut, then append with `obs.Open(path).Write`. It recovers from panics and goes on; a record that caused a panic is dropped.

R2.7 Scan:

- The text consists of the parts below, joined with `\n`. All are uncut:
  1. The raw encoded bytes of `request`, `response` and each step's data, as captured: the body bytes as received or sent, the step data as encoded by `Step`; for a refusal the sent tool name, the bytes of `arguments` as received and the error text.
  2. The decoded strings of the same values, one line each. An object member with a string value gives `key: value`, a member with any other value gives its key, an array element or a single string gives the string. A string that is itself a JSON object, array or string (a child's stdout) is also decoded by the same rule, at any depth.
  3. Every guarded text.
- The decoding walks over the JSON tokens, so every member of a duplicate object key gives its line.
- What is written is derived only from the scanned values. For a duplicate object key the last member is written.
- The scan is one `ScanFunc` call per record.
- `nil` result: the record is written. An error matching `ErrSecret`: `withheld: "secret"`. Any other error, or no `ScanFunc`: `withheld: "scan_failed"`.
- Guarded texts are never written.

R2.8 A withheld record has no `request`, no `response`, and each step holds only `kind` and `ms`. All other fields stay. They hold no free text of the caller, because the header strings are restricted before the record is queued:

- `tool` is one of the names of section 3, else `unknown`. The name that was sent stands in the `request` of the refusal and is withheld with it.
- `client` is `api.ClientMCP` or `api.ClientCLI`, else omitted.
- `session` has UUID form (8-4-4-4-12 hex digits, upper or lower case), else omitted; a looser pattern would let a token such as `ghp_...` pass. An `input.session_id` that breaks this rule is omitted too, without falling back to `scope.sessionId`.
- `code` is one of the `api.Code*` constants, else omitted.
- The rest comes from the daemon (`v`, `ts`, `version`, `commit`, `seq`, `status`, `ms`, `gates`, step `kind`) or is a number or bool (`pid`, `depth`, `decideChild`, `rejected`, `truncated`).

R2.9 Cuts, after the scan: each string value of `request`, `response` and step data longer than 65536 bytes is cut to at most 65536 bytes at a UTF-8 rune boundary. If the encoded line is still over 1048576 bytes, whole values are replaced by `{"omittedBytes": n}` until it fits: step data from the last step to the first, then `response`, then `request`. Any cut or replacement by a marker (R2.4 included) sets `truncated: true`. A record is never written as invalid JSON.

R2.10 Segments: the writer starts a new segment at its first record, when the current segment has reached the segment limit, or when the UTC day differs from the segment's. `<n>` is a counter of the process, starting at 1.

R2.11 Retention runs in the writer goroutine, never in the caller of `Configure`: after each signal of `Configure` (daemon start and reload), once the record being processed is done, and at each new segment, also with collection off: remove segments whose name time is older than `Keep`, then remove the oldest by name time until the total size is at most `MaxBytes`. Only files whose name matches the segment pattern are touched. A missing directory is not created by retention or `Configure`.

R2.12 `Close(ctx)` accepts no further records, processes the queue until `ctx` is done, then cancels a running scan, drops what is left and logs the number of dropped records. A record that was not scanned is never written.

R2.13 Dropped records are logged as a number only, at most once a minute and at shutdown.

## 3. Record format

One `Entry` per line:

| Field               | JSON type                                      | Content                                                                                                                                                                                   |
| ------------------- | ---------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `v`                 | number                                         | 1                                                                                                                                                                                         |
| `ts`                | string                                         | arrival of the call, UTC, RFC3339Nano                                                                                                                                                     |
| `version`, `commit` | string                                         | `api.Version`, `api.Commit`                                                                                                                                                               |
| `session`           | string, omitted if empty or not allowed (R2.8) | `scope.sessionId`; for advise `input.session_id` when set                                                                                                                                 |
| `pid`, `depth`      | number, omitted if 0                           | from `scope`                                                                                                                                                                              |
| `client`            | string, omitted if empty or not allowed (R2.8) | `scope.client`: `mcp` or `cli`                                                                                                                                                            |
| `decideChild`       | bool, omitted if false                         | from `scope`                                                                                                                                                                              |
| `seq`               | number                                         | counter of this daemon process                                                                                                                                                            |
| `tool`              | string                                         | `explore`, `gate`, `rank`, `judge`, `size`, `triage`, `summarize`, `draft`, `run_task`, `advise`, `decide`; for a refusal the name the wrapper sent if it is one of these, else `unknown` |
| `rejected`          | bool, omitted if false                         | refusal before the daemon                                                                                                                                                                 |
| `status`            | number, omitted if rejected                    | HTTP status                                                                                                                                                                               |
| `code`              | string, omitted if none                        | `error.code` of a response with status 400 or above; read before the scan                                                                                                                 |
| `ms`                | number                                         | duration of the call; 0 for a refusal                                                                                                                                                     |
| `gates`             | object                                         | `{"accept": n, "reject": n}` from `gates.accept`, `gates.reject`                                                                                                                          |
| `request`           | JSON value or string                           | the request body; a body that is not valid JSON is a string. For a refusal: `{"tool": <name as sent>, "arguments": <arguments>}`, `arguments` omitted if none were sent                   |
| `response`          | JSON value or string                           | the response body. For a refusal: the error text as a string                                                                                                                              |
| `steps`             | array, omitted if empty                        | objects `{"kind": string, "ms": number, ...data}`                                                                                                                                         |
| `truncated`         | bool, omitted if false                         |                                                                                                                                                                                           |
| `withheld`          | string, omitted if none                        | `"secret"` or `"scan_failed"`                                                                                                                                                             |

A size marker is always `{"omittedBytes": n}`.

## 4. Capture in the daemon

R4.1 `Daemon.Handler()` wraps `checkProtocol(mux)` in a middleware. It acts only on `POST` requests to the registered routes, `/v1/debug/rejected` included, and only when `debug.collect` of the current configuration is true and `DebugPath` is not empty. Otherwise the next handler gets the original writer and request.

R4.2 When it acts, it reads the body with `io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBody))` on the original writer, and hands on a body that returns the bytes read and then the same read error, or `io.EOF` when there was none. Status and response of the call are the same as with the option off, for oversized bodies and read errors too.

R4.3 An oversized body is recorded as `request: {"omittedBytes": n}` with `truncated: true`, never as its first part; `n` is the request's `Content-Length`, or the number of bytes read when that is unknown.

R4.4 It wraps the `ResponseWriter` to copy status and body, puts a `record.Call` into the request context and submits the entry after the handler returned. A canceled call is recorded with the status the handler wrote.

R4.5 The header fields come from `scope` of the request body; a body that does not parse leaves them empty.

R4.6 `GET` routes are not recorded.

R4.7 `Daemon` holds one `record.Writer`; `New` and `reload` call `Configure` with `MaxBytes = debug.max_mb * 1048576`, `Keep = debug.keep_days * 24h` and a `ScanFunc` over `egress.Gate{Gitleaks: cfg.String("explore.bin.gitleaks")}.Scan` that wraps `record.ErrSecret` for an error matching `egress.ErrSecret`. The scan runs also when `egress.gitleaks` is false.

R4.8 While collection is on, the daemon logs one line at start and at each reload that names the directory. `/v1/status` is unchanged.

R4.9 `Daemon.Serve` calls `Close` with a 2 s limit on every return path: when serving failed (no `srv.Shutdown` runs there), when the drain failed, and on a normal stop. Where `srv.Shutdown` runs, `Close` comes after it. The limit does not derive from the cancellation of `Serve`'s context, which is usually done by then.

## 5. Secret scan

R5.1 Add to `internal/egress`:

```go
var ErrSecret error
func (g *Gate) Scan(ctx context.Context, text string) error
```

It runs `checkMarker(text, nil)`, then `scanSecrets(ctx, text, nil)`. It returns `nil` for clean text, an error matching `ErrSecret` for the `gitleaks:allow` marker or a finding, and another non-nil error when the scan failed (gitleaks missing, failing, timed out, `ctx` canceled). It writes no audit line.

## 6. Steps

Each data object has the fields below. `ms` is the duration of the step (0 where none is measured). `error` is the error text, omitted on success.

| `kind`     | Where                                                                                                         | Fields                                                                                                                                                                              |
| ---------- | ------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `decision` | `d1.Client.request` (`internal/backend/d1/d1.go`), once per call of it, on every return path                  | `state`, `questions`, `answers`, `model`, `backend` (`"endpoint"`, `"claude_p"`, `"fallback"`; omitted when none was asked), `error`, `ms`                                          |
| `child`    | `claudep.Runner.run`, on every return path                                                                    | `args` (array of strings), `stdin`, `stdout`, `error`, `ms`; never the environment. When stdout reached `maxOutput` bytes, `stdout` is `{"omittedBytes": n}` with `n` = `maxOutput` |
| `filter`   | `lens.Env.filter`, after `Judge.Score`                                                                        | `query`, `items`, `scores`, `reject`, `dropped` (indices into `items`), `error`, `ms`                                                                                               |
| `external` | `Loop.ask` (`internal/loop/loop.go`)                                                                          | `prompt` (`cleared.Text`, without the appended files), `answer`, `model`, `error`, `ms`                                                                                             |
| `answer`   | `Daemon.runLoop` before `writeOut` when `out.Text` is not empty; `Daemon.advise` when `res.Full` is not empty | `text`                                                                                                                                                                              |
| `journal`  | `Daemon.journal`; `Daemon.advise`                                                                             | the fields of `journalEntry` or `adviseEntry`                                                                                                                                       |

R6.1 `Daemon.journal` gets the request context as its first parameter. The explore and advise journals are written exactly as before.

R6.2 `Advisor.changes` in `internal/advise/advise.go` calls `record.Guard(ctx, diff)` with the uncut diff returned by `Git.Changes`, before `delegate.CutMiddle`.

R6.3 No step changes a result, an error or a decision of the code it is added to.

## 7. Refusals before the daemon

R7.1 Add to `internal/api`:

```go
type RejectedCall struct {
	Scope     Scope           `json:"scope"`
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Error     string          `json:"error"`
	Truncated bool            `json:"truncated,omitempty"`
}
```

R7.2 `POST /v1/debug/rejected` decodes it with the rules of `decodeDelegate` (body at most `maxRequestBody`, unknown fields and trailing data refused with `400 bad_request`) and answers `204` with no body, whether collection is on or off. When on, the middleware writes one record with `rejected: true` (`tool` and header from `scope`, both restricted as in R2.8; `request` = sent tool name and arguments as in section 3; `response` = error; `truncated` as sent) and no request/response record of the route itself. Any answer of this route other than `204` (a refused body, a protocol `409`) gives no record at all.

R7.3 `rpc.Client` gets `Rejected(ctx context.Context, req api.RejectedCall) error`, which treats `204` as success without decoding a body. `front.Daemon` gets the same method.

R7.4 `front.NewServer` gets a last parameter `report bool` and a second return value `wait func()`. When `report` is true it installs a receiving middleware (`server.AddReceivingMiddleware`) for `tools/call`:

- `handler` (used also by advise and triage) marks in the context that the daemon was asked, before it calls the daemon.
- A result with `IsError`, or a protocol error, without that mark is a refusal: it is reported once with the session's scope, the tool name, the arguments and the error text.
- A call with the mark is not reported, whatever its outcome, an unreachable daemon included.
- The report runs in the background and never delays the tool result. It uses the session's fixed scope, without asking the client for its roots. It has a 1 s limit that does not end with the call's context. Its failure changes neither result nor error of the call.
- `wait` returns when all outstanding reports are finished, at the latest after 1 s; refusals after its start are not reported. With `report` false it returns at once. `serveMCP` in `cmd/aidevassist/mcp.go` calls it after `Run` has returned and before the client is closed.
- Nothing is cut: when the encoded body would exceed `maxRequestBody`, `arguments` becomes `{"omittedBytes": n}` and `truncated` is true; if it is still too large, `error` becomes the text `{"omittedBytes": n}`; if even that is too large, no report is sent.

R7.5 In `cmd/aidevassist/mcp.go`, the one `/v1/config` call of `adviseOn` gives both switches: advise (as today) and `debug.collect`, which becomes `report`. When the call fails, both are false. The switch is read once per session.

R7.6 `aidevassist cli` reports no refusal and makes no new request.

## 8. `aidevassist cli debug`

R8.1 `aidevassist cli debug [--dir <dir>] [--format json|table]`; `--dir` defaults to `<state dir>/debug`, `--format` to `json`. It contacts no daemon. `debug` is added to `cliCommands`, `cliUsage` and the `usage` text of `main.go`.

R8.2 It reads all segment files of the directory in name order. A directory that cannot be read ends with exit code 1 and a message; a directory without segments gives an all-zero summary. A line break is put between two files, so a segment without a final line break costs at most its own last line. `Summarize` ignores empty lines and does not count them as `skipped`. A segment that no longer exists when it is opened is passed over silently; any other error on opening or reading a segment ends with exit code 1 and a message.

R8.3 `record.Summary`, JSON:

| Field            | Content                                                                                                                                                          |
| ---------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `calls`          | object tool -> number of records without `rejected`                                                                                                              |
| `errorCodes`     | object `code` -> number                                                                                                                                          |
| `rejected`       | object tool -> number of records with `rejected`                                                                                                                 |
| `p50Ms`, `p95Ms` | nearest-rank percentiles of `ms` over records without `rejected`; 0 for none                                                                                     |
| `errorMessages`  | at most 10 `{"message", "count"}`, most frequent first, ties by message; from `response.error.message` and, for refusals, `response`. Withheld records have none |
| `withheld`       | number of records with `withheld`                                                                                                                                |
| `truncated`      | number of records with `truncated`                                                                                                                               |
| `skipped`        | number of unreadable or over-long lines                                                                                                                          |

`table` prints one row per number as `obs.Report.WriteTable` does: name and value, nested names with a dot. An error message is one row with the name `errorMessages.<i>` (`<i>` from 1, in the order of the JSON list) and the value `<count> <message>`, the message quoted with `strconv.Quote`, so that line breaks and control characters are escaped: `errorMessages.1  3 "gate: line one\nline two"`.

R8.4 `percentile` and `readLine` of `internal/obs/report.go` become exported (`obs.Percentile`, `obs.ReadLine`) and `Summarize` uses them.

## 9. Error handling

- No recorder failure changes a call's status, body or error.
- Failures of write, prune, marshal and scan are logged without record content.
- Capture code holds no lock across I/O.
- A record dropped by a full queue, a panic or shutdown is not retried.
- Failure of the wrapper's report is silent for the caller.

## 10. Documentation

R10.1 `docs/daemon.md` gets a section "Session data" covering: the three keys, that a project file cannot set them, the directory, the record format of section 3, the content protection and its limits, retention (nothing is removed while the daemon does not run; `rm -r` of the directory is always safe), `cli debug`, the endpoint `/v1/debug/rejected` (also in the endpoint table), and this example:

```bash
jq -c 'select(.session == "<id>")' ~/.local/state/aidevassist/debug/*.jsonl
```

R10.2 The section states: records hold repository content (diffs and status of advise briefs, planner file digests, locations and symbols, code callers pass, code model answers quote) and C2 content; not recorded are what a child reads with its own tools, files appended to the `llm.url` request body, `embed.url` requests, `cli` refusals and the session commands `flow plan_load`, `verify`, `merge`. It says not to share the files unreviewed or feed them to a remote model without review. It names the limits: secrets are scanned, confidential text is not; C3 protection of model output is best effort; the end of a child's stderr, the endpoint's reason in a decision error and the planner's file digests are scanned only as cut.

R10.3 Restate as "unless `debug.collect` is on, see Session data": the explore journal holds no task or query text; gate, rank, judge, size and `/v1/decide` write nothing; triage writes nothing; the hand-back memory stores no task text (still true of the memory; the recorder does). `docs/advise.md` gets the same note for the advise journal. `docs/explore.md` changes in four places: the statement on the explore journal in section 13 ("It holds no task and no query text", line 648) gets the same note with a link to "Session data"; the list of subcommands (line 128) names `cli debug`; the table of `cli` commands (line 192) gets a row for `cli debug [--dir <dir>] [--format json|table]`; the endpoint table in section 7.1 (lines 284 to 287) gets a row for `POST /v1/debug/rejected`. State that audit lines and log messages still hold no payload text, nothing new leaves the machine, and out files are unchanged.

## 11. Tests

Write each test before its logic (AGENTS.md).

| Package                    | Cases                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                |
| -------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `internal/config`          | defaults and bounds of the three keys; a project file with each `debug.*` key is rejected                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                            |
| `internal/record`          | modes 0700 and 0600; segment change by size and by day; both retention rules with an injected clock; foreign files untouched; full queue drops without blocking; slow scan, failing scan and unwritable directory never block `Submit`; secret, marker and scan failure withhold content and keep metadata; a secret lying across the 64 KiB cut and across the 1 MiB cut withholds the record; the scan receives uncut values and guarded texts; guarded texts are not written; a guarded text over the 16 MiB cap gives `scan_failed`; oversized values become markers; `Close` flushes queued records; with a hanging scan it returns within its limit, writes nothing unscanned and logs the drop count; `Step` without a call; concurrent steps under `-race`; `Summarize` from a fixture; the scan text holds the raw bytes and `key: value` lines, also from a JSON string inside a value; with real gitleaks semantics in the fake scan (a finding only next to its key), a secret detectable only with its key withholds the record; a secret in the first member of a duplicate key withholds the record; a secret as tool name and a token-shaped session id (`ghp_` and 36 letters and digits) appear nowhere in the file of a withheld record; an unknown tool gives `unknown`, an unknown client and a session id not in UUID form are omitted, a UUID in upper or lower case is kept; an oversized scope string keeps the line within 1048576 bytes; a request and a response over the 16 MiB cap become markers with `truncated`, header fields and `code` still set; `Configure` returns during a hanging scan and queued records use the new settings; the table row of a message with line breaks and control characters is one line; empty lines are not counted |
| `internal/egress`          | `Gate.Scan`: marker and finding match `ErrSecret`; failing and missing gitleaks give another error; clean text gives `nil`; no audit line in any case                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                |
| `internal/daemon`          | off: no `debug` directory, responses byte-equal; on: records for explore, a delegate call, a loop call with an out file, advise with a diff, `bad_request`, `scope` refusal, `config` refusal, protocol `409` with its request body; oversized body answered as with the option off; each step kind appears; session id and pid; reload switches both ways; `/v1/debug/rejected` on and off, and no record for its `400` and `409`; a refusal with a secret as tool name is withheld with tool `unknown`; queued records are written when `Serve` returns after a failed listener, a failed drain and a normal stop                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                  |
| `internal/rpc`             | `Rejected`: `204` without a body succeeds; an error status is returned as `*rpc.Error` with status and code                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                          |
| `internal/backend/d1`      | the `decision` step on each path: cooldown, blocked check and too long state (each with `error`, without `backend`); endpoint answer; fallback (`backend` `"fallback"`); result and error of the call unchanged                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                      |
| `internal/backend/claudep` | the `child` step on each path: slot wait, failed start, exit error, success, stdout at `maxOutput` as a marker; a test value in the child's environment appears nowhere in the step                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                  |
| `internal/front`           | schema violation and unknown tool reported once with `report` true, not at all with false; daemon error not reported; oversized arguments sent as marker with `truncated`; failing report leaves the tool result unchanged; with a hanging report the tool result arrives without delay and `wait` returns after at most 1 s                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                         |
| `cmd/aidevassist`          | one `/v1/config` call gives both switches; `DebugPath`; `cli debug` in both formats, with a segment without a final line break followed by another one (only its last line is lost) and with a segment that is gone when it is opened; `cli` with a bad input contacts no daemon                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                     |

Live test for the pull request: a foreground daemon with a scratch `XDG_CONFIG_HOME` and `XDG_STATE_HOME` and `debug.collect = true`; a real stdio MCP session with a good call, a call with a misspelt field, a gate call and a text holding a test secret; then `aidevassist cli debug`. Repeat with the option off and check that no directory appears. The pull request states what was done and seen.

## 12. Acceptance criteria

1. With the default configuration, after the calls of the live test `ls "$XDG_STATE_HOME/aidevassist/debug"` fails (no such directory), and the daemon received no `/v1/debug/rejected` request (front test).
2. With `debug.collect = true` in a project file, a call in that repository answers `config` and the setting switches nothing on.
3. With the option on, `jq -c '[.tool,.session,.status,.code,.ms]' "$XDG_STATE_HOME"/aidevassist/debug/*.jsonl` shows one line per `POST` call, a `409` included and calls of `/v1/debug/rejected` excepted (criterion 4), each with `request` and `response` unless withheld.
4. The misspelt MCP argument gives exactly one line with `rejected: true`.
5. A record holding a detectable secret, also one lying across a cut made by the recorder or across the cut of the advise diff, has `withheld: "secret"`, and `grep -r` for any part of the test secret under `debug/` finds nothing. Excerpts cut elsewhere (R10.2) are not covered.
6. With gitleaks missing or the directory unwritable, calls answer as with the option off.
7. `stat -c %a` gives `700` for the directory and `600` for each file; `du -b` of the directory is at most `debug.max_mb` MB plus one segment (test).
8. `aidevassist cli debug` shows the calls per tool, the error codes and the refusal of the live test.
9. In `services/aidevassist`: `go vet ./...`, `go test -race ./...` (in CI if not available locally) and `golangci-lint run` pass.
10. `docs/daemon.md`, `docs/advise.md` and `docs/explore.md` hold the statements of section 10; `grep -c -e 'debug.collect' -e 'cli debug' -e '/v1/debug/rejected' docs/explore.md` gives at least 3.
