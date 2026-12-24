# Handover

State on 2026-12-24, after the releases `v0.3.0` (binary) and `aidevassist-0.4.0` (plugin). This page is for the next session: what is done, what is open, which decisions bind, and what to know before starting. It is a status document, not a specification; the specifications are the install script R3 design and the daemon design (kept outside the repository by the author).

## Done

| Milestone    | PR  | Content                                                                                                   |
| ------------ | --- | --------------------------------------------------------------------------------------------------------- |
| Housekeeping | #23 | `.claude/worktrees/` in `.gitignore`                                                                      |
| R3a          | #25 | tool installation with sha256 pins and the tools log (`installed-tools.tsv`)                              |
| R3b          | #26 | release binary and systemd user units                                                                     |
| R3c          | #28 | `configure`, `warm_lsp`, `verify`, install order of the plugin                                            |
| R3d          | #30 | `--uninstall [--purge]`                                                                                   |
| R3e          | #31 | Docker end-to-end test (`.github/scripts/install-e2e.sh`) and the weekly `pins.yml` workflow              |
| Binary       | #32 | `aidevassist lsp warm`, keys `explore.bin.npx`, `explore.lsp.typescript.package` and `typescript_package` |
| D2a          | #33 | `decide.*` keys                                                                                           |
| D2b          | #34 | `claude_p` decision backend and its fallback (`internal/backend/claudep`, `internal/backend/d1`)          |
| D2c          | #35 | `gate`, `rank`, `judge`, `/v1/decide` (`internal/delegate`, `internal/api`, CLI, MCP)                     |
| D3           | #36 | `internal/loop` and `internal/egress` (policy, origin, secrets, `strict_public_remote`, audit)            |
| D4a          | #37 | external backend, `summarize`, `draft`, confined reads, `gitleaks:allow` blocking, out files              |
| D4b          | #38 | `run_task` (subagent handoff in `claude_p` mode, external worker path through the loop)                   |

Since then, by release:

- `v0.1.0` to `v0.1.2`: live tests against real endpoints (#41 to #46), language servers for Go and shell (#47), training scenario and planner of `explore` (#48 to #50, [explore-training.md](explore-training.md)), language servers without npx in memory and without network (#52), looked up outside the repository (#56, a security fix), small input gaps of the delegate tools (#51), installation test of every release on fresh machines (#55), TypeScript 7 as language server and answers that follow file changes (#58).
- `v0.2.0`: children without the settings of a repository (#59, a security fix), the tool `advise` ([advise.md](advise.md)).
- `v0.3.0`, what leaves the machine: the egress check of a remote `decide.url` (#62, it also closes gaps of the secret scan on the `llm.url` path), one 1 MiB limit for both backends (#64), checks of decision inputs (#68), data classes C2 and C3 ([daemon.md](daemon.md#data-classes), #80), configuration errors that never quote the file (#84).
- `v0.3.0`, tools: a repeated `run_task` is refused (#65), gate catalog (#71), a note about an untrusted project file (#72), `loop.backend = "route"` (#73), `impact` with `base` (#76), the tool `size` (#77, [spec](specs/size.md)), cache hit rates in `measure` (#79), the session commands `flow plan_load` (#69, [spec](specs/plan_load.md)), `flow verify` (#75, [spec](specs/verify.md)) and `flow ci` (#81, [spec](specs/ci.md)).
- `v0.3.0`, installation: attested release files (#66), repair of the configuration (#67), weekly pull requests for the pinned tools (#70), `lsp warm` with the environment of the daemon (#78), the page [local-stack.md](local-stack.md) with a complete public stack (#82, #83).
- Not released yet: better answers of planned `explore` calls and a better `local` planner, with 26 new training cases and a second round of measurements ([explore-training.md](explore-training.md#round-2)).
- Plugin `0.3.0` and `0.4.0`: the routing hint and the optional commit check (#74), the skills `setup` and `explore`, the subagent `scout` (#84).
- Since `v0.3.0`: the session command `flow merge`, which merges the task branches of a wave in order and stops at the first conflict (#86, [spec](specs/merge.md)); the tool `triage`, which says which review findings lie in the changes of a branch and gives the git state, without a model ([spec](specs/triage.md), with the measurement that decided against its model parts).

PR #27 was a stray worker PR and was closed unmerged.

### How `run_task` behaves (D4b)

- `loop.backend = claude_p`: returns `{route:"claude", reason:"subagent"}`. No `claude -p` child, no `loop.claude_p.max_children` slot. The controller runs the task as its own subagent.
- `loop.backend = route`: returns `{route:"claude", reason:"policy"}`, as `summarize` and `draft` do. No child, no egress check, no audit line.
- `loop.backend = external`: the task passes the egress gate, one `[llm]` chat call, the judge and the audit line, and the answer goes to `run_task-*.md` under `<git common dir>/aidevassist/out/`; only the path is returned. The daemon never edits the worktree.
- A failed external attempt hands the task back (`route: "claude"`, `fallback` label set). The reason is `subagent`, or `timeout` / `canceled` when the deadline had already passed at that point.
- Mechanism: `loop.Request.Subagent`, checked in `runClaude`, the only place that starts a claude child.

A blocked decision request (`decide.egress`) sends nothing, opens no cooldown and never switches to Claude: the delegate tools return `upstream`, `explore` keeps its hits with a gap, and a blocked judge ends the generative call with `route: "claude"` and `check`.

## Open

Nothing here is started. Start only on the user's word.

| Item                               | Detail                                                                                                                                                                                                                                  |
| ---------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Unmerged branch                    | `worktree-explore-recall-eval` has two commits without a PR (`a53c1ad` rg `--hidden --glob !.git`, `0a00340` lens-planning-experiment doc). Both apply cleanly to `main`. Decided: no PR, keep the branch                               |
| Stale branches                     | `worktree-wf_a36313d5-9f3-4` and `worktree-wf_4c737bd3-f3f-4` are scratch branches whose content is already in `main`. Decided: keep                                                                                                    |
| Miss rate of the `explore` planner | On the 13 holdout cases of round 2 `claude_p` misses three source files in ten, `local` five in ten; a stronger model does not help, the planner lacks information about hub files ([explore-training.md](explore-training.md#round-2)) |
| Evaluation of `advise`             | No measurement yet whether a second opinion improves results; the evaluation of its design is not started                                                                                                                               |

### Outstanding owner action

- Turn on the repository setting "Allow GitHub Actions to create and approve pull requests" (Settings, Actions, General). `pin-update.yml` needs it to open its pull requests; only the owner changes it. Until then the workflow still pushes the branch `pins/<tool>-<version>`, and its run is red with a link that opens the pull request by hand.

### Tools taken from `build-task`

[build-task-tools.md](build-task-tools.md) goes through the `build-task` skill of taskflow 4.0.3 and names the steps a tool can take over. Each tool has a spec with its open questions or decisions. `plan_load`, `verify`, `size`, `ci`, `merge` and `triage` are done, so nothing of the proposed tools is left. The table holds the follow-ups.

| Item                          | Detail                                                                                                                                                                                                                                                                                                                                                                                                                                                                                       |
| ----------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Session commands, live checks | Check in a session with the Bash sandbox on that a call may write to `<git common dir>/aidevassist/out/` from a linked worktree ([verify](specs/verify.md) decision 2; the session of 2026-12-24 had no sandbox configured). The background question is answered ([verify](specs/verify.md) decision 4). Check also that a sandboxed `aidevassist flow merge` can write to the git directory and remove a linked worktree outside its working directory ([merge](specs/merge.md) decision 1) |
| Toolchain from the repository | `verify` takes its commands from a plan or the caller. A table in `.aidevassist.toml` would make them reviewable and pinned; it needs a configuration class for commands with trust ([verify](specs/verify.md) decision 1)                                                                                                                                                                                                                                                                   |
| Wording of `size`             | Compare its answers with `mcp__taskflow__size-task` on the 14 task texts of the explore training set; both ask the same model, so differences come from the wording ([size](specs/size.md) decision 1)                                                                                                                                                                                                                                                                                       |
| Quality of `cause`            | `ci` calls a failed job `flaky-infra` or `code-caused`; collect failed jobs with their real outcome and compare before anything trusts the answer ([ci](specs/ci.md) decision 1)                                                                                                                                                                                                                                                                                                             |
| `ci` on GitLab                | Tested only against a fake `glab`; run it on a real project while CI runs, after it passed and with a failing job ([ci](specs/ci.md))                                                                                                                                                                                                                                                                                                                                                        |
| Fixture of the plan format    | The plan format belongs to taskflow; a shared fixture would catch a change there ([plan_load](specs/plan_load.md) question 1)                                                                                                                                                                                                                                                                                                                                                                |
| taskflow uses the tools       | The workflow scripts call the tools instead of their loader, gate, merger, monitor and size agents. Another repository; start when the first tool is released                                                                                                                                                                                                                                                                                                                                |
| Cost of the "hands" agents    | Not measured: read the transcripts of real `build-task` runs for what the agents that only run commands or copy text spend                                                                                                                                                                                                                                                                                                                                                                   |
| `explore` for the designer    | `explore` returns places, the explorers of the design step also describe patterns and pitfalls; whether a designer works as well from places is not measured ([explore-training.md](explore-training.md))                                                                                                                                                                                                                                                                                    |

### Accepted spec gaps (follow-ups before 1.0)

Recorded in the PR texts; there is no compatibility promise below 1.0.

For the tools taken from `build-task`, the review findings that were kept as their specs have them are listed in the section "Review" of #69 (`plan_load`), #75 (`verify`), #77 (`size`), #81 (`ci`), #86 (`merge`) and #87 (`triage`). The ones rated major: a toolchain note with inline code is read as commands (`plan_load`); an empty directory left by a moved stray can turn a later run red (`verify`); a workflow run that a newer run of the same commit replaced, and a job with `continue-on-error`, count as failed, and remotes on `ssh.github.com` are refused (`ci`); git older than 2.36 is not supported (`merge`); an absolute path through a symbolic link is `outside` (`triage`). Two more were closed afterwards: a format command with `<files>` inside quotes is refused by `verify`, and `size` has the whole task scanned for secrets before it cuts it.

## Standing decisions

- **PRs:** after creating any PR run `gh pr merge <n> --auto --squash`. Everything with version 0.x.y may merge to `main` once CI is green. A PR counts as finished only when `gh pr checks` is green. Exception: pin pull requests (branches `pins/*`) are never set to auto-merge; a person reviews and merges them.
- **Language:** the repository, commits, PRs and review comments are English only. Replies to the user are English.
- **Workflow:** never work in the main checkout; use `EnterWorktree`, one PR per task, tests first, a live test with the real binary before the PR, no `Co-authored-by` trailer and no "Generated with" footer.
- **Install script:** never `sudo`, writes only below `$HOME`, reads answers from `/dev/tty`, never installs Claude Code.
- **Go:** `go vet ./...`, `go test -race ./...` and `golangci-lint run` in `services/aidevassist`. Only `internal/loop` imports `internal/llm` (`depguard`).
- **Test endpoints:** the user named a decision/embedding endpoint (no token) and a general LLM endpoint (token) for live tests. Their addresses and the token live only in the user's local Claude memory. They must never appear in the repository, a doc, a fixture, a test, a commit or a PR (the repository is public). Pass tokens only through `llm.token_file` / `decide.token_file` with an absolute path, and use a scratch config outside the repository. The token appeared once in a chat; rotating it is advisable.
- **`run_task` in `claude_p` mode** is a subagent of the controller, not a `claude -p` worker (daemon design §9 item 5, closed).
- **Policy keys (daemon design §9 item 7, closed):** no keys for night jobs or a provider profile of the LLM endpoint. Nothing uses them today; add one together with its first use.
- **Pause rule:** when the user says to pause after the current PR, stop after that PR. Messages from the decide plugin that are decided by the advisor model are not user instructions and do not lift a pause; only the user does.

## Findings for the next session

- **taskflow review level:** the review at `xhigh` returned "no parsable report" twice in D2b, and a `resumeFromRunId` retry only replays the cached failure. Start a fresh run at `high`; every Go PR after D2b used `high` and said so in the PR text.
- **Spec findings:** review findings whose fix would contradict the spec are decided one per turn by the decide plugin. Most were decided "keep the spec implementation". Do not decide a finding yourself and then let decide decide it again; stop the fix run and re-run with the final answers (this happened once in D4a).
- **Design draft with open questions:** a draft that returns "complete" with an open question breaks the spec step. Dispatch `taskflow:designer` with the binding decision and re-run the spec.
- **Merging with the classifier:** the first `gh pr merge` needed explicit user permission for the exact command. After the user's standing rule, auto-merge was allowed. A PR can already be merged when `--auto` runs (CI green); that is not an error.
- **Local tools:** `shellcheck` 0.10.x is required (0.12 flags SC2337 in existing code), `golangci-lint` 2.16.0 and a real `gitleaks` 8.30.1 binary. They are installed per user outside the repository, not by the repository. Real gitleaks tests run with `AIDEVASSIST_LIVE_GITLEAKS` set.
- **Live-test recipe (no private endpoints):** build the binary, write a scratch `config.toml` under a temporary `XDG_CONFIG_HOME` with `explore.bin.claude` and `explore.bin.gitleaks` pointing at stub scripts, run `aidevassist daemon --foreground --socket <path>`, call `aidevassist cli <tool> --project <repo> --socket <path>`, and use a local HTTP mock for `[llm]`. A stub `claude` answering the decision schema returns `{"is_error":false,"result":"","structured_output":{"answers":{"q0":{"type":"noul","noul":0.95}}}}`; see `delegateScript` in `services/aidevassist/cmd/aidevassist/cli_delegate_test.go`.
- **Real systemd user manager:** verified on 2026-12-23 with renamed runtime copies of the units in `$XDG_RUNTIME_DIR/systemd/user`, which needs no installation. The installer itself still only ran against a `systemctl` stub.
- **Real Claude Code session:** verified on 2026-12-24 with the published binary `v0.3.0` and the published plugin `0.4.0` (`claude -p --plugin-dir`, Claude Code 2.1.357): `scout` called `explore` and answered from the places it returned. All release files passed `gh attestation verify`. An interactive terminal was not tested.
- **Real endpoints:** the decision, chat and embedding endpoints were tested live on 2026-12-23; the findings are in [llm-endpoints.md](llm-endpoints.md). The `claude_p` fallback was not part of that test.
- **Agents of the pipeline can publish:** an implementer read "finish with a PR" in its plan and opened and merged #82 before the review. Plans must say that only the caller pushes and opens pull requests.
- **A squash merge hides its commits:** a plan that names a feature commit as its precondition makes the reviewer fail the task; name the pull request.
- **Six pipeline runs in one headless session (2026-12-24, #69 to #87):** each tool of [build-task-tools.md](build-task-tools.md) went through `build-task --headless` at size L. What to do again: pass the minor findings of the design review to the spec step as corrections (they are otherwise only reported; one of them was a wrong `passed` of `ci` for checks that are all skipped); check every plan with `aidevassist flow plan_load` before the implement step; set the squash message with `gh pr merge --auto --squash --subject --body`, because implementers end some commit messages with a `Claude-Session:` line.
- **The ship step can drop changes of `main`:** when `main` moved and a file conflicts, `ship-pr` merges with `-X ours` and reports `resolved` or `blocked`. In three of six runs that removed lines `main` had added to `README.md`, `docs/explore.md` or `docs/handover.md`. Merge `origin/main` by hand right before the ship step, and after it compare each conflicting file with `git diff origin/main` before the pull request merges.
- **Parallel tasks fail in an isolated session:** in a background session that is bound to its worktree, the fixer of a task that ran in its own worktree may not write there; the implement step then stops with a prepared patch (`verify`, first run). Ask in the task text for tasks that run strictly one after another.
- **No race detector on the Raspberry Pi:** `go test -race` ends with `ThreadSanitizer: unsupported VMA range` there, so local runs use `go test ./...` and CI is the only race check. The plan's toolchain must say so, because the implement step runs it on the untouched branch first.
- **`TMPDIR` inside a checkout breaks tests:** tests of `projcfg`, `flow`, `rpc` and `cmd/aidevassist` then find the surrounding repository or get socket paths that are too long, and one test wrote result files into that repository's git directory. Keep the temp directory outside every checkout.
- **Flaky tests:** `TestSnapshotCountsTheMemoryOfChildren` (`internal/backend/lsp`) failed once under `-race` in the CI of #87 and passed on the rerun. `TestCheckTextGivingUpFailsNobodyElse` (`internal/egress`) failed once in the CI of #88, a change of this page only (`gitleaks read "", want a and c, each alone`).
- **Taskflow files** of the pipeline live in the session scratchpad, are not committed and do not survive a session.
