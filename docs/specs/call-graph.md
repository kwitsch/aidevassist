# Spec: call graph without CBM

As of: 2026-12-27 · Status: planned · Kind: internal (`services/aidevassist/internal/graph`) · Steps 4a and 4b of [external-programs.md](../external-programs.md) · Needs: [shell-index](shell-index.md)

Answers `callers`, `callees` and `impact` by walking the call hierarchy of the language servers, breadth first. There is no index, so nothing is built before the first answer and nothing goes stale.

## Why this can replace CBM

- The daemon already runs the servers for the languages it knows, and asks them for the first hop.
- `gopls` resolves types. On `cbm.Service.Trace`, which production code calls only through the interface `lens.Graph`, it finds all 25 callers; CBM finds the 23 in tests and misses both real ones.
- On 10 other Go functions, direct callers only, both agree. That sample is small, and TypeScript was not compared at all. Hence the acceptance below.

## The walk

```go
// Walk follows the calls from start, breadth first.
func Walk(ctx context.Context, srv Server, start []lsp.Position, dir Direction, lim Limits) (Result, error)
```

1. **Start.** The anchor of the lens gives a position. For `impact` with `base` the changed symbols come from the outline with their positions, so the search by name, container and file (`StrictFile`, `candidates`) goes.
2. **Several symbols of one name.** Without a place, up to three candidates are walked and merged, and a gap says how many there were, as today.
3. **Per level,** up to four requests run at once. A symbol is identified by path, line and name, counted once and keeps its smallest hop. Cycles end by themselves. The shell index names a script as caller, for a call outside of functions: its name is the base name of the file and its line is 0 in the answer of the server, where a function can stand too. A script ends the walk: nothing calls it, and its place must not be asked.
4. **Order:** by hop, inside a hop code before tests, then path and line. CBM left tests out by default; now they are shown, but never displace code at the evidence limit.
5. **Outside the root** nothing is followed: the standard library, module caches and `node_modules` end the walk.
6. **C3:** a hit in such a file is dropped and counted as today, and not followed.

| Limit    | Value                             | When it is reached                                                             |
| -------- | --------------------------------- | ------------------------------------------------------------------------------ |
| depth    | at most 3, as the input allows    | nothing to report                                                              |
| requests | 200 per lens                      | `truncated`, `next = "refine"`, and the gap names the hop that is incomplete   |
| time     | the deadline of the language lens | the hits so far with status `partial`; without any hit the text search answers |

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
- The cross-check of the graph with the language server (`confirmedBy`) goes, because there is only one source left.

## Step 4a: build and compare

The package and its tests, not used by any lens. A test that runs when `AIDEVASSIST_LIVE_CBM` names a binary compares both on real code and prints a table for the pull request:

- at least 50 functions, methods and interface methods, chosen by a fixed seed, about half in Go and half in TypeScript;
- `callers` at depth 1, 2 and 3, `callees` at depth 1;
- first answer and repeated answer, in milliseconds.

**Accepted** when all of this holds; the pull request of 4a shows the numbers:

1. Every hit that only CBM has is read. No real call is missing from the walk, except for those named in "What is lost".
2. The walk with a running server is not slower than CBM with a running frontend, at the 95th percentile.
3. In the arm `replay` of [explore-training.md](../explore-training.md), with the walk switched in locally, the total does not fall.

If a point fails, CBM stays, 4b is not started, and the result goes into [handover.md](../handover.md).

## Step 4b: switch and remove

- `runGraph`, `traceSymbols` and `graphAfterLanguageServer` use the walk. Evidence carries `via: "lsp"` and `hop`.
- Removed: `internal/backend/cbm` with its fake server; the keys `explore.cbm.*` and `explore.bin.cbm`; `prepareIndex` and the field `index` of the answer; `cbm`, `cbmCache`, `cbmCacheHits` and `cbmCacheMisses` of `/v1/status`; `graphCache` of `cli measure`; the idle condition for frontends; the checks `bin.cbm` and `cbm contract` of `doctor`.
- `GitStamper` moves to `internal/graph` when the measurement shows that a cache of answers is worth it. Otherwise it goes too.
- Two open items of [handover.md](../handover.md#open) end with this: the wait of `explore` for the index and the frontend that hangs in a call.
- The MCP description of `explore` and the skills of the plugin are checked for promises about the graph.

## What is lost

- Callers and impact in languages without a server (decision 1 in [external-programs.md](../external-programs.md#decisions-to-confirm)).
- The graph without a toolchain: a Go repository on a machine without `go`, or without network while `go run` asks for `gopls`, gets text matches.
- A cold server costs time that a finished index did not: the first `impact` in a session waits for `gopls` or `tsc`, bounded by `explore.lsp.cold_start_timeout_ms` and the lens timeout.

## Tests

- A fake server with a fixed call graph: a chain, a cycle, a diamond (smallest hop wins), 1,000 callers, an error on the second level, a cancelled context, a slow request.
- Order and evidence limit with tests among the hits; C3 files; calls that leave the root.
- `impact` with `base`: a changed function, a changed type, a deleted one, one in a language without a server.
- The existing tests of `graph.go` and `diff.go` are rewritten against the walk, not deleted.

## Live test

For 4b: a foreground daemon without `codebase-memory-mcp` in its `PATH` and a real stdio MCP session on this repository. `callers` with depth 3 of a Go function, `callers` of a TypeScript function of the plugin, `impact` of `config_check` in `install.sh`, `impact` with `base` on a branch with a change, and `impact` in a Python file, which must answer `partial`. After the idle time no child process is left.
