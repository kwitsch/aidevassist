# Spec: shell index

As of: 2026-12-28 · Status: implemented · Kind: internal (`services/aidevassist/internal/backend/shell`) · Step 3 of [external-programs.md](../external-programs.md)

Answers the language lenses for `.sh` and `.bash` files from the parser `mvdan.cc/sh/v3` (BSD-3-Clause, v3.15.0) instead of `bash-language-server`. It adds callers and callees, which that server does not have; step 4 needs them.

## Interface

The package implements `lens.Server`. `lens.Servers` hands it out for shell files; the pool of language servers does not know it, and it takes no place in `explore.limits.lsp_instances`. `warm` is always true. Evidence and `backends` carry `lsp`, as for every language.

| Method            | Answer                                                                                                                                                                                                                 |
| ----------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `DocumentSymbols` | functions and global declarations, each with its lines; a function in another one is a member                                                                                                                          |
| `Definition`      | the definitions of the name, see "Which definition"; each with the line of the name, and as last line that of the function or of the declaration                                                                       |
| `References`      | every place that calls the function, or that expands, assigns or declares the variable again, **without the definitions** (4). A name without a definition, such as `jq` or `$HOME`, gives all its uses that have none |
| `Incoming`        | the functions that call it; a call outside of any function belongs to the script, which has the base name of its file and line 0. Each caller once per path, line and name                                             |
| `Outgoing`        | the functions it calls that are defined in the repository, each once per path, line and name                                                                                                                           |
| `Implementation`  | unsupported; the lens says so                                                                                                                                                                                          |

## What counts

- **A name** is one literal without a backslash, or one quoted string that holds only such a literal, up to 256 bytes (6). A name in front of a `\r\n` counts without the `\r`. Names built at run time, the text of `eval`, and names that are arguments of other commands (`read x`, `unset x`, `export -f f`) are not resolved.
- **A call** is the first word of a command. Of `trap` only the action counts (5). `command` and `builtin` run a command and skip functions, so a name behind them is no call; `command trap f EXIT` is read as `trap`. `command -v` and `command -V` only look a name up, so nothing behind them is read.
- **The body of a function** is its first statement only. Commands behind `&&`, `||`, `|` and `|&` run where the function is defined, not in it.
- **A use of a variable** is an expansion, a bare name where the shell calculates, an assignment, or a further `export X`. A bare word in an array index is none, because it can be a key. `${!pre*}` and `${!pre@}` list names and are no use of `pre`.
- **A local variable** comes from `local`, `declare` or `typeset` without `-g` in a function (7). It counts in the whole function and in the functions inside of it. `export x` and `readonly x` there name the local one.
- **A global declaration** is the first assignment outside of functions by a command that only assigns, or the name in `readonly`, `export`, `declare`, `typeset` or `local -g`, wherever that makes it global.
- **A position** names what stands there. The words of a declaration in front of its name, from `function` or the declaring command such as `export` on, name the first function or global declaration that starts on the line, and so do the blanks at the beginning of the line directly in front of them. Any other word names nothing, for example the pattern of a `case`, an argument, a word in a text or a comment.
- **Here-documents** count like the text around them, also when their body stands behind later commands.

## Which definition

1. All definitions in the same file (10).
2. Otherwise those in the nearest file that this file reads with `source` or `.` and a literal path, the first argument behind an optional `--`, over several files, up to 64. The path is looked up relative to the file, then to the root. It never opens a file.
3. Otherwise those in every other file of the root, so several places are possible.

A variable that no file declares has its first assignment in the same file as its definition. References, callers and callees are exactly the inverse of this rule.

## Files

- What `git ls-files` lists for the root, tracked or not, without ignored files. Hidden files are in the index, and so are those that `.ignore` hides: a relation with callers missing is wrong. Submodules and nested repositories are not.
- C3 files are never opened, also not through a link or because of a `source` (3). Links are not followed; files above 2 MiB are left out.
- **A file that does not parse** is left out. It is read as Bash and, when that fails, as POSIX; extension and first line decide nothing (8, 9). A lens that names it is answered by the text search with the gap `language server unavailable: shell syntax error in <file>; showing text matches` (2), an outline by the declaration lines, callers and callees by the code graph. No text of the source and no text of the parser goes into a gap or the log.
- A file that a lens names is read although the list does not hold it.

## Cache and bounds

The facts of a file (names and places, no source text) stay in the daemon, over all sessions and roots, at most 128 MiB, and go when no lens used them for ten minutes (12). They are current as long as device, inode, size, modification time and change time of the file are the same (11). Facts whose change time lies within two seconds of the read are read again.

| What                                       | Bound                                        | Above it                            |
| ------------------------------------------ | -------------------------------------------- | ----------------------------------- |
| shell files of a root                      | 20,000                                       | no answer from the index            |
| their bytes, and the facts one lens uses   | 64 MiB each                                  | no answer from the index            |
| symbols of an outline, places of an answer | 20,000 and 50,000                            | no answer from the index            |
| files read at once by one lens             | 4                                            | the others wait                     |
| files parsed at once in the daemon         | 2 to 4, one above 256 KiB; a lens takes half | the others wait with their own time |

"No answer from the index" leads to the fallback above; outlines work whatever the size of the root. An answer is never a part of one. Every loop looks at the time of the lens after at most 1,024 steps. The tests of growth count these looks; comparisons of time run only with `AIDEVASSIST_TIMING`.

## Corrections

What the implementation found to be different from the first version of this page:

1. The lenses do change: callers and callees are no longer refused for shell files.
2. An error of the index leads to the fallback; the error of another server stays an error.
3. The provider gets the C3 patterns of the call.
4. References leave the definitions out, as for every other language.
5. Not every argument of `trap`, `command` and `builtin` is a call.
6. Quoted names count.
7. `declare` in a function makes a local variable.
8. In POSIX mode the parser reads `((`, `let`, `time` and `coproc` as something else without an error, so Bash comes first.
9. The first line is not looked at.
10. A function can be defined twice in a file; both count.
11. The inode and the change time belong to the state of a file.
12. There is an idle limit for the facts. Nobody sees it.
13. The parser gives no lines behind line 262,143 and no columns behind 16,383; the index counts them itself.
14. In a shell file, `symbol = "VERSION"` finds `$VERSION`, and `symbol = "$VERSION"` means the same name, with a position and without one.
15. The callers of the previous release came from the code graph; the comparison is with that answer.

## Measurements

The measurements of the plan are in [external-programs.md](../external-programs.md#measurements). The first lens of a new daemon needed 40 to 44 ms on this repository (13 shell files) and 0.63 to 0.66 s on one with 1,500 shell files (5.7 MB), further ones 25 to 30 ms and 57 to 71 ms; the binary grew by 0.9 MB. With `bash-language-server` the first lens on this repository took about 3 s, further ones 0.17 to 0.33 s.

## Known limits

- A name that many scripts define and that do not read each other has several definitions.
- A `source` with a path built at run time, or of a file without `.sh` or `.bash`, is not followed.
- In `export X="some words" Y=2`, where `X` was declared before, a position on one of the words answers for `Y`.
- A function with the name of a command can get callers in other files that mean the command.
- A file that does not parse, or is too large, is missing in the answers without a hint, unless the lens names it. The parser refuses some files that bash accepts.
- In a file with `\r\n` line ends, an escaped line break directly followed by an empty line, and a quoted `source` path with a line break in it, are read differently than with `\n`. A lone `\r` is a blank for the parser, not for bash.
- The parser itself loses calls behind two here-documents on one line with two more nested in the body of the first. A `( )` with a line break inside, opened on the line of a here-document whose body has not come yet, can turn lines of the body into commands.
- A lens that names only a symbol without a definition, such as the command `curl`, starts at the first text hit of the name. When that is a comment or an argument, references and callers are empty; when it is a part of another name, such as `curl-config`, they are those of the other name. With a position (`at`) on a call they are right. The index knows what a position names, but the search for the symbol has no way to ask it.
- When every lens at once works on a hostile root of its own, the index needs about 1.2 GB. A lower `explore.limits.lenses_global` lowers that.
- Two lenses can parse the same file twice when it changed at that moment.
- A hostile file of 2 MiB can hold a place for a parse for some seconds.
- A file system that hangs blocks the workers of its lens, but takes no place for a parse.
- A network file system that answers `fstat` from its cache, or whose clock is off by more than two seconds, can hide a change for a while.
- A function that has the name of its file and stands on line 1 is taken for the script in a list of callers.
- `.bats` files and scripts without an extension are not covered. The parser knows the dialect of bats; adding it is a line in the table of languages once somebody asks.
