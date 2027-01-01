# Design: opencode support next to Claude Code

## Goal

1. The daemon can do its child work with `opencode run` wherever it uses `claude -p` today (decisions, plan, concept lenses, generative loops, advise), chosen by new configuration values and keys that are the equivalent of the `claude_p` ones. The backend value is `opencode_run` (as `claude_p` stands for `claude -p`).
2. An opencode plugin connects opencode sessions to the daemon.
3. A machine with opencode and without Claude Code can install and use aidevassist.

## Non-goals

- opencode versions before 2.
- Forking an opencode session for `advise.mode = full` (no equivalent known).
- Reading opencode transcripts, an effort key (the effort is the model variant, `provider/model#variant`), an npm release, editing the user's opencode configuration.
- A switch that lets an opencode provider receive files of class C2.
- Choosing the backend by the calling client: the configuration alone chooses it, the same for every client.
- In the opencode plugin: skills (`build`, `explore`, `setup`), agents and the commit check. They are later work.
- Renaming `claude_p`, `route = "claude"` (its tool description in `internal/front/delegate.go` already says "do the work yourself") or the Claude plugin.

## Chosen approach

A second child runner beside `internal/backend/claudep` that fulfils the same calls, selected per configuration value. opencode can send to any provider, so every `opencode_run` path treats data like an external recipient. A small TypeScript plugin, shipped in the binary release archive.

### Rejected alternatives

- opencode's background server or HTTP API instead of `opencode run`: the shared service does not take the child's environment, so the restrictions could not be set per child. `--standalone` does.
- Reaching opencode's models through `llm.url` (`external`): it has no tools in the working tree, so it does not replace concept lenses or advise.
- Replacing `claudep` by one generic runner with a command template: argv, output format and restriction model differ completely.
- The opencode plugin below `plugins/`: CI, the layout check and the marketplace sync treat every directory there as a Claude Code plugin.
- Giving the child `grep` with read deny rules: a probe showed that `grep` prints the content of a file that `read` denies.
- Treating an opencode child like a Claude child for C2: C2 means "this machine and Claude only" (`internal/dataclass/dataclass.go`), and the daemon cannot know the provider behind a model.

## Components and interfaces

### Shared child code: new `internal/backend/child`

Move out of `claudep` what both runners need: `Finding`, `Consult`, `Reply`, `ErrSlotWait`, the slot, process-group and grace handling of `(*Runner).child`, `limited`, `tail`, the `childStep` debug record, and the concept findings parser (`parse` on the answer text). `claudep` keeps its behaviour and uses these. `ErrSlotWait` must stay one value, because `d1` tests it with `errors.Is`.

### Runner: new `internal/backend/opencoderun`

`Runner{Bin, Model, ConfigDir, BudgetUSD, Limit, Grace, Check}` with the methods of `claudep.Runner`:

- `Ask(ctx, root, task, query, deny)` (concept lenses)
- `Generate(ctx, root, input, deny)` (loops)
- `Structured(ctx, system, user, schema)` (decisions, plan)
- `Consult(ctx, Consult)` (advise, level brief)

Consumers take small interfaces of their own, as `advise.Reviewer` does today.

Command: `opencode run --standalone --archived --format json --agent aidevassist -m <model>`, prompt on stdin, working directory as for `claudep` (`Structured`: an empty temporary directory).

Environment of the child:

- `OPENCODE_CONFIG`: a file of mode 0600 in a temporary directory of the call, built per call with `encoding/json`: `share` disabled, `snapshots` false, one primary agent `aidevassist` with its system prompt, `steps` and permissions.
- `OPENCODE_CONFIG_DIR`: `opencode_run.config_dir`, or an empty temporary directory when that key is empty. Without this the global configuration, with its plugins, is loaded in the child.
- `OPENCODE_CONFIG_PROJECT_DISABLE=1`, required for every child: without it the plugins below `.opencode/` of the repository run in the child (probed). `OPENCODE_DISABLE_CLAUDE_CODE=1`, an inherited `OPENCODE_CONFIG_CONTENT` removed.
- `EXPLORE_DEPTH=1`, `AIDEVASSIST_DECIDE_CHILD=1`, no `CLAUDECODE`.

Permissions, last match wins:

- `Structured`: only `* deny` (empty tool set), `steps` 1.
- `Ask`, `Generate`, `Consult`: `* deny`, `read allow`, `glob allow`, then `read deny` rules for the patterns of `dataclass.Expand(deny)`, translated to opencode's matching (a pattern `p` as `p` and `p/**`, `**` components also as `*`, see the spec). For opencode callers pass `deny = rules.Restricted(dataclass.C2)` (C2 and C3), see Data classes. Before such a child starts, the daemon walks the tree and denies every symbolic link, and the directory of an `AGENTS.md` or `CLAUDE.md` that is confidential or a link. Never `grep`, also with an empty deny list. Reads outside the working directory are refused by opencode (`external_directory`). The concept and brief prompts name Read and Glob only.
- `steps`: `advise.opencode_run.max_turns` for `Consult`, a constant 30 for `Ask` and `Generate`.

Output: parse the NDJSON line by line while the child runs. `claudep`'s 1 MiB cap on the whole output cannot be used, because `tool_use` events carry file content and would cut off the answer. Keep the text since the last `step_start` (bounded at 1 MiB) and the sum of `step_finish.part.cost`; cap one line and skip longer ones. An `error` event gives `opencode: <type>: <tail of message>`. The debug record holds argv, stdin, the answer text, the error and the time, never the environment.

Structured answers: opencode has no schema flag. The schema is appended to stdin, not to the system prompt, and the outermost JSON object of the answer is returned. `d1/shape.go` and `plan` already validate. `Consult` falls back to `Reply.Text` when there is no object.

Budget: there is no flag. The runner stops the child after the `step_finish` that takes the sum over `BudgetUSD` and returns an error. It can overshoot by one step and caps nothing when the provider reports cost 0.

`Reply.Model` is the configured model (events name none).

`Check` receives the system prompt and stdin before the start and is `egress.Gate.CheckText` (secret scan with audit, one gate per runner whose `Model` is the opencode model). So every text the daemon sends to an opencode child is scanned, although `claude_p` text is not. A finding or a missing scanner gives `*egress.Blocked` and no child, see Secret-scan block. It does not cover what the child reads itself. For decisions `d1` runs this check instead of the runner, on the raw state and questions and outside the child's deadline, because the JSON form of the questions can hide a secret. Where the daemon cuts a text for the child (`size`, the advise diff), the uncut text is scanned first.

### Data classes

`opencode_run` counts as a recipient other than this machine and Claude, whatever model is configured. No key lifts this.

| Path                                                                                | Rule with `opencode_run`                                                                                                                                                                                                                                                                                                                                          |
| ----------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Concept lens (`lens/concept.go`, today `p.Classes.C3`)                              | `Restricted(C2)` as `deny`                                                                                                                                                                                                                                                                                                                                        |
| Generative loop, also as fallback (`loop.runClaude`, today `projcfg.Rules(eff).C3`) | `Restricted(C2)` as `deny`; a named C2 file (`Rules.RefuseNamed(eff.Home, dataclass.C2, ...)`) starts no child: route `claude`, `check` `class`, as the external gate answers it. Checked after the backend is known, not in `validate`; not for subagent calls, which start no child                                                                             |
| Advise brief, also as fallback                                                      | `Restricted(C2)` as `deny`; `a.changes(ctx, c, dataclass.C2)` for diff and status; a named C2 file in `files` gives `unavailable` with `api.AdviseEgress` and a note, and no child                                                                                                                                                                                |
| Plan mode `opencode_run` (`plan.claude`, today `f.String()`)                        | every row is `f.row(true)`: a C2 file is its path only                                                                                                                                                                                                                                                                                                            |
| Decision child (`decide.backend` or `decide.fallback`)                              | counts as a remote judge: new `Config` method (`DecideRemote()` or an active key `opencode_run`; `decide.fallback` is active only with `decide.backend = typesafe`) fills the field `RemoteJudge` of `lens.Params` in `daemon/explore.go` and `plan.Planner.DecideRemote` in `daemon/server.go`. So the explore filter and the `local` planner send no C2 content |

`DecideRemote()` and `DecideEgress()` themselves stay as they are: the child has its own `Check`. The gap text of `lens/filter.go` names the recipient that holds the C2 hits back. With `decide.fallback = opencode_run` the C2 hits are also held back from a loopback `decide.url`, because the request does not know in advance who answers it. A child can still list C2 file names with `glob`; a path is not content.

### Secret-scan block

The runner's `*egress.Blocked` says nothing about the backend. Every consumer tests it with `errors.As`:

| Consumer                                | Behaviour                                                                                             |
| --------------------------------------- | ----------------------------------------------------------------------------------------------------- |
| `d1.(*Client).answer`, primary child    | returns the error; no `fail`, no failure count, no `downTill`                                         |
| `d1.(*Client).fallback`                 | the same; no `fallbackDownTill`. `daemon.errorClass` already names `egress blocked by <check>`        |
| `loop.runClaude` (child of either kind) | `route` `claude`, `reason` and `check` from the block, no other backend; the log names the check only |
| advise (`Advisor.failed`)               | `unavailable` with `api.AdviseEgress` and a note naming check and reason                              |
| plan (`daemon/explore.go`)              | the existing error "planning the lenses (...) failed" carries the block text                          |
| concept (`lens/concept.go`)             | `api.LensError`, the gap carries the block text                                                       |

### Configuration (`internal/config/schema.go`, all `strict` unless noted)

New keys:

| Key                                  | Default                                                                  |
| ------------------------------------ | ------------------------------------------------------------------------ |
| `explore.bin.opencode`               | `opencode` (`checkCommand`)                                              |
| `opencode_run.config_dir`            | `""` (`checkAbsPathOrEmpty`)                                             |
| `decide.opencode_run.model`          | `""`                                                                     |
| `loop.opencode_run.model`            | `""`                                                                     |
| `loop.opencode_run.max_budget_usd`   | 0.25                                                                     |
| `loop.opencode_run.max_children`     | 2 (1 to 16)                                                              |
| `advise.opencode_run.model`          | `""`                                                                     |
| `advise.opencode_run.max_turns`      | 12 (1 to 50)                                                             |
| `advise.opencode_run.max_budget_usd` | 3.0                                                                      |
| `loop.fallback`                      | `claude_p` (or `opencode_run`): who answers when `external` fails        |
| `advise.fallback`                    | `claude_p` (or `opencode_run`): the same for `advise.backend = external` |

Model keys have no default, because any default would send data to a provider the user did not choose. A check accepts `""` or `provider/model[#variant]`. `Config.needs` reports the model key when its backend, fallback or mode selects `opencode_run` (the advise keys only while `advise.mode` is not `off`, as for `llm.url`), with a `Prompt`. Like `claude_p`, `loop.opencode_run.model` also serves plan and concept, and `loop.opencode_run.max_budget_usd` also the decision child.

New value `opencode_run` in: `decide.backend`, `decide.fallback`, `loop.backend` (policy, added to `External`), `loop.project_may_set` (enum only, not the default), `advise.backend`, `explore.plan.mode` (policy, `External`), `explore.concept.mode` (policy, `External`). The comment on `Key.External` stays true: opencode can send to any provider.

### Naming the recipient

- `cmd/aidevassist/trust.go`: the map `endpointOf` becomes a lookup by key and value. `loop.backend = external` names `llm.url`, `explore.plan.mode = local` names `embed.url`, and `opencode_run` of `loop.backend`, `explore.plan.mode` and `explore.concept.mode` names `loop.opencode_run.model`. The dialog prints that key and the daemon's model, or that it is not set.
- `internal/configui/control.go`: `external` also marks `opencode_run` of the strict keys `advise.backend`, `advise.fallback`, `loop.fallback`, `decide.backend` and `decide.fallback` (only policy keys may list `External`). The mark of an `opencode_run` value names the configured model of its group (`decide.`, `loop.`, `advise.opencode_run.model`; plan and concept use the loop one), or the key while it is empty.
- `TestEveryExternalKeyHasItsEndpoint` walks every key and every value of `External` and requires a strict recipient key for each.

### Selection

- `daemon/server.go` `newLoadedConfig` builds both kinds of runner. `d1.Client` and `advise.Advisor` get one, because their keys are daemon only. `loop.Loop`, `lens.Env` (concept) and `plan.Planner` get both, because a project can choose per call. `daemon/explore.go` passes the effective mode instead of testing for `claude_p` only.
- `d1`: comparisons with `BackendClaudeP` that mean "a child answers" cover both values (`MaxStateRunes`, no `decide.url` check, fallback, backend name in the result); `delegate.go` limits the same way.
- `egress.(*Gate).Policy`: `opencode_run` goes through the same source and trust rules as `external` (today every other value becomes `claude_p`). An untrusted project gets the daemon's backend when that is `opencode_run` or `route`, else `claude_p`. `opencode_run` does not pass the external egress gate for files: the child reads the tree itself, and the class rules above and the runner's `Check` stand in for it.
- Loops: `api.LoopOutput.Backend` says `opencode_run`. A `Subagent` call hands back with `route = claude` for both.
- Slots: `opencode_run` children have their own `sched` sized by `loop.opencode_run.max_children`; reviewers keep `maxAdvisors`.
- Advise: with `advise.backend = opencode_run` the reviewer is `advise.opencode_run.model`. No "stronger than the caller" rule, as for `external`. `mode = full` runs as brief with the note `level brief: opencode cannot fork a session`. `AdviseOutput.Backend` says `opencode_run`.
- `doctor`: the `claude` entry of `binaries` is checked only when a daemon setting selects `claude_p`, else it is `Skip`. Selected means: `loop.backend`, `explore.plan.mode`, `explore.concept.mode`, `decide.backend` is `claude_p`, or it is `typesafe` and `decide.fallback` is `claude_p`; or `loop.backend = external` with `loop.fallback = claude_p`; or `advise.mode` is not `off` and `advise.backend` is `claude_p`, or `external` with `advise.fallback = claude_p`. When a setting selects `opencode_run`, check that the binary runs, is version 2 or newer, and that the needed model keys are set. No model call.
- Texts that name only `claude_p` (for example the gap, `Via` and `Backends` in `lens/concept.go`, errors in `d1`) name the active value.

### opencode plugin: new `opencode/aidevassist/`

Workspace entry `opencode/*` in `pnpm-workspace.yaml`, `tsconfig.src.json` and `tsconfig.tests.json`. Built with tsdown into `opencode/aidevassist/dist/`: one `index.mjs` plus a `package.json` with `"type": "module"` and `exports`. Node built-ins only, no `@opencode/plugin` import; the used part of `ctx` is typed in `src/types/`. `export default { id: "aidevassist", setup }`.

`setup(ctx)`:

1. Returns at once when `EXPLORE_DEPTH` or `AIDEVASSIST_DECIDE_CHILD` is set.
2. Returns with one log line when `~/.local/bin/aidevassist` does not exist.
3. `ctx.mcp.transform`: server `aidevassist`, `type: "local"`, `command: [bin, "mcp"]`, `cwd: ctx.location.directory`, `environment: { CLAUDE_PROJECT_DIR: <directory>, CLAUDE_CODE_SESSION_ID: "", AIDEVASSIST_CLIENT: "opencode" }`. The first two keep variables of a Claude Code session, inherited by the opencode server, from setting the scope.
4. `ctx.session.hook("context")`: append one line to `system` that names `tools.aidevassist.explore` (called through `execute`) for broad searches. Not added when the agent has no tools.

### Advise session reference: `internal/front`

The plugin has no advise tool hook. opencode sends `_meta` `ai.opencode/sessionID` with every `tools/call`, and the model cannot write it, so the front does the session part of the plugin:

- A call is from opencode when it carries that `_meta` key, or the process has `AIDEVASSIST_CLIENT=opencode`.
- The scope function (`scopeFunc`, which gets the `CallToolRequest`) sets `api.Scope.SessionID` from the key, for every tool.
- The advise handler of `front/advise.go` clears all of `SessionID`, `TranscriptPath`, `AgentID`, `CallerModel` and `ToolUseID` of an opencode call before it calls the daemon. The daemon then takes the session from the scope (`daemon/advise.go` already falls back to `scope.SessionID`), so `advise.max_calls` counts per session. Without the key it counts per MCP process or connection.

So no model-written reference field reaches the daemon, with or without the plugin. Claude Code calls are unchanged.

### Install and release

- `install/install.sh`:
  - A missing `claude` no longer ends the run when `opencode` is on `PATH`: neither in `preflight` nor for the row `claude|plugin|no` in `check_tools`. The Claude plugin step is then skipped. With neither it still exits 2 (unless `--no-plugin`).
  - Without `claude` the defaults do not work (`loop.backend` and `explore.plan.mode` are `claude_p`). A run with a terminal and without `--yes` asks once, naming that code goes to the provider of the model, whether opencode does the child work. The default is no: `ask_yes_no` takes a bare Enter as yes (`[Y/n]`), so this question needs a default-no form (`[y/N]`) that also answers no under `--yes`. On yes it sets `loop.backend`, `explore.plan.mode` and `advise.backend` to `opencode_run`, only those the user has not set and not given with `--set`; `configure_missing` then asks for `loop.opencode_run.model`. The step comes before `configure_values`.
  - With `--yes`, without a terminal or on no, nothing is switched; the script prints the `aidevassist config set` lines for these three keys and `loop.opencode_run.model` and `advise.opencode_run.model`, and says that child work fails until then.
  - `CONFIG_PATH_KEYS` gets `opencode|explore.bin.opencode`.
  - The opencode plugin is installed only when `opencode` is on `PATH` and `--no-plugin` is not given, with or without Claude Code. It goes from the release archive to `~/.local/share/aidevassist/opencode-plugin`; the script prints the `plugins` entry to add and never edits opencode's configuration. Uninstall removes the directory when it is there and says to remove the entry. `--no-plugin` skips both plugins.
  - Update the rule in `AGENTS.md`.
- `.github/workflows/binary-release.yml`: set up pnpm, build the plugin and add `opencode-plugin/` to both archives. The new pnpm setup action is pinned by commit SHA with a version comment, as `.github/AGENTS.md` demands for this workflow.
- `.github/workflows/pr.yml`: the `changed-plugins` job (name unchanged) builds and tests the opencode plugin, because its plugin loop covers `plugins/*/` only; the `install` job gets the `pnpm/setup` step before the E2E.
- `.github/scripts/install-e2e.sh`: builds the plugin, adds it to the staged archive and requires `pnpm` on the host. All four install runs pass `--no-plugin` today, so the image gets an `opencode` stub in `/opt/e2e/bin` (outside the home directory it compares) and a further run without `--no-plugin`, before the uninstall, that checks the plugin copy; the uninstall rows cover its removal.
- `.gitignore`: add `opencode/*/dist/`.
- The plugin has no version and no change detection of its own: `ships.sh` handles `plugins/<name>` only, and the binary release is started by a `v*` tag, which takes the plugin as it is on that commit.
- Docs: `docs/daemon.md` (keys, what a child may do, a row for opencode children in the data class table, sessions are stored, provider keys), `README.md`, the Claude plugin's `assets/skills/setup/SKILL.md` and `assets/README.md` where they list backends (that needs a Claude plugin version bump), `AGENTS.md` layout table.

## Error handling

| Case                                                          | Behaviour                                                                                                              |
| ------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------- |
| Model key empty at call time (a project chose `opencode_run`) | no child; error that names the key; loops route to the caller, other paths report unavailable as for a failed `claude` |
| Binary missing                                                | `starting opencode: ...`                                                                                               |
| `error` event, exit 1                                         | `opencode: <type>: <message tail>`; `loop.FailureClass` as for claude                                                  |
| No answer text, or no JSON object where one is needed         | error, as for claude                                                                                                   |
| Over budget                                                   | child stopped, error                                                                                                   |
| Context ended                                                 | process group stopped, `ctx.Err()`; waiting for a slot gives `ErrSlotWait`                                             |
| Secret found in the prompt                                    | no child; see Secret-scan block                                                                                        |
| Named C2 file                                                 | no child; see Data classes                                                                                             |
| Plugin                                                        | the context hook and `setup` catch, log a fixed text and leave the session unchanged                                   |
| opencode call without the `_meta` session key                 | reference fields cleared (`AIDEVASSIST_CLIENT`), session of the MCP process or connection                              |

## Tests

Test first, as `AGENTS.md` asks.

- `opencoderun` with a fake binary: argv, environment (no `OPENCODE_CONFIG`, no `CLAUDECODE`), permission list (deny after allow, no grep), NDJSON with several steps, more than 1 MiB of tool events, error event, budget stop, cancel, blocked check.
- `child`: the existing `claudep` tests stay green after the move.
- Data classes, each path with a C2 file: deny list of concept, loop and brief; named C2 file in loop and advise starts no child; diff and status without C2; plan rows are paths only; `decide.backend` and `decide.fallback = opencode_run` hold C2 hits and planner content back. `claude_p` cases unchanged.
- Secret-scan block, one test per consumer; for `d1` a following clean request is still answered (no cooldown).
- `config`: keys, enums, `External`, `needs`, model format. Trust dialog: every external key and value names its recipient. `configui`: mark and recipient. `egress`: `Policy` table with `opencode_run` from daemon, trusted and untrusted project. `d1`, `loop`, `lens`, `plan`, `advise`: selection of the runner and the fallbacks. `doctor`: `claude` is `Skip` when nothing selects it.
- `front`: an advise call with forged values in all five fields, once with the `_meta` key and once with `AIDEVASSIST_CLIENT=opencode` only: none reaches the daemon; the scope carries the `_meta` session. A call without either is unchanged.
- Plugin: vitest with a fake `ctx`: both guards, MCP entry, context line.
- `bats install/test`: opencode only (answer `y`: the three keys set and the model asked; bare Enter and `--yes`: nothing switched, commands printed; `--set` kept), Claude Code alone (no opencode plugin), both, neither, uninstall.
- Live test (required), with a real opencode 2 and a foreground daemon: a concept lens, a plan, a `summarize`, a decision with a non-free model, a brief advise; a run through a provider with a stored login and an empty `OPENCODE_CONFIG_DIR`; a session with the built plugin calling `explore` and `advise`, checking in the debug record the session and the reference fields; in a test repository with `.env` (C3), a C2 directory, root and nested files for the patterns, an `AGENTS.md` marked C2, and a plugin and config below `.opencode/`: nothing denied is printed and the project plugin does not run.

## Acceptance criteria

1. `go vet ./...`, `go test -race ./...` (in CI), `golangci-lint run`, `pnpm -r build`, `pnpm -r test`, `pnpm lint`, `bats install/test`, `shellcheck` pass.
2. `aidevassist config set loop.backend opencode_run` with a model set makes `summarize` answer with `backend: "opencode_run"`; no `claude` process starts.
3. With all `opencode_run` values unset, behaviour is as before, except that `doctor` skips `claude` when nothing selects it.
4. A project file that selects `opencode_run` without trust has no effect; `aidevassist trust` names `loop.opencode_run.model` as its recipient.
5. A child never has `grep`, `shell`, `edit`, `write` or `execute`, loads no global or project plugin, and leaves no process behind after a cancel.
6. No `opencode_run` path sends content of a C2 or C3 file that the daemon or a child's `read` would take from its path.
7. A prompt with a secret starts no child and opens no cooldown.
8. In an opencode session with the plugin, `explore` answers for the session's directory, and model-written advise reference fields do not reach the daemon.
9. On a machine without `claude`, `install.sh` installs binary, units and the opencode plugin; after a run with the question answered yes and a model given, `doctor` shows no failure for `claude`. A run with `--yes` prints the settings that are still needed.

## Risks

- Probed on 2.7.0: with an empty `OPENCODE_CONFIG_DIR` the same models are listed and a run with an `opencode/*` model works; `OPENCODE_CONFIG_PROJECT_DISABLE=1` stops project plugins; a `**/` deny pattern covers root and nested files; `glob` lists the names of denied files; the MCP server takes `cwd` and `environment`; the `_meta` session key arrives with `tools/call`.
- Also probed: a run through a provider with a stored login works with an empty `OPENCODE_CONFIG_DIR`; the `AGENTS.md` of the root is not loaded, but after a successful read opencode adds the one of every directory between the file and the root, whatever the read rules for it say, unless no read succeeds there; `*` also crosses `/`; a directory needs `p/**` in addition to `p`, and an inner `**` needs the forms `a*b` and `**/a*b`. The daemon translates its patterns accordingly.
- `_meta` `ai.opencode/sessionID` is not a documented contract. Without it, `advise.max_calls` counts per MCP process or connection.
- Without a tool call id an advise call that opencode sends again is consulted again.
- Custom `providers` of the global configuration are not seen by the child; they go into `opencode_run.config_dir`. A plugin placed there runs in every child.
- The daemon's environment comes from the systemd unit: provider keys that exist only in the user's shell are missing.
- opencode stores child sessions with prompts and read code in its data directory; there is no flag against it.
- `read` deny goes by path, and opencode reads what a link leads to, also outside the working directory. The daemon denies the links it finds before the start; a link made after that, and a hard link or copy of a denied file, stay readable. `glob` shows file names.
- Without `grep`, concept and brief answers are weaker than with claude; with C2 denied they are weaker again in repositories that mark much as C2.
- Free `opencode/*` models failed every tool-less request in the probe: unfit for decisions and plan.
- Subagent calls of opencode are not marked (`agent_id` stays empty), so `advise.subagents = false` does not refuse them; `max_calls` still applies per session.
- The opencode plugin API is young and may change.

## Decisions

- Value `opencode_run`, keys parallel to `claude_p`; no effort key; no model defaults.
- `opencode_run` counts as external for policy keys and for data classes, whatever the provider; nothing lifts this.
- A secret-scan block is no backend failure and is never answered by another backend.
- Children get `read` and `glob` at most.
- The user's global opencode configuration is not loaded in children.
- Budgets are enforced between steps from the reported cost.
- External fallbacks get their own keys and stay `claude_p` by default.
- A machine without Claude Code is switched to `opencode_run` only by an answer of the user or by `config set`, never by `--yes`.
- One pull request from one branch; the order of work is daemon backend, then plugin, install and release.
- Decided by the user: text sent to an opencode child is scanned for secrets, and a finding blocks.
- Decided by the user: the backend is chosen by configuration only, the same for every client.
- Decided by the user: the first plugin holds the MCP server, the advise session reference and the explore hint. Skills, agents and the commit check are later work. The plugin has no version check.
- Decided by the user: the plugin is delivered in the release archive and installed by `install.sh`; the user adds the config entry.
- The advise session reference comes from `_meta` in `internal/front`, not from a plugin hook: less code, no hook that can fail, and the model cannot forge it.
