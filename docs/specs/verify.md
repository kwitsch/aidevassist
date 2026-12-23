# Draft spec: session command `verify`

As of: 2026-12-23 · Status: draft, not implemented · Kind: session command (`aidevassist flow verify`) · Context: [build-task-tools.md](../build-task-tools.md)

Runs the check commands of a repository (setup, tests, lint, format check, coverage) on the checked-out branch, records every command with its output and exit code, and says whether the branch is green. It changes no source file and commits nothing.

## What it replaces

In taskflow 4.0.3 the verification gate of `build-task-implement` is an agent on Sonnet. It runs before the first task (`gate:baseline`), after the last one (`gate:final`) and once more after a fix (`gate:recheck`). Its prompt is a procedure of eight steps: check the branch, read the toolchain from the plan, run each command through `tee`, read exit codes from `exit=<n>` lines, substitute file lists, restore files a command modified, move stray files, report.

| Today                                                                                    | With `verify`                                                      |
| ---------------------------------------------------------------------------------------- | ------------------------------------------------------------------ |
| A model runs each command and reports the exit code it read                              | the command starts the processes and knows their exit codes        |
| A command killed by the Bash timeout leaves no `exit=` line and has to be recognized     | every command has its own timeout, and a timeout is a result       |
| The model lists one failure per failing test or lint finding, from the output it read    | one failure per failing check, with the end of its output          |
| The model judges coverage: which files need a test, of which kind, and the 80 % of lines | the 80 % of lines are computed; the other two stay with a reviewer |
| `null` twice ends the run                                                                | no model, no `null`                                                |

The baseline gate needs no model at all. The final gate keeps one short review for the rule that needs judgment, see [What it does not decide](#what-it-does-not-decide).

## Call

```bash
echo '{"plan":"/abs/plan-x.md","branch":"feature/x","label":"baseline"}' | aidevassist flow verify
echo '{"plan":"/abs/plan-x.md","branch":"feature/x","label":"final","base":"<head of the baseline>"}' | aidevassist flow verify
```

The working directory of the call is the checkout to verify. A run that may take longer than the ten minutes of the Bash tool is started in the background; its result is also in the result file.

| Field             | Type    | Required     | Meaning                                                                                                     |
| ----------------- | ------- | ------------ | ----------------------------------------------------------------------------------------------------------- |
| `plan`            | string  | one of these | absolute path of a plan; the toolchain is read as [`plan_load`](plan_load.md) reads it                      |
| `toolchain`       | object  | one of these | `{setup, test, lint, format, coverage}` in the shape `plan_load` returns, for a caller without a plan       |
| `branch`          | string  | yes          | the branch that must be checked out                                                                         |
| `label`           | string  | yes          | names the files of this run: 1 to 32 characters of `A-Za-z0-9._-`                                           |
| `base`            | string  | no           | a full commit id. Without it the run is a baseline run, with it a final run against that commit             |
| `out`             | string  | no           | absolute directory for the result and evidence files; default `<git common dir>/aidevassist/out/`           |
| `timeout_ms`      | integer | no           | per command; default 1 800 000 (30 minutes), at most 10 800 000                                             |
| `coverage_report` | string  | no           | path, relative to the checkout root, of the report the coverage command writes (lcov or a Go cover profile) |
| `min_percent`     | integer | no           | share of changed lines that must be covered; default 80                                                     |
| `dry_run`         | boolean | no           | answer with the commands that would run, and run nothing                                                    |

Unknown fields are refused.

## What runs

| Check      | Baseline run            | Final run                                                             |
| ---------- | ----------------------- | --------------------------------------------------------------------- |
| `setup`    | every command, in order | the same                                                              |
| `test`     | runs                    | runs                                                                  |
| `lint`     | runs                    | runs                                                                  |
| `format`   | `skipped`               | runs on the files changed since `base`; `skipped` when there are none |
| `coverage` | not part of the run     | runs when `test` and `coverage` are commands                          |

A check whose toolchain line is `none` is `skipped`. When a setup command fails, every later check is `skipped`.

## Procedure

1. **Checkout.** The root is `git rev-parse --show-toplevel`. `git branch --show-current` must print `branch`, and `git status --porcelain` must print nothing. Otherwise the run is `blocked`: the restore of step 5 assumes a clean start, so that it never discards an edit of the user.
2. **Toolchain.** From `plan` or `toolchain`. A missing section or line is `blocked`. In a final run `base` must be a commit and an ancestor of `HEAD`.
3. **Commands.** Each command runs as `bash -c <command>` in the root, with the environment of the session, no stdin, and a process group of its own. After `timeout_ms` the group gets `SIGTERM` and ten seconds later `SIGKILL`; the check fails with `timedOut`. Standard output and standard error go to the evidence file as one stream: a line `$ <command>`, the output, a line `exit=<n>` or `exit=timeout`. At most 32 MiB of output per command are kept; the rest is dropped with a note.
4. **Changed files** (final run). `git diff -z --name-only --diff-filter=d <base> HEAD`. In the format command the placeholder `<files>` is replaced by these paths, each quoted for the shell as one argument. A list that would make the command longer than 100 000 bytes is split into several runs, which all have to pass. A format command without the placeholder runs as written.
5. **Tree.** After every command the tree is compared with its clean start. A tracked file that a command modified or deleted is restored from `HEAD` and listed in `restored`; when the command was not a setup command, the check also fails with `modified a tracked file`. A setup command may rewrite a lockfile. A file a command created that git does not ignore is moved to `<out>/stray-<branch>-<label>/` under its relative path and listed in `stray`; this does not change the status.
6. **Coverage** (final run). The coverage command runs like the others. With `coverage_report`, the report is read and compared with the lines added or changed since `base` (`git diff -U0`): per changed file that the report knows, the number of changed lines the report counts as code and the share of them that ran. A file below `min_percent` is a failure of the check `coverage`.
7. **Result.** `green` when every check that applied passed and there is no failure, else `red`. The result goes to stdout and to the result file.

## Output

```json
{
  "status": "red",
  "mode": "final",
  "head": "…",
  "base": "…",
  "root": "/abs/checkout",
  "result": "/abs/out/verify-feature_x-final.json",
  "evidence": "/abs/out/verify-feature_x-final.txt",
  "checks": [
    { "name": "setup", "command": "pnpm install --frozen-lockfile", "exit": 0, "result": "pass", "ms": 8120 },
    { "name": "test", "command": "pnpm -r test", "exit": 1, "result": "fail", "ms": 40311 }
  ],
  "failures": [{ "check": "test", "file": "", "detail": "exit 1", "tail": "…" }],
  "changed": ["src/a.ts", "src/a.test.ts"],
  "coverage": {
    "report": "lcov",
    "files": [{ "file": "src/a.ts", "lines": 12, "covered": 7, "percent": 58 }],
    "unreported": ["src/a.test.ts"]
  },
  "restored": [],
  "stray": [],
  "detail": ""
}
```

| Field        | Meaning                                                                                                                                |
| ------------ | -------------------------------------------------------------------------------------------------------------------------------------- |
| `status`     | `green`, `red` or `blocked` (nothing ran; `detail` says why)                                                                           |
| `checks`     | one entry per command; `result` is `pass`, `fail` or `skipped`; `timedOut` is set when the timeout ended it                            |
| `failures`   | `{check, file, detail, tail}`; `tail` holds the last 4000 bytes of the command's output, `file` is set for coverage and modified files |
| `coverage`   | `report` is `lcov`, `go` or `none` (no report named, or it could not be read; `note` says which)                                       |
| `unreported` | changed files the report does not mention                                                                                              |

File names carry the branch with every character outside `A-Za-z0-9._-` replaced by `_`. Both files have mode 0600; a later run with the same branch and label overwrites them.

## What it does not decide

Two rules of the gate need judgment and stay with a reviewer, who gets `changed` and `coverage` as facts:

- **Which changed files define behavior.** Tests, documents, configuration, lockfiles and generated output need no test. `verify` lists every changed file and makes no such list.
- **The kind of test.** In taskflow a changed file counts as covered only through test lines added or changed on the branch that target it, and a file with a runtime harness needs a test that runs it, not one that reads it as text.

A final gate is therefore `verify` followed by one short review of the changed test files, and only when `verify` is green.

## Failures

| Case                                                                                      | Result                                                                                  |
| ----------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------- |
| Invalid JSON, both or neither of `plan` and `toolchain`, a bad `label`, an unknown field  | exit 2, a message on stderr, nothing on stdout                                          |
| Not a git checkout, wrong branch, dirty tree, toolchain incomplete, bad `base`, no `bash` | exit 0, `status: "blocked"`                                                             |
| The out directory or a file in it cannot be written                                       | exit 1, a message on stderr; nothing ran                                                |
| A check fails or times out                                                                | exit 0, `status: "red"`                                                                 |
| The command itself is interrupted                                                         | the running check's process group is ended, files a check modified are restored, exit 1 |

A caller reads `status`, never the exit code alone.

## Security

- **One permission covers the toolchain.** Today each command of the gate is a Bash call of its own and passes the session's Bash rules one by one. With `verify`, one Bash call (`aidevassist flow verify`) runs every command of the toolchain. Who allows that call allows what the plan names. The commands are the first lines of the evidence file, and `dry_run` returns them without running anything.
- The toolchain comes from a plan a model wrote. `verify` never runs it with more rights than the session has: it is a child of the session's Bash tool, inside its sandbox when there is one.
- It never commits, pushes, switches a branch, stashes or resets. The only changes to the tree are the restore and the move of step 5, and only after a clean start.
- The evidence file can contain what a test prints, secrets included. It stays in the out directory with mode 0600 and is sent nowhere.

## Tests

Unit tests come first, in `internal/flow`, against temporary git repositories and toolchains made of small shell scripts:

- pass, fail, timeout (the process group is gone afterwards), a failing setup command that skips the rest;
- baseline and final mode, `base` that is no ancestor;
- the file list in the format command: a path with a space, a quote, a leading dash, a newline; an empty list; a list that needs two runs;
- restore of a modified and of a deleted tracked file, with and without setup; a stray file is moved, an ignored one is left;
- every `blocked` case; `dry_run` runs nothing;
- both report formats with changed lines inside and outside of them, a report that does not exist.

Live test: run baseline and final on a branch of this repository with its own commands (`pnpm -r test`, `pnpm lint`, `dprint check`), once green and once with a failing test, from a Claude Code session through the Bash tool.

## Open questions

| #   | Question                                                                                                                                                                                                                                                                     |
| --- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 1   | Should the toolchain come from the repository instead of the plan, for example a `[verify]` table in `.aidevassist.toml` that needs `aidevassist trust`? It would make the commands reviewable and pinned. It needs a configuration class for commands, which does not exist |
| 2   | In a linked worktree the default out directory lies outside the working directory. Does the Bash sandbox of Claude Code allow writing there? To check in a live session; `out` is the way around it                                                                          |
| 3   | The gate fixer gets one failure per check and the end of the output instead of one failure per test. Whether it fixes as well from that is not measured                                                                                                                      |
| 4   | Does a background Bash call work for an agent a workflow script dispatched, and is the agent told when it ends? To check in a live session                                                                                                                                   |
| 5   | Reports other than lcov and Go cover profiles (Cobertura, JaCoCo, coverage.py JSON)                                                                                                                                                                                          |
| 6   | Go cover profiles name files by import path; mapping them needs the module path of the nearest `go.mod`                                                                                                                                                                      |
