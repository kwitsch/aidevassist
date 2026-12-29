# Spec: call graph walk, compared with CBM

Built from the accepted design (`design.md` next to this file). It implements step 4a of `docs/external-programs.md`. Go paths without a prefix are relative to `services/aidevassist/`. "CBM" is `codebase-memory-mcp`. "The client" is `lsp.Client`. "The lenses" are the callers of `Definition`, `References`, `Implementation`, `DocumentSymbols`, `Incoming` and `Outgoing` in `internal/lens`.

What stands behind the step: a probe has shown that the walk is slower than CBM. Acceptance point 2 of `docs/specs/call-graph.md` is therefore recorded as failed, CBM stays, and step 4b does not start. The package and the comparison are built all the same.

## Global constraints

- New package: `internal/graph`. It imports the standard library and `internal/backend/lsp`, nothing else, and not `os`.
- No code outside of tests imports `internal/graph`.
- No file of `internal/lens`, `internal/config`, `plugins/` or `install/` changes. `go.mod` and `go.sum` do not change. No configuration key is added or removed.
- `internal/graph` starts no goroutine. A walk has one question under way at a time.
- Questions for calls of one walk: at most `200`, the exported constant `graph.MaxRequests`.
- Symbols of one walk: at most `5000`.
- Name of a hit: at most `256` bytes, cut at the start of a character.
- Depth of a walk: at most `3`.
- Steps of a loop over the entries of an answer between two looks at the context: at most `1024`, in the client and in the walk.
- These values are constants. The bound of symbols is an unexported variable, because tests lower it.
- `settleAfterOpen` stays `150` milliseconds. `ScanWindow` stays `200` milliseconds. `ready` polls every `25` milliseconds.
- Title of a workspace that does not load: `Error loading workspace`, compared for equality.
- A walk makes the daemon read and open the file of its start and no other one.
- An answer of a walk is complete as far as the server has loaded the projects, or `Missing` is not zero, or `Walk` returns an error.
- The lenses send the same messages in the same order as before.
- Environment variable of the comparison: `AIDEVASSIST_LIVE_CBM`, the path of a CBM binary. No other one is read by it.
- The comparison never stops a process that it did not start, and no part of it runs side by side.
- Tests are written before the logic they test. No test compares two measured times; a test may check that a wait took at least a given time, or that a call returned long before a far deadline.
- All text, code and commits are in English.
- One pull request. Step 4b of `docs/external-programs.md` is not implemented; step 5 is on `main` already.
- `docs/build/**` of earlier tasks is not changed.
- The documents of the repository get the numbers of the finished comparison only, none of the probes.

## 1. Files

| File                                   | Change                                                                                                               |
| -------------------------------------- | -------------------------------------------------------------------------------------------------------------------- |
| `internal/graph/graph.go`              | new: section 2 and 4                                                                                                 |
| `internal/graph/follow.go`             | new: section 5                                                                                                       |
| `internal/backend/lsp/language.go`     | the exported symbol kinds                                                                                            |
| `internal/backend/lsp/client.go`       | `Call`, `ErrGone`, `Prepare`, `Callers`, `Callees`, `ready`, `handle`, `sync`, `evict`                               |
| `internal/backend/lsp/watch.go`        | `refresh`, `report`, `closeDoc`                                                                                      |
| `internal/backend/lsp/fakelsp/main.go` | section 8                                                                                                            |
| `internal/backend/shell/answer.go`     | section 6                                                                                                            |
| `internal/backend/cbm/service.go`      | section 7                                                                                                            |
| `internal/daemon/graph_live_test.go`   | new: section 9                                                                                                       |
| `internal/daemon/graph_sample_test.go` | new: the parts of section 9 that need no server (percentile, matching, sample) and their tests                       |
| `.golangci.yml`                        | the rule `wrapper` of `depguard` also denies `internal/graph`: `the session wrapper must not import domain packages` |
| documents                              | section 11                                                                                                           |

## 2. Interfaces

In `internal/graph`:

```go
// Server answers the questions of a walk: *lsp.Client and *shell.Handle.
type Server interface {
	Prepare(ctx context.Context, pos lsp.Position) ([]lsp.Call, error)
	Callers(ctx context.Context, of lsp.Call) ([]lsp.Call, error)
	Callees(ctx context.Context, of lsp.Call) ([]lsp.Call, error)
}

type Direction int

const (
	In  Direction = iota // callers
	Out                  // callees
)

const MaxRequests = 200

type Query struct {
	Root     string // absolute
	Dir      Direction
	Depth    int
	Requests int
	Follow   func(ctx context.Context, rel string) bool // nil: every file may be followed
	Test     func(rel string) bool                      // nil: no file is a test
}

func Walk(ctx context.Context, srv Server, start lsp.Position, q Query) (Result, error)

type Result struct {
	Hits     []Hit
	Requests int
	Tests    int
	Missing  Missing
}

type Hit struct {
	lsp.Call
	Hop int
}

type Missing struct {
	Hop     int
	Unasked int
	Ended   error
	Failed  int
	Failure error
}

var (
	ErrNoFunction = errors.New("no function stands at the start of the walk")
	ErrRequests   = errors.New("the walk used up its requests")
	ErrSymbols    = errors.New("the walk found more than 5000 symbols")
)
```

In `internal/backend/lsp`:

```go
// Symbol kinds of the protocol.
const (
	KindFile      = 1
	KindModule    = 2
	KindNamespace = 3
	KindPackage   = 4
	KindMethod    = 6
	KindFunction  = 12
	KindVariable  = 13
)

// Call is one end of a call relation. It is comparable.
type Call struct {
	Name string
	Path string
	Line int // 0-based, of the name
	Char int // 0-based, of the name, in UTF-16 units
	Kind int
	from state
}

type state struct {
	doc  *doc
	told int64
}

var ErrGone = errors.New("the state that the walk started from is gone")

func (c *Client) Prepare(ctx context.Context, pos Position) ([]Call, error)
func (c *Client) Callers(ctx context.Context, of Call) ([]Call, error)
func (c *Client) Callees(ctx context.Context, of Call) ([]Call, error)
```

In `internal/backend/shell`:

```go
func (h *Handle) Prepare(ctx context.Context, pos lsp.Position) ([]lsp.Call, error)
func (h *Handle) Callers(ctx context.Context, of lsp.Call) ([]lsp.Call, error)
func (h *Handle) Callees(ctx context.Context, of lsp.Call) ([]lsp.Call, error)
```

Every exported name has a comment that says what this page says about it. A compile-time check in a test file of each of the two packages (or of `internal/graph`) shows that `*lsp.Client` and `*shell.Handle` implement `graph.Server`.

## 3. The client

### 3.1 Fields

- `told`, `telling`: `atomic.Int64`. `told` counts changes that the server was told, `telling` the tellings under way.
- `broken map[string]bool`: tokens of a workspace that does not load, guarded by `pmu` like `progress`.
- `doc.closed bool`, guarded by `c.mu`. `evict` and `closeDoc` set it when they delete the document from `docs`.

No lock is held in the waits of `ready`, for `telling` and for an answer. A wait for `c.mu` or `treeMu` behind the notification of another request exists today and stays. The order of nested locks stays `treeMu`, `mu`, `pmu`.

### 3.2 A telling

A telling is

1. `telling` up by one, then `told` up by one;
2. the notifications;
3. under `pmu`: `opened` is set to now;
4. `told` up by one, then `telling` down by one, whatever the result of 2.

| Where                                 | What is one telling                                                                                                                                                                                                                         |
| ------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `report`                              | everything it sends when it has at least one event; the calls of `sync` and `closeDoc` in it are tellings inside of a telling, or none. Step 3 is left out where `report` leaves it out today, because `didChangeWatchedFiles` was not sent |
| `sync`, an open document that changed | the `didChange`. Step 3 is new here. It is left out when the notification was not sent                                                                                                                                                      |
| `sync`, a file that is not open       | the `didOpen`, when the size or the time of the file differs from what the server was last told in `refresh`, when the file changed while it was read, or when the file is not in that list. Step 3 is that of today                        |
| `evict`                               | the `didClose`, when the size or the time of the file on disk differs from that of the document, or the file is gone: the server reads the disk again. Step 3 is left to the `didOpen` behind it                                            |

A server reads a file that is not open once, so an opening can tell it a new text. The `didOpen` of a listed file that did not change and the `didClose` of an unchanged document are no tellings: else a walk would end whenever another session opens a file. Without `Spec.Files` there is no list, nobody knows what the server has read, and every `didOpen` is a telling; the daemon always has a list. The `didOpen` that `Prepare` sends itself comes before it reads `told`, so it does not end its own walk.

### 3.3 `refresh`

`refresh(ctx) error` returns

- nil when nothing had to be listed (`Spec.Files` is nil, or the last look is younger than `ScanWindow`), and when the server knows all changes;
- `the files of the project cannot be listed: <cause>` (`%w`) when the listing failed; it logs as today;
- `the language server was not told of changed files` when `report` says that a notification was not sent.

`locations`, `Incoming` and `Outgoing` ignore the error and go on, as today. `Prepare` returns it.

### 3.4 `handle` and `ready`

`handle` reads `value.title` too. A `begin` with the title `Error loading workspace` puts its token into `broken`, any other `begin` into `progress`. An `end` removes its token from both.

`ready(ctx) error`:

1. reads `opened` once, under `pmu`;
2. when it is not zero, waits until `settleAfterOpen` has passed since it;
3. **always**, also with `opened` zero, waits until `progress` is empty; `broken` is not looked at;
4. sets `opened` to zero only when it still equals the value of step 1, in the same hold of `pmu` in which it saw `progress` empty;
5. returns `ctx.Err()` as soon as the context has ended, in every step and at the end. The caller then sends nothing.

`locations`, `Incoming` and `Outgoing` return this error. For the lenses this means longer waits in rare cases (the server works without an opening, after a `didChange`, beside the opening of another request), and a shorter one only for a workspace that does not load.

### 3.5 `Prepare`

1. `refresh`; an error is the error of `Prepare`.
2. `sync` of `pos.Path`; an error is the error of `Prepare`.
3. Wait until `telling` is zero (poll every 25 ms, with the context). Read `told`.
4. `ready`; an error is the error of `Prepare`.
5. When `telling` is above zero, or `told` differs from the value of step 3: back to step 3.
6. When `broken` is not empty: error `the language server cannot load the workspace`. It does not wait for the end of that report.
7. Take the document of `pos.Path` from `docs`; when it is not open, `ErrGone` with `the file of the start was closed`. The state is this document and the value of step 3.
8. Send `textDocument/prepareCallHierarchy`.
9. Check in this order: the context ended: its error, before any look that waits for `c.mu`. The server ended (`dead`): `ErrGone`. The state no longer holds (3.7): that error. The request failed: its error.
10. More than 100 items are the error `textDocument/prepareCallHierarchy: an answer with <n> entries`. An item that cannot be read, by the rules of step 6 of 3.6, is the error `textDocument/prepareCallHierarchy: an entry of the answer cannot be read`.
11. Return one `Call` per item, all with this state, `Path` from its `uri`, `Line` and `Char` from the start of `selectionRange`. No item: an empty list and no error.

### 3.6 `Callers` and `Callees`

1. The state of the entry holds (3.7). This look sets `doc.used` to now, so that the document is the last one that is closed for room.
2. `ready`; an error is returned.
3. The state of the entry holds, a second time.
4. Send **one** message, `callHierarchy/incomingCalls` or `callHierarchy/outgoingCalls`, with

   ```json
   {"item": {"name": "…", "kind": 12, "uri": "file://…", "range": {"start": P, "end": P}, "selectionRange": {"start": P, "end": P}}}
   ```

   where `P` is `Line` and `Char` of the entry.
5. Check as in step 9 of 3.5.
6. Read the entries (`from` of callers, `to` of callees) with a look at the context every 1,024. When it has ended, the answer is `ctx.Err()` and no entries. All get the state of the entry that was asked. One that cannot be decoded, has no `uri` or has a path above 4,096 bytes makes the whole answer the error `<method>: an entry of the answer cannot be read`.

No `refresh`, no `sync`, no `prepareCallHierarchy`, no `didOpen`.

### 3.7 When a state holds

Checked in this order; the first that does not hold is the error, wrapped as `fmt.Errorf("%w: <reason>", ErrGone)`:

| Condition                                 | Reason                             |
| ----------------------------------------- | ---------------------------------- |
| the server lives (`dead` is false)        | `the language server ended`        |
| the entry has a document in its state     | `the entry comes from no answer`   |
| the document is not marked `closed`       | `the file of the start was closed` |
| `telling` is zero and `told` is unchanged | `files changed`                    |
| `broken` is empty                         | `the workspace does not load`      |

In step 9 of `Prepare` a `broken` that is no longer empty gives the error of its step 6 and not `ErrGone`.

### 3.8 `Incoming` and `Outgoing`

They send what they send today: the raw item of `prepareCallHierarchy` and nothing rebuilt. Only the first item is asked. An entry that cannot be read is skipped as today; one with a path above 4,096 bytes, the longest of Linux, counts as such. New: `Char` and `Kind` are filled, the state stays zero, the loop looks at the context every 1,024 entries and answers `ctx.Err()` without entries when it has ended, and the error of `ready` is returned.

## 4. The walk

1. When the context has ended, `Walk` returns its error. It asks `Prepare(start)`; an error is the error of `Walk`. No entry is `ErrNoFunction`.
2. `Depth` of 0 or less: an empty result, `Missing` zero. Above 3 it counts as 3. `Requests` below 0 counts as 0, above `MaxRequests` as `MaxRequests`. There are no defaults.
3. Level 0 are the entries of `Prepare`. They are always asked, whatever section 5 says, and are no hits.
4. For each level `h` from 0 to `Depth - 1`:
   1. For `h > 0`: pick the hits of hop `h` that are followed (section 5), in their order. Before each `Follow` the context is looked at. An entry of level 0 that turned up as a hit (the same symbol) is not picked again.
   2. Ask the picked symbols one after the other, `Callers` for `In` and `Callees` for `Out`. Before each: the context, then the requests.
   3. Take each answer before the next question.
   4. Sort the new hits.
5. A level without a picked symbol ends the walk.

**Identity.** A symbol is known by path, line, column, name (the cut one) and whether its kind is `lsp.KindFile`, so that two methods of one name on one line are two symbols, and that a script and a function with the name of its file on line 1 are two symbols. A new one becomes a hit with `Hop = h + 1`, a known one is left. `Hit.Call` is the entry as the server named it, except for the cut name.

**Order of the hits.** By hop; inside of a hop those for which `Test(rel)` is false before the others, then path, line, name, column, and a script before a function. Paths outside of the root count as no test.

**Requests** counts the questions `Callers` and `Callees` that were asked, without `Prepare`. A question that ended in `lsp.ErrGone` does not count.

**What ends a walk early.** `Ended` gets the error. `Unasked` is the current symbol, whose answer was not taken to its end, and the picked ones behind it; those counted in `Failed` are not in it. `Hop` is set to `h + 1` when it is zero, so that an earlier failed question keeps its hop:

| Event                                                                       | `Ended`                                                                                                                                  |
| --------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------- |
| the context ends before a question, during one, or while an answer is taken | `ctx.Err()`                                                                                                                              |
| no request is left and a picked symbol is                                   | `ErrRequests`                                                                                                                            |
| a new hit would be the 5,001st; entries of level 0 do not count             | `ErrSymbols`                                                                                                                             |
| the error of a question is `lsp.ErrGone` (`errors.Is`)                      | that error                                                                                                                               |
| the context ends while symbols are picked                                   | `ctx.Err()`; `Unasked` counts the picked ones and, of those not yet judged, the ones that none of the rows 1 to 4 of section 5 holds for |

When several rows of this table hold at one moment, the first one decides. What was taken before, also from the answer under way, stays in `Hits`. While an answer is taken, the context is looked at after every 1,024 entries and not before the first one.

**Any other error of a question** while the context lives: `Failed` up by one, the first one is `Failure`, `Hop` is set to `h + 1` when it is zero, and the walk goes on.

`Hop` is always the first hop that can lack symbols. A symbol behind one without an answer can have a larger hop than its real one.

A panic, for example in `Follow`, is not recovered: it reaches the caller.

## 5. Which entries are followed

`rel` is the path relative to `Query.Root`. The first row that holds decides.

| #   | Entry                                                                                                                               | Followed                         |
| --- | ----------------------------------------------------------------------------------------------------------------------------------- | -------------------------------- |
| 1   | the path is empty, `rel` cannot be formed or is not local (`filepath.IsLocal`), or a directory in `rel` has the name `node_modules` | no                               |
| 2   | kind File, Module, Namespace or Package                                                                                             | no                               |
| 3   | kind Variable, and the path ends in `.go`                                                                                           | no                               |
| 4   | direction `In`, the path ends in `_test.go`, and the name is that of a Go test function                                             | no, and `Result.Tests` up by one |
| 5   | `Follow` is not nil and says no                                                                                                     | no                               |
| 6   | everything else, a kind of 0 included                                                                                               | yes                              |

- An entry that is not followed stays a hit.
- `Tests` counts every hit for which row 4 is the first row that holds, in the levels that are picked, so never in the last hop. When the context ends while a level is picked, the rows 1 to 4 are still applied to the rest of it, and `Tests` counts there too.
- The name of a Go test function is `Test`, `Benchmark`, `Fuzz` or `Example`, alone or followed by a character for which `unicode.IsLower` is false.
- After `Follow` the context is looked at again: when it has ended, the answer of `Follow` counts for nothing and the symbol is `Unasked`.
- `Follow` and `Test` are called in the goroutine of `Walk` only.

## 6. The shell index

- `(*state).call` fills `Char` with the column of the name and `Kind` with `lsp.KindFunction`. A script gets `lsp.KindFile`; its name, its line 0 and `Char` 0 stay.
- `Prepare` returns one entry when a function name stands at `pos`, by the rules of `Incoming` for a position: its definition, or a call, also of a command without a definition. The entry has the name, `pos.Path`, the line and the first column of the name, also when `pos` lies inside the name or in front of it, and `lsp.KindFunction`: the column is part of the identity (section 4), and a walk must know its start again. For a variable and for any other place it returns nothing and no error.
- `Prepare` for a file that is not in the index of the root first asks `(*Handle).one` for it and returns its error as today (a syntax error, unreadable, excluded). Only when that succeeds, the answer is the `*shell.Error` `<rel> is not among the files that git lists`, because the calls in it would be missing in the next hop.
- `Callers` and `Callees` answer as `Incoming` and `Outgoing` do at `of.Path`, `of.Line` and `of.Char`.
- The key `caller` in `Incoming` also tells a script from a function, and in the order of the answer a script comes before a function with the same path, line and name. So both are in an answer when a script calls a function outside of functions and also in a function with the name of the file on line 1. `TestCallersAndCalleesHoldNoEntryTwice` and the plain implementation in `reference_test.go` expect that from now on. The evidence of the lenses does not change: `finishEvidence` shows such a pair once.
- Otherwise `Incoming` and `Outgoing` keep their answers, with the two new fields.

## 7. CBM

`traceResp` reads the field `truncated` of `trace_path`. When it is true in an answer whose rows are used, `Result.Truncated` is true, besides the case of today (more rows than `Limit`). `Hits` stays as it is. `Total` is raised to the number that CBM names in such an answer, `callers_total` or `callees_total`, when that is larger; of several candidates, the largest. The lenses then answer `truncated` with `next = "refine"` without a change of their own.

## 8. `fakelsp`

New keys of the script, described in the comment at the top of the file:

| Key           | Type                                     | Meaning                                                                                                                                                                    |
| ------------- | ---------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `itemResults` | method, then name of the item, to result | the result of a request that has `params.item.name`; it goes before `results`                                                                                              |
| `holds`       | method to a path                         | the answer to a request of this method waits until the file exists (poll every 10 ms). The request is in the log before the wait, and other requests are answered          |
| `progress`    | a path                                   | the server reads the file every 10 ms; each new complete line is the JSON params of a `$/progress` notification, which it sends and then logs with the method `$/progress` |

Every line of the log also gets the field `time`: the microseconds of the Unix time when the message arrived.

A test that needs the client to have seen such a notification waits for its line in the log and then sends one `DocumentSymbols`, which does not wait in `ready`: the client reads messages in order.

## 9. The comparison

`TestTheWalkAgainstCBM` in `internal/daemon/graph_live_test.go`, with the subtests `go` and `typescript`.

- Without the variable it skips with `AIDEVASSIST_LIVE_CBM names no codebase-memory-mcp binary`.
- Root: `gittest.Run(t, ".", "rev-parse", "--show-toplevel")`. Configuration: the defaults with `explore.bin.cbm` set to the binary. Servers and CBM come from `newPool` and `newGraph`.
- It takes the environment that it is given. CBM allows one daemon per account; when the installed service uses it with another cache directory, CBM refuses with `active account daemon uses a different cache directory`. The test then fails with the text of CBM. The comment of the test says that the installed service must have been idle for `explore.cbm.idle_shutdown_ms`.
- The TypeScript server knows the calls in a project only when a file of it is open. So every TypeScript server of the comparison is first asked for the outline of one file of each project that the `tsconfig.json` of this repository refers to.

**Sample**, per language:

1. The tracked files with the language of the subtest (`.go`; `.ts`), without tests (`_test.go`; a name with `.test.` or `.spec.`) and without files below a directory `plugin`.
2. From their outlines the entries whose last name part (behind the last `.`) matches `^[A-Za-z_$][A-Za-z0-9_$]*$`. Go: those of kind Function or Method. TypeScript: those for which `Prepare` at `SelLine` and `SelChar` gives an entry of kind Function or Method with the same last name part; the kind of the outline is not looked at.
3. Sorted by path, line and name, shuffled with `rand.New(rand.NewPCG(7, 7))`.
4. In that order those that CBM knows, until there are 50: `Trace` with `StrictFile`, `Depth` 1, `Inbound`, `Limit` 1. `cbm.ErrNotFound` means unknown and is counted; any other error fails the test.
5. The last 10 of these are for the warm-up, those before, at most 40, are the sample. Fewer than 25 fail the test.

**A question to CBM** is `Trace` with the last name part, `Path`, `StrictFile`, the receiver type or the class around a method as `Container`, the direction, the depth, and `Limit` of `explore.evidence_per_lens` (8). **A question to the walk** is `Walk` with a leased server, `Requests: graph.MaxRequests`, `Follow` nil and `Test` as in step 1.

**Course.** The questions are `callers` with depth 1, 2 and 3 and `callees` with depth 1.

1. One pass that is not measured: all four questions to the walk about the 50 symbols, with a pool of its own. The output says that the disk cache of `gopls` was warm.
2. For each question a group, with a new pool, a new `cbm.Service` and new frontends, which are closed at its end:
   1. acquire the server; `Prepare` of CBM;
   2. the warm-up: the question of the group about the one of the 10 symbols that had the most hits for it in the pass, to both sides. The hits of the walk are kept;
   3. the first answer of both sides for each symbol of the sample, measured. The side that goes first changes from symbol to symbol;
   4. the repeated answer for each symbol, measured, for CBM with the same `Limit`, so that it comes from the cache of the daemon;
   5. the walk of the warm-up once more.
3. The hits of CBM for all questions in a run of its own, with `Limit` 5,000 and `MaxTokens` 20,000.

The time of a walk is that of `Walk`, that of CBM that of `Trace`. The 95th percentile of `n` sorted values is the one at the position `ceil(0.95 n)`, counted from 1; p50 is the one at `ceil(0.5 n)`.

**Hits** are equal when the path relative to the root and the last name part are. Hits of the walk outside of the root are left out of the comparison with CBM.

**Output**, with `t.Log`, as Markdown tables:

1. per group: symbols; p50, p95 and maximum of the first and of the repeated answer of both sides; all requests and the most of one walk; the number of walks that are not complete, with their reasons; `held` or `missed` for "p95 of the first answer of the walk is at most that of CBM";
2. per group: hits of both sides; only of CBM; only of the walk in code; only of the walk in tests; `Tests`; the symbols for which `cbm.Result.Truncated` was true;
3. one line for each hit that only CBM has: language, symbol, direction, depth, path, line, name.

Before them the number of symbols that CBM did not know.

**It fails** when a server or CBM cannot be had, when the sample is too small, and when two complete walks (`Missing` zero) of the same question have different sets of hits: the first with the last walk of the warm-up, the first with the repeated walk of each symbol. A time, or a hit that only one side has, never fails it.

## 10. Tests

Each line is at least one test. `-race` runs over all of them.

**`internal/graph/graph_test.go`**, with a server in memory that has a fixed graph and records each question:

- a chain; a cycle; a function that calls itself (a hit, asked once); a diamond (smallest hop); no callers; both directions;
- depth 0, 1, 2, 3 and 4; the last hop is not asked;
- no entry at the start; an error of `Prepare`; two entries at the start, both asked;
- two functions on one line; one name in two files; one name on two lines; a script and a function with the same path, line and name in one answer (two hits, and only the function is asked);
- the order of the hits, and that code is asked before tests;
- 1,000 callers; more symbols than requests; `Requests` 0, 201 and negative; a graph twice as large asks no question more;
- the bound of symbols, lowered: reached exactly, and passed in the middle of an answer; an answer of 100,000 entries, all different and all the same;
- names of 256 and 257 bytes, and one that is cut inside of a character;
- a context that ends before the start, between two questions, during `Follow`, during a question, and at each of its looks (the pattern `countdown` in `internal/backend/search/bounds_test.go`): `Hits`, `Unasked`, `Hop` and `Ended` are exact;
- an error on the second hop, as `*lsp.RPCError` and as another one: the walk goes on;
- a failed question on the first level that has several symbols and an early end on a later one: `Hop` is that of the failed question, and `Unasked` does not count what `Failed` counts;
- a context that ends in `Follow` with test functions behind it in the level: `Tests` counts them, `Unasked` does not;
- `lsp.ErrGone` in the middle of a level: no further question, `Requests` without it;
- a panic in `Follow` reaches the caller.

**`internal/graph/follow_test.go`:** each row of section 5. The names `Test`, `TestX`, `Test_x`, `Testx`, `TestMain`, `Benchmark1`, `FuzzÄ`, `ExampleX`, `Examples` in `a_test.go` and in `a.go`, for both directions; a script beside a function with the name of its file on line 1; `init` of kind Variable in a `.go` and in a `.ts` file; a path outside of the root, an empty one, `node_modules/a.ts`, `my_node_modules/a.ts`; a file that `Follow` refuses is never asked and stays a hit.

**`internal/backend/lsp`**, with `fakelsp`:

- `Char` and `Kind` of `Prepare`, `Incoming` and `Callers`; a chain of three hops through `Prepare` and `Callers`, by `itemResults`;
- `Callers` sends one message; behind `Prepare` the log has no `didOpen`, no `prepareCallHierarchy` and no `didChangeWatchedFiles`, also for an entry whose file is missing, a link and a named pipe; the item has the fields of 3.6;
- an entry that cannot be read (no object, no `uri`, a path above 4,096 bytes): an error of `Callers`, skipped by `Incoming`;
- in a test of package `lsp` itself, with an answer of more than 1,024 entries: a context that ends while they are read gives `ctx.Err()` and no entries, for callers of a position and of an entry;
- each reason of 3.7: an entry built by the test; the file of the start closed for room with `MaxOpenDocs` 1, before a question and during one (`holds`; the other request is a `Definition`); that file deleted; a stopped client;
- a change told by another request before a question, during one, and during `prepareCallHierarchy`; the same with a `didChange` by a request about the changed open file;
- a change told while `Prepare` waits in `ready`: it waits again and succeeds;
- in a test of package `lsp` itself, with `telling` raised by the test: `Callers` answers `ErrGone`, `Prepare` waits until it is lowered;
- a listing that fails: an error of `Prepare`, an answer of `Incoming`;
- `ready`, overlapping openings: question 1 opens `a.ts` at 0 ms, question 2 opens `b.ts` at about 100 ms, and question 3, about `b.ts` and with a method of its own, is sent as soon as question 1 has returned. The request of question 3 reaches the log (`time`) at least 150 ms after the moment right before question 2 was sent, which is not later than the `didOpen` of `b.ts`. Only this lower bound is checked. A check of question 2 alone would pass on the code of today;
- `ready`, work reported after a first question had returned and with no file opened since: `References` and `Callers` wait for its end;
- `ready`, a question that tells a change returns at least 150 ms after it was sent: for a file that is not open, with `Spec.Files`; and for an open file, with `Spec.Files` nil, so that `sync` alone tells it (with `Files`, `report` sets `opened` today already);
- `ready`, a context that ends in the wait: `Callers`, `Incoming` and `References` return its error, and the log has no request of theirs;
- a workspace that does not load: after `begin` with the title `References` is answered without a wait, `Prepare` returns its error and `Callers` `ErrGone`, all with a far deadline; after `end` all are answered.

These existing tests stay and pass: `TestRequestsWaitForTheServerToFinishLoadingAfterAFreshOpen`, `TestWaitingForLoadingEndsWithTheContext` (its comment that the request still goes out is corrected), `TestChangedFilesAreReportedOnceBeforeARequest`, `TestUnchangedDocumentIsOpenedOnceChangedOneIsSynced`, `TestAFailingFileListKeepsTheRequestAlive`, `TestCallHierarchy`, `TestNoCallHierarchyItemMeansNoCalls`.

**`internal/backend/shell`:**

- kind and column of callers and callees: a function, a script, and a script with a function of its name on line 1 that both call: two entries, the script first;
- `Prepare` at a definition, a call, a command without a definition, a variable and an empty place;
- for every function of the scripts of this repository: `Callers` and `Callees` of its entry equal `Incoming` and `Outgoing` at its place;
- a start in a file that is not listed is the error of section 6, and so is a walk with depth 2 from it; a start in a listed script with a syntax error is `shell syntax error in <rel>`;
- a walk with depth 3 from `config_check` in `install/install.sh` through `graph.Walk`: the hits are the functions and scripts counted by hand in the file, and the files are listed once.

**`internal/backend/cbm/service_test.go`:** an answer with `"truncated": true` and fewer rows than `Limit` sets `Result.Truncated`, for a name that is known at once and for one of several candidates; without the field it stays false.

**`internal/daemon/graph_live_test.go`**, without the environment: the percentile for 1, 20, 25 and 40 values; the matching of hits; the choice of the sample with an outline that calls a function a Variable and one that is no function; the order of the draw is the same twice.

## 11. Documents

| File                        | Change                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                            |
| --------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `docs/specs/call-graph.md`  | Status: 4a built, acceptance point 2 failed, 4b not started. The signature and the rules of this page: one start, one request at a time, entries with states, kinds instead of the rule for scripts, C3 hits stay for `finishEvidence`. "What is lost": tests that another test hands on (`t.Run("x", TestX)`), methods named like tests, the last line of a symbol, and callers in a TypeScript project of which no file is open, which the lenses of today lack too, because they ask the same server. Point 3 is left out, because planned calls hold only outline, symbol and text lenses. The table of times |
| `docs/external-programs.md` | the state of the steps 4a and 4b, one row in the measurements. CBM stays among the programs that the daemon starts                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                |
| `docs/handover.md`          | row 4a: done, with the result. Row 4b: not started, because point 2 failed. What the owner can decide, without a recommendation: to change the time rule, or a cache of answers in front of the walk, which changes repeated answers only. The two items under "Open" that end with 4b stay                                                                                                                                                                                                                                                                                                                       |
| `docs/explore.md`           | package table: `internal/graph`, may import `backend/lsp`, used by no lens; the rule of the wrapper; the row "steps 4a, 4b"; §8.1 "Tools used": a cut answer is `truncated`; §8.2 "Readiness": every question waits for reported work, 150 ms after an opening or a told change, and not for a workspace that does not load; the row "Adapter" of the tests: `AIDEVASSIST_LIVE_CBM`                                                                                                                                                                                                                               |

## 12. Live test

1. The comparison, as in criterion 7. It stands for the live test of the walk, because no lens uses it.
2. A foreground daemon of this branch with a scratch configuration, and the installed release: `callers` and `callees` with depth 1 of a Go function, a TypeScript function and a shell function of this repository give the same places.
3. In a scratch Go module, with the same daemon: a `references` lens, then a syntax error in `go.mod`, then the lens twice more. Both come back long before the timeout of the lens, as with the installed release. After the repair the lens answers as at first.

The pull request says what was run and what it showed.

## 13. Acceptance criteria

The `git` commands run at the root of the repository, after the commit.

1. In `services/aidevassist`: `go vet ./...`, `go test -race ./...` and `golangci-lint run` pass.
2. `git diff --stat origin/main -- services/aidevassist/internal/lens services/aidevassist/internal/config services/aidevassist/go.mod services/aidevassist/go.sum plugins install` prints nothing.
3. In `services/aidevassist`: `go list -f '{{join .Imports "\n"}}' ./internal/graph` names of this module only `internal/backend/lsp`, and not `os`.
4. `git grep -nE '^\s+go |go func|wg\.Go' -- services/aidevassist/internal/graph ':!*_test.go'` prints nothing.
5. `git grep -ln 'internal/graph"' -- services` names only files that end in `_test.go`.
6. In `services/aidevassist`: `env -u AIDEVASSIST_LIVE_CBM go test -count=1 -v ./internal/daemon -run TestTheWalkAgainstCBM` skips and names the variable.
7. With `AIDEVASSIST_LIVE_CBM` set to `codebase-memory-mcp` 0.13.0, `go test -count=1 -timeout 30m -v ./internal/daemon -run TestTheWalkAgainstCBM` passes and prints the three tables with 40 symbols per language. With `TestTheWalkAgainstCBM/go` or `/typescript` it does so for one language. A second run draws the same symbols.
8. The pull request holds the tables, a verdict for every line of the third one (a real call or not), "acceptance point 2 failed" with the numbers, and why point 3 is left out.
9. `docs/specs/call-graph.md` and `docs/handover.md` say that CBM stays, that 4b has not started, and what the owner can decide.
10. `git grep -n '"truncated"' -- services/aidevassist/internal/backend/cbm/service.go` has a match.
