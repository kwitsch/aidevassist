# Draft spec: session command `merge`

As of: 2026-12-23 · Status: draft, not implemented · Kind: session command (`aidevassist flow merge`) · Context: [build-task-tools.md](../build-task-tools.md)

Merges the task branches of one wave into the work branch, in a given order, removes their worktrees and stops at the first conflict. It resolves nothing.

## What it replaces

In taskflow 4.0.3 a wave with more than one task runs its implementers in isolated worktrees. The agent `worktree-merger` on Haiku then follows a fixed procedure: check the branch, `git merge --no-ff` per entry, remove the worktree, delete the branch, abort on a conflict. The script retries once when the agent returns nothing.

| Today                                                                   | With `merge`            |
| ----------------------------------------------------------------------- | ----------------------- |
| A model runs four git commands per branch and reports what happened     | the command runs them   |
| A second attempt after a silent first one may find branches half merged | one process, one result |
| The conflict rule ("stop, abort, touch nothing else") is a prompt       | the rule is code        |

## Call

```bash
echo '{"target":"feature/x","entries":[{"id":1,"branch":"worktree-a","worktree":"/abs/a"},{"id":2,"branch":"worktree-b","worktree":"/abs/b"}]}' | aidevassist flow merge
```

The working directory of the call is the checkout that has the target branch checked out. That may be the main checkout or a linked worktree.

| Field                | Type    | Required | Meaning                                                      |
| -------------------- | ------- | -------- | ------------------------------------------------------------ |
| `target`             | string  | yes      | the work branch                                              |
| `entries`            | array   | yes      | 1 to 32 approved task branches, merged in this order         |
| `entries[].id`       | integer | yes      | the task id, unique                                          |
| `entries[].branch`   | string  | yes      | the task branch                                              |
| `entries[].worktree` | string  | no       | absolute path of its worktree; without it nothing is removed |

Unknown fields are refused.

## Procedure

1. **Checks, before anything is merged.** `git branch --show-current` prints `target`. `git status --porcelain` prints nothing. Every `branch` is a local branch, different from `target` and named only once. Every `worktree` is listed by `git worktree list --porcelain` with exactly that branch. One failed check makes the whole call `blocked`.
2. **Per entry, in order:** `git merge --no-ff <branch>` with git's default message.
   - Merged: `git worktree remove <worktree>` first, then `git branch -d <branch>`; git refuses to delete a branch that is still checked out in a worktree. A cleanup command that fails is reported in `cleanup` and is not a failure of the merge. Nothing is forced: a worktree with uncommitted files stays.
   - Already merged (the branch is an ancestor of `HEAD`): counted as `merged` without a new commit; the cleanup runs.
   - Conflict: the conflicting paths are read (`git diff --name-only --diff-filter=U`), `git merge --abort` runs, and the call ends. Later entries stay `pending`; their branches and worktrees are left as they are.
   - Any other failure of the merge (a hook that refuses, a missing identity): `git merge --abort` when a merge is in progress, the entry is `failed` with git's message, and the call ends.

## Output

```json
{
  "status": "conflict",
  "root": "/abs/checkout",
  "head": "…",
  "results": [
    { "id": 1, "status": "merged", "commit": "…", "cleanup": "" },
    { "id": 2, "status": "conflict", "paths": ["src/a.ts"] },
    { "id": 3, "status": "pending" }
  ],
  "detail": ""
}
```

| Field     | Meaning                                                                                           |
| --------- | ------------------------------------------------------------------------------------------------- |
| `status`  | `merged` (every entry), `conflict`, `failed` or `blocked` (nothing was merged; `detail` says why) |
| `head`    | `HEAD` of the target branch after the call                                                        |
| `results` | one entry per input entry: `merged`, `conflict`, `failed` or `pending`                            |

For taskflow a conflict means that the wave analysis missed a dependency: a defect of the plan, which ends the run. The command reports it and does nothing about it.

## Failures

| Case                                                       | Result                                         |
| ---------------------------------------------------------- | ---------------------------------------------- |
| Invalid JSON, no entries, a duplicate id, an unknown field | exit 2, a message on stderr, nothing on stdout |
| Not a git checkout                                         | exit 1                                         |
| Everything else                                            | exit 0; the caller reads `status`              |
| The command is interrupted during a merge                  | `git merge --abort`, exit 1                    |

## Security

- The command never pushes, never switches a branch, never resets, never forces a removal or a delete, and never edits a file to resolve a conflict.
- Branch names and paths are passed as single arguments after `--` where git allows it; a name that starts with a dash is refused. Nothing reaches a shell.
- A worktree is removed only when git lists it for the branch of its entry. A path that is merely a directory is never touched.
- Merging runs the repository's git hooks, as it does today when the agent merges.

## Tests

Unit tests come first, in `internal/flow`, against temporary git repositories:

- two branches that merge cleanly, in the given order, with worktrees removed and branches deleted;
- a conflict in the second of three: the first is merged, the tree is clean again, the third is untouched;
- a branch that is already merged;
- every `blocked` case: wrong branch, dirty tree, unknown branch, a worktree path of another branch, a path git does not list;
- a worktree with uncommitted files: merged, cleanup reported, nothing lost;
- a `pre-merge-commit` hook that refuses.

Live test: two worktrees of this repository with one commit each, merged from a Claude Code session through the Bash tool, once clean and once with a conflict.

## Open questions

| #   | Question                                                                                                                                                                                                                                       |
| --- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 1   | A linked worktree and the git directory lie outside the working directory of the call. Whether the Bash sandbox lets the command remove and write there has to be checked in a live session; the merger agent does the same through Bash today |
| 2   | Should the wave be checked against the plan (`plan_load`'s `sha256` and waves), so that only branches of the current wave can be merged? Left out: the caller knows the wave                                                                   |
