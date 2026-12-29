# Spec: call graph without CBM

As of: 2026-12-29 · Status: step 4a built, its two acceptance points failed, step 4b not started · Kind: internal (`services/aidevassist/internal/graph`) · Steps 4a and 4b of [external-programs.md](../external-programs.md) · Needs: [shell-index](shell-index.md)

Answers `callers`, `callees` and `impact` by walking the call hierarchy of the language servers, breadth first. There is no index, so nothing is built before the first answer and nothing goes stale.

The walk exists as a package with its tests, and no lens uses it. It is slower than CBM at the 95th percentile of the first answer ([measurements](#measurements)). By the rule of [step 4a](#step-4a-build-and-compare) CBM stays and step 4b does not start. What the owner can decide is in [handover.md](../handover.md#replacing-external-programs).

## Why this can replace CBM

- The daemon already runs the servers for the languages it knows, and asks them for the first hop.
- `gopls` resolves types. On `cbm.Service.Trace`, which production code calls only through the interface `lens.Graph`, it finds all 25 callers; CBM finds the 23 in tests and misses both real ones.

## The walk

```go
// Walk follows the calls from the function at start, in the goroutine of its caller and with one question at a time.
func Walk(ctx context.Context, srv Server, start lsp.Position, q Query) (Result, error)

type Server interface {
    Prepare(ctx context.Context, pos lsp.Position) ([]lsp.Call, error)
    Callers(ctx context.Context, of lsp.Call) ([]lsp.Call, error)
    Callees(ctx context.Context, of lsp.Call) ([]lsp.Call, error)
}
```

`*lsp.Client` and `*shell.Handle` are servers. `Query` holds the root, the direction, the depth, the number of requests, and two functions: `Follow` says whether the walk may go on from a file, `Test` names the test files.

1. **Start.** One position. `Prepare` returns the functions that the name there means; all of them are asked. None is the error `no function stands at the start of the walk`. A caller with several starts asks several walks and divides the requests among them.
2. **One request at a time.** `gopls` answers the requests of a connection one after the other, and four at once were not faster for either server. So a walk needs no goroutine, and a question of another session waits behind one short question, not behind a level.
3. **From entry to entry.** A hop does not ask for a position again: it sends the entry of the answer before, with its name, kind, file and place. The daemon reads and opens the file of the start and no other one.
4. **States.** A server that has no document open, or has not loaded, answers with fewer hits and no error. So every entry holds the state of the server that named it: the open document of the start, and how many changes the server had been told. An opened file counts as a change when it differs from what the server was last told of it. When the document was closed, a change was told, the server ended or the workspace does not load any more, the error is `lsp.ErrGone`, and the walk ends; a wait for reported work also ends when the server ends. What the server has not loaded and does not report stays unknown (see "What is lost").
5. **Symbols.** A symbol is known by path, line, column, name and whether it is a script: two methods of one name can stand on one line. It is counted once and keeps its smallest hop. Cycles end by themselves.
6. **Order:** by hop, inside a hop code before tests, then path, line, name and column.

The first row that holds says whether the walk goes on from an entry. Every entry stays among the hits.

| Entry                                                                   | Followed                                                |
| ----------------------------------------------------------------------- | ------------------------------------------------------- |
| outside the root, without a file, or below a directory `node_modules`   | no                                                      |
| kind File, Module, Namespace or Package: a script, a module, a package  | no: nothing calls it                                    |
| kind Variable in a `.go` file: the initializer of a package variable    | no: the server would give all uses of the variable      |
| for callers: a function in a `_test.go` file with the name of a Go test | no: only the test runner calls it; the result counts it |
| `Follow` says no: a C3 file                                             | no: `finishEvidence` drops and counts the hit as today  |
| everything else                                                         | yes                                                     |

The kind of an entry replaces the rule for scripts of the first version of this page: the shell index gives a script the kind File, so that a function with the name of its file on line 1 is no longer taken for it.

| Limit    | Value                    | When it is reached                                                                                      |
| -------- | ------------------------ | ------------------------------------------------------------------------------------------------------- |
| depth    | at most 3                | nothing to report                                                                                       |
| requests | at most 200 per walk     | `Missing` names the hop, the number of symbols that were not asked, and `ErrRequests`                   |
| symbols  | at most 5,000 per walk   | the same with `ErrSymbols`                                                                              |
| names    | 256 bytes                | the rest is cut                                                                                         |
| paths    | 4,096 bytes, as in Linux | the question fails and is counted in `Missing`; for a function at the start it is the error of the walk |
| time     | the context of the walk  | the hits so far, and `Missing` with the error of the context                                            |

A question that fails for another reason does not end the walk: `Missing` counts it and keeps the first error.

## Per language

| Language                                      | `callers`, `callees`   | `impact`               |
| --------------------------------------------- | ---------------------- | ---------------------- |
| Go                                            | `gopls`                | `gopls`                |
| TypeScript and JavaScript                     | TypeScript 7           | TypeScript 7           |
| shell                                         | the shell index        | the shell index        |
| no server for the language, or none available | text search, `partial` | text search, `partial` |

- **Text search** gives mentions with the role `mention` and the gap `no call graph for this file; showing text matches`.
- **A type, a constant or a variable** has no callers. `impact` then takes its references and walks on from the functions around them. That is new; CBM's answer for such symbols differs per language.
- **Calls between languages** are not followed.
- **Callers are uses.** `gopls` names every function that refers to another one, also as a value, and calls through an interface that a type fulfils. A chain through a common method such as `Close` can hold functions that never reach the start.
- The cross-check of the graph with the language server (`confirmedBy`) goes, because there is only one source left.

## Step 4a: build and compare

The package and its tests, not used by any lens. `TestTheWalkAgainstCBM` in `internal/daemon` runs when `AIDEVASSIST_LIVE_CBM` names a binary. It compares both sides on this repository, 40 functions and methods per language in the order of a fixed seed, with `callers` at depth 1, 2 and 3 and `callees` at depth 1, and prints the times, the counts of the hits and every hit that only CBM has.

**Accepted** when all of this holds; the pull request of 4a shows the numbers:

1. Every hit that only CBM has is read. No real call is missing from the walk, except for those named in "What is lost". **Failed.**
2. The walk with a running server is not slower than CBM with a running frontend, at the 95th percentile of the first answer. **Failed.**

A third point, the total of the arm `replay` of [explore-training.md](../explore-training.md) with the walk switched in, is left out: a planned call holds only `outline`, `symbol` and `text` lenses, so none reaches the code graph, and the total cannot change.

If a point fails, CBM stays, 4b is not started, and the result goes into [handover.md](../handover.md).

## Measurements

Milliseconds, 40 symbols per row, on this repository with CBM 0.13.0 and the limit of the lenses. The first answer decides. The repeated answer of CBM comes from the cache of the daemon; the walk has no cache.

| Question             | Walk, first: p50 / p95 / max | CBM, first: p50 / p95 / max | Walk, repeated: p95 | CBM, repeated: p95 | Point 2 |
| -------------------- | ---------------------------- | --------------------------- | ------------------- | ------------------ | ------- |
| Go callers 1         | 171 / 407 / 448              | 69 / 139 / 195              | 9                   | 13                 | missed  |
| Go callers 2         | 198 / 583 / 945              | 87 / 198 / 200              | 284                 | 15                 | missed  |
| Go callers 3         | 291 / 897 / 1868             | 107 / 194 / 201             | 635                 | 12                 | missed  |
| Go callees 1         | 166 / 283 / 293              | 53 / 122 / 198              | 7                   | 12                 | missed  |
| TypeScript callers 1 | 9 / 162 / 163                | 67 / 81 / 98                | 7                   | 12                 | missed  |
| TypeScript callers 2 | 10 / 166 / 220               | 84 / 117 / 123              | 11                  | 12                 | missed  |
| TypeScript callers 3 | 14 / 166 / 169               | 95 / 140 / 162              | 14                  | 13                 | missed  |
| TypeScript callees 1 | 8 / 166 / 169                | 61 / 106 / 191              | 7                   | 12                 | missed  |

No walk was incomplete, and the repeated walks had the hits of the first ones. On a TypeScript server that knows the project the median is far below that of CBM; its 95th percentile is the wait of 150 ms after a file is opened.

Hits, one row for each hit of each symbol:

| Question             | Both | Only CBM | Only the walk, code | Only the walk, tests |
| -------------------- | ---- | -------- | ------------------- | -------------------- |
| Go callers 1         | 79   | 1        | 13                  | 31                   |
| Go callers 2         | 171  | 4        | 34                  | 188                  |
| Go callers 3         | 255  | 17       | 64                  | 519                  |
| Go callees 1         | 48   | 3        | 3                   | 0                    |
| TypeScript callers 1 | 39   | 6        | 6                   | 17                   |
| TypeScript callers 2 | 64   | 10       | 14                  | 26                   |
| TypeScript callers 3 | 78   | 14       | 24                  | 31                   |
| TypeScript callees 1 | 52   | 4        | 1                   | 0                    |

The 59 hits that only CBM has were read one by one:

| What it is                                                                                            | Go  | TypeScript |
| ----------------------------------------------------------------------------------------------------- | --- | ---------- |
| a mix-up of CBM: a local variable, a parameter or a method of the standard library with the same name | 13  | 5          |
| the module, which both name: `arms` with CBM, `arms.ts` with the walk                                 | 0   | 12         |
| a function that is a property of an object: the walk names its file and ends there                    | 0   | 15         |
| a call of a variable that holds a function                                                            | 12  | 2          |

No call that names its function is missing. The last two rows are real relations that the walk shows coarser or not at all, and the first version of "What is lost" did not name them. So point 1 is not met either.

Only symbols that CBM knows were taken: 0 of 50 Go functions and 13 of 63 TypeScript functions that were drawn were unknown to it. Each row had a new language server and a new CBM frontend, both after one question about a symbol outside of the sample.

The seed is fixed, but the sample follows the functions of the repository. A second run, after the last fixes of the review, drew other Go functions and the same TypeScript ones. It missed point 2 in every row too: for Go at the 95th percentile 394, 441, 812 and 286 ms against 142, 188, 194 and 164 ms. The TypeScript hits were the same; the Go hits of that run were not read.

How to measure: the installed service must not use CBM at that time, because CBM allows one daemon per account, and nothing else should run. The test runs `git status` first: with the stale index of a fresh clone each question to CBM took 100 ms more, because the daemon asks git for the state of the tree.

## Step 4b: switch and remove

Not started, because both acceptance points failed.

- `runGraph`, `traceSymbols` and `graphAfterLanguageServer` use the walk. Evidence carries `via: "lsp"` and `hop`. Without a place, up to three candidates of one name are walked and merged, and a gap says how many there were, as today.
- `Missing` becomes the status: a failed question, `lsp.ErrGone` or the end of the time make the answer `partial`; `ErrRequests` and `ErrSymbols` make it `truncated` with `next = "refine"`. The gap names the hop.
- Removed: `internal/backend/cbm` with its fake server; the keys `explore.cbm.*` and `explore.bin.cbm`; `prepareIndex` and the field `index` of the answer; `cbm`, `cbmCache`, `cbmCacheHits` and `cbmCacheMisses` of `/v1/status`; `graphCache` of `cli measure`; the idle condition for frontends; the checks `bin.cbm` and `cbm contract` of `doctor`.
- `GitStamper` moves to `internal/graph` when a cache of answers is wanted. Otherwise it goes too.
- Two open items of [handover.md](../handover.md#open) end with this: the wait of `explore` for the index and the frontend that hangs in a call.
- The MCP description of `explore` and the skills of the plugin are checked for promises about the graph.

## What is lost

- Callers and impact in languages without a server (decision 1 in [external-programs.md](../external-programs.md#decisions-to-confirm)).
- The graph without a toolchain: a Go repository on a machine without `go`, or without network while `go run` asks for `gopls`, gets text matches.
- A cold server costs time that a finished index did not: the first `impact` in a session waits for `gopls` or `tsc`, bounded by `explore.lsp.cold_start_timeout_ms` and the lens timeout.
- Callers in a TypeScript project of which no file is open: the server answers from the projects it has loaded and does not say that others exist. The callers in tests of this repository are such a case, because tsconfig.json only refers to its projects. The `callers` of today's lenses have the same gap, because they ask the same server.
- A Go test that another test hands on, as in `t.Run("x", TestX)`: the callers of test functions are not asked.
- The callers of a method in a `_test.go` file whose name is that of a test, such as `TestX`: the server names a method without its receiver.
- The last line of a symbol: the entry of a server names only its first place, as the answers with depth 1 do today.
- Callers in TypeScript that are properties of an object, such as `oracle: async () => outline(path)`: the server names the file as the caller, so the walk shows the file and ends there. CBM names the property.
- A call of a variable that holds a function, such as `for _, release := range m.release { release() }`: the server knows no caller there. CBM finds some of them, because the variable has the name of the function.

## Tests

- **The walk:** a server in memory with a fixed graph: a chain, cycles, a diamond (smallest hop wins), 1,000 callers, each bound, an error on the second level, a context that ends at each of its looks, a state that is gone.
- **The language server client:** each reason why a state is gone, before and during a question; what a question waits for; the messages of a hop.
- **The shell index:** the walk from `config_check` in `install/install.sh`, counted by hand; every function of the scripts of this repository asked as an entry and at its place.
- **For 4b:** order and evidence limit with tests among the hits; C3 files; `impact` with `base`: a changed function, a changed type, a deleted one, one in a language without a server. The existing tests of `graph.go` and `diff.go` are rewritten against the walk, not deleted.

## Live test

For 4b: a foreground daemon without `codebase-memory-mcp` in its `PATH` and a real stdio MCP session on this repository. `callers` with depth 3 of a Go function, `callers` of a TypeScript function of the plugin, `impact` of `config_check` in `install.sh`, `impact` with `base` on a branch with a change, and `impact` in a Python file, which must answer `partial`. After the idle time no child process is left.
