# Spec: daemon tool `size`

As of: 2026-12-23 · Status: implemented (`services/aidevassist/internal/delegate`) · Kind: daemon tool (`POST /v1/delegate/size`, MCP tool `size`, `aidevassist cli size`) · Context: [build-task-tools.md](../build-task-tools.md)

Says how large a task is, as one closed question to the decision backend. Pipelines use the answer to pick models and review depth.

## What it replaces

In taskflow 4.0.3:

| Today                                                                                                                                       | With `size`                                                           |
| ------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------- |
| `mcp__taskflow__size-task` asks jev-api's `request` tool (a plugin dependency) and, when that is unsure or missing, makes a plain Opus call | one tool, one decision backend                                        |
| The design script dispatches an agent on Haiku whose only job is to call that tool                                                          | the agent calls `size`, or the skill does before it starts the script |
| `review-task` sizes a branch the same way from its commit subjects and diff statistics                                                      | the same tool                                                         |
| The planner rates each plan task as `trivial`, `standard` or `complex` with a jev-api question it has to load and call itself               | `scale: "step"`                                                       |

Both questions already work through the daemon: `/v1/decide` takes a `choice` question. `size` adds the fixed wording, the limits and an MCP tool, so that every caller asks the same question.

## Input

```bash
echo '{"task":"Add a --json flag to the status command"}' | aidevassist cli size
```

| Field        | Type     | Required | Meaning                                                                                                                                                              |
| ------------ | -------- | -------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `task`       | string   | yes      | the task in the words of the user, or the title, files and interfaces of a plan task; must not be blank                                                              |
| `subsystems` | string[] | no       | parts the task touches, one line each (`<name> — <focus>`); at most 8 entries of at most 300 bytes, not blank, no line break or other control character except a tab |
| `scale`      | string   | no       | `task` (default) or `step`                                                                                                                                           |

The body follows the rules of the other delegate tools: `{scope, input}`, at most 1 MiB, unknown fields refused.

## Question

One `choice` question. The state is the task, followed by a line `Subsystems:` and the entries when there are any. Of a state above 8000 bytes the first 4800 and the last 3200 bytes are kept, with a line `[... <n> bytes cut ...]` between them that comes on top, and the output says `truncated`. The subsystem lines always fit into the kept end, so only the task loses text. With an active egress check the whole state is scanned for secrets before it is cut, and a finding blocks the call: the check of the question itself sees only the cut state, and a secret that reaches across a cut could pass it in part. The reason for the cut: the local decision model needs 2 s for 8 kB and 16 s for 30 kB ([llm-endpoints.md](../llm-endpoints.md)).

| Scale  | Instructions                                                                                                                            |
| ------ | --------------------------------------------------------------------------------------------------------------------------------------- |
| `task` | How large is the work? Pick the smallest option that covers the whole task; when it could be two neighbouring options, pick the larger. |
| `step` | How complex is the task? When it could be either of two neighbouring options, pick the larger one.                                      |

| Option     | Description                                                                                                                                                |
| ---------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `S`        | one single edit in one place: a flag, option, label, wording, doc note, config line or tiny fix; no new logic, no new tests                                |
| `M`        | a feature, option or fix with new or changed logic and tests, inside one package or module, one concern, a few files                                       |
| `L`        | a feature, port or refactor with several distinct parts (new module plus callers, tests and docs), a whole package, or changes across two to four packages |
| `XL`       | repository-wide: build, CI, tooling, shared layer, conventions or architecture, affecting most or all packages at once                                     |
| `trivial`  | one small mechanical edit in one place, e.g. rename a constant, change a message or a flag, fix a typo                                                     |
| `standard` | a self-contained change with new or changed logic and its tests, e.g. add an option plus its handling, fix a bug in one module                             |
| `complex`  | cross-cutting or judgment-heavy, e.g. a new module with its callers, a change to an interface used in several places, tricky logic or subtle invariants    |

The wording is taskflow's, with "package" for its "plugin". It is part of the tool, not of the input: a caller cannot change it.

## Output

```json
{ "size": "M", "p": 0.81, "confident": true, "probabilities": { "S": 0.05, "M": 0.81, "L": 0.12, "XL": 0.02 }, "scale": "task", "model": "jev-latest", "truncated": false }
```

| Field           | Meaning                                                                                                                                          |
| --------------- | ------------------------------------------------------------------------------------------------------------------------------------------------ |
| `size`          | the option the backend picked                                                                                                                    |
| `p`             | the probability of that option                                                                                                                   |
| `confident`     | `p` is at least 0.5, the threshold taskflow uses                                                                                                 |
| `probabilities` | of every option of the scale                                                                                                                     |
| `scale`         | the scale that was asked, `task` when the input named none                                                                                       |
| `model`         | the model that answered                                                                                                                          |
| `truncated`     | the state was cut                                                                                                                                |
| `note`          | only when the project file is not trusted, once per session: which of its keys are ignored, see [daemon.md](../daemon.md#project-file-and-trust) |

`confident: false` is an answer, not an error. The tool makes no second call to a stronger model; the caller keeps the size or judges itself. Sizing must never stop a pipeline.

## Behavior

The daemon handles a request like `gate`: the body, an absolute `scope.projectDir`, the decision child check, the project file and repository, a call slot, then the question. It writes nothing: no journal line, no out file.

| Case                                                                                                                                   | Result                           |
| -------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------- |
| Blank `task`, an unknown `scale`, more than 8 subsystems, a subsystem that is blank, too long or has a line break or control character | `bad_request`, no question asked |
| A call from a decision child                                                                                                           | `scope`                          |
| The backend fails, answers with an option that is not offered, or leaves out the probability of an option                              | `upstream`; no size is made up   |

The MCP tool has `readOnlyHint` and is not idempotent, like `gate`.

## What leaves the machine

The task text and the subsystem lines go to the decision backend: `decide.url`, local by default, Claude with `decide.backend = "claude_p"`, or the provider of `decide.opencode_run.model` with `decide.backend` or `decide.fallback = "opencode_run"`. Nothing else is read; the tool does not look at the repository.

## Configuration

No new key. The threshold of 0.5 and the limit of 8000 bytes are constants until someone needs another value; a key for either would be `strict`.

## Checked with the released binary

On 2026-12-23, release `v0.2.0`, a daemon in the foreground and the local decision endpoint, both questions were asked through `aidevassist cli decide` with the wording above:

| Scale  | Task (shortened)                                             | Answer     | `p`  | Time  |
| ------ | ------------------------------------------------------------ | ---------- | ---- | ----- |
| `task` | add a path to `.gitignore`                                   | `S`        | 0.90 | 0.4 s |
| `task` | fix a typo in the README                                     | `S`        | 0.98 | 0.2 s |
| `task` | three delegate tools refuse invalid inputs, with tests       | `M`        | 0.39 | 0.2 s |
| `task` | a new tool with two levels, limits, a hook and documentation | `L`        | 0.48 | 0.2 s |
| `task` | install every release on fresh machines in CI                | `XL`       | 0.78 | 0.2 s |
| `step` | rename a constant in one file                                | `trivial`  | 0.96 | 0.2 s |
| `step` | a gate of five checks used by another package                | `standard` | 0.55 | 0.2 s |

- The existing path carries the question without a change to the decision client.
- The picked sizes are plausible. Two of the five `task` answers are below 0.5, so `confident: false` will be common and callers need a rule for it.
- Seven samples say nothing about accuracy.

## Tests

Unit tests come first, in `internal/delegate`: the input limits, the state with and without subsystems, the cut of a long state, the options per scale, `confident` on both sides of 0.5, an answer with an option that was not offered. Then the handler in `internal/daemon` (the order of the checks, the error codes, the egress check, the trust note), the tool list of `internal/front`, and `aidevassist cli size` against the stub `claude` of `cli_delegate_test.go`.

Live test: a daemon in the foreground, `aidevassist cli size` and one MCP session against the real endpoint.

## Decisions

| #   | Question                                             | Decision                                                                                                                                                                                                          |
| --- | ---------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 1   | No labelled data                                     | The wording stays as specified. The comparison with `mcp__taskflow__size-task` on the 14 task texts of the explore training set is a follow-up in the [handover list](../handover.md) and does not block the tool |
| 2   | What a caller does with `confident: false`           | The tool returns the answer and asks nothing more. The caller keeps the size or judges itself; `probabilities` holds what it needs to take the larger of the two most likely sizes                                |
| 3   | The threshold 0.5 with `decide.backend = "claude_p"` | The same threshold for both backends. The probabilities of `claude_p` are normalized, not measured, so `confident` says less there; there is no separate value                                                    |
| 4   | Review depth by size                                 | Stays with the caller; the tool returns no depth                                                                                                                                                                  |
