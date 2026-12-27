# Spec: text search in the process

As of: 2026-12-27 · Status: planned · Kind: internal (`services/aidevassist/internal/backend/search`) · Step 2 of [external-programs.md](../external-programs.md)

Replaces ripgrep with an own package. The interface stays: a query for a literal, and hits as path and line, ordered by both.

## What it replaces

`internal/backend/rg` starts `rg --json --sort path` per search and reads its events. Four places use it: the lenses `text` and `symbol`, the text fallback of the language lenses, the mentions of `impact` with `base`, and the anchor search. The hits carry `via: "rg"`, which becomes `via: "text"`.

## Files

The list comes from `git ls-files --cached --others --exclude-standard` (`ExecGit.Worktree`). A root is always the top level of a working tree, so no other source is needed.

| Case                                     | Today with `rg`           | Afterwards                                                     |
| ---------------------------------------- | ------------------------- | -------------------------------------------------------------- |
| ignored and not tracked                  | skipped                   | the same                                                       |
| tracked although an ignore rule matches  | skipped                   | **searched**: git treats such a file as part of the repository |
| hidden file, or below a hidden directory | skipped                   | the same                                                       |
| `.ignore`, `.rgignore`                   | respected                 | the same, for tracked files too                                |
| submodule, nested repository             | searched                  | searched: each one is listed by git in turn                    |
| symbolic link                            | not followed              | the same                                                       |
| larger than 2 MiB                        | skipped                   | the same                                                       |
| binary (a NUL byte in the first 8 KiB)   | skipped or cut at the NUL | skipped                                                        |
| deleted but still in the index           | not seen                  | skipped without an error                                       |
| cannot be read                           | skipped, the rest counts  | the same                                                       |

A file of the data class C3 is taken out **before** it is opened. Today the lens hands the patterns to `rg` as globs; the rule becomes a function on the path, next to `Skip`.

## Matching

- **Literal only.** `Query.Regex` has no caller outside the tests and goes.
- **Smart case:** a pattern without an upper-case letter ignores case, with the simple case folding of Unicode as `rg` does it. The fast path folds ASCII. Text or a pattern with other letters takes a slower path that keeps the byte offsets: folding can change the length of a text, and the trial program crashed on exactly that.
- **Word:** the characters next to a hit are no word characters, by the rules of `rg --word-regexp`.
- **A line counts once.** Lines end at `\n`.
- **Globs** keep the meaning of `rg --glob`: gitignore syntax relative to the root, a leading `!` excludes, the last match wins, a pattern without `/` matches at any depth. The same matcher reads `.ignore`.

## Limits

- Files are read by as many workers as there are processors. The hits are the first ones in path order, whatever the workers finish first.
- `maxScan` (5,000 matches) stays. `Total` is then a lower bound, as today.
- `explore.limits.rg` becomes `explore.limits.search` with the same range and default.
- A cancelled context ends a search between two files and returns an error, never a part of a result.

## Configuration

`explore.bin.rg` is removed and `explore.limits.rg` renamed. `doctor` loses `bin.rg`; its check `explore` still runs a text search.

## Tests

- The tests of `internal/backend/rg` move over first and stay as they are, except for those of the process (exit codes, a killed child).
- A table test per row of the two sections above.
- **Comparison with `rg`**, kept as a test that runs when `AIDEVASSIST_LIVE_RG` names a binary: on this repository and on a synthetic one with all special files, 200 patterns (identifiers, lower-case words, punctuation, letters outside ASCII) with and without `Word` and with globs give the same hits, except for the differences named in the table.
- Fuzz tests for folding and for the word rule against a slow reference.
- No C3 file is opened: a test with a file that reports its opening.

## Live test

A foreground daemon without `rg` in its `PATH` and a real stdio MCP session: a `text` lens, a `symbol` lens, one with a scope, and one in a scratch repository for a name in a tracked file that an ignore rule matches, which today returns nothing. Then the arm `replay` of [explore-training.md](../explore-training.md) on equal plans before and after: the total must not fall. Where it falls because more files are searched, the pull request says so and shows the cases.

## Open question

A repository that tracks generated files and hides them from `rg` with an ignore rule gets hits in them from now on. `.ignore` still hides them. If that turns out to be common, tracked and ignored files become a group that is searched last.
