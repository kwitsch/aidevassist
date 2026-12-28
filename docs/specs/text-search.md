# Spec: text search in the process

As of: 2026-12-28 · Status: implemented (`services/aidevassist/internal/backend/search`) · Kind: internal · Step 2 of [external-programs.md](../external-programs.md)

Replaces ripgrep with an own package. The interface stays: a query for a literal, and hits as path and line, ordered by both. The implementation corrected the first version of this page in 18 places; they are marked with (n). "Before" is the behavior of ripgrep 16.0.0 with the flags the daemon used.

## What it replaced

The daemon started `rg --json --sort path` per search and read its events. Four places use the search: the lenses `text` and `symbol`, the text fallback of the language lenses, the mentions of `impact` with `base`, and the anchor search. The hits carried `via: "rg"`; now they carry `via: "text"`, and `backends` says `text` too.

## Files

The list comes from one git call for the root (1), `ExecGit.Listing`:

```text
git -C <root> -c core.fsmonitor=false ls-files -z --stage --cached --others --exclude-standard
```

`--stage` marks a submodule by its mode; an unmerged file is listed once per stage, and the search removes duplicates. The environment holds `GIT_NO_LAZY_FETCH=1` and an empty `GIT_ALLOW_PROTOCOL`, so that a listing starts no fetch, no transport and no program of the configuration. A root is always the top level of a working tree, so no other source is needed. There is no cache: each search asks git once.

| Case                                              | Before                                                 | Now                                                                                                                                                                                             |
| ------------------------------------------------- | ------------------------------------------------------ | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| ignored and not tracked (2)                       | skipped, but found when a glob of the scope matched it | never searched, whatever the scope says; `.git` neither                                                                                                                                         |
| tracked although an ignore rule matches           | skipped                                                | **searched**: git treats such a file as part of the repository. Only the rules of git are meant (`.gitignore`, `.git/info/exclude`, the global excludes); `.ignore` and `.rgignore` always hold |
| hidden file, or below a hidden directory (3)      | skipped; a scope had to match the hidden directory too | skipped, unless a glob of the scope without `!` matches the file: `.github/**` finds the workflows, and so does `**/*.yml`                                                                      |
| `.ignore`, `.rgignore` (4)                        | respected, but lifted by a scope that matched the file | always respected, with and without a scope, also for tracked files                                                                                                                              |
| a hidden name that an ignore file re-includes (7) | visible                                                | the same for `.ignore` and `.rgignore`, and for `.gitignore` in a nested repository; not for the `.gitignore` files of the root, which only git reads                                           |
| `!name` in `.ignore` for a file git ignores (8)   | searched                                               | only in a nested repository; for the root git does not list the file                                                                                                                            |
| an `.ignore` above the root (9)                   | respected                                              | not read: a root gives the same answer wherever it lies                                                                                                                                         |
| submodule, nested repository (13)                 | searched                                               | searched; its directories are walked in the process, see below                                                                                                                                  |
| symbolic link                                     | not followed                                           | the same, at every component of a path                                                                                                                                                          |
| larger than 2 MiB                                 | skipped                                                | the same                                                                                                                                                                                        |
| binary: a NUL byte (5)                            | skipped, or cut at a NUL that came late                | a NUL anywhere in the file: skipped                                                                                                                                                             |
| UTF-16 with a byte order mark (6)                 | searched                                               | binary, as for git                                                                                                                                                                              |
| deleted but still in the index                    | not seen                                               | skipped without an error                                                                                                                                                                        |
| cannot be read                                    | skipped, the rest counts                               | the same; only when the system has no file handle or no memory left, the search fails with its error                                                                                            |

The hits come in the order of the paths, component by component (11): `a/x` before `a-b/x`, and both before `a.go`. The order decides which hits fall under the limit.

A file of the data class C3 is taken out **before** it is opened, by a function on the path (`Query.Exclude`) that comes before every other rule. No scope and no ignore file can undo it. Every component of a path is opened with `O_NOFOLLOW`, so a link never leads to such a file or out of the root, also when it appears while the search runs.

## Submodules and nested repositories

git does not run in them (13): their configuration can start programs, for example through `core.fsmonitor` or a promisor remote, and `core.worktree` moves a listing elsewhere. The search walks their directories itself.

- `.gitignore` counts from the directory of the repository down, behind `.rgignore` and `.ignore`. In a repository inside it the files above do not apply.
- What such a repository tracks is not known, so a tracked file that an ignore rule matches is skipped there (14).
- Its `.git/info/exclude` and the global excludes of the user are not read, so files that only they ignore are searched (15).
- One below a hidden directory is searched only when an ignore rule re-includes every hidden component, not for a scope (16): the worktrees below `.claude/` would repeat every hit.
- More than 500,000 entries in all walked directories of one search are an error that names `.ignore` as the remedy (17), and so are more than 64 MiB of paths. A path of more than 4,096 bytes is left out, here and in git's list.

## Matching

- **Literal only.** The regular expressions of the old query had no caller and are gone.
- **Smart case:** a pattern without an upper-case letter ignores case, with the simple case folding of Unicode. An ASCII pattern is found by folding ASCII; when it has a `k` or an `s` and the file holds the Kelvin sign or the long s, or when it has another letter outside ASCII, the characters are compared one by one, which keeps the byte offsets (10). A text without any form of the first letter of the pattern outside ASCII is skipped at once.
- **Word:** the characters next to a hit are no word characters, by the rules of `rg --word-regexp`.
- **A line counts once.** Lines end at `\n`.
- **Globs** keep the meaning of `rg --glob`: gitignore syntax relative to the root, a leading `!` excludes, the last match wins, a pattern without `/` matches at any depth, and a pattern matches only the path itself: `src` finds no file below `src`, `src/**` does. `?` and a class match one character, not one byte (18). An alternative in braces can be empty: `*.js{,x}` matches `a.js` and `a.jsx`, while `rg` drops the empty one. A pattern of more than 1,024 bytes is invalid: an error in a scope, a line without effect in an ignore file. The same matcher reads the ignore files, so braces have a meaning in the `.gitignore` of a nested repository that git does not give them.

## Limits

- As many workers as there are processors read the files, bounded over all searches of the process. The hits are the first ones in path order, whatever the workers finish first. The workers take groups of 16 files, and none more than 64 groups behind the first unfinished one, so that a slow file does not let the results behind it pile up.
- `maxScan` (5,000 matches) stays. `Total` is then a lower bound, as before.
- `explore.limits.search` searches run at once, with the range and the default of the former `explore.limits.rg`. One place covers a whole search, its git call included.
- The scope and the ignore files of one search hold together at most 20,000 rules and 1 MiB of patterns, comments not counted. More fail the search with `the scope holds too many globs` or `the ignore files hold too many rules`, before anything beyond the bound is compiled.
- The output of git's list is read entry by entry, and only the names are kept: at most 128 MiB for files and repositories together, where each name counts its length and 16 bytes. More stop git and fail the search with `git ls-files: too many names`. A name of more than 4,096 bytes is dropped while it is read and does not count. git runs in a process group of its own, which is ended with the call. An output that could not be read to its end is the error `git ls-files: the output was cut off`, never a shorter list.
- Matching a path with a pattern of the data classes takes time linear in the components of the pattern times those of the path, and such a pattern has at most 1,024 bytes: the configuration refuses a longer one. `Query.Exclude` looks at the context between two patterns. When the context is over, every path counts as C3, and the search fails with the error of the context.
- No process can be killed at the time limit, so a search looks at its context everywhere: between two files, directories, globs, lines of an ignore file and rules, inside a file at least every 1,024 places while characters are compared one by one, and while it sorts. A context that is over is an error, never a part of a result. Only the limit of the lens applies to the git call.
- A panic fails the search with an error and does not end the daemon (12).

## Configuration

`explore.bin.rg` is removed, and `explore.limits.rg` is renamed to `explore.limits.search`. Whoever had set the old limit gets the default back and sets the new key. `doctor` has no check `bin.rg`; its check `explore` still runs a text search.

## Tests

- **Comparison with `rg`**, a test that runs when `AIDEVASSIST_LIVE_RG` names a binary (CI has none): 200 patterns, with and without `Word` and with globs, on this repository and on a synthetic one. The differences of the table above are checked one by one on both sides.
- Fuzz tests for folding and for the word rule against a slow reference.
- The matcher of the data classes against its slow form, on random patterns and paths, and its steps for a pattern with many `**` against 2,048 components.
- Scripts in place of git that write names without end, ignore SIGTERM or leave a child with the pipe: the call ends, and no process and no goroutine stays behind.
- The bounds, a context that ends at each of these places, and every open of a search that fails for want of a handle.
- No C3 file is opened: `inotify` watches one in the root, one in a submodule and the target of links, also while a file is swapped for a link.

## Measurements

A throwaway program with the same steps needed 236 ms for 151 MB of Go sources, the git call included, and `rg --sort path` 239 ms (four cores). The finished search needed 10 to 15 ms on this repository and 0.17 to 0.21 s for 228 MB of sources (12,988 files); the `rg` process needed 18 to 39 ms and 0.25 to 0.48 s. The training scenario (`replay`, 27 cases on equal plans) names the same files with both, total 0.67.

## Known limits

- A scope no longer reaches a file that git ignores. `Read` and `Grep` of the session still do.
- A repository that tracks generated files and hides them with a rule of git, such as one in `.gitignore`, gets hits in them, and they take places of the evidence limit. An `.ignore` hides them. If that turns out to be common, tracked and ignored files become a group that is searched last.
- In a partial clone with a sparse checkout, a `.gitignore` outside the checkout is not applied.
- On a file system that ignores case, a tracked C3 file whose name has another case in git's index than in the pattern is not recognized as C3.
- A file under another name, renamed or with a second hard link, counts by that name for the data classes.
- git's search for untracked files is not parallel and can take most of the time on a very large repository.
