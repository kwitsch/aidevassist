# Spec: text search in the process

Built from the accepted design (`design.md` next to this file). The bounds on patterns, ignore rules, paths and names were added after the review of the branch, because the search runs in the daemon and no process can be killed at the time limit. It implements step 2 of `docs/external-programs.md`. Go paths without a prefix are relative to `services/aidevassist/`. "Today" is the behavior of ripgrep 16.0.0 with the flags of `internal/backend/rg`.

## Global constraints

- New package: `internal/backend/search`. Removed package: `internal/backend/rg`.
- New dependencies: none. `go.mod` and `go.sum` do not change.
- Processes a search starts: exactly one `git ls-files`, for the root. None for a submodule or a nested repository.
- Value of `via` and of the entry in `backends` for the text search: `text`.
- Configuration key: `explore.limits.search`, class `Strict`, int, default `4`, range `1` to `32`.
- Removed configuration keys: `explore.bin.rg`, `explore.limits.rg`. No alias, no migration.
- Scan limit (`maxScan`): `5000` matches.
- Largest file that is searched: `2097152` bytes.
- Entries read in walked directories, per search: at most `500000`.
- Entries of a directory read in one portion: `1024`.
- Length of one pattern: at most `1024` bytes, in a scope and in an ignore file.
- Ignore rules of one search, over all ignore files: at most `20000` rules and `1048576` bytes of pattern text.
- Length of a path: at most `4096` bytes, in git's list and in a walked directory. All names found in walked directories, per search: at most `67108864` bytes.
- The rules of the globs of a scope count toward the same two bounds, and too many of them fail the search with `the scope holds too many globs`.
- Names of git's list: read entry by entry. Each kept name counts its length plus 16 bytes, for files and repositories together at most `134217728` bytes. A name of more than 4,096 bytes is dropped while it is read and does not count.
- Matching a pattern of the data classes takes time linear in the components of the pattern times those of the path. A pattern of the data classes has at most `1024` bytes.
- Groups that are handed out ahead of the first unfinished one: at most `64`.
- The context is looked at between two globs of a scope, at least every 1,024 places while characters are compared one by one, between two directories, between two ignore files, at least every 256 lines while an ignore file is read, between two rules when a path is matched, and during the sort.
- Files in one group of work: `16`.
- Workers per search: at most `runtime.GOMAXPROCS(0)`. Places for working on a group, over all searches of the process: `runtime.GOMAXPROCS(0)`.
- Flags of every open of a file: `O_RDONLY|O_NOFOLLOW|O_NONBLOCK|O_CLOEXEC`.
- Flags of every open of a directory below the root: `O_RDONLY|O_DIRECTORY|O_NOFOLLOW|O_CLOEXEC`; of the root: `O_RDONLY|O_DIRECTORY|O_CLOEXEC`.
- A C3 file is never opened and never counted.
- A search returns a complete result or an error, never a part of a result. What cannot be read is skipped without a hint; an open or a read that fails with `EMFILE`, `ENFILE` or `ENOMEM` says nothing about the file and fails the search.
- No cache of the file list or of results.
- Tests are written before the logic they test.
- All text, code and commits are in English.
- One pull request. No file below `plugins/` changes.
- Steps 3 to 5 of `docs/external-programs.md` are not implemented.
- `docs/build/**` of earlier tasks and `development/explore-training/results/**` are not changed.

## 1. Interfaces

In `internal/backend/search`:

```go
// Git lists the files of a working tree; projcfg.ExecGit implements it.
type Git interface {
	Listing(ctx context.Context, dir string) (files, repos []string, err error)
}

type Searcher struct{ Git Git }

type Query struct {
	Root    string // absolute; paths of hits are relative to it
	Pattern string // always a literal
	Word    bool
	Globs   []string
	Limit   int
	// Exclude names the files and directories that are never opened and never counted. It decides
	// before every other rule and is called from several goroutines. Nil excludes nothing.
	Exclude func(rel string) bool
	// Skip names the files whose matches are counted in Result.Skipped and are no hits. Nil keeps all.
	Skip func(rel string) bool
}

type Hit struct {
	Path string
	Line int
}

type Result struct {
	Hits      []Hit
	Total     int
	Truncated bool
	Skipped   int
}

func (s Searcher) Search(ctx context.Context, q Query) (Result, error)
```

In `internal/projcfg/git.go`:

```go
// Listing returns the files below dir that git does not ignore, tracked or not, and the directories
// of submodules and nested repositories, all relative to dir. A symbolic link and a tracked file
// that was deleted are among the files, and an unmerged file is there once per stage. Only ctx
// limits the call.
func (g ExecGit) Listing(ctx context.Context, dir string) (files, repos []string, err error)
```

| File                                | Change                                                                                                                                  |
| ----------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------- |
| `internal/backend/search/search.go` | new: the types above, `Search`, workers, merge                                                                                          |
| `internal/backend/search/files.go`  | new: the list, its order, the rules per directory and per file                                                                          |
| `internal/backend/search/walk.go`   | new: the walk of nested directories                                                                                                     |
| `internal/backend/search/open.go`   | new: opening directories and files                                                                                                      |
| `internal/backend/search/glob.go`   | new: the matcher for scopes and ignore files                                                                                            |
| `internal/backend/search/match.go`  | new: case, folding, word rule, lines, binary check                                                                                      |
| `internal/backend/rg/`              | removed                                                                                                                                 |
| `internal/projcfg/git.go`           | `Listing` is added; the other methods stay as they are                                                                                  |
| `internal/lens/lens.go`             | the constant `backendRG = "rg"` becomes `backendText = "text"`, used in `lens.go`, `lang.go`, `diff.go`, `companion.go` and `filter.go` |
| `internal/lens/class.go`            | `openSearch` sets `Query.Exclude`, see section 5                                                                                        |
| `internal/anchor/anchor.go`         | the types of `Searcher`; the comment on the order no longer names `rg`                                                                  |
| `internal/daemon/server.go`         | `Env.Search` is `search.Searcher{Git: git}` with the `ExecGit` of the configuration; `searches` has `explore.limits.search` places      |
| `internal/dataclass/dataclass.go`   | comments only; `Expand` stays                                                                                                           |

`lens.Searcher`, `lens.Env.Search`, `anchor.Searcher`, `searchSlot`, `textAnswer` and `addMentions` keep their shape and take the types of `search`. `internal/backend/search` does not import `internal/projcfg`.

## 2. The git call

1. `Listing` runs `<explore.bin.git> -C <dir> -c core.fsmonitor=false ls-files -z --stage --cached --others --exclude-standard`.
2. The environment is `proc.Env("LC_ALL=C", "GIT_NO_LAZY_FETCH=1", "GIT_ALLOW_PROTOCOL=")` and nothing else.
3. An entry of the form `<mode> <hash> <stage>\t<name>` is tracked: with mode `160000` its name goes to `repos`, otherwise to `files`. Every other entry is untracked: with a trailing slash its name, without the slash, goes to `repos`, otherwise to `files`.
4. The only time limit is `ctx`; `trackedTimeout` does not apply.
5. The output of git is read through a pipe. Beyond the bound of the global constraints git is stopped and the error is `git ls-files: too many names`. When the output was not read to its end one second after git ended, the error is `git ls-files: the output was cut off`.
6. When `ctx` is over, the error matches `ctx.Err()` with `errors.Is`. Every other failure is `git ls-files: <cause>: <first line of stderr>`, or `git ls-files: <cause>` when stderr is empty. It does not hold the command line.

`Search` calls `Listing` once, with `Query.Root`.

## 3. The list of files

1. Every name from `Listing` is cleaned with `filepath.Clean`. A name is dropped when it is not local (`filepath.IsLocal`), is `.`, has a component `.git`, is not valid UTF-8, or is longer than 4,096 bytes.
2. Every name in `repos` is walked by section 4. When it is a regular file, it is treated as a name in `files`; when it is neither a directory nor a regular file, it is dropped.
3. The names of the walk are added, relative to the root.
4. The list is sorted by comparing paths component by component, each component by its bytes, a shorter path before a longer one that continues it. So `a/x` comes before `a-b/x`, and both before `a.go`.
5. Duplicates are removed.

### Which file is searched

The steps are applied in this order; the first one that takes a file out decides. All paths are relative to the root.

1. **Exclude.** `Exclude` is true for the file or for a directory above it: out.
2. **Excluded directory.** For a directory above the file, the last glob of the scope that matches that directory starts with `!`: out.
3. **Scope.** The last glob that matches the file starts with `!`: out. No glob matches the file and the scope has at least one glob without `!`: out.
4. **Ignore rules.** An ignore rule ignores the file or a directory above it: out. This holds with and without a scope.
5. **Hidden.** A component of the path starts with `.`, no ignore rule re-includes that component, and no glob without `!` decided in step 3: out.

Ignore rules for a path:

- The files are `.rgignore` and `.ignore` in the root and in every directory between the root and the path, and `.gitignore` only inside a walked repository, from the directory of that repository down.
- The first file with a matching line decides: all `.rgignore` files before all `.ignore` files before all `.gitignore` files, within one kind the nearest file first. Within a file the last matching line decides. A line with `!` re-includes, any other line ignores.
- Nothing below an ignored directory is re-included.
- An ignore file is read when it is a regular file, not reached through a link, at most 2,097,152 bytes long and not named by `Exclude`. Otherwise it counts as missing. A line that is no valid pattern is left out. A UTF-8 byte order mark at the start of the file is no part of the first line.
- More rules or pattern bytes than the global constraints allow fail the search with `the ignore files hold too many rules`. Nothing is compiled beyond the bound.
- Nothing above the root is read, nor `.git/info/exclude` or the global excludes for a walked repository.

## 4. Walking a nested repository

The walk runs in the goroutine of `Search`, one repository after the other.

1. A directory is entered only when steps 1, 2 and 4 of section 3 do not take it out.
2. A directory that is a repository of its own is one that `Listing` reports in `repos` or that has an entry `.git`. When its path has a component that starts with `.`, it is entered only when an ignore rule re-includes every such component. A scope does not replace this.
3. Another directory with a hidden component that no ignore rule re-includes is entered only when the scope has a glob without `!`.
4. An entry `.git`, file or directory, is never entered or read, whatever the rules say.
5. Symbolic links and entries that are neither directory nor regular file are left out.
6. In a directory that is a repository of its own, the `.gitignore` files above it do not apply.
7. Between two portions of entries the walk looks at the context. When it is over, the search ends with its error.
8. All entries read in one search are counted together. Above 500,000 the search fails with `nested repositories hold more than 500000 entries; hide them with .ignore`. The limit can be lowered by a test of the package.
9. A directory that cannot be read is skipped.
10. A name whose path is longer than 4,096 bytes is left out, and a directory with such a path is not entered. When the names found are longer than 67,108,864 bytes together, the search fails with the error of rule 8.

Files the walk finds pass section 3 like all others. A file that a nested repository tracks and an ignore rule matches is therefore not searched.

## 5. C3

`openSearch.Search` leaves `Globs` as they are and sets `Exclude` to a function that is true when `dataclass.Rules{C3: secret}.Of(rel)` gives `dataclass.C3`. It looks at the context of the search between two patterns and is true when the context is over; the search then fails with the error of the context. `withoutSecrets` and the second check `hidden.drop` in `Env.run` stay.

## 6. Globs and ignore lines

One parser serves the globs of a scope and the lines of an ignore file. A pattern is matched as one Go regular expression against the path relative to the root, or to the directory of the ignore file.

| Syntax                                           | Meaning                                                                          |
| ------------------------------------------------ | -------------------------------------------------------------------------------- |
| white space at the end                           | removed, unless a backslash escapes it: `tail\ ` matches the name `tail `        |
| empty after that, starts with `#`, or a lone `!` | no glob: neither selects nor excludes, and does not count as a glob of the scope |
| `!` in front                                     | excludes in a scope, re-includes in an ignore file                               |
| `/` in front, or a `/` inside                    | anchored at the root or at the directory of the ignore file                      |
| no `/` except at the end                         | matches at any depth                                                             |
| `/` at the end                                   | matches directories only                                                         |
| `/**` at the end                                 | matches everything below, not the directory itself                               |
| `**` as a whole component                        | any number of components, also none                                              |
| `*`                                              | any number of characters, never `/`                                              |
| `?`                                              | one character, never `/`                                                         |
| `[ab]`, `[a-z]`, `[!a]`, `[^a]`                  | one character of the class or outside of it, never `/`                           |
| `{a,b}`                                          | one of the alternatives                                                          |
| `\x`                                             | the character `x`                                                                |

Matching is case-sensitive. A pattern matches only the path itself: `a` as a scope finds no file below a directory `a`. `**` inside a component, as in `a**`, means the same as `*`. A `]` in first place of a class is a character of it, as in `[]a]`. Braces may be nested.

Invalid are an unclosed `{` or `[`, a `}` without its `{`, a backslash at the end, a reversed range such as `[z-a]`, an empty class such as `[!]`, and a pattern of more than 1,024 bytes. In a scope each of them fails the search with an error that names the glob; in an ignore file the line is left out.

## 7. Opening and reading

1. The package opens files and directories itself with `syscall.Open` for the root and `syscall.Openat` for everything below, with the flags of the global constraints. `os.Root` is not used.
2. A directory is reached from the handle of the root, one component per call. A file is opened from the handle of its directory.
3. A file is read only when `Stat` on its handle shows a regular file of at most 2,097,152 bytes. At most 2,097,153 bytes are read; when that many come, the file is skipped.
4. A file or directory that is missing, cannot be opened or read, has another type or is a link is skipped. It is not logged.
5. Every handle is closed when `Search` returns.

## 8. Workers, limits and result

1. The sorted list is handed out in groups of 16 consecutive files. A worker takes a place of the process for each group and gives it back after the group; the wait ends with the context.
2. A worker looks at the context between two files.
3. The groups are merged in the order of the list, so the result does not depend on the speed of the workers:
   - `Total` counts every matching line; a line counts once.
   - A line in a file for which `Skip` is true is counted in `Skipped` and is no hit.
   - The first `Limit` other lines are `Hits`. A further one sets `Truncated`.
   - When `Total` reaches 5,000 the merge ends; `Truncated` is then also true when `Total > Limit` or `Skipped > 0`.
4. No further group is handed out as soon as the finished groups at the front of the list hold 5,000 matches. A group ends when its own matches reach 5,000, because the merge never reads further. A worker takes no group more than 64 places behind the first unfinished one; it waits for that one or for the context, and holds no place of the process meanwhile. So the matches in memory are bounded.
5. `Skip` is called by one goroutine only.
6. When the context is over after the last worker has ended, `Search` returns an empty result and an error that matches `ctx.Err()`.
7. `Search` and every worker recover a panic in their own goroutine. The panic is logged with its stack, and the search returns an empty result and an error.
8. One place of `explore.limits.search` is held for a whole search, the git call and the walk included, by `Env.run` and `searchSlot` as today.

## 9. Matching

1. **Refused patterns:** an empty pattern, one with `\n` and one with a NUL byte are errors. So is a root that is not absolute.
2. **Case.** When the pattern has a character of `unicode.Lu` or `unicode.Other_Uppercase`, case counts. Otherwise two characters are equal when `unicode.SimpleFold` connects them. `ss` does not match `ß`.
3. **Way.** The result is the same for all patterns as comparing character by character. `bytes.Index` is used when case counts or no character of the pattern has another case, and for an ASCII pattern after folding `A` to `Z` in the buffer, unless the pattern has `k` or `s` and the file holds U+212A or U+017F.
4. **Invalid UTF-8.** An invalid byte in the text equals no character of a pattern when case is ignored.
5. **Word.** With `Word`, the character before the hit and the one after it must not be word characters; the start and the end of a line are fine. Word characters are those of `unicode.L`, `unicode.M`, `unicode.Nl`, `unicode.Nd`, `unicode.Pc`, `unicode.Other_Alphabetic` and `unicode.Join_Control`. An invalid byte next to a hit counts as a word character. After a rejected place the search goes on one character later.
6. **Lines** end at `\n` only; the last one may have no end.
7. **Binary.** A file with a NUL byte anywhere has no hit. UTF-16 files are not decoded.

## 10. Configuration, `doctor`, installer, pins and CI

- `internal/config/schema.go`: `explore.bin.rg` is removed, `explore.limits.rg` is replaced by `explore.limits.search`.
- `internal/doctor/doctor.go`: `rg` leaves `binaries`. The check `explore` stays; its comment no longer names `rg`.
- `install/install.sh`: `PIN_RG_VERSION`, `PIN_RG_SHA256_AMD64` and `PIN_RG_SHA256_ARM64` go, and `rg` goes from `TOOLS`, `CONFIG_TOOL_KEYS`, `CONFIG_PATH_KEYS`, `pin_version` and `tool_source`. The tool state `update` stays.
- `--uninstall --purge` removes an `rg` that stands in `installed-tools.tsv` and leaves one that does not. An upgrade leaves the logged copy and its line in place, and removes the two old keys after a question or with `--yes`. The code for this exists and does not change.
- `.github/scripts/pin-update.sh`: the case and the usage line of `rg` go, and with them the placeholder `@file@`: `sums_url` is `${url%/*}/$sums`.
- `rg` goes from the usage line of `.github/scripts/pin-pr.sh`, from the matrix of `.github/workflows/pin-update.yml`, and from the absent tools, the expected rows and the expected files of `.github/scripts/install-e2e.sh`. The step "Install ripgrep" goes from `.github/workflows/pr.yml`.
- `development/scripts/test/pin-update.test.ts` and `pin-pr.test.ts` use `codebase-memory-mcp` as their example. The case `*.sha256` goes from `development/scripts/test/support/curl.sh`.

## 11. Error handling

| Case                                                                         | Result                                                                                                              |
| ---------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------- |
| refused pattern, relative root, invalid glob in a scope                      | `Search` fails                                                                                                      |
| git is missing or fails                                                      | `Search` fails with the text of section 2; the lens is `error` with it as a gap, the other lenses of the call go on |
| the context ends at any point                                                | `Search` fails with the error of the context; a lens reports `timeout after <its limit> ms`                         |
| more than 500,000 entries or 67,108,864 bytes of names in walked directories | `Search` fails with the text of section 4                                                                           |
| too many ignore rules or globs of a scope                                    | `Search` fails with the text of section 3 or of the global constraints                                              |
| no file handle or no memory left (`EMFILE`, `ENFILE`, `ENOMEM`)              | `Search` fails with the error of the system                                                                         |
| a file, a directory or an ignore file cannot be read or is a link            | skipped, no log line, no gap                                                                                        |
| panic in `Search`, in the walk or in a worker                                | logged, `Search` fails, the daemon goes on                                                                          |

## 12. Tests

The first commits add the package with the moved tests while `internal/backend/rg` still exists. The switch and the removal follow.

### `internal/projcfg`

- `Listing`: tracked, untracked and unmerged files, a submodule, a nested repository, a link; a normal, a shallow and a partial sparse clone; a script in `core.fsmonitor` of the root does not run; a git script that records its arguments and environment.
- Errors with a fake git: two lines on stderr and exit 128 give the cause and the first line, not the command; one that hangs gives the deadline of the context.
- `TestThePatternEnginesAgree` compares the matcher of the data classes with git only.

### `internal/backend/search`

- The tests of `rg_test.go` move without the skip for a missing binary. Removed are `TestScanLimitAfterRgExitedIsNotAnError`, `TestSearchThatRgDidNotFinishIsAnError`, `TestRegexQueryMatchesAsRegex` and the missing binary in `TestMissingBinaryAndEmptyPattern`.
- **Files:** tracked but ignored (found); ignored and untracked with the scopes `*.log` and `**` (not found); `.git/config` with `**` (not found); a hidden file and a file below a hidden directory without a scope (not found) and with `.github/**`, `**/*.yml` and `**` (found); `.ignore` and `.rgignore` with precedence, re-inclusion, a re-included hidden name and a scope that matches an ignored file (not found); an `.ignore` above the root (no effect); an unmerged file (one hit); links to a file and to a directory, a link in place of a tracked directory, a file in place of a tracked link, a named pipe in place of a tracked file (the search ends within a deadline); a deleted tracked file; an unreadable file; files of 2,097,152 and 2,097,153 bytes; a NUL as the first and as the last byte; UTF-16; a name that is not UTF-8.
- **Walk:** a submodule, one that is not checked out, one replaced by a link out of the root; a repository in a repository with its own `.gitignore`; precedence of the three ignore files; a tracked but ignored file (not found); `.git/info/exclude` (no effect); a hidden repository with `**`, with a glob that names it (not found) and re-included by `.ignore` (found); a `.git` that is an empty directory, a broken file, or sets `core.worktree` (no difference). A fake `Git` counts one call, for the root. The bound of entries with a lowered limit; a context that ends during the walk.
- **Globs:** a table with every row of section 6 for files and directories, `a`, `a/`, `/a`, `./a/**`, `!a` and `!a/**` each followed by `a/one.txt`, `#foo`, a lone `!`, `?.go` with `é.go`, `tail\ ` as a scope and as a line of an ignore file, `a**`, `[]a]`, nested braces, and every invalid pattern of section 6 as a scope and as a line of an ignore file.
- **Matching:** a table for case (`k`, `s`, `ä`, `Ä`, `ß`, `ss`, dotless `ı`) and for the word rule (`-z` in `needle-z`, `$foo` in `a$foo` and `x $foo`, `foo(` in `foo(x` and `foo( x`, `foo` in `éfoo`, `foo1`, `_foo`, `foo.bar`, `foox foo`, `aa` in `aaa aa`, marks, `Pc`, invalid bytes).
- The alternatives of braces can be empty: `*.js{,x}` matches `a.js` and `a.jsx`. `rg` drops an empty alternative; the difference is named in `docs/specs/text-search.md` and checked in the comparison.
- **Fuzz, seeds run in CI:** folding against `regexp` with `(?i)` per line on valid UTF-8; the word rule on any bytes against a function that tries every position.
- **Order and limits:** the order of section 3, also across a walked directory; equal results with one worker and with many; the 5,000th match in the middle of a group; `Limit`, `Skip` and `Truncated` together.
- **C3:** an `inotify` watch for `IN_OPEN` on a C3 file, on one inside a submodule and on the target of a link with another name sees no opening, while the same watch sees the opening of a normal file. A goroutine that swaps a normal file for a link to the C3 file during many searches causes none either. A scope that names the C3 file last changes nothing.
- **Failures:** a `Git` that fails, one that waits for its context; a context that ends during the scan; an `Exclude` that panics once during the walk and once in a worker: the search returns an error, and the next search works.
- **Bounds, third part:** a pattern of the data classes with many `**` against a path with 2,048 components; a context that ends inside `Exclude`; a pattern of the data classes of more than 1,024 bytes is refused by the configuration; a git script that writes more names than the lowered bound is stopped.
- **Bounds, second part:** a name of more than 4,096 bytes in git's list; a context that ends inside one file while characters are compared one by one; the number of groups handed out behind a blocked first group; too many globs of a scope.
- **Bounds:** many rules in one file, over a chain of directories and over sibling directories fail the search or end with the context, within a deadline; a long line in an ignore file is left out and in a scope an error; a context that ends while rules are read, matched, and while names are sorted; a path of more than 4,096 bytes; the bound of the bytes of names, lowered by the test; no file handle left.
- **Handles:** `fcntl` with `F_GETFD` shows `FD_CLOEXEC` on the handle of the root, of a directory below it and of a file.
- **Comparison with `rg`:** runs when `AIDEVASSIST_LIVE_RG` names a binary, otherwise it is skipped, also in CI. On this repository and on a synthetic one, 200 patterns (identifiers, lower-case words, punctuation, letters outside ASCII), with and without `Word` and with globs, give the same hits in the same order. On this repository, hits in files that git ignores and, for a query with globs, hits below a hidden directory or in a hidden file are left out on both sides. In the synthetic one, files for which this spec differs from `rg` lie in a directory of their own; its hits are left out and checked one by one on both sides. The same goes for `?` with a character outside ASCII. Comments, trailing blanks, `tail\ `, a lone `!` and a line with braces in a `.gitignore` are part of the normal comparison. A further difference is added to `docs/specs/text-search.md`.

### Other packages

- `internal/lens`, `internal/anchor`: the values `rg` become `text`, also in the tests of `filterable` and `textHits`. `TestEverySearchLeavesOutSecretFiles` checks that `Exclude` is true for `secrets`, a file below it and a `.pem` file, false for `a.ts`, and that the scope arrives unchanged. The sample line `rg = "rg"` in `lang_test.go` gets another key.
- `internal/daemon`: `explore_rg_test.go` becomes `explore_search_test.go`. In place of the missing `rg` a git script that fails only for `ls-files` makes the text lens an `error` and leaves the call answered. `TestReloadKeepsTheSearchSlots` uses `explore.limits.search`.
- `internal/doctor`: no check `bin.rg`; `runAgainstDaemon` no longer skips without `rg`.
- `internal/config`, `internal/configui`: the tests use `explore.limits.search`; those that use `explore.bin.rg` as an example use another key of `explore.bin`.
- `install/test/install.bats`: there are 6 pins. Tests that use `rg` only as an example of an installable tool use `codebase-memory-mcp`, those of the state `update` use `node`; one that then repeats another test is removed. The purge tests keep `rg` as a tool of an earlier version. New: an upgrade with `explore.bin.rg` and `explore.limits.rg` in the configuration and `--yes` removes both keys and leaves the logged copy.

### Live test

A foreground daemon without `rg` in its `PATH` and a real stdio MCP session:

1. A `text` lens, a `symbol` lens and one with a scope answer with `via: "text"`.
2. In a scratch repository a name in a tracked file that an ignore rule matches is found; the binary of `main` returns nothing for it.
3. A lens with the scope `.github/**` finds a line of a workflow.
4. A name in a submodule is found.
5. The new installer runs over an installation of the previous release that has `rg` in `installed-tools.tsv` and both removed keys in its configuration.
6. The arm `replay` of `docs/explore-training.md` runs on equal plans with the binary of `main` and the new one.

## 13. Documentation

- `docs/specs/text-search.md`: status implemented; corrected in the 18 places of the table in the design; the measured numbers.
- `docs/external-programs.md`: step 2 done; `rg` is no longer among the started programs; the measured row of the text search. In "Decisions to confirm" both decisions are confirmed: the first one, that languages without a language server get the text search only after step 4b, by the owner on 2026-12-28; the introduction of the section says that both are confirmed.
- `docs/handover.md`: row 2 is done; the row "Confirm a decision" is done, with the date 2026-12-28; row 4b needs only the numbers of 4a; an entry for the text search under "Done"; the row "Unmerged branch" says that the commit `a53c1ad` changes a removed package and no longer applies.
- `docs/explore.md`: the open rows "step 2" and "no milestone yet"; the state lines of §7.7 and §8; the upstream list; the row "Text search"; the diagram; the package table; the binaries, five in the description of `doctor`; the limits; §8.3 with its heading and table; the anchor row; the rows on filtering and on the LSP cap; the sample configuration; the list of used keys; the tests row.
- `docs/daemon.md`: step 5 of the explore call names the search in the process and `explore.limits.search`.
- `internal/api/explore.go` does not change.

## 14. Acceptance criteria

1. In `services/aidevassist`: `go vet ./...`, `go test -race ./...` and `golangci-lint run` pass.
2. `shellcheck install/install.sh .github/scripts/*.sh`, `bats install/test`, `pnpm lint` and `pnpm -r test` pass.
3. `services/aidevassist/internal/backend/rg` does not exist, and `git grep -n 'backend/rg"' -- '*.go'` has no match.
4. `git grep -niwE 'rg|ripgrep' -- services install/install.sh .github development/scripts units` has matches only below `services/aidevassist/internal/backend/search/`, in `services/aidevassist/internal/doctor/doctor_test.go` and in `development/scripts/test/pin-update.test.ts`.
5. `git grep -nE 'explore\.(bin|limits)\.rg|PIN_RG'` has matches only in `docs/specs/text-search.md`, `docs/external-programs.md`, `docs/build/**` and the upgrade test in `install/test/install.bats`.
6. `aidevassist config set explore.bin.rg x` and `aidevassist config set explore.limits.rg 4` fail with `unknown key`; `aidevassist config show` lists `explore.limits.search` with `4`; `aidevassist doctor` prints no line `bin.rg`.
7. `git diff --stat origin/main...HEAD -- plugins services/aidevassist/go.mod services/aidevassist/go.sum` is empty.
8. In `services/aidevassist`: `go list -f '{{.Imports}}' ./internal/backend/search` has neither `os/exec` nor `internal/projcfg`.
9. The comparison test passes with `AIDEVASSIST_LIVE_RG` set to ripgrep 16.0.0; the pull request says so and names every difference.
10. The live test passes; the pull request says what it did and showed.
11. `replay` on equal plans: the total does not fall. Where it falls because more or other files are searched, the pull request says so and shows the cases.
12. The pull request states the times of the search of `main` and of the new one on this repository and on about 150 MB of sources, the git call included. When the new one takes more than a quarter longer than `rg --sort path` on the large one, the pull request is not merged before the cause is found.
13. The description of the pull request says that a configured `explore.limits.rg` falls back to the default and has to be set again as `explore.limits.search`.
14. `docs/external-programs.md` names no decision as open, and in `docs/handover.md` the rows "Confirm a decision" and 2 are done.

## 15. Known limits

- On a file system that ignores case, a tracked C3 file whose name has another case in git's index than in the pattern is not recognized as C3.
- A scope no longer reaches a file that git ignores. `Read` and `Grep` of the session still do.
- Tracked files that an ignore rule matches, and hidden files that a scope matches, are found now and take places of the evidence limit. An `.ignore` hides them.
- In a nested repository the own matcher reads `.gitignore`, git's index, `.git/info/exclude` and the global excludes are not read. A rare pattern can give another answer than git.
- A nested tree with more than 500,000 entries makes every text search of its root an error until an `.ignore` hides it.
- In a partial clone with a sparse checkout, a `.gitignore` outside the checkout is not applied.
- A file under another name, renamed or with a second hard link, counts by that name for the data classes.
- git's search for untracked files is not parallel and can take most of the time on a very large repository.
- A file system that hangs blocks the search in a read, as other reads of the daemon.
