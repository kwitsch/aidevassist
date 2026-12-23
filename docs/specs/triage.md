# Draft spec: tool `triage`

As of: 2026-12-23 · Status: draft, not implemented; build only after the measurement below · Kind: daemon tool (`POST /v1/delegate/triage`, MCP tool `triage`, `aidevassist cli triage`) · Context: [build-task-tools.md](../build-task-tools.md)

Sorts the findings of several code reviews of one branch: which lie in the changes, which describe the same defect, how severe each is. It does not decide whether a finding is true.

## What it replaces

In taskflow 4.0.3 the review jobs (code review, and when available ponytail, chisle and CodeRabbit) return raw findings `{file, line, title, detail, fix}`. One agent on Opus, the organize job, then does five things:

| Step of the organize job                                                | Kind     | With `triage`               |
| ----------------------------------------------------------------------- | -------- | --------------------------- |
| report whether the tree is clean, the branch, `HEAD` and the branch tip | hands    | part of the answer          |
| merge findings on the same defect                                       | question | groups                      |
| dismiss a finding outside the changes of the branch                     | hands    | `where` per group           |
| rate the severity                                                       | question | `severity` per group        |
| verify each finding against the code                                    | judgment | stays with the organize job |

The organize job then starts from groups that are already sorted and marked, and spends its turns on verification. A finding outside the changes needs no verification at all.

## Input

```bash
echo '{"base":"origin/main","findings":[{"source":"code-review","file":"a.go","line":12,"title":"…","detail":"…"}]}' | aidevassist cli triage
```

| Field               | Type    | Required | Meaning                                                                    |
| ------------------- | ------- | -------- | -------------------------------------------------------------------------- |
| `root`              | string  | no       | the checkout, with the rules of `explore`'s `root`; default: the session's |
| `base`              | string  | yes      | base ref; the changes are `git diff <base>...HEAD`                         |
| `findings`          | array   | yes      | 1 to 200 findings                                                          |
| `findings[].source` | string  | yes      | the job that reported it, at most 64 bytes                                 |
| `findings[].file`   | string  | yes      | path relative to the root                                                  |
| `findings[].line`   | integer | no       | 1-based; `0` or missing means the finding names no line                    |
| `findings[].title`  | string  | yes      | at most 300 bytes, one line                                                |
| `findings[].detail` | string  | no       | at most 4000 bytes                                                         |

The body follows the rules of the other delegate tools: `{scope, input}`, at most 1 MiB, unknown fields refused. `fix` texts are not sent; the caller keeps them and matches by index.

## Procedure

1. **Git state.** `git status --porcelain`, `git branch --show-current`, `git rev-parse HEAD`, read-only, with `explore.bin.git` in the root. `base` must name a commit; a value that starts with a dash is refused.
2. **Changes.** `git diff -U0 <base>...HEAD` gives the changed line ranges per file.
3. **Where.** Per finding: `hunk` (its line is in a changed range), `near` (within 3 lines of one), `file` (the file changed, the line is elsewhere or missing), `outside` (the file did not change, or the path leaves the root).
4. **Groups.** Two findings are candidates for the same defect when they name the same file and their lines are at most 3 apart, or both name no line. For each candidate pair the decision backend gets one yes/no question, all pairs of a call in one request: "Do both findings describe the same defect?", with both titles and details as the state. At or above `gates.accept` the two are one group. At most 64 pairs are asked; further candidates stay apart and `gaps` says so.
5. **Severity.** One score question per group, all in one request like `rank`: the levels are `trivial` (style or naming), `minor` (a small defect or a maintainability problem), `major` (a real bug or a broken contract), `critical` (breaks behaviour, security or data). The severity is the level at the rounded expected score.
6. **Order.** Groups are sorted by severity, highest first, then by the input order of their first finding, and numbered `G1`, `G2`, …

A group takes the file, line and title of its first finding and the highest `where` of its members (`hunk` before `near` before `file` before `outside`).

## Output

```json
{
  "git": { "clean": true, "branch": "feature/x", "head": "…" },
  "groups": [
    { "id": "G1", "members": [0, 3], "sources": ["code-review", "coderabbit"], "file": "a.go", "line": 12, "title": "…", "where": "hunk", "severity": "major", "score": 2.2, "confidence": 0.71 }
  ],
  "counts": { "findings": 5, "groups": 4, "outside": 1 },
  "gaps": [],
  "model": "jev-latest"
}
```

`members` are indexes into the input. Nothing is dropped: a group that is `outside` is still listed, and the caller dismisses it.

## Behavior

The daemon handles a request like `rank`: the body, an absolute `scope.projectDir`, the decision child check, the project file and repository, the root, a call slot, then the questions. It writes nothing.

| Case                                                                 | Result                                                          |
| -------------------------------------------------------------------- | --------------------------------------------------------------- |
| No findings, more than 200, a field outside its limits, a bad `base` | `bad_request`, no question asked                                |
| A root outside the session's scope                                   | `scope`                                                         |
| The backend fails on the pair questions                              | no finding is merged; `gaps` names the reason; the call goes on |
| The backend fails on the severity questions                          | groups carry no `severity`; `gaps` names the reason             |
| `git` fails                                                          | `internal`                                                      |

A backend failure is no error of the call, because `where` and the git state are still worth having: the caller rates severity itself, as it does today.

## What leaves the machine

Titles and details of the findings go to the decision backend: `decide.url`, local by default, or Claude with `decide.backend = "claude_p"`. They can quote code of the repository. As for `gate`, a remote `decide.url` receives them without an egress check. File content is never read or sent; of the diff only line numbers are used.

## Configuration

No new key. `gates.accept` decides a pair; the distance of 3 lines and the limits are constants.

## Measure before building

Whether a small local model groups and rates findings well enough is not known, and a wrong merge hides a finding. Before any code:

1. Record the input and the answer of the organize job in a number of real review runs (raw findings, its groups, its severities, its dismissals).
2. Replay the pair and severity questions through `aidevassist cli decide` on those inputs.
3. Count: pairs the organize job merged and the questions did not, and the other way round; severities that differ by more than one level; findings the organize job dismissed as outside the changes against `where`.

Build `triage` only when no pair is merged that the organize job kept apart. If only `where` holds up, the tool shrinks to steps 1 to 3, which need no model.

## Tests

Unit tests come first: the line ranges of a diff (added, changed, deleted lines, a renamed file, a new file), `where` on both sides of each limit, candidate pairs, the cap of 64 pairs, the order of the groups, both backend failures. Then the handler in `internal/api`, the tool list of `internal/front` and `aidevassist cli triage` against the stub `claude`.

Live test: a branch of this repository with a handful of findings written by hand, two of them on the same defect and one outside the changes, through the CLI and one MCP session against the real endpoint.

## Open questions

| #   | Question                                                                                                                                    |
| --- | ------------------------------------------------------------------------------------------------------------------------------------------- |
| 1   | The measurement above needs the organize job's inputs, which taskflow does not keep. They have to be recorded there first                   |
| 2   | Two findings on the same defect in different files (a caller and its callee) are never candidates. The organize job can still merge them    |
| 3   | A state with two details of 4000 bytes each takes the local model about two seconds; 64 pairs in one request may exceed `decide.timeout_ms` |
| 4   | Should the spec check of a finding ("would this fix contradict the spec?") be asked here too? No: it needs the whole spec as state          |
