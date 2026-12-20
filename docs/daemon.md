# Daemon

`aidevassist daemon` is one process per user. It holds the complete configuration and enforces it for every session. Sessions talk to it over a unix socket; it never opens a network listener.

## Start and stop

The daemon is started by systemd through socket activation (`units/`). There is no other way to start it in production and no auto-spawn.

| Action                      | Command                                                        |
| --------------------------- | -------------------------------------------------------------- |
| Enable                      | `systemctl --user enable --now aidevassist.socket`             |
| Reload the configuration    | `systemctl --user reload aidevassist.service` (sends `SIGHUP`) |
| Restart after an update     | `systemctl --user restart aidevassist.service`                 |
| Logs                        | `journalctl --user -u aidevassist`                             |
| Without systemd (CI, tests) | `aidevassist daemon --foreground --socket <path>`              |

- The daemon reads its configuration before it serves. An invalid file stops the start; an invalid file on reload keeps the running configuration.
- It exits with code 0 after `daemon.idle_exit_ms` without a connection. The socket unit stays active and the next connection starts it again.
- On `SIGTERM` it stops accepting requests and waits up to `daemon.drain_timeout_ms` for running ones.
- In foreground mode a lock file next to the socket (`<path>.lock`) allows one daemon per socket and lets a new start replace a stale socket file.
- Connections from another user are closed (`SO_PEERCRED`).

## Endpoints

HTTP/1.1 with JSON bodies over the unix socket, for example `curl --unix-socket "$XDG_RUNTIME_DIR/aidevassist/daemon.sock" http://x/v1/status`.

| Endpoint                          | Content                                                                             |
| --------------------------------- | ----------------------------------------------------------------------------------- |
| `GET /v1/health`                  | version, build, pid, uptime, protocol number                                        |
| `GET /v1/status`                  | health plus open connections, configuration path and required keys that are not set |
| `GET /v1/config?projectDir=<abs>` | effective configuration of a session with the source of every key                   |
| `POST /v1/explore`                | the explore tool: body `{scope, input}`, see [Explore](#explore)                    |
| `POST /v1/delegate/gate`          | the gate tool: body `{scope, input}`, see [Delegate](#delegate)                     |
| `POST /v1/delegate/rank`          | the rank tool: body `{scope, input}`, see [Delegate](#delegate)                     |
| `POST /v1/delegate/judge`         | the judge tool: body `{scope, input}`, see [Delegate](#delegate)                    |
| `POST /v1/decide`                 | one System One question of the caller's type, see [Delegate](#delegate)             |

Errors are `{"error": {"code", "message"}}`. A client that sends `X-Aidevassist-Protocol` with a number other than the daemon's gets `409` with code `protocol`: the binary was updated and the session has to be restarted.

The error codes are `bad_request` (400), `scope` (403), `protocol` (409), `config` (422), `internal` (500) and `upstream` (502: the decision backend failed during a delegate call or `/v1/decide`).

## Explore

`POST /v1/explore` takes the scope of the calling session and the tool input. A lens whose backend is missing or fails comes back as `unresolved` or `error` with the reason in `gaps`, never as an invented answer.

```bash
echo '{"task":"find the parser","lenses":[{"id":"l1","kind":"text","query":"where is the parser"}]}' | aidevassist cli explore
aidevassist cli health
aidevassist doctor   # checks binaries, socket, daemon and the CBM contract
aidevassist cli measure --subagent-ms 20000 --cold-start-ms 8000   # journal report, no daemon needed
```

`aidevassist cli` is a thin client: it reports the scope (`CLAUDE_PROJECT_DIR`, else the working directory, or `--project`) and passes the input on. It never starts a daemon; without the socket it fails with a hint at the socket unit. `AIDEVASSIST_SOCKET` or `--socket` select another socket.

The daemon decides what a session may look at, in this order:

1. The project file of the session's repository is merged. A rejected file ends the call with `config`.
2. The root is checked. Without `root` it is the repository of the project directory. Another root must be the top level of a working tree and either belong to the same repository (same git common directory, so worktrees are in scope) or lie below one of the session's extra directories. Anything else ends the call with `scope`.
3. The call is checked: a task and 1 to `explore.max_lenses` lenses.
4. Each lens is checked on its own. An invalid lens (unknown kind, missing query, a path that leaves the root) gets the status `error`; the other lenses of the call are not affected.
5. Valid lenses run, a few at a time. `text` and `symbol` lenses are answered by ripgrep (`explore.bin.rg`, `explore.limits.rg` searches at once); definition, references, implementations, outline, callers and callees go to a `typescript-language-server` per repository root, started through `npx` (`explore.bin.npx`, packages `explore.lsp.typescript.package` and `.typescript_package`; `aidevassist lsp warm` fills the npx cache beforehand) and shared by all sessions (at most `explore.limits.lsp_instances`, stopped after 10 idle minutes; it needs a TypeScript installation, see `explore.lsp.typescript.tsserver_path`); without one, definition and references fall back to text search (`partial`). The daemon does not exit while a language server runs. `impact` and callers or callees deeper than one hop (or without a usable language server) are answered by the code graph (`codebase-memory-mcp`, `explore.bin.cbm`, one process per repository root in `explore.cbm.mode = "mcp"`, closed after `explore.cbm.idle_shutdown_ms`; the daemon does not exit while one runs). The graph index is rebuilt when it is older than the working tree (`explore.cbm.reindex_on_stale`), answers are cached in memory per working tree state, and hits the language server confirms carry `confirmedBy`. The hits of `text` and `symbol` lenses are scored for the task by the decision backend: with `decide.backend = "typesafe"` by the System One endpoint (`decide.url`, `/v1/systemone`, model `decide.model`), with `decide.backend = "claude_p"` by a short-lived `claude -p` child (`explore.bin.claude`, model `decide.claude_p.model`, no tools, no MCP servers, no setting sources, a private empty temporary directory as working directory, at most `loop.claude_p.max_budget_usd` per child, child slots shared with concept lenses from `loop.claude_p.max_children`). Hits at or below `gates.reject` are dropped, the others carry `p`, and `filtered` says the backend took part. Only locations and symbol names are sent, never file content; if the backend fails the hits stay as they are and a gap says so. A call from a decision child (`AIDEVASSIST_DECIDE_CHILD`, sent by the wrapper as `scope.decideChild`) is not filtered: its decision requests are refused with a gap. `budget.tokensPerLens` (or `explore.tokens_per_lens`) cuts the evidence of a lens. Lenses wait for a global slot (`explore.limits.lenses_global`), served round-robin per session, and a session runs at most `explore.limits.calls_per_conn` calls at once. `concept` lenses run `claude -p` in the repository when `explore.concept.mode = "claude_p"` (read-only tools, locations only, `loop.claude_p.max_children` children at once, `loop.claude_p.max_budget_usd` per child, `explore.concept.timeout_ms` per lens); with the mode `off`, or in a call that comes from an agent explore started (`EXPLORE_DEPTH`), they stay `unresolved` and say why. The call is written to `~/.local/state/aidevassist/explore.jsonl`: one line with ids, kinds, statuses and timings, never the task or query text.

## Delegate

`POST /v1/delegate/gate`, `POST /v1/delegate/rank`, `POST /v1/delegate/judge` and `POST /v1/decide` ask the decision backend (`decide.backend`, see [Configuration](#configuration)) small questions about texts the caller passes. The body is `{scope, input}` like explore's (at most 1 MiB, unknown fields are rejected). The daemon writes nothing for them: no journal line and nothing under `.git/aidevassist/out/`; the result comes back inline.

| Tool         | Input                                                      | Output                                                             | System One questions                               |
| ------------ | ---------------------------------------------------------- | ------------------------------------------------------------------ | -------------------------------------------------- |
| gate         | `{"question", "text"}`                                     | `{"verdict", "p", "model"}`                                        | one `noul` question about the text                 |
| rank         | `{"criterion", "items", "levels"?}`                        | `{"items": [{"index", "score", "confidence"}], "levels", "model"}` | one `score` question per item, all in one request  |
| judge        | `{"text", "criterion", "rubric"}`                          | `{"score", "confidence", "level", "model"}`                        | one `score` question with the rubric as its levels |
| `/v1/decide` | `{"state", "type", "instructions", "options"?, "levels"?}` | the System One answer with `model` and `type`                      | one question of type `noul`, `choice` or `score`   |

- gate: the probability `p` of yes becomes a verdict in this order: `p >= gates.accept` is `accept`, else `p <= gates.reject` is `reject`, else `uncertain`. When `gates.accept` lies below `gates.reject`, accept wins. Gate asks the caller's question; there are no named gates or gate catalogs yet.
- rank: the state names the criterion and lists every item as a line `i<k>: <item>`; each item gets a score question over the levels (default: `does not meet the criterion`, `meets it barely`, `meets it partly`, `meets it mostly`, `meets it fully`). `items` comes back sorted by score, best first, ties in input order; `index` points into the input and `levels` is the number of levels. One invalid answer fails the whole call.
- judge: `level` is the rubric entry at the rounded score.
- `/v1/decide`: `choice` needs `options` (name to description; an empty description is allowed) and no `levels`, `score` needs `levels` (lowest first) and no `options`, `noul` takes neither. The answer carries `noul`; or `choice`, `confidence` and `probabilities`; or `score`, `confidence`, `probabilities` and `legend` (level index to level). It has no MCP tool.

Limits: `question`, `criterion`, `instructions`, every level and every option description have at most 2000 bytes and, except option descriptions, must not be blank; `text` and `state` must not be blank and are bounded only by the body limit; rank takes 1 to 64 items of at most 4000 bytes each, and the criterion with all item lines must fit into 100000 bytes; levels and rubrics hold 1 to 10 entries; a choice has 1 to 255 options with non-blank names. An input outside these limits is answered with `bad_request` before any question is asked, so it never opens the cooldown.

The daemon handles a request in this order: the body, an absolute `scope.projectDir`, the decision child check, the project file and repository (as for explore: `config` or `bad_request`), one of the session's `explore.limits.calls_per_conn` call slots, then the question. A request from a decision child (`AIDEVASSIST_DECIDE_CHILD`, sent as `scope.decideChild`) is refused with `scope` before any decision request; the refusal is logged with client and pid. When the decision backend fails (an invalid answer, the cooldown, an endpoint status, a timeout, a failed `claude` child) the answer is `upstream` (502) with the backend's message, for example `gate: decision model (claude_p): no valid noul answer for q0`; no verdict or score is made up. Log lines name tool and error, never the input text.

What leaves the machine: the texts go to the decision backend. With `typesafe` that is `decide.url` (local by default; a remote `decide.url` receives them without an egress check), with `claude_p` it is Claude. A text that passes the limits but exceeds the endpoint's prompt size fails upstream and opens the cooldown (or reaches the `claude_p` fallback when it is configured). Claude's yes/no answers are calibrated and the endpoint's are not, so a gate verdict close to a threshold can differ between the backends. Delegate calls share the decision client with explore: a failed answer opens the 15 s cooldown for explore's filtering too, and `/v1/status` counts their requests. Their verdicts are not cached.

```bash
echo '{"question":"Does this change touch the public API?","text":"..."}' | aidevassist cli gate
echo '{"criterion":"relevance to the login flow","items":["auth.go","README.md"]}' | aidevassist cli rank
echo '{"text":"...","criterion":"clarity","rubric":["unclear","mostly clear","clear"]}' | aidevassist cli judge
echo '{"state":"...","type":"choice","instructions":"Which area does it touch?","options":{"api":"the public API","internal":"internals only"}}' | aidevassist cli decide
```

The MCP server of a session (`aidevassist mcp`) offers `gate`, `rank` and `judge` next to `explore` (`readOnlyHint`, not idempotent).

## Configuration

The daemon configuration is `~/.config/aidevassist/config.toml` (`$XDG_CONFIG_HOME` is honored). The schema lives in `internal/config/schema.go`; every key has a class.

| Class    | Meaning                                                             | In a project file                                  |
| -------- | ------------------------------------------------------------------- | -------------------------------------------------- |
| `strict` | upstream endpoints, binary paths, limits, egress checks, trust rule | not allowed; the whole project file is rejected    |
| `policy` | where data may go                                                   | allowed; a value that adds a recipient needs trust |
| `tuning` | budgets and timeouts                                                | allowed; clamped to the daemon's bounds            |

```bash
aidevassist config check                 # required keys that are missing: key, default, prompt (exit 3)
aidevassist config set decide.url http://127.0.0.1:8080
aidevassist config show                  # key, value, source, class, note
aidevassist config show --project .      # merged with the project file of this repository
```

`config set` rewrites the file; comments in it are not kept.

The decision keys are all `strict`. `decide.backend` selects the decision backend: `typesafe` (the default) scores through the System One endpoint `decide.url`, `claude_p` through a `claude -p` child per decision. `decide.url` is required only while `decide.backend = "typesafe"`. `decide.model` (default `jev-latest`, must not be blank) is the model name sent with every endpoint request, and `decide.token_file` (optional, absolute path) holds a bearer token. `decide.timeout_ms` bounds one decision for both backends, for `claude_p` including the wait for a child slot. The default of 3000 ms suits the endpoint; a `claude -p` child usually needs more, so raise `decide.timeout_ms` (for example to 30000) when you use `claude_p` or the fallback. `decide.fallback = "claude_p"` (default `off`) answers an HTTP 4xx/5xx of the endpoint, and the cooldown that follows it, through Claude within the time left of `decide.timeout_ms`; timeouts, network errors and invalid 2xx answers stay errors. A failed fallback answer closes the fallback for its own cooldown, so a broken `claude` is not started again for every decision; the endpoint's cooldown is unaffected. `decide.claude_p.model` (default `claude-haiku-5-5`) is the model of the `claude_p` children. Claude's answers are checked against the System One shape and calibrated (yes/no probabilities are sharpened on the logit scale by 2.5, choice and score probabilities normalized, all rounded to 4 places); one invalid answer fails the decision. A state longer than 150000 characters is cut in the middle (60 % head, 40 % tail) before it reaches Claude. Cooldown (15 s after a failure) applies to both backends and to every user of the decision client; the verdict cache applies to both backends but serves explore only.

`gates.accept` (default 0.85) and `gates.reject` (default 0.35) are `strict`: explore drops hits at or below `gates.reject`, and the gate tool accepts at or above `gates.accept` and rejects at or below `gates.reject`.

## Project file and trust

A repository can carry `.aidevassist.toml` in its root. The daemon reads the file of the working tree a session runs in.

```toml
[loop]
backend = "external"

[explore]
tokens_per_lens = 400
```

- A strict or unknown key, a value outside its enum, a TOML error or a file that resolves to a path outside the repository rejects the file as a whole (error code `config`).
- A project chooses a mode only. Endpoints, models and keys always come from the daemon configuration.
- `loop.backend = "external"` sends data to a recipient other than this machine and Claude. Unless the daemon configuration already uses that backend, the value applies only after approval. Until then the daemon's value stays in force and the key's source is `project-untrusted`.
- Tightening (`external` to `claude_p`) applies at once.

```bash
aidevassist trust            # show the file and what it loosens, then ask at the terminal
aidevassist trust --list
aidevassist trust --revoke
```

An approval pins the SHA-256 of the file under the repository's git common directory in `~/.local/state/aidevassist/trust.json`. It covers every worktree whose file has the same content, and any change to the file withdraws it. `aidevassist trust` needs a terminal, so an agent session cannot approve a file for itself. The store belongs to the same user: it protects against loosening through a pull, a merge or a foreign repository, not against a process that edits the store.
