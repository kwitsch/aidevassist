# Draft spec: session command `ci`

As of: 2026-12-23 · Status: draft, not implemented · Kind: session command (`aidevassist flow ci`) · Context: [build-task-tools.md](../build-task-tools.md)

Waits a bounded time for the CI of a pushed branch and reports its state for exactly the pushed commit, with the logs of the jobs that failed. It only reads.

## What it replaces

In taskflow 4.0.3 the ship script dispatches the agent `ci-monitor` on Haiku, up to six times. Each round the agent finds the head commit, polls the platform CLI every 30 seconds for about five minutes with `sleep` inside its Bash calls, classifies what it saw and copies log lines into its answer.

| Today                                                                                               | With `ci`                                      |
| --------------------------------------------------------------------------------------------------- | ---------------------------------------------- |
| A model sleeps and polls for up to half an hour                                                     | a process sleeps and polls                     |
| "No CI" is a judgment the prompt hedges with rules (zero runs, twice, not on the first poll)        | the rule is code                               |
| A CLI or login error and "no CI" look alike; the prompt says to report `running` then               | an error is its own state                      |
| The monitor copies the last 50 log lines of each failed job                                         | the command cuts them                          |
| The monitor asks jev-api whether a failure is flaky or caused by the code, when that tool is loaded | the command asks the daemon's decision backend |

The CI fixer stays an agent: it decides what to do about a failure.

## Call

```bash
echo '{"branch":"feature/x"}' | aidevassist flow ci
```

The working directory of the call is a checkout of the repository.

| Field       | Type    | Required | Meaning                                                                              |
| ----------- | ------- | -------- | ------------------------------------------------------------------------------------ |
| `branch`    | string  | yes      | the pushed branch                                                                    |
| `wait_ms`   | integer | no       | how long to wait for a final state; default 270 000, at most 570 000, `0` polls once |
| `platform`  | string  | no       | `github` or `gitlab`; default: from the URL of the branch's remote                   |
| `classify`  | boolean | no       | ask the decision backend for the cause of each failed job; default `true`            |
| `log_lines` | integer | no       | lines kept per failed job; default 50, at most 200                                   |

The default wait stays under the ten minutes of the Bash tool. A caller that wants to wait longer calls again; a state of `running` says so.

## Procedure

1. **Commit.** The head is `git rev-parse <branch>`. The same commit must be on the remote (`git ls-remote` for the branch); otherwise the result is `blocked` with `not pushed`: CI of another commit says nothing about this one.
2. **Platform.** From the remote URL, or `platform`. The CLI (`gh` or `glab`) must be on `PATH` and logged in; otherwise `error`.
3. **Poll** every 30 seconds until the state is final or `wait_ms` is over. Only checks, runs and pipelines of the head commit count; those of an older commit are ignored. The calls are the ones the monitor uses today: `gh pr checks` and `gh run list --branch` on GitHub, `glab ci status` and the pipelines API on GitLab. Their exact fields are fixed against the CLI documentation when the command is written.
4. **State**, see below.
5. **Failed jobs.** For each: name, a one-line reason, the id needed to run it again (the run id on GitHub, the job id on GitLab) and the last `log_lines` lines of its failed log (`gh run view <id> --log-failed`, `glab ci trace <job>`), at most 16 kB per job.
6. **Cause** (with `classify`). One `choice` question per failed job to the daemon (`/v1/decide`): the state is the job name and its log excerpt, the options are `flaky-infra` (runner, network, timeout, a service that was down) and `code-caused` (a test, the build, lint or types fail because of the change). The answer goes into the job as `cause` and `p`. When the daemon cannot be reached or the backend fails, the jobs carry neither and `detail` says so.

| State     | Rule                                                                                                                  |
| --------- | --------------------------------------------------------------------------------------------------------------------- |
| `passed`  | every check of the head commit finished successfully                                                                  |
| `failed`  | at least one check of the head commit failed, even while others still run                                             |
| `running` | checks exist, none failed, not all finished; or none were seen yet and `none` is not proven                           |
| `none`    | the platform answered without error, at least twice and at least 90 seconds apart, that the head commit has no checks |
| `error`   | the CLI is missing, not logged in, or failed on every poll; `detail` holds its message                                |
| `blocked` | the branch does not exist or is not pushed                                                                            |

## Output

```json
{
  "status": "failed",
  "head": "…",
  "platform": "github",
  "url": "https://…/pull/12",
  "waitedMs": 91000,
  "polls": 4,
  "jobs": [
    { "name": "test (go)", "state": "failed", "rerunId": "1234567", "reason": "exit code 1", "log": "…", "cause": "code-caused", "p": 0.83 }
  ],
  "detail": ""
}
```

`jobs` lists every check of the head commit with its `state` (`passed`, `failed`, `running`, `skipped`); only failed ones carry `rerunId`, `reason`, `log`, `cause` and `p`. `url` is the pull or merge request of the branch when there is one.

Whether a failure is worth a rerun stays with the caller. taskflow reruns when every failed job is `flaky-infra` at 0.7 or more and no rerun was tried.

## Failures

| Case                                               | Result                                         |
| -------------------------------------------------- | ---------------------------------------------- |
| Invalid JSON, a missing `branch`, an unknown field | exit 2, a message on stderr, nothing on stdout |
| Not a git checkout                                 | exit 1                                         |
| Everything else                                    | exit 0; the caller reads `status`              |
| A poll fails and a later one works                 | the failed poll is counted in `detail` only    |
| The command is interrupted                         | exit 1, nothing on stdout                      |

## Security

- The command never reruns, cancels or changes anything on the platform, and writes no file.
- It uses the login of the session's `gh` or `glab`. No token passes through it.
- With `classify`, the job name and the log excerpt go to the decision backend: `decide.url`, local by default. A CI log can contain what a job printed, so a remote `decide.url` receives it; `classify: false` keeps the logs on the machine. The excerpt is not written to any journal.
- A branch name starts with no dash and is passed as one argument; it never reaches a shell.

## Configuration

No new key. The programs come from the session's `PATH`, as for the other session commands; the question goes through the socket `aidevassist cli` uses.

## Tests

Unit tests come first, in `internal/flow`, against stub `gh` and `glab` programs that print recorded answers:

- each state of the table, with the `none` rule on both sides of its two conditions;
- runs of an older commit are ignored;
- a branch that is not pushed; a CLI that is missing; a CLI that fails once and then works;
- the log cut by lines and by bytes;
- `classify` with a daemon that answers, one that is not there and one that fails;
- the wait ends at `wait_ms`, and at once on a final state.

Live test: on a pull request of this repository, once while CI runs, once after it passed and once on a branch with a failing test.

## Open questions

| #   | Question                                                                                                                                                                                                  |
| --- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 1   | Whether the decision model tells a flaky job from a broken one is not measured; taskflow calls its jev-api hint "not calibrated" too. Collect failed jobs with their real outcome before trusting `cause` |
| 2   | A platform without checks on the commit but with a required check that never starts looks like `none`. The branch protection would have to be read to tell                                                |
| 3   | Hosts other than GitHub and GitLab                                                                                                                                                                        |
| 4   | A background Bash call would allow one long wait instead of several calls, see question 4 of [verify](verify.md)                                                                                          |
