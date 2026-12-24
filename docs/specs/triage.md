# Spec: daemon tool `triage`

As of: 2026-12-24 · Status: implemented without the model parts (`services/aidevassist/internal/daemon`, `internal/projcfg`) · Kind: daemon tool (`POST /v1/delegate/triage`, MCP tool `triage`, `aidevassist cli triage`) · Context: [build-task-tools.md](../build-task-tools.md)

Says where the findings of code reviews of one branch lie against its changes, and gives the state of the checkout. It only reads git and asks no model. It does not decide whether a finding is true, and it merges, rates and drops nothing.

## What it replaces

In taskflow 4.0.3 the review jobs (code review, and when available ponytail, chisle and CodeRabbit) return raw findings `{file, line, title, detail, fix}`. One agent on Opus, the organize job, then does five things:

| Step of the organize job                                                | Kind     | With `triage`                                          |
| ----------------------------------------------------------------------- | -------- | ------------------------------------------------------ |
| report whether the tree is clean, the branch, `HEAD` and the branch tip | hands    | `git` in the answer                                    |
| merge findings on the same defect                                       | question | stays with the organize job, see [Decision](#decision) |
| dismiss a finding outside the changes of the branch                     | hands    | `where` per finding; the caller dismisses              |
| rate the severity                                                       | question | stays with the organize job, see [Decision](#decision) |
| verify each finding against the code                                    | judgment | stays with the organize job                            |

## Input

```bash
echo '{"base":"origin/main","findings":[{"source":"code-review","file":"a.go","line":12,"title":"…","detail":"…"}]}' | aidevassist cli triage
```

| Field               | Type    | Required | Meaning                                                                                              |
| ------------------- | ------- | -------- | ---------------------------------------------------------------------------------------------------- |
| `root`              | string  | no       | the checkout, with the rules of `explore`'s `root`; default: the session's                           |
| `base`              | string  | yes      | a branch, tag or commit of at most 256 bytes; no option, range or path syntax                        |
| `findings`          | array   | yes      | 1 to 200 findings                                                                                    |
| `findings[].source` | string  | yes      | the job that reported it, not blank, at most 64 bytes                                                |
| `findings[].file`   | string  | yes      | path relative to the root, not blank, at most 4096 bytes; an absolute path inside the root works too |
| `findings[].line`   | integer | no       | line at `HEAD`, counted from 1; `0` or missing means the finding names no line                       |
| `findings[].title`  | string  | yes      | not blank, at most 300 bytes, one line                                                               |
| `findings[].detail` | string  | no       | at most 4000 bytes                                                                                   |

The body follows the rules of the other delegate tools: `{scope, input}`, at most 1 MiB, unknown fields refused. `fix` is not accepted: the endpoint and the MCP tool refuse it, and the CLI leaves unknown fields out before it sends the input, as for every tool. The caller keeps the fixes and matches by index.

`source`, `title` and `detail` are checked and have no effect on the answer. They are neither returned nor logged nor stored.

## Procedure

1. **Changes.** What the commits of `HEAD` changed since its merge base with `base`, like `git diff -U0 <base>...HEAD`. Uncommitted and untracked changes do not count. All commands use the same commit id, also when `HEAD` moves during the call.
2. **Git state.** `clean` is true when `git status` lists nothing. An untracked file and a submodule with another commit or uncommitted content make it false, whatever the git configuration says about showing them; ignored files do not. So `clean` can differ from what the user's own `git status` shows. The index is not refreshed.
3. **Where.** Per finding:

| `where`   | Meaning                                                |
| --------- | ------------------------------------------------------ |
| `hunk`    | the line is in a changed range                         |
| `near`    | the line is at most 3 lines away from a changed range  |
| `file`    | the file changed, and the line is elsewhere or missing |
| `outside` | the file did not change, or the path leaves the root   |

- Where lines were only removed, no line at `HEAD` was changed: the lines next to the removed ones are `near`, never `hunk`.
- A path that changed without lines at `HEAD` is `file`: a deleted, binary or empty file, a mode change, a submodule and both names of a pure rename. Of a file that was moved and edited, only the edited lines are ranges.
- A path below a changed submodule is `file`, whether or not the new commit changed it: the diff of the branch names only the submodule.
- An absolute path inside the root is made relative; one outside the root is `outside`. The symbolic links in the directory of an absolute path are resolved first, as those of the root are, so a checkout named through a link is found; the last element stays as it is, and directories that no longer exist are taken by name.
- Paths are compared by name and no file is opened. A path relative to a directory other than the root therefore gives `outside` although the file may have changed.
- Lines count at `HEAD`. With `clean: false` a reviewer may have counted lines of the working tree; the tool corrects nothing.

## Output

```json
{ "git": { "clean": true, "branch": "feature/x", "head": "<commit id>" }, "findings": [{ "index": 0, "where": "hunk" }, { "index": 1, "where": "outside" }] }
```

| Field              | Meaning                                                                                                                                          |
| ------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------ |
| `git.clean`        | no uncommitted and no untracked files                                                                                                            |
| `git.branch`       | the checked-out branch, empty on a detached `HEAD`                                                                                               |
| `git.head`         | the commit the answer is about                                                                                                                   |
| `findings`         | every finding of the input, in its order                                                                                                         |
| `findings[].index` | its index in the input                                                                                                                           |
| `findings[].where` | `hunk`, `near`, `file` or `outside`                                                                                                              |
| `note`             | only when the project file is not trusted, once per session: which of its keys are ignored, see [daemon.md](../daemon.md#project-file-and-trust) |

## Behavior

The daemon handles a request in this order: the body, an absolute `scope.projectDir`, the decision child check, the project file and repository, a call slot, the root and its project file, the input, then git. It writes nothing: no journal line, no audit line, no out file.

| Case                                                                                 | Result                                      |
| ------------------------------------------------------------------------------------ | ------------------------------------------- |
| Broken body, unknown field, more than 1 MiB                                          | `bad_request`                               |
| `scope.projectDir` not absolute or not in a repository                               | `bad_request`                               |
| A call from a decision child                                                         | `scope`                                     |
| Rejected project file, of the session's tree or of `root`                            | `config`                                    |
| `root` relative, missing or not a top level                                          | `bad_request`                               |
| `root` outside the session's scope                                                   | `scope`                                     |
| No findings, more than 200, a field outside its limits, a `base` with other syntax   | `bad_request`, before git reads the changes |
| `base` names no commit or has no common history with `HEAD`, or `HEAD` has no commit | `bad_request` with the base                 |
| `git` cannot run, fails or exceeds its time limit                                    | `internal`                                  |

There is no partial answer: a failed git command never turns into `outside`.

The MCP tool has `readOnlyHint` and `idempotentHint`, like `explore`: the same tree and input give the same answer. Like `explore` it also accepts a root below the client's roots.

## What leaves the machine

Nothing. The only child processes are `git`. File content is not returned, and of the diff only line numbers are used.

## Configuration

No new key. `explore.bin.git` names the git binary. The distance of 3 lines and the limits are constants.

## Measurement

The draft of this tool also merged duplicates and rated severity with the decision model, and asked for a measurement first. It was made on 2026-12-24 on four real review runs with 36 raw findings of the code review job. The organize job returned 34 findings: it merged 3 findings of one file into 1 and dismissed 1 as a false positive after reading a CLI's source, none as outside the changes.

**Pairs.** The question "Do both findings describe the same defect?" at the threshold `gates.accept` 0.85, on all 88 pairs of findings in the same file:

| Pairs                          | Number | Answers                                                                         |
| ------------------------------ | ------ | ------------------------------------------------------------------------------- |
| merged by the organize job     | 3      | p 0.52, 0.68 and 0.73: the question merged none of them                         |
| kept apart by the organize job | 85     | 13 with p above 0.5, one of them p 0.89: two different defects, 465 lines apart |

Under the candidate rule of the draft (lines at most 3 apart) 3 pairs are asked and none is merged wrongly.

**Severity.** One score question over trivial, minor, major and critical on the 34 findings:

| Compared with the organize job | Findings |
| ------------------------------ | -------- |
| same level                     | 16       |
| one level apart                | 18       |
| further apart                  | 0        |

The question said major for 31 of 34; the organize job said major for 17, minor for 16 and critical for 1.

**Where.** No finding was dismissed as outside the changes, so `where` had nothing to show in these runs.

**Time.** 122 questions took 129 s.

## Decision

The model parts are not built, because they reproduced none of the merges and almost none of the severity distinctions of the organize job on this small sample; grouping and severity stay with the organize job. A later attempt starts from these numbers with a larger sample.

`where` and the git state are built: they need no model and cost a few git commands.

## Tests

In `internal/projcfg`: committed changes against staged, unstaged and untracked ones, the merge base, paths without lines, unusual names, bad bases, and the state of the checkout under git configuration that hides files. In `internal/daemon`: `where` on both sides of each limit, the input limits, and calls through a real daemon and repository for all four values, the roots, the error codes and the promise that nothing is asked or written. Then the client, the tool list of `internal/front`, and one call each through `aidevassist cli triage` and an MCP session.

Live test: a daemon in the foreground, `aidevassist cli triage` and one MCP session over stdio on a branch of this repository, with findings written by hand that hit all four values; `git status` and `.git/index` are the same before and after. No endpoint is needed.

## Decisions

| #   | Question                                                                 | Decision                                                                                                                       |
| --- | ------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------ |
| 1   | Do uncommitted changes count?                                            | No, only commits, as in `git diff <base>...HEAD`. `git.clean` says when others exist                                           |
| 2   | A changed path without lines at `HEAD`                                   | `file`. A false `outside` would invite the caller to dismiss a finding                                                         |
| 3   | A line next to a pure removal                                            | `near`: no line at `HEAD` was changed there                                                                                    |
| 4   | Absolute paths                                                           | Made relative to the root; one outside the root is `outside` and no error, so one finding does not fail the call               |
| 5   | What comes back per finding                                              | `index` and `where`. The caller has the input, and counting four values is trivial                                             |
| 6   | A `base` without common history                                          | `bad_request`: the caller can correct it                                                                                       |
| 7   | Findings on the same defect in different files (a caller and its callee) | A known limit of the draft: they were never candidates for a merge. They stay with the organize job like every other duplicate |
