# Daemon

`aidevassist daemon` is one process per user. It holds the complete configuration and enforces it for every session. Sessions talk to it over a unix socket; it never opens a network listener.

## Start and stop

The daemon is started by systemd through socket activation (`units/`). There is no other way to start it in production and no auto-spawn.

| Action                      | Command                                                        |
| --------------------------- | -------------------------------------------------------------- |
| Enable                      | `systemctl --user enable --now aidevassist.socket`             |
| Reload the configuration    | `systemctl --user reload aidevassist.service` (sends `SIGHUP`) |
| Restart after an update     | `systemctl --user restart aidevassist.service`                 |
| Logs                        | `journalctl --user-unit aidevassist`                           |
| Without systemd (CI, tests) | `aidevassist daemon --foreground --socket <path>`              |

- The daemon reads its configuration before it serves. An invalid file stops the start; an invalid file on reload keeps the running configuration.
- It exits with code 0 after `daemon.idle_exit_ms` without a connection. The socket unit stays active and the next connection starts it again.
- On `SIGTERM` it stops accepting requests and waits up to `daemon.drain_timeout_ms` for running ones. Queued debug records get up to 2 s more, see [Session data](#session-data).
- In foreground mode a lock file next to the socket (`<path>.lock`) allows one daemon per socket and lets a new start replace a stale socket file.
- Connections from another user are closed (`SO_PEERCRED`).

## Endpoints

HTTP/1.1 with JSON bodies over the unix socket, for example `curl --unix-socket "$XDG_RUNTIME_DIR/aidevassist/daemon.sock" http://x/v1/status`.

| Endpoint                          | Content                                                                                    |
| --------------------------------- | ------------------------------------------------------------------------------------------ |
| `GET /v1/health`                  | version, build, pid, uptime, protocol number                                               |
| `GET /v1/status`                  | health plus open connections, configuration path and required keys that are not set        |
| `GET /v1/config?projectDir=<abs>` | effective configuration of a session with the source of every key                          |
| `POST /v1/explore`                | the explore tool: body `{scope, input}`, see [Explore](#explore)                           |
| `POST /v1/delegate/gate`          | the gate tool: body `{scope, input}`, see [Delegate](#delegate)                            |
| `POST /v1/delegate/rank`          | the rank tool: body `{scope, input}`, see [Delegate](#delegate)                            |
| `POST /v1/delegate/judge`         | the judge tool: body `{scope, input}`, see [Delegate](#delegate)                           |
| `POST /v1/delegate/size`          | the size tool: body `{scope, input}`, see [Delegate](#delegate)                            |
| `POST /v1/delegate/triage`        | the triage tool: body `{scope, input}`, see [Delegate](#delegate)                          |
| `POST /v1/delegate/summarize`     | the summarize tool: body `{scope, input}`, see [Summarize and draft](#summarize-and-draft) |
| `POST /v1/delegate/draft`         | the draft tool: body `{scope, input}`, see [Summarize and draft](#summarize-and-draft)     |
| `POST /v1/delegate/run_task`      | the run_task tool: body `{scope, input}`, see [Run task](#run-task)                        |
| `POST /v1/delegate/advise`        | the advise tool: body `{scope, input}`, see [advise.md](advise.md)                         |
| `POST /v1/decide`                 | one System One question of the caller's type, see [Delegate](#delegate)                    |
| `POST /v1/debug/rejected`         | a call the wrapper refused; used with `debug.collect`, see [Session data](#session-data)   |

Errors are `{"error": {"code", "message"}}`. A client that sends `X-Aidevassist-Protocol` with a number other than the daemon's gets `409` with code `protocol`: the binary was updated and the session has to be restarted.

The error codes are `bad_request` (400), `scope` (403), `protocol` (409), `config` (422), `internal` (500) and `upstream` (502: the decision backend failed during a delegate call or `/v1/decide`).

## Explore

`POST /v1/explore` takes the scope of the calling session and the tool input. A lens whose backend is missing or fails comes back as `unresolved` or `error` with the reason in `gaps`, never as an invented answer.

```bash
echo '{"task":"find the parser","lenses":[{"id":"l1","kind":"text","query":"where is the parser"}]}' | aidevassist cli explore
echo '{"task":"retry transient errors of the external LLM client"}' | aidevassist cli explore   # the daemon plans the lenses
aidevassist cli health
aidevassist doctor   # checks binaries, socket, daemon, the secret rules, the language server caches and the CBM contract
aidevassist cli measure --subagent-ms 20000 --cold-start-ms 8000   # journal report, no daemon needed
aidevassist cli measure --format table   # the same numbers as a table, with the hit rates of the graph and verdict caches
aidevassist cli debug --format table   # summary of the debug records, no daemon needed, see Session data
```

`aidevassist cli` is a thin client: it reports the scope (`CLAUDE_PROJECT_DIR`, else the working directory, or `--project`) and passes the input on. It refuses an input with a field the tool does not know, or with data after the JSON object. It never starts a daemon; without the socket it fails with a hint at the socket unit. `AIDEVASSIST_SOCKET` or `--socket` select another socket.

`aidevassist flow plan_load` is a session command: it runs with the rights of the session, never contacts the daemon and writes nothing. It parses an implementation plan, checks its structure and prints its tasks, waves and toolchain as JSON, see [specs/plan_load.md](specs/plan_load.md).

```bash
echo '{"plan":"/abs/path/plan-x.md"}' | aidevassist flow plan_load
```

`aidevassist flow verify` is the second session command. It runs the setup, test, lint, format and coverage commands of a plan on the clean, checked-out branch of the working directory, undoes what they change in the checkout, and prints `green`, `red` or `blocked` with the exit codes as JSON. The output of the commands goes to an evidence file next to the result file, by default in `<git common dir>/aidevassist/out/`. Do not edit the checkout during a run. Allowing this one Bash call allows every command the plan names; `"dry_run":true` lists them without running anything, see [specs/verify.md](specs/verify.md).

```bash
echo '{"plan":"/abs/path/plan-x.md","branch":"feature/x","label":"baseline"}' | aidevassist flow verify
```

`aidevassist flow ci` is the third session command. It waits up to `wait_ms` for the CI of exactly the pushed head commit of a branch on GitHub or GitLab, with the session's `gh` or `glab`, and prints `passed`, `failed`, `running`, `none`, `error` or `blocked` with every check, and for failed jobs the reason, the id for a rerun and the end of the log. It only reads. With `classify` (the default) it asks the daemon for the likely cause of each failed job: the job name and the log excerpt go to `decide.url`, after the egress check when that is on another machine (see [Decision requests](#decision-requests)); `"classify":false` keeps them on this machine. Without a daemon the result is the same without causes, see [specs/ci.md](specs/ci.md).

```bash
echo '{"branch":"feature/x"}' | aidevassist flow ci
```

`aidevassist flow merge` is the fourth session command. It merges the approved task branches of a wave, in the given order, into the branch that is checked out in the working directory, removes each merged worktree and its branch, and prints `merged`, `conflict`, `failed` or `blocked` with the outcome of each entry. It checks everything before the first merge, stops at the first conflict or failure and takes that merge back; it resolves nothing, never pushes and never contacts the daemon. The hooks of the repository run during a merge, with the git identity of the session. Nothing is forced: a worktree with uncommitted files stays and is named in `cleanup`. Do not edit the checkout during the call, see [specs/merge.md](specs/merge.md).

```bash
echo '{"target":"feature/x","entries":[{"id":1,"branch":"worktree-a","worktree":"/abs/a"}]}' | aidevassist flow merge
```

The daemon decides what a session may look at, in this order:

1. The project file of the session's repository is merged. A rejected file ends the call with `config`. The message names the file and the number of problems and asks for the user to look at it with `aidevassist config show --project .`, which lists them; it never holds a key or a value of the file, because a cloned repository chooses them and the wrapper hands the message to the model.
2. The root is checked. Without `root` it is the repository of the project directory. Another root must be the top level of a working tree and either belong to the same repository (same git common directory, so worktrees are in scope) or lie below one of the session's extra directories. Anything else ends the call with `scope`.
3. The call is checked: a task and at most `explore.max_lenses` lenses. Without lenses the daemon plans them from the task (`explore.plan.mode`: `claude_p`, `opencode_run`, `local` or `off`, see [explore.md](explore.md)).
4. Each lens is checked on its own. An invalid lens (unknown kind, missing query, a path that leaves the root) gets the status `error`; the other lenses of the call are not affected.
5. Valid lenses run, a few at a time. `text` and `symbol` lenses are answered by a search in the daemon over the files that git lists (`explore.limits.search` searches at once, see [text-search](specs/text-search.md)); definition, references, implementations, outline, callers and callees go to the language server of the file: the native server of TypeScript 7 (`tsc --lsp`) for TypeScript and JavaScript, found through `npx` (`explore.bin.npx`, `explore.lsp.typescript.package`) and then started directly, so that no `npx` stays in memory, and `gopls` for Go, started through `go run` (`explore.bin.go`, `explore.lsp.go.package`). `.sh` and `.bash` files are answered by an index in the daemon itself, without a process ([shell-index](specs/shell-index.md)). Before a request the daemon tells a language server which files changed on disk (files git does not ignore). There is one language server per language and repository root, shared by all sessions (at most `explore.limits.lsp_instances`, stopped after 10 idle minutes); `aidevassist lsp warm` fetches and builds them beforehand, which takes a minute or more for `gopls`. The daemon takes npm packages from the npx cache without asking the registry, so TypeScript works without network once the cache is warm, while `go run` still asks the module proxy every time `gopls` starts; it runs `npx` outside the repository, whose `.npmrc` therefore cannot name another registry; `lsp warm` (also run by every installer run) is what fetches newer versions. It uses the environment of the daemon's children, so an npm cache or registry belongs in `~/.npmrc` and Go settings in `go env -w`; proxy variables of the shell are not passed on. A lens that names only a symbol goes to the language of the file that declares it. Without a server (another file type, no `go`, still starting), and for a shell file that does not parse, definition and references are answered by the text search, and an outline by the declaration lines of the file (`partial`). The daemon does not exit while a language server runs. `impact` and callers or callees deeper than one hop (or without a usable language server) are answered by the code graph (`codebase-memory-mcp`, `explore.bin.cbm`, one process per repository root in `explore.cbm.mode = "mcp"`, closed after `explore.cbm.idle_shutdown_ms`; the daemon does not exit while one runs). An `impact` lens with `base` (a branch, tag or commit) needs no symbol: git (`explore.bin.git`) names the lines changed since the merge base with HEAD, uncommitted and untracked files included, and the callers of the symbols around them are the answer. The graph index is rebuilt when it is older than the working tree (`explore.cbm.reindex_on_stale`), answers are cached in memory per working tree state, and hits the language server confirms carry `confirmedBy`. The hits of `text` and `symbol` lenses that the caller named are scored for the task by the decision backend (those of lenses the daemon planned are not filtered): with `decide.backend = "typesafe"` by the System One endpoint (`decide.url`, `/v1/systemone`, model `decide.model`), with `decide.backend = "claude_p"` by a short-lived `claude -p` child (`explore.bin.claude`, model `decide.claude_p.model`, no tools, no MCP servers, no setting sources, a private empty temporary directory as working directory, at most `loop.claude_p.max_budget_usd` per child, child slots shared with concept lenses from `loop.claude_p.max_children`), with `decide.backend = "opencode_run"` by an `opencode run` child (see [opencode children](#opencode-children)). Hits at or below `gates.reject` are dropped, the others carry `p`, and `filtered` says the backend took part. The request holds the task, the query, and the location and symbol name of every hit, never file content. When `decide.url` is on another machine it passes the egress check first (`decide.egress`, see [Decision requests](#decision-requests)); a blocked check sends nothing. If the backend fails or the check blocks, the hits stay as they are and a gap says so, for example `not filtered: egress blocked by secrets: the secret scan failed`. A call from a decision child (`AIDEVASSIST_DECIDE_CHILD`, sent by the wrapper as `scope.decideChild`) is not filtered: its decision requests are refused with a gap. `budget.tokensPerLens` (or `explore.tokens_per_lens`) cuts the evidence of a lens. Lenses wait for a global slot (`explore.limits.lenses_global`), served round-robin per session, and a session runs at most `explore.limits.calls_per_conn` calls at once. `concept` lenses run `claude -p` in the repository when `explore.concept.mode = "claude_p"` and `opencode run` when it is `"opencode_run"` (read-only tools, locations only, `loop.claude_p.max_children` children at once, `loop.claude_p.max_budget_usd` per child, `explore.concept.timeout_ms` per lens); with the mode `off`, or in a call that comes from an agent explore started (`EXPLORE_DEPTH`), they stay `unresolved` and say why. The call is written to `~/.local/state/aidevassist/explore.jsonl`: one line with ids, kinds, statuses, timings and cache hit counts, never the task or query text, unless `debug.collect` is on, see [Session data](#session-data).

Files of the class C3 are never searched or outlined, and a lens that names one is `unresolved` with the reason (see [Data classes](#data-classes)). Results of a language server, the code graph or a concept lens in C3 files are dropped before the evidence limit applies, and a gap counts them. The code graph cuts its answer before the daemon sees a path, so a truncated graph answer can hold fewer results than the limit and a total that is a lower bound; a gap says so. Hits in C2 files are not sent to a remote `decide.url` or to opencode: they stay in the answer without `p`.

## Delegate

`POST /v1/delegate/gate`, `POST /v1/delegate/rank`, `POST /v1/delegate/judge`, `POST /v1/delegate/size` and `POST /v1/decide` ask the decision backend (`decide.backend`, see [Configuration](#configuration)) small questions about texts the caller passes. The body is `{scope, input}` like explore's (at most 1 MiB, unknown fields are rejected). For these five the daemon writes nothing (unless `debug.collect` is on, see [Session data](#session-data)): no journal line and nothing under `.git/aidevassist/out/`; the result comes back inline. The generative tools are described in [Summarize and draft](#summarize-and-draft) and [Run task](#run-task).

| Tool         | Input                                                                    | Output                                                                                         | System One questions                               |
| ------------ | ------------------------------------------------------------------------ | ---------------------------------------------------------------------------------------------- | -------------------------------------------------- |
| gate         | `{"question" or "catalog", "text"}`                                      | `{"verdict", "p", "model", "catalog"?, "catalogHash"?}`                                        | one `noul` question about the text                 |
| rank         | `{"criterion", "items", "levels"?}` or `{"catalog", "context", "items"}` | `{"items": [{"index", "score", "confidence"}], "levels", "model", "catalog"?, "catalogHash"?}` | one `score` question per item, all in one request  |
| judge        | `{"text", "criterion", "rubric"}` or `{"text", "catalog"}`               | `{"score", "confidence", "level", "model", "catalog"?, "catalogHash"?}`                        | one `score` question with the rubric as its levels |
| size         | `{"task", "subsystems"?, "scale"?}`                                      | `{"size", "p", "confident", "probabilities", "scale", "model", "truncated"}`                   | one `choice` question with fixed wording           |
| `/v1/decide` | `{"state", "type", "instructions", "options"?, "levels"?}`               | the System One answer with `model` and `type`                                                  | one question of type `noul`, `choice` or `score`   |

- gate: the probability `p` of yes becomes a verdict in this order: `p >= gates.accept` is `accept`, else `p <= gates.reject` is `reject`, else `uncertain`. When `gates.accept` lies below `gates.reject`, accept wins. Gate asks the caller's question, or a tested one of the [gate catalog](#gate-catalog).
- rank: the state names the criterion and lists every item as a line `i<k>: <item>`; each item gets a score question over the levels (default: `does not meet the criterion`, `meets it barely`, `meets it partly`, `meets it mostly`, `meets it fully`). `items` comes back sorted by score, best first, ties in input order; `index` points into the input and `levels` is the number of levels. One invalid answer fails the whole call.
- `score` is the expected level: the mean level index over the probabilities. The endpoint itself names the most likely level, which would tie most items of a rank call; the daemon computes the mean when the answer holds a probability for every level and keeps the endpoint's value otherwise.
- judge: `level` is the rubric entry at the rounded score.
- size: says how large a task is (`scale` `task`, the default: `S`, `M`, `L`, `XL`) or how complex a plan step is (`scale` `step`: `trivial`, `standard`, `complex`). The wording is part of the tool, see [specs/size.md](specs/size.md). `p` is the probability of the picked option, `confident` says that it is at least 0.5; a lower one is still an answer, and no stronger model is asked. Of a state (task and subsystem lines) above 8000 bytes the first 60 % and the last 40 % of these 8000 bytes are kept and `truncated` is true. An answer without the probability of every option is `upstream`.
- `/v1/decide`: `choice` needs `options` (name to description; an empty description is allowed) and no `levels`, `score` needs `levels` (lowest first) and no `options`, `noul` takes neither. The answer carries `noul`; or `choice`, `confidence` and `probabilities`; or `score`, `confidence`, `probabilities` and `legend` (level index to level). It has no MCP tool.

Limits: `question`, `criterion`, `instructions`, every level and every option description have at most 2000 bytes and, except option descriptions, must not be blank; `text` and `state` must not be blank and are bounded by the body limit and, with `decide.backend = "claude_p"` or `"opencode_run"`, by 150000 characters (a longer one is `bad_request` naming the limit); rank takes 1 to 64 items of at most 4000 bytes each, neither its criterion nor an item may contain a line break or another control character except a tab (U+2028 and U+2029 count as line breaks), and the criterion with all item lines must fit into 100000 bytes; levels and rubrics hold 2 to 10 entries (the System One endpoint refuses a single level); a choice has 1 to 255 options with non-blank names. size takes a `task` that is not blank and at most 8 `subsystems` of at most 300 bytes each, none blank or with a line break or control character as for rank; its `scale` is `task` or `step`. An input outside these limits is answered with `bad_request` before any question is asked, so it never opens the cooldown.

The daemon handles a request in this order: the body, an absolute `scope.projectDir`, the decision child check, the project file and repository (as for explore: `config` or `bad_request`), one of the session's `explore.limits.calls_per_conn` call slots, then the question. A request from a decision child (`AIDEVASSIST_DECIDE_CHILD`, sent as `scope.decideChild`) is refused with `scope` before any decision request; the refusal is logged with client and pid. When the decision backend fails (an invalid answer, the cooldown, an endpoint status, a timeout, a failed `claude` child) the answer is `upstream` (502) with the backend's message, for example `gate: decision model (claude_p): no valid noul answer for q0`, or the endpoint's status and reason (`gate: decision model: status 400: model 'x' not found`, at most 200 bytes of it); no verdict or score is made up. A blocked egress check (`decide.egress`) is `upstream` as well and names the check, for example `gate: egress blocked by secrets: the payload holds a secret`. A log line names the tool and the error class only: `decision model: status <code>`, `egress blocked by <check>`, `decision model unavailable (cooling down after an error)`, `timeout`, `canceled` or `failed`. It never holds the input, the endpoint's reason or Claude's error text; the caller's answer holds the detail.

What leaves the machine: the texts go to the decision backend. With `typesafe` that is `decide.url`, with `claude_p` it is Claude, with `opencode_run` the provider of `decide.opencode_run.model`. `decide.url` is local by default; when its host is not a loopback address, every request is scanned for secrets and audited before it is sent (`decide.egress`, see [Decision requests](#decision-requests)). Explore sends to the same backend: not only locations and symbol names, but also the task and the query, and for the `local` planner the path, first comment and declared names of files. A text that passes the limits but exceeds the endpoint's prompt size fails upstream (or reaches the `claude_p` fallback when it is configured, but only up to 150000 characters). Claude's yes/no answers are calibrated and the endpoint's are not, so a gate verdict close to a threshold can differ between the backends. Delegate calls share the decision client with explore: a failed answer, except a refused request (see [Configuration](#configuration)), opens the 15 s cooldown for explore's filtering too, and `/v1/status` counts their requests. Their verdicts are not cached.

```bash
echo '{"question":"Does this change touch the public API?","text":"..."}' | aidevassist cli gate
echo '{"catalog":"answer-complete","text":"Question:\nWhich file holds the schema?\n\nAnswer:\nschema.go"}' | aidevassist cli gate
echo '{"criterion":"relevance to the login flow","items":["auth.go","README.md"]}' | aidevassist cli rank
echo '{"text":"...","criterion":"clarity","rubric":["unclear","mostly clear","clear"]}' | aidevassist cli judge
echo '{"task":"Add a --json flag to the status command"}' | aidevassist cli size
echo '{"base":"origin/main","findings":[{"source":"code-review","file":"a.go","line":12,"title":"unchecked error"}]}' | aidevassist cli triage
echo '{"state":"...","type":"choice","instructions":"Which area does it touch?","options":{"api":"the public API","internal":"internals only"}}' | aidevassist cli decide
```

`POST /v1/delegate/triage` is the one delegate tool that asks no model. It takes `{"root"?, "base", "findings": [{"source", "file", "line"?, "title", "detail"?}]}` and returns `{"git": {"clean", "branch", "head"}, "findings": [{"index", "where"}]}`, every finding in input order. `where` places a finding against the commits of `HEAD` since the merge base with `base`: `hunk` (its line was changed), `near` (at most 3 lines from a change), `file` (the file changed, the line is elsewhere or missing) or `outside` (the file did not change, or the path leaves the root). Uncommitted and untracked changes do not count; `git.clean` is false when they exist. `root` follows the rules of [Explore](#explore). Limits: 1 to 200 findings, `source` at most 64 bytes, `title` one line of at most 300 bytes, `detail` at most 4000 bytes, `source`, `file` and `title` not blank; `base` is a branch, tag or commit of at most 256 bytes. An input outside them, a `base` that names no commit and one without common history with `HEAD` are `bad_request`; a root outside the session's scope is `scope`, a rejected project file (also that of `root`) is `config`, and a failing `git` is `internal`, never a partial answer. The tool writes nothing (unless `debug.collect` is on, see [Session data](#session-data)) and sends nothing: it only runs `git` (`explore.bin.git`), and git does not refresh the index. See [specs/triage.md](specs/triage.md).

The MCP server of a session (`aidevassist mcp`) offers `gate`, `rank`, `judge` and `size` next to `explore` (`readOnlyHint`, not idempotent), `triage` (`readOnlyHint` and idempotent; like `explore` it uses the client's roots), and `summarize`, `draft` and `run_task` (not `readOnlyHint`, because they write their out file; not idempotent). With `advise.mode` other than `off` it also offers `advise`, see [advise.md](advise.md); it asks the daemon once at the start. The descriptions of `gate`, `rank` and `judge` name the entries of the [gate catalog](#gate-catalog) that shipped with the binary; a session that started before an update shows the old names, and the error for an unknown name lists the current ones.

The plugin for opencode starts the same server with `AIDEVASSIST_CLIENT=opencode`. The session id then comes from `_meta` of each call (`ai.opencode/sessionID`), not from `CLAUDE_CODE_SESSION_ID`; without it calls count per process of the server.

### Gate catalog

The binary ships tested questions with a name. `catalog: "<name>"` replaces the caller's `question` (gate), `criterion` and `levels` (rank) or `criterion` and `rubric` (judge), so the wording is the same in every call.

| Entry                           | Tool  | What it asks                                             | What to pass                                                        |
| ------------------------------- | ----- | -------------------------------------------------------- | ------------------------------------------------------------------- |
| `answer-complete`               | gate  | Is every part of the question answered?                  | `text`: the question under `Question:`, the answer under `Answer:`  |
| `commit-message-matches-diff`   | gate  | Is the commit message about the same change as the diff? | `text`: the message under `Commit message:`, the diff under `Diff:` |
| `question-is-about-the-program` | gate  | Is it a technical question about a program?              | `text`: the question alone                                          |
| `relevance-to-task`             | rank  | How relevant is each item to a task?                     | `context`: the task in one line; `items`                            |
| `summary-faithfulness`          | judge | Does the summary stay with its source?                   | `text`: the source under `Source:`, the summary under `Summary:`    |

- Each label stands on its own line with its text below it, and a blank line separates the two parts. The questions were measured in this form; nothing checks it. `question-is-about-the-program` judges the kind of question, because the model does not see the repository.
- Keep the text short, a diff of a few hundred lines at most: long texts run into `decide.timeout_ms`.
- `context` belongs to the entries of rank. It is required there, has no line break, and shares the 2000 bytes of a criterion with the entry's own words (1976 bytes are left for `relevance-to-task`). Without `catalog` it is an error.
- An unknown name, a name of another tool and `catalog` together with an own question are `bad_request`; the message lists the entries of the tool. No question is asked and no cooldown opens.
- The answer carries `catalog` and `catalogHash`, the first 12 hex digits of the SHA-256 of the entry's file. The hash says which wording was asked; it is no security measure.
- An entry may set `accept` and `reject`, but only stricter than the defaults of `gates.accept` and `gates.reject`, and the stricter one of entry and daemon applies. No shipped entry sets them.
- `aidevassist cli gates` prints the catalog of the binary as JSON and needs no daemon. After an update without a restart of the daemon its hashes can differ from the ones in an answer.
- Neither a project file nor the daemon configuration can add or change entries.

To add an entry, write `services/aidevassist/internal/gates/catalog/<name>.toml` and its cases in `policy/fixtures/<name>.toml`: at least one `accept` and one `reject` case for gate, one `high` and one `low` case for judge, one ranking for rank. Questions, criteria and rubric levels are one line of at most 200 bytes without "and" or "or" (one property per question, see [llm-endpoints.md](llm-endpoints.md)); a description has at most 120 bytes. Then run the tests in `services/aidevassist`, and the live test against a real decision model. `-count=1` is needed because Go's test cache does not see changes in `policy/fixtures/`:

```bash
go test -count=1 ./internal/gates
AIDEVASSIST_LIVE_DECIDE_URL=<url> go test -count=1 ./internal/gates -run TestLiveCatalog -v
```

### Summarize and draft

`POST /v1/delegate/summarize` and `POST /v1/delegate/draft` run the generative loop (see [Generative loops and egress](#generative-loops-and-egress)) with the caller's instructions and files. Both take the same input and return the same output.

| Tool      | Input                        | Output                                                                                                             |
| --------- | ---------------------------- | ------------------------------------------------------------------------------------------------------------------ |
| summarize | `{"instructions", "files"?}` | `{"backend", "source", "path"?, "text"?, "route"?, "reason"?, "check"?, "fallback"?, "model"?, "judge"?, "bytes"}` |
| draft     | `{"instructions", "files"?}` | the same                                                                                                           |

- `instructions` must not be blank and are bounded only by the body limit and the 1 MiB payload limit (see [Generative loops and egress](#generative-loops-and-egress)), which counts them together with the files on `claude_p` and `external` (`route` has no limit); `files` are paths relative to the repository root. The daemon puts a fixed lead in front of the instructions: `Summarize the material below as these instructions ask:` or `Write a draft as these instructions ask, from the material below:`.
- The full answer is written to `<git common dir>/aidevassist/out/<tool>-<YYYYMMDDTHHMMSSZ>-<8 hex>.md` (directory 0700, file 0600, created exclusively through `os.Root`, no symlink followed); worktrees share the main `.git`. The output carries only its absolute `path`: read the answer from there. `text` holds the answer only when that file could not be written (the failure is logged and a partly written file is removed). A route result writes no file. Out files are not rotated.
- `backend` is the backend that answered or was tried last, `source` the source of the effective `loop.backend`. `route: "claude"` means the controlling session does the work itself; `reason` is `policy` (`loop.backend = "route"`: `backend` is `route`, no model ran and nothing was read or sent), `subagent` (run_task only, see [Run task](#run-task)), `timeout`, `canceled`, `failed`, `no_model` or the egress block reason, and `check` names the egress check that blocked. `fallback` (`llm_failed`, `judge_rejected`, `judge_failed`, `instructions_too_long`) says why the child of `loop.fallback` (`claude_p` by default) ran, or was due, after `external`; `instructions_too_long` means that the instructions leave the judge no room for an answer, so nothing was sent and `bytes` is 0; `model` is the external model that answered, `judge` the judge's verdict on its answer (`{"verdict", "follows", "refuses", "unfinished", "model"}`), `bytes` the cleared bytes sent to `llm.url` (0 when nothing was sent). `check` together with `fallback: "judge_failed"` and `bytes` above 0 means that the task was sent and only the judge's request was blocked by the check of a remote `decide.url`: the child of `loop.fallback` does not run then, and the unjudged answer is not returned.
- An egress block is HTTP 200 with `route: "claude"`: a caller must read `route`, not only the status.
- A file of the class C3 in `files` is `bad_request` with every backend, and a C2 file blocks an `external` call with `check: "class"`, see [Data classes](#data-classes).

The daemon handles a request in this order: the body (as for gate), blank instructions (`bad_request`), a request from a nested agent (`scope.depth` above zero: `scope`, before anything else), an absolute `scope.projectDir`, the decision child check, the project file and repository (`config` or `bad_request`), one of the session's call slots, for `run_task` the refusal of a repeated task (`scope`, see [Run task](#run-task)), then the loop under a 5-minute deadline. An invalid file path, a missing or unreadable file and a payload over the limit are `bad_request` (with `route` only the invalid path, because no file is read); any other loop error is `internal`. The daemon's HTTP server sets no read or write timeout, so the deadline is the only limit; an MCP client may give up earlier, and the daemon still finishes and writes the out file.

```bash
echo '{"instructions":"the error handling","files":["services/aidevassist/internal/egress/check.go"]}' | aidevassist cli summarize
echo '{"instructions":"a release note for the egress fixes","files":["docs/daemon.md"]}' | aidevassist cli draft
```

### Run task

`POST /v1/delegate/run_task` carries out a task (a code change, a fix, a write-up) from the caller's instructions and files. It takes the same input and returns the same output as summarize and draft (see the table above), and the daemon handles a request in the same order under the same 5-minute deadline. The daemon never edits the worktree: the result is text (for example a unified diff or complete files) that the controlling session applies and reviews; the judge checks completeness and form, not the correctness of a diff.

- The fixed lead in front of the instructions is `Carry out the task below as these instructions ask, from the material below. You cannot run commands or change files: answer with the finished result only, for code changes as a unified diff against the given files or as the complete changed files.`
- With `claude_p` or `opencode_run` the daemon does no work: the answer, here for `claude_p`, is HTTP 200 `{"backend":"claude_p","route":"claude","reason":"subagent","bytes":0}` and the controlling session runs the same task itself as a subagent. No `claude -p` child starts, no `loop.claude_p.max_children` slot is taken and no out file is written. The checks before it (body, scope, project file, call slot, file paths) still run, so an invalid file path is still `bad_request`; the payload limit and the file check do not apply, because nothing is read or sent.
- With `route` the daemon does no work either: the answer is HTTP 200 `{"backend":"route","source":"<source>","route":"claude","reason":"policy","bytes":0}`, for `summarize`, `draft` and `run_task` alike: no child, no slot, no egress check, no audit line, no out file, no payload limit or file check. The checks before it (body, scope, project file, call slot, file paths) still run.
- With `external` the call goes through the egress checks, the chat request to `llm.url`, the judge and the audit exactly like summarize and draft, and the accepted answer is written to `run_task-<YYYYMMDDTHHMMSSZ>-<8 hex>.md` in the out directory; only `path` comes back.
- A failed external attempt (`fallback` `llm_failed`, `judge_rejected` or `judge_failed`, or `instructions_too_long` when nothing was sent because the instructions leave the judge no room for an answer) starts no child of `loop.fallback`: it routes to claude with the reason `subagent`, `backend` stays `external` and `fallback` is kept. When the deadline has already passed at that point, the reason is `timeout` or `canceled` instead. When the egress check of the judge's request blocked, `fallback` is `judge_failed` and `reason` and `check` are those of the block. An egress block or an empty `llm.models` routes as for summarize and draft.
- After any `route: "claude"` answer of `run_task` (reason `subagent`, `policy`, `no_model`, `timeout` or an egress block reason, a failed external attempt included), the same task is refused for 30 minutes with HTTP 403 `scope` and the message `run_task: this task was already handed back to this session: do the work yourself with your own tools and do not call run_task for it again`. The same task means: the same session (`scope.sessionId`, without one `scope.pid`; a subagent shares its session's MCP server), the same repository (git common directory, worktrees included), byte-equal instructions and the same set of `files` names. File contents are not compared, and reworded instructions are a new task. A refused call starts no child, runs no egress check, sends nothing, writes no file and does not extend the 30 minutes. The same task sent again while its first call still runs is refused the same way, so of two identical calls at once only one runs. An accepted external answer, a call that ended in an error and a canceled call are not remembered. The daemon keeps at most 256 hashes in memory, the oldest leaves first; it stores no text of the task, and a restart or idle exit forgets them (the debug records hold it when `debug.collect` is on, see [Session data](#session-data)). A CLI call without `CLAUDE_CODE_SESSION_ID` has a new process id every time and is never refused.
- A file of the class C3 in `files` is `bad_request` with every backend, and a C2 file blocks an `external` call with `check: "class"`, see [Data classes](#data-classes).

```bash
echo '{"instructions":"add a test for the payload limit","files":["services/aidevassist/internal/egress/check.go"]}' | aidevassist cli run_task
```

## Configuration

The daemon configuration is `~/.config/aidevassist/config.toml` (`$XDG_CONFIG_HOME` is honored). The schema lives in `internal/config/schema.go`; every key has a class.

[local-stack.md](local-stack.md) shows which endpoint each feature needs and how to run one.

| Class      | Meaning                                                             | In a project file                                   |
| ---------- | ------------------------------------------------------------------- | --------------------------------------------------- |
| `strict`   | upstream endpoints, binary paths, limits, egress checks, trust rule | not allowed; the whole project file is rejected     |
| `policy`   | where data may go                                                   | allowed; a value that adds a recipient needs trust  |
| `tuning`   | budgets and timeouts                                                | allowed; clamped to the daemon's bounds             |
| `restrict` | what may leave a path                                               | allowed; adds to the daemon's list, no trust needed |

```bash
aidevassist config check                 # invalid, unknown and missing keys (exit 3 if any)
aidevassist config set decide.url http://127.0.0.1:8080
aidevassist config unset decide.model    # remove a key, known or not
aidevassist config show                  # key, value, source, class, note
aidevassist config show --project .      # merged with the project file of this repository
aidevassist config edit                  # change keys in an interactive view (needs a terminal)
```

`config set` and `config unset` rewrite the file; comments in it are not kept. A file that is a symbolic link stays one: its target is rewritten. A link whose target does not exist is an error, also for the daemon, which does not fall back to the defaults.

`config edit` lists every key with its value and source and changes the daemon configuration in the terminal. Every accepted change is written at once, so there is nothing to save when you leave, and as with `config set` the comments in the file are lost. It also opens a file with invalid or unknown keys, so it is the shortest way to repair one: Enter replaces an invalid value, `d` removes a key from the file. A change that drops patterns from a `data_classes` list, replaces or removes an invalid `data_classes` key, removes an unknown one, or may remove an unknown key below the edited `data_classes` key asks first, because it may lift a restriction. When the edited key, or an unknown key below an edited `data_classes` key, changed on disk in the meantime, nothing is written and the view shows the new state. The editor does not touch the daemon; apply the changes with `systemctl --user try-restart aidevassist.service`.

`config show` prints a table in a terminal and tab-separated lines (key, value, source, class, note) otherwise, so that scripts keep a stable format. `--format table|tsv|json` selects one. In the table an empty string is `(empty)` and an empty list `(none)`, and a value with characters that are not printable is quoted.

`config check` prints one tab-separated line per finding: `invalid`, key and reason for a key the daemon refuses (an unknown key has the reason `unknown key`; a key that the file defines twice, as `"llm.url" = …` and below `[llm]`, is invalid too, and none of its values applies), and `missing`, key, default and prompt for a key that must be set and is not. It exits with 0 without a finding, 3 with at least one, and 1 when the file cannot be read or is not valid TOML. A TOML error names only the line and, if it is a known key, the key, never the text of the file, and no error quotes the value of a `*.token_file` key: the key holds only the path of the file, but a token may be pasted there by mistake. Nor is the value of a `*.url` key quoted, which may hold credentials.

The daemon and `config show` refuse a file with an invalid or unknown key, for example a key that a newer version removed. To repair the file, run the installer again: it names these keys, offers to remove them and starts the daemon with the repaired file. An invalid or unknown `data_classes` key is different, because removing it lifts a restriction: with `--yes` the installer exits with 3, removes nothing and names the key and the reason (a `--set` still replaces a key with an invalid value; for an unknown key, set the intended key and remove the unknown one with `config unset`); in a terminal it says so before it asks. By hand, use `config edit`, or remove a key with `config unset` or correct it with `config set` (all of them work while other keys are invalid), then bring the socket back, because it stops after repeated failed starts of the daemon:

```bash
systemctl --user reset-failed aidevassist.service aidevassist.socket
systemctl --user start aidevassist.socket
```

The decision keys are all `strict`. `decide.backend` selects the decision backend: `typesafe` (the default) scores through the System One endpoint `decide.url`, `claude_p` through a `claude -p` child per decision, `opencode_run` through an `opencode run` child per decision (see [opencode children](#opencode-children)). `decide.url` is required only while `decide.backend = "typesafe"`. `decide.url` and `llm.url` may end in `/v1`. A redirect of `decide.url` is not followed; a 3xx answer is an error. `decide.model` (default `jev-latest`, must not be blank) is the model name sent with every endpoint request, and `decide.token_file` (optional, absolute path) holds a bearer token. `decide.timeout_ms` bounds one decision for every backend, for `claude_p` including the wait for a child slot. The default of 15000 ms covers a `rank` call with 64 items (5 to 9 s on a small local model); explore filters after a lens has finished, so an endpoint that hangs delays the lens by up to this time and leaves its hits unfiltered; a `claude -p` child usually needs more, so raise `decide.timeout_ms` (for example to 30000) when you use `claude_p` or the fallback. `decide.fallback = "claude_p"` or `"opencode_run"` (default `off`) answers an HTTP 4xx/5xx of the endpoint, and the cooldown that follows it, through a child of that kind within the time left of `decide.timeout_ms`; timeouts, network errors and invalid 2xx answers stay errors. A failed fallback answer closes the fallback for its own cooldown, so a broken child is not started again for every decision; the endpoint's cooldown is unaffected. `decide.claude_p.model` (default `claude-haiku-5-5`) is the model of the `claude_p` children. Claude's answers are checked against the System One shape and calibrated (yes/no probabilities are sharpened on the logit scale by 2.5, choice and score probabilities normalized, all rounded to 4 places); one invalid answer fails the decision. A child never gets a shortened state: with `claude_p` or `opencode_run` as the backend a state over 150000 characters is refused (explore then leaves its hits unfiltered); as the fallback the child does not step in for it, so the error of the endpoint or its cooldown stays and no fallback cooldown opens. Cooldown (15 s after a failure) applies to every backend and to every user of the decision client; an endpoint status of 400, 413 or 422 opens none, because it refuses one request and says nothing about the next; the verdict cache applies to every backend but serves explore only.

`decide.egress` says whether requests to `decide.url` pass the egress check (see [Decision requests](#decision-requests)). `auto` (the default) checks them unless the host of `decide.url` is `localhost`, in 127.0.0.0/8 or `::1`; no name is resolved, so every other host is checked. `on` always checks and `off` never does, for a decision model in your own network. With `decide.backend = "claude_p"` the key has no effect. It is independent of `egress.scan_secrets`, which governs the generative loops only. Loopback says nothing about forwarding: set `on` when a gateway on this machine passes requests on to another one. The check has a limit of `decide.timeout_ms` of its own, in addition to the request. The scan itself takes milliseconds; a request that waits for a free scan longer than this limit is blocked with `the secret scan failed`.

### opencode children

`opencode_run` lets [opencode](https://opencode.ai) 2 or newer do the work that a `claude -p` child does. Each part is switched on its own; nothing uses it by default.

| Key                                                                   | Meaning                                                                                                |
| --------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------ |
| `decide.backend`, `decide.fallback`                                   | `opencode_run`: an opencode child answers decisions, or steps in when `decide.url` fails               |
| `loop.backend`, `loop.fallback`                                       | `opencode_run`: for `summarize` and `draft`, or after a failed `external` call (`loop.fallback`)       |
| `explore.plan.mode`, `explore.concept.mode`                           | `opencode_run`: plans the lenses of a call, answers concept lenses                                     |
| `advise.backend`, `advise.fallback`                                   | `opencode_run`: the reviewer of `advise`, or after a failed external model, see [advise.md](advise.md) |
| `decide.opencode_run.model`                                           | model of the decisions, `provider/model` or `provider/model#variant`; no default                       |
| `loop.opencode_run.model`                                             | model of loops, plans and concept lenses; no default                                                   |
| `advise.opencode_run.model`                                           | model of the reviewer; no default                                                                      |
| `loop.opencode_run.max_budget_usd`                                    | spend of one child of decisions, loops, plans and concept lenses, default 0.25                         |
| `loop.opencode_run.max_children`                                      | these children at once, default 2; apart from the slots of `claude_p`; read at start                   |
| `advise.opencode_run.max_turns`, `advise.opencode_run.max_budget_usd` | steps (default 12) and spend (default 3) of a reviewer                                                 |
| `opencode_run.config_dir`                                             | configuration directory of the children; empty, the default, gives each child a new empty one          |
| `explore.bin.opencode`                                                | the binary                                                                                             |

In tests with opencode 2.7.0 the free `opencode/*` models refused requests without tools, and decisions and plans send none. So `decide.opencode_run.model` and the model of `explore.plan.mode = "opencode_run"` need a model of another provider.

Start opencode once as the user of the daemon before the daemon uses it: in tests with 2.7.0, one of two children that started at the same time on a machine where opencode had never run failed with `Standalone server exited before reporting readiness`. Later parallel starts worked.

All of them are `strict` except `loop.backend`, `explore.plan.mode` and `explore.concept.mode`, which are `policy`. `config check`, `/v1/status` and `doctor` name a model that is needed and empty.

What a child may do:

- It gets its prompt on stdin and runs as `opencode run --standalone --archived --format json --agent aidevassist -m <model>` with an agent that the daemon defines for this call.
- Decisions and plans have no tools and an empty working directory. Loops, concept lenses and reviewers have `read` and `glob`, nothing else: no `grep`, because a read rule of opencode does not cover it, no shell and no edits. Every C2 and C3 pattern is a deny rule for `read`, and so are `.git` at any depth (a directory or a file: links in it lead out of the repository, and `.git/config` can hold credentials) and every path with a colon (opencode checks such a name in another form, which the other rules do not match). `glob` still shows the names of denied files.
- The path of the repository itself counts for the rules too: in a repository whose absolute path holds a colon or a `.git` directory, a child can read no file. `glob` can list file names behind a directory link, outside the repository too; their content stays unreadable.
- opencode reads what a link leads to, also outside the repository, and checks the name only. So before a child with `read` starts, the daemon walks the tree (no link followed, `.git` directories skipped because they are not readable anyway, ignored and untracked files included) and denies every symbolic link with what lies below it. A directory that it may not open is denied too. Any other error starts no child, and so does a tree of more than 500000 entries.
- The configuration and the plugins of the repository are not loaded, and neither is the `AGENTS.md` in its root. opencode does add the `AGENTS.md` of every directory below the root to the context when a file below it is read, whatever the read rules say about that file. Where such an instruction file (`AGENTS.md` or `CLAUDE.md`) is confidential or a link, its whole directory is denied.
- Two things stay open: a link that is made after the walk, and a hard link or a copy of a denied file, which is readable under its own name.
- The agent of the child and its rules are a configuration file of the call (mode 0600, `OPENCODE_CONFIG`), removed after it. Without `opencode_run.config_dir` the user's own configuration is not loaded: a provider that only it defines is unknown then. A plugin in `opencode_run.config_dir` runs in every child.
- A login stored with `opencode auth` works. A provider key from the environment must be in the environment of the unit, for example through `systemctl --user edit aidevassist.service`.
- A child that is over its budget is stopped. The cost is known after each step, so it can exceed the budget by one step, and a provider that reports no cost has no cap.
- opencode keeps the session of every child, with the prompt and what the child read, in its data directory. No option prevents this.

What is checked before a child starts: everything the daemon sends is scanned for secrets as raw text and gets a line in the egress audit, whatever `egress.scan_secrets` and `decide.egress` say. A finding starts no child, tries no other backend and opens no cooldown. A file of the class C2 that a call names is refused in the same way (`check: "class"`). What a child reads itself is not scanned. An opencode model can send data to any provider, so `opencode_run` counts as a recipient outside this machine and Claude whatever model is set.

`gates.accept` (default 0.85) and `gates.reject` (default 0.35) are `strict`: explore drops hits at or below `gates.reject`, and the gate tool accepts at or above `gates.accept` and rejects at or below `gates.reject`. An entry of the [gate catalog](#gate-catalog) can only tighten them for its own call.

`build.docs_dir` (`policy`, default empty) names a directory relative to the repository root, below which the skill `build` of the plugin commits copies of `design.md`, `spec.md` and `plan.md`; empty means off. A value that is not empty has at most 128 bytes and consists of elements joined by single `/`; each element has only `A-Z a-z 0-9 . _ -`, does not start with `-` and is not `.`, `..` or `.git` (in any case). The skill reads the key with `config show`, the daemon does not, so a change needs no restart.

## Project file and trust

A repository can carry `.aidevassist.toml` in its root. The daemon reads the file of the working tree a session runs in.

```toml
[loop]
backend = "external"

[explore]
tokens_per_lens = 400

[build]
docs_dir = "docs/build"
```

- A strict or unknown key, a value outside its enum, a key defined twice (quoted and nested form), a TOML error, a file that resolves to a path outside the repository or a link whose target does not exist rejects the file as a whole (error code `config`). Only a file that is not there at all counts as no project file.
- A project chooses modes, budgets within the daemon's bounds, additional data classes and the directory `build.docs_dir`. Endpoints, models and tokens always come from the daemon configuration.
- A binary without the key `build.docs_dir` rejects a project file that sets it, as it does with every unknown key, so that every daemon tool answers `config` in that repository.
- `loop.backend = "external"` sends data to a recipient other than this machine and Claude. Unless the daemon configuration already uses that backend, the value applies only after approval. Until then the daemon's value stays in force and the key's source is `project-untrusted`.
- `explore.plan.mode = "local"` needs the same approval: it sends the task and the file map to `embed.url`. `aidevassist trust` names the endpoint of each key it lists.
- `loop.backend`, `explore.plan.mode` and `explore.concept.mode` with the value `opencode_run` need the same approval; the dialog names the model of `loop.opencode_run.model`. `loop.project_may_set` must list `opencode_run` before a project may set it for the loop.
- Tightening (`external` or `opencode_run` to `claude_p`) applies at once.
- `loop.backend = "route"` applies at once, also over `external`: it sends nothing and starts no model. `claude_p` over a daemon `route` applies at once too, because it adds no recipient. `loop.project_may_set` (default `claude_p`, `external`, `route`) limits which values a project may set; a value outside it rejects the file (error code `config`), so `loop.project_may_set = ["route"]` makes a daemon `route` final.

```bash
aidevassist trust            # show the file and what it loosens, then ask at the terminal
aidevassist trust --list
aidevassist trust --revoke
```

An approval pins the SHA-256 of the file under the repository's git common directory in `~/.local/state/aidevassist/trust.json`. It covers every worktree whose file has the same content, and any change to the file withdraws it. `aidevassist trust` needs a terminal, so an agent session cannot approve a file for itself. `trust --revoke` asks only git for the repository, so it also works while the project file or the daemon configuration is rejected. Both change the store under an exclusive lock on `trust.json.lock` beside it, so that two commands at once lose no change and a grant never brings back an approval that was revoked at the same moment. The store belongs to the same user: it protects against loosening through a pull, a merge or a foreign repository, not against a process that edits the store.

While a value is ignored as `project-untrusted`, the first successful answer of `explore`, `gate`, `rank`, `judge`, `size`, `triage`, `summarize`, `draft`, `run_task` or `advise` in a session carries `note` with the file name, the ignored key names and `aidevassist trust`, never a value from the file. The note appears once per session and file content; content that was already reported to the session is not reported again, so a changed file with new content is reported again. The session is `CLAUDE_CODE_SESSION_ID`, without it the calling process, so each CLI call outside a Claude Code session carries the note. The id can be older than the conversation after `/clear` or `/resume`. Subagents share the session, so the first answer may go to a subagent. The daemon keeps at most 256 digests in memory, forgets one 24 hours after the session's last affected answer and forgets all on a restart. Errors and `/v1/decide` carry no note; `config show` and `/v1/config` are unchanged.

### Data classes

The table `[data_classes]` marks paths whose content must not go everywhere. It has the same form in the daemon configuration and in a project file:

```toml
[data_classes]
c2 = ["docs/contracts/**"]
c3 = ["secrets", "deploy/*.tfvars"]
```

- **C2** (confidential): the content goes to this machine and Claude only.
- **C3** (secret): no tool of the daemon sends or prints the content.
- A path that is not listed is C1: every configured recipient may get it. There is no C0, because no check depends on a path being public, so it would mean the same as C1. When a path is in both lists, C3 applies.

By default `c2` is empty and `c3` is `**/.env*`, `**/*.pem`, `**/*.key`, `**/*.p12`, `**/*.pfx`, `**/id_rsa*`, `**/id_dsa*`, `**/id_ecdsa*` and `**/id_ed25519*`. `**/.env*` also covers `.env.example`. A list in the daemon configuration replaces the default, so you can shorten it. The lists of a project file are added to the daemon's: a project can only restrict, which needs no trust, and it cannot remove a pattern. A call on another `root` also gets the marks of the project file there and nothing else from that file; a broken file or an unknown key below `data_classes` ends the call with `config`.

Patterns:

- They are relative to the root of the working tree, with `/` as separator, and case-sensitive.
- `*` matches within one segment, dot files included. `**` is a whole segment and matches any number of segments, also none.
- A pattern that matches a directory covers everything below it: `secrets` covers `secrets/a/b.txt`.
- A pattern without `/` matches at the root only; `**/name` matches at every depth.
- Refused are `?`, any of `, [ ] { } ( ) \`, a leading `!`, a leading or trailing `/`, `./`, `..`, white space at the ends and control characters. Write `*` in place of a refused character.
- A pattern has at most 1,024 bytes.

| Recipient                                                                                                | C2                                                                                                         | C3                                                        |
| -------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------- | --------------------------------------------------------- |
| `llm.url` with `loop.backend = "external"` or `advise.backend = "external"`, whatever host `llm.url` has | blocked by `class`; not in status or diff                                                                  | refused; not in status or diff                            |
| remote `decide.url`                                                                                      | hits are not sent, a planner row is the path                                                               | never sent                                                |
| remote `embed.url`                                                                                       | a planner row is the path                                                                                  | never sent                                                |
| loopback `decide.url` and `embed.url`                                                                    | as C1                                                                                                      | never sent                                                |
| Claude children                                                                                          | as C1                                                                                                      | not named; deny rules (best effort for `Grep` and `Glob`) |
| opencode children                                                                                        | not named; deny rules for `read`; not in status or diff; a hit or planner row as for a remote `decide.url` | not named; deny rules for `read`                          |
| answer of `explore`                                                                                      | as C1                                                                                                      | no lines, symbols or roles; at most the path              |

No hit, summary or map row of a C2 file is sent to a remote `decide.url` or `embed.url`. The host alone decides, not `decide.egress`: `off` switches off the secret scan, not the classes. A C3 file named in `files`, also through a link inside the repository, is `bad_request` with a reason such as `keys/a.pem is C3 (data_classes.c3 pattern **/*.pem)`. A path that leads over more than 40 links counts as C3 as soon as there is any pattern: Linux opens no such file, and the daemon does not follow it further. A path is not content: git status, companions and planner rows may show it.

What the daemon cannot enforce:

- Children with file tools get one `Read(./<pattern>)` deny rule per C3 pattern through `--disallowedTools`. Claude Code applies such a rule to `Grep` and `Glob` on a best-effort basis only. The daemon never points a child at a C3 file; a hard guarantee needs a sandbox.
- A forked transcript (`advise.mode = "full"`) holds what the session already read.
- Text the caller writes (instructions, questions, context, texts of `gate`, `rank` and `judge`) has no path and no class.
- Language servers and the code graph run on this machine and read the project themselves, C3 files included. The daemon withholds what they say about C3 files. The text search and the shell index are the daemon itself: they never open a C3 file.
- A gateway on a loopback address that forwards elsewhere counts as this machine.
- A file whose content was copied or renamed to an unlisted path is C1.
- A planned lens can carry a name that also occurs in a C2 file, and so reach a remote `decide.url`.

Checked with Claude Code 2.1.357 on 2026-12-24, with the command line the daemon builds and one file per case: `Read` refused every C3 file. `Grep` returned no line of a C3 file. `Glob` did not list C3 files. Without the flag, the same questions returned the content.

## Generative loops and egress

The generative tools `summarize`, `draft` (see [Summarize and draft](#summarize-and-draft)) and `run_task` (see [Run task](#run-task)) run through a loop that picks the backend per call, and an egress gate checks every call to a recipient other than this machine and Claude. Ensemble review is not there yet. The judge of an external answer sends the instructions and the answer to `decide.url`, or to a `claude -p` or opencode child with `decide.backend` or `decide.fallback` set to `claude_p` or `opencode_run`, never file content; a request to a remote `decide.url` has a check of its own, see [Decision requests](#decision-requests).

The backend of a call follows the effective `loop.backend`:

- `external` from the daemon configuration applies, recorded with the source `daemon`.
- `external` from the project file applies when the daemon configuration is `external` itself (recorded as `daemon`), when `project.require_trust = false` (recorded as `project`), or when the trust store approves the file's current SHA-256 at the time of the call (recorded as `project`). The gate asks the trust store again and does not rely on the source label; a store that cannot be read counts as no approval.
- `route`, from the daemon configuration or from the project file, applies without approval: no model runs, and the call is answered with `backend` `route`, `route` `claude` and `reason` `policy`, without child, egress check or audit line. A project `external` over a daemon `route` that is not approved stays `route` (recorded as `project-untrusted`).
- `opencode_run` follows the rules of `external`. While the value of a project file is not approved, a daemon `opencode_run` or `route` stays in force.
- Every other case runs `claude_p`.

Before the backend is used, one size check covers `claude_p`, `opencode_run` and `external`, ahead of any child, egress check or request: the prompt (the instructions with the daemon's fixed lead) plus the sizes of the named files, taken from stat without reading them, hold at most 1 MiB (1048576 bytes). Every named file must be a readable regular file inside the repository with no symlink in its path. Otherwise the call is `bad_request`, naming the file, or the total and the limit: no `claude -p` child starts, nothing is sent, no audit line is written and there is no fallback. `run_task` with `claude_p` is exempt, and so is every call with `route`, which reads and sends nothing. The check sees the sizes at that moment: a `claude_p` child reads the files itself and is not bounded if they grow later.

`claude_p` runs one `claude -p` child (`explore.bin.claude`, model `loop.claude_p.model`, at most `loop.claude_p.max_budget_usd`) in the repository root with read-only tools (`Read`, `Grep`, `Glob`), without any settings file (the hooks of a repository must not run), `EXPLORE_DEPTH=1` and `AIDEVASSIST_DECIDE_CHILD=1`, in one of the `loop.claude_p.max_children` slots it shares with concept lenses and decision children. When the child fails (slot wait, timeout, cancel, exit status, error answer, empty answer), the answer is `{"route":"claude"}` with the reason `timeout`, `canceled` or `failed`: the controlling session does the work itself. A failed child never switches to external. `run_task` never starts a child: in `claude_p` mode it answers `{"route":"claude","reason":"subagent"}` at once and takes no slot; the same task from the same session is then refused for 30 minutes, after the session's call slot and before the loop (see [Run task](#run-task)). The loop sets no deadline of its own: `summarize`, `draft` and `run_task` give each call 5 minutes. A request from a decision or loop child (`scope.decideChild`) or from a nested agent (`scope.depth` above zero) is refused before anything runs.

`opencode_run` runs one `opencode run` child with `loop.opencode_run.model`, see [opencode children](#opencode-children). A failed child gives `{"route":"claude"}` with the same reasons. A call that names a C2 file, or whose prompt does not pass the secret scan, starts no child: `route: "claude"` with `check` and `reason`. It does not pass the egress checks below, which are for `llm.url`.

With an empty `llm.models` an external call returns `{"route":"claude","reason":"no_model"}` before any egress check: no egress check runs and nothing is sent or audited. Otherwise `external` runs the egress checks in this order. Every check fails closed: an error counts as a failure. A call blocked by one of these checks returns 200 `{"route":"claude"}` with the blocking `check` and `reason`; nothing is sent and the child of `loop.fallback` is not tried. An answer with a `check` and `fallback: "judge_failed"` is the other case: the task was sent and the judge was blocked, see [Decision requests](#decision-requests).

1. `policy`: the backend rule above, run again.
2. `origin` (paths): every file path must be relative, clean and inside the repository.
3. `class`: a file of the class C2 or C3 blocks, before git runs and before a file is opened (see [Data classes](#data-classes)). C3 files are already refused before the gate.
4. `origin` (tracked): with `egress.tracked_only` (default true) every path must be an exact name in the output of `git ls-files --cached` (the index counts; a directory or a glob never matches; 30 s timeout).
5. `payload`: the caller's text and all files together hold at most 1 MiB (1048576 bytes). The size check above already applied this limit to the file sizes; this step applies it to the bytes the gate reads, so a file that grew in between still blocks. Files are never truncated.
6. `origin`: the gate reads every file itself, through an `os.Root` opened on the repository root, so an open never leaves the repository, even when a parent directory is swapped for a symlink after the check. A symlink anywhere in the path is refused, and only regular files are read, opened with `O_NOFOLLOW` and `O_NONBLOCK`. What was checked is exactly what may be sent. A concurrent swap of a directory for a symlink inside the repository can still make the open reach another file of the repository, never one outside it.
7. `secrets` (with `egress.scan_secrets`, default true): the daemon scans the text and every file, joined with a newline, in one piece and in its own process. The scanner is the Go library Betterleaks with its default rules and 22 rules of gitleaks 8.30.1. It decodes base64, hex, percent and unicode escapes and scans the result again, up to five times. The rules are part of the binary: no file of a repository (`.gitleaks.toml`, `.betterleaks.toml` or their ignore files) and no environment variable changes them. An inline marker such as `gitleaks:allow` hides no finding and is none itself. A password in a URL is a finding, except on hosts such as `example.com`. A finding blocks with `the payload holds a secret`; nothing names the rule. Everything else that is not a clean result blocks with `the secret scan failed`: an error of the scanner, the end of the call, and the limit of 30 s, which includes the wait for a free scan. As many scans run at once as Go uses processors, at least two, over all tools and records. Tracked means that the path is in the index, not that the content is committed: the bytes scanned and sent are the working-tree content, uncommitted edits included.
8. `strict_public_remote` (with `llm.strict_public_remote`, default false): any configured git remote blocks with the reason `remote <name> may be public; with llm.strict_public_remote = true every configured remote blocks because publicity cannot be decided offline`. A repository without a remote passes.
9. `audit`: one line in `$XDG_STATE_HOME/aidevassist/egress.jsonl` (default `~/.local/state/aidevassist/egress.jsonl`; directory 0700, file 0600). If the line cannot be written, the call is blocked.

A cleared call is not sent when the instructions with the daemon's fixed lead leave the judge no room for at least one byte of an answer within its 100000 bytes: it continues as after a judge failure with `fallback: "instructions_too_long"`, the audit holds its `allowed` line and no `sent` line, and a blocked call ends as blocked, whatever its length.

After the checks pass, the loop sends the chat request to `llm.url` (`POST /v1/chat/completions`, model `llm.models[0]`, `max_tokens` from `llm.max_tokens`, `reasoning_effort` `low`, the bearer token read from `llm.token_file` on every request, a 3-minute budget for all attempts, no redirect followed): the cleared text, then every cleared file framed as `--- file: <path> ---` and `--- end of file ---`. No file is read again, and `bytes` counts the cleared bytes, not the framing. A status of 429, 502, 503 or 504 is retried up to twice with the same bytes, after 2 and 10 seconds or the longer `Retry-After`, unless the wait does not fit into the budget; the audit holds one `sent` line for all attempts. An answer that is not finished (`finish_reason` `length` or `content_filter`) counts as a failed request, so a text cut at `llm.max_tokens` is never judged or returned. The log names the failure (`status <code>`, `truncated`, `filtered`), never the endpoint's text. The decision backend then judges the answer with three `noul` questions in one request over the instructions and the answer (at most 100000 bytes, never file content): does it carry out the instructions (`follows`), does it refuse or only announce the work (`refuses`), does it break off or leave placeholders (`unfinished`). The verdict is `reject` when `follows <= gates.reject` or one of the defects is at or above `gates.accept`, `accept` when both defects are at or below `gates.reject`, and `uncertain` otherwise; only `accept` passes. The judge checks completeness and form, not faithfulness to the files. When the request fails (including an unreadable token file and the timeout) or the judge does not accept (reject, uncertain, an error other than a blocked egress check, the cooldown, an answer too long for the judge), the loop runs the child of `loop.fallback` exactly once and labels the output with `fallback` (for `summarize` and `draft`; `run_task` instead routes to claude with the reason `subagent` and keeps `fallback`); that answer is not judged, and its failure returns `{"route":"claude"}`. When the call's deadline has already passed, that child is skipped and the call routes to claude with `timeout` or `canceled`.

An audit line holds `ts`, `tool` (decision requests only), `repo`, `model`, `bytes`, `files`, `source`, `trustSha256` (the approved file hash when the source is `project`), `verdict` and, depending on the verdict, `check` or `result`. `verdict` is `allowed` (every check passed; `model` is `llm.models[0]`), `blocked` (with the blocking `check`) or `sent`: the outcome of a cleared call, written after the request, with the `model` that answered (or the requested one when no answer came) and `result` `accepted`, `rejected`, `judge_failed` or `llm_failed`. `llm_failed` does not prove that the payload reached the endpoint: an unreadable token file fails before the request. A `sent` line that cannot be written is logged and does not change the answer. Blocked calls are written too, except policy blocks. No audit line, log message or block reason contains payload text, file content, secrets, tokens, answers, matches of the secret scan, remote URLs or the error text of the endpoint or Claude. This holds with `debug.collect` on too.

After a panic in the scan library the scanner stays off until the daemon restarts, because the library may have lost a rule: everything that needs a scan is blocked with `the secret scan failed`, and calls that need none go on working. The log has one line about it, with the type of the panic and without its value. `systemctl --user restart aidevassist.service` brings the scanner back, and so does the next start after an idle exit. `doctor` builds a scanner of its own and does not show this state. When the scanner cannot be built at the start, the daemon runs without it and blocks in the same way; `doctor` then shows the reason.

### Decision requests

With an active check (`decide.egress`, see [Configuration](#configuration)) every request to `decide.url` is checked before it is sent: `gate`, `rank`, `judge`, `size`, `/v1/decide`, the filter and the `local` planner of `explore`, and the judge of `summarize`, `draft`, `run_task` and `advise`. Verdicts from the cache send nothing and are not checked. `size` cuts a long task before it asks and has the whole text checked first, so that a secret across the cut is found. There is no policy, origin or remote check, because a decision request carries text and no files. Hits in C2 files are left out of a request to a remote `decide.url` before this check, see [Data classes](#data-classes).

1. `secrets`: the state, the instructions and the criteria of the request are scanned as they are, before JSON escaping, with the scan of step 7 above, whatever `egress.scan_secrets` says. A finding, a failed scan and a scan that does not finish within `decide.timeout_ms` all block.
2. `audit`: one line in `egress.jsonl`, written before the request. If it cannot be written, the request is blocked.

Every request is scanned alone, also when several arrive at once, so none gets the verdict of another. On a machine with four cores 3 KB take about a millisecond and 1 MB takes less than a second; the first scan after the start takes some 40 ms, because it compiles the rules it needs.

A blocked request sends nothing, opens no cooldown and is never answered by Claude instead, also not with `decide.fallback = "claude_p"`. `gate`, `rank`, `judge`, `size` and `/v1/decide` return the error (`upstream`), the filter of `explore` keeps the hits with a gap, and the `local` planner ranks by similarity and by the words of the task. When the judge of an external answer is blocked, the task has already gone to `llm.url`: the call ends with `route: "claude"`, `fallback: "judge_failed"` and the `check` and `reason` of the block, no child of `loop.fallback` starts and the unjudged answer is not returned. `advise` answers `unavailable` with the reason `egress`.

An opencode child (`decide.backend` or `decide.fallback = "opencode_run"`) has the same scan and audit line with `decide.opencode_run.model` as `model`, whatever `decide.egress` says. It covers the state, the questions and their ids, has `decide.timeout_ms` of its own and takes no time from the child. With such a fallback `size` has the whole task checked before it asks a local `decide.url`, because nobody knows in advance who answers, and hits in C2 files stay here as for a remote `decide.url`.

The audit line of a decision request names the `tool` (`gate`, `rank`, `judge`, `size`, `decide`, `explore`, `summarize`, `draft`, `run_task` or `advise`). Its `source` is `daemon`, `files` is 0, `model` is `decide.model`, `bytes` counts the scanned text, and the verdict is `allowed` or `blocked`; there is no `sent` line. `allowed` means cleared, not received: the request may still fail.

## Session data

With `debug.collect = true` the daemon keeps what a session sent, what it got back and the steps in between, so that you can debug a session and improve the tools with real data. It is off by default, and then the daemon writes nothing of this and the session wrapper sends no extra request.

| Key               | Default | Meaning                                                            |
| ----------------- | ------- | ------------------------------------------------------------------ |
| `debug.collect`   | `false` | record every `POST` call                                           |
| `debug.max_mb`    | `100`   | size limit of the directory in MB (1048576 bytes each), 1 to 10000 |
| `debug.keep_days` | `30`    | days a segment is kept, 1 to 365                                   |

All three keys are `strict`: a project file that sets one is rejected as a whole (`config`), so no repository can switch the collection on. A reload applies a change. While the option is on, the daemon logs the directory at start and at each reload. An MCP session reads the switch once at its start.

```bash
aidevassist config set debug.collect true
systemctl --user reload aidevassist.service
aidevassist cli debug --format table
jq -c 'select(.session == "<id>")' ~/.local/state/aidevassist/debug/*.jsonl
```

The records are JSON lines in `$XDG_STATE_HOME/aidevassist/debug` (default `~/.local/state/aidevassist/debug`; directory 0700, files 0600), in segments `calls-<YYYYMMDDTHHMMSSZ>-<n>.jsonl` (UTC). A segment ends at a tenth of `debug.max_mb` (at least 1 MB) and at the end of the UTC day. The daemon removes segments older than `debug.keep_days`, then the oldest ones until the directory is within `debug.max_mb`: at its start, at a reload and with each new segment, also with the option off. The current segment comes on top of the limit. Nothing is removed while the daemon does not run. Removing the directory with `rm -r` is always safe.

### Record format

| Field               | Content                                                                                                                                                                |
| ------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `v`                 | format version, 1                                                                                                                                                      |
| `ts`                | arrival of the call, UTC                                                                                                                                               |
| `version`, `commit` | the daemon's build                                                                                                                                                     |
| `session`           | `scope.sessionId`, for `advise` the `session_id` of the input when it is set; only an id in UUID form or an opencode id (`ses_` and letters and digits), else left out |
| `pid`, `depth`      | from the scope, left out when 0                                                                                                                                        |
| `client`            | `mcp` or `cli`                                                                                                                                                         |
| `decideChild`       | true for a call from a decision child                                                                                                                                  |
| `seq`               | counter of the daemon process; a gap means dropped records                                                                                                             |
| `tool`              | `explore`, `gate`, `rank`, `judge`, `size`, `triage`, `summarize`, `draft`, `run_task`, `advise` or `decide`; `unknown` for a refused call of another name             |
| `rejected`          | true for a call the session wrapper refused, so that it never reached a tool of the daemon                                                                             |
| `status`, `code`    | HTTP status and, from 400 on, the error code; none for a refused call                                                                                                  |
| `ms`                | duration of the call                                                                                                                                                   |
| `gates`             | `gates.accept` and `gates.reject` of that moment                                                                                                                       |
| `request`           | the request body; a body that is not JSON is a string. For a refused call `{"tool", "arguments"}` as they were sent                                                    |
| `response`          | the response body; for a refused call the error text                                                                                                                   |
| `steps`             | what happened in between, each with `kind` and `ms`                                                                                                                    |
| `truncated`         | true when a value was cut or replaced by its size, `{"omittedBytes": n}`                                                                                               |
| `withheld`          | `secret` or `scan_failed`: the record holds no request, no response and of each step only `kind` and `ms`                                                              |

| Step       | Content                                                                                                                                                                  |
| ---------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `decision` | one question to the decision model: `state`, `questions`, `answers`, `model`, `backend` (`endpoint`, `claude_p`, `opencode_run`, `fallback`; none when nobody was asked) |
| `child`    | one `claude -p` or `opencode run` child: `args`, `stdin`, `stdout` (for opencode the answer text); never its environment                                                 |
| `filter`   | the relevance filter of a lens: `query`, `items`, `scores`, `reject`, `dropped` (indices into `items`)                                                                   |
| `external` | one request to `llm.url`: `prompt` without the appended files, `answer`, `model`                                                                                         |
| `answer`   | the text of an out file                                                                                                                                                  |
| `journal`  | the line written to the explore or advise journal                                                                                                                        |

A failed step has `error`. A string holds at most 64 KiB, a record at most 1 MiB; of one call at most 16 MiB are looked at. A slow disk or scan never delays a call: when the queue (64 records or 32 MiB) is full, a record is dropped, and the log holds the number. A failure of the recorder changes no answer.

Reads (`GET`) are not recorded. When an MCP client calls an unknown tool or sends arguments that do not match the schema, the wrapper answers by itself; with the option on it then reports the call in the background to `POST /v1/debug/rejected`. The daemon answers that request with 204 whether it records or not.

### Content protection and its limits

Records hold repository content: diffs and status of advise briefs, the file digests of the planner, locations and symbols, code that callers pass and code that model answers quote. Content of the class C2 is among it. Do not share the files unreviewed, and do not feed them to a remote model without a review.

Not recorded are what a child reads with its own tools, the files appended to a request to `llm.url`, requests to `embed.url`, inputs that `aidevassist cli` refuses itself, and the session commands `flow plan_load`, `flow verify` and `flow merge`.

Before a record is written, all of it is scanned for secrets with the scan of the [egress checks](#generative-loops-and-egress), uncut, also when `egress.scan_secrets` is false. A finding gives `withheld: "secret"`; a failed scan gives `withheld: "scan_failed"`. One record is scanned at a time, so that records never take the scans of calls. A scan that takes longer than 30 s is given up, and the records behind it wait for its real end within 30 s of their own or are withheld too. Content whose decoded form grows beyond four times its size plus 1 MiB is not scanned and is withheld as `scan_failed` too. The limits:

- Secrets are scanned, confidential text is not.
- Protection of C3 content in the output of models is best effort, see [Data classes](#data-classes).
- The end of a child's stderr, the endpoint's reason in a decision error and the planner's file digests are scanned only as cut.

Audit lines and log messages still hold no payload text, nothing new leaves the machine, and out files are unchanged.

### Summary

`aidevassist cli debug [--dir <dir>] [--format json|table]` reads the directory without the daemon: `calls` and `rejected` per tool, `errorCodes`, `p50Ms` and `p95Ms` (without refused calls), the ten most frequent `errorMessages`, and the number of `withheld`, `truncated` and `skipped` (unreadable) lines.
