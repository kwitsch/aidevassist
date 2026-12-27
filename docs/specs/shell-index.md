# Spec: shell index

As of: 2026-12-27 · Status: planned · Kind: internal (`services/aidevassist/internal/backend/shell`) · Step 3 of [external-programs.md](../external-programs.md)

Answers the language lenses for `.sh` and `.bash` files from the parser `mvdan.cc/sh/v3` (BSD-3-Clause, looked at: v3.15.0) instead of `bash-language-server`. It adds callers and callees, which that server does not have; step 4 needs them.

## Interface

The package implements `lens.Server`, so the lenses do not change. `lens.Provider` hands it out for shell files; the pool of language servers does not know it, and it takes no place in `explore.limits.lsp_instances`.

| Method            | Answer                                                                                                                          |
| ----------------- | ------------------------------------------------------------------------------------------------------------------------------- |
| `DocumentSymbols` | functions with their range, and variables that are assigned at the top level or declared with `readonly`, `declare` or `export` |
| `Definition`      | the function or variable of that name, see "Which definition"                                                                   |
| `References`      | every place that calls the function or expands the variable, and its definitions                                                |
| `Incoming`        | the functions that call it; a call outside of any function belongs to the script, named by its file                             |
| `Outgoing`        | the functions it calls that are defined in the repository                                                                       |
| `Implementation`  | unsupported, as today                                                                                                           |

## Rules

- **What counts as a call:** the first word of a command, when it is a plain literal. The arguments of `trap`, `command` and `builtin` count too when they are a plain name. Names built at run time and the text of `eval` are not resolved.
- **Which definition:** one in the same file, then one in a file that this file reads with `source` or `.` and a literal path, then every other file of the root. The last case can return several places.
- **Dialect:** `.bash` and `bash` in the first line are read as Bash, `sh`, `dash` and `ash` as POSIX, everything else as Bash.
- **A file that does not parse** is left out of the index. A lens that names it falls back to the text search with the gap `shell syntax error in <file>`, without the text of the line.
- **Files:** the list of the working tree, without C3, up to 2 MiB each.
- **Freshness:** a file is parsed again when its size or modification time changed. There is no process, no idle limit and no cold start; `warm` is always true.

## Configuration

`explore.lsp.shell.package` is removed. `lsp warm` and the check `lsp.shell` of `doctor` lose the shell server.

## Tests

- The cases of the live tests with `bash-language-server` first: outline, definition across files, references.
- Callers and callees: nested functions, a call in a pipe, in `$( )`, in a `case` branch, in a trap; a function with the name of a command; a recursive one; the same name in two files.
- Every shell file of this repository parses, `install.sh` with all of its 83 functions.
- Broken input, an empty file and a file of 2 MiB.

## Live test

A foreground daemon with an empty npx cache and no network, and a real stdio MCP session on this repository: the outline of `install/install.sh`, the definition and the callers of `config_check`. The answers are compared with those of the installed release.

## Open question

`.bats` files are not covered today and stay out. The parser knows the dialect; adding them is a line in the table of languages once somebody asks.
