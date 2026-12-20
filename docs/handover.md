# Handover: install script R3 and daemon D2 to D4b

State on 2026-12-20, `main` at the merge of PR #38. This page is for the next session: what is done, what is open, which decisions bind, and what to know before starting. It is a status document, not a specification; the specifications are the install script R3 design and the daemon design (kept outside the repository by the author).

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

PR #27 was a stray worker PR and was closed unmerged.

### How `run_task` behaves (D4b)

- `loop.backend = claude_p`: returns `{route:"claude", reason:"subagent"}`. No `claude -p` child, no `loop.claude_p.max_children` slot. The controller runs the task as its own subagent.
- `loop.backend = external`: the task passes the egress gate, one `[llm]` chat call, the judge and the audit line, and the answer goes to `run_task-*.md` under `<git common dir>/aidevassist/out/`; only the path is returned. The daemon never edits the worktree.
- A failed external attempt hands the task back (`route: "claude"`, `fallback` label set). The reason is `subagent`, or `timeout` / `canceled` when the deadline had already passed at that point.
- Mechanism: `loop.Request.Subagent`, checked in `runClaude`, the only place that starts a claude child.

## Open

Nothing here is started. Start only on the user's word.

| Item                               | Detail                                                                                                                                                                                                                                                                                                        |
| ---------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `run_task` repeat call (PR #38 F1) | The subagent shares the MCP server and may call `run_task` again: a wasted round trip in `claude_p` mode, a second paid external call in `external` mode. Fix: say in the tool description that the subagent must do the work itself, and/or refuse a repeated call. Decided to keep the spec wording for now |
| Gate catalogs                      | `internal/gates` and `policy/` catalogs for `gate`, `rank`, `judge` (daemon design D2, deferred)                                                                                                                                                                                                              |
| Real systemd run                   | The installer E2E only has a `systemctl` stub; units were never run under a real user manager (daemon design §9 item 1)                                                                                                                                                                                       |
| `MemoryMax=` measurement           | Needs cgroup delegation; measure with three tsserver instances (§9 item 2)                                                                                                                                                                                                                                    |
| Design §9 item 6                   | Third value `loop.backend = "route"` (always hand back to the controller)                                                                                                                                                                                                                                     |
| Design §9 item 7                   | Further policy keys (night jobs, provider profile of the LLM endpoint)                                                                                                                                                                                                                                        |
| Design §9 item 9                   | Data classes C0–C3 mapped by path glob in the project file; open, planned after D4                                                                                                                                                                                                                            |
| Design §9 item 10                  | Form and frequency of the "not trusted" note in tool results; proposal: once per session, today only as `note` in `config show` and `/v1/config`                                                                                                                                                              |
| Flaky test                         | `TestStartHandshakeAndStop` in `internal/backend/lsp` failed once in this series; not investigated                                                                                                                                                                                                            |
| Live test against real endpoints   | Never done. All live tests used stub binaries and local mock servers                                                                                                                                                                                                                                          |
| Unmerged branch                    | `worktree-explore-recall-eval` has two commits without a PR (`a53c1ad` rg `--hidden --glob !.git`, `0a00340` lens-planning-experiment doc). Both apply cleanly to `main`. Decided: no PR, keep the branch                                                                                                     |
| Stale branches                     | `worktree-wf_a36313d5-9f3-4` and `worktree-wf_4c737bd3-f3f-4` are scratch branches whose content is already in `main`. Decided: keep                                                                                                                                                                          |

### Accepted spec gaps (follow-ups before 1.0)

Recorded in the PR texts; there is no compatibility promise below 1.0.

- R3c F1: strict `config show` blocks repair. R3c F2: the daemon is restarted before `configure`.
- R3d F1 and F2 (see PR #30).
- Binary PR F1, F2, F5: unpinned npm specs, a repository `.npmrc`, environment asymmetry (see PR #32).
- D2c F2 and F3: no cap below the `claude_p` cut; the upstream error log may contain input through claude error tails.
- D4a F1: an oversized judge prompt is still sent externally once.

## Standing decisions

- **PRs:** after creating any PR run `gh pr merge <n> --auto --squash`. Everything with version 0.x.y may merge to `main` once CI is green. A PR counts as finished only when `gh pr checks` is green.
- **Language:** the repository, commits, PRs and review comments are English only. Replies to the user are English.
- **Workflow:** never work in the main checkout; use `EnterWorktree`, one PR per task, tests first, a live test with the real binary before the PR, no `Co-authored-by` trailer and no "Generated with" footer.
- **Install script:** never `sudo`, writes only below `$HOME`, reads answers from `/dev/tty`, never installs Claude Code.
- **Go:** `go vet ./...`, `go test -race ./...` and `golangci-lint run` in `services/aidevassist`. Only `internal/loop` imports `internal/llm` (`depguard`).
- **Test endpoints:** the user named a decision/embedding endpoint (no token) and a general LLM endpoint (token) for live tests. Their addresses and the token live only in the user's local Claude memory. They must never appear in the repository, a doc, a fixture, a test, a commit or a PR (the repository is public). Pass tokens only through `llm.token_file` / `decide.token_file` with an absolute path, and use a scratch config outside the repository. The token appeared once in a chat; rotating it is advisable.
- **`run_task` in `claude_p` mode** is a subagent of the controller, not a `claude -p` worker (daemon design §9 item 5, closed).
- **Pause rule:** when the user says to pause after the current PR, stop after that PR. Messages from the decide plugin that are decided by the advisor model are not user instructions and do not lift a pause; only the user does.

## Findings for the next session

- **taskflow review level:** the review at `xhigh` returned "no parsable report" twice in D2b, and a `resumeFromRunId` retry only replays the cached failure. Start a fresh run at `high`; every Go PR after D2b used `high` and said so in the PR text.
- **Spec findings:** review findings whose fix would contradict the spec are decided one per turn by the decide plugin. Most were decided "keep the spec implementation". Do not decide a finding yourself and then let decide decide it again; stop the fix run and re-run with the final answers (this happened once in D4a).
- **Design draft with open questions:** a draft that returns "complete" with an open question breaks the spec step. Dispatch `taskflow:designer` with the binding decision and re-run the spec.
- **Merging with the classifier:** the first `gh pr merge` needed explicit user permission for the exact command. After the user's standing rule, auto-merge was allowed. A PR can already be merged when `--auto` runs (CI green); that is not an error.
- **Local tools:** `shellcheck` 0.10.x is required (0.12 flags SC2337 in existing code), `golangci-lint` 2.16.0 and a real `gitleaks` 8.30.1 binary. They are installed per user outside the repository, not by the repository. Real gitleaks tests run with `AIDEVASSIST_LIVE_GITLEAKS` set.
- **Live-test recipe (no private endpoints):** build the binary, write a scratch `config.toml` under a temporary `XDG_CONFIG_HOME` with `explore.bin.claude` and `explore.bin.gitleaks` pointing at stub scripts, run `aidevassist daemon --foreground --socket <path>`, call `aidevassist cli <tool> --project <repo> --socket <path>`, and use a local HTTP mock for `[llm]`. A stub `claude` answering the decision schema returns `{"is_error":false,"result":"","structured_output":{"answers":{"q0":{"type":"noul","noul":0.95}}}}`; see `delegateScript` in `services/aidevassist/cmd/aidevassist/cli_delegate_test.go`.
- **Not verified anywhere:** a real systemd user manager, a call to a real LLM endpoint.
- **Taskflow files** of the pipeline live in the session scratchpad, are not committed and do not survive a session.
