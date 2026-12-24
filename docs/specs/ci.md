# Spec: session command `ci`

As of: 2026-12-24 · Status: implemented (`services/aidevassist/internal/flow`) · Kind: session command (`aidevassist flow ci`) · Context: [build-task-tools.md](../build-task-tools.md)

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

| Field       | Type    | Required | Meaning                                                                                                 |
| ----------- | ------- | -------- | ------------------------------------------------------------------------------------------------------- |
| `branch`    | string  | yes      | the pushed branch; it does not start with `-`                                                           |
| `wait_ms`   | integer | no       | how long to wait for a final state; default 270 000, at most 570 000, `0` polls once                    |
| `platform`  | string  | no       | `github` or `gitlab`; default: from the URL of the branch's remote. A self-hosted installation needs it |
| `classify`  | boolean | no       | ask the decision backend for the cause of each failed job; default `true`                               |
| `log_lines` | integer | no       | lines kept per failed job; default 50, at most 200                                                      |

Unknown fields are refused. The longest wait stays under the ten minutes of the Bash tool. A caller that wants to wait longer calls again; a state of `running` says so.

## Procedure

1. **Commit.** The head is the commit of `refs/heads/<branch>` in the checkout.
2. **Remote.** `branch.<b>.remote`, else `origin`. As git allows, the setting may be a URL instead of a name (`gh pr checkout` sets one for a fork); it is then used as the URL, with `insteadOf` applied. A value that starts with `-` is refused.
3. **Pushed.** `git ls-remote` must show the same commit for exactly this branch; otherwise the result is `blocked` with `not pushed`: CI of another commit says nothing about this one. When the remote cannot be read the result is `error`, because nothing is known. git itself does not prompt; ssh can still ask on the terminal, for example for a passphrase, and such a call ends at the git timeout of two minutes.
4. **Platform.** `platform`, else the host of the URL: `github.com` or `gitlab.com`. Another host is `error`, never a guess. Host and repository path come from the URL; a path with a segment `.` or `..` is refused. The CLI (`gh` or `glab`) must be on `PATH` and logged in, otherwise the result is `error`.
5. **Poll** every 30 seconds until the state is final or `wait_ms` is over. `wait_ms` counts from the start of the call, and the first poll always runs. Only entries of the head commit count.
6. **Request and logs**, after at least one good answer and unless a login error ended the wait: the pull or merge request of the branch with this head, an open one first, and the logs of the failed jobs. On GitHub a log is cut behind the last line with `##[error]`, whose text becomes the reason, because cleanup steps follow it. Then the last `log_lines` lines are kept, at most 16 000 bytes per job.
7. **Cause** (with `classify`). One `choice` question per failed job with a log to the daemon (`/v1/decide`): the state is the job name and its log excerpt, the options are `flaky-infra` (the runner, the network, a timeout or a service that was down) and `code-caused` (a test, the build, lint or types fail because of the change). The answer goes into the job as `cause` and `p`, the probability of that option. Without a daemon, or when the backend fails, the jobs carry neither and `detail` says so.

| Limit                                   | Value                                |
| --------------------------------------- | ------------------------------------ |
| one `gh` or `glab` call                 | 30 s                                 |
| request, logs and causes after the wait | 2 minutes                            |
| the whole call                          | 595 s                                |
| one list answer                         | 8 MiB; a larger one is a failed poll |

### Requests

Every request is one read-only call with the login of the session:

```text
gh   api --hostname=<host> --paginate <path>                   lists
glab api --hostname=<host> --paginate <path>                   lists
gh   api --hostname=<host> --allow-escape-sequences <path>     logs
glab api --hostname=<host> <path>                              logs
```

`gh` refuses a body with terminal escape sequences without `--allow-escape-sequences`, and nearly every job log has them. An older `gh` does not know the flag; the call is then repeated once without it.

| GitHub, below `repos/<owner>/<repo>/` | Fields                                                                                      |
| ------------------------------------- | ------------------------------------------------------------------------------------------- |
| `actions/runs?head_sha=<sha>`         | `id`, `name`, `head_sha`, `status`, `conclusion`                                            |
| `commits/<sha>/check-runs`            | `id`, `name`, `head_sha`, `status`, `conclusion`, `details_url`, `app.slug`, `output.title` |
| `commits/<sha>/status`                | `statuses[]`: `context`, `state`, `description`                                             |
| `commits/<sha>/pulls`                 | `html_url`, `state`, `head.sha`, `head.ref`                                                 |
| `actions/jobs/<id>/logs`              | plain text; it answers for a finished job while its run goes on                             |

| GitLab, below `projects/<path>/`          | Fields                                                                 |
| ----------------------------------------- | ---------------------------------------------------------------------- |
| `pipelines?sha=<sha>`                     | `id`, `sha`, `ref`, `status`; the newest pipeline of each `ref` counts |
| `pipelines/<id>/jobs`                     | `id`, `name`, `status`, `allow_failure`, `failure_reason`              |
| `repository/commits/<sha>/merge_requests` | `web_url`, `state`, `sha`, `source_branch`                             |
| `jobs/<id>/trace`                         | plain text                                                             |

The GitLab half was tested only against a fake `glab`, never against a real installation.

### State of a job

| State     | GitHub                                                                                      | GitLab                                                              |
| --------- | ------------------------------------------------------------------------------------------- | ------------------------------------------------------------------- |
| `running` | not `completed`; commit status `pending`                                                    | every status not named below, also `manual` without `allow_failure` |
| `passed`  | `success`, `neutral`                                                                        | `success`                                                           |
| `skipped` | `skipped`                                                                                   | `skipped`; `failed`, `canceled` or `manual` with `allow_failure`    |
| `failed`  | every other conclusion, also `cancelled` and unknown ones; commit status `failure`, `error` | `failed`, `canceled`, `canceling`                                   |

Workflow runs and pipelines count next to their jobs, because a job that waits for another one may not exist yet and a run can fail without any job. A run gets an entry of its own when it is running or failed and none of its jobs is, or when it has no jobs. So a pipeline whose next job does not exist yet is `running`, never `passed`.

### State of the result

| State     | Rule                                                                                                                                                                                      |
| --------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `passed`  | every check of the head commit finished, at least one passed and none failed; or two answers at least 90 seconds apart showed only skipped entries                                        |
| `failed`  | at least one check of the head commit failed, even while others still run                                                                                                                 |
| `running` | checks exist, none failed, not all finished; or only skipped entries or no checks were seen so far, which one answer does not prove                                                       |
| `none`    | the platform answered without error, twice and at least 90 seconds apart, that the head commit has no checks                                                                              |
| `error`   | the remote cannot be read or used, the host is unknown, the CLI is missing or every poll failed; or a login error, which ends the wait at once and keeps the jobs of the last good answer |
| `blocked` | the branch does not exist or is not pushed                                                                                                                                                |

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

`jobs` lists every check of the head commit with its `state`; only failed ones carry `rerunId` (the run id on GitHub, the job id on GitLab), `reason`, `log`, `cause` and `p`. A check that is no job of the platform has no `rerunId` and no log. `url` is the pull or merge request of the branch when there is one. `detail` names failed polls and what could not be read.

Whether a failure is worth a rerun stays with the caller. taskflow reruns when every failed job is `flaky-infra` at 0.7 or more and no rerun was tried.

## Failures

| Case                                                                                 | Result                                                        |
| ------------------------------------------------------------------------------------ | ------------------------------------------------------------- |
| Invalid JSON, a missing `branch`, a value out of range, an unknown field             | exit 2, a message on stderr, nothing on stdout                |
| Not a git checkout, no git                                                           | exit 1                                                        |
| The command is interrupted (`SIGINT`, `SIGTERM`, `SIGHUP`; not one ignored at start) | exit 1, nothing on stdout                                     |
| Everything else                                                                      | exit 0; the caller reads `status`                             |
| A poll fails and a later one works                                                   | the failed poll is counted in `detail` only                   |
| The request, a log or a cause cannot be read                                         | the field is left out and `detail` says why; the status stays |

## Limits

- `passed` can come too early: a fast check may finish before a slower system registered its own. The caller's own merge check still applies.
- Directly after a rerun the platform may still show the old failure. Call again after the rerun has started.
- The checks of a pull request from a fork run in the target repository, so the result can be `none`; its `detail` names the repository that was read.
- SSH host aliases are not resolved, and GitLab merged-results pipelines are not seen, because they run on another commit.
- Only GitHub and GitLab.

## Security

- The command never reruns, cancels or changes anything on the platform, and writes no file.
- It uses the login of the session's `gh` or `glab`. No token passes through it.
- The URL of the remote is never printed, also when the branch names a URL instead of a remote, because it can hold a password. A detail quotes a remote only when it is a plain name, and never quotes a message of git about a remote.
- With `classify`, the job name and the log excerpt go to the decision backend: `decide.url`, local by default. A CI log can contain what a job printed, so a remote `decide.url` receives it after the egress check; `classify: false` keeps the logs on the machine. The excerpt is not written to any journal.
- A log can hold text that steers a model and terminal escape sequences. `cause` changes nothing by itself, and the output encodes the escape character; who decodes a log and prints it to a terminal has to treat it as untrusted.
- A branch name starts with no dash and is passed to git as one argument; it never reaches a shell, `gh` or `glab`.

## Configuration

No new key. The programs come from the session's `PATH`, as for the other session commands; the question goes through the socket `aidevassist cli` uses (`AIDEVASSIST_SOCKET` selects another one).

## Tests

Unit tests in `internal/flow` run against stub `gh` and `glab` programs that print recorded answers, and a remote that is a local repository behind a stub ssh:

- each state of the tables, with the rules for `none` and for only skipped entries on both sides of their two conditions;
- runs of an older commit are ignored; every page of an answer counts;
- a branch that is not pushed; a remote that is a URL; a CLI that is missing, not logged in, or fails once and then works;
- the log cut by lines and by bytes; an older `gh`;
- `classify` with a backend that answers and one that fails;
- the wait ends at `wait_ms`, and at once on a final state.

Live test: on a pull request of this repository, once while CI runs, once after it passed and once on a branch with a failing test.

## Decisions

| #   | Question                                                       | Decision                                                                                                                                                                                                                        |
| --- | -------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 1   | Whether the decision model tells a flaky job from a broken one | Not measured. `classify` stays on by default, `cause` is advisory and changes neither the status nor anything on the platform. Collecting failed jobs with their real outcome is an open item in the [handover](../handover.md) |
| 2   | A required check that never starts looks like `none`           | Branch protection is not read; the `detail` of `none` says so                                                                                                                                                                   |
| 3   | Hosts other than GitHub and GitLab                             | Not supported. A self-hosted installation of the two works with `platform`; without it an unknown host is `error`                                                                                                               |
| 4   | One long wait in the background instead of several calls       | The command waits in the foreground, at most 570 s, and never puts itself in the background; the caller calls again on `running`. See decision 4 of [verify](verify.md)                                                         |
| 5   | Which commands of the CLIs                                     | `gh api` and `glab api` instead of `gh pr checks`, `gh run` and `glab ci`: `gh pr checks` names no commit and needs a pull request, `gh run` misses checks of other systems                                                     |
| 6   | Which repository, with several remotes                         | That of the branch's remote, passed explicitly                                                                                                                                                                                  |
| 7   | A run that goes on while all of its jobs are finished          | Runs and pipelines count next to their jobs                                                                                                                                                                                     |
| 8   | Unclear conclusions                                            | `neutral` is `passed`; cancelled and unknown ones are `failed`; a failed GitLab job that may fail is `skipped`                                                                                                                  |
| 9   | Meaning of `p`                                                 | The probability of the chosen option, as in [size](size.md). Without it the job gets neither `cause` nor `p`. Jobs without a log are not asked                                                                                  |
| 10  | Login error                                                    | Ends the wait at once, also after a good answer, whose jobs are kept; request, logs and causes are then not read. Other failures are tried again until `wait_ms`                                                                |
| 11  | `git ls-remote` fails                                          | `error`, not `blocked`: whether the branch is pushed is unknown                                                                                                                                                                 |
| 12  | Not a git checkout                                             | Exit 1, although `verify` answers `blocked`                                                                                                                                                                                     |
| 13  | Size of a log                                                  | 16 000 bytes per job                                                                                                                                                                                                            |
| 14  | Limit of the whole call                                        | 595 s, so that the longest wait fits into the ten minutes of the Bash tool                                                                                                                                                      |
| 15  | Another daemon socket                                          | `AIDEVASSIST_SOCKET`, no flag                                                                                                                                                                                                   |
| 16  | Escape sequences and timestamps in logs                        | Kept; the output is JSON, which encodes the escape character                                                                                                                                                                    |
| 17  | An older `gh` without `--allow-escape-sequences`               | One repetition without the flag, no minimum version                                                                                                                                                                             |
| 18  | A URL in `branch.<b>.remote`                                   | Used as the URL; details then say "the remote of the branch"                                                                                                                                                                    |
| 19  | A repository path with a segment `.` or `..`                   | Refused: it would address another API path                                                                                                                                                                                      |
| 20  | An answer with only skipped entries                            | `running` until a second one at least 90 seconds later proves `passed`: a repository can register skipped entries before its real jobs                                                                                          |
