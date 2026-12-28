# Design: text search in the process

Step 2 of `docs/external-programs.md`, from the accepted specification `docs/specs/text-search.md` ("the spec" below). Go paths without a prefix are relative to `services/aidevassist/`. "Today" is the behavior of ripgrep 16.0.0 with the flags of `internal/backend/rg`, measured on fixtures; git is 2.53.0.

## Goal

- The text search of `explore` runs in the daemon, in a new package `internal/backend/search`. No `rg` process starts any more.
- The files come from one git call for the root. The directories of submodules and nested repositories, which that call only names, are walked in the process. git never runs inside them.
- The interface for the lenses stays: a literal in, path and line out, ordered by both, at most `Limit` hits, all matches counted up to `maxScan`.
- Hits and `backends` say `text` instead of `rg`.
- `rg` leaves the configuration, the installer, the pins, `doctor`, CI, the tests and the documentation.

## Non-goals

- Steps 3 to 5 of `docs/external-programs.md`.
- A migration path or an alias for `explore.bin.rg` and `explore.limits.rg`.
- Regular expressions, a cache of the file list or of results, an index.
- Reading `.gitignore` for the root repository: git does that.
- Changing what a scope means beyond the points in the table below, for example making `scope: ["src"]` cover the directory `src`.
- Rewriting history: `docs/build/**` and `development/explore-training/results/**` keep their mentions of `rg`. The plugin keeps `rg` as a command of the user (`plugins/aidevassist/src/mod/search.ts`, its tests and `assets/README.md`), so it needs no version bump.

## Where the code or ripgrep contradicts the spec

| #   | Spec                                                            | Found                                                                                                                                                                                                                                                                                                                                                                                                                                         | Consequence                                                                                                                                                                                                                                                |
| --- | --------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 1   | the file list is `ExecGit.Worktree`                             | its answer does not tell a submodule from a file: both are plain names. It names an unmerged file once per stage                                                                                                                                                                                                                                                                                                                              | a new method `ExecGit.Listing` adds `--stage`, whose mode `160000` marks a submodule; untracked names come without that prefix. The search removes duplicates. `Worktree` stays for the language servers                                                   |
| 2   | ignored and not tracked: skipped, "the same"                    | today a positive glob lifts every ignore rule for the files it matches: `*.log` finds an ignored `ignored.log`, and `**` reaches `.git/config`                                                                                                                                                                                                                                                                                                | **changed:** an ignored, untracked file is never searched, whatever the scope says. It is build output or local state, and git does not list it. `.git` is never entered                                                                                   |
| 3   | hidden: skipped, "the same"                                     | without a glob yes. A positive glob finds a hidden file it matches. Below a hidden directory it finds one only when a glob matches that directory too: `**` does, `.github/**` alone does not                                                                                                                                                                                                                                                 | **changed:** a positive glob that matches a file lifts the hidden rule for it, at any depth. `.github/**` finds the workflows, and so does `**/*.yml`                                                                                                      |
| 4   | `.ignore`, `.rgignore`: respected                               | a positive glob lifts their rules for a file it matches, but not for a file below an ignored directory                                                                                                                                                                                                                                                                                                                                        | **changed:** ignore rules always hold, with and without a scope. They are the way to hide tracked generated files, and a scope such as `**/*.go` must not bring those back                                                                                 |
| 5   | binary: a NUL in the first 8 KiB                                | a NUL in the first read gives no hit at all, also one after 70 KB; one after 1 MB cuts the file there                                                                                                                                                                                                                                                                                                                                         | a NUL anywhere in the file makes it binary, so no file gains hits that `rg` left out. **Changed:** the hits in front of a late NUL go too. The file is in memory anyway, and the rule needs no boundary                                                    |
| 6   | not mentioned: UTF-16                                           | `rg` finds text in UTF-16 files with a byte order mark                                                                                                                                                                                                                                                                                                                                                                                        | **changed:** they hold NUL bytes and count as binary, as they do for git. No other reader of the daemon decodes them                                                                                                                                       |
| 7   | not mentioned: a re-included hidden name                        | `!.hid` in `.ignore` and `!.hidden.txt` in `.gitignore` make hidden names visible                                                                                                                                                                                                                                                                                                                                                             | kept for `.ignore` and `.rgignore`, and for `.gitignore` inside a walked directory. **Changed** for the `.gitignore` files of the root repository, which only git reads: a name they re-include stays hidden without a scope that matches it               |
| 8   | `.ignore`: the same                                             | `!name` in `.ignore` re-includes a file that `.gitignore` ignores                                                                                                                                                                                                                                                                                                                                                                             | kept inside a walked directory. **Changed** for the root, as in 2: git does not list the file                                                                                                                                                              |
| 9   | not mentioned: ignore files above the root                      | `rg` reads an `.ignore` above the root                                                                                                                                                                                                                                                                                                                                                                                                        | **changed:** nothing outside the root is read, so the same root gives the same answer wherever it lies                                                                                                                                                     |
| 10  | the fast path folds ASCII, other letters take the slow path     | `k` finds U+212A (Kelvin sign), and by the same rule `s` finds U+017F (long s)                                                                                                                                                                                                                                                                                                                                                                | the condition is exact, see [Matching](#matching)                                                                                                                                                                                                          |
| 11  | hits in path order                                              | the order is by component: `a/x` comes before `a-b/x` and before `a.go`, unlike plain byte order                                                                                                                                                                                                                                                                                                                                              | kept. It decides which hits fall under the limit                                                                                                                                                                                                           |
| 12  | a cancelled context ends a search between two files             | nothing says what a panic does. `Env.run` recovers only in its own goroutine; a panic in a worker would end the daemon, where the `rg` process ended alone                                                                                                                                                                                                                                                                                    | `Search` and every worker recover, so a panic anywhere in the package fails the search with an error and never ends the daemon                                                                                                                             |
| 13  | submodule, nested repository: each one is listed by git in turn | not safe (reproduced). git would run with the configuration of that repository, which can start programs: a promisor remote with `remote.origin.uploadpack` during a lazy fetch that `--exclude-standard` triggers, or `core.fsmonitor`. `core.worktree` moves the listing elsewhere. With an empty directory as `.git`, git answers for the repository above, without end. A submodule replaced by a symbolic link leads git out of the root | **changed:** these directories are walked in the process, see [Walking a nested repository](#walking-a-nested-repository)                                                                                                                                  |
| 14  | tracked although an ignore rule matches: searched               | the walk cannot know what a nested repository tracks                                                                                                                                                                                                                                                                                                                                                                                          | **changed** for submodules and nested repositories only: such a file is skipped there, as `rg` does today                                                                                                                                                  |
| 15  | ignored and not tracked: skipped                                | today `.git/info/exclude` of a nested repository and the global excludes of the user apply there                                                                                                                                                                                                                                                                                                                                              | **changed:** the walk reads neither, so files that only they ignore are searched there. Both lie in git's configuration, which the search does not read; an `.ignore` hides such files                                                                     |
| 16  | nested repository: searched                                     | today one below a hidden directory is entered when a glob matches that directory (`**`) or an ignore rule re-includes it                                                                                                                                                                                                                                                                                                                      | **one rule:** a directory that is a repository of its own and has a hidden component in its path is walked only when an ignore rule re-includes each hidden component. A scope alone does not lift this: worktrees below `.claude/` would repeat every hit |
| 17  | not mentioned: the size of a nested tree                        | `rg` walks until the lens times out                                                                                                                                                                                                                                                                                                                                                                                                           | **changed:** more than 500,000 directory entries in the walked directories of one search are an error that names `.ignore` as the remedy                                                                                                                   |
| 18  | globs keep the meaning of `rg --glob`                           | `?` matches one byte, so `?.go` does not find `é.go`                                                                                                                                                                                                                                                                                                                                                                                          | **changed:** `?` and a class match one character, which is what a caller means                                                                                                                                                                             |

`docs/specs/text-search.md` is corrected in these places in the same pull request.

Kept as today, without a deviation:

- `a`, `a/` and `/a` alone find nothing, because a file below does not match them. `./a/**` finds nothing. A slash inside anchors a pattern at the root. Braces, classes and `\` escapes work, braces also in `.ignore`. Matching is case-sensitive, also in ignore files.
- `!a` and `!a/**` take out the tree. `!a/**` followed by `a/one.txt` finds that file; `!a` followed by `a/one.txt` finds nothing, because the directory itself is excluded.
- White space at the end of a glob is trimmed unless a backslash escapes it: `tail\ ` finds only the file `tail `, and the same line in `.ignore` hides exactly that file. A glob that is then empty, one that starts with `#` (a comment) and a lone `!` count as no glob: they neither select nor exclude, and a scope of nothing else searches the whole root.
- An unclosed `{` or `[` in a scope is an error of the lens.
- A pattern with a line break is an error. So is one with a NUL byte, which cannot be passed to a process today.
- 2,097,152 bytes are searched, one byte more is not. A path that is not valid UTF-8 is left out.
- An invalid byte next to a hit prevents a word match.

## Approach

### Components

| File                                      | Content                                                                                                                                                   |
| ----------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `internal/backend/search/search.go` (new) | `Searcher`, `Git`, `Query`, `Hit`, `Result`, `Search`: checks, workers, merge in path order                                                               |
| `internal/backend/search/files.go` (new)  | the list and its order, the rules per directory, which file is searched                                                                                   |
| `internal/backend/search/walk.go` (new)   | the walk of the nested directories                                                                                                                        |
| `internal/backend/search/open.go` (new)   | opening directories and files without following a link                                                                                                    |
| `internal/backend/search/glob.go` (new)   | the matcher for scopes and ignore files                                                                                                                   |
| `internal/backend/search/match.go` (new)  | smart case, folding, the word rule, lines, the binary check                                                                                               |
| `internal/backend/rg/`                    | removed; its tests move first                                                                                                                             |
| `internal/projcfg/git.go`                 | new method `ExecGit.Listing`                                                                                                                              |
| `internal/lens/lens.go`                   | `backendRG = "rg"` becomes `backendText = "text"`; it is used for `Via` and `Backends` in `lens.go`, `lang.go`, `diff.go`, `companion.go` and `filter.go` |
| `internal/lens/class.go`                  | `openSearch` sets `Query.Exclude` and leaves the globs alone                                                                                              |
| `internal/anchor/anchor.go`               | the types of `Searcher` and the comment on the order                                                                                                      |
| `internal/daemon/server.go`               | `Search: search.Searcher{Git: git}` with the `ExecGit` of the configuration; the slots come from `explore.limits.search`                                  |
| `internal/dataclass/dataclass.go`         | comments only: the patterns go to git and Claude Code. `Expand` stays for `ExecGit.Changes`                                                               |

`internal/plan` uses `ExecGit.Files` and no text search; it does not change. The journal, `cli measure` and the plugin have no field or constant for the backend name; the journal line then holds `text` in `backends`.

### Interfaces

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
	// Skip is unchanged: files whose matches are counted in Result.Skipped and are no hits.
	Skip func(rel string) bool
}

func (s Searcher) Search(ctx context.Context, q Query) (Result, error)

// Listing returns the files below dir that git does not ignore, tracked or not, and the directories
// of submodules and nested repositories, all relative to dir. A symbolic link and a tracked file
// that was deleted are among the files, and an unmerged file is there once per stage. Only ctx
// limits the call.
func (g ExecGit) Listing(ctx context.Context, dir string) (files, repos []string, err error)
```

`Hit` and `Result` keep their fields; `Regex` goes from `Query`. `lens.Searcher`, `lens.Env.Search`, `anchor.Searcher`, `searchSlot`, `textAnswer` and `addMentions` keep their shape and change only the types. The backend gets a small interface instead of an import of `projcfg`, as `plan.Planner` has it; tests can then fail or count the calls.

A search either covers everything that these rules select and that it can read, or it fails. A file or directory that cannot be read is skipped without a hint, as today. There is no result that says "a part was not searched", so no caller, the anchor search included, has to pass one on.

### The git call

`Listing` runs one command, for the root only, with the binary of `explore.bin.git`:

```text
git -C <root> -c core.fsmonitor=false ls-files -z --stage --cached --others --exclude-standard
```

- The environment is that of `proc.Env` with `LC_ALL=C`, `GIT_NO_LAZY_FETCH=1` and an empty `GIT_ALLOW_PROTOCOL`: nothing of a session, no fetch of a missing object, no transport. The root is the repository the user works in, and the daemon already runs git there; the three settings only keep a listing from starting anything. Measured: with them the listing exits 0 in a normal, a shallow and a partial sparse clone and fetches nothing; in the partial one a `.gitignore` outside the sparse checkout is not applied. A test keeps this.
- An entry `<mode> <hash> <stage>\t<name>` is tracked, any other entry is untracked. Mode `160000` and a trailing slash mark a repository. `--stage` stays, because it is the only way to learn of a submodule before the first file is read.
- The search cleans every name and drops those that are not local (`filepath.IsLocal`), are the root itself, have a component `.git`, or are not valid UTF-8. An untracked file whose name looks like a tracked entry is misread; it then names another place below the root, to which all rules apply, or nothing.
- **Limit:** only the context of the lens. The 30 s of `trackedTimeout` do not apply: they would end as the same error as the deadline of the lens, and the lens would report its own, longer time.
- **Error:** a context that is over is returned as such and becomes `timeout after N ms`. Everything else is `git ls-files: <cause>: <first line of stderr>`, without the command line: a gap has room for 120 bytes.

**No cache.** Each search asks git once, as `rg` walks the tree once per search today. The trial that needed 236 ms for 151 MB, against 239 ms with `rg`, included this call. Several lenses of one call each list the files, and an `impact` lens with `base` does so once per symbol the graph does not know, as today. A cache would need a rule for files written between two searches; the open row for caches in `docs/explore.md` stays the place for it.

### Walking a nested repository

Each directory that `Listing` reports as a repository is walked, one after the other in the goroutine of `Search`, which recovers a panic there as every worker does:

1. The directory must pass steps 1, 2 and 4 of the next section and row 16. If the name is no directory any more, it goes to the files when it is a regular file and is left out otherwise.
2. Its entries are read in portions of 1,024. Between two portions the walk looks at the context and adds to the count of row 17.
3. A subdirectory is entered under the same steps; a hidden one, not re-included by an ignore rule, only when the scope has a positive glob, because a file below may match it. An entry `.git` is never entered or read, whatever the rules say. Links and everything that is neither directory nor regular file are left out.
4. A subdirectory that has an entry `.git` is a repository of its own: row 16 applies, and the `.gitignore` files above it do not.
5. A directory that cannot be read is skipped like a file that cannot be read.

The names found join the list, relative to the root, so that scope, `.ignore` and C3 always see the path from the root. The whole list is then sorted by component and freed of duplicates. The end of the walk is certain: it follows no link, so every step goes deeper.

The count is a bound for memory: 500,000 names take some 50 MB. A repository that is ignored in the root is not reported by git and not walked, and `node_modules` of a nested one is usually ignored there.

### Which file is searched

For a file, in this order; the state of a directory is computed once per search and shared by the workers:

1. `Exclude` says yes for the file or a directory above it: out.
2. The last glob of the scope that matches a directory above it starts with `!`: out.
3. The last glob that matches the file starts with `!`: out. No glob matches it and the scope has a positive one: out.
4. An ignore rule matches the file or a directory above it: out. All `.rgignore` files on the path come before all `.ignore` files, and those, inside a walked repository, before its `.gitignore` files. Within one kind the nearest file comes first, within a file the last matching line wins, and `!` re-includes. Nothing below an ignored directory can be re-included.
5. A component starts with `.`, no ignore rule re-includes that component, and no positive glob matched the file in step 3: out.

Ignore files are read from the disk per directory, because `.ignore` is often ignored by git itself. They are read like every other file: regular, not through a link, at most 2 MiB, and not when `Exclude` names them. A line that is no valid pattern is left out. `.gitignore` is read with the same matcher as the other two, so braces have a meaning there that git does not give them. The comparison test has such a line.

**C3.** `openSearch.Search` sets `Exclude` to a function that asks `dataclass.Rules{C3: secret}.Of(rel)` for `C3`. The matcher of the data classes thus decides itself, no pattern is translated into a glob, and the order of the scope cannot undo it, also inside submodules. The second check in `Env.run` (`hidden.drop`) stays.

### The glob matcher

One parser reads the globs of a scope and the lines of an ignore file. One pattern becomes one Go regular expression, matched against the path relative to the root or to the directory of the ignore file. Go's `regexp` works in linear time, so no scope can hang the daemon. White space at the end goes unless a backslash escapes it, `#` starts a comment, `!` negates, a leading `/` or a slash inside anchors, a trailing `/` means directories only, `/**` at the end covers what lies below but not the directory. `*` does not match `/`, `**` as a component matches any number of components, `?`, `{a,b}`, `[a-z]`, `[!a]`, `[^a]` and `\x` work; `?` and a class never match `/`. An error names the glob and fails the search; in an ignore file it only drops the line.

### Opening without following a link

`os.Root` keeps a path inside the root but follows links that stay inside, also when asked not to. Such a link could lead to a C3 file. So the package opens every component itself with `syscall.Openat` of the standard library:

- Every open, that of the root included, sets `O_CLOEXEC`. `syscall.Open` and `syscall.Openat` do not set it themselves, unlike `os.Open` and `os.Root`; without it, git and the language servers that the daemon starts meanwhile would inherit the handles (measured with Go 1.26.8).
- The root is opened once with `O_DIRECTORY|O_CLOEXEC`. A directory below it is reached from there, component by component, with `O_DIRECTORY|O_NOFOLLOW|O_CLOEXEC`. A worker keeps the handle of its last directory while the next files lie in the same one.
- A file is opened from the handle of its directory with `O_NOFOLLOW|O_NONBLOCK|O_CLOEXEC`; a pipe therefore does not block. `Stat` on the handle must show a regular file of at most 2 MiB before anything is read.
- At most 2 MiB and one byte are read. A file that grew beyond the limit is skipped; one that changed during the read is searched as it was read.

**What this guarantees:** the kernel refuses a link at every component, at the moment of the open. There is no check before the open that a later change could outrun. So no name that `Exclude` names is opened, and no other name can lead through a link to such a file or out of the root. What remains is what `docs/daemon.md` says of the data classes: a file that was renamed, or has a second hard link, under a name that is not listed counts by that name.

Whatever fails here (missing, no permission, another type, a link) skips the file, and the rest counts. It is not logged, because it would be repeated with every search.

### Workers, memory and limits

- The sorted list is handed out in groups of 16 consecutive files. A search starts at most `GOMAXPROCS` workers. A worker takes one of `GOMAXPROCS` places **of the whole process** for each group, with the context in the `select`. So the files in memory are bounded by `GOMAXPROCS` times 2 MiB over all searches, not by `explore.limits.search` times that. The buffers come from a `sync.Pool`.
- The result of a group is a list of line numbers per file, at most `maxScan` (5,000) per file. The groups are merged in path order by the rules of today's `read`: `Total` counts every line, `Skip` takes hits out, the first `Limit` others are hits, and at 5,000 matches the merge ends with the same `Truncated` rule. As soon as the finished groups at the front hold 5,000 matches, no further group is handed out. The result does not depend on which worker is faster.
- `Skip` is called in the merge only, by one goroutine.
- One slot of `explore.limits.search` covers a whole search with its git call and its walk. `Env.run` and `searchSlot` hold it as today, so at most that many searches list files at once.
- Between two files a worker looks at the context. After the last worker has ended, a context that is over makes `Search` return its error and nothing else.

### Matching

**Case.** A pattern is case-sensitive when one of its characters is upper case: `unicode.Lu` or `unicode.Other_Uppercase`. Otherwise case is ignored with simple folding, that is `unicode.SimpleFold`. Three ways follow from the pattern:

| Pattern                                                               | Way                                                                                                            |
| --------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------- |
| has an upper-case character, or no character with another case at all | `bytes.Index` on the text as it is                                                                             |
| ignores case, ASCII only                                              | `A` to `Z` are folded in the buffer of the worker, in place, so every offset stays; then `bytes.Index`         |
| ignores case, with a character outside ASCII                          | the slow way: compare character by character with the folded pattern from every start; the text is not changed |

An ASCII pattern with a `k` or an `s` takes the slow way for a file that holds the bytes of U+212A or U+017F. These are the only characters outside ASCII that fold to an ASCII letter. An invalid byte in the text never equals a character of the pattern.

**Word.** The character before a hit and the one after it must be no word characters, also when the pattern itself starts or ends with something else: `-z` in `needle-z` is no hit. A word character is a letter, a mark, `Nl`, `Nd`, `Pc`, `Other_Alphabetic` or `Join_Control` of the `unicode` tables. An invalid byte next to a hit counts as a word character. After a rejected candidate the search goes on one character later, so `aa` is found in `aaa aa`.

**Lines** end at `\n`. After a hit the search jumps to the next line, so a line counts once.

### Doctor, configuration

- `internal/config/schema.go`: `explore.bin.rg` goes; `explore.limits.rg` becomes `explore.limits.search` (`Strict`, default 4, 1 to 32).
- `internal/doctor/doctor.go`: `rg` leaves `binaries`. The check `explore` runs the text search as before; its comment changes.

### Installer, pins, CI

- `install/install.sh`: the three `PIN_RG_*` lines, the rows in `TOOLS`, `CONFIG_TOOL_KEYS` and `CONFIG_PATH_KEYS`, and the cases in `pin_version` and `tool_source`. The state `update` stays; `node` uses it. `--uninstall --purge` and `configure_repair` need no change, as in step 1: the log is read whatever `TOOLS` holds, and unknown keys are removed after a question or with `--yes`.
- `.github/scripts/pin-update.sh`: the case and the usage line. Only `rg` used the placeholder `@file@`, so `sums_url` becomes `${url%/*}/$sums` and the comment changes. `.github/scripts/pin-pr.sh`: the usage line. `.github/workflows/pin-update.yml`: the matrix. `.github/workflows/pr.yml`: the step "Install ripgrep". `.github/scripts/install-e2e.sh`: the list of tools that must be absent, the expected row and the expected file.
- `development/scripts/test/pin-update.test.ts` and `pin-pr.test.ts` use `codebase-memory-mcp` as their example instead of `rg`. The case `*.sha256` in `development/scripts/test/support/curl.sh` goes.
- `.github/scripts/pins.sh` reads `TOOLS` and needs no change; `pins.yml`, `units/` and `.golangci.yml` do not name `rg`.

### Documentation

- `docs/specs/text-search.md`: status implemented, corrected as in the table above, measured numbers.
- `docs/external-programs.md`: step 2 done, `rg` no longer among the started programs, the measured row.
- `docs/handover.md`: row 2 done, an entry under "Done", and the row "Unmerged branch": its commit `a53c1ad` changes the removed package and no longer applies.
- `docs/explore.md`: the open rows "step 2" and "no milestone yet", the state lines of §7.7 and §8, the upstream list, the row "Text search", the diagram, the package table, the binaries (five instead of six in `doctor`), the limits, the heading and table of §8.3, the anchor row, the rows about filtering and about the LSP cap, the sample configuration, the list of used keys, the tests row.
- `docs/daemon.md`: step 5 of the explore call.
- The descriptions of the MCP tool in `internal/api/explore.go` name no backend and stay.

## Rejected alternatives

| Alternative                                                                         | Reason                                                                                                                                                         |
| ----------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| git in nested repositories, with switches against each known way to start a program | the caller decided against it: the configuration of a nested repository is foreign input, and `core.fsmonitor` is only one of the ways                         |
| Walking the root in the process as well                                             | a second reading of git's rules for the repository that matters most; tracked files that a rule matches would stay hidden, and global excludes would not apply |
| Leaving nested repositories and submodules out                                      | the spec keeps them searched, as today                                                                                                                         |
| Reading the index of a nested repository in Go                                      | only to find tracked files that an ignore rule matches; it adds a parser for a format of git                                                                   |
| `Worktree` plus an `Lstat` of every file to find submodules                         | one more system call per file before the first one is read, only for what git can say in the same call                                                         |
| `git grep`                                                                          | it does not search untracked files, submodules and nested repositories in one call, and has no smart case                                                      |
| A Go module for gitignore patterns                                                  | the scope needs the dialect of `rg --glob` with braces and directory rules; a module covers the smaller part and is a dependency                               |
| `path.Match` for the globs                                                          | no `**`, no braces, no `[!a]`                                                                                                                                  |
| Keeping the C3 patterns as globs behind the scope                                   | the order would carry a security rule, and `Of` is already the matcher of these patterns                                                                       |
| A file list shared by the lenses of one call                                        | it needs a second interface through `Env` and gains only the git call; measure first                                                                           |
| `os.Root` with `Lstat` before and a comparison after the open                       | a link that appears in between leads to the opening of a C3 file, though not to reading it                                                                     |
| Cutting a nested tree that is too large and going on                                | the answer would look complete. An error names the remedy                                                                                                      |
| Reading with `mmap`                                                                 | a file that shrinks ends the process with a signal                                                                                                             |

## Error handling

| Case                                                        | Result                                                                                                                                              |
| ----------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------- |
| empty pattern, a line break or a NUL in it, a relative root | error                                                                                                                                               |
| invalid glob                                                | error that names the glob                                                                                                                           |
| git is missing or fails                                     | error `git ls-files: <cause>: <first line of stderr>`; the lens is `error` with this gap, the call goes on                                          |
| the context ends, also during the git call or the walk      | the error of the context, for example `timeout after 20000 ms`; never a part of a result                                                            |
| more than 500,000 entries in walked directories             | error `nested repositories hold more than 500000 entries; hide them with .ignore`                                                                   |
| a file or a directory cannot be read, or is a link          | skipped, the rest counts                                                                                                                            |
| panic in a worker, in the walk or elsewhere in `Search`     | recovered in the goroutine where it happens, logged with its stack like the panic in `Env.run`, the search fails with an error, the daemon lives on |

## Tests

Tests come first. The first commits add the package with the moved tests while `internal/backend/rg` is still there; the switch and the removal follow.

- **Moved:** the tests of `rg_test.go` without their skip for a missing binary. Those of the process go (`TestScanLimitAfterRgExitedIsNotAnError`, `TestSearchThatRgDidNotFinishIsAnError`, the missing binary), and `TestRegexQueryMatchesAsRegex`.
- **`Listing`:** tracked, untracked, unmerged, a submodule, a nested repository, a link; a normal, a shallow and a partial clone; a script in `core.fsmonitor` of the root does not run; a git script that sees the environment and the arguments. Errors with a fake git: it writes two lines to stderr and exits 128 (the error holds the cause and the first line, not the command); it hangs (the error is the deadline of the context, and a lens reports its own time).
- **Files:** one case per row of the spec's table and of the deviations: tracked but ignored, ignored and untracked with `*.log` and `**`, `.git/config` with `**`, hidden with and without a scope, `.ignore` and `.rgignore` with re-inclusion and precedence, an `.ignore` above the root, an unmerged file (one hit), links to a file, to a directory and in place of a tracked directory, a file in place of a tracked link, a named pipe in place of a tracked file (within a deadline), sizes at the limit and one above, a NUL as the first and as the last byte, UTF-16, a name that is not UTF-8.
- **Walk:** a submodule, one that is not checked out, one replaced by a link out of the root (nothing found), a repository in a repository with its own `.gitignore`; precedence of the three files; a tracked but ignored file there is skipped; `.git/info/exclude` there has no effect; hidden repositories by the rule of row 16, with `**`, with a glob that names them, and re-included; a `.git` that is an empty directory, a broken file, or has `core.worktree` changes nothing. The fake `Git` counts exactly one call, for the root. The bound of row 17 with a small limit set by the test; a context that ends during the walk.
- **Globs:** a table with every pattern of the measured list, for files and directories: also `#foo`, trailing blanks, `tail\ ` as a scope and as a line of an ignore file, a lone `!`, `?` with a character outside ASCII, and the invalid ones.
- **Matching:** a table for smart case (`k`, `s`, `ä`, `ß`, `ss`, dotless `ı`) and the word rule as measured, with marks, `Pc` and invalid bytes. Two fuzz tests, whose seeds run in CI: folding against `regexp` with `(?i)` per line, on valid UTF-8 only, because `regexp` reads an invalid byte as U+FFFD; the word rule, on any bytes, against a function that tries every position.
- **Order and limits:** order by component (`a/x`, `a-b/x`, `a.go`, `z-1.txt`), also across a walked directory; equal results with one worker and with many, under `-race`; the 5,000th match in the middle of a group; `Limit`, `Skip` and `Truncated` together.
- **C3:** a watch with `inotify` (`syscall.InotifyAddWatch`, `IN_OPEN`) on a C3 file, on one inside a submodule, and on one that a link with an open name leads to sees no opening; the same watch sees the opening of a normal file. A goroutine that swaps a normal file for a link to the C3 file during many searches causes no opening either. A scope that names the C3 file last changes nothing. `TestEverySearchLeavesOutSecretFiles` checks `Exclude` and that the scope reaches the search unchanged.
- **Failures:** a `Git` that fails or waits for its context; a cancelled context during the scan; an `Exclude` that panics once during the walk and once in a worker: both times the search returns an error and the next search works.
- **Handles:** `fcntl` with `F_GETFD` shows `FD_CLOEXEC` on the handle of the root, of a directory below it and of a file.
- **Comparison with `rg`** when `AIDEVASSIST_LIVE_RG` names a binary, as in the spec: this repository and a synthetic one, 200 patterns with and without `Word` and with globs. Files of the deviations lie in a directory of their own; its hits are left out of the comparison and checked one by one on both sides. The globs of row 18 are checked in the same way; comments, trailing blanks and a lone `!` are part of the normal comparison. If `rg` turns out to differ elsewhere, the difference is added to the spec. CI has no `rg` and does not run this test.
- **Lens, daemon:** the values `rg` in the tests of `internal/lens`, `internal/anchor` and `internal/daemon` become `text`; `filterable` and `textHits` with the new name. `explore_rg_test.go` becomes `explore_search_test.go`; the test of a missing `rg` uses a git script that fails only for `ls-files`. `TestReloadKeepsTheSearchSlots` uses the new key.
- **Others:** `TestThePatternEnginesAgree` compares the matcher and git only; `doctor` has no `bin.rg`, and its tests no longer skip without `rg`; the key names in `config_test.go`, `paths_test.go` and `configui/table_test.go`.
- **Installer (`bats`):** six pins instead of nine. A test that uses `rg` only as an example of an installable tool uses `codebase-memory-mcp`; the tests of the state `update` use `node`; one that then repeats an existing test goes. The purge tests keep `rg` as a tool that an earlier version installed. New: an upgrade with `explore.bin.rg`, `explore.limits.rg` and `--yes` removes both keys and leaves the logged copy.
- **Live test:** as in the spec, on a daemon without `rg` in its `PATH`, plus a scope `.github/**`, a repository with a submodule, and the installer over an installation of the previous release with `rg` in its log and both keys in its configuration. Then `replay` on equal plans before and after.

## Acceptance criteria

1. In `services/aidevassist`: `go vet ./...`, `go test -race ./...` and `golangci-lint run` pass; `shellcheck install/install.sh .github/scripts/*.sh`, `bats install/test`, `pnpm lint` and `pnpm -r test` pass.
2. `services/aidevassist/internal/backend/rg` does not exist, and `git grep -n 'backend/rg"' -- '*.go'` has no match.
3. `git grep -niwE 'rg|ripgrep' -- services install/install.sh .github development/scripts units` has matches only below `services/aidevassist/internal/backend/search/`, in `services/aidevassist/internal/doctor/doctor_test.go` (no check `bin.rg`) and in `development/scripts/test/pin-update.test.ts` (the unknown tool). The sample line `rg = "rg"` in `internal/lens/lang_test.go` gets another key. `git grep -nE 'explore\.(bin|limits)\.rg|PIN_RG'` has matches only in `docs/specs/text-search.md`, `docs/external-programs.md`, `docs/build/**` and the upgrade test in `install/test/install.bats`.
4. `aidevassist config set explore.bin.rg x` and `aidevassist config set explore.limits.rg 4` fail with `unknown key`; `explore.limits.search` is listed with the default 4; `aidevassist doctor` has no line `bin.rg`.
5. `go.mod` and `go.sum` do not change.
6. No file of `internal/backend/search` outside its tests imports `os/exec`.
7. The comparison test passes against ripgrep 16.0.0; the pull request says so and names every difference.
8. The live test passes without `rg` in the `PATH` of the daemon.
9. `replay` on equal plans before and after: the total must not fall. Where it falls because more or other files are searched, the pull request says so and shows the cases.
10. The pull request states the times of both searches on this repository and on about 150 MB of sources, git call included. If the new one takes more than a quarter longer than `rg --sort path` on the large one, find the cause before merging.
11. The description of the pull request says that a configured `explore.limits.rg` goes back to the default and has to be set again under its new name.

## Risks

- **More hits.** Tracked files that an ignore rule matches, and hidden files under a scope, are searched now. They can push others out of the evidence limit. `replay` shows it; `.ignore` hides such files.
- **Fewer hits.** A scope no longer reaches ignored files, and ignored output is sometimes what somebody looks for. The tools `Read` and `Grep` of the session still reach it.
- **Two readings of ignore rules.** git reads them for the root, the own matcher for nested repositories. A rare pattern can give another answer there, as it can with `rg` today.
- **A nested tree above the bound** makes every text search of that root an error until an `.ignore` hides it. The error says so. `rg` may have answered within the lens timeout there; that was not measured.
- **git's untracked scan** has to read every directory and is not parallel. On a very large repository it can take most of the time of a search. Today's `rg --sort path` walks on one thread too. Criterion 10 measures it.
- **Load.** The search now runs inside the daemon and competes with other requests for the processors. The limit for the whole process bounds it.
- **A file system that hangs** blocks a worker in a read, and the search with it, as other reads of the daemon do.

## Decisions

1. git's list is the only source for the root; ignored and untracked files are out of reach for every scope (deviations 2 and 8).
2. No git process runs for a submodule or a nested repository; their directories are walked in the process (decided by the caller, deviations 13 to 17).
3. A positive glob lifts the hidden rule at any depth, never an ignore rule and never C3 (deviations 3 and 4). For a hidden nested repository only an ignore rule lifts it (deviation 16).
4. C3 is a function on the path, checked first.
5. One `git ls-files` per search, no cache, without fsmonitor, lazy fetch and transports, limited by the context of the lens. `--stage` stays, because it names the submodules.
6. The walk ends with an error above 500,000 entries. A search covers everything it can read or is an error; what cannot be read is skipped without a hint, as today.
7. Order by component, as today.
8. A NUL anywhere makes a file binary, so UTF-16 is binary too (deviations 5 and 6).
9. An own glob matcher on Go's `regexp`, one parser for scopes and ignore files; no new dependency.
10. Directories and files are opened component by component with `O_NOFOLLOW`, not through `os.Root`, because only this never opens a C3 file through a link.
11. `GOMAXPROCS` readers for the whole process, so memory does not grow with `explore.limits.search`.
12. Both `via` and `backends` say `text`.
13. No file of a plugin changes. The stored results of the training stay as they are.

## Open questions

None. The spec, the decision of the caller, the measurements and the code answer everything that changes the design. The open question of the spec, tracked generated files, stays there: `.ignore` hides them, and a group that is searched last is only worth building when it turns out to be common.
