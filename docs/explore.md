# Design spec: tool `explore` in the Go daemon `aidevassist`

As of: 2026-12-23 (created 2026-12-17) · Status: implemented, open items below · Phase: spec · Author: Jan (with Claude)

This file lives in the repository as `docs/explore.md`. Each pull request of the explore stack (M0b to M7) updates it: items it implements move from "Open items" into the body and are marked as in the repository.

Short name in other documents: "Explore spec".

This is the English version of `specs/2026-12-17-explore-daemon-go-design.md`. Unlike the German text, its body already includes PR 4 and the session wrapper (M0b). Section numbers match the German version. Everything that is still open is collected in "Open items" directly below; §16 keeps only the points that are closed.

Based on: `specs/2026-12-16-explore-mcp-server-design.md` ("Spec v1"), `specs/2026-12-17-aidevassist-daemon-design.md` ("Daemon spec"), `specs/2026-12-17-repo-grundstruktur-design.md` ("Repo spec"), `research/2026-12-16-code-intelligence-alternativen.md`. These documents are in German.

Relation to other documents:

| Document                                                                                                               | Status                                                                                  |
| ---------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------- |
| Spec v1 §1 goal, §2 non-goals                                                                                          | still apply; the runtime is Go instead of Node.js                                       |
| Spec v1 §5 tool contract, §6 pipeline, §7 routing, §7.1 cross-check, §8 anchor, §10 decision model, §11 concept lenses | unchanged in substance; deviations in §6 and §9 of this spec                            |
| Spec v1 §3, §4, §9, §12–§19                                                                                            | replaced by this spec                                                                   |
| Daemon spec                                                                                                            | start, config classes, project file, trust, `delegate`; it wins on conflict             |
| Repo spec                                                                                                              | repository layout, release, `install.sh`; replaces `versions.lock` and the TS installer |

## Open items

### A. Blocked

Nothing. The MCP Go SDK (`github.com/modelcontextprotocol/go-sdk`) is in `go.mod`; `aidevassist mcp` is in the repository.

### B. Not implemented yet

| Milestone        | Open work                                                                                                                  | Spec section    |
| ---------------- | -------------------------------------------------------------------------------------------------------------------------- | --------------- |
| no milestone yet | hit rate of the graph cache in `/v1/status`; the rg, scope, anchor and repository-state caches; `base` of an `impact` lens | §7.7, §13, §6.3 |

### C. Questions to verify

Numbers are those of §16 in the German version.

| #   | Question                                                                                                                                                                                                                                                                                             | How to settle it                                                                                                                                                                                                                                                                                                                                                                                                                                                                                | Needed before |
| --- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------- |
| 1   | closed by the M3 spike: CBM 0.13.0 takes the project name as a parameter (the root path with `/` turned into `-`); a frontend needs no root derivation. `mcp` stays the default: a first call took 2.3 s through a frontend and 10 s through `cli`, and `cli` answers repeated misses at 1 s a call. | done                                                                                                                                                                                                                                                                                                                                                                                                                                                                                            | M3            |
| 2   | closed: we start `codebase-memory-mcp` ourselves per root (not its `daemon`), so there is no CBM daemon whose lifetime or version barrier matters; update order stays as in Repo spec §7.6                                                                                                           | done                                                                                                                                                                                                                                                                                                                                                                                                                                                                                            | M3            |
| 16  | closed: the d1 wire contract was checked against the real `/v1/systemone` route (llama.cpp router, model `d1-3b` behind the alias `jev-latest`); the first guess (`items`, `scores`) was wrong and is replaced (§8.5)                                                                                | done                                                                                                                                                                                                                                                                                                                                                                                                                                                                                            | M4            |
| 4   | Claude Code: does it answer `roots/list` on stdio servers, and which protocol version does it negotiate?                                                                                                                                                                                             | closed 2026-12-23 with Claude Code 2.1.357: it negotiates `2026-07-28`, where the wrapper does not ask for roots; the project directory comes from `CLAUDE_PROJECT_DIR`                                                                                                                                                                                                                                                                                                                         | –             |
| 5   | Subagents with `isolation: worktree`: do they use the parent session's MCP server with its `CLAUDE_PROJECT_DIR`?                                                                                                                                                                                     | closed 2026-12-23: yes, one server process answers both. The subagent's worktree is accepted as `root`; without `root` it gets the files of the parent session, so the description of `root` tells it to pass its worktree                                                                                                                                                                                                                                                                      | –             |
| 7   | Closed: TypeScript 7 is its own language server (§7.4).                                                                                                                                                                                                                                              | –                                                                                                                                                                                                                                                                                                                                                                                                                                                                                               | –             |
| 8   | RAM with 3 TypeScript servers; `MemoryMax=` in the unit                                                                                                                                                                                                                                              | measured 2026-12-23: about 65 MiB per server on this repository, about 450 MiB on webpack, about 3.5 GiB on VS Code (16,000 files, all live data: a Go memory limit only made it slower). Decided: no `MemoryMax=`: the limit would hit the whole unit; `explore.limits.lsp_instances` and the idle shutdown bound the servers                                                                                                                                                                  | done          |
| 9   | `typescript-go` (native TS port) as an LSP without Node                                                                                                                                                                                                                                              | closed 2026-12-23, switched. Compared through the daemon with `typescript-language-server@6` and TypeScript 5.9: first outline 0.08 s instead of 2.3 s here, 1.2 s instead of 16 s on webpack. Answers were equal apart from import lines on this repository, Express and webpack. On VS Code the old server answered `references` without a result while it was still loading, and took about 30 s per `callers` request; the new one needs 7 to 8 s to load the project and then answers both | done          |
| 15  | Run under a real systemd user manager                                                                                                                                                                                                                                                                | verified 2026-12-23 with the units of the repository: socket activation, ten wrappers at once, reload, `kill -9` during a call, stop without leftover children, idle exit and restart through the socket                                                                                                                                                                                                                                                                                        | done          |

### D. Decisions pending

| #   | Decision                                                                                                                                                                                           | Current state                                                                                        |
| --- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------- |
| 11  | Second d1 client in TypeScript next to the Go client                                                                                                                                               | not needed if the mod and hooks use `/v1/decide`, which is in the repository (Daemon spec §9 item 3) |
| 12  | Mod `reflex` uses `aidevassist cli explore` instead of its own CBM calls                                                                                                                           | open; everything it needs is in the repository                                                       |
| 13  | Relation to repo-explorer-mcp: replace it or take over its core                                                                                                                                    | open since Spec v1                                                                                   |
| 14  | Open items 1, 2, 5–8, 11, 12 of Spec v1 §19                                                                                                                                                        | still apply                                                                                          |
| –   | Stub conventions introduced with PR 4: `root` must be absolute and the top level of a working tree; unknown JSON fields are `bad_request`; `kind = auto` becomes `text` without the decision model | implemented; kept unless Jan objects                                                                 |

## 1. Goal

`explore` is a tool of the Go binary `aidevassist`. The binary has two roles:

- **Daemon** (`aidevassist daemon`, one per user): all logic, upstream connections (CBM, LSP, rg, d1), caches, scheduling, observability.
- **Session wrapper** (`aidevassist mcp`, one process per Claude Code session, MCP over stdio): reports the session's scope and passes tool calls to the daemon. No domain logic.

| Goal                       | Measure                                                               |
| -------------------------- | --------------------------------------------------------------------- |
| Warm state across sessions | LSP cold starts per day; latency of the first lens of a new session   |
| Bounded RAM                | at most one server per language and root, global cap on LSP instances |
| The wrapper stays thin     | no imports from domain packages, start < 50 ms, RSS < 20 MB           |
| Hard scope                 | 0 evidence items outside the session's scope (test)                   |
| Goals of Spec v1 §1        | unchanged                                                             |

## 2. Non-goals

- The non-goals of Spec v1 §2 still apply.
- No network listener. Unix socket only, own user only.
- No multi-user operation, no remote access.
- No persistent cache in v1. A daemon restart means cold.
- Mods and hooks are not ported to Go. `delegate` runs in the same daemon (Daemon spec §6). The license gate is dropped.
- No fallback with domain logic in the wrapper when the daemon is missing.

## 3. Constraints

| Item              | Decision                                                                                                                                                                           | In the repository                 |
| ----------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------- |
| Language          | Go `1.26.0` (`go.mod`), the minimum version of the MCP Go SDK                                                                                                                      | yes                               |
| Build             | `CGO_ENABLED=0`, one static binary; sha256 in `checksums.txt` of the GitHub release (Repo spec §6.2)                                                                               | yes                               |
| Module            | `github.com/kwitsch/aidevassist/services/aidevassist` under `services/aidevassist/`                                                                                                | yes                               |
| Dependencies      | `github.com/BurntSushi/toml` v1.6.0; `github.com/modelcontextprotocol/go-sdk` (and its schema package `github.com/google/jsonschema-go`) for the wrapper and the CBM adapter only  | yes                               |
| Wrapper transport | stdio (`mcp.StdioTransport`)                                                                                                                                                       | yes                               |
| Wrapper ↔ daemon  | HTTP/1.1 + JSON over a unix socket, Go standard library only                                                                                                                       | yes (`internal/rpc`, daemon)      |
| Upstream graph    | `codebase-memory-mcp` (CBM), see §8.1; required tool with an exact pin in `install.sh` (Repo spec §7.6)                                                                            | tool check yes                    |
| Upstream LSP      | the native `tsc --lsp --stdio` of TypeScript 7, `bash-language-server` and `gopls`, as child processes of the daemon; the npm packages are found through `npx` (`explore.bin.npx`) | yes                               |
| Text search       | `rg --json`                                                                                                                                                                        | yes                               |
| Decision model    | `/v1/systemone` (d1), own Go client, target `decide.url`; or a `claude -p` child per decision (`decide.backend = claude_p`)                                                        | key yes, client in, both backends |
| Config            | `~/.config/aidevassist/config.toml`; project overrides per Daemon spec §4                                                                                                          | yes                               |
| Environment       | Linux with systemd, local; `explore` itself uses no network                                                                                                                        | yes                               |

Node.js stays a runtime dependency, but only for third-party processes (`npx`, `bash-language-server`) and the plugin. Our own server code does not run on Node.

## 4. Architecture

```text
Claude Code session A          Claude Code session B          shell / hooks
 └─ aidevassist mcp (stdio)     └─ aidevassist mcp (stdio)     └─ aidevassist cli
        │ scope A                       │ scope B                     │
        └────────────────┬──────────────┴─────────────────────────────┘
                         ▼  HTTP over $XDG_RUNTIME_DIR/aidevassist/daemon.sock
                  aidevassist daemon (one per user, systemd)
                   ├─ config · projcfg · trust   effective config per session
                   ├─ scope     root checked against the session's scope
                   ├─ sched     semaphores, global and per connection
                   ├─ lens · anchor · router · check · filter · budget · concept
                   ├─ backends
                   │   ├─ cbm   MCP client → codebase-memory-mcp (one process per root)
                   │   ├─ lsp   pool: one language server per language and root
                   │   └─ rg    exec → ripgrep
                   ├─ s1        client for /v1/systemone
                   ├─ cache     in memory, keys contain the root
                   └─ obs       single writer of the JSONL log
```

Principles (in addition to Spec v1 §4):

- One binary. Subcommands in the repository: `version`, `daemon`, `config check|set|unset|show`, `trust`, `cli health|explore|measure`, `doctor`. `mcp` is in the repository.
- Wrapper and daemon come from the same binary; the wrapper of a running session can be older after an update (§7.3).
- The daemon enforces the scope; the wrapper does not filter afterwards. It only reports the session's directories.
- The daemon starts with the environment of the systemd unit, never with that of a session.
- The root is part of every cache key and every backend instance. No result moves between roots.

### 4.1 Packages

| Package                                             | Content                                                                                                                           | May import                       | State   |
| --------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------- | -------------------------------- | ------- |
| `cmd/aidevassist`                                   | subcommands, flags                                                                                                                | all                              | present |
| `internal/api`                                      | protocol number, build info, headers, error codes, `Health`, `Status`, `EffectiveConfig`, `Scope`, explore input and output types | –                                | present |
| `internal/config`                                   | schema with a class per key, loading, writing                                                                                     | –                                | present |
| `internal/projcfg`                                  | project file, merge, git lookups (`Git`, `ExecGit` with `Toplevel`, `CommonDir`, `Head`)                                          | `api`, `config`                  | present |
| `internal/trust`                                    | trust store                                                                                                                       | –                                | present |
| `internal/daemon`                                   | listener, lifecycle, HTTP endpoints, scope check, scheduling, journal, language server commands                                   | domain packages                  | present |
| `internal/rpc`                                      | HTTP client for the socket, protocol header, error mapping                                                                        | `api`                            | present |
| `internal/front`                                    | scope of a session, the MCP server and its tool                                                                                   | `rpc`, `api`, MCP SDK            | present |
| `internal/lens`, `anchor`, `plan`                   | the lenses (routing, cross-check, filter, budget, concept), symbol positions, planning of lenses from the task                    | `api`, `backend`                 | present |
| `internal/backend/{cbm,claudep,d1,embed,lsp,rg}`    | adapters: code graph, `claude -p`, decision model, embeddings, language servers, text search                                      | `api`, `proc`, `sched`, `secret` | present |
| `internal/delegate`, `loop`, `egress`, `llm`        | the delegate tools: decisions, generative loop, checks before data leaves, external LLM (Daemon spec §5, §6)                      | domain packages                  | present |
| `internal/doctor`, `obs`, `proc`, `sched`, `secret` | installation checks, JSONL files, child processes, limits, token files                                                            | – (`doctor`: domain packages)    | present |

Lint (`.golangci.yml`, `depguard`), all in the repository:

| Rule                                                                                                                                                                                   |
| -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `internal/front` and `internal/rpc` import no domain package (`daemon`, `backend`, `delegate`, `loop`, `lens`, `anchor`, `plan`, `obs`, `llm`, `egress`, and names reserved for later) |
| `internal/front` and `internal/rpc` do not import `config`, `projcfg`, `trust`: the daemon reads configuration, project files and trust                                                |
| only `internal/loop` imports `internal/llm`                                                                                                                                            |

Note: the git lookups for the scope (`home`, `commonDir`) live in `internal/projcfg`. The scope check uses the same interface `projcfg.Git`; there is no separate package for it.

## 5. Session wrapper (`aidevassist mcp`)

State: in the repository. The plugin registers the MCP entry (`${HOME}/.local/bin/aidevassist mcp`, server name `aidevassist`). Scope detection and the MCP server live in `internal/front`, the client in `internal/rpc`; `aidevassist cli` uses the same client.

| Item               | Decision                                                                                                                                                                                                                                                 | In the repository                                          |
| ------------------ | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------- |
| Start              | by Claude Code as a stdio MCP server from the plugin; `aidevassist mcp [--socket <path>]`                                                                                                                                                                | yes                                                        |
| Project directory  | `CLAUDE_PROJECT_DIR` if absolute, else the working directory                                                                                                                                                                                             | yes (`front.Scope`)                                        |
| Extra directories  | `roots/list` on the first call if the client offers the capability and negotiated a protocol before `2026-07-28`; the answer is kept for the session. Only `file://` roots, cleaned. Errors, a missing capability or the newer protocol era are ignored. | yes                                                        |
| Tool               | `explore`, schema from Go types (`mcp.AddTool`) with explicit enums for `kind` and `status`, `readOnlyHint`, `idempotentHint`; the delegate tools of Daemon spec §6                                                                                      | explore, gate, rank, judge, summarize, draft, run_task yes |
| Tool call          | `POST /v1/explore` with scope and input; the answer goes out 1:1 as `structuredContent`. The SDK validates the input against the schema first, so invalid input never reaches the daemon.                                                                | yes                                                        |
| Header             | every request carries `X-Aidevassist-Protocol` (§7.1)                                                                                                                                                                                                    | yes                                                        |
| Cancellation       | cancelling the MCP request ends the HTTP request; the daemon sees it through the request context                                                                                                                                                         | yes                                                        |
| Daemon not running | connecting to the socket starts it through systemd (§7.2). Socket unreachable: tool error with the hint `systemctl --user status aidevassist.socket`; the session starts anyway, the daemon is contacted per call. No auto-spawn, no local fallback.     | yes                                                        |
| Socket path        | `$XDG_RUNTIME_DIR/aidevassist/daemon.sock`; `AIDEVASSIST_SOCKET` overrides it (tests, containers)                                                                                                                                                        | yes                                                        |
| stdout             | MCP only. Logs go to stderr.                                                                                                                                                                                                                             | yes                                                        |
| Recursion          | `EXPLORE_DEPTH` is read and sent in the scope; an unreadable value counts as nested                                                                                                                                                                      | yes                                                        |

Note on roots: from MCP protocol version `2026-07-28` the standalone `roots/list` request is replaced by multi round-trip. `CLAUDE_PROJECT_DIR` is therefore the primary source and roots are an addition.

### 5.1 CLI (`aidevassist cli`)

In the repository. A thin client like the wrapper.

| Command                                                                    | Behavior                                                                                                   |
| -------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------- |
| `cli health [--socket <path>]`                                             | prints `GET /v1/health` as JSON                                                                            |
| `cli measure [--journal <file>] [--subagent-ms <n>] [--cold-start-ms <n>]` | reads the journal, no daemon; see §13                                                                      |
| `cli explore [--project <dir>] [--input <file>] [--socket <path>]`         | reads the tool input as JSON from stdin (or `--input`), sends it with the scope, prints the output as JSON |
| Scope                                                                      | `--project`, else `CLAUDE_PROJECT_DIR`, else the working directory; client `cli`                           |
| Exit codes                                                                 | 0 success, 1 daemon error or unreachable socket (code and message on stderr), 2 usage                      |

## 6. Scope and tool contract

### 6.1 Scope

```go
// internal/api
type Scope struct {
    ProjectDir string   `json:"projectDir"`          // CLAUDE_PROJECT_DIR or cwd, absolute
    ExtraDirs  []string `json:"extraDirs,omitempty"` // from roots/list, optional
    Depth      int      `json:"depth,omitempty"`     // EXPLORE_DEPTH
    Client     string   `json:"client,omitempty"`    // "mcp" | "cli"
    PID        int      `json:"pid,omitempty"`
}
```

The daemon derives per request (all in the repository):

| Value         | Source                                                                                                         |
| ------------- | -------------------------------------------------------------------------------------------------------------- |
| `home`        | `projcfg.Git.Toplevel`: `git -C <dir> rev-parse --show-toplevel`, then `EvalSymlinks`                          |
| `commonDir`   | `projcfg.Git.CommonDir`: `git -C <dir> rev-parse --path-format=absolute --git-common-dir`, then `EvalSymlinks` |
| allowed roots | `home`, every working tree with the same `commonDir`, every git top level below `ExtraDirs`                    |

- git runs with a fixed environment (`LC_ALL`, `PATH`, `HOME`) and a 5 s timeout; a session's `GIT_DIR` has no effect.
- The binary comes from `explore.bin.git`.
- The session's effective config (daemon config plus the project file from `home`) is built in the same step by `projcfg.Resolve`.

### 6.2 Rules for `root` of the input

In the repository (`internal/daemon/scope.go`).

| Case                                                                                             | Behavior                                                                           |
| ------------------------------------------------------------------------------------------------ | ---------------------------------------------------------------------------------- |
| `root` missing                                                                                   | `root = home`                                                                      |
| `root` is a working tree with the same `commonDir`                                               | allowed (subagents with `isolation: worktree` use the parent session's MCP server) |
| `root` is a git top level below one of `ExtraDirs`                                               | allowed                                                                            |
| any other repository                                                                             | error code `scope`, no backend is touched, entry in the log                        |
| `root` not absolute, not resolvable, no git repository, or not the top level of its working tree | error code `bad_request`                                                           |
| `ProjectDir` not absolute or no git repository                                                   | error code `bad_request`                                                           |
| project file rejected                                                                            | error code `config`, no backend is touched                                         |

Order of checks: project file, root, the call (task, 1 to `explore.max_lenses` lenses), then each lens on its own.

All paths in `at`, `scope` and in every evidence item are checked against `root`. A lens whose `at.path` or `scope` glob leaves the root gets the status `error` (in the repository). Evidence outside `root` is dropped and counted in `gaps` (open, needs backends).

### 6.3 Tool contract

Fields and semantics as in Spec v1 §5.1–§5.3, as Go types in `internal/api` (in the repository):

```go
type ExploreInput struct {
    Root   string  `json:"root,omitempty"`
    Task   string  `json:"task"`
    Lenses []Lens  `json:"lenses,omitempty"`  // at most explore.max_lenses; empty: the daemon plans them (§8.3a)
    Budget *Budget `json:"budget,omitempty"`
}

type Lens struct {
    ID     string   `json:"id"`
    Kind   Kind     `json:"kind"`
    Query  string   `json:"query"`
    Symbol string   `json:"symbol,omitempty"`
    At     *Pos     `json:"at,omitempty"`     // 1-based
    Scope  []string `json:"scope,omitempty"`  // globs relative to root
    Depth  int      `json:"depth,omitempty"`  // max 3; default 1, impact 3
    Base   string   `json:"base,omitempty"`   // not evaluated yet
}
```

| Item                     | Decision                                                                                                                                  | In the repository |
| ------------------------ | ----------------------------------------------------------------------------------------------------------------------------------------- | ----------------- |
| Enums                    | `Kind` and `LensStatus` are string types with explicit enum schemas; `Role` and `Via` are plain strings                                   | yes               |
| Limits                   | `task` 1..4000 bytes, `query` 1..2000, `id` 1..64 and unique, `depth` 0..3, `at.line` ≥ 1, body up to 1 MiB, unknown JSON fields rejected | yes               |
| Invalid lens             | status `error` with the reason in `gaps`; the other lenses are not affected                                                               | yes               |
| Result without a backend | a kind that no available backend answers is `unresolved` with a gap that names the kind; `index.fresh = false` with a reason              | yes               |
| `kind = auto`            | becomes `symbol` when the lens has `symbol`, else `text`                                                                                  | yes               |
| `Budget`                 | clamped to the min/max of the tuning keys (§10), like a value from the project file                                                       | yes               |
| Output                   | `ExploreOutput` as in Spec v1 §5.2, plus `daemon: { version, warm }`. `warm = false` when the call had to cold-start an LSP for `root`.   | yes               |

## 7. Daemon

### 7.1 Internal protocol

HTTP/1.1 over a unix socket, JSON bodies.

| Endpoint                          | Purpose                                                                                                                                                                                                                                                                                                                                                                     | In the repository     |
| --------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------- |
| `GET /v1/health`                  | `{version, build, pid, uptimeS, protocol}`; `build` is the commit                                                                                                                                                                                                                                                                                                           | yes                   |
| `GET /v1/status`                  | health plus `connections`, `configPath`, `configLoadedAt`, `missingKeys`, `trustStore`, LSP instances (language, state, memory of the process group, last use), CBM frontends, size of the graph cache, d1 counters, waiting lenses, running explore calls (`calls`), language server starts since the daemon started (`lspStarts`), memory of the daemon process (`rssKb`) | yes                   |
| `GET /v1/config?projectDir=<abs>` | effective config of a session with the source of every key                                                                                                                                                                                                                                                                                                                  | yes                   |
| `POST /v1/explore`                | body `{scope, input}` → `ExploreOutput`                                                                                                                                                                                                                                                                                                                                     | yes, without backends |
| `POST /v1/shutdown`               | dropped; stop and drain go through the unit's `SIGTERM`                                                                                                                                                                                                                                                                                                                     | –                     |

| Item            | Decision                                                                                                                                |
| --------------- | --------------------------------------------------------------------------------------------------------------------------------------- |
| Socket          | `$XDG_RUNTIME_DIR/aidevassist/daemon.sock`, created by `aidevassist.socket`; directory `0700`, socket `0600`                            |
| Without systemd | `aidevassist daemon --foreground --socket <path>` or `AIDEVASSIST_SOCKET`                                                               |
| Peer check      | `SO_PEERCRED`: the peer's UID must be the daemon's own, otherwise the connection is closed before it reaches the HTTP server            |
| Headers         | `X-Aidevassist-Protocol` (number, `api.Protocol`, currently 1) and `X-Aidevassist-Build` (commit); the daemon sets both on every answer |
| Protocol check  | a request with a different number gets HTTP 409, code `protocol`. A request without the header (curl) is served.                        |
| Request body    | read to its end before work starts, so that net/http notices a client that went away and cancels the request context                    |
| Error shape     | `{"error": {"code", "message"}}` on every answer outside 2xx                                                                            |
| Debug           | `curl --unix-socket "$XDG_RUNTIME_DIR/aidevassist/daemon.sock" http://x/v1/status`                                                      |

Error codes (all in the repository):

| Code          | HTTP | Meaning                                             |
| ------------- | ---- | --------------------------------------------------- |
| `bad_request` | 400  | invalid input, path not absolute, no git repository |
| `scope`       | 403  | `root` outside the session's scope                  |
| `protocol`    | 409  | protocol number differs, restart the session        |
| `config`      | 422  | project file rejected                               |
| `internal`    | 500  | unexpected error                                    |

`internal/rpc` keeps code, status and message in `rpc.Error`. The wrapper turns every error into an MCP tool error; the text is `explore failed (<code>): <message>`.

### 7.2 Start and singleton

Started only by systemd user units with socket activation. Units: `units/aidevassist.socket`, `units/aidevassist.service` (Daemon spec §3). All in the repository.

| Item         | Decision                                                                                                                         |
| ------------ | -------------------------------------------------------------------------------------------------------------------------------- |
| Daemon       | reads the config first (an invalid file stops the start), then takes over fd 3 from `LISTEN_FDS`/`LISTEN_PID`, reports `READY=1` |
| Singleton    | by the unit; in foreground mode `flock` on `<socket>.lock`                                                                       |
| Stale socket | foreground mode only: with the lock held the old socket file is removed                                                          |
| Clients      | only `connect()` to the socket, then requests with the protocol header                                                           |
| Dropped      | auto-spawn, spawn lock, `Setsid`, waiting for the socket                                                                         |

The earlier auto-spawn design is rejected (decision in §17).

### 7.3 Versions

| Case                                  | Behavior                                                                                                                                                                                            |
| ------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Same build                            | continue                                                                                                                                                                                            |
| Different build, same protocol number | continue (a stderr note of the wrapper is not implemented)                                                                                                                                          |
| Different protocol number             | HTTP 409, code `protocol`; error "update in progress, restart the session"                                                                                                                          |
| Update                                | `install.sh` replaces the binary and the units, writes the configuration and then runs `systemctl --user restart aidevassist.service` once if the service is active; drain through `SIGTERM` (§7.5) |

CBM rule: all CBM processes need the same version. Update order per Repo spec §7.6: `systemctl --user stop aidevassist.service`, replace CBM, replace the daemon binary; the socket stays active.

### 7.4 Environment and child processes

| Item               | Decision                                                                                                                                                                                                                                                                                                                                                                                                                         | In the repository |
| ------------------ | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------- |
| Daemon environment | from the unit: `PATH=/usr/local/bin:/usr/bin:/bin`; nothing from a session                                                                                                                                                                                                                                                                                                                                                       | yes               |
| Languages          | the server follows from the extension: `.ts .mts .cts .tsx .js .mjs .cjs .jsx` TypeScript (needs a TypeScript project at the root), `.go` Go (a `go.mod` may lie in any folder), `.sh .bash` shell (no implementations, callers or callees). A server never gets a file of another language. gopls names methods with their receiver, `(*Client).Run`; `symbol = "Run"` finds them                                               |                   |
| Binaries           | keys `explore.bin.{git,rg,cbm,npx,node,claude,gitleaks}`. The default is the bare name, resolved through the unit's `PATH`. `install.sh` writes absolute paths through `config set`: for tools it installed, and for the other tools it finds on its own `PATH`. The daemon prepends the directory of an absolute `explore.bin.node` to the language server's `PATH`, so the `#!/usr/bin/env node` scripts npx starts find node. | keys yes          |
| TypeScript version | `explore.lsp.typescript.package` (default `typescript@7`; needs 7 or newer, older versions have no language server). The `typescript` in the `node_modules` of the root is not used: a repository must not bring the program that reads it                                                                                                                                                                                       | yes               |
| Working directory  | daemon: state directory; child processes: their root                                                                                                                                                                                                                                                                                                                                                                             | children yes      |
| Cleanup            | children in their own process group, started from one OS thread that never exits (`Pdeathsig` fires when the starting thread exits); `shutdown` and `exit`, then `SIGTERM`, after 5 s `SIGKILL` to the group; the daemon closes the pool however it ends; systemd then ends the rest of the cgroup (`TimeoutStopSec=40`)                                                                                                         | yes               |
| Crash of a child   | a dead language server is replaced by the next request; a request that fails meanwhile falls back as in §8.2                                                                                                                                                                                                                                                                                                                     | yes               |

### 7.5 Lifetime

| Event                                                                        | Behavior                                                                                                    | In the repository     |
| ---------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------- | --------------------- |
| Last connection closed                                                       | the daemon keeps running (warm state is the point)                                                          | yes                   |
| No connection for `daemon.idle_exit_ms` (default 30 min, `0` turns it off)   | exit 0; the socket unit stays active and the next connection starts it again                                | yes                   |
| Extra condition for the idle exit: no LSP instance and no CBM frontend alive | the daemon stays while an instance lives                                                                    | yes                   |
| LSP instance unused for `explore.lsp.idle_shutdown_ms` (10 min)              | `shutdown`/`exit` of the instance                                                                           | yes                   |
| `SIGTERM`, `SIGINT`                                                          | `STOPPING=1`, no new requests, drain up to `daemon.drain_timeout_ms` (default 30 s, max 35 s), end children | yes, without children |
| `SIGHUP`                                                                     | reload the config; running requests keep theirs; an invalid file leaves the old one in force                | yes                   |
| Panic in a call                                                              | `recover` per lens, lens `error`, the daemon lives on                                                       | yes                   |

### 7.6 Scheduling

State: in the repository (M4); the shared `claude -p` limit is in §8.4 (M5).

| Resource                         | Limit (default)                                                            |
| -------------------------------- | -------------------------------------------------------------------------- |
| Lenses per call in parallel      | `explore.limits.lenses_per_call` (4)                                       |
| Lenses globally in parallel      | `explore.limits.lenses_global` (8)                                         |
| Calls per connection in parallel | `explore.limits.calls_per_conn` (2)                                        |
| d1 requests globally             | `explore.limits.d1` (8)                                                    |
| rg processes globally            | `explore.limits.rg` (4)                                                    |
| LSP instances globally           | `explore.limits.lsp_instances` (6), the least recently used one is evicted |
| `claude -p` children globally    | `loop.claude_p.max_children` (default 2), shared with `delegate`           |

Implemented in `internal/sched` and `internal/daemon/schedule.go`:

- A connection is one session wrapper (the server tags every request with its `net.Conn`). A call first takes one of the connection's `calls_per_conn` slots, so a third call of one session waits while other sessions are not held up.
- Every lens then takes one of the `lenses_global` slots. Waiting lenses are served round-robin per connection: a session that queued ten lenses does not keep a session with one lens behind all ten.
- The wait comes off the lens timeout and is added to `queueMs` in the journal. A lens that waits for its whole timeout ends as `error` with the gap `gave up waiting for a lens slot`.
- The sizes of the lens and call schedulers are read when the daemon starts; a reload does not resize them (a reload during running calls would otherwise let old and new calls together exceed the limit). The d1 limit follows the configuration of the call.

### 7.7 Caches (in memory)

State: in the repository (M3, M4); the rg, scope, anchor and repository-state caches are open.

| Cache                             | Key                                                           | Invalid on                                                        |
| --------------------------------- | ------------------------------------------------------------- | ----------------------------------------------------------------- |
| Scope resolution                  | `ProjectDir`                                                  | TTL 30 s                                                          |
| Repository state                  | `root` → HEAD + hash of `git status --porcelain=v2`           | TTL 2 s                                                           |
| Backend answers                   | `root`, HEAD, dirty hash, backend, normalized request         | key change, TTL 5 min, LRU                                        |
| Anchors                           | `root`, HEAD, dirty hash, `symbol`, `scope`                   | as above                                                          |
| d1 verdicts                       | hash of `task`, `query`, item text, model id                  | TTL 30 min, at most 2048, LRU; lives as long as the configuration |
| Graph answers and index freshness | root, stamp key, symbol, anchor path, direction, depth, limit | a new stamp (HEAD or file change); at most 256 answers            |
| LSP documents                     | per instance, mtime per file                                  | as Spec v1 §9.2                                                   |

- The dirty hash in the key prevents stale hits with uncommitted changes. Cache hits carry `cached: true` in the log, not in the output.
- The project file is not cached; `projcfg.Resolve` reads it per call (up to 64 KiB).

## 8. Backends

State: rg, LSP, CBM, d1 and concept lenses in the repository.

### 8.1 CBM

In `internal/backend/cbm`. Spec v1 §9.1 was not available; the implemented rules are:

| Item       | Decision                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                 |
| ---------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Transport  | `mcp` (default): the Go SDK's MCP client over a child process (stdio), **one frontend per root**, `cwd = root`, started lazily from the shared spawner (`internal/proc`: own process group, `Pdeathsig`). `cli`: `codebase-memory-mcp cli --quiet <tool> <json>` per call, no state.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                     |
| Project    | CBM's name for a root is the absolute path with `/` turned into `-` (`cbm.ProjectName`); every tool call passes it explicitly                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                            |
| Lifetime   | a frontend with no lease for `explore.cbm.idle_shutdown_ms` is closed; the daemon does not exit while one lives; `Close` ends all of them (the process group gets SIGTERM, then SIGKILL after the grace); a dead frontend is replaced on the next call                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                   |
| Tools used | `index_status`, `index_repository` (`mode: fast`), `trace_path` (`format: json`, `max_output_tokens`), `get_code_snippet` (`max_lines: 1`, for the file and line of a symbol). `auto_index` stays off.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                   |
| Freshness  | a stamp per call: HEAD plus the modified and untracked files (path, mtime) from git, hashed to a key, and the newest change time. The index is stale if its `indexed_at` is older than the newest change, or the project is unknown. With `reindex_on_stale` the index is rebuilt synchronously (once per root and stamp, serialized per root); without it the answer carries the gap "code graph index is stale" (an unknown project is then `ErrNotIndexed`). Every explore call runs this check once at its start, in parallel with the lenses (a lens that needs the graph waits for it, the others do not), bounded by `explore.cbm.index_timeout_ms` (strict, default 120000): the output's `index` says `fresh: true`, or `fresh: false` with the reason (graph binary missing, index stale with reindexing off, timeout, failure); never an error of the call. Outside a git repository the stamp is constant: nothing can say the tree changed. |
| Cache      | in memory, keyed by root, stamp key, symbol, anchor path, direction, depth and limit; at most 256 answers, the oldest goes first; a new stamp makes old entries unreachable; the status shows the count                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                  |
| Names      | `trace_path` takes a name; if it is ambiguous, `at.path` picks the candidates in that file, else the first three candidates are merged (by qualified name, smallest hop) and a gap says so                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                               |
| Locations  | `trace_path` rows carry no file or line; each kept row costs one `get_code_snippet`. Only rows within the evidence limit are looked up; `total` counts all                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                               |
| Errors     | CBM reports tool errors as JSON `{"error": …}` (as an MCP error result, and on stderr in `cli` mode); the adapter passes the payload on and the service maps "project not found" to `ErrNotIndexed` and other "not found" to `ErrNotFound`                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                               |
| Binary     | `explore.bin.cbm`; exactly the version pinned in `install.sh` (verified with 0.13.0)                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                     |

Routing in `internal/lens`:

| Lens                                                                                                                                            | Answered by                                                                                                                                                                                         |
| ----------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `impact`                                                                                                                                        | graph only: inbound `trace_path`, depth from the lens (default 3)                                                                                                                                   |
| `callers`/`callees` with `depth` > 1, or without a usable language server (no TypeScript project, a language without call hierarchy, no server) | graph, hop-ordered; if a language server is usable the first hop is asked there too, and graph hits it finds as well get `confirmedBy: ["lsp"]`; hits only the server found stay, with `via: "lsp"` |
| `callers`/`callees` with `depth` ≤ 1 and a language server                                                                                      | language server; if it fails (initialize error, busy, timeout) the graph answers and the failure stays in the gaps                                                                                  |
| graph failure                                                                                                                                   | `callers`/`callees` fall back to the language server (`partial`); `impact` is `unresolved` for an unknown symbol or an unindexed project and `error` otherwise                                      |

A graph lens needs a symbol name (`symbol`, or a `query` that is one identifier); an anchor given only as a position is not resolved through the graph.

### 8.2 LSP

In `internal/backend/lsp` (client, pool), `internal/anchor` and `internal/lens` (routing). Spec v1 §9.2 was not available; the implemented rules are:

| Item                                          | Decision                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                         |
| --------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Pool                                          | one instance per language and root, at most `explore.limits.lsp_instances`; at the cap the least recently used idle instance is stopped; if all are in use the call falls back (`ErrBusy`)                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                       |
| Client                                        | own JSON-RPC client with `Content-Length` framing (`jsonrpc.go`); typed requests for definition, references, implementation, document symbols and call hierarchy only                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                            |
| Positions                                     | 0-based lines, UTF-16 columns in the protocol; `lsp.UTF16Col` and `lsp.ByteCol` convert; `at.character` is a 1-based byte column                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                 |
| Documents                                     | opened on first use, synchronized by size and mtime (`didChange`, full text), at most `explore.lsp.max_open_documents` open (LRU `didClose`)                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                     |
| Concurrency                                   | sessions on the same root share the instances; one start per language and root at a time                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                         |
| Cold start                                    | runs under `cold_start_timeout_ms`, independent of the caller: if the call times out, the start continues and the next call finds the server ready. The server gets the lens timeout minus a quarter (at most 2 s), so the text search that answers instead still has time.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                      |
| Readiness                                     | the client advertises `window.workDoneProgress`; after a document was opened just now, or files changed, a request waits until the server reports no work in progress                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                            |
| Changed files                                 | servers read a file that is not open once and rely on the client for changes. Before a request (at most every 200 ms) the client compares size and modification time of the files git does not ignore, limited to the language's source and project files, and sends `workspace/didChangeWatchedFiles`; open documents are updated, removed ones closed. `bash-language-server` has no such events, so changed files are opened there. Locations in files that are gone are dropped. Cost: 115 ms on VS Code (16,000 files), 0.5 s on webpack (41,000). Files git ignores are not followed                                                                                                                                                                                                                       |
| TypeScript projects                           | a root counts only with `tsconfig.json`, `jsconfig.json` or `package.json` at its top; otherwise the lens is `unresolved` and no server is started                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                               |
| Anchor                                        | `at` gives the place (with `symbol` or an identifier-like `query`, the column is the name on that line). Otherwise `symbol` (or an identifier `query`) is searched as a whole word with rg; declaration-like hits first; up to 5 candidate files are asked for their outline; the shallowest outline entry with that name gives the position. More than one match: the first, with the gap `ambiguous: ...`. No outline match: the best text hit, with the gap `anchor from text search`.                                                                                                                                                                                                                                                                                                                        |
| `definition`, `references`, `implementations` | role `definition`, `reference`, `implementation`, via `lsp`; references exclude the declaration; paths outside the root are dropped and counted                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                  |
| `outline`                                     | the file from `at.path` or the first plain file name in `scope`; every symbol with `endLine`, role `symbol`, declaration order                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                   |
| `callers`, `callees`                          | depth 1 through call hierarchy, `hop = 1`, `symbol` = the other function; `depth > 1` adds the gap that the code graph is needed                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                 |
| Fallback                                      | no server (another file type, busy, still starting or loading, start error): `definition` and `references` with a name answer with a text search, status `partial`, role `mention`, gap `language server unavailable: ...`; `outline` lists the declaration lines of the file (headings of Markdown, functions of a shell or bats script, the first two levels of YAML, the tables of TOML) with a text search, status `partial`, role `declaration`, no names; other kinds are `error`                                                                                                                                                                                                                                                                                                                          |
| `warm`                                        | true if a server answered and none was started for the call                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                      |
| Binaries                                      | `explore.bin.npx` finds the native `tsc` in `explore.lsp.typescript.package` (`npx --yes --prefer-offline --package=<package> -c <command that prints the path>`), and the daemon starts the printed program with `--lsp --stdio`; the same for `bash-language-server start` from `explore.lsp.shell.package`. npx itself would stay as a parent of more than 100 MiB, and without `--prefer-offline` it hangs without network although the cache is warm; `explore.bin.go` runs `go run <explore.lsp.go.package> serve`, with the directory of `go` on PATH because gopls calls it. The defaults pin the version of gopls and the major versions of the npm packages. `aidevassist lsp warm` fills the caches (a missing `go` is skipped), and `install.sh` calls it. `doctor` reports a missing `go` as `skip` |

### 8.3 rg

As Spec v1 §9.3 (not available when this section was written; the rules below are the implemented ones), in `internal/backend/rg`. Called through `exec.CommandContext` with an argument slice, binary from `explore.bin.rg`, working directory = root, search path `.`, fixed environment, `--no-config`.

| Item             | Decision                                                                                                                                                                                                                                                                                                                                                                                                                                 |
| ---------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Pattern          | literal (`--fixed-strings`), smart case; never a regular expression                                                                                                                                                                                                                                                                                                                                                                      |
| `text` lens      | `query` as the pattern, role `match`                                                                                                                                                                                                                                                                                                                                                                                                     |
| `symbol` lens    | `symbol` (else `query`) as a whole word, role `mention`, `evidence.symbol` set. rg cannot tell a definition from a use.                                                                                                                                                                                                                                                                                                                  |
| `scope`          | each glob becomes `--glob`; `at` is ignored by rg                                                                                                                                                                                                                                                                                                                                                                                        |
| Output           | `--json`, `--sort path`: hits ordered by path and line, so equal calls give equal answers                                                                                                                                                                                                                                                                                                                                                |
| Files            | .gitignore is respected, hidden files and symlinks are not followed, files above 2 MiB are skipped                                                                                                                                                                                                                                                                                                                                       |
| Hits             | the search reads up to 4 times `explore.evidence_per_lens` hits; at most that many become evidence, the first hit of every file before a second hit of any file, in path order; `total` counts all matches up to a scan limit of 5000 (then a lower bound)                                                                                                                                                                               |
| Companions       | hits of a text search (not language server or graph answers) bring up to 6 more files as evidence with role `companion`, via `fs`, `note` says why: the sibling test of a source file (`x.test.ts`, `x_test.go`, `test_x.py`), then the manifest (`package.json`, `go.mod`, `pyproject.toml`, `Cargo.toml`) and the agent docs (`CLAUDE.md`, `AGENTS.md`) of the nearest package. Only plain files inside the root; symlinks never count |
| Outside the root | a hit with a non-local path is dropped and counted in `gaps`                                                                                                                                                                                                                                                                                                                                                                             |
| Status           | evidence → `resolved`; none → `unresolved` with the gap `no match`; rg failure, timeout, cancellation → `error` with the reason (at most 120 bytes) in `gaps`; more matches than evidence → `truncated` and `next = "refine"`                                                                                                                                                                                                            |
| Limits           | `explore.limits.rg` searches run at once over all calls; waiting for a slot counts against the lens timeout and is logged as `queueMs`. At most `explore.limits.lenses_per_call` lenses of one call run at once.                                                                                                                                                                                                                         |
| Timeout          | `explore.timeout_ms` (tuning key), overridden by `budget.timeoutMs`, clamped to the key's bounds                                                                                                                                                                                                                                                                                                                                         |
| Panic            | `recover` per lens: the lens is `error` with the gap `internal error`, the daemon lives on                                                                                                                                                                                                                                                                                                                                               |

### 8.3a Planning the lenses from the task

A call without `lenses` is planned by the daemon (`internal/plan`): the caller passes the whole task and gets the places the change touches. This replaces the scout and the explorer agents of a design workflow; how close it comes is measured in [explore-training.md](explore-training.md).

| Item          | Decision                                                                                                                                                                                                                                                                                                 |
| ------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Map           | one line per tracked source file: path, first sentence of its first comment, up to 14 top-level names. Built per call, without a model. Tests, documents, manifests, symlinks and code are left out. Comments can say more than a path does: the map goes to the recipients below                        |
| `claude_p`    | default. One `claude -p` child without tools (`loop.claude_p.model`, its budget and its slots) reads task and map and names up to `explore.max_lenses` searches (`outline`, `symbol`, `text`). A map of more than 800 files is first reduced by similarity, which needs the embedding endpoint           |
| `local`       | no Claude: the embedding endpoint (`embed.url`, `embed.model`) orders the files by similarity to the task, the decision model judges the best 48, both rankings are merged and the best 10 files are outlined. Without the decision model, or when its egress check blocks, the similarity decides alone |
| `off`         | a call without lenses is `bad_request`                                                                                                                                                                                                                                                                   |
| Key           | `explore.plan.mode`, policy, settable from the project file. No mode sends the map to `llm.url`                                                                                                                                                                                                          |
| Room          | a lens of a planned call gets at least 32 places and 1200 tokens; `budget.tokensPerLens` still wins                                                                                                                                                                                                      |
| Answer        | `plan` holds the mode, the lenses and the time; the results carry the ids of those lenses. The journal has the mode and the time                                                                                                                                                                         |
| Failure       | the call fails with `upstream` and the reason. No other mode is tried; the caller can name lenses                                                                                                                                                                                                        |
| Nested agents | a call from an agent the daemon started (`EXPLORE_DEPTH`, decision child) is not planned                                                                                                                                                                                                                 |

### 8.4 Concept lenses

As Spec v1 §11 with three changes:

- The daemon starts `claude -p` (`explore.bin.claude`) with `cwd = root` and the unit's environment plus `EXPLORE_DEPTH=1`.
- The recursion guard checks `Scope.Depth` from the request, not the daemon's environment.
- The switch is the policy key `explore.concept.mode` (`off` | `claude_p`), settable from the project file. Model and caps come from `[loop.claude_p]`.

The text of Spec v1 §11 was not available; the rest is defined from the Go side (`internal/backend/claudep`, `internal/lens/concept.go`):

| Item         | Decision                                                                                                                                                                                                                                                                                                                                                                                                                                                     |
| ------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| Command      | `claude -p --output-format json --no-session-persistence --strict-mcp-config --permission-mode dontAsk --tools Read,Grep,Glob [--model M] [--max-budget-usd N]`. The child reads code but cannot write, run commands or reach MCP servers.                                                                                                                                                                                                                   |
| Input        | The prompt goes through stdin, never the command line, so the task and query do not show in the process list.                                                                                                                                                                                                                                                                                                                                                |
| Answer       | the last text of the child holds one JSON object `{"findings": [{"path", "line", "role", "symbol"}]}` with at most 12 findings; an answer without `findings` is an error of the lens.                                                                                                                                                                                                                                                                        |
| Evidence     | Locations only, `via = claude_p`, no `p`. A finding with a path outside the root or a line below 1 is dropped and counted in a gap. At most `explore.evidence_per_lens` are kept (`truncated`, `next = refine`). A gap tells the caller that the agent's reading is unverified.                                                                                                                                                                              |
| Recursion    | A request with `Scope.Depth > 0` gets `unresolved` and a gap, and no child starts. The daemon's own environment is not consulted. Children get `EXPLORE_DEPTH=1`, which the wrapper reports as `Scope.Depth`.                                                                                                                                                                                                                                                |
| Limits       | One `sched.Sched` of `loop.claude_p.max_children` slots (default 2), built once at start and meant to be shared with `delegate`. The wait comes off `explore.concept.timeout_ms` (default 90000, strict, 5000..600000). A child that outlives its context is killed (SIGTERM, then SIGKILL after 2 s) with its process group. Decisions of the `claude_p` backend take their child from the same scheduler, so concept lenses and decisions share the slots. |
| Spend        | `loop.claude_p.max_budget_usd` (strict, default 0.25, above 0 up to 20) per child.                                                                                                                                                                                                                                                                                                                                                                           |
| Not filtered | d1 does not score concept evidence: the agent already judged relevance, and `filterable` accepts only `rg` evidence.                                                                                                                                                                                                                                                                                                                                         |

### 8.5 Decision model (d1)

In `internal/backend/d1` (client) and `internal/lens/filter.go` (use). The text of Spec v1 §8 and of the Daemon spec was not available. The wire format below was taken from the live System One route (a llama.cpp router) and the `jev-api` plugin's client, and checked with a real call (open item 16, closed); the thresholds and caching are defined from the Go side.

| Item           | Decision                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                   |
| -------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Request        | `POST {decide.url}/v1/systemone`, JSON `{"model", "state", "questions"}`: `model` is `decide.model` (default alias `jev-latest`), `state` holds `Task:`, `Query:` and one line `h<i>: <text>` per hit, `questions` has one `{"type": "noul", "instructions"}` per hit under the key `q<i>`. `decide.url` is the base URL without `/v1/systemone` (the `JEV_URL` of the jev-api plugin has the route attached). With `decide.backend = claude_p` the same request is answered by a `claude -p` child instead (no HTTP request): the state, cut to 150000 characters (60 % head, 40 % tail), and the questions go to stdin, the answer schema to `--json-schema`.                                                                                                                                                            |
| Answer         | `{"model", "answers": {"q<i>": {"type": "noul", "noul": p}}}`: one probability in 0..1 for every question sent. A missing or unknown key, another type, a missing or out-of-range probability, a missing model or a status other than 200 makes the whole answer invalid.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                  |
| Item text      | `path:line role [symbol]`. Never file content: of the working tree only locations and symbol names leave the daemon; the request also holds the task and the query. `decide.url` is a strict key, and a request to another machine is scanned for secrets and audited first (`decide.egress`, [daemon.md](daemon.md#decision-requests)). Under `claude_p` (or the fallback) the same locations go to Claude, the recipient of every `claude -p` child; no trust is needed.                                                                                                                                                                                                                                                                                                                                                 |
| Which evidence | only the hits of `text` and `symbol` lenses that come from rg. Language server and code graph evidence is exact and is never judged away. A lens without `task` text or without hits does not call d1.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                     |
| Thresholds     | score ≤ `gates.reject`: dropped, counted in the gap `N hits judged irrelevant`. Otherwise kept with `p = score`; at or above `gates.accept` the hit counts as certain. All dropped: `unresolved`. `filtered` is true whenever d1 took part.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                |
| Token          | optional: `decide.token_file` (strict, absolute path, same file rules as `llm.token_file`) is read on every request, so a rotated token applies without a reload; without the key no `Authorization` header is sent. An unreadable or world-readable file fails the request like any other d1 failure (gap `not filtered: ...`, cooldown).                                                                                                                                                                                                                                                                                                                                                                                                                                                                                 |
| Failure        | timeout (`decide.timeout_ms`, both backends), connection error, a failed `claude -p` child or an invalid answer (one invalid answer fails the whole decision) leaves the evidence as it was, `filtered = false`, gap `not filtered: <reason>`. The backend is then left alone for 15 s (cooldown), except after a refused request (status 400, 413 or 422). With `decide.fallback = claude_p` an HTTP 4xx/5xx (and the cooldown it opens) is answered by Claude within the time left of `decide.timeout_ms`; timeouts, network errors and invalid 2xx answers stay errors. A blocked egress check also leaves the evidence as it was, with the gap `not filtered: egress blocked by <check>: <reason>`; nothing is sent, no cooldown opens and Claude does not step in. The `local` planner then ranks by similarity only. |
| Cache          | verdicts per `task`, `query`, item text and model id (§7.7); items with a verdict are not sent again, so a repeat call makes no request.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                   |
| Concurrency    | `explore.limits.d1` requests at once over all calls                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                        |
| Token budget   | `explore.tokens_per_lens` (tuning, 50..2000) or `budget.tokensPerLens` of the call, clamped to the same bounds. The evidence of a lens is cut to the estimate (a quarter of the JSON bytes per item, rounded up); at least one item stays. A cut sets `truncated` and `next = "refine"`.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                   |
| Status         | `/v1/status` has `d1` (`requests`, `failures`, `hits`, `misses` since the configuration was loaded) and `lensesWaiting`; the journal has `filtered` per lens                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                               |

## 9. Deviations from the pipeline of Spec v1

| Step      | Change                                                                               |
| --------- | ------------------------------------------------------------------------------------ |
| before 1  | effective config through `projcfg.Resolve`; `scope`: root check per §6.2             |
| 5 execute | semaphores are global instead of per process; cache lookup before every backend call |
| 8 filter  | d1 cache before the request; thresholds from `gates.accept`, `gates.reject` (§8.5)   |
| after 10  | the daemon writes the log entry, a single writer                                     |

## 10. Configuration

The schema lives in `internal/config/schema.go`. The daemon rejects every key that is not in it.

### 10.1 Keys in the repository

```toml
# ~/.config/aidevassist/config.toml
[daemon]                                # strict
idle_exit_ms = 1800000                  # 0..86400000, 0 = no idle exit
drain_timeout_ms = 30000                # 1000..35000

[explore]
max_lenses = 12                         # strict, 1..12
tokens_per_lens = 300                   # tuning, 50..2000
evidence_per_lens = 8                   # tuning, 1..32
timeout_ms = 20000                      # tuning, 1000..120000

[explore.concept]
mode = "off"                            # policy: off | claude_p
timeout_ms = 90000                      # strict, 5000..600000: one concept lens, including the wait for a child

[explore.limits]
rg = 4                                  # strict, 1..32: searches at once over all calls
lenses_per_call = 4                     # strict, 1..12: lenses of one call at once
lenses_global = 8                       # strict, 1..64: lenses at once over all calls, fair per connection
calls_per_conn = 2                      # strict, 1..16: calls of one session at once
d1 = 8                                  # strict, 1..64: decision model requests at once
lsp_instances = 6                       # strict, 1..16: language servers at once, one per language and root

[explore.lsp]                           # strict, for every language server
cold_start_timeout_ms = 60000           # 1000..600000
idle_shutdown_ms = 600000               # 1000..86400000
max_open_documents = 64                 # 1..1024

[explore.lsp.typescript]                # strict
package = "typescript@7"                # npm package spec, 7 or newer

[explore.lsp.go]                        # strict
package = "golang.org/x/tools/gopls@v0.25.0" # run through explore.bin.go

[explore.lsp.shell]                     # strict
package = "bash-language-server@5"      # npm package spec, run through explore.bin.npx

[explore.plan]
mode = "claude_p"                       # policy: claude_p, local (needs embed.url) or off

[explore.bin]                           # strict; name or absolute path
git = "git"
rg = "rg"
cbm = "codebase-memory-mcp"
npx = "npx"
node = "node"
go = "go"
claude = "claude"
gitleaks = "gitleaks"
```

| Item                                       | Decision                                                                                                                                                                                                                                                                                                           |
| ------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| Keys of other sections that `explore` uses | `decide.backend`, `decide.url`, `decide.model`, `decide.token_file`, `decide.timeout_ms`, `decide.fallback`, `decide.claude_p.model`, `decide.egress`, `explore.bin.claude`, `explore.bin.gitleaks`, `gates.accept`, `gates.reject`, `loop.claude_p.*`, `project.file`, `project.require_trust` (Daemon spec §4.2) |
| Required keys                              | `decide.url` (while `decide.backend` = `typesafe`), `llm.url` (while `loop.backend` = `external`), `embed.url` (while `explore.plan.mode` = `local`); `config check` lists missing ones, and invalid or unknown keys (exit 3)                                                                                      |
| Settable from `.aidevassist.toml`          | `explore.tokens_per_lens`, `explore.evidence_per_lens`, `explore.timeout_ms` (clamped to min/max), `explore.concept.mode`, `explore.plan.mode`                                                                                                                                                                     |
| Read                                       | at start and on `systemctl --user reload aidevassist.service`                                                                                                                                                                                                                                                      |
| Written                                    | `aidevassist config set <key> <value>`, removed with `aidevassist config unset <key>`; the file is rewritten and comments are lost                                                                                                                                                                                 |
| Shown                                      | `aidevassist config show [--project <dir>] [--json]`                                                                                                                                                                                                                                                               |

Of these keys `explore` currently uses `explore.max_lenses`, `explore.bin.git`, `explore.bin.rg`, `explore.limits.*`, `explore.lsp.*`, `explore.bin.npx`, `explore.bin.node`, `explore.bin.go`, `explore.evidence_per_lens` and `explore.timeout_ms`.

### 10.2 Planned keys (not in the schema)

None. M5 added `explore.concept.timeout_ms` and `loop.claude_p.max_budget_usd`, both strict.

## 11. Failure behavior

In addition to Spec v1 §13:

| Failure                                                                                                               | Reaction                                                                                                   | In the repository                     |
| --------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------- | ------------------------------------- |
| Socket unreachable or the service fails to start                                                                      | error with the hints `systemctl --user status aidevassist.socket` and `journalctl --user-unit aidevassist` | yes (`rpc`, `cli`, `mcp`)             |
| Invalid daemon config at start                                                                                        | the daemon does not start; error in the journal                                                            | yes                                   |
| Invalid daemon config on reload                                                                                       | the old config stays, entry in the journal                                                                 | yes                                   |
| Error in `.aidevassist.toml` (strict or unknown key, value outside its enum, TOML error, path outside the repository) | code `config`, the file is rejected as a whole, no backend is touched                                      | yes                                   |
| The daemon dies during a call                                                                                         | the client reports an error; the next call starts it again                                                 | client yes, not tested with `kill -9` |
| Two wrappers start at once                                                                                            | exactly one daemon (unit), both connect                                                                    | yes                                   |
| Protocol mismatch                                                                                                     | §7.3                                                                                                       | yes                                   |
| `root` outside the scope                                                                                              | code `scope`, entry in the log                                                                             | yes                                   |
| LSP cap reached                                                                                                       | the least recently used idle instance yields; if none is free, fallback to rg and `partial`                | yes                                   |
| Peer with another UID                                                                                                 | the connection is closed, entry in the log                                                                 | yes                                   |

## 12. Security

- The points of Spec v1 §14 still apply.
- The trust boundary is the unix user. A process of the same user can claim any scope; that matches its file permissions. The scope protects against misuse and mixed contexts, not against the user's own processes.
- No TCP listener, not even on loopback.
- `explore` and the delegate tools gate, rank, judge and `/v1/decide` use `decide.url` as their only HTTP target; with `decide.backend = claude_p` decisions use no HTTP target, they go to a `claude -p` child. When `decide.url` is not a loopback address, each of these requests passes a secret scan and gets an audit line before it is sent (`decide.egress`, [daemon.md](daemon.md#decision-requests)). The other way out of the machine (`llm.url`) belongs to `internal/llm` and is subject to policy and trust (Daemon spec §4, §5). `internal/llm` is an OpenAI-compatible client (`GET /v1/models`, `POST /v1/chat/completions`, bearer token; every chat call sends `reasoning_effort` `low`, and `max_tokens` from the optional key `llm.max_tokens` (strict, 0 = send none) unless the caller sets its own), checked against a real endpoint. The token is optional: it is read from the file named by the strict key `llm.token_file` (absolute path; the file must not be accessible to group or others, like an ssh key), and without the key no `Authorization` header is sent. The token never appears in the configuration, an error message or the journal, and the client follows no redirect. `internal/loop` (`loop.backend = external`) is its only importer: it builds a client per call, reads the token file on every request and sends only the bytes the egress gate cleared.
- The daemon writes only to `~/.local/state/aidevassist/`, the journal and `.git/aidevassist/` of the root in question.

## 13. Observability

State: the journal, the d1 and queue counters and `cli measure` are in the repository; `doctor` is in; one KPI is open, see below.

- JSONL under `~/.local/state/aidevassist/explore.jsonl` (in the repository), one line per call, written by the daemon only (`internal/obs`, file `0600`). Per call: `ts`, `client`, `pid`, `depth`, `root`, `head`, `taskBytes`, `ms`, `cached`, `warm`, `cold`, `error` (the error code of a refused call), `tuning` (value and source of the tuning keys) and per lens `id`, `kind`, `status`, `backends`, `evidence`, `total`, `truncated`, `ms`, `queueMs`. It holds no task and no query text. Spec v1 §15 was not available; `conn` is not logged.
- Daemon log (start, stop, reload, rejected connections, scope violations, child crashes) in the journal: `journalctl --user-unit aidevassist`.
- `aidevassist doctor [--socket <path>] [--json]`: one line per check, exit 1 if any check fails. Checks: `socket` (exists; socket and its directory not accessible to group or others), `health`, `status` (warns about missing required keys), `explore` (a `text` lens on a throwaway git fixture, the whole path from socket to rg), `bin.<name>` for the seven configured binaries (found, first line of `--version`; a binary without `--version` warns), `lsp.typescript` and `lsp.shell` (asks npx offline for the server the daemon would start; a cold cache warns and names `lsp warm`), `advise` (how the tool is set up), `decide.egress` (whether requests to `decide.url` are checked, and why; it asks nothing and does not print the address), and `cbm contract` (starts the graph binary as an MCP server and compares `listTools` with the tools the adapter calls: `index_status`, `index_repository`, `trace_path`, `get_code_snippet`). Without a socket the daemon checks fail and `status` and `explore` are skipped; binary checks still run. It never starts a daemon.
- `aidevassist cli measure [--journal <file>] [--subagent-ms <n>] [--cold-start-ms <n>]` reads the journal without the daemon and prints JSON: calls, errors, `errorRate`, `warmShare` and `cachedShare` (over answered calls), p50 and p95 of `ms`, p95 of `queueMs`, `coldCalls` (calls that started a language server or waited for one that was starting) with `coldCallsPerDay` over the `days` that had a call, and, when a baseline is given, `savings`. The savings are estimates from baselines you measure yourself: `vsSubagentMs` is answered calls times the subagent time minus the time the daemon spent; `vsColdStartMs` is warm calls times the cold start each avoided. `warm` is set only by lenses that use a pooled backend (LSP, graph), so a journal of `text` lenses shows a warm share of 0. Lines that are not valid entries are counted in `skipped`.
- KPIs: the share of `warm`, p95 `queueMs` and the `filtered` share come from the journal; the d1 verdict cache hit rate and the queue length are in `/v1/status`. Cold calls per day come from `cli measure`, the memory of the daemon and of every language server group from `/v1/status`. Open: the hit rate of the graph cache.

## 14. Tests and acceptance criteria

| Level       | Content                                                                                                                                                               |
| ----------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Unit        | scope rules, routing, cross-check, budget, status, position conversion, cache keys                                                                                    |
| Adapter     | CBM against a scripted fake binary (`fakecbm`, both transports) and a scripted `Caller` for the service; LSP against the real server on a fixture; rg on a fixture    |
| Lifecycle   | 10 wrappers started in parallel; `kill -9` of the daemon during a call; socket activation after an idle exit; protocol change; drain; foreground mode without systemd |
| Integration | fixture monorepo of Spec v1 §16, two roots, two wrappers at once                                                                                                      |
| Contract    | CBM's `listTools` against the expected names and required parameters                                                                                                  |

CI (`pr.yml`, job `go`): `go vet`, golangci-lint, `go test -race ./...` for the whole module, build for `linux/amd64` and `linux/arm64`. Without a GPU: d1 as an HTTP mock, CBM mocked or the pinned binary.

| #   | Criterion                                                                                                                                           | State                                                                                                      |
| --- | --------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------- |
| 1   | Criteria 1–7, 9 and 10 of Spec v1 §17 hold unchanged against the daemon.                                                                            | open; "an invalid lens does not fail the call" (7) is met                                                  |
| 2   | Ten wrappers started at once lead to exactly one daemon process.                                                                                    | met (2026-12-23, repository units under a real systemd user manager)                                       |
| 3   | Two sessions on the same root share one LSP instance; the second call reports `warm: true`.                                                         | met (daemon test and live test; the sharing is per root, not per session)                                  |
| 4   | A session with root A gets the code `scope` for `root = B` (another repository); no backend is started.                                             | met                                                                                                        |
| 5   | `root` as a worktree of the same repository is accepted.                                                                                            | met, in both directions                                                                                    |
| 6   | After `kill -9` of the daemon the running call returns an error and the next call a valid result.                                                   | met (2026-12-23, `kill -9` during a cold start; systemd restarts the unit, no child process is left)       |
| 7   | After the daemon exits no child process is left (language servers, CBM frontend).                                                                   | met for the language server and for CBM frontends (live test: the frontend is gone after the daemon stops) |
| 8   | After an update with a new build the next call of an existing session succeeds (same protocol number) or ends with the code `protocol` (different). | met on the daemon side                                                                                     |
| 9   | The wrapper writes no byte outside the MCP protocol to stdout.                                                                                      | met (live test)                                                                                            |
| 10  | The daemon takes nothing from a session's environment (test: wrapper with a manipulated `PATH`, with `GIT_DIR` set).                                | met for git                                                                                                |
| 11  | Without a connection, an LSP instance or a CBM frontend the daemon exits after `daemon.idle_exit_ms`.                                               | met                                                                                                        |
| 12  | `internal/front` and `internal/rpc` import no domain packages (lint in CI).                                                                         | met                                                                                                        |

## 15. Milestones

| M   | Content                                                                                                                                                                       | Result                                                                                | State        |
| --- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------- | ------------ |
| M0a | daemon skeleton: Daemon spec D0 and D1                                                                                                                                        | lifecycle, config, project file, trust                                                | done (PR 3)  |
| M0b | MCP Go SDK; `internal/rpc`, `internal/front`; `aidevassist mcp` and `cli`; `api.Scope`; scope check and code `scope`; `POST /v1/explore` with an empty result; depguard rules | an empty `explore` answers from a Claude Code session                                 | done         |
| M1  | schema, rg backend, status logic, JSONL log                                                                                                                                   | `text` and `symbol` lenses                                                            | done         |
| M2  | LSP pool, anchor resolution, idle condition, LSP keys, installation of the LSP servers                                                                                        | `definition`, `references`, `implementations`, `outline`, `callers`/`callees` depth 1 | done         |
| M3  | CBM adapter, freshness, cross-check, caches, CBM keys                                                                                                                         | transitive chains, `impact`, `confirmedBy`                                            | done         |
| M4  | d1 client and filter, budget, fair scheduling, limit keys, KPIs (counters in `status`, `filtered` in the journal)                                                             | compact output, several sessions at once                                              | done (PR 10) |
| M5  | `concept` through `claude -p`                                                                                                                                                 | `explore.concept.mode = "claude_p"` usable                                            | done (PR 11) |
| M6  | measurement against explore subagents and against a cold start per session                                                                                                    | savings, error rate and warm share shown                                              | done (PR 12) |
| M7  | `aidevassist doctor`                                                                                                                                                          | checks of §13                                                                         | done (PR 13) |

Binary release, units and `install.sh` belong to the Repo spec (R1, R3).

## 16. Closed points

Open points are listed in "Open items" at the top; the numbers there refer to this list.

| #   | Point                                                                                              | Outcome                                                                |
| --- | -------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------- |
| 3   | Go libraries                                                                                       | TOML: `BurntSushi/toml` v1.6.0. LSP JSON-RPC framing: written by hand. |
| 6   | Lifetime of a daemon started by auto-spawn                                                         | moot: started only through systemd                                     |
| 10  | Location of the Go module                                                                          | `services/aidevassist/` in `kwitsch/aidevassist`                       |
| 16  | HTTP status for the code `scope`                                                                   | 403, implemented                                                       |
| 17  | `explore.max_lenses` is strict with a maximum of 12                                                | kept while the 10,000-token limit for MCP output applies               |
| 18  | `daemon.drain_timeout_ms` (max 35 s) against `TimeoutStopSec=40` and a lens timeout of up to 120 s | accepted: a call longer than 35 s is cut off on stop                   |

## 17. Decisions

| Decision                                                  | Alternative                                   | Reason                                                                                                                                                                                                       |
| --------------------------------------------------------- | --------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| Daemon + thin wrapper                                     | logic in the session process (Spec v1)        | warm LSP across sessions, one tsserver per root, global limits, a single log writer                                                                                                                          |
| Go                                                        | Node.js, Rust                                 | requirement; static binary; concurrency and process management in the standard library                                                                                                                       |
| HTTP over a unix socket                                   | passing MCP through, gRPC, own framing        | standard library only, cancellation through the request context, testable with `curl`, the CLI uses the same client                                                                                          |
| Scope check in the daemon                                 | filtering in the wrapper                      | saves backend work, one place for the rule, the wrapper stays free of logic                                                                                                                                  |
| Worktrees allowed by `git-common-dir`                     | exact `pwd` only                              | subagents in worktrees share the parent session's MCP server; the same key as in the trust store                                                                                                             |
| One CBM frontend per root                                 | one frontend for all                          | the project is an explicit call parameter, so a shared frontend would work too; one per root keeps the working directory of each process aligned with its project and lets an idle root be closed on its own |
| Start only through systemd socket activation              | auto-spawn, also as a fallback                | Linux only; less code, a defined environment, logs in the journal                                                                                                                                            |
| Stack daemon `aidevassist` with `explore` and `delegate`  | a separate `explore` daemon, `delegate` in TS | one config, one d1 client, one way out                                                                                                                                                                       |
| No `POST /v1/shutdown`                                    | drain over HTTP                               | its only user was the auto-spawn path; stopping belongs to systemd                                                                                                                                           |
| Protocol number instead of a build comparison as the gate | restart on every build change                 | running sessions survive updates that do not change the protocol                                                                                                                                             |
| Binary paths as names with the unit's `PATH`              | absolute paths only                           | system packages work without config; the installer sets absolute paths only for `~/.local`                                                                                                                   |
| No persistent cache                                       | SQLite                                        | keep v1 small; measure the benefit first                                                                                                                                                                     |

## 18. Sources

- Repository: <https://github.com/kwitsch/aidevassist> (`docs/daemon.md`, `services/aidevassist/`, `units/`, `.github/workflows/pr.yml`)
- PR 4: <https://github.com/kwitsch/aidevassist/pull/4>
- MCP Go SDK, quick start and `AddTool` (schema inference, `StructuredContent`): <https://github.com/modelcontextprotocol/go-sdk/blob/main/docs/server.md>
- MCP Go SDK, roots and the removal of `roots/list` from protocol `2026-07-28`: <https://github.com/modelcontextprotocol/go-sdk/blob/main/docs/client.md>
- MCP Go SDK, minimum Go version: <https://github.com/modelcontextprotocol/go-sdk/blob/main/go.mod>
- Claude Code, `CLAUDE_PROJECT_DIR` for stdio servers and `roots/list`: <https://code.claude.com/docs/en/mcp>
- codebase-memory-mcp, daemon, admission barrier, CLI, config keys: <https://github.com/DeusData/codebase-memory-mcp/blob/main/README.md>
- Other sources: Spec v1 §20

## 19. Implementation state

All milestones of §15 are in the repository. What is still missing is listed in "Open items" at the top; [handover.md](handover.md) lists the work outside `explore`. The German version describes the state before PR 4; §5.1 (CLI) and §8.3a (planning) exist only here.

## Calibration against historical exploration (Dec 2026)

Data: 13 design runs of an earlier multi-agent exploration (a scout picks 1 to 4 lenses, one haiku explorer per lens writes a report), each matched to the pull request that came out of the session. Ground truth: the files that pull request changed, minus generated files. Each lens focus text became explore lenses (an `outline` per named file, a `symbol` per identifier, one `text` lens), run on the commit before the change with default settings and the real decision model. Recall is the share of the changed files that appear in the answer, precision the share of surfaced files that were changed.

| Run                        | recall | precision | files | wall time (median) | tokens             |
| -------------------------- | ------ | --------- | ----- | ------------------ | ------------------ |
| explorer agents (baseline) | 0.93   | 0.39      | 23.8  | 54 s               | about 330,000      |
| explore before this change | 0.42   | 0.37      | 12.2  | 0.5 s              | about 2,800 (JSON) |
| explore after this change  | 0.87   | 0.27      | 33.6  | 0.7 s              | about 6,000 (JSON) |

Changes behind the gain: evidence spreads over files (a noisy file no longer fills the budget), companion files, and an `outline` fallback that works without a language server (the repositories of the data set have none). Not reached yet: recall of files the focus text did not name is 0.46 against 0.55, and precision is lower because named files each bring their own evidence.
