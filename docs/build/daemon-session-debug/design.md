# Design: session data collection for the daemon

## Goal

A debug option of the daemon, off by default, that records what sessions ask aidevassist and what happens to each call. The records are kept on this machine and serve three purposes:

- **Prompt tuning:** input and output of each tool, and of each model call the daemon makes for it.
- **Logic improvements:** decisions, probabilities, thresholds, timings, cache use, backends, fallbacks.
- **Catching common mistakes early:** invalid, refused and failed calls, including MCP calls refused before the daemon sees them.

## Non-goals

- No upload, export or remote sink. No automatic analysis, tuning or training. `development/explore-training` is not changed; it can read the file format later.
- No recording of anything but aidevassist tool calls: no other tools, no calls that Claude Code denies before they reach the MCP server.
- No recording of what `aidevassist cli` refuses itself (see "Refusals before the daemon"), nor of the session commands `flow plan_load`, `flow verify`, `flow merge` (they never contact the daemon). What `flow ci` asks the daemon is recorded like any request.
- Two kinds of repository content are not recorded: what a child reads with its own tools (files, a forked transcript), and the files appended to the `llm.url` request body. Embedding requests to `embed.url` are not recorded either.
- No per-project switch. The explore, advise and egress logs do not change.

**Records do hold repository content** wherever it is part of what is recorded: the `git diff HEAD` and status of an advise brief (in the child's stdin or the external prompt), the file digests in planner decision states (path, first comment, declared names), locations and symbols in explore answers, code that callers pass as input, and code that model answers quote.

## Chosen approach

One recorder in the daemon, fed from three places:

1. **HTTP middleware** around every `POST` route: request body, response body, status, duration. One place covers all tools and every daemon-side refusal (`bad_request`, `scope`, `config`, `protocol`, `upstream`, `internal`).
2. **Steps** that code adds to the current call through the request context, only for what the response does not show (model calls, filter decisions, replaced answers).
3. **Refusals before the daemon:** the MCP wrapper reports them to a new endpoint.

The recorder writes asynchronously: the call only copies bytes and enqueues. A single writer goroutine scans the uncut values for secrets, then cuts them to size and appends JSONL.

### Rejected alternatives

| Alternative                                             | Reason                                                                                                                                                                |
| ------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Extend the explore journal and advise journal with text | Their documented guarantee is "no task, query, question or advice text"; `obs.Summarize` and `cli measure` depend on the explore journal; most tools have no journal. |
| Record inside each handler                              | Eight handlers to change, and refusals before the handler body are easy to miss.                                                                                      |
| Rebuild sessions from Claude Code transcripts           | Lacks the daemon's decisions and model calls; format is not owned by this repository.                                                                                 |
| Environment variable or `daemon` flag                   | The daemon takes settings from its configuration; a key works with `config set` and reload.                                                                           |
| A database                                              | No new dependency; JSONL matches the existing logs.                                                                                                                   |
| Synchronous write and scan                              | One gitleaks run takes about 0.7 s on a small machine (`docs/daemon.md`).                                                                                             |
| Cut values before the scan                              | A secret lying across the cut would reach disk in part, unseen by the scanner.                                                                                        |

## Components and interfaces

### Configuration (`internal/config/schema.go`)

| Key               | Class    | Kind | Default | Bounds     |
| ----------------- | -------- | ---- | ------- | ---------- |
| `debug.collect`   | `Strict` | bool | `false` |            |
| `debug.max_mb`    | `Strict` | int  | `100`   | 1 to 10000 |
| `debug.keep_days` | `Strict` | int  | `30`    | 1 to 365   |

`Strict` means a project file that names one of them is rejected as a whole, so a cloned repository cannot switch collection on. Only the user's daemon configuration can. A reload (`SIGHUP`) applies a change; `config show` and `config edit` list the keys from the schema.

### New leaf package `internal/record`

Imports only the standard library and `internal/obs`. `front` and `rpc` must not import it (add it to the depguard deny list in `.golangci.yml`).

- `Entry`: **the single record type.** The writer encodes it and the summary decodes it; there is no second struct for the file.
- `Writer`: owns the queue, the goroutine, the segment files and retention. `Configure(limits, scan func(context.Context, string) error)` at start and on reload; `Close(ctx)` flushes on shutdown.
- `Call`: the record being built. `WithCall(ctx, *Call)`, `Step(ctx, kind string, data any)` and `Guard(ctx, text string)` (text that is scanned with the record but never written). Both do nothing when the context holds no call, are safe for concurrent use (lenses run in parallel) and ignore calls after the record was queued.
- `Summarize(io.Reader)`: the summary of `cli debug`. It reuses `percentile` and `readLine` of `internal/obs/report.go`, which get exported.
- Each segment is written with `obs.Open(path).Write` (directory 0700, file 0600, one object per line).

### Capture (`internal/daemon`)

- A middleware in `Daemon.Handler()`, around `checkProtocol`, for `POST` requests only. It reads `debug.collect` from the current `loadedConfig`; when false it calls the next handler with the original writer and body. The `GET` routes are not recorded.
- When true it reads the body itself, with `http.MaxBytesReader(w, r.Body, maxRequestBody)` on the original writer, and hands a replay reader on: the bytes read, then the same read error if there was one. So `checkProtocol`, which answers `409` without reading, still leaves a recorded request, and an oversized body or a read error reaches the handler and gets today's answer. An oversized body is recorded as a size marker, never as its first part.
- It wraps the `ResponseWriter` to copy status and body.
- The record header takes `scope` from the request body. A body that does not parse is kept as text.

Steps:

| Kind       | Added in                                                                                                         | Content                                                                                                                                                                   |
| ---------- | ---------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `decision` | `d1.Client.request`                                                                                              | state and questions, answers, model, backend that answered (endpoint, Claude, fallback), error, ms                                                                        |
| `child`    | `claudep.Runner.run`, the one place that starts `claude` (concept lens, planner, loop, advise, Claude decisions) | arguments (they hold schema and flags), stdin, stdout, error, ms; never the environment. A stdout that reached `maxOutput` was cut there, so a size marker replaces it    |
| `filter`   | `lens.Env.filter`                                                                                                | query, items, scores (cached ones too), `gates.reject`, which hits were dropped                                                                                           |
| `external` | `Loop.ask` in `internal/loop`                                                                                    | the prompt text without the appended files (for advise it holds the diff), the answer, model, error. So an answer the judge rejects, which the caller never sees, is kept |
| `answer`   | `runLoop` before `writeOut`, `Daemon.advise`                                                                     | the full text that the response replaces with `path`                                                                                                                      |
| `journal`  | `Daemon.journal`, `Daemon.advise`                                                                                | the existing `journalEntry` and `adviseEntry` values (cold start, queue time, tuning, cache hits, cost, level); `journal` gets the request context for this               |

`Advisor.changes` in `internal/advise` also passes the uncut diff to `record.Guard`: the brief holds it cut in the middle (`delegate.CutMiddle`), and a secret across that cut must still withhold the record.

### Refusals before the daemon

- `api.RejectedCall{Scope, Tool, Arguments (json.RawMessage), Error, Truncated}`, sent to `POST /v1/debug/rejected`. The daemon answers 204 and records it only when `debug.collect` is true; unknown fields and bodies over `maxRequestBody` are refused as elsewhere. The middleware records this route as a `rejected` record, not as a request and response.
- Arguments or an error text too large to send (the body must stay within `maxRequestBody`) are replaced by a valid JSON marker with their size, `{"omittedBytes": n}` for the arguments, and `Truncated` is true. Nothing is sent cut.
- `rpc.Client` and `front.Daemon` get a method `Rejected`.
- `front.NewServer` adds a receiving middleware (`server.AddReceivingMiddleware`) for `tools/call`. `handler` and the advise handler mark in the context that the daemon was asked. A result with `IsError`, or a protocol error, without that mark is a refusal before the daemon (in go-sdk 1.9.1 a schema violation comes back as an `IsError` result; an unknown tool as an error). Calls that reached the daemon are not reported twice.
- **The wrapper knows the switch.** `adviseOn` in `cmd/aidevassist/mcp.go` already asks `/v1/config` at start; the same answer now also gives `debug.collect`, and `front.NewServer` installs the middleware only when it is true. With the option off the wrapper sends nothing, so it never wakes an idle daemon. The switch is read once: a session started before collection was switched on, or while the daemon did not answer, reports no refusals; one started before it was switched off still reports, and the daemon discards that.
- Reporting is best effort, in the background, with a short time limit (1 s; the MCP server waits for outstanding reports at most 1 s at its end); its failure changes nothing for the caller.
- **`cli` reports nothing.** Its input errors happen before any contact with the daemon, and learning the switch would need a request that can wake the daemon. `cli` calls that reach the daemon are recorded like all others.

### Record format (version 1)

One `record.Entry` per line in `$XDG_STATE_HOME/aidevassist/debug/calls-<YYYYMMDDTHHMMSSZ>-<n>.jsonl`:

```text
v, ts, version, commit            the daemon build, so records can be compared across releases
session, pid, client, depth, decideChild
seq                               counter of this daemon process, orders records with equal ts
tool                              explore, gate, ..., decide; unknown for any other name
rejected                          true for a refusal before the daemon
status, code, ms
gates {accept, reject}
request, response                 the bodies (rejected: sent tool name and arguments, error)
steps [ {kind, ms, ...} ]
truncated, withheld               withheld: "secret" or "scan_failed"
```

**Sessions:** `session` is `scope.sessionId`; advise uses `input.session_id` when set, as `Daemon.advise` does. Without an id, `pid` groups the records. The id can be older than the conversation after `/clear` or `/resume`, and subagents share it; `depth` marks nested agents.

### Content protection

- Records stay on this machine; nothing of this feature sends them anywhere.
- Order in the writer: **scan, then cut.** All text values are scanned uncut, together with the guarded texts, as the egress check does it: the `gitleaks:allow` marker, then gitleaks over stdin in a private directory. Values are scanned raw (as encoded) and decoded, an object member with a string value as `key: value`, because gitleaks finds some secrets only next to their key; a string that is itself JSON (a child's stdout) is decoded too. Where an earlier stage already cut a value this design captures (oversized body, oversized arguments, a child's stdout at `maxOutput`), a size marker is recorded instead.
- Add `egress.Gate.Scan(ctx, text)` that runs `checkMarker` and `scanSecrets` without an audit line; the daemon passes it to `record.Writer` using `explore.bin.gitleaks`. It runs also when `egress.gitleaks` is false, which governs the generative loops only.
- A finding, a missing gitleaks or a failed scan drops `request`, `response` and the data of all steps. The metadata line is kept with `withheld`; its strings are restricted to known values and a session id in UUID form (omitted otherwise), so it holds no free text of the caller.
- Tokens from `*.token_file` are in no captured value: headers and child environments are not recorded.

### Bounds and retention

- After the scan, each text value is cut at 64 KiB and each record at 1 MiB (`truncated: true`).
- Before the scan, a call holds at most 16 MiB of captured values; a further value is dropped as a whole, marked with its size. A guarded text that does not fit under this cap is never dropped silently: the record is withheld as `scan_failed`. Inputs are bounded by `maxRequestBody` and child output by `maxOutput`, so this is reached only by many steps.
- The queue holds at most 64 records and 32 MiB of uncut values. A full queue drops the new record; it never blocks. The writer logs the number of dropped records, at most once a minute and at shutdown.
- A segment ends at `max_mb / 10` (at least 1 MiB) or when the UTC day changes.
- At daemon start, at reload and at each new segment, segments older than `keep_days` are removed, then the oldest until the directory is within `max_mb`. Only files with the segment name pattern are touched. This runs also with collection off, so old data still expires. A daemon that is not running removes nothing until its next start.
- Deleting by hand (`rm -r` of the directory) is always safe.

### Visibility and use

- The daemon logs one line at start and reload while collection is on, naming the directory. `/v1/status` does not change; `config show` shows the switch.
- `aidevassist cli debug [--dir <dir>] [--format json|table]`, no daemon needed, like `cli measure`. It prints one small summary: calls per tool, error codes, refusals before the daemon, p50 and p95 latency, the most frequent error messages, and the counts of withheld and truncated records. Unreadable lines are counted and skipped.
- The format is documented in `docs/daemon.md`, so scripts and `explore-training` can read the files directly. The docs show one example for a single session, such as `jq -c 'select(.session == "<id>")' ~/.local/state/aidevassist/debug/*.jsonl`.

### Documentation

`docs/daemon.md` gets a section for the option, and these statements are restated as "unless `debug.collect` is on, then see that section": the explore journal holds no task or query text; gate, rank, judge, size and `/v1/decide` write nothing; triage writes nothing; the hand-back memory stores no task text (it still does not; the recorder does). `docs/advise.md` gets the same note for the advise journal, and `docs/explore.md` for its statement on the explore journal, with `cli debug` and the new endpoint in its tables. Statements that stay true in both states and are said so: audit lines and daemon log messages never hold payload text; nothing leaves the machine that did not before; out files are unchanged.

With the option off the daemon writes, sends and logs what it did before, and the wrapper sends no extra request. The only addition is the removal of expired segments.

## Error handling

- No recorder failure changes a call's status, body or error. Failures (disk full, permissions, marshal, prune) are logged without record content.
- The writer goroutine recovers from panics and goes on. Capture code holds no lock across I/O.
- Every return of `Serve` (shutdown, idle exit, failed drain, failed serving): `Close`, after `srv.Shutdown` where that runs, flushes with a limit of 2 s (within `TimeoutStopSec=40` and a drain of at most 35 s); what is left, a running scan included, is dropped and counted in a log line. An unscanned record is never written.
- A canceled call is recorded with the status the handler wrote.

## Tests

Write them first (AGENTS.md).

- `config`: defaults and bounds; a project file with any `debug.*` key is rejected.
- `record`: modes 0700 and 0600; segment change and both retention rules with an injected clock; foreign files untouched; full queue drops without blocking; a slow or failing scan and an unwritable directory never block submission; secret, marker and scan failure withhold content but keep metadata; **a secret lying across the 64 KiB and across the 1 MiB cut withholds the record**; the scan receives uncut values and guarded texts, and guarded texts are not written; a guarded text over the 16 MiB per-call cap withholds the record as `scan_failed`; oversized values become markers; `Close` flushes queued records, and with a scan that hangs returns within its limit, writes nothing unscanned and logs the drop count; `Step` without a call; concurrent steps under `-race`; `Summarize` from a fixture.
- `egress`: `Gate.Scan` blocks on the `gitleaks:allow` marker and on a finding, fails closed when gitleaks fails or is missing, passes clean text, and writes no audit line in any case.
- `daemon`: off leaves no `debug` directory and responses are byte-equal; on records explore, a delegate call, a loop call with an out file, advise with a diff, a `bad_request`, a `scope` refusal, a `config` refusal and a protocol `409` with its request body; an oversized body gets the same answer as with the option off; each step kind appears; session id and pid grouping; reload switches both ways; `/v1/debug/rejected` on and off.
- `front`: a schema violation and an unknown tool are reported once when the switch is on and not at all when off; a daemon error is not reported; oversized arguments are sent as a marker with `Truncated`; a failing report leaves the tool result unchanged.
- `cmd/aidevassist`: one `/v1/config` call gives both switches; `cli debug` in both formats; `cli` with a bad input contacts no daemon.
- Live test for the PR: foreground daemon with a scratch `XDG_CONFIG_HOME` and `XDG_STATE_HOME`, `debug.collect = true`, a real stdio MCP session with a good call, a call with a misspelt field and a gate call, a text holding a test secret; then `cli debug`. Repeat with the option off and check that no directory appears.

## Acceptance criteria

1. With the default configuration no file appears under `debug/`, and the wrapper sends nothing for a refused call.
2. A project file with `debug.collect = true` makes calls in that repository answer `config`, and nothing is recorded because of it.
3. With the option on, each `POST` call except those of `/v1/debug/rejected` gives one record with session, tool, status, code, duration, request and response, a `409` included.
4. A misspelt argument to an MCP tool gives one record with `rejected: true`.
5. A record that holds a detectable secret, also one lying across a cut made by the recorder or across the cut of the advise diff, has `withheld: "secret"`, and no part of the secret is in any file under `debug/`. Short excerpts cut elsewhere (see Risks) are not covered.
6. With gitleaks missing or the directory unwritable, calls answer as before.
7. Files are 0600, the directory 0700, and the total stays within `debug.max_mb` plus one segment.
8. `cli debug` shows the calls per tool, the error codes and the refusal of the live test.
9. `go vet`, `go test -race` (in CI, if not available locally) and `golangci-lint run` pass.

## Risks

- **Sensitive content at rest.** Records hold task texts, diffs, file digests, quoted code and C2 content. The secret scan finds secrets, not confidential text. C3 protection of model output is best effort, as `docs/daemon.md` says for children. The docs say so, and say not to share the files unreviewed or feed them to a remote model without review.
- **Short excerpts cut elsewhere** (the end of a child's stderr in an error, the endpoint's reason in a decision error, the file digests of the planner, cut at `maxSummary` in `internal/plan/repomap.go`) are scanned only as cut.
- **CPU load** of one gitleaks run per record on a small machine, more for large records; overflow drops records instead of slowing calls.
- **Over-withholding:** work on code that contains the `gitleaks:allow` marker or test keys loses content.
- **A binary without the new keys** refuses a daemon configuration that holds them, like any unknown key; the installer offers to remove them.

## Decisions

- A record holds full inputs, outputs and model calls, secret-scanned; the content is withheld on a finding or a failed scan.
- Repository content that is part of those (diffs, file digests, quotes) is recorded.
- Keys are `Strict`; the option is global, not per repository or session.
- Internal model calls are recorded, not only the tool boundary: they are the prompts that get tuned.
- Secret findings withhold the whole record content rather than redacting spans: simple and fails closed.
- Retention defaults are 30 days and 100 MB.
- No `cli debug clear` and no session filter; `rm`, `jq` and `grep` do that. No status field.
- Records are not encrypted: same protection as the other state files.
- The protocol number stays: the endpoint is an addition.
