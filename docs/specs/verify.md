# Spec: session command `verify`

As of: 2026-12-24 · Status: implemented (`services/aidevassist/internal/flow`) · Kind: session command (`aidevassist flow verify`) · Context: [build-task-tools.md](../build-task-tools.md)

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

The working directory of the call lies in the checkout to verify. A run that may take longer than the ten minutes of the Bash tool is started in the background by the caller. The result file of an earlier run is removed at the start and the new one appears atomically at the end, so a caller can wait for the file. The old file is removed only shortly after the start, and nothing in the result identifies the run: a caller who waits for the file deletes it before starting the run, or uses a label that was not used before.

Do not edit the checkout during a run, and do not start two runs in one checkout: a change to a tracked file looks like a change of the running command and is undone.

| Field             | Type    | Required     | Meaning                                                                                                                                                  |
| ----------------- | ------- | ------------ | -------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `plan`            | string  | one of these | absolute path of a plan; the toolchain is read as [`plan_load`](plan_load.md) reads it                                                                   |
| `toolchain`       | object  | one of these | `{setup, test, lint, format, coverage}` in the shape `plan_load` returns, for a caller without a plan. All five keys are required; a value may be `null` |
| `branch`          | string  | yes          | the branch that must be checked out                                                                                                                      |
| `label`           | string  | yes          | names the files of this run: 1 to 32 characters of `A-Za-z0-9._-`                                                                                        |
| `base`            | string  | no           | a full commit id. Without it the run is a baseline run, with it a final run against that commit                                                          |
| `out`             | string  | no           | absolute directory for the result and evidence files; default `<git common dir>/aidevassist/out/`. A directory in the checkout must be ignored by git    |
| `timeout_ms`      | integer | no           | per command; default 1 800 000 (30 minutes), at most 10 800 000                                                                                          |
| `coverage_report` | string  | no           | path, relative to the checkout root, of the report the coverage command writes (lcov or a Go cover profile)                                              |
| `min_percent`     | integer | no           | share of changed lines that must be covered; default 80                                                                                                  |
| `dry_run`         | boolean | no           | answer with status `dry_run` and the commands that would run (`planned`), run nothing and create no file                                                 |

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

1. **Checkout.** The root is `git rev-parse --show-toplevel`. `git branch --show-current` must print `branch`, and `git status --porcelain` must print nothing. Otherwise the run is `blocked`: the restore of step 5 assumes a clean start, so that it never discards an edit of the user. The result file, evidence file and stray directory of an earlier run with the same branch and label are removed first.
2. **Toolchain.** From `plan` or `toolchain`. A missing section or line of the plan, an empty command, or a format command with `<files>` inside quotes (`'…'`, `"…"`, `$'…'`) or after a backslash is `blocked`; other findings of the plan do not matter. In a final run `base` must be a full commit id and an ancestor of `HEAD`.
3. **Commands.** Each command runs as `bash -c <command>` in the root, with the environment of the session, no stdin, and a process group of its own. After `timeout_ms` the group gets `SIGTERM`, and what is left of it ten seconds later gets `SIGKILL`, also when `bash` itself has ended before; an interruption does the same. The check fails with `timedOut`. What a command leaves running in its group ends with the command, so a setup command cannot leave a server for the tests. Standard output and standard error go to the evidence file as one stream: a line `$ <command>`, the output, a line `exit=<n>`, `exit=timeout`, `exit=interrupted` or `exit=not started`. A death by signal is 128 + signal. At most 32 MiB of output per command are kept; the rest is dropped with a note.
4. **Changed files** (final run). `git diff -z --name-only --diff-filter=d -M <base> <head>`. In the format command every placeholder `<files>` becomes `"$@"`, and these paths are the positional parameters of the command, which runs as `bash -c <command> bash <path>…`. A path is never text of the command, so the shell reads no character of a file name; a path that starts with `-` becomes `./-…`. The evidence file has the paths, each quoted, in a line `# "$@": …` below the line of the command. A list that, with the command, is longer than 100 000 bytes is split into several runs, which all have to pass. A format command without the placeholder runs as written. The placeholder stands outside quotes and not after a backslash: there `"$@"` is literal text or ends the quotes around it, so such a command is refused before anything runs. In the body of a shell function `"$@"` stands for the arguments of the function, so the placeholder does not belong there either.
5. **Tree.** After every command the tree is compared with its clean start. A tracked file that a command modified or deleted is restored from the start commit and listed in `restored`; when the command was not a setup command, the check also fails with `modified a tracked file`. A setup command may rewrite a lockfile. A file a command created that git does not ignore is moved to `<out>/stray-<branch>-<label>-<hash>/`, named as the files of the run (see [Output](#output)), under its relative path and listed in `stray`; this does not change the status. A directory of the checkout that such a move leaves empty is removed, and so are the ones above it up to the root, so that the next command and the next run find the tree of the first; this includes a directory that was there, empty, before the command. A directory that still holds something, such as an ignored file, stays. An empty directory that a command creates stays as well: git lists no directories, so it is not seen. "Ignore" means the rules of the start: changed `.gitignore` and `.gitattributes` files are restored and new ones moved (the topmost first) before any other new file is looked at, so that an extended `.gitignore` hides nothing. What stands in the way of a rule file that has to be restored is moved first. A path git ignored before a command is never moved, so that a removed or changed rule, also one outside these files, does not move the user's ignored files; such a file may then show up as untracked. The cleaning is repeated, at most ten times, until nothing is left, and a file that vanishes meanwhile is not an error. A command that moves `HEAD`, switches the branch or leaves a merge, cherry-pick or revert open (a new `MERGE_HEAD`, `CHERRY_PICK_HEAD` or `REVERT_HEAD`) fails its check, the tree stays as it is, and all later checks are `skipped`. `git restore` has 30 minutes, every other git call two; after that git gets `SIGTERM`, so that it removes its lock files.
6. **Coverage** (final run). The coverage command runs like the others. With `coverage_report`, the report is read before the tree is cleaned and compared with the lines added or changed since `base` (`git diff -U0`): per changed file that the report knows, the number of changed lines the report counts as code and the share of them that ran. A file below `min_percent` is a failure of the check `coverage`. See [Coverage reports](#coverage-reports).
7. **Result.** `green` when every check that applied passed and there is no failure, else `red`. The result goes to stdout and to the result file.

### Coverage reports

- **lcov:** an absolute `SF` path is taken relative to the root. A relative one is looked up from the directory of the report upwards to the root, and the first existing file counts, because the packages of a monorepo write paths relative to themselves.
- **Go cover profile:** the module path of the nearest `go.mod`, not beyond the root, maps a file to its name in the profile. All lines from the first to the last of a block count as code, blank and comment lines included.
- A report that is missing, was not written by the command, lies outside the checkout, is larger than 64 MiB, malformed or of another format gives `report: "none"` with a `note` and no failure.

## Output

```json
{
  "status": "red",
  "mode": "final",
  "head": "…",
  "base": "…",
  "root": "/abs/checkout",
  "result": "/abs/out/verify-feature_x-final-fb4c581f.json",
  "evidence": "/abs/out/verify-feature_x-final-fb4c581f.txt",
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

| Field        | Meaning                                                                                                                                                                                                                                                                                                      |
| ------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `status`     | `green`, `red`, `blocked` (nothing ran; `detail` says why) or `dry_run`                                                                                                                                                                                                                                      |
| `result`     | path of the result file; empty in a dry run and when a run is `blocked` before the out directory is known                                                                                                                                                                                                    |
| `evidence`   | path of the evidence file, whose first lines are the planned commands; empty when nothing ran                                                                                                                                                                                                                |
| `checks`     | one entry per command; `result` is `pass`, `fail` or `skipped`, in a dry run `planned` or `skipped`; `command` is the command as the toolchain has it, for `format` with `<files>`; `exit` is `null` when the command did not run, timed out or could not start; `timedOut` is set when the timeout ended it |
| `failures`   | `{check, file, detail, tail}`; `tail` holds the last 4000 bytes of the command's output, `file` is set for coverage and modified files                                                                                                                                                                       |
| `coverage`   | `null` in a baseline run and when nothing ran; `report` is `lcov`, `go` or `none` (no report named, or it could not be used; `note` says why)                                                                                                                                                                |
| `unreported` | changed files the report does not mention                                                                                                                                                                                                                                                                    |

File names carry the branch with every character outside `A-Za-z0-9._-` replaced by `_`, the label, and a hash: the first eight hex digits of the SHA-256 of the branch, a NUL byte and the label (`printf '%s\0%s' "$branch" "$label" | sha256sum | cut -c1-8`). The out directory is shared by all worktrees, and the readable part alone is the same for `feature/x` and `feature_x`, or for branch `a` with label `b-c` and branch `a-b` with label `c`; the hash keeps one run from removing the files of another. Both files have mode 0600; a later run with the same branch and label replaces them.

## What it does not decide

Two rules of the gate need judgment and stay with a reviewer, who gets `changed` and `coverage` as facts:

- **Which changed files define behavior.** Tests, documents, configuration, lockfiles and generated output need no test. `verify` lists every changed file and makes no such list.
- **The kind of test.** In taskflow a changed file counts as covered only through test lines added or changed on the branch that target it, and a file with a runtime harness needs a test that runs it, not one that reads it as text.

A final gate is therefore `verify` followed by one short review of the changed test files, and only when `verify` is green.

## Failures

| Case                                                                                                                                                 | Result                                                                                      |
| ---------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------- |
| Invalid JSON, both or neither of `plan` and `toolchain`, a toolchain without its five keys, a bad `label`, an unknown field                          | exit 2, a message on stderr, nothing on stdout                                              |
| Not a git checkout, no `git` or `bash`, no commit, wrong branch, dirty tree, toolchain incomplete, bad `base`, `out` in the checkout and not ignored | exit 0, `status: "blocked"`                                                                 |
| The out directory or a file in it cannot be written                                                                                                  | exit 1, a message on stderr that names `out`; nothing ran                                   |
| A check fails, times out, cannot start, modifies a tracked file or moves `HEAD`; coverage too low                                                    | exit 0, `status: "red"`                                                                     |
| git fails, or the tree cannot be cleaned (for example a modified submodule)                                                                          | exit 1, a message that names the checkout; the evidence file stays, there is no result file |
| The command itself is interrupted (`SIGINT`, `SIGTERM`, `SIGHUP`; not one ignored at start)                                                          | the running check's process group is ended, the tree is cleaned, exit 1, no result file     |

A caller reads `status`, never the exit code alone.

## Security

- **One permission covers the toolchain.** Today each command of the gate is a Bash call of its own and passes the session's Bash rules one by one. With `verify`, one Bash call (`aidevassist flow verify`) runs every command of the toolchain. Who allows that call allows what the plan names. The commands are the first lines of the evidence file, and `dry_run` returns them without running anything.
- The toolchain comes from a plan a model wrote. `verify` never runs it with more rights than the session has: it is a child of the session's Bash tool, inside its sandbox when there is one.
- It never commits, pushes, switches a branch, stashes or resets. The only changes to the tree are the restore and the move of step 5, and only after a clean start. What a command changes outside the worktree, `.git/info/exclude` and `.git/config` included, stays.
- The evidence file can contain what a test prints, secrets included. It stays in the out directory with mode 0600 and is sent nowhere.

## Tests

Unit tests come first, in `internal/flow`, against temporary git repositories and toolchains made of small shell scripts:

- pass, fail, timeout (the process group is gone afterwards), a failing setup command that skips the rest;
- baseline and final mode, `base` that is no ancestor;
- the file list in the format command: a path with a space, a quote, a leading dash, a newline; an empty list; a list that needs two runs; a name made of shell commands under a placeholder in `$'…'` or after a backslash, which is refused and runs nothing;
- restore of a modified and of a deleted tracked file, with and without setup; a stray file is moved, an ignored one is left; the directories a move empties are gone, and a command that creates a directory passes twice in a row;
- two branches, or two labels, with the same readable name have files of their own;
- every `blocked` case; `dry_run` runs nothing;
- both report formats with changed lines inside and outside of them, a report that does not exist, is old, malformed or leads out of the checkout;
- rule files: `.gitignore` emptied, deleted or extended, new ones that hide or reveal files, changed `.gitattributes`; ignored files stay in place in every case;
- a command that moves `HEAD` or leaves an operation open, a leftover process, an interruption, an out directory in the checkout.

Live test: run baseline and final on a branch of this repository with its own commands, once green and once with a failing test, from a Claude Code session through the Bash tool.

## Decisions

| #   | Question                                                                             | Decision                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                |
| --- | ------------------------------------------------------------------------------------ | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 1   | Toolchain from the repository, for example a `[verify]` table in `.aidevassist.toml` | Plan or caller only. A toolchain from the repository needs a configuration class for commands with trust; a follow-up                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                   |
| 2   | Default out directory of a linked worktree lies outside the working directory        | The default stays. When it is not writable the run ends with exit 1 before anything ran and names `out`, which may be an ignored directory of the checkout. Checked live on 2026-12-23 from a linked worktree: the default was writable; whether a sandboxed Bash call may write there is still open                                                                                                                                                                                                                                                                                                                                                                                                                                    |
| 3   | One failure per check instead of one per test                                        | One failure per check with the last 4000 bytes; the evidence file has the rest. The effect on the gate fixer is not measured                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                            |
| 4   | Background run for an agent a workflow script dispatched                             | `verify` never puts itself in the background. The old result file is removed at the start and the new one appears atomically at the end, so a caller can wait for the file; it deletes the file before starting the run, or uses a label that was not used before, because it could otherwise read the result of an earlier run. Checked live on 2026-12-24 with an agent of a workflow script: it can start a Bash call in the background and gets a notification when the call ends while it is still working, but it cannot end its turn to wait, because the call is ended with its final answer. Such an agent therefore waits in the foreground (calls of at most ten minutes) until the notification or the result file is there |
| 5   | Reports other than lcov and Go cover profiles                                        | Not supported; such a report gives `none` and a note                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                    |
| 6   | Mapping of Go cover profiles                                                         | Module path of the `go.mod` nearest to the changed file, inside the checkout                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                            |
| 7   | How the changed files reach the format command                                       | As positional parameters (`"$@"`), never as text of the command. A check of the quotes around the placeholder cannot know every construct of the shell, and a file name that got past it ran as a command (`$'…'`, a backslash). The check stays, because `"$@"` stands for the files only outside quotes                                                                                                                                                                                                                                                                                                                                                                                                                               |
| 8   | Directories that cleaning leaves empty                                               | Removed, up to the root: git lists no directory, and one that was left made the same toolchain green in the first run and red in the second (`mkdir gen`). An empty directory that a command creates is not seen and stays                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                              |
| 9   | Names in the out directory                                                           | The readable names of branch and label, then eight hex digits of a SHA-256 of both. The directory is shared by all worktrees, and the readable names alone are the same for different branches and labels, so one run removed the files of another                                                                                                                                                                                                                                                                                                                                                                                                                                                                                      |
