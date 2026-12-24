# `build-task`: which parts can be tools

As of: 2026-12-24 · Status: analysis; `aidevassist flow plan_load`, `aidevassist flow verify`, `aidevassist flow ci`, `aidevassist flow merge` and the daemon tools `size` and `triage` are implemented, `triage` without its model parts · Looked at: taskflow 4.0.3 (`skills/build-task` with the skills, workflow scripts, agents and `bin/` scripts it runs)

`build-task` of the taskflow plugin runs a task through design, spec, plan, implementation, review and ship. This page goes through its steps, says for each who does the work today, and names the steps that a tool of `aidevassist` can take over. Every proposed tool has a spec in [specs/](specs/), and all of them are implemented. The remaining work items are in the open list of [handover.md](handover.md).

## Result

| Tool                          | Kind            | Takes over                                                                                                 | Spec                            |
| ----------------------------- | --------------- | ---------------------------------------------------------------------------------------------------------- | ------------------------------- |
| `plan_load` (implemented)     | session command | the plan loader agent, the wave computation and the structural half of the plan check                      | [plan_load](specs/plan_load.md) |
| `verify` (implemented)        | session command | the verification gate: two or three agent runs on Sonnet that run commands and copy their output           | [verify](specs/verify.md)       |
| `size` (implemented)          | daemon tool     | the size agent, taskflow's `size-task` tool with its jev-api dependency, and the planner's complexity hint | [size](specs/size.md)           |
| `ci` (implemented)            | session command | the CI monitor: up to six agent rounds that sleep, poll and copy logs                                      | [ci](specs/ci.md)               |
| `merge` (implemented)         | session command | the merger agent of every wave with more than one task                                                     | [merge](specs/merge.md)         |
| `triage` (implemented)        | daemon tool     | two hands steps of the organize job: which findings lie in the diff, and the git state                     | [triage](specs/triage.md)       |
| `explore` (already in `main`) | daemon tool     | scout and explorers of the design step, see [explore-training.md](explore-training.md)                     | [explore.md](explore.md)        |

The order of the table is the proposed order of work. `plan_load` comes first because `verify` reads the toolchain through it. `triage` came last, after a measurement that decided against its model parts, see its spec.

What stays with models: writing the design, the spec and the plan, reviewing them, implementing, reviewing code and fixing. That is the work the pipeline exists for.

## How the steps were sorted

A workflow script cannot read a file, run a command or call a tool. Every such step therefore runs as an agent, even when there is nothing to decide. Three kinds of steps came out:

| Kind     | Meaning                                                           | Example                          |
| -------- | ----------------------------------------------------------------- | -------------------------------- |
| hands    | a fixed procedure; the model only runs commands and copies text   | merge approved branches in order |
| question | a small closed question about a text, with a fixed set of answers | is this task S, M, L or XL       |
| judgment | open work that needs a capable model and the repository           | write the plan                   |

"Hands" steps become code. "Question" steps go to the decision backend the daemon already has (`decide.backend`). "Judgment" steps stay.

## Step by step

Models are those the scripts name. "per run" counts dispatches of one `build-task` run without retries.

### Orchestrator (`skills/build-task/SKILL.md`)

| Step                                                      | Today                                                    | Kind     | Proposal                                                                                       |
| --------------------------------------------------------- | -------------------------------------------------------- | -------- | ---------------------------------------------------------------------------------------------- |
| 1 Branch: clean tree, base branch, ignore check, worktree | the session's model, a few git commands, `EnterWorktree` | hands    | none: the session can only move into a worktree with Claude Code's own tool, the rest is small |
| 2.1 Environment probe (`get-environment`)                 | a taskflow tool                                          | hands    | none: it probes other plugins and Claude Code settings                                         |
| Session files, slug, paths                                | the session's model                                      | hands    | none, see [Files of a run](#files-of-a-run)                                                    |
| Decisions (`AskUserQuestion`, headless hand-off)          | the user or the decide plugin                            | –        | none                                                                                           |
| 5 Report                                                  | the session's model                                      | judgment | none                                                                                           |

### Design (`build-task-design`)

| Step               | Today                                          | Kind     | Proposal                                                                                                                              |
| ------------------ | ---------------------------------------------- | -------- | ------------------------------------------------------------------------------------------------------------------------------------- |
| Scout              | 1 agent, Haiku                                 | judgment | `explore` plans its lenses from the task (`explore.plan.mode`), in the repository since #48 to #50                                    |
| Explore            | 1 to 4 agents, Haiku                           | judgment | `explore`; measured: the same score for places with under 1 percent of the Claude tokens ([explore-training.md](explore-training.md)) |
| Scribe             | 1 agent, Haiku, copies the reports into a file | hands    | falls away when the designer calls `explore` itself                                                                                   |
| Size               | 1 agent, Haiku, calls `size-task`              | question | [`size`](specs/size.md)                                                                                                               |
| Designer, reviewer | Sonnet or Opus by size                         | judgment | none                                                                                                                                  |

The reports of the explorers also describe patterns and pitfalls; `explore` returns places. Whether a designer works as well from places alone is not measured (see "Limits" in the training page).

### Spec (`build-task-spec`) and plan (`build-task-plan`)

| Step                       | Today                          | Kind     | Proposal                                                                                                     |
| -------------------------- | ------------------------------ | -------- | ------------------------------------------------------------------------------------------------------------ |
| Spec writer, spec reviewer | Sonnet or Opus by size         | judgment | none                                                                                                         |
| Planner                    | Sonnet or Opus by size         | judgment | none                                                                                                         |
| Complexity of a plan task  | the planner asks jev-api       | question | [`size`](specs/size.md) with `scale: "step"`                                                                 |
| Plan check                 | 1 agent on the planner's model | mixed    | the structural checks (task block, ids, headings, toolchain lines) move to [`plan_load`](specs/plan_load.md) |

### Implement (`build-task-implement`)

| Step                              | Today                               | Kind            | Proposal                                                              |
| --------------------------------- | ----------------------------------- | --------------- | --------------------------------------------------------------------- |
| Load the plan                     | 1 agent, Haiku, copies JSON         | hands           | [`plan_load`](specs/plan_load.md)                                     |
| Waves                             | script code                         | hands           | [`plan_load`](specs/plan_load.md) returns them                        |
| Gate baseline, final, recheck     | 2 to 3 agents, Sonnet               | hands, one rule | [`verify`](specs/verify.md); the test-kind rule stays with a reviewer |
| Implementer, task reviewer, fixer | Haiku, Sonnet or Opus per task      | judgment        | none                                                                  |
| Merge a wave                      | 1 agent, Haiku, per multi-task wave | hands           | [`merge`](specs/merge.md)                                             |
| Gate fixer                        | 1 agent, Sonnet, only when red      | judgment        | none                                                                  |
| Write the result file             | 1 agent, Haiku, copies JSON         | hands           | see [Files of a run](#files-of-a-run)                                 |

### Review (`review-task`, `review-task-stages`)

| Step                                        | Today                        | Kind     | Proposal                                                                                                                      |
| ------------------------------------------- | ---------------------------- | -------- | ----------------------------------------------------------------------------------------------------------------------------- |
| Branch guard, commit, size, level           | the session's model          | hands    | sizing: [`size`](specs/size.md); the rest is a few git commands                                                               |
| Simplify, code review, optional review jobs | Sonnet, Opus, Haiku          | judgment | none                                                                                                                          |
| Organize                                    | 1 agent, Opus                | mixed    | [`triage`](specs/triage.md) gives the git state and says which findings lie in the diff; merging, severity and verifying stay |
| Spec check                                  | Sonnet, 8 findings per job   | judgment | none: it needs the whole spec, which is too much text for the decision model                                                  |
| Fixer, rereview                             | Sonnet, Opus, up to 2 rounds | judgment | none                                                                                                                          |

### Ship (`build-task-ship`)

| Step                              | Today                                       | Kind     | Proposal                                                                |
| --------------------------------- | ------------------------------------------- | -------- | ----------------------------------------------------------------------- |
| Result files check                | 1 agent, Haiku                              | hands    | see [Files of a run](#files-of-a-run)                                   |
| PR text                           | 1 agent, Haiku                              | judgment | none; `draft` cannot do it today because it reads repository files only |
| Push, create or update, mergeable | 1 agent, Haiku, runs `bin/ship-pr.mjs` once | hands    | none: it already is a script, a port to Go would save no model work     |
| CI monitor                        | up to 6 rounds, Haiku, about 5 minutes each | hands    | [`ci`](specs/ci.md)                                                     |
| Cause of a failed job             | the monitor asks jev-api                    | question | [`ci`](specs/ci.md) asks the decision backend                           |
| CI fixer                          | Sonnet, up to 2 rounds                      | judgment | none                                                                    |

## Two kinds of tools

**Daemon tools** work like `gate`, `rank` and `judge`: `POST /v1/delegate/<tool>` with `{scope, input}`, an MCP tool of `aidevassist mcp` and `aidevassist cli <tool>`. They read and answer. `size` and `triage` are of this kind: `size` asks the decision backend, `triage` only reads git.

**Session commands** are subcommands of the binary that a session runs through its Bash tool: `aidevassist flow <name>`. They read one JSON object from stdin and print one JSON object, like `aidevassist cli`. `plan_load`, `verify`, `merge` and `ci` are of this kind. They do not go through the daemon, except for one optional question of `ci` (see below), and are no MCP tools, for four reasons:

| Reason      | Detail                                                                                                                                                                                                                                    |
| ----------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Environment | Tests, `git push` and `gh` need the session's `PATH`, toolchains and credentials. The daemon takes its environment from the systemd unit, never from a session. A session command runs with the environment of the session that calls it. |
| Permission  | A Bash call passes the session's Bash rules and its sandbox. An MCP tool that runs the commands of a repository would run them outside both.                                                                                              |
| Duration    | A test suite or a CI wait takes minutes. Claude Code moves a tool call that runs longer than two minutes to the background ([advise.md](advise.md)); the Bash tool has a timeout of up to ten minutes and background runs.                |
| Worktree    | The daemon never edits a worktree. `merge` creates commits, and `verify` restores files a check modified.                                                                                                                                 |

The session wrapper stays as thin as it is: the code lives in the package `internal/flow`, imported only by `cmd/aidevassist`. Session commands take programs from the session's `PATH` and need no daemon; only `ci` asks the daemon one optional question.

A workflow script still needs an agent to call a tool or run a command. That agent runs one call and returns its JSON, instead of following a procedure of many steps.

## The skill `build`

The plugin has a skill of its own, `/aidevassist:build <task>`, that rebuilds `build-task` with these tools and needs no other plugin. Its texts are in `plugins/aidevassist/assets/skills/build/`, its four roles in `plugins/aidevassist/assets/agents/`.

| Step                                                        | Who does it                                                                              |
| ----------------------------------------------------------- | ---------------------------------------------------------------------------------------- |
| Size of the task, complexity of a plan task                 | `size`, called by the session                                                            |
| Finding code                                                | `explore`, called by the agent that needs the places; `impact` with `base` in the review |
| Reading and checking the plan, waves                        | `flow plan_load`                                                                         |
| Gate before the first task, after the last, before the push | `flow verify`                                                                            |
| Merging a parallel wave                                     | `flow merge`                                                                             |
| Place of the review findings, state of the checkout         | `triage`                                                                                 |
| CI                                                          | `flow ci`                                                                                |
| Design and spec, plan, implementation and fixes, review     | the agents `designer`, `planner`, `implementer` and `reviewer`                           |
| Branch, questions, sorting of findings, push, pull request  | the session, with git and `gh` or `glab`                                                 |

The session is the engine, not a workflow script: a script can run no command and call no tool, so every step in the table that has a tool would again need an agent that only carries text. The Workflow tool may also be missing, and `flow` commands need the environment and the permissions of the session.

The models by size and by complexity are those of taskflow. The split of the branch review into one to four perspectives by size is not: it is new in this skill. The effort levels of taskflow are dropped, because an Agent call sets only the model.

`advise`, `gate`, `rank`, `judge`, `summarize`, `draft` and `run_task` are not used: the agents already give a second opinion and short answers, the decisions of the pipeline need whole documents, `draft` reads repository files only, and `run_task` returns text where an implementer has to test and commit.

## Files of a run

Three agents of a run only copy text into a file or check that a file exists (`explore-scribe`, the result-file scribe, the result-files check), together with taskflow's `check-file` tool. No tool is proposed for them, because they fall away with the tools above:

- `plan_load` and `verify` read the plan themselves, and `verify` writes its own result and evidence files.
- With `explore`, the designer asks for places itself and no exploration file is copied.
- What is left is the implement result (a few kilobytes of JSON for the PR author), which a script can hand over in the prompt.

The files of a run live in two places, with `build.docs_dir` in three. The run directory in the session scratchpad holds design, spec, plan, state and the pull request text; it is gone after the session (the skill `build` uses `<scratchpad>/aidevassist-build/<slug>/`). The out directory `<git common dir>/aidevassist/out/`, where the daemon's out files already are, is the default of the session commands, so that a gate result survives the session. With `build.docs_dir` the third place is `<docs_dir>/<name>/` in the repository: the skill `build` commits copies of `design.md`, `spec.md` and `plan.md` there, and the other files stay where they are.

## Not proposed

| Part                                              | Why not                                                                                                                                                                                      |
| ------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Branch and worktree setup                         | `EnterWorktree` belongs to Claude Code; the checks around it are a few git commands once per run                                                                                             |
| `get-environment`                                 | probes plugins and settings of Claude Code, not this repository's business                                                                                                                   |
| Push and pull request (`bin/ship-pr.mjs`)         | already deterministic; an agent runs it with one command                                                                                                                                     |
| PR text                                           | writing; `draft` could do it once it may read the files of a run                                                                                                                             |
| Spec check of a finding, spec and plan review     | need a document of tens of kilobytes as state; the local decision model needs 16 s for 30 kB ([llm-endpoints.md](llm-endpoints.md)), and a judge cannot confirm what its state does not show |
| Implementing through `run_task`                   | `run_task` returns text; an implementer runs tests and commits                                                                                                                               |
| Starting the background session (`dispatch-task`) | one call of the Claude Code CLI                                                                                                                                                              |

## What this does not show

- No cost was measured. The table counts dispatches from the scripts; what a run really spends on the "hands" agents needs the transcripts of real runs.
- All specs are implemented, but several of their statements about Claude Code (sandbox, permissions of a Bash call) still have to be checked in a live session, see the open list of [handover.md](handover.md).
- The plugin uses the tools itself, in the skill `build`. taskflow does not: that means changing another repository. What a `build` run costs against a `build-task` run is not measured.
