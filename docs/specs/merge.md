# Spec: session command `merge`

As of: 2026-12-24 · Status: implemented (`services/aidevassist/internal/flow`) · Kind: session command (`aidevassist flow merge`) · Context: [build-task-tools.md](../build-task-tools.md)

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

The working directory of the call is the checkout that has the target branch checked out. That may be the main checkout or a linked worktree. Do not edit that checkout during the call: a merge that is cut off is taken back by restoring its files.

| Field                | Type    | Required | Meaning                                                                                |
| -------------------- | ------- | -------- | -------------------------------------------------------------------------------------- |
| `target`             | string  | yes      | the work branch; it does not start with `-`                                            |
| `entries`            | array   | yes      | 1 to 32 approved task branches, merged in this order                                   |
| `entries[].id`       | integer | yes      | the task id, unique                                                                    |
| `entries[].branch`   | string  | yes      | the task branch; it does not start with `-`                                            |
| `entries[].worktree` | string  | no       | absolute path of its worktree; without it nothing is removed, and the branch stays too |

Unknown fields are refused.

## Procedure

1. **Checks, before anything is merged.** The first failed check makes the whole call `blocked`:
   - the repository has a commit and `target` is checked out;
   - the checkout has no changed and no untracked file, and no open merge, cherry-pick or revert, which can exist with an empty `git status`;
   - every `branch` is a local branch, different from `target` and named only once. A name that a tag shares, or that looks like a full commit id, is ambiguous and refused, because git would merge the other one;
   - every `worktree` is listed by `git worktree list` with exactly that branch. Symbolic links in the path are resolved. The checkout of the call does not lie inside it.
2. **Per entry, in order:** `git merge --no-ff` with git's default message. Hooks run, with the locale of the session. `--commit`, `--no-squash` and `--no-rerere-autoupdate` override a configuration that would leave nothing committed or hide a conflict. `branch.<target>.mergeOptions` is cleared, because it can resolve a conflict or drop the change of a task.
   - Before the merge, `target` is still checked out, no merge, cherry-pick or revert is open, and no file that the branch adds would replace an ignored file of the checkout, such as `.env`. Otherwise the entry is `failed` and nothing is merged.
   - After the merge, `target` is still checked out. Otherwise the call ends as `failed`, without `commit` and without cleanup; the entry is `merged` only when `target` contains the branch.
   - Merged: `git worktree remove` first, then the branch. It is deleted when no other worktree has it checked out and its tip is in `target`, with `git update-ref -d refs/heads/<branch> <tip>`, which deletes only a branch that still has that tip, and its configuration section (`branch.<branch>`) goes with it. `git branch -d` is not used: it compares a branch that has an upstream with the upstream, not with `target`, and would keep every task branch that was created from a remote branch. A cleanup that fails is reported in `cleanup` and is not a failure of the merge. Nothing is forced: a worktree with uncommitted or untracked files stays, and its branch with it. Files that git ignores are deleted with the worktree. A worktree with another worktree inside stays.
   - Already merged (the branch is an ancestor of `HEAD`): counted as `merged` without a new commit; the cleanup runs.
   - Conflict: the unmerged paths are read, the merge is taken back, and the call ends. Later entries stay `pending`; their branches and worktrees are left as they are.
   - Any other failure of the merge (a hook that refuses, a missing identity): the merge is taken back, the entry is `failed` with git's message in `detail`, and the call ends.
   - The merge commit exists and only something after it failed, such as a `post-merge` hook: the entry is `merged`.
   - `HEAD` cannot be read after a merge: the entry stays `merged` without `commit`, nothing is removed, and the call ends as `failed`.
3. **Taking a merge back.** `git merge --abort` when git recorded the merge (`MERGE_HEAD`). When git refuses because a hook changed files of the merge, those files are first reset to the index. A `MERGE_HEAD` of another commit belongs to a merge that the call did not start and is left as it is. A merge that was cut off earlier, for example during a `pre-merge-commit` hook, cannot be aborted by git; its tracked files are then restored from the commit before the merge, and its new files are moved to `<git common dir>/aidevassist/out/merge-stray-<target>-<hash>` and the directories they leave empty are removed, as [verify](verify.md) does; the directory is named as verify names its files, with the hash of the target alone, so that the targets `feature/x` and `feature_x` do not share it. When a hook changed more files, or moved `HEAD` or the branch, `detail` says what is left.

A merge and the removal of a worktree may each take 30 minutes; every other git call has the usual two.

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

| Field               | Meaning                                                                                                              |
| ------------------- | -------------------------------------------------------------------------------------------------------------------- |
| `status`            | `merged` (every entry), `conflict`, `failed` or `blocked` (nothing was merged; `detail` says why)                    |
| `root`              | the top directory of the checkout                                                                                    |
| `head`              | `HEAD` of the target branch after the call                                                                           |
| `results`           | one entry per input entry: `merged`, `conflict`, `failed` or `pending`                                               |
| `results[].commit`  | the merge commit; absent for a branch that was merged before, and when `HEAD` could not be read, which `detail` says |
| `results[].paths`   | the files in conflict                                                                                                |
| `results[].cleanup` | only on merged entries: why the worktree or the branch stays, else empty                                             |
| `detail`            | why the call is `blocked` or `failed`, and what is left of a merge that could not be taken back completely           |

For taskflow a conflict means that the wave analysis missed a dependency: a defect of the plan, which ends the run. The command reports it and does nothing about it.

## Failures

| Case                                                                                                                                     | Result                                                                                                                                                   |
| ---------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Invalid JSON, an unknown field, a missing field, no or more than 32 entries, a duplicate id, a name with a leading dash, a relative path | exit 2, a message on stderr, nothing on stdout                                                                                                           |
| Not a git checkout, no git                                                                                                               | exit 1, nothing on stdout                                                                                                                                |
| The command is interrupted (`SIGINT`, `SIGTERM`, `SIGHUP`)                                                                               | the running merge is taken back, exit 1; the message names the tasks that are already merged and the directory that new files of the merge were moved to |
| The interruption comes after the last merge                                                                                              | the result, as without it                                                                                                                                |
| Everything else                                                                                                                          | exit 0; the caller reads `status`                                                                                                                        |

After an interruption the caller leaves out the entries that were merged: their branches are gone, so a call that names them again is `blocked`.

## Security

- The command never pushes, never switches a branch, never resets, never forces a removal or a delete, and never edits a file to resolve a conflict.
- Branch names and paths are passed as single arguments after `--`, a branch to delete as its full ref name (`refs/heads/…`) and as the name of its configuration section; a name that starts with a dash is refused. The checks compare names with the lists of git, so revision syntax is no branch. Nothing reaches a shell.
- A worktree is removed only when git lists it for the branch of its entry. A path that is merely a directory is never touched.
- Merging runs the repository's git hooks, as it does when an agent merges, with the git configuration and identity (`GIT_AUTHOR_*`, `GIT_COMMITTER_*`) of the session. No other git call of the command runs a hook.

## Tests

Unit tests in `internal/flow` run against temporary git repositories and worktrees:

- two branches that merge cleanly, in the given order, with worktrees removed and branches deleted;
- a branch with an upstream that lacks its commits: deleted with its configuration; a branch that went on after its merge or that another worktree has checked out: kept and reported;
- a conflict in the second of three, also with a recorded resolution: the first is merged, the tree is clean again, the third is untouched;
- a branch that is already merged;
- every `blocked` case;
- a worktree with uncommitted or hidden untracked files: merged, cleanup reported, nothing lost;
- hooks that refuse, change files or move `HEAD`; a missing identity;
- an interruption before and after git recorded the merge, and after the commit; the message names the directory of the moved files, also for the first entry.

Live test: two worktrees of a clone of this repository with one commit each, merged from a Claude Code session through the Bash tool, once clean and once with a conflict.

## Decisions

| #   | Question                                                                                                              | Decision                                                                                                                                                                                                                                                                                                 |
| --- | --------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 1   | Does the Bash sandbox let the command write to a linked worktree and the git directory outside its working directory? | Needs no special handling: a denied write shows up as `failed` or in `cleanup`. The check in a sandboxed session is an open item in the [handover](../handover.md)                                                                                                                                       |
| 2   | Is the wave checked against the plan?                                                                                 | No; the caller knows the wave                                                                                                                                                                                                                                                                            |
| 3   | Which git calls run hooks                                                                                             | `git merge` only, not its abort or any other call                                                                                                                                                                                                                                                        |
| 4   | Identity                                                                                                              | From the git configuration or `GIT_AUTHOR_*` and `GIT_COMMITTER_*` of the session; the command invents none                                                                                                                                                                                              |
| 5   | Not a git checkout                                                                                                    | Exit 1, as `ci`, although `verify` answers `blocked`                                                                                                                                                                                                                                                     |
| 6   | Bad input or `blocked`                                                                                                | What the input alone shows is exit 2. A branch named twice or equal to the target is `blocked`, because it belongs to the checks                                                                                                                                                                         |
| 7   | An entry without `worktree`                                                                                           | Keeps its branch as well                                                                                                                                                                                                                                                                                 |
| 8   | A worktree that stays                                                                                                 | Keeps its branch; the delete is not tried                                                                                                                                                                                                                                                                |
| 9   | Untracked files in a worktree                                                                                         | Looked for whatever `status.showUntrackedFiles` hides                                                                                                                                                                                                                                                    |
| 10  | Ambiguous names                                                                                                       | `blocked`; the full ref name would change git's default message                                                                                                                                                                                                                                          |
| 11  | An open merge, cherry-pick or revert in the target checkout                                                           | `blocked`, even with an empty status                                                                                                                                                                                                                                                                     |
| 12  | What a conflict is                                                                                                    | Unmerged paths, not git's exit code. Recorded resolutions of `rerere` are not staged                                                                                                                                                                                                                     |
| 13  | A merge cut off before git recorded it                                                                                | Taken back with the tree cleaning of `verify`; new files are moved, not deleted                                                                                                                                                                                                                          |
| 14  | An interruption                                                                                                       | Lets a running cleanup finish, names the merged tasks and the directory of moved files on stderr, and does not discard the result when every entry is merged                                                                                                                                             |
| 15  | A merge whose commit exists                                                                                           | Counts as merged even when a `post-merge` hook spoiled git's exit                                                                                                                                                                                                                                        |
| 16  | Output                                                                                                                | `commit` is absent for a branch that was merged before, `cleanup` is present only on merged entries, git's message is in `detail`                                                                                                                                                                        |
| 17  | Time limit                                                                                                            | 30 minutes for a merge and for a removal; no input field                                                                                                                                                                                                                                                 |
| 18  | Which calls a signal ends                                                                                             | Only `git merge` itself, so that an interruption never turns an entry into `failed` with exit 0                                                                                                                                                                                                          |
| 19  | A merge that cannot be taken back because `HEAD`, the branch or an open state has moved                               | Reported with what is left, unless the merge commit exists                                                                                                                                                                                                                                               |
| 20  | `HEAD` cannot be read after a merge                                                                                   | The entry stays `merged`, the call stops as `failed` and says so, later entries stay `pending`                                                                                                                                                                                                           |
| 21  | How a merged branch is deleted                                                                                        | `git update-ref -d` with the tip that was checked, after the checks `git branch -d` makes (not checked out elsewhere, merged), but against `target` instead of the upstream; the configuration section of the branch is removed too. Nothing is forced: a branch that got a commit after its merge stays |
| 22  | Name of the stray directory                                                                                           | `merge-stray-<target>-<hash>`, as `verify` names its files: the readable name alone is the same for different targets                                                                                                                                                                                    |
