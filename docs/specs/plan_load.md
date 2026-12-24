# Spec: session command `plan_load`

As of: 2026-12-23 · Status: implemented (`services/aidevassist/internal/flow`) · Kind: session command (`aidevassist flow plan_load`) · Context: [build-task-tools.md](../build-task-tools.md)

Reads an implementation plan, checks its structure and returns its tasks, waves and toolchain. No model takes part.

## What it replaces

In taskflow 4.0.3 (`build-task-implement`, `build-task-plan`):

| Today                                                                                                                            | With `plan_load`                         |
| -------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------- |
| An agent on Haiku reads the plan and copies `## Global Constraints` and the task block through a schema; the script retries once | the command parses the file              |
| The script counts on the agent running `grep -c '^### Task '` to catch a block that was copied wrong                             | the command compares block and headings  |
| The script computes the waves                                                                                                    | the command returns them                 |
| The gate agent reads `## Verification toolchain` out of the plan on every run                                                    | [`verify`](verify.md) uses the same code |
| The plan checker (an agent on the planner's model) checks the task block and the toolchain lines among its six checks            | the command reports those as findings    |

The plan checker stays for what needs judgment: coverage of the spec, consistency, conflicts, tests per task.

## Call

```bash
echo '{"plan":"/abs/path/plan-x.md"}' | aidevassist flow plan_load
```

| Field  | Type   | Required | Meaning                                                   |
| ------ | ------ | -------- | --------------------------------------------------------- |
| `plan` | string | yes      | absolute path of the plan file, which holds at most 4 MiB |

Unknown fields are refused.

The file may lie anywhere the session can read, because the command runs as the session: the skill `build` reads the plan from the session scratchpad, outside the repository, and with `build.docs_dir` a copy of it may lie in the repository.

## Plan format

The format is the one taskflow's planner writes. The command reads four parts and ignores the rest.

| Part                        | Rule                                                                                                                                                                                                                                               |
| --------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `## Global Constraints`     | the text below the heading up to the next `##` heading, verbatim                                                                                                                                                                                   |
| `## Verification toolchain` | five bullet lines `Setup`, `Test`, `Lint`, `Format check`, `Coverage`. A line is `none` or holds its command in backticks; only `Setup` may hold several, in order. Text outside the backticks is a note. The lines end at the first `###` heading |
| `### Task <n>: <title>`     | one heading per task                                                                                                                                                                                                                               |
| `## Machine-readable tasks` | the first fenced `json` block below the heading: an array of `{id, title, files, consumes, produces, complexity}`                                                                                                                                  |

Headings inside fenced code blocks do not count.

## Output

One JSON object on stdout.

```json
{
  "status": "ok",
  "plan": "/abs/path/plan-x.md",
  "sha256": "…",
  "bytes": 18342,
  "constraints": "…",
  "toolchain": {
    "setup": ["pnpm install --frozen-lockfile"],
    "test": "pnpm -r test",
    "lint": "pnpm lint",
    "format": "dprint check --allow-no-files <files>",
    "coverage": null
  },
  "tasks": [{ "id": 1, "title": "…", "files": ["a.go"], "consumes": [], "produces": ["A"], "complexity": "standard", "wave": 1 }],
  "waves": [[1, 2], [3]],
  "findings": []
}
```

| Field       | Meaning                                                                                                                 |
| ----------- | ----------------------------------------------------------------------------------------------------------------------- |
| `status`    | `ok`, or `invalid` when a finding is `blocking`. An invalid plan still carries everything that could be read, see below |
| `sha256`    | of the file as read, so that a caller notices when the plan changed between two steps                                   |
| `toolchain` | a line that says `none` is `null` (`setup`: an empty list)                                                              |
| `tasks`     | as in the block, sorted by id, each with its `wave`; `files` keep their notes such as `(lines 10-20)`                   |
| `waves`     | task ids per wave, in order                                                                                             |
| `findings`  | `{severity, check, detail, line?}`, `severity` is `blocking` or `minor`                                                 |

What an invalid plan carries: `tasks` holds every task with a usable id; a field that could not be read is `""` or `[]`, and an unknown `complexity` is kept as written. Tasks without a usable id and repetitions of an id are left out. `waves` covers the tasks in `tasks` and is for information only, so read `status` first.

## Checks

| Check           | Finding                                                                                                                                                                                                             | Severity   |
| --------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------- |
| `constraints`   | the section is missing                                                                                                                                                                                              | `blocking` |
| `toolchain`     | the section or one of its five lines is missing, a line is neither `none` nor has a command, a line occurs twice (the first counts), or a line other than `Setup` has more than one command (the first is returned) | `blocking` |
| `format_files`  | the format command has no `<files>` placeholder (it would run on the whole repository)                                                                                                                              | `minor`    |
| `tasks_block`   | the heading or the block is missing, the block is no JSON array, or it is empty                                                                                                                                     | `blocking` |
| `task_fields`   | a task lacks a field, has a wrong type, or a `complexity` other than `trivial`, `standard`, `complex`                                                                                                               | `blocking` |
| `task_ids`      | an id is no whole number from 1 to 2^53, or occurs twice                                                                                                                                                            | `blocking` |
| `task_headings` | the ids of the block differ from the numbers of the `### Task` headings, a number occurs twice, or a line that starts with `### Task` and a space is not of the form `### Task <n>: <title>`                        | `blocking` |
| `serialized`    | a task has no files, or consumes a name no earlier task produces; it then waits for all earlier tasks                                                                                                               | `minor`    |
| `placeholder`   | a line contains `TBD`, `TODO` or `similar to Task` outside a code block                                                                                                                                             | `minor`    |

`placeholder` is `minor` because a plan may be about such a text; the plan checker decides.

## Waves

The algorithm is the one of the implement script, so that both give the same waves for the same plan:

1. Sort the tasks by id.
2. A task depends on an earlier task when both name the same file (a trailing note in parentheses such as `(lines 10-20)` is dropped first) or when it consumes a name the earlier task produces.
3. A task without files, or with a consumed name that no earlier task produces, depends on every earlier task.
4. The wave of a task is one more than the highest wave of the tasks it depends on; a task without dependencies is in wave 1.

A task never depends on a later one.

## Failures

| Case                                                                                                              | Result                                                     |
| ----------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------- |
| Invalid JSON on stdin, more than 1 MiB of it, data after the object, a missing or relative path, an unknown field | exit 2, a message on stderr, nothing on stdout             |
| The file is missing, unreadable, not a regular file, too large or no valid UTF-8                                  | exit 1, a message on stderr, nothing on stdout             |
| The plan has blocking findings                                                                                    | exit 0 with `status: "invalid"`: the caller reads `status` |

## Security

The command reads one file and writes nothing. It runs no command of the plan. The plan is input from a model: nothing in it is trusted, and the toolchain it returns is run only by `verify`, see there.

## Tests

Unit tests come first, in `internal/flow`:

- one valid plan and one plan per check of the table above, each as a fixture file;
- the wave algorithm as a table test: independent tasks, a file both tasks name, consume and produce, a task without files, a consumed name nobody produces, a file with a line note;
- headings and task blocks inside fenced code are ignored;
- the same input gives the same bytes on stdout.

The command gets a test in `cmd/aidevassist` for its exit codes. Live test: run it on the plan of a real `build-task` run and compare tasks and waves with what the implement script logged.

## Open questions

| #   | Question                                                                                                                                                                                          |
| --- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 1   | The plan format belongs to taskflow. A change there breaks this parser without an error in this repository. A fixture taken from taskflow's planner prompt, checked in CI of both, would catch it |
| 2   | Should the model per task (today: Haiku, or Opus for `complex`) come from here? Left with the caller: it is a policy of the pipeline, not a property of the plan                                  |
