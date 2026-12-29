# Design: call graph walk, compared with CBM

Step 4a of `docs/external-programs.md`, from `docs/specs/call-graph.md` ("the spec" below). Go paths without a prefix are relative to `services/aidevassist/`. What is said about `gopls` was read in the source of v0.25.0, the version that `explore.lsp.go.package` pins.

Two throwaway probes ran on this repository on 2026-12-29. Probe 1 was a naive walk over 30 Go and 30 TypeScript symbols. Probe 2 was nearly the walk of this design, over 40 functions per language and with the limits that the lenses use; it had two requests at once and repeated each question directly after its first answer.

## Result so far

**Acceptance point 2 of the spec is missed.** The walk with a running server is slower than CBM with a running frontend, at the 95th percentile of the first answer. Milliseconds of probe 2, where p95 is the 39th of the 40 values:

| Question             | Walk, first p50 / p95 | CBM, first p50 / p95 | Walk, repeated p95 | Point 2 |
| -------------------- | --------------------- | -------------------- | ------------------ | ------- |
| Go callers 1         | 223 / 459             | 65 / 183             | 37                 | missed  |
| Go callers 2         | 234 / 578             | 85 / 180             | 276                | missed  |
| Go callers 3         | 307 / 1323            | 101 / 190            | 760                | missed  |
| Go callees 1         | 193 / 283             | 63 / 177             | 17                 | missed  |
| TypeScript callers 1 | 12 / 170              | 68 / 93              | 15                 | missed  |
| TypeScript callers 2 | 19 / 185              | 85 / 125             | 23                 | missed  |
| TypeScript callers 3 | 21 / 175              | 100 / 165            | 24                 | missed  |
| TypeScript callees 1 | 11 / 175              | 61 / 194             | 11                 | held    |

- [The comparison](#the-comparison) takes the 38th value. By that the walk has 438, 520, 926 and 275 for Go and 169, 171, 170 and 171 for TypeScript. CBM's 38th values are not known but at most the ones above, so every "missed" stays; only the "held" is open until the finished test.
- For Go, at depth 2 and 3 even the repeated walk is slower than the first answer of CBM.
- For TypeScript the median is far lower than that of CBM. The p95 for callers is the wait of 150 ms after a file is opened (`settleAfterOpen`).
- Without that wait the p95 of Go is 286, 378, 966 and 107: callers still miss at every depth. The number of hits was the same in all 160 walks, but the server had loaded before, so this does not show that the wait can go.
- A repeated answer of CBM takes 13 ms, because it comes from the cache of `cbm.Service` in the daemon. A walk without a cache cannot win that comparison. The first answer decides.

What follows, by the rule of the spec: **CBM stays, and step 4b does not start.** Step 4a is built all the same: its purpose is the comparison, and the package is what a later decision of the owner needs. The pull request and the documents of the repository get the numbers of the finished test only. They are not expected to turn a result that Go misses by a factor of 1.5 to 5.

Two decisions are open to the owner afterwards, and `docs/handover.md` names them without a recommendation: to change the time rule of the spec, or to ask for a cache of answers in front of the walk. The cache would change repeated answers only, not the first one.

## Goal

- A small package `internal/graph` that follows callers or callees breadth first over a language server or the shell index. No lens uses it.
- An answer that is complete as far as the server has loaded the projects, or says what is missing: the hop, the number of symbols, the reason. No server that is still loading, or that changed in between, can make it incomplete in silence.
- A comparison with CBM on this repository, run only when `AIDEVASSIST_LIVE_CBM` names a binary, that prints the tables for the acceptance numbers.

## Non-goals

- Step 4b: any change of a lens, of the routing, of `/v1/status`, of a configuration key, or the removal of CBM.
- A cache of answers.
- What only 4b would use: several starts in one walk, entries made from an outline, requests at once.
- Calls between languages, and languages without a server.
- A change of the 150 ms of `settleAfterOpen` or of the messages that the lenses send today. What `ready` waits for does change, [see below](#a-changed-ready).

## Where the code or the measurements contradict the spec

| #   | Spec                                                            | Found                                                                                                                                                                                                                                                                                                                                               | Consequence                                                                                                                                                                                       |
| --- | --------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 1   | the walk with a running server is not slower than CBM (point 2) | it is, see above                                                                                                                                                                                                                                                                                                                                    | CBM stays, 4b does not start                                                                                                                                                                      |
| 2   | per level, up to four requests run at once                      | 1, 2 and 4 at once, for `gopls` 8 too, take the same time: 10.4 to 11.7 s for 40 Go walks, 2.7 s for 40 TypeScript walks. `gopls` answers the requests of a connection one after the other (`jsonrpc2.AsyncHandler`)                                                                                                                                | **changed:** one request at a time. The walk needs no goroutine                                                                                                                                   |
| 3   | a hop is a call of `Incoming(pos)`                              | `(*Client).calls` lists the files, reads the file into the daemon, opens it in the server, waits up to 150 ms and asks `prepareCallHierarchy` before it asks for the calls. An entry built from name, kind, file and position gives the same answer without all that: 120 of 120 questions each for Go and TypeScript, with one other document open | only the start is prepared that way. Every hop sends an entry of the answer before                                                                                                                |
| 4   | not mentioned: a server that has not loaded                     | the same question to `gopls` right after its start, with no document open, had **fewer hits in 55 of 120 answers, and no error**                                                                                                                                                                                                                    | see [No answer from half a project](#no-answer-from-half-a-project)                                                                                                                               |
| 5   | `start []lsp.Position`                                          | `traceSymbols` in `internal/lens/diff.go` needs the hits of each symbol apart, and asks one symbol after the other today                                                                                                                                                                                                                            | **changed:** one start per walk. A caller with several asks several walks and divides the requests among them                                                                                     |
| 6   | a position is path and line                                     | probe 1 searched the column of a name in its line, and 7 of 240 rows had an error. By their text (`Opener is not a function`, `walker …`) it found `Open` in `(o *Opener)`                                                                                                                                                                          | `lsp.Call` carries the column that the server names. The daemon reads no file to find it                                                                                                          |
| 7   | a symbol is a function                                          | for a call in a package variable `gopls` names an entry `init` of kind Variable, and as a last resort the package, kind Package. Asked further, the first gives all uses of the variable and the second all importers                                                                                                                               | the kind of an entry decides whether the walk goes on                                                                                                                                             |
| 8   | a script is the entry with line 0 and the base name of its file | `(*state).call` of the shell index knows whether it names a function                                                                                                                                                                                                                                                                                | a script has the kind File. A function with the name of its file on line 1 is no longer taken for it                                                                                              |
| 9   | no real call is missing (point 1)                               | many callers in Go are tests. In probe 1 the questions for their callers were most of the slowest walk (129 requests). Nobody calls them, except a test that hands one on (`t.Run("x", TestX)`)                                                                                                                                                     | **changed:** the callers of `Test…`, `Benchmark…`, `Fuzz…` and `Example…` in `_test.go` files are not asked. The tests are shown, and the result counts them. "What is lost" of the spec names it |
| 10  | a C3 hit is dropped and counted as today                        | `finishEvidence` does that, with the pattern in the gap                                                                                                                                                                                                                                                                                             | the walk does not follow such a hit and leaves it among the hits                                                                                                                                  |
| 11  | first and repeated answer, in milliseconds                      | the lenses ask CBM with `explore.evidence_per_lens`, 8 by default; each kept row costs a `get_code_snippet`. Probe 1 asked with 5,000 and made CBM slower than it is in use                                                                                                                                                                         | times with the limit of the lenses, hits with a large one                                                                                                                                         |
| 12  | half of the functions in TypeScript                             | the outline of the TypeScript server gives `const f = () => …` as a Variable: of 116 named functions a choice by kind found 7. The call hierarchy gives the same functions as kind Function                                                                                                                                                         | a TypeScript function is what `prepareCallHierarchy` calls one. CBM knows 102 of the 116                                                                                                          |
| 13  | point 3: the arm `replay` does not fall                         | `parse` in `internal/plan/plan.go` keeps only outline, symbol and text. No planned call reaches the code graph                                                                                                                                                                                                                                      | the total cannot change whatever the walk does. The run is left out, and the pull request says why                                                                                                |
| 14  | callers are calls                                               | `IncomingCalls` of `gopls` takes all references of a function, a use as a value too, and calls through an interface that the type fulfils                                                                                                                                                                                                           | kept, as depth 1 answers today. A chain through a common method such as `Close` can hold functions that never reach the start                                                                     |
| 15  | evidence as with CBM                                            | CBM gives the last line of a symbol, the entry of `gopls` only its name                                                                                                                                                                                                                                                                             | hits have no last line, as depth 1 today                                                                                                                                                          |

`docs/specs/call-graph.md` is corrected in these places in the same pull request.

## Approach

### Components

| File                                         | Content                                                                                                                                                                                                         |
| -------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `internal/graph/graph.go` (new)              | `Server`, `Query`, `Result`, `Walk`, the bounds                                                                                                                                                                 |
| `internal/graph/follow.go` (new)             | which entries are followed                                                                                                                                                                                      |
| `internal/backend/lsp/client.go`, `watch.go` | `Call` with column, kind and state; `Prepare`, `Callers`, `Callees`, `ErrGone`; a changed `ready`; `handle` keeps a workspace that does not load apart; `refresh` reports a failure; the counts of changes told |
| `internal/backend/lsp/fakelsp`               | a result by item, an answer that is held back, progress on demand                                                                                                                                               |
| `internal/backend/cbm/service.go`            | `traceResp` reads `truncated`, and `Result.Truncated` is set by it as well                                                                                                                                      |
| `internal/backend/lsp/language.go`           | the symbol kinds that the walk tells apart, exported                                                                                                                                                            |
| `internal/backend/shell/answer.go`           | column and kind of a call; `Prepare`, `Callers`, `Callees`                                                                                                                                                      |
| `internal/daemon/graph_live_test.go` (new)   | the comparison. It lies here because `newPool` and `newGraph` build the servers and CBM as the daemon does                                                                                                      |
| `.golangci.yml`                              | `internal/graph` joins the packages that the wrapper may not import                                                                                                                                             |

`internal/graph` imports `internal/backend/lsp` and the standard library. No file of `internal/lens` changes, no key, no plugin, no dependency.

### Interfaces

```go
// package graph

// Server answers the questions of a walk: *lsp.Client and *shell.Handle.
type Server interface {
	// Prepare returns the functions that the name at pos means, none for any other place.
	Prepare(ctx context.Context, pos lsp.Position) ([]lsp.Call, error)
	// Callers and Callees go on from an entry of an earlier answer of the same server. They open no
	// document. The error is lsp.ErrGone when the state that the entry comes from is gone.
	Callers(ctx context.Context, of lsp.Call) ([]lsp.Call, error)
	Callees(ctx context.Context, of lsp.Call) ([]lsp.Call, error)
}

type Direction int

const (
	In  Direction = iota // callers
	Out                  // callees
)

const MaxRequests = 200

// Query has no defaults: a Depth of 0 gives no hits, and Requests of 0 ends the walk with ErrRequests.
type Query struct {
	Root     string // absolute; nothing outside of it is followed
	Dir      Direction
	Depth    int // 1 to 3
	Requests int // the most questions for calls, up to MaxRequests
	// Follow says whether the walk may go on from a file, relative to Root; nil: from every one.
	Follow func(ctx context.Context, rel string) bool
	// Test names test files: their hits come after those in code, and they are asked last. nil: none.
	Test func(rel string) bool
}

// Walk follows the calls from start, breadth first, in the goroutine of its caller. The error says that
// there is no start: ErrNoFunction, or that of Prepare. Whatever goes wrong later is in Missing.
func Walk(ctx context.Context, srv Server, start lsp.Position, q Query) (Result, error)

type Result struct {
	Hits     []Hit // each symbol once with its smallest hop: by hop, code before tests, path, line, name
	Requests int
	Tests    int // hits that are Go test functions, whose callers were not asked
	Missing  Missing
}

type Hit struct {
	lsp.Call
	Hop int
}

// Missing says what a walk lacks. Its zero value says that it is complete as far as the server has loaded the projects.
type Missing struct {
	Hop     int   // the first hop that can lack symbols
	Unasked int   // symbols whose calls were not asked for, or whose answer was not taken to its end
	Ended   error // what ended the walk early: the error of the context, lsp.ErrGone, ErrRequests or ErrSymbols
	Failed  int   // symbols whose question failed
	Failure error // the first of these errors
}

// package lsp

type Call struct {
	Name string
	Path string
	Line int
	Char int // of the name, in UTF-16 units
	Kind int // a symbol kind of the protocol
	from state // the state of the server that named it; unexported
}

// ErrGone is wrapped with the reason: the file of the start was closed, files changed, the server ended,
// the workspace does not load any more, or the entry has no state.
var ErrGone = errors.New("the state that the walk started from is gone")
```

- `Prepare` does what `calls` does today for a position: `refresh`, `sync`, `ready`, `prepareCallHierarchy`. `Incoming` and `Outgoing` share that code, send the same messages as today, and fill `Char` and `Kind`. `refresh` returns the error of a failed listing or of a notification that was not sent: `Prepare` fails with it, because the server may not know a new file; the questions of the lenses go on as today.
- `Callers` builds the item of the protocol from the entry: `name`, `kind`, `uri`, and `range` and `selectionRange` both at `Line` and `Char`. It is one message.
- `Call` stays comparable, and an answer that holds an entry which cannot be read is an error of `Callers`.
- In the shell index `Prepare` returns the position itself when a function name stands there, and `Callers` and `Callees` are `Incoming` and `Outgoing` at `Line` and `Char`. A start in a file that git does not list is an error of `Prepare`: `(*Handle).with` adds such a file for one question only, and the next hop would not see its calls. Otherwise a handle has one state of the root for its whole life, so nothing below about states concerns it.

### No answer from half a project

A server that has no document open, or has not finished loading, answers with fewer hits and no error. Every entry therefore carries the state of the server that named it, and `Callers` and `Callees` refuse to answer from another one:

```go
// state is what an entry holds on to: the document that Prepare opened for the walk, and how many changes
// the server had been told by then.
type state struct {
	doc  *doc
	told int64
}
```

1. **`Prepare`** lists the files, opens the file of the start, waits until no telling is under way, reads the count, waits in `ready`, and reads document and count. When a telling is under way or the count moved, it waits again, because the change may have come after `ready` looked. Then it sends, and compares document and count after the answer.
2. **`Callers`** compares document and count with the entry, waits in `ready`, looks at the context, compares both again, sends, and compares both after the answer. A telling under way counts as a difference. The first look counts as a use of the document, so that it is the last one to be closed for room.
3. Both give their state to the entries of the answer. A comparison that does not hold is `ErrGone`, and so is any error of a server that has ended (`dead`). It ends the walk: no later question could be answered.
4. **Two counters**, each an `atomic.Int64`: the count of changes, and the tellings under way. A telling is all that `report` sends, which goes out without `c.mu`, and a `didChange` of `sync`. It raises the second counter, then the count, sends, starts the settle wait, raises the count again and lowers the second counter. So a question sees a telling that lies inside of it, one that overlaps it, and one that it lies inside of. `doc` gets a mark when `evict` or `closeDoc` closes it.

#### A changed `ready`

Today `ready` returns at once when no file was opened just now, whatever the server reports, and a waiter clears `opened` also for a file that another request opened meanwhile: with openings at 0 and 100 ms the second request waited 1 microsecond. And `gopls` holds `didChangeWatchedFiles` back for 50 ms without reporting progress: asked at once it gave 1 caller and no error, 300 ms later 2. The new rules:

- it returns the error of the context when that has ended, and nothing is sent then;
- it waits until 150 ms have passed since the `opened` that it read at its beginning, if there is one, and then, **in every call**, until nothing is in progress;
- it clears `opened` only if it still is the value that it read;
- `opened` is also set after every told change: in `report` as today, and new in `sync` after a `didChange`. The 150 ms cover the 50 ms of `gopls` for every question that comes after the change; one that was under way is caught by the count;
- it does not wait for a workspace that does not load. `gopls` reports that as work with the title `Error loading workspace`, which ends only when the error is repaired. `handle` reads the title at `begin` and keeps such a token apart from `progress` until its `end`. While there is one, `Prepare` fails and `Callers` and `Callees` answer `ErrGone`, both without waiting for it, so that no walk looks complete. The questions of the lenses go to the server and get its error (`no package metadata for file …` after 5 ms), as today; today one can wait for the token until its deadline when it comes early, and that ends too.

**For the lenses of today** this means that `definition`, `references`, `implementations`, `callers` and `callees` wait more often in rare cases: while a server works for a reason other than an opening, after the change of an open file, and beside the opening of another request. They wait less only for a workspace that does not load. With an ended context they get its error without a request, which they had at the next step anyway. `TestRequestsWaitForTheServerToFinishLoadingAfterAFreshOpen` (which also wants no wait for the second question), `TestWaitingForLoadingEndsWithTheContext`, `TestChangedFilesAreReportedOnceBeforeARequest`, `TestUnchangedDocumentIsOpenedOnceChangedOneIsSynced` and `TestAFailingFileListKeepsTheRequestAlive` guard it and check what they check today; only a comment in the second one, that the request still goes out, no longer holds.

| Case                                                                                | What holds                                                                                                                                                                                |
| ----------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| the server was started just now                                                     | no hop can come before the start: entries exist only as answers of `Prepare`, which opens a file and waits. An entry made anywhere else has no state: `ErrGone`                           |
| the document of the start is closed during the walk                                 | another session opened as many files as `explore.lsp.max_open_documents`, or the file was deleted: `ErrGone`. It is not opened again, so the daemon reads no file in the middle of a walk |
| the server ends, or is replaced                                                     | a walk holds the client of its lease, never the new one: `ErrGone`. A leased server is not stopped for room or for being idle                                                             |
| files change on disk, and the server is told                                        | by the next question of any session: `ErrGone`, `files changed`. A position of the entry may be another name now. The next walk works on the new state                                    |
| files change on disk, and nobody asks                                               | the walk does not look at the disk. The server was told nothing, so all hops answer from the state of the start                                                                           |
| the project loads again, for example after a change of `go.mod`                     | the same: the change was told. The next walk waits for the loading                                                                                                                        |
| the files cannot be listed                                                          | `Prepare` fails. Only when the listing failed at the start of the server, and works later, stays what changed in between unknown, as today                                                |
| the context ends in `ready`                                                         | nothing is sent, the error is that of the context, and the symbol counts in `Unasked`                                                                                                     |
| a broken `go.mod`                                                                   | the change was told: `ErrGone`. While `gopls` reports `Error loading workspace`, `Prepare` fails; right after the repair it can fail once more, until the report has ended                |
| the server begins to report its work later than 150 ms after an opening or a change | **not covered** for the question that comes before the report; every later one waits for it. The comparison looks for it                                                                  |

**What no state shows.** The TypeScript server answers from the projects of which a file is or was open, and does not say that others exist. The root `tsconfig.json` of this repository only refers to three projects, so a caller in the tests is missing until one of their files is open. The walk cannot notice it without opening files that are not its start. The `callers` of today's lenses have the same gap, because they ask the same server.

### The walk

1. **Start.** `Prepare` at the position. No entry is `ErrNoFunction`: "nothing stands there" is not "nobody calls it". Several entries, as for a function declared more than once, are all asked for hop 1, and not a second time when they turn up as hits.
2. **A question** at a time: first the symbols of a hop that are followed are picked, with a look at the context before each `Follow`; then they are asked in the order of the hits, so code before tests, with a look at the context and the number of requests before each.
3. **An answer** is taken at once. A symbol is known by path, line, name and whether it is a script (kind File), here and in the shell index; a new one becomes a hit with the current hop, a known one is left. The loop looks at the context every 1,024 entries.
4. **After a hop** its hits are sorted: code before tests, path, line, name.
5. **The end** is the depth, a hop without new symbols to follow, no request left, the bound of symbols, `ErrGone`, or the context. What was found stays. `Unasked` counts the symbols of this hop that would have been followed, with the one that was under way, and `Hop` is the one behind them. A question that ends in `ErrGone` does not count as a request.

Cycles end because their symbols are known. A function that calls itself is a hit, as today. Behind a symbol without an answer another one can be shown at a larger hop than it has; that is part of what `Missing.Hop` says.

**Which entries are followed.** The first row that holds decides. The start is always asked, as today.

| Entry                                                          | Followed | Reason                                                                                                                                                                                   |
| -------------------------------------------------------------- | -------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| outside the root, no file, or below a directory `node_modules` | no       | the spec. It stays a hit                                                                                                                                                                 |
| kind File, Module, Namespace or Package                        | no       | a script, a module or a package: nothing calls it                                                                                                                                        |
| kind Variable in a `.go` file                                  | no       | the initializer of a package variable (row 7)                                                                                                                                            |
| for callers: a Go test function in a `_test.go` file           | no       | row 9, counted in `Tests`                                                                                                                                                                |
| `Follow` says no                                               | no       | C3. It stays a hit                                                                                                                                                                       |
| everything else                                                | yes      | in the call hierarchy TypeScript names `const f = () => …` with kind Function, as probe 2 found; the kind Variable of its outline does not appear there. If it did, it would be followed |

The name of a Go test function is `Test`, `Benchmark`, `Fuzz` or `Example`, alone or followed by a character that is no lower-case letter. `gopls` names a method without its receiver, so a method `TestX` in a test file counts as well.

**Files.** The daemon reads and opens the file of the start, as today, and no other one: no C3 file, no link, not even for a column. Whoever asks keeps C3 files and links out of the start, as `namedSecret` does for a lens. The server process itself reads the project, as `docs/daemon.md` says. The shell index applies its own rules to every file.

**Other sessions.** A walk has one question under way at a time, and the server answers in the order in which questions come. So a single question of another session waits behind one short question per walk, never behind a level, and walks take turns by themselves. Their number is that of the lenses, `explore.limits.lenses_global`. A walk opens one document and pushes none of the others out on its way. No further limit is needed.

### Bounds

| What                    | Bound                                   | Result                                                                       |
| ----------------------- | --------------------------------------- | ---------------------------------------------------------------------------- |
| questions for calls     | `Requests`, at most `MaxRequests` (200) | `Ended` is `ErrRequests`, with 0 at once. The largest walk of probe 2 had 22 |
| symbols of a walk       | 5,000, a constant                       | `Ended` is `ErrSymbols`; what was taken of that answer stays                 |
| one name                | 256 bytes, cut at a character           | two on one line that agree up to there are one                               |
| one message of a server | 64 MiB, `maxMessage`                    | the connection ends, as today: `ErrGone`                                     |
| time                    | the context                             | `Ended` is its error; what was taken of an answer stays                      |
| depth                   | 1 to 3                                  | 0 or less gives no hits, more counts as 3                                    |

- **Loops:** over the entries of an answer, in `lsp.Client` while they are read and in the walk, with a look at the context every 1,024; over the symbols of a hop, with one before each. Sorting is bounded by 5,000 symbols.
- **Memory:** 5,000 symbols with a name of 256 bytes and a path of at most 4 KiB are 22 MB, about 1 MB in practice. Beside them stands one answer, bounded by the message.
- **Goroutines:** none. `(*Conn).Call` returns when the context ends.

## Error handling

| Case                                                  | Result                                                                                                                       |
| ----------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------- |
| the start is no function, or its server fails         | the error of `Walk`. `gopls` says `X is not a function` for a type                                                           |
| the state is gone (`lsp.ErrGone`)                     | `Ended`; this symbol and those behind it are `Unasked`. In `Prepare` it is the error of `Walk`                               |
| any other error of a question while the context lives | `Failed`, the first one in `Failure`; the walk goes on                                                                       |
| the context ends before an answer                     | the symbol and those behind it are `Unasked`                                                                                 |
| the context ends inside `Follow`                      | its answer means nothing: `Unasked`, not C3                                                                                  |
| a slow question                                       | the walk waits until its context ends                                                                                        |
| a panic                                               | reaches the caller. In a lens that is `(*Env).run`, which fails that lens only, because the walk has no goroutine of its own |

## If 4b starts later

The walk replaces `Graph.Trace` without a second design:

| Work of 4b                                      | How                                                                                                                                                                                         |
| ----------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `runGraph`                                      | one walk from the anchor; for up to three candidates of one name one walk each, merged by `mergeHits`                                                                                       |
| `traceSymbols`                                  | one walk per changed symbol in its loop of today, with `Requests` as an equal share of what is left of `MaxRequests`. `changedSymbol` must keep `SelLine` and `SelChar` of the outline      |
| a changed type, constant or variable            | its references; the functions around them are hop 1, and a walk with one hop less starts from each. `Hop` of its hits and of `Missing` counts from that function, so the lens adds 1        |
| C3, order, evidence limit                       | `Follow` asks `Params.classOf`; the hits come in the order of the spec, `finishEvidence` drops and counts. It needs the context of the lens, the walk the shorter one of `runLanguage`      |
| `Missing`                                       | `Failed`, `ErrGone` and the error of the context make the answer `partial`; `ErrRequests` and `ErrSymbols` make it `truncated` with `next = "refine"`. The gap names hop, number and reason |
| text search, removal of CBM, `/v1/status`, keys | as in the spec; nothing of it is prepared here                                                                                                                                              |

## The comparison

`TestTheWalkAgainstCBM` in `internal/daemon/graph_live_test.go` is skipped with `AIDEVASSIST_LIVE_CBM names no codebase-memory-mcp binary`, also in CI. It asks this repository, with the default configuration except for `explore.bin.cbm`. The languages are the subtests `go` and `typescript`, so that one can run alone; nothing in it runs side by side. CBM allows one daemon per account and refuses to start with another cache directory while the installed service uses it. The test takes the environment that it is given, fails with the message of CBM in that case, and never stops a process. Its comment says that the installed service must have been idle (`explore.cbm.idle_shutdown_ms`).

| Term             | Meaning                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                              |
| ---------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| the questions    | `callers` with depth 1, 2 and 3 and `callees` with depth 1, for each language: eight groups                                                                                                                                                                                                                                                                                                                                                                                                                          |
| running          | for each group a new pool and a new `cbm.Service` with new frontends, so that no process remembers another depth. The cache of `gopls` on disk is shared by all processes, so one pass over the sample and the next 10 known symbols behind it in the shuffled order, not measured, comes before the first group, and the output says that this cache was warm. CBM has its index (`Prepare`). Then both sides answer the question of the group about the one of those 10 that had the most hits for it in that pass |
| first answer     | the first question about a symbol in its group. Documents and caches of the symbols before it stay, as in a session                                                                                                                                                                                                                                                                                                                                                                                                  |
| repeated answer  | the same question once more after all symbols of the group. For CBM it comes from the cache of the daemon. Printed, not judged                                                                                                                                                                                                                                                                                                                                                                                       |
| time of the walk | `Walk` with a leased server, the opening of the file and its wait included                                                                                                                                                                                                                                                                                                                                                                                                                                           |
| time of CBM      | `(*cbm.Service).Trace` as `traceSymbols` asks: the stamp included, `Limit` of `explore.evidence_per_lens`, `StrictFile`, the receiver type as `Container`                                                                                                                                                                                                                                                                                                                                                            |
| order            | one question at a time; the side that goes first changes from symbol to symbol                                                                                                                                                                                                                                                                                                                                                                                                                                       |
| 95th percentile  | the smallest value that at least 95 of 100 values do not exceed                                                                                                                                                                                                                                                                                                                                                                                                                                                      |

**Projects.** Every TypeScript server of the comparison is first asked for the outline of one file of each project that the `tsconfig.json` of this repository refers to. Otherwise two walks of one question could differ, because a file of another project was opened in between.

**Sample.** The outlines of the tracked `.go` and `.ts` files, without tests and without generated files below `plugin/`, give the entries whose last name part is an identifier. In Go those of kind Function and Method count, interface methods included. In TypeScript the kind of the outline is **not** looked at: an entry counts when `Prepare` at its position gives an entry of kind Function or Method with the same name. Sorted, shuffled with the fixed seed 7, and drawn until 40 per language are known to CBM. Fewer than 25 in a language fail the test.

**Hits** are compared in a run of their own with `Limit` 5,000 and `MaxTokens` 20,000 for CBM. Two hits are the same when path and last name part agree; the lines differ, because CBM names the start of a declaration. Hits of the walk outside of the root are left out, because CBM does not know them. An answer of `trace_path` that was cut at `max_output_tokens` carries `"truncated": true` (seen with CBM 0.13.0; a whole answer does not have the field), but `traceResp` does not read it, so that a cut answer looks complete, in the lenses too. It reads the field now, and `Result.Truncated` says so; the lenses then answer `truncated` with `next = "refine"` without a change of their own. The comparison looks at `Result.Truncated`. The test prints

1. per group: symbols, p50, p95 and the maximum of the first and the repeated answer of both sides, all requests and the most of one walk, walks that are not complete with the reason, and whether p95 of the first answer holds against CBM;
2. per group: hits of both sides, only of CBM, only of the walk in code and in tests, the test functions that were not asked, and the symbols whose answer of CBM was cut;
3. every hit that only CBM has, with symbol, direction, depth, path, line and name. These are read by hand, and the pull request says for each whether it is a real call.

It fails for what makes the numbers worthless: no server, a small sample, or two complete walks from one symbol with different hits, because then a server had not loaded. That compares the very first walk after the start of a server, the one outside of the sample, with its repetition at the end of the group, and the first with the repeated walk of each symbol. A time or a hit that only CBM has never fails it.

**The acceptance** then reads: (1) no line of the third table is a real call, except for what "What is lost" names; (2) the p95 of the first answer of the walk is at most that of CBM, in each group; (3) is left out by row 13. Point (2) is recorded as failed.

## Documentation

- `docs/specs/call-graph.md`: status "4a built, acceptance point 2 failed, 4b not started"; the corrections above; under "What is lost" the tests that other tests hand on, the missing last line, and the callers in a TypeScript project of which no file is open, which the lenses of today lack too; the table of times.
- `docs/external-programs.md`: the state of the steps 4a and 4b, one row in the measurements. `codebase-memory-mcp` stays among the programs that the daemon starts.
- `docs/handover.md`: row 4a done with the result, row 4b not started because of it, and the two decisions that are open to the owner. The two items under "Open" that would end with 4b stay.
- `docs/explore.md`: `internal/graph` in the package table (may import `backend/lsp`, used by no lens) and in the rule for the wrapper; the row "steps 4a, 4b"; `AIDEVASSIST_LIVE_CBM` in the row "Adapter" of the tests; the rows "Readiness" (what a question waits for) and "Tools used" (a cut answer of CBM is `truncated`).

## Rejected alternatives

| Alternative                                                     | Reason                                                                                                                                |
| --------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------- |
| Not building 4a, because point 2 fails                          | the comparison with real numbers in the repository is the purpose of the step, and the package is the condition of any later decision |
| Judging by the median, by TypeScript alone, or without the wait | the rule of the spec is the p95 with a running server. Changing it is up to the owner                                                 |
| Several requests at once, and places per server for them        | not faster (row 2). With one at a time a walk needs neither workers nor a limit between sessions                                      |
| One walk over several starts with a common budget               | only `impact` with `base` would use it. Walks one after the other with a share of the requests do the same with less code             |
| `Incoming` at each position                                     | reads and opens every file on the way, C3 files and links included, waits after each, and pushes the documents of other sessions out  |
| Opening the file of the start again when it was closed          | the daemon would read a file in the middle of a walk that may have become a link since. The case is rare and named                    |
| Counting only changes of the file of an entry                   | needs a record per file, and hops would answer from different states of the project                                                   |
| Asking test functions last instead of never                     | nearly every walk reaches them with requests left, so they would cost their time all the same                                         |

## Tests

Tests come first. Those of `internal/graph` use a server in memory with a fixed graph that counts questions and what was asked.

- **Graph:** a chain; a cycle; a function that calls itself; a diamond (smallest hop); depth 0 to 4; both directions; no callers; no function at the start; two entries at the start.
- **Identity:** two functions on one line; the same name in two files; one name on two lines.
- **Followed or not:** each row of the table. `Test`, `TestX`, `Test_x`, `Testx`, `TestMain`, `ExampleX` in and outside of `_test.go`, for callers and callees; a script beside a function with the name of its file on line 1; `init` of kind Variable in Go; a path outside the root, an empty one, one with `node_modules` as a part of a name. A C3 file is never asked and stays a hit.
- **Order:** by hop, code before tests, path, line, name.
- **Bounds,** each with its exact `Missing`: 1,000 callers; more symbols than requests (code is asked first); 0 requests and 201; the bound of symbols in the middle of an answer; an answer of 100,000 entries, all different and all the same; names of 256 and 257 bytes and one cut inside of a character. Work is counted: a graph twice as large behind a bound asks no question more.
- **Time:** a context that ends before the start, between two questions, during `Follow`, while a question hangs, and at each of its looks (the `countdown` pattern of the existing tests). The hits so far stay, `Unasked` is exact.
- **Errors:** one on the second hop, as `*lsp.RPCError` and as any other; `lsp.ErrGone` in the middle: no question more, and the refused one is no request; a panic in `Follow` reaches the caller.
- **State, in `lsp.Client` with `fakelsp`,** each row of the table that an error covers: an entry without a state; the document of the start closed for room, with `MaxOpenDocs` 1, before and during a question; the file deleted; a change told by another request before a question, during one, during `prepareCallHierarchy`, and during the wait of `Prepare`, which waits again; a question that lies wholly inside of a telling; the same with a `didChange` of `sync`; a client that was stopped; a listing that fails: an error of `Prepare`, none of `Incoming`. Without any of these a chain of three hops is answered.
- **`ready`:** two overlapping openings, where a third question about the second file, sent when the first one has returned, waits for the opening of that file; work that is reported after the first `ready` has returned, with no file opened since; a question right after a told change of a file that is not open, and of one that is, comes 150 ms after the change at the earliest (a lower bound, as in the existing test); a context that ends in it, for `Callers`, `Incoming` and `References`: the log holds no question; a `begin` with the title `Error loading workspace`: `References` goes through without a wait, `Prepare` and `Callers` fail at once, and after its `end` all work.
- **`cbm.Service`:** an answer with `"truncated": true` sets `Result.Truncated`, at the scripted CBM of `service_test.go`.
- **Messages of `lsp.Client`:** `Callers` sends exactly one; the log holds no `didOpen`, no `prepareCallHierarchy` and no `didChangeWatchedFiles` behind `Prepare`, also for an entry whose file is missing, a link or a named pipe. `Incoming` and `Outgoing` send what they send today. An entry that cannot be read is an error of `Callers`.
- **`shell.Handle`:** kind and column of functions and scripts; `Callers` of an entry equals `Incoming` at its place for every function of this repository; `Prepare` on a variable and on a command without a definition; a walk with depth 2 from a function in an ignored script is an error; a walk with depth 3 from `config_check` in `install/install.sh`, checked against the functions counted by hand, lists the files once.
- **The comparison:** percentile, matching of hits and the choice of the sample have unit tests that run without the environment, the last one with an outline that calls a function a Variable.
- All of it under `-race`. Growth is tested by counting work; times are compared only as the lower bounds of a wait.

**Live test.** No lens uses the walk, so a session cannot show it. The comparison takes its place, with the real `gopls`, the real TypeScript server and the real CBM, started as the daemon starts them. In addition a foreground daemon answers `callers` and `callees` with depth 1 of a Go, a TypeScript and a shell function as the installed release does, because `lsp.Client` and the shell index change below them.

## Acceptance criteria

1. In `services/aidevassist`: `go vet ./...`, `go test -race ./...` and `golangci-lint run` pass.
2. `git diff --stat origin/main -- services/aidevassist/internal/lens services/aidevassist/internal/config services/aidevassist/go.mod plugins install` is empty.
3. `go list -f '{{join .Imports "\n"}}' ./internal/graph` names no package of this module except `internal/backend/lsp`, and not `os`.
4. `git grep -nE '^\s+go |go func|wg\.Go' -- services/aidevassist/internal/graph ':!*_test.go'` has no match.
5. `git grep -n 'internal/graph"' -- services` has matches in tests only.
6. `env -u AIDEVASSIST_LIVE_CBM go test -v ./internal/daemon -run TestTheWalkAgainstCBM` skips and names the variable.
7. With the variable set to `codebase-memory-mcp` 0.13.0, `go test -count=1 -timeout 30m -v ./internal/daemon -run TestTheWalkAgainstCBM` passes and prints the three tables with 40 symbols per language; with `/go` or `/typescript` behind the name it does so for one. A second run draws the same symbols.
8. The pull request holds the tables, a verdict for every hit that only CBM has, "acceptance point 2 failed" with the numbers, and the reason why point 3 is left out.
9. `docs/handover.md` and `docs/specs/call-graph.md` say that CBM stays, that 4b has not started, and what the owner can decide.

## Risks

- **Code that nothing uses.** The package can grow old before the owner decides. It is small, and its tests run in CI. What it changes for the lenses is `ready`.
- **Loading that is reported late,** more than 150 ms after an opening or a change, as on a machine under load. A question before the report can miss hits without an error, today as well. It is narrower now, because every later question sees the report.
- **Longer waits of the lenses.** A server that reports work often, or without end under another title than `Error loading workspace`, holds up questions that passed it before when no file had been opened just now. They end with their deadline and the fallback of today.
- **One edit can count twice:** `sync` tells the change of an open file, and the next `refresh` finds it again. A walk that started in between ends with `files changed` although nothing new happened. That is a false alarm and never a wrong answer.
- **A file that another session opens within 200 ms after it changed** (`ScanWindow`) reaches the server before the change is counted. One hop can then answer from the new text; the next look at the files counts the change.
- **Busy repositories.** When several sessions edit one working tree, a walk can end early with `files changed`. Of the walks of probe 2 the median took 0.3 s in Go, so few should meet it.
- **Common methods.** `Close` or `Error` lead over every interface that has them (row 14).
- **Two modules in one repository:** `gopls` answers for the module of the start. Callers in another one can be missing, as at depth 1 today.
- **One repository** is compared, on one machine.

## Decisions

1. 4a is built, acceptance point 2 is recorded as failed, CBM stays, and 4b does not start. The rule of the spec is not reinterpreted (decided by the caller).
2. The first answer decides, per language and question. The repeated answer of CBM is the cache of the daemon and is printed only.
3. One request at a time, in the goroutine of the caller. No workers, no places, no limit between sessions (row 2).
4. One start per walk; `Requests` lets a caller divide the budget (row 5).
5. The walk goes on from entries, not from positions. It opens the file of the start and no other one (rows 3 and 6).
6. Every entry holds the state it comes from. A closed start file, a change that was told, and an ended server end the walk with `lsp.ErrGone` and never shorten an answer (row 4). `ready` waits for reported work in every call, for the lenses too, but never for a workspace that does not load.
7. The kind of an entry decides where a walk ends; scripts get the kind File (rows 7 and 8).
8. Go test functions are shown and counted, but not asked (row 9).
9. C3 hits and hits outside the root stay among the hits (row 10).
10. 200 requests, 5,000 symbols and 256 bytes per name, each with a result that the caller sees; no defaults in `Query`.
11. A TypeScript function of the sample is what the call hierarchy calls one; no second repository is needed (row 12).
12. Acceptance point 3 is left out (row 13).
13. A cut answer of CBM sets `Result.Truncated`, for the lenses and the comparison (decided by the caller).

## Open questions

None. The four measurements are in the rows 1 to 4 and 12 of the table above.
