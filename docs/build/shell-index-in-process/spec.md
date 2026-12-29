# Spec: shell index in the process

Built from the accepted design (`design.md` next to this file). It implements step 3 of `docs/external-programs.md`. Go paths without a prefix are relative to `services/aidevassist/`. "The parser" is package `syntax` of `mvdan.cc/sh/v3`. "Error" with a text in code font is a `*shell.Error` with exactly that text.

## Global constraints

- New packages: `internal/backend/shell`, `internal/nofollow`.
- New direct dependency: `mvdan.cc/sh/v3 v3.15.0`, of it only the package `syntax`, imported by `internal/backend/shell` only. `golang.org/x/sync` and `golang.org/x/tools` may rise in `go.mod` and `go.sum`, because the new module asks for newer versions. No other direct dependency is added.
- Processes the index starts: one `git ls-files` per handle, through `ExecGit.Listing`, and only for a request about the whole root. None for an outline.
- `via` of the evidence and the entry in `backends` for shell files: `lsp`, as before.
- `warm` for shell files: always `true`. `lspStarts` does not count the index.
- Removed configuration key: `explore.lsp.shell.package`. No alias, no migration. No new configuration key.
- Extensions of the index: those that `lsp.LanguageOf` maps to `lsp.Shell`: `.sh` and `.bash`, in any case.
- Largest file: `2097152` bytes.
- Shell files of one root: at most `20000`. Their bytes together: at most `67108864`.
- Facts that one handle uses, by the estimate of section 7: at most `67108864` bytes. The bound is also checked for one file while its facts are extracted.
- Cached facts over all roots, by the same estimate: at most `134217728` bytes.
- Cached facts that no lens used for `10` minutes are dropped, at most `1000` entries per hold of the mutex.
- Length of a name: at most `256` bytes. Length of a path in `source`: at most `4096` bytes.
- Files of level 2 (section 5) for one file: at most `64`, without the file itself.
- Symbols of one outline: at most `20000`. Results of one answer: at most `50000`.
- Workers per load: `4`. Places for a parse over the whole process: `GOMAXPROCS`, but at least `2` and at most `4`. One load uses at most half of them.
- Files above `262144` bytes: one at a time is parsed in the whole process.
- Steps of a loop between two looks at the context: at most `1024`, in the walk, in all work after the parse, in the filter of names and in every answer, sorts included.
- Facts whose change time lies within `2` seconds of the open, before or after, are not taken from the cache.
- These values are constants. A value is a variable only where a test of the package lowers it.
- A C3 file is never opened, also not through a link or because of a `source`.
- Every open below the root sets `O_NOFOLLOW` and `O_CLOEXEC` at every component.
- An answer is complete within the rules of this page or an error, never a part of an answer.
- No text of a source file and no text of a parser error goes into an error, a gap or the log.
- The work for one file or one answer never contains the product of uses and definitions, or of uses and the depth of functions.
- Tests are written before the logic they test.
- All text, code and commits are in English.
- One pull request. No file below `plugins/` changes. `install/install.sh`, `units/` and `.github/` do not change.
- Steps 4a, 4b and 5 of `docs/external-programs.md` are not implemented. `impact`, and callers or callees deeper than one hop, still ask the code graph.
- `docs/build/**` of earlier tasks and `development/explore-training/results/**` are not changed.

## 1. Interfaces

In `internal/backend/shell`:

```go
// Git lists the files of a working tree; projcfg.ExecGit implements it.
type Git interface {
	Listing(ctx context.Context, dir string) (files, repos []string, err error)
}

// Index keeps the facts of the shell files of all roots. It is safe for concurrent use.
type Index struct{ /* unexported */ }

func NewIndex() *Index

// Exclude names the files that are never opened. When ctx is over it may say yes to every file; the
// index then answers with the error of ctx.
type Exclude func(ctx context.Context, rel string) bool

// Open returns the server of one lens. It opens nothing yet and needs no release.
func (x *Index) Open(git Git, root string, exclude Exclude) *Handle

// Handle implements lens.Server. Its methods can run at the same time.
type Handle struct{ /* unexported */ }

// Error says why the index has no answer. Its text holds no source text.
type Error struct{ /* unexported */ }

func (e *Error) Error() string
```

In `internal/lens/lang.go`:

```go
type Provider interface {
	Acquire(ctx context.Context, lang lsp.Language, root string, exclude shell.Exclude) (srv Server, release func(), warm bool, err error)
}

// Servers hands out the shell index for shell files and a server of the pool for the others.
type Servers struct {
	Pool  *lsp.Pool
	Shell *shell.Index
	Git   shell.Git
}
```

In `internal/nofollow`:

```go
const MaxSize = 2 << 20

func Clean(name string) (rel string, ok bool)
func Root(name string) (*os.File, error)
func Dir(root *os.File, rel string) (*os.File, error)
func Open(dir *os.File, name string) (File, error) // a regular file of at most MaxSize
func (f File) Stamp() Stamp                        // comparable: device, inode, size, mtime, ctime
func (f File) Read(buf []byte) ([]byte, error)
func (f File) Close()
func Exhausted(err error) bool

// Opener opens files by their path below root and keeps the last directory open. It is for one
// goroutine and does not close root.
type Opener struct{ /* unexported */ }

func NewOpener(root *os.File) *Opener
func (o *Opener) Open(rel string) (File, error) // the error of the directory or of the file
func (o *Opener) Close()
```

| File                                         | Change                                                                                                                                                    |
| -------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `internal/backend/shell/index.go`            | new: `Index`, `Handle`, `Error`, the bounds, the cache                                                                                                    |
| `internal/backend/shell/load.go`             | new: the files of a root, the workers, the places for parses                                                                                              |
| `internal/backend/shell/facts.go`            | new: parse, extraction, positions                                                                                                                         |
| `internal/backend/shell/answer.go`           | new: the definitions of a use, the methods of `lens.Server`                                                                                               |
| `internal/nofollow/`                         | new: what `internal/backend/search/open.go` held, exported, with its tests                                                                                |
| `internal/backend/search/`                   | `open.go` goes; the package uses `nofollow`. Behavior and results do not change                                                                           |
| `internal/lens/lang.go`                      | `Provider` and `Servers` as above; `PoolProvider` goes; the fallback of section 9                                                                         |
| `internal/lens/languages.go`                 | `languages` carries `exclude` and passes it to `Acquire`; `unsupported` refuses only `implementations` for shell files                                    |
| `internal/lens/diff.go`                      | `changedSymbols` sets `exclude`; the comment of `enclosing` no longer names the shell server                                                              |
| `internal/anchor/anchor.go`                  | `wordIndex`: in a file whose language is `lsp.Shell`, `$` is no part of a word. For other files nothing changes                                           |
| `internal/backend/lsp/language.go`           | `Languages()` returns `TypeScript` and `Go`. `Shell` and its two extensions stay for `LanguageOf`                                                         |
| `internal/backend/lsp/client.go`, `watch.go` | `Spec.OpenChanged` and the code behind it go                                                                                                              |
| `internal/daemon/langserver.go`              | both `case lsp.Shell` go                                                                                                                                  |
| `internal/daemon/server.go`                  | `Daemon` holds one `*shell.Index`, made in `New`. `newLoadedConfig` builds `lens.Servers` with the pool, the index and the `ExecGit` of the configuration |
| `internal/config/schema.go`                  | `explore.lsp.shell.package` goes                                                                                                                          |
| `internal/api/api.go`                        | the comment of `LSPInstance.Language` names `typescript` and `go`                                                                                         |
| `.golangci.yml`                              | two depguard rules like those of Betterleaks: only `internal/backend/shell` imports `mvdan.cc/sh`, and that package only `mvdan.cc/sh/v3/syntax`          |
| `THIRD_PARTY_NOTICES.md`                     | the module, its version, its copyright line and the text of its BSD-3-Clause license                                                                      |

1. `Servers.Acquire` for `lsp.Shell` returns `Shell.Open(Git, root, exclude)`, a non-nil `release` that does nothing, `warm = true` and no error. It does not touch the pool. For another language it behaves as `PoolProvider` did and ignores `exclude`.
2. `exclude` is nil when `Params.Classes.C3` is empty. Otherwise it is true when `dataclass.Rules{C3: …}.OfUntil(rel, stop)` gives `dataclass.C3`, where `stop` is true once the context is over. `runLanguage` and `changedSymbols` set it. `openSearch` does not change.
3. The index survives a reload of the configuration. It does not keep the daemon from its idle exit, and `/v1/status` does not show it.
4. `internal/backend/shell` does not import `internal/projcfg` and does not import `internal/backend/search`.
5. `nofollow.Openat` is a variable that is `syscall.Openat`; only tests change it.
6. `search.readFile` stays as a function that calls `Open`, `Read` and `Close`. The `opener` of the search is replaced by `nofollow.Opener`; the search hands its errors to `tree.unread`.

## 2. Files of the index

1. The names are the `files` of `Listing` for the root. `repos` are not used and no directory is walked: files in submodules and nested repositories are not in the index.
2. A name stays when its language is `lsp.Shell` and `nofollow.Clean` accepts it: it is cleaned, local, not `.`, without a component `.git`, valid UTF-8 and at most 4,096 bytes long. Duplicates are removed.
3. Hidden files, files below hidden directories, and files that `.ignore` or `.rgignore` hide are in the index.
4. `exclude` is asked for every name before the file is opened and before cached facts are used. A file for which it is true does not exist for this handle.
5. A link at any component, a file that is no regular file, one above 2,097,152 bytes, a missing or unreadable one, and one that does not parse are left out without a hint.
6. A file that a request names in its position or path is read although the list does not hold it. Steps 4 and 5 hold for it, but lead to the errors of section 9. An answer for it covers that file and the files of the index.
7. `source` and `.` never cause an open. Their path only picks among the files that the handle has.

## 3. Reading a file

1. The bytes of a file are parsed as Bash (`syntax.LangBash`). When that fails, the same bytes are parsed once more as POSIX (`syntax.LangPOSIX`). When that fails too, the file does not parse. The error of a context ends the work and starts no second try. Extension and first line are not looked at for this.
2. Every try uses a new `syntax.Parser` without `KeepComments`, and `StmtsSeq`. The facts are taken from each statement, then its tree is dropped. An error at any statement discards all facts of the try.
3. The reader that the parser gets returns the error of the context once it is over.
4. **Names** are copied. A name is plain when it is one of these: one literal without a backslash; one quoted string, `'…'` or `"…"` without `$` in front, that holds only such a literal. It is no name when `ValueEnd.Offset()` minus `ValuePos.Offset()` differs from its length, or when it is longer than 256 bytes. One byte more is no difference when it is the `\r` of a `\r\n` behind the name: the parser skips that byte but counts it, and scripts with such line ends keep all their names.
   **The body of a function** is its first statement only. The parser puts the commands behind `&&`, `||`, `|` and `|&` into the body too (`f() { a; } && g` is one body `{ a; } && g`); they run where the function is defined. So of a `BinaryCmd` as body only the leftmost statement belongs to the function; every right side, a function defined there included, belongs to what stands around the function, and the last line of the function is that of its leftmost statement.
5. **Here-documents.** A `Redirect` of `<<` or `<<-` whose `Hdoc` is nil and whose `ClosePos` is not valid has no body yet. The walk puts it into a queue, with the function around it. After every statement the entries at the front of the queue are taken off as long as their body has arrived (`Hdoc` is set or `ClosePos` is valid), and `Hdoc`, if set, is walked with that function. This walk follows all rules of this section and can add to the queue. At the end of the file the queue is gone through until it is empty; an entry without a body is skipped. The word behind `<<` holds no use.

### Uses

| Fact                | From                                                                                                                                                                                                                                                                                                                                                              |
| ------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| call                | the first word of a simple command, when it is plain; the action of `trap`, see below                                                                                                                                                                                                                                                                             |
| expansion           | the name in a parameter expansion, but not the start of names in `${!pre*}` and `${!pre@}`; a bare name, when it is no assignment by the next row, in `$(( ))`, `(( ))`, `let`, the head of a C-style `for`, the offset and length of `${s:o:1}`, and on both sides of `-eq`, `-ne`, `-lt`, `-le`, `-gt`, `-ge` in `[[ ]]`. A bare word in an array index is none |
| assignment          | `NAME=`, `NAME+=`, `NAME[i]=`, also in front of a command; the variable of `for` and `select`; the left side of an assigning operator and the operand of `++` and `--` in arithmetic                                                                                                                                                                              |
| further declaration | a name in `readonly`, `export`, `declare`, `typeset` or `local` that is not a definition by the rules below                                                                                                                                                                                                                                                       |
| `source` path       | the first argument of `source` or `.` behind an optional `--`, when it is plain                                                                                                                                                                                                                                                                                   |

1. `trap`: options and `--` are skipped. When at least two arguments are left, the first one is the action, and a call when it is plain and not `-`. No other argument is a call.
2. `command` and `builtin`: their options are skipped, but behind an option that holds `v` or `V` nothing is read, because it only describes the words. When the next word is `trap`, `source` or `.`, that command is read as if it stood alone. Any other word behind them is no call.
3. `readonly`, `export`, `declare`, `typeset` and `local` are no calls. They are read as `DeclClause` and, in POSIX mode, as a plain command, with the same result.
4. Names in the text of `eval`, names built at run time, and names that are arguments of other commands (`read`, `unset`, `printf -v`, `[[ -v x ]]`, `export -f`) are no uses.

### Definitions

1. **Function:** every declaration `f()`, `function f` and `function f()`, with its name, first and last line and the function around it.
2. **Local declaration:** a name in `local`, `declare` or `typeset` without an option that holds `g`, inside of a function. It belongs to the innermost function around it. The first one per name and function is the definition.
3. **Global declaration:** outside of functions a name in a command that only assigns; a name in `readonly` or `export` anywhere; a name in `declare` or `typeset` outside of functions or with an option that holds `g`, and `local` with such an option. The first one per name and file is the definition.
4. The variable of a loop and an assignment in front of a command are no declarations.
5. With an option that holds `f`, `F` or `p`, the declaring commands declare nothing.
6. `readonly x` and `export x` in a function that has a local declaration of `x`, or inside of such a function, name the local variable, wherever in the function the local declaration stands. They are no global declaration.

### After the parse

1. **Numbers of functions.** The walk keeps for each function the one around it. After the parse the functions are numbered in preorder of that tree, by passes over the list without recursion. Each function has its own number and the last number inside of it; function A lies inside function B when the number of A lies in the range of B.
2. **Local variables.** For each name, the local declarations and the variable uses are sorted by the number of their function. One pass with a stack of the open declaring functions gives each use the innermost function around it that declares the name locally, or none. The use keeps that result. Each declaration and each use is touched once. Only then rule 6 above is applied and the first global declaration per name is chosen.
3. **Last line.** The end of a function or declaration is the furthest end inside of it, taken from the position fields of the nodes: `ValueEnd`, `Right`, `Rbrace`, `Rparen`, `FiPos`, `DonePos`, `Esac`, with the length of the closing word. `End()` and `Pos()` are not called on a node that has children. A here-document body counts to the function around it, also when it arrives late and when it is empty. Its last line is that of the closing word, from `ClosePos` when that is valid, otherwise that of the end of the body. One pass from the last function to the first hands each end on to the function around it. The last line is that of the last character in front of the end.
4. **Positions** come from `Offset()` only, never from `Line()` or `Col()`. The facts are sorted by offset, and one pass over the bytes turns them into 0-based lines and UTF-16 columns with the rule of `lsp.UTF16Col`.
5. The facts are complete then and never change. They hold no source text.

## 4. Loading

1. A handle lists and loads the files of its root at its first request for `Definition`, `References`, `Incoming` or `Outgoing`, and uses that state until it ends. Requests at the same time wait for one load, each with its own context. A failed load is not kept; the next request loads again.
2. `DocumentSymbols` reads its one file and lists nothing. It takes facts that the handle has already.
3. No slot of `explore.limits.search` is taken.
4. Four workers take the files in order. For each file a worker opens it, takes the stamp from `Fstat` on the handle, and looks into the cache. With an equal stamp and trusted facts (section 7) it closes the file and uses them.
5. Otherwise it reads the bytes and closes the file. After that it waits for its places in this order: for a file above 262,144 bytes the one place for large files, then one of the places of its load (half of the places of the process), then a place of the process. Every wait ends with the context.
6. With the places it looks into the cache once more by rule 4, and otherwise does all work of section 3. Then it gives the places back.
7. The facts of each file go into the cache as soon as they are complete, also when the load fails or ends later. A file that does not parse is stored as such with its stamp.
8. No lock is held during a git call, an open, a read, a parse or an answer.

## 5. The definitions of a use

For a call of a function `f` in file A:

1. **Level 1:** all functions `f` in A.
2. **Level 2:** otherwise step 1 are the files that A reads with `source`, step 2 those that these read, and so on, each file once and without A. The first step that holds a function `f` answers with all functions `f` in the files of that step.
3. **Level 3:** otherwise all functions `f` in the files of the index.

A path in `source` is looked up relative to the directory of the file that holds it, then relative to the root; the first file the handle has counts. An absolute path counts when it lies below the root. Otherwise the path leads to no file. A step that would bring the files of level 2 above 64 is left out with all later steps, and level 3 answers.

For a variable `x` in file A:

1. When the use names a local variable (section 3): the first local declaration of `x` in that function.
2. Otherwise the three levels, with global declarations in place of functions.
3. Otherwise the first assignment of `x` in A that names no local variable. When there is none, the use has no definition.

All answers use this rule. A use is in `References` of a definition exactly when that definition is in `Definition` of the use, except for the places that are definitions themselves.

The level is computed once per file and name, the files of level 2 once per file and handle, the list of definitions by name once per handle. Level 3 is kept as "every other file" and never as a list per use. No list of definitions is built per use.

## 6. Answers

**The name at a position:** the use or definition on that line with start column ≤ position < end column. Otherwise the first function or global declaration that starts on that line, when the position lies between the start of the declaration (the word `function`, the declaring command such as `export`, else the name) and its name, or on the blanks at the beginning of the line directly in front of that start; a position on another word, in front of the declaration or behind the name, names nothing. Otherwise there is no name, and the answer is empty without an error.

| Method            | Answer                                                                                                                                                                                                                                                                         |
| ----------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `DocumentSymbols` | functions with `Kind` 12 and global declarations with `Kind` 13, sorted by their start, so parents come before children. `Depth` is the number of functions around the symbol. `Line` and `EndLine` are its first and last line, `SelLine` and `SelChar` the start of the name |
| `Definition`      | the definitions of the name by section 5; for a definition of a function, all functions of that name in the file (level 1); for a definition of a variable, that one. `Line` is the line of the name, `EndLine` the last line of the function or of the declaration            |
| `References`      | for a function its calls, for a variable its expansions, assignments and further declarations, whose definitions include one of those that `Definition` gives. Definitions are left out. When `Definition` gives none, all such uses of the name that have none either         |
| `Incoming`        | for each call that `References` gives, the innermost function around it, once: its name, path and line of the name. For a call outside of functions the script: `Name` is the base name of the file, `Line` is 0. For the name of a variable the answer is empty               |
| `Outgoing`        | for each call whose innermost function is one of the functions that `Definition` gives, the definitions of that call, each once. Calls without a definition are left out. For the name of a variable the answer is empty                                                       |
| `Implementation`  | an error; `unsupported` answers such a lens before                                                                                                                                                                                                                             |

1. `Definition`, `References`, `Incoming` and `Outgoing` are sorted by path and line. The paths are absolute, below the root.
2. In a list of calls a script is the entry with `Line` 0 and the base name of `Path` as `Name`. Path, line and name together identify a caller. A script has no callers.
3. The context is looked at once more before an answer is returned. When it is over, its error is returned and nothing else.

## 7. Cache and freshness

1. One map from root and path to an entry with facts and stamp, one mutex, one list by last use. New facts replace the entry of their path. A use moves the entry to the front.
2. The estimate of an entry covers all its facts, its part of the lists that a handle derives, and the bytes of its names, its `source` paths and its path. It is not below the measured heap by more than a factor of two.
3. When the cache is above 134,217,728 bytes, entries are dropped from the end of the list until it is not. This never fails a load: a handle keeps its own pointers.
4. One timer for the index, armed while there are entries, drops entries unused for ten minutes.
5. The bound of 67,108,864 bytes counts the facts that one handle uses. Facts of other files, listed or not, do not count.
6. **Stamp:** device, inode, size, modification time and change time, from `Fstat` before the read. Facts are current when the stamp is equal in all parts.
7. **Trusted:** facts are taken from the cache only when their change time was more than two seconds before or more than two seconds after the time of their open. Other facts serve the handle that read them. The modification time has no part in this.

## 8. Removal

- `lsp warm` and `doctor` go through `lsp.Languages()`: `lsp warm` has no line for shell, `doctor` no check `lsp.shell`.
- The daemon and `aidevassist config` refuse `explore.lsp.shell.package` with `unknown key`. `install/install.sh` finds such a key and removes it after a question or with `--yes`; the code for this exists and does not change.

## 9. Error handling

| Case                                                                       | Result of the index                                                                                                                                                            |
| -------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| the context is over, in any phase                                          | the error of the context (`errors.Is` with `ctx.Err()`), no `*shell.Error`                                                                                                     |
| the named file does not parse                                              | Error `shell syntax error in <file>`                                                                                                                                           |
| the named file is C3, a link, no regular file, too large or cannot be read | Error `cannot read <file> for the shell index`                                                                                                                                 |
| another file does not parse or cannot be read                              | left out, no log line                                                                                                                                                          |
| more than 20,000 shell files                                               | Error `more than 20000 shell files`                                                                                                                                            |
| more than 67,108,864 bytes in them                                         | Error `the shell files hold more than 64 MiB`                                                                                                                                  |
| more than 67,108,864 bytes of facts for one handle                         | Error `the shell index needs more than 64 MiB`                                                                                                                                 |
| more than 20,000 symbols in an outline                                     | Error `more than 20000 symbols in <file>`                                                                                                                                      |
| more than 50,000 results                                                   | Error `more than 50000 places`                                                                                                                                                 |
| `Listing` fails                                                            | Error with the text of `Listing`, which starts with `git ls-files: `                                                                                                           |
| the root cannot be opened, for another reason than that of the next row    | Error `cannot open the root for the shell index`                                                                                                                               |
| no file handle or no memory left (`EMFILE`, `ENFILE`, `ENOMEM`)            | Error with the text of the system error; the load ends                                                                                                                         |
| panic in a worker, the parser, the walk or an answer                       | Error `internal error of the shell index`; recovered in its own goroutine and logged with its stack. Places and file handles are given back, facts of that file are not stored |

`<file>` is the path relative to the root.

In `internal/lens`:

1. `runLanguage` and `outline` treat a `*shell.Error` like the deadline of a server today: they call `fallback` with `fresh(res)` and the error. The gap of `definition` and `references` is `language server unavailable: <text>; showing text matches`, cut to the length of a gap, with status `partial` when there is a hit.
2. An outline then lists the declaration lines of the file. Callers and callees go on to the code graph through `graphAfterLanguageServer`, when there is one.
3. Any other error of a server stays status `error`.
4. `changedSymbols` takes the declaration lines, as for every cause today.

## 10. Tests

The move to `internal/nofollow` is a commit of its own, first. The tests of `open.go` move with it, and the tests of the search check what they did before.

### `internal/backend/shell`

- **First:** outline, definition across files, references, as in the live tests of the former server.
- **Uses and definitions,** a table with every row and rule of section 3: calls in a pipe, `$( )`, backquotes, `<( )`, a `case` branch, a here-document and `coproc`; `trap` with a name, a quoted name, a longer text, `-` and `--`; `command`, `builtin`, `command trap`; every form of assignment and declaration, inside and outside of functions, read as Bash and as POSIX, with `-g` and `-f`, `declare -gA map` and `declare -gx X=1` in a function; `local x; export x`, the same with `readonly`, and with the local declaration behind; arithmetic, `${s:o:1}`, `-eq` in `[[ ]]`, a word in an array index; `((`, `let`, `time` and `coproc` below `#!/bin/sh`; a file that only POSIX mode accepts; nested functions; a name with an escaped line break; names of 256 and 257 bytes.
- **Here-documents,** with a call and an expansion in the body: `cat <<E; g`, `cat <<E & g`, two on one line, one inside of a function followed by `; g`, an empty body, one that the end of the file ends, a quoted delimiter (no uses), one in a `$( )` in the body of another; one that a backquote ends without a body, followed by `cat <<F; g` with a call in its body (found); `f() { local x; cat <<E; }; g() { :; }` with `$(h() { echo $x; }; h)` in the body: `h` lies inside `f` and `$x` is the local variable of `f`.
- **Last line:** bodies of `{ }`, `( )`, `if`, `while`, `for`, `case` and `(( ))`, redirects over two lines, a here-document with and without `; g` behind the function (both end at the line of the closing word), one with an empty body (the same), one that the end of the file ends (the end of the body), nested functions on one line.
- **Positions:** characters outside ASCII and outside the BMP in front of a name, `\r\n`, line 262,144, column 16,384; a position on `function`, `readonly`, `export`, `declare`, `typeset` and in a comment. For every symbol and use of `install/install.sh` the text at the position is the name.
- **Definitions of a use:** the same name in two files; `source` directly, over two files, in a cycle, with `..`, absolute, out of the root, with 64 files and one more; a local and a global variable of one name; `f(){ local x; x=1; }; g(){ echo $x; }` (none for the last one); a name without a definition.
- **Callers and callees:** nested and recursive functions, a function with the name of a command, one defined twice (`Definition` gives both, `Outgoing` covers both), calls outside of functions, a function on line 1 next to calls outside of functions.
- **Reference implementation:** over random small roots every answer equals that of a plain one in the test that builds the list of definitions for each use.
- **This repository:** all shell files parse; `install/install.sh` has 82 functions; the only caller of its `cleanup` is `fetch_release`; the exact inverse of section 5 holds for every call.
- **Files:** hidden, hidden by `.ignore`, ignored, untracked, unmerged, in a submodule, a link to a file and to a directory, a named pipe (within a deadline), 2,097,152 and 2,097,153 bytes, empty, broken, broken in the last line, invalid UTF-8, named but not listed. A root that is missing or is no directory gives `cannot open the root for the shell index`, for an outline and for a request about the whole root (with a `Git` that still lists files).
- **C3:** an `inotify` watch for `IN_OPEN` sees no opening of a C3 file that is named, listed, behind a link or the target of `source`, while it sees that of a normal file. Two handles on one root with different patterns: facts that the first one loaded are in no answer of the second.
- **Freshness:** two edits of equal size at once; a renamed file of equal size and time over another; a restored modification time; a deleted and a new file; an unchanged trusted file is not read again, also with a modification time in the future; a change time just now and one in the future; a file that is written between `Fstat` and the read (the next lens reads it again); a clock that was set back between two changes (the second change is noticed). The clock is a variable for the test.
- **Bounds:** every bound with a lowered value and its exact result. A context that ends at each of its looks: always its error, and the next call works.
- **Sessions:** while the parses of root A stand still, a lens on root B and an outline on root A answer. While all opens of root A hang (`nofollow.Openat`), no place is taken and root B answers. A lens that waits for a place ends with its context. After a load that was cut off, files already parsed are not parsed again. Two lenses that want one file while its parse waits for a place parse it once.
- **Cache:** the longest unused file goes first; a root larger than the lowered bound loads completely and answers right; an outline works in a root above every bound; facts of deleted files count for no handle; the timer drops the unused and keeps the rest; the estimate against the measured heap.
- **Panics:** an `Exclude` and a reader that panic, in a worker and in the goroutine of the request: Error, no place or file handle stays taken, the next lens works.
- **Hostile files of up to 2 MiB,** each within a deadline, and with a time that does not grow faster than the input: nesting at the limit of the parser, chains (`a | b | …`, `1+1+…`, `a=a=a`, `- - - a`, `time time …`, `[[ ! ! … a ]]`, `f() g() h() …`), one line of calls, one line of here-documents, assignments; 77,000 `local aN;` in the outermost of 4,999 functions inside each other with `export aN;` in the innermost, and the same with `$aN`. A context that ends during the work after the parse ends it, and the places come back.
- **Hostile roots,** for each of `Definition`, `References`, `Incoming` and `Outgoing`: one name that every file defines and uses; files that all read each other; 4,999 functions inside each other with a use of a local variable in each (the test asserts that the file is in the index); a function with calls to 100,000 names. Twice the root takes about twice the time, and the end of the context ends the answer.

### Other packages

- `internal/nofollow`: the moved tests; `Opener`; `FD_CLOEXEC` on every handle; no handle left after an error at each open.
- `internal/lens`: a `*shell.Error` leads to the fallback with the exact gap, another error stays `error`; callers and callees of a shell file are answered; `TestShellHasNoCallHierarchy` checks `implementations` instead; `Servers` with a nil pool serves a shell file; `exclude` reaches `Acquire`; the fakes take the fourth parameter.
- `internal/anchor`: `wordIndex` with `$NAME` in a shell file (found) and in a TypeScript file (as before).
- `internal/backend/lsp`: `Languages()`; the tests of `OpenChanged` go.
- `internal/daemon`: outline, definition and callers of a shell file with `explore.bin.npx` set to a missing path; `warm` is true on the first call, `lspStarts` stays 0, `lsp` in the status stays empty; a reload keeps the index. The shell cases of `langserver_test.go` go.
- `internal/doctor`, `cmd/aidevassist/lsp_test.go`: the npx cases use TypeScript; there is no check `lsp.shell`; `lsp warm` calls npx for one package.
- `install/test/install.bats`: an upgrade with `explore.lsp.shell.package` in the configuration names the key and ends with exit 3; with `--yes` it removes the key and ends with 0.

### Live test

A foreground daemon with an empty npx cache and no network, and a real stdio MCP session on this repository:

1. The outline of `install/install.sh`, the definition, the references and the callers of `config_check` are answered with `via: "lsp"`.
2. The answers are compared with those of the installed release. Callers are compared with the answer of its code graph, because its shell server has none.
3. A file with a syntax error gives the fallback with its gap.
4. The new installer runs over an installation of the previous release that has `explore.lsp.shell.package` in its configuration.

## 11. Documentation

- `docs/specs/shell-index.md`: status implemented; corrected in the places of the table in the design; the measured numbers.
- `docs/external-programs.md`: step 3 done; `bash-language-server` no longer among the started programs; the measured row.
- `docs/handover.md`: row 3 done; an entry under "Done".
- `docs/specs/call-graph.md`: how a script and a function on line 1 are told apart (path, line and name), and that a script ends the walk.
- `docs/explore.md`: the open row "step 3"; the upstream row and the sentence about Node.js; the diagram and the package table; the languages in §7.4; the caches in §7.7; the routing row for a language without call hierarchy; in §8.2 the rows "Changed files", "Binaries" and "Fallback"; the sample configuration; the checks of `doctor`; the tests row.
- `docs/daemon.md`: step 5 of the explore call; the sentence that language servers read C3 files holds no longer for shell files.

## 12. Acceptance criteria

1. In `services/aidevassist`: `go vet ./...`, `go test -race ./...` and `golangci-lint run` pass.
2. `shellcheck install/install.sh .github/scripts/*.sh`, `bats install/test`, `pnpm lint` and `pnpm -r test` pass.
3. `git grep -n 'bash-language-server' -- services install .github units` has matches only in tests that check the removal.
4. `git grep -nE 'lsp\.shell' -- services install .github units` has matches only in tests that check the removal.
5. `git grep -nE 'OpenChanged|PoolProvider' -- services` has no match.
6. `aidevassist config set explore.lsp.shell.package x` fails with `unknown key`; `aidevassist doctor` prints no line `lsp.shell`; `aidevassist lsp warm` prints no line that starts with `shell`.
7. `git grep -n 'mvdan.cc/sh' -- services` has matches only below `services/aidevassist/internal/backend/shell/`, in `go.mod`, `go.sum` and `.golangci.yml`. `go.mod` requires `mvdan.cc/sh/v3 v3.15.0` without `// indirect`. The pull request names every other version that changed.
8. In `services/aidevassist`: `go list -f '{{.Imports}}' ./internal/backend/shell` has neither `os/exec` nor `internal/projcfg` nor `internal/backend/search`.
9. `git diff --stat origin/main...HEAD -- plugins install/install.sh units .github` is empty.
10. The callers of `config_check` in `install/install.sh` are exactly `configure_repair` and `configure_missing`, with status `resolved`, on a daemon without `codebase-memory-mcp`.
11. `git grep -n 'mvdan.cc/sh' -- THIRD_PARTY_NOTICES.md` has a match, and the license text stands below it.
12. The live test passes. The pull request says what it did and showed, and explains each difference to the installed release.
13. The pull request states the time of the first and of the second lens on this repository and on one with at least 500 shell files, and how much the binary grew.
14. The description of the pull request says that a configured `explore.lsp.shell.package` is refused until the installer or `aidevassist config unset` removes it.

## 13. Known limits

- A name that many scripts define and that do not read each other has several definitions.
- A `source` with a path built at run time, or of a file without `.sh` or `.bash`, is not followed.
- A function with the name of a command can get callers in other files that mean the command.
- A file that does not parse, or is too large, is missing in the answers without a hint, unless the lens names it. The parser refuses some files that bash accepts.
- A root above a bound has no definitions, references, callers or callees from the index, and nothing in the repository changes that. Its outlines work.
- When every lens at once works on its own hostile root, the index can need about 1.2 GB with the default of `explore.limits.lenses_global`. It goes back to at most 128 MiB when the lenses end, and to nothing ten minutes later.
- A hostile file of 2 MiB can hold a place for a parse for two to three seconds.
- A file system that hangs blocks the workers of its load, and with them the lens and its slot of `explore.limits.lenses_global`. It takes no place for a parse.
- A network file system that answers `Fstat` from its cache, or whose clock is off by more than two seconds, can hide a change for a while.
- Lenses that find the same file changed at the same moment can parse it twice.
- A function that has the name of its file and stands on line 1 is taken for the script in a list of callers.
