# Design: shell index in the process

Step 3 of `docs/external-programs.md`, from the accepted specification `docs/specs/shell-index.md` ("the spec" below). Go paths without a prefix are relative to `services/aidevassist/`. "The parser" is package `syntax` of `mvdan.cc/sh/v3` v3.15.0.

## Goal

- The language lenses of `.sh` and `.bash` files are answered in the daemon by a new package `internal/backend/shell`. No `bash-language-server` starts any more.
- `callers` and `callees` work for shell files. Step 4a can walk them through `lens.Server`.
- The index lives in the process that serves every session. Every loop, read and parse therefore has a bound with a defined result, and no repository can hold up the lenses of another one.
- `explore.lsp.shell.package` and the shell server leave the configuration, `lsp warm`, `doctor`, the tests and the documentation.

## Non-goals

- Steps 4a, 4b and 5. `impact`, and callers or callees deeper than one hop, still ask the code graph.
- `.bats` files, which stay with the declaration scan, and shell scripts without an extension.
- Names built at run time, the text of `eval`, and scripts started as programs (`./x.sh`, `bash x.sh`).
- Names passed as arguments: `read x`, `unset x`, `printf -v x`, `[[ -v x ]]`, `export -f x`.
- An alias or a migration path for the removed key, or a configuration key for a bound of the index.
- Showing the index in `/v1/status`.
- Rewriting history: `docs/build/**` and `development/explore-training/results/**` stay as they are.

## Where the code or the shell contradicts the spec

| #   | Spec                                                               | Found                                                                                                                                                                                                                                       | Consequence                                                                                                                                                                                          |
| --- | ------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 1   | the lenses do not change                                           | `unsupported` in `internal/lens/languages.go` refuses callers and callees for shell files, and `TestShellHasNoCallHierarchy` pins that                                                                                                      | it refuses `implementations` only                                                                                                                                                                    |
| 2   | a file that does not parse: the lens falls back to the text search | `runLanguage` and `outline` fall back only when no server can be had or its time is up. Any other error of a `Server` method ends as status `error`                                                                                         | a typed error, `*shell.Error`, leads to `fallback` as well. The gap reads `language server unavailable: shell syntax error in <file>; showing text matches`                                          |
| 3   | files without C3; the provider hands the index out                 | `Provider.Acquire(ctx, lang, root)` does not know the C3 patterns. They belong to a call: a project file can add some                                                                                                                       | `Acquire` gets a fourth parameter `exclude`                                                                                                                                                          |
| 4   | `References`: the calls or expansions **and the definitions**      | `(*Client).References` asks without the declaration, `docs/explore.md` §8.2 promises that, and each hit has the role `reference`                                                                                                            | **changed:** the definitions are left out, as for every other language. The lens `definition` has them. Step 4a, which walks on from the references of a variable, would take a definition for a use |
| 5   | the arguments of `trap`, `command` and `builtin` count as calls    | `command name` and `builtin name` run a command or builtin and skip functions; that is what they are for. In `cd() { command cd "$@"; }` the spec would report a function that calls itself. The other arguments of `trap` are signal names | **changed:** of `trap` only the action counts. `command` and `builtin` are looked through for `trap`, `source` and `.` (`command trap cleanup EXIT`); any other name behind them is no call          |
| 6   | the first word when it is a plain literal                          | `trap 'cleanup' EXIT` and `"run" x` name a function too: quotes without an expansion inside change nothing                                                                                                                                  | a word counts when it is one unquoted literal without a backslash, or one quoted string that holds only such a literal                                                                               |
| 7   | variables declared with `declare`                                  | inside a function `declare` and `typeset` without `-g` make a local variable, as `local` does, which the spec leaves out                                                                                                                    | they are not in the outline and define the name inside that function only. `typeset` counts like `declare`                                                                                           |
| 8   | `sh`, `dash`, `ash` as POSIX                                       | in POSIX mode the parser takes `((`, `let`, `time` and `coproc` for something else **without an error** (probed), and it refuses `function f`, `[[` and arrays, which scripts with `#!/bin/sh` use where `sh` is bash                       | **changed:** every file is read as Bash, and once more as POSIX only when that fails                                                                                                                 |
| 9   | extension and first line choose the dialect                        | with one order for all files they decide nothing                                                                                                                                                                                            | neither is looked at. In POSIX mode `export X=1` is a plain command and not a `DeclClause`, so the index reads the declaring builtins in both forms                                                  |
| 10  | one definition in the same file, then one in a file it reads       | a function can be defined twice in a file, in the branches of an `if`                                                                                                                                                                       | each level answers with all definitions it holds                                                                                                                                                     |
| 11  | parsed again when size or modification time changed                | the same size within the same clock tick, `mv` of a file with equal size and time, and `touch -r` go unnoticed                                                                                                                              | the stamp also holds the inode and the change time, see [Freshness](#freshness)                                                                                                                      |
| 12  | no idle limit                                                      | the memory of a root nobody asks about any more would stay until the daemon ends                                                                                                                                                            | facts that no lens used for ten minutes are dropped. Nobody sees it: `warm` stays true                                                                                                               |
| 13  | the parser gives positions                                         | `Pos.Line` and `Pos.Col` are 0 after line 262,143 or column 16,383, both possible in 2 MiB                                                                                                                                                  | only `Pos.Offset` is used; the index counts lines and columns itself                                                                                                                                 |
| 14  | not mentioned: a `$` in front of a name                            | `wordIndex` in `internal/anchor/anchor.go` takes `$` for a part of the word, as in JavaScript. A line with `$VERSION` therefore does not name `VERSION`                                                                                     | in a shell file `$` is no part of a word                                                                                                                                                             |
| 15  | the live test compares callers with the installed release          | the installed release refuses callers for shell files and asks the code graph                                                                                                                                                               | the comparison for callers is with that answer                                                                                                                                                       |

`docs/specs/shell-index.md` is corrected in these places in the same pull request.

## Approach

### Components

| File                                         | Content                                                                                                                                                          |
| -------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `internal/backend/shell/index.go` (new)      | `Index`, `Handle`, `Error`, the bounds, the cache over all roots                                                                                                 |
| `internal/backend/shell/load.go` (new)       | the files of a root, the workers, the places for parses                                                                                                          |
| `internal/backend/shell/facts.go` (new)      | parse, extraction of the facts of one file, positions                                                                                                            |
| `internal/backend/shell/answer.go` (new)     | which definition, and the methods of `lens.Server`                                                                                                               |
| `internal/nofollow/` (new)                   | what `internal/backend/search/open.go` holds today, exported, with its tests                                                                                     |
| `internal/backend/search/`                   | uses `nofollow`; behavior unchanged                                                                                                                              |
| `internal/lens/lang.go`                      | `Provider.Acquire` with `exclude`; `PoolProvider` becomes `Servers`; the fallback of row 2                                                                       |
| `internal/lens/languages.go`, `diff.go`      | `languages` carries `exclude`; `unsupported`; the comment of `enclosing`                                                                                         |
| `internal/anchor/anchor.go`                  | `wordIndex`, row 14                                                                                                                                              |
| `internal/backend/lsp/language.go`           | `Languages()` returns TypeScript and Go, the languages with a server process. `Shell` stays for `LanguageOf`                                                     |
| `internal/backend/lsp/client.go`, `watch.go` | `Spec.OpenChanged` goes: only the shell server used it                                                                                                           |
| `internal/daemon/langserver.go`              | both `case lsp.Shell` go                                                                                                                                         |
| `internal/daemon/server.go`                  | one `*shell.Index` in `Daemon`, next to `pool`; `newLoadedConfig` hands it to `lens.Servers`                                                                     |
| `internal/config/schema.go`                  | the key goes                                                                                                                                                     |
| `internal/api/api.go`                        | the comment of `LSPInstance.Language`                                                                                                                            |
| `.golangci.yml`                              | a depguard rule like that of Betterleaks: only `internal/backend/shell` imports `mvdan.cc/sh`, and of it only `v3/syntax`. Other packages of the module run code |
| `go.mod`, `go.sum`, `THIRD_PARTY_NOTICES.md` | the module and its BSD-3-Clause notice, which ships in the release archive                                                                                       |

`lsp warm` and `doctor` go through `lsp.Languages()`, so they lose the shell server without a change of their own. `install/install.sh`, `.github/`, `units/` and the pins do not name the server and do not change. No file of a plugin changes, so there is no version bump.

### Interfaces

```go
// package shell

// Git lists the files of a working tree; projcfg.ExecGit implements it.
type Git interface {
	Listing(ctx context.Context, dir string) (files, repos []string, err error)
}

// Index keeps the facts of the shell files of all roots. It is safe for concurrent use.
type Index struct{ /* … */ }

func NewIndex() *Index

// Exclude names the files that are never opened. When ctx is over it may say yes to every file; the
// index then answers with the error of ctx.
type Exclude func(ctx context.Context, rel string) bool

// Open returns the server of one lens. It opens nothing yet and needs no release.
func (x *Index) Open(git Git, root string, exclude Exclude) *Handle

// Error says why the index has no answer. Its text holds no source text.
type Error struct{ /* … */ }

// package lens

type Provider interface {
	Acquire(ctx context.Context, lang lsp.Language, root string, exclude shell.Exclude) (srv Server, release func(), warm bool, err error)
}

// Servers hands out the shell index for shell files and a server of the pool for the others.
type Servers struct {
	Pool  *lsp.Pool
	Shell *shell.Index
	Git   shell.Git
}

// package nofollow

const MaxSize = 2 << 20

func Clean(name string) (rel string, ok bool)       // the rule of cleanNames in search for one name
func Root(name string) (*os.File, error)            // openRoot
func Dir(root *os.File, rel string) (*os.File, error) // openDir
func Open(dir *os.File, name string) (File, error)  // a regular file of at most MaxSize
func (f File) Stamp() Stamp                         // comparable: device, inode, size, mtime, ctime
func (f File) Read(buf []byte) ([]byte, error)
func (f File) Close()
func Exhausted(err error) bool

// Opener opens files by their path below root and keeps the last directory open, because the next
// file mostly lies in the same one. It is for one goroutine and does not close root.
type Opener struct{ /* … */ }

func NewOpener(root *os.File) *Opener
func (o *Opener) Open(rel string) (File, error) // the error of the directory or of the file
func (o *Opener) Close()
```

- `Handle` implements `lens.Server` with the types of package `lsp`. `Implementation` returns an error; no lens gets there.
- For `lsp.Shell`, `Servers.Acquire` returns `Shell.Open(…)`, a `release` that does nothing, `warm = true` and no error. The pool never hears of shell files. For the other languages `exclude` is ignored: those servers read the project themselves, as `docs/daemon.md` says.
- `exclude` is built in `lens` from `Params.Classes.C3` with `dataclass.Rules.OfUntil`, whose `stop` looks at the context; nil without patterns. `runLanguage` and `changedSymbols` put it into `languages`. `openSearch` stays as it is.
- `git` comes with `Open`, because it belongs to a configuration, while the index lives as long as the daemon and survives a reload, like `pool` and `searches`.
- Evidence and backends keep `lsp` for shell files: the lenses set it, and step 4b plans the same value.
- `search.readFile` becomes a call of `Open`, `Read` and `Close`. The variable `openat`, with which `TestNoHandleLeftFailsTheSearch` injects errors, moves along as `nofollow.Openat`. `opener` of the search becomes `nofollow.Opener`, which both packages use. It knows no `tree`: it returns its error, and the search hands that to `tree.unread` as before.

### Files of the index

| File                                                        | In the index | Reason                                                                                                                                                                         |
| ----------------------------------------------------------- | ------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| listed by `ExecGit.Listing`, `lsp.LanguageOf` is `Shell`    | yes          | tracked or not, without what git ignores; the set the other language servers hear about through `ExecGit.Worktree`                                                             |
| hidden, or below a hidden directory                         | **yes**      | 10 of the 13 shell files of this repository lie in `.github/scripts`. The text search hides such files to keep noise out of its hits; a relation with callers missing is wrong |
| hidden by `.ignore` or `.rgignore`                          | **yes**      | these files steer text searches. No other language server reads them, and an index that obeyed them would say "no caller" where there is one                                   |
| in a submodule or nested repository                         | **no**       | another project, often a second worktree of the same one (`.claude/worktrees`), which would make every name ambiguous. The other servers do not hear of these files either     |
| C3                                                          | no           | `exclude` is asked before every open and before every use of a cached file                                                                                                     |
| a link, no regular file, above 2 MiB, missing, not readable | no           | skipped as in the text search                                                                                                                                                  |
| does not parse                                              | no           | the spec                                                                                                                                                                       |

A file that the lens names is read although the list does not hold it, for example an ignored script or one in a submodule; the other rules hold for it too. Its answer covers itself and the files of the index.

So the walk of nested repositories (`walker`) and the ignore rules (`tree`) of the search are not needed. No directory is walked at all, and the number of directories needs no bound: a worker holds one directory handle at a time.

**`source` opens nothing.** Its path only picks among the files that are in the index anyway. A path to a C3 file, to a link, or out of the root thus has no effect. A sourced file without `.sh` or `.bash` is not in the index and defines nothing.

### Facts of a file

The parse reads the file once and keeps no source text:

- functions: name, first and last line, position of the name, the function around it;
- global variable declarations: name, lines, position; the first one per name and file;
- local declarations: name, position, the function they belong to;
- uses, each with line, start and end column, the function around it and what it is: call, expansion, assignment or further declaration. A call uses a function, the other three use a variable;
- the literal paths of `source` and `.`, each once, up to 4,096 bytes;
- indexes: the uses in file order and by name, the calls by function, the definitions and the local declarations by name.

How it is done:

- `Parser.StmtsSeq` hands out one top-level statement after the other. Its facts are taken with `syntax.Walk`, then the tree is dropped. The reader returns `ctx.Err()` once the context is over, and the walk looks at the context every 1,024 nodes. An error at any statement discards the facts of the whole file; unless it is the error of the context, the same bytes are then read as POSIX, and when that fails too the file does not parse.
- **Here-documents.** The parser reads the body at the end of the line, so it can hand out a statement before the body is there: in `cat <<E; g` and `cat <<E & g` the first statement has a `Redirect` with `Hdoc == nil`, without an error. The walk therefore puts each here-document without a body into a queue, as the `*Redirect` and the function around it. After every statement the bodies at the front of the queue that have arrived are walked with that function. A body has arrived when `Hdoc` is set or `ClosePos` is valid; an empty body has only the second. The walk of a body follows the same rules as that of a statement and can put further here-documents into the queue. A here-document that never gets a body (a closing backquote ends it) keeps those behind it waiting until the end of the file, which costs memory and no fact: at the end the whole queue is gone through until it is empty, and entries without a body are skipped. The queue holds redirects and not statements, so the trees are dropped all the same. In the worst case, a line of nothing but here-documents, it is a part of the tree of one file and thus within the 270 MB below. The delimiter behind `<<` is no use.
- Every file gets a new `Parser` without `KeepComments`. Each name is copied (`strings.Clone`), because the name of an assignment is a part of the string that also holds its value.
- **Positions:** a name lies from `ValuePos.Offset()` to `ValueEnd.Offset()`. When that length differs from the length of the name (an escaped line break inside it), it is no plain name. After the parse the facts are sorted by offset, and one pass over the text turns all offsets into lines and UTF-16 columns with the rule of `lsp.UTF16Col`. Calling that function per name would be quadratic for a file of one long line.
- **A call:** the first word of a `CallExpr` by row 6, and the action of a `trap` with at least two arguments (options and `--` skipped). `Walk` reaches pipes, `$( )`, backquotes, `<( )`, `case`, here-documents and `coproc`.
- **An expansion:** `ParamExp.Param`, and a bare name where the shell calculates: in `$(( ))`, `(( ))`, `let`, the head of a C-style `for`, the offset and length of `${s:o:1}`, and on both sides of `-eq`, `-ne`, `-lt`, `-le`, `-gt` and `-ge` in `[[ ]]`. A bare word in an array index is none, because it can be a key.
- **An assignment:** `NAME=`, `NAME+=`, `NAME[i]=`, the variable of `for` and `select`, and an assigning operator in arithmetic.
- **A global declaration,** which is what the outline lists: the first assignment outside of functions by a command that only assigns, or the name in `readonly` or `export` anywhere, in `declare` or `typeset` outside of functions or with `-g`. The variable of a loop and the prefix of a command (`LC_ALL=C sort`) are assignments but no declarations. With the options `-f`, `-F` or `-p` these commands declare nothing. In a function that declares the name locally, or in one inside of it, `readonly x` and `export x` name the local variable: they are no global declaration, wherever in the function the local one stands. This is settled after the parse, see "Local variables".
- **Local variables,** without the depth of the functions in the cost: the walk keeps for each function the one around it, which was always found before. After the parse, passes over the list of functions, without recursion, number them in preorder of that tree, and each gets its own number and the last one inside of it. "Inside of" is then one comparison of numbers. The numbers come only then, because a here-document body can arrive after later functions: in `f() { local x; cat <<E; }; g() { :; }` with `$(h() { echo $x; }; h)` in the body, `h` lies inside `f`. Then the local declarations and the variable uses, commands such as `export` included, are sorted by name and then by the number of their function. One pass per name goes over both lists together with a stack of the open declaring functions: a function is put on it when its number is reached and taken off when its last number has passed. What is on top is the innermost function that declares the name for this use, and **the use keeps its number**, or none. Each declaration and each use is touched once. The order is that of the function numbers and not that of the file, because a local declaration also counts for what stands in front of it. Only then the first global declaration per name is chosen, among those that name no local variable.
- **The end of a function or declaration** is the furthest end that the walk has seen inside of it. `Walk` visits nodes and not tokens, so the ends come from the position fields of the nodes: `Lit.ValueEnd`, `Right`, `Rbrace`, `Rparen`, `FiPos`, `DonePos`, `Esac`. Closing words, brackets and quotes exist only there. `End()` and `Pos()` are never called on a node that has children: they go down through these, which is quadratic for a chain. At 2 MiB `End()` costs 51 s for `f() f() …`, 35 s for `time time …`, and 12 to 15 s for `a=a=a`, `- - - a` and `[[ ! ! ! a ]]`; `BinaryArithm.Pos` goes down the left side in the same way. A here-document body counts to the function around it, also when it arrives late: `f() { cat <<E; }; g` ends at the line of the closing word (`ClosePos`, and without one the end of the body), like the form without `; g`. After the parse one pass from the last function to the first hands each end on to the function around it.
- **All work after the parse** (settling, sorting, positions, indexes) looks at the context every 1,024 steps, like the walk, because it holds the place for a parse too.
- **A further declaration** is a name in such a command that is not the definition, for example `export X` behind `X=1`. It counts like an assignment.
- A name of more than 256 bytes is left out like a name built at run time.

### Which definition

One function decides which definitions a use has. Every answer is built on it, so `callers` and `references` are exactly the inverse of `definition`.

For a call:

1. the functions of that name in the same file;
2. else those in the files that this file reads, then in the files those read, and so on: the nearest level with a definition answers;
3. else those in every other file of the index.

A path in `source` is looked up relative to the directory of the script, then relative to the root. A set of visited files ends cycles. Level 2 looks at 64 files at most and only at complete steps: a step that would go beyond 64 is left out with all that follow, and level 3 answers. It holds every definition, so none is lost, only the preference for the near one.

For a variable, a local declaration in the function around the use, or in one around that, comes first. Then the three levels apply to global declarations. Without any declaration the first assignment in the same file that names no local variable is the definition. In `f() { local x; x=1; }; g() { echo $x; }` the `$x` in `g` therefore has none.

### How an answer is computed

The definitions of a use depend only on its file, its name, whether it names a function or a variable, and for a variable on the function that declares it locally. So nothing is computed per use:

- **Once per handle,** when first needed: the definitions of the root by name (functions and global declarations, a sorted list), the files behind the `source` paths of a file, and the at most 64 files of its level 2 in their order.
- **Once per file and name:** the level that answers. Level 1: the file defines the name. Level 2: the first step that holds a file with a definition. Level 3: **"every other file"**, kept as that word and never as a list.
- **Once per file, with its facts:** the function that declares the variable of a use locally, or none. An answer reads it from the use and never goes through the functions around it. The first assignment per name that names no local variable is kept as well.
- `References` and `Incoming` turn the position into a set of target files, or one function of one file for a local variable. For each file they need one yes or no per scope: level 1 says yes when the file is a target, level 2 when a target is in the step that answers, level 3 always when there is a target. For a variable that no file declares, only the file of the position can say yes, because its first assignment is the definition. A file without a use of the name costs one look into its index.
- `Outgoing` adds the definitions of a file once per name, and those of level 3 once per name, however many calls lead there.

F are the files of the root (at most 20,000) and N their facts (some 1.6 million at 64 MiB). Every line adds the results, at most 50,000.

| Work                                 | Cost at most                                                                           |
| ------------------------------------ | -------------------------------------------------------------------------------------- |
| definitions by name, once per handle | a sort of the definitions, N log N                                                     |
| level 2 of one file, once per handle | 64 files with 64 targets each: a file with more ends the search. 4,096 steps           |
| `DocumentSymbols`                    | the symbols of one file                                                                |
| `Definition`                         | one level 2                                                                            |
| `References`, `Incoming`             | F looks, level 2 for the files with a use of the name (at most F, 82 million steps), N |
| `Outgoing`                           | the calls in the functions of the position (at most N), 64 looks per file and name, N  |

Every loop of an answer, the sorts included, looks at the context after 1,024 steps. The memory of the lists per handle is part of the estimate of the facts. Requests that run at once on one handle share these lists: one computes, the others wait for it with their own context, and a computation that fails is not kept.

### Answers

| Method            | Answer                                                                                                                                                                                                                                                                                             |
| ----------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `DocumentSymbols` | functions (kind 12) and global declarations (kind 13) in file order, parents before children. `Depth` is the number of functions around the symbol, so a nested one ranks as a member in `symbolRank`. `Line` and `EndLine` cover the function or the assignment, `SelLine` and `SelChar` the name |
| `Definition`      | the definitions of the name at the position, each with the line of its name                                                                                                                                                                                                                        |
| `References`      | the uses of the name whose definitions include one of those at the position, without the definitions themselves: for a function its calls, for a variable its expansions, assignments and further declarations. Without a definition, as for `jq` or `$HOME`, all such uses that have none either  |
| `Incoming`        | for each such call the innermost function around it, once, with the line of its name. A call outside of functions belongs to the script: `Name` is the base name of the file and `Line` is 0                                                                                                       |
| `Outgoing`        | the definitions of the calls directly in the functions that `Definition` gives for the position, in all of them, once each. The calls in a function nested in one of these are not its own                                                                                                         |

- **The name at a position** is the use or definition whose columns hold it. When there is none, it is the first function or global declaration that starts on that line, because the anchor of a lens without a symbol points at the first character, which can belong to `function`, `readonly`, `export`, `declare` or `typeset`. These words are no calls. When that fails too, the answer is empty.
- **A script as caller** has no line of its own, and a function can stand on line 1 too. In `lsp.Call` a script is the entry whose `Line` is 0 and whose `Name` is the base name of `Path`; a function carries its own name. For step 4a a caller is therefore path, line **and** name, and a script ends the walk: nothing calls it, and `Incoming` must not be asked at its place, where the rule above would find another name. A function that has the name of its file and stands on line 1 would be taken for the script and not followed; that is accepted. `docs/specs/call-graph.md` gets a sentence about this.
- `DocumentSymbols` needs one file and lists nothing. The other methods need the whole root.
- The results are sorted by path and line, so that they do not depend on the workers.
- A function with the name of a command can get callers in other files that mean the command, by level 3. The spec wants it so; `command name` in such a file excludes it.

### One lens, one state

A `Handle` serves one lens. Its first request about the whole root lists and loads the files; further ones use that state, also several at once, which step 4a needs: up to 200 requests of a walk cost one listing. A request that fails does not leave its error behind for the next. Parallel lenses list the files once each, as the text search does.

### Loading, the cache and other sessions

1. `Listing`, without any lock, bounded as in the text search. It takes no slot of `explore.limits.search`, like the listing for the language servers today; `explore.limits.lenses_global` bounds how many run at once. The names are filtered by extension, cleaned with `nofollow.Clean`, freed of duplicates and passed through `exclude`. The context is looked at every 1,024 names.
2. Four workers per load take the files in order. A worker opens the file, takes its stamp with `Fstat` and looks into the cache. On a hit it closes the file and goes on.
3. Otherwise it reads the file into memory and closes it. Only then it waits for a place to parse. With the place it **looks into the cache once more**, because another lens may have parsed the same file meanwhile, and else parses and extracts from the bytes in memory.
4. **Finished facts go into the cache at once,** so a load that runs out of time is continued by the next call and not repeated.
5. Facts never change after they are stored. The handle keeps its own pointers to them and needs no lock to read them.

`DocumentSymbols` does steps 2 to 5 for its one file.

**No session blocks another:**

- The mutex of the index guards operations on its map and list only. Nobody holds it during a git call, an open, a read, a parse or an answer.
- Opening and reading need no place that is shared with other lenses. A file system that hangs in one root therefore never takes a place for a parse; the four workers of the load bound what is open and read.
- Parses share process-wide places: at least 2, at most 4, else `GOMAXPROCS`. A load uses at most half of them, so one lens never holds them all. Several lenses on hostile roots can, but only for the length of one file, which is two to three seconds for hostile 2 MiB: one try as Bash and one as POSIX, each below a second as measured, and the work after the parse. A load gives its place back after every file, and waiting lenses are served in turn. Every wait is in a `select` with the context.
- A file above 256 KiB also needs the single place for large files, which it takes **first**, so that a worker that waits for it occupies no other place. This cannot deadlock: whoever holds the large place waits only for parses that end.

**The cache** is one map from root and path to the facts of a file with their stamp, one mutex, and one list ordered by last use. A path has one entry; new facts replace the old ones.

- **Bound:** 128 MiB over all roots, by an estimate from the number of facts, the lists a handle derives from them, and the bytes of names and paths. An entry that goes beyond it evicts single files from the end of the list until all fit.
- **A full cache never fails a load.** The load stores its facts, and what goes is the oldest, in the extreme a file that the same load stored first. The handle has its own pointers, so its answer does not change; only a later lens parses that file again.
- **Sweep:** one timer for the index, armed while there are entries, drops those that nobody used for ten minutes, at most 1,000 per hold of the mutex.
- **Files that are gone** need no rule: nobody asks for them, so they age out. They count for no handle.
- The index does not keep the daemon from its idle exit.

**The bound of 64 MiB** counts the facts that one handle uses, and no others. An outline uses one file, so it works whatever the size of the root or the state of the cache.

**Memory in the worst case,** when every lens at once works on its own hostile root, with L for `explore.limits.lenses_global` (8, at most 64):

| Part                                                     | At most                                                                                                            | With L = 8 |
| -------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------ | ---------- |
| the cache                                                | 128 MiB                                                                                                            | 128 MiB    |
| facts and lists of the handles in use                    | L × 64 MiB, if the cache holds none of them any more                                                               | 512 MiB    |
| trees                                                    | about 135 bytes per byte of source, as measured for hostile input: one file of 2 MiB (270 MB) and three of 256 KiB | 400 MB     |
| facts that are being extracted                           | 64 MiB for the large file, about 8 MiB for each small one                                                          | 90 MiB     |
| sources that are read and wait for a place or are parsed | L × 4 × 2 MiB                                                                                                      | 64 MiB     |

That is about 1.2 GB, for eight different hostile repositories in the same second, beside the listings that `ExecGit.Listing` bounds. It goes back to 128 MiB when the lenses end and to nothing ten minutes later. The scripts of this repository need a few MiB.

**C3 and the shared cache:** two sessions can have different patterns for one root. Facts that one session loaded are therefore never used for another before its own `exclude` has allowed the path. `finishEvidence` checks the results a second time, as today.

### Freshness

The stamp comes from `Fstat` on the handle the file is read from, before the read. It holds device, inode, size, modification and change time. When the **change time** lies within two seconds of the open, before or after, the facts serve the lens that read them, but nobody takes them from the cache: the next lens reads that file again.

Only the change time decides this, because the kernel sets it; a modification time in the future does not defeat the cache. A change time further in the future means that the clock was set back after the change. Those facts are used: any later change gets the time of the new clock, so the stamp differs.

| Case                                                        | Noticed                                                              |
| ----------------------------------------------------------- | -------------------------------------------------------------------- |
| two edits of the same size within one clock tick            | yes, by the two seconds                                              |
| `mv` of another file with the same size and time over it    | yes, inode and change time                                           |
| the old modification time put back (`touch -r`, `rsync -t`) | yes, change time                                                     |
| a file written while it is read                             | yes, the stamp is older than the content                             |
| a clock that was set back                                   | yes, the change time differs                                         |
| a network file system that answers `Fstat` from its cache   | no, until that cache ends; `git` and the language servers share this |
| two edits within one tick on a server whose clock is off    | no, when it is off by more than two seconds and the size is equal    |

What is left does not matter: the answer names places, and the reader opens them.

### Bounds

Constants, no configuration keys; variables only where a test lowers them.

| What                                                                   | Bound                         | Result                                            |
| ---------------------------------------------------------------------- | ----------------------------- | ------------------------------------------------- |
| names of the listing                                                   | 128 MiB, in `ExecGit.Listing` | `Error`                                           |
| shell files of a root                                                  | 20,000                        | `Error`: `more than 20000 shell files`            |
| their bytes                                                            | 64 MiB                        | `Error`: `the shell files hold more than 64 MiB`  |
| facts that one handle uses; for one file checked during the extraction | 64 MiB                        | `Error`: `the shell index needs more than 64 MiB` |
| one file                                                               | 2 MiB                         | not in the index; named by the lens: `Error`      |
| nesting                                                                | 10,000 levels, in the parser  | does not parse                                    |
| one name                                                               | 256 bytes                     | no name                                           |
| symbols of one outline                                                 | 20,000                        | `Error`: `more than 20000 symbols in <file>`      |
| places or calls of one answer                                          | 50,000                        | `Error`: `more than 50000 places`                 |
| files of level 2 for one file                                          | 64                            | the third level answers                           |
| path in `source`                                                       | 4,096 bytes                   | leads to no file                                  |
| cached facts over all roots                                            | 128 MiB                       | the longest unused files go; no lens fails        |
| files opened and read at once by one load                              | 4                             | the others wait                                   |
| parses at once over all sessions                                       | 2 to 4, one above 256 KiB     | the others wait with their context                |
| steps of an answer without a look at the context                       | 1,024                         | see the costs above                               |
| time                                                                   | the context of the request    | its error, never a part of an answer              |

`lens.Server` has no way to say "cut", so an answer above a bound is an error and not a shorter list. The text search then answers `definition` and `references` as `partial` and says why, and the code graph answers `callers` and `callees`. An outline works whatever the size of the root.

## Error handling

| Case                                                    | Result                                                                                                                                                                                       |
| ------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| the context is over, in any phase                       | `ctx.Err()` and nothing else. It is checked last too, because `exclude` counts every file as C3 from then on. In the lens this leads to the existing fallback for a server that is not ready |
| the named file does not parse                           | `Error`: `shell syntax error in <file>`. The text of the parser error can hold source, so it goes neither into the error nor into the log                                                    |
| the named file is C3, a link, too large or not readable | `Error`: `cannot read <file> for the shell index`                                                                                                                                            |
| another file does not parse or cannot be read           | left out, as the spec says; the broken state is cached with its stamp                                                                                                                        |
| git fails                                               | `Error` with the text of `Listing`                                                                                                                                                           |
| no file handle or memory left (`nofollow.Exhausted`)    | `Error`; the load ends, because this says nothing about the file                                                                                                                             |
| a panic in the parser, the walk, a worker or an answer  | recovered in the goroutine where it happens and logged with its stack. Its places go back, nothing of that file is cached, and this lens gets `Error`: `internal error of the shell index`   |

A `*shell.Error` leads to `fallback` in `runLanguage` and `outline`, after `fresh(res)`, as a deadline does today. `changedSymbols` already takes declaration lines for any cause. An error of another server stays `error`.

A stack overflow cannot be recovered. The parser counts chains (`a | b | c`, `1+1+1`) as nesting too, so 10,000 levels bound the recursion of `Walk` as well as its own: at most 48 MB of stack, measured.

## Removal and documentation

- **Tests that named the shell server:** `internal/daemon/langserver_test.go`, `internal/doctor/doctor_test.go` (its npx cases use TypeScript; new: no check `lsp.shell`), `cmd/aidevassist/lsp_test.go` (one npx server instead of two), and the two tests of `OpenChanged` in `internal/backend/lsp`.
- **`install/test/install.bats`:** a test like that of the former `rg` keys: an upgrade with `explore.lsp.shell.package` in the configuration names the key, and `--yes` removes it. The script itself needs nothing for that.
- **`docs/specs/shell-index.md`:** status implemented, corrected as above, measured numbers.
- **`docs/external-programs.md`:** step 3 done, the server no longer among the started programs, the row of measurements.
- **`docs/handover.md`:** row 3 done, an entry under "Done".
- **`docs/explore.md`:** the open row "step 3", the upstream row and the sentence about Node.js, the diagram and package table, the caches in §7.7, the languages in §7.4, the routing row for a language without call hierarchy, §8.2 (the rows "Changed files", "Binaries" and "Fallback": an error of the shell index leads there too), the sample configuration, the checks of `doctor`, the tests row.
- **`docs/specs/call-graph.md`:** how a script and a function on line 1 are told apart, and that a script ends the walk.
- **`docs/daemon.md`:** step 5 of the explore call, and the sentence that language servers read C3 files, which no longer holds for shell files.

## Rejected alternatives

| Alternative                                                         | Reason                                                                                                                                                                                                                                        |
| ------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| No cache: parse everything for each lens                            | the simplest way, and probably enough for a repository like this one (5 ms for `install.sh`). The spec asks for the cache. Without it every lens on a large root parses everything again, and a load that ran out of time starts from nothing |
| The index as a "server" in `lsp.Pool`                               | the pool is about processes: starts, idle stops, memory from `/proc`. The spec keeps the index out of `explore.limits.lsp_instances`                                                                                                          |
| Using the file rules of the text search (`tree.selects`)            | they hide `.github/scripts`, and they need a scope that the `Server` methods do not get                                                                                                                                                       |
| Exporting the opening functions from `internal/backend/search`      | the index would depend on another backend for something that is no search. A copy would be a security rule kept in two places                                                                                                                 |
| `os.Root` and `Lstat`                                               | `os.Root` follows links inside the root, and a check before the open can be outrun, as step 2 found                                                                                                                                           |
| A cut list with a note instead of an error above a bound            | needs a new channel through `lens.Server` for a case that only generated repositories reach                                                                                                                                                   |
| `callers` as all calls of the same name                             | `docs/external-programs.md` rules out graphs built from names: `cleanup` exists in three scripts here, and each is called by its own `trap`                                                                                                   |
| POSIX first for scripts with `sh` in the first line, as in the spec | a file that uses `((`, `let`, `time` or `coproc` gives wrong facts and no error, so a second try would never come (decided by the caller)                                                                                                     |
| Keeping statements back until their here-documents are read         | one line can hold a whole file, so the trees of all its statements would stay. The queue of redirects loses nothing, keeps less, and needs no bound of its own                                                                                |
| One turn per root, and eviction of whole roots                      | files that are not listed any more would count for the root, and an outline would depend on its size (decided by the caller)                                                                                                                  |
| The definitions of each use as a list                               | uses times definitions: quadratic for a name that many files define                                                                                                                                                                           |
| Following `source` into files without an extension                  | they would have to be opened because a script names them, which is where C3 and links come in. The other lenses have no language for such files                                                                                               |
| Sharing one listing between the lenses of a call (`lsp.ScanWindow`) | sessions with different C3 patterns would need care, only to save a git call per lens                                                                                                                                                         |

## Tests

Tests come first. The move to `internal/nofollow` is a commit of its own, with the tests of the search unchanged in what they check.

- **Cases of the live tests first:** outline, definition across files, references.
- **Facts,** a table over small scripts: a call in a pipe, `$( )`, backquotes, `<( )`, a `case` branch, a here-document and `coproc`; `trap` with a name, a quoted name, a longer text, `-` and `--`; `command`, `builtin` and `command trap`; every form of assignment and declaration in both dialects, inside and outside of functions, with `-g` and `-f`; `local x; export x` and the same with `readonly`; arithmetic, `${s:o:1}`, `-eq` in `[[ ]]`; `((`, `let`, `time` and `coproc` below `#!/bin/sh`; a file that only POSIX mode accepts; nested functions; a name with an escaped line break and one of 257 bytes.
- **Here-documents,** with a call and an expansion in the body: `cat <<E; g`, `cat <<E & g`, two on one line, one inside a function that is followed by `; g` (the call belongs to the function), an empty body, one that a backquote ends and that never gets a body, followed by `cat <<F; g` with a call in its body (that call is found), one in a `$( )` in the body of another, one that the end of the file ends, a quoted delimiter (no uses); `f() { local x; cat <<E; }; g() { :; }` with `$(h() { echo $x; }; h)` in the body: `h` lies inside `f`, and `$x` is the local variable of `f`.
- **Last line of a function,** a table: bodies of `{ }`, `( )`, `if`, `while`, `for`, `case` and `(( ))`, redirects over two lines, a here-document with and without `; g` behind the function, nested functions on one line.
- **Positions:** characters outside ASCII and outside the BMP in front of a name, `\r\n`, line 262,144 and column 16,384, a position on `function`, `readonly`, `export`, `declare` and `typeset`, one in a comment. For every symbol and use of `install/install.sh` the text at the position is the name.
- **Definitions:** the same name in two files; through `source` directly, over two files, in a cycle, with `..`, out of the root, and with 64 files and one more; a local and a global variable of one name; a local declaration behind its use, and in a function around it; an assignment to a local variable of another function, which is no definition; no definition at all.
- **Callers and callees:** nested and recursive functions, a function with the name of a command, one that is defined twice (`Outgoing` covers both), calls outside of functions, a script next to a function on line 1. Every answer equals that of a plain reference implementation in the test, which computes the definitions of each use as a list, over random small roots. A property over all shell files of this repository: a call is in `References` of a definition exactly when that definition is in `Definition` of the call.
- **This repository:** all 13 shell files parse, `install/install.sh` with 82 functions; `cleanup` in `install.sh` has only its own caller.
- **Files:** hidden, `.ignore`, ignored, untracked, unmerged, a submodule, a link to a file and to a directory, a named pipe (within a deadline), 2 MiB and one byte more, empty, broken, broken in its last line, invalid UTF-8, not listed but named.
- **C3:** a watch with `inotify`, as in the search, sees no opening of a C3 file: named, listed, behind a link, and as the target of `source`. Two handles with different patterns on one root: what the first one loaded does not reach the second.
- **Freshness:** every row of the table except the network; a deleted and a new file; an unchanged settled file is not read again (counted), also with a modification time in the future; a change time just now, and one in the future (the clock is a variable for the test).
- **Bounds:** each one lowered by the test, with its exact result. A context that ends at each of its looks, with the `countdown` pattern of the existing tests: always its error, and the next call works.
- **Sessions:** while the parses of root A stand still, a lens on root B and an outline on root A answer. While all opens of root A hang (`nofollow.Openat`), no place for a parse is taken, and root B answers. A lens that waits for a place stops with its own context. A load that was cut off is continued: files already parsed are not parsed again. Two lenses that want the same file while its parse waits for a place parse it once. All of it under `-race`.
- **Memory:** single files go, the longest unused first; a root larger than the lowered bound of the cache still loads completely and answers right; an outline works in a root above every bound; facts of deleted files count for no handle; the sweep drops what is unused and keeps the rest; the estimate is not below the measured heap by more than a factor of two.
- **Panics:** an `exclude` and a reader that panic, in a worker and in the goroutine of the lens: the lens fails, no place or file handle stays taken, the next lens works.
- **Hostile input of 2 MiB:** nesting at the limit through `Walk`, long chains, one line of calls, one line of here-documents, a file of assignments, 77,000 `local aN;` in the outermost of 4,999 nested functions with `export aN;` in the innermost (27 s with a search through the functions around), the same with `$aN` in place of `export`, functions whose bodies are functions (`f() g() h() …`), `time time …`, `[[ ! ! … a ]]`; each within a deadline. A context that ends during the work after the parse ends it, and the place comes back. It fails when the time grows faster than the input.
- **Hostile roots, for each of `Definition`, `References`, `Incoming` and `Outgoing`:** one name that every file defines and uses; files that all read each other; 4,999 functions inside each other, the most the parser accepts, with a use of a local variable in each (the test asserts that the file is in the index); a function with calls to 100,000 names. Doubling the root may not take more than about twice the time, and a context that ends during the answer ends it within a short time.
- **Lens:** a `*shell.Error` leads to the fallback, another error does not; callers and callees of a shell file; `implementations` stays refused; the fakes get the fourth parameter; `wordIndex` with `$` in a shell file and in a TypeScript file. `Servers` never asks the pool for a shell file.
- **Daemon:** outline, definition and callers of a shell file with `npx` set to a missing path; `warm` is true on the first call and `lspStarts` stays 0; a reload keeps the index.
- **Handles:** as in the search: `FD_CLOEXEC`, and no handle left after an error at each open.
- **Live test:** as in the spec, with an empty npx cache and no network, row 15 for the comparison, plus the installer over an installation of the previous release with the key in its configuration.

## Acceptance criteria

1. In `services/aidevassist`: `go vet ./...`, `go test -race ./...` and `golangci-lint run` pass. `shellcheck install/install.sh .github/scripts/*.sh`, `bats install/test`, `pnpm lint` and `pnpm -r test` pass.
2. `git grep -n 'bash-language-server' -- services install .github units` has matches only where a test checks the removal. `git grep -n 'lsp\.shell'` has none outside of `docs/`, such tests, and `install/test/install.bats`.
3. `git grep -n 'OpenChanged' -- services` has no match.
4. `aidevassist config set explore.lsp.shell.package x` fails with `unknown key`. `aidevassist doctor` has no line `lsp.shell`, and `aidevassist lsp warm` prints no line for shell.
5. `go.mod` requires `mvdan.cc/sh/v3 v3.15.0` directly. The pull request names every other version that rises with it; that module asks for newer `golang.org/x/sync` and `golang.org/x/tools` than `go.mod` has now.
6. No file of `internal/backend/shell` outside its tests imports `os/exec`, and only this package imports `mvdan.cc/sh`, of it only `syntax`.
7. `callers` of `config_check` in `install/install.sh` names each function that calls it, as counted by hand, with status `resolved` and without the code graph.
8. The live test passes with `npx` missing. The pull request shows the answers of both versions and explains each difference.
9. The pull request states the time of the first and the second lens on this repository and on one with at least 500 shell files, and the growth of the binary.
10. `THIRD_PARTY_NOTICES.md` holds the license of `mvdan.cc/sh`.
11. The description of the pull request says that a configured `explore.lsp.shell.package` is refused until the installer or `config unset` removes it.

## Risks

- **Common names.** `log` or `usage` in many scripts that do not read each other gives several definitions by level 3. That is the rule of the spec and shows as several places.
- **Scripts that find their library at run time** (`source "$(dirname "$0")/lib.sh"`) have no literal path. Level 3 finds the definition, together with others of that name.
- **Files that do not parse are left out without a hint** unless the lens names them. A caller in such a file is missing.
- **A second reading of the shell.** Where the parser and bash disagree, a file can be missing. Bash accepts some files the parser refuses.
- **A repository above a bound** has no index, and nothing in the repository changes that. Outlines still work and the text search answers the rest. The bounds lie far above hand-written code.
- **Load.** The parses compete with other work of the daemon. The places bound them.
- **A file system that hangs** blocks the workers of its load, and with them the lens and its slot of `explore.limits.lenses_global`, as it does for the text search. It takes no place for a parse. Enough such lenses would hold all slots; no reader of the daemon solves that today.
- **Parallel lenses of one call** can parse a file twice when both find it changed at the same moment. The second look into the cache keeps that to a few files.

## Decisions

1. The index is a cache of facts per file, next to the pool in `Daemon`, shared by all sessions: one map, one mutex, one list by last use, one bound, one sweep (decided by the caller). Every lens gets a handle with one state of the root, and only what it uses counts for its bound.
2. `exclude` is a parameter of `Provider.Acquire` and is asked at every use, also for cached facts.
3. Files come from `ExecGit.Listing` by extension. Hidden files and files that `.ignore` hides are in; nested repositories are out.
4. `source` ranks definitions and never opens a file. It is followed over several files, up to 64.
5. The functions that open files move to `internal/nofollow`, and the search uses them from there.
6. One rule for the definition of a use; references, callers and callees follow from it. It is computed per file, name and scope, never per use.
7. References leave the definitions out (row 4). `command` and `builtin` make no call (row 5).
8. Every file is read as Bash, and as POSIX only when that fails (decided by the caller).
9. Positions come from byte offsets.
10. The stamp holds inode and change time, and facts whose change time was within two seconds of the open are read again. Opening and reading come before the place for a parse.
11. Above a bound there is an error and the text search answers; there are no silent cuts.
12. `via` and `backends` stay `lsp`.
13. The bounds are constants, not configuration.

## Open questions

None. The one measurement that was open is done: `syntax.Walk` over 14 kinds of input that are nested as deep as the parser allows (subshells, blocks, `$( )`, pipes, `1+1+...`, functions, `if`, `case` and others; up to 30,002 nodes deep) needs at most 48 MB of stack and 73 ms. That is far below Go's limit of 1 GB, so the extraction needs no nesting limit of its own.
