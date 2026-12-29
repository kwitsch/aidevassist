# Plan: move across file systems without `mv`

Goal: `moveAcross`, which `tree.move` calls when a rename fails with `EXDEV`, moves the entry in Go. The binary starts no `mv`. This is step 5 of `docs/external-programs.md`.

Spec: `spec.md` (decided; this plan repeats what an implementer needs).

Conventions for every task:

- Go paths without a prefix are below `services/aidevassist/`; `go` and `golangci-lint` run in that directory. Everything else runs at the top of the checkout.
- `TRIAL` is the directory `trial/` beside this plan file. It holds the finished and reviewed files `move.go`, `move_test.go`, `tree.go`, `tree_test.go`, `go.mod` and `go.sum`, flat. When it is missing, stop and report that; do not write the code yourself.
- The tasks run one after the other in one checkout. Each ends with exactly one commit on a tree that builds and passes tests and lint.
- The tests need the default `TMPDIR`: a long one breaks the socket paths of the daemon tests.
- `dprint` leaves out `.claude/worktrees`, where this checkout may lie. Its command therefore always gets the option `--excludes-override` with the list of the toolchain section below. To repair formatting run the same command with `fmt` instead of `check`.
- The machine of this run has a processor without AVX2: the build and the tests of the plugin and `pnpm lint` run only in CI. No file of a plugin changes. The race detector runs here for `internal/flow` and in CI for all packages.

## Global Constraints

- Signature: parameters and result type of `func moveAcross(ctx context.Context, from, to string) error` unchanged; the result may be named (`(err error)`)
- New production file: `services/aidevassist/internal/flow/move.go`
- New test file: `services/aidevassist/internal/flow/move_test.go`
- Linux only
- New module: none
- `golang.org/x/sys`: `v0.50.0`, direct requirement
- Temporary name `tmp`: the bare name `".aidevassist-move-"+rand.Text()` (`crypto/rand`), created in the parent of `to`; only `os.Rename` and `os.RemoveAll` join it to that directory
- Mode of a directory while it is filled: `0o700`
- Mode of a file while it is written: `0o600`
- Kept mode bits: `0o7777`
- setuid kept only when the copy has the uid of the source
- setgid kept only when the copy has the gid of the source
- Kept time: modification time in nanoseconds; access time `UTIME_OMIT`
- Not kept: hard links, extended attributes and ACLs, owner, group, access time, sparse holes
- Recursion in the new code: none
- Every handle is closed on every path
- `ctx.Err()` is looked at before each entry and right before the rename, nowhere else
- A file is copied with one `io.Copy`
- Unchanged: `tree.move`, `tree.moveAll`, `vanished`, the `os.Rename` then `EXDEV` fallback, every caller
- No configuration key, installer, `doctor`, pin, workflow or plugin change; no plugin version bump
- Tests are written before the code they cover
- No `//nolint` to hide a finding
- English only
- Every commit is made with `git -c user.name=Kwitsch -c user.email=10324063+kwitsch@users.noreply.github.com commit`. Messages have no `Co-authored-by:` trailer, no `Generated with` footer and no `Claude-Session:` line.
- Only the caller pushes, opens the pull request, switches the branch and runs the live test. No task does that.

## Verification toolchain

- Setup: `pnpm install --frozen-lockfile`, `cd services/aidevassist && go mod download` (two commands in this order)
- Test: `(cd services/aidevassist && go test -count=1 -p 3 ./... && go test -race -count=1 -p 3 $(go list ./... | grep -E '/internal/flow$')) & go=$!; bats install/test; bats=$?; pnpm --filter build-scripts --filter explore-training test; pnpm=$?; wait "$go" && [ "$bats" = 0 ] && [ "$pnpm" = 0 ]` (the Go tests run next to the script and workspace tests. TMPDIR must be the default one)
- Lint: `(cd services/aidevassist && go vet ./... && golangci-lint run) && shellcheck install/install.sh .github/scripts/*.sh` (golangci-lint type-checks and also reports gofmt and goimports)
- Format check: `dprint check --allow-no-files <files> --excludes-override '**/node_modules' '**/pnpm-lock.yaml' '**/*.mjs' '**/*.bats' 'plugins/*/plugin/**'` (Markdown, YAML, JSON, TypeScript and shell; Go formatting is part of Lint)
- Coverage: none

### Task 1: `moveAcross` copies in Go

Files:

- Create: `services/aidevassist/internal/flow/move.go`, `services/aidevassist/internal/flow/move_test.go`
- Change: `services/aidevassist/internal/flow/tree.go`, `services/aidevassist/internal/flow/tree_test.go`, `services/aidevassist/go.mod`
- Test: `services/aidevassist/internal/flow/move_test.go`, `TestMoveAcross` in `services/aidevassist/internal/flow/tree_test.go`

Consumes: nothing. These exist and do not change:

| Name              | Signature                                                                            | Note                                                                                          |
| ----------------- | ------------------------------------------------------------------------------------ | --------------------------------------------------------------------------------------------- |
| `nofollow.Root`   | `func Root(name string) (*os.File, error)`                                           | opens a directory; follows links in `name`; `Name()` of the result is `name`                  |
| `nofollow.Dir`    | `func Dir(root *os.File, rel string) (*os.File, error)`                              | opens `rel` below `root`, one `openat` with `O_DIRECTORY` and `O_NOFOLLOW` per component      |
| `nofollow.Openat` | package variable `func(dirfd int, path string, flags int, mode uint32) (int, error)` | set to `syscall.Openat`; does not retry `EINTR`; tests replace it; `nofollow.Dir` uses it too |
| `inside`          | `func inside(dir, path string) bool` in `internal/flow/verify.go`                    | true also when both are equal                                                                 |

Produces: `moveAcross`, `func moveAcross(ctx context.Context, from, to string) (err error)` in `move.go`. Everything else in `move.go` is unexported and used by no other task.

**Step 1: take the tests only.** Set the shell variable `TRIAL` to the absolute path of the directory `trial/` beside this plan, in every shell that uses it. This must end with exit status 0:

```bash
test -f "$TRIAL/move_test.go" && test -f "$TRIAL/move.go"
```

Then:

```bash
cp "$TRIAL/move_test.go" "$TRIAL/tree_test.go" services/aidevassist/internal/flow/
git diff services/aidevassist/internal/flow/tree_test.go
```

Expected diff of `tree_test.go`: only `TestMoveAcrossOwnProcessGroup` with its comment and the imports `strconv` and `syscall` are gone. That test runs a fake `mv` from `PATH`; SIGINT safety now comes from `interruptContext` in `cmd/aidevassist/flow.go` and `context.WithoutCancel` around `clean`. `TestMoveAcross` is unchanged.

`move_test.go` is package `flow`; all its tests start with `TestMoveAcross` and call `moveAcross` on one file system, source and target in different parents. It must cover these rows. The file in `TRIAL` decides the function names.

| Row                                                                                           | Setup                                                                                  | Expected with the new code                                                                             | With the old `mv`                                                                                                            |
| --------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------ | ---------------------------------------------------------------------------------------------------------------------------- |
| tree with links (`TestMoveAcrossTreeWithLinks`)                                               | links `rel`, `abs`, `dangling`, `dir` with set times, a file outside                   | same text and mtime; outside file unchanged; `from` gone                                               | passes                                                                                                                       |
| link as `from` (`TestMoveAcrossLinkAsFrom`)                                                   | `from` is a link to a directory outside                                                | `to` is a link with the same text; directory unchanged                                                 | passes                                                                                                                       |
| modes and times (`TestMoveAcrossModesAndTimes`)                                               | `0o755`, `0o444` and setuid file, sticky and setgid directory, mtimes with nanoseconds | bits and mtimes equal                                                                                  | passes                                                                                                                       |
| setgid of another group                                                                       | file of a supplementary group with `os.ModeSetgid`; skips without such a group         | arrives without setgid, with its permission bits                                                       | fails: the bit survives                                                                                                      |
| empty directory without search permission                                                     | empty directory with a fixed mtime, mode `0o400`                                       | mode and mtime equal at `to`                                                                           | passes                                                                                                                       |
| many names                                                                                    | 1,100 files in a directory                                                             | all at `to`; `from` gone                                                                               | passes                                                                                                                       |
| link text lengths                                                                             | link texts of 255, 256, 257 and 1,000 bytes                                            | every text equal                                                                                       | passes                                                                                                                       |
| read-only directories (`TestMoveAcrossReadOnlyDirectories`)                                   | `0o555` top and nested directory                                                       | same modes and contents; `from` gone                                                                   | fails as a normal user (`rename` of a directory without write permission into another parent gives `EACCES`); passes as root |
| large file (`TestMoveAcrossLargeFile`)                                                        | 3 MiB and some bytes                                                                   | content equal                                                                                          | passes                                                                                                                       |
| special files (`TestMoveAcrossSpecialFiles`)                                                  | pipe in a tree, pipe as `from`, socket in a tree; 10 s deadline                        | error naming the file; source complete; no `to`; no temporary entry                                    | all three fail: no error, `mv` renames them                                                                                  |
| swapped for a link (`TestMoveAcrossSwappedForLink`)                                           | the `Openat` hook replaces `f` by a link to an outside file before its open            | error; no `to`; no temporary entry; outside unchanged                                                  | fails: the hook sees no open, no error                                                                                       |
| swapped for a pipe (`TestMoveAcrossSwappedForPipe`)                                           | the same with a named pipe; 10 s deadline                                              | error; nothing left; no block                                                                          | fails: the same                                                                                                              |
| unreadable, injected (`TestMoveAcrossUnreadableInjected`)                                     | the hook returns `EACCES` for `secret`                                                 | `errors.Is(err, syscall.EACCES)`; source complete; nothing left                                        | fails: the same                                                                                                              |
| unreadable, real (`TestMoveAcrossUnreadableReal`)                                             | file of mode `0o000`; skips as root                                                    | `errors.Is(err, fs.ErrPermission)`; same state                                                         | fails: `mv` renames it                                                                                                       |
| cancelled context (`TestMoveAcrossCancelled`)                                                 | cancelled before the call, tree and single file                                        | `context.Canceled`; no file opened; source complete; target empty                                      | passes: `exec` does not start `mv`                                                                                           |
| cancelled between entries (`TestMoveAcrossCancelledBetweenEntries`)                           | `cancel` at the second file open                                                       | `context.Canceled`; exactly 2 file opens; source complete                                              | fails: the hook sees no open, no error                                                                                       |
| cancelled at the only file                                                                    | `from` is one file, `cancel` at its open                                               | `context.Canceled`; source complete; target empty                                                      | fails: the same                                                                                                              |
| interrupted call                                                                              | the hook returns `EINTR` once                                                          | success; content at `to`                                                                               | fails: the hook never runs, and the test checks that the injection happened                                                  |
| attributes fail (`TestMoveAcrossAttributesFail`)                                              | the hook fails the second open of the copied top directory with `EACCES`               | `EACCES`; source complete; target empty                                                                | fails: the hook sees no open, no error                                                                                       |
| setgid of another group on a directory (`TestMoveAcrossDropsSetgidOfAnotherGroupOnDirectory`) | directory of a supplementary group with `os.ModeSetgid`; skips without such a group    | arrives without setgid                                                                                 | fails: the bit survives                                                                                                      |
| handles (`TestMoveAcrossClosesItsHandles`)                                                    | two moves, one after the other                                                         | the second leaves the number of entries in `/proc/self/fd` as it was                                   | passes                                                                                                                       |
| rename fails (`TestMoveAcrossRenameFails`)                                                    | tree with a `0o555` directory; `to` is a non-empty directory                           | error; source complete; target holds only the old `to`                                                 | fails: `mv` moves the tree into `to` without error                                                                           |
| removal fails (`TestMoveAcrossRemovalFails`)                                                  | parent of `from` is `0o500`, `from` a directory and a file; skips as root              | error says the copy is complete but the source could not be removed, `fs.ErrPermission`; `to` complete | fails: `mv` cannot rename and gives another error                                                                            |
| into itself (`TestMoveAcrossIntoItself`)                                                      | `to` = `<from>/sub`                                                                    | error; `from` unchanged                                                                                | passes                                                                                                                       |

A missing source is covered by `TestMoveAcross`.

Rules for these tests, also for any test you add:

- Source and target lie in `<tmp>/src` and `<tmp>/dst`, so that "no temporary entry" means `<tmp>/dst` holds only what the test put there.
- "Source complete" means that every entry of the setup still exists with its type, content, link text and mode.
- A test with read-only directories registers, after `t.TempDir`, a `t.Cleanup` that sets every directory below `<tmp>` to `0o700`.
- A test that replaces `nofollow.Openat` saves the old value, restores it in `t.Cleanup`, is not parallel, delegates every call it does not handle and picks file opens by the name and `flags&syscall.O_DIRECTORY == 0`.
- The tests run as a normal user and as root.

**Step 2: see it fail.** In `services/aidevassist`:

```bash
go test -count=1 -run 'TestMoveAcross' -v ./internal/flow
```

Expected: the package compiles (`tree.go` is still the old one), the run ends with `FAIL`, and passes and failures are those of the last column above. The two main reasons are: the old `moveAcross` renames on one file system, so no file is opened and the `nofollow.Openat` hooks never run; and it knows neither special files nor the order of modes. When a row behaves differently, find out why before you go on, and say it in your report. When the build fails only on a name that `move.go` defines, that is the red state: report the name and go on.

**Step 3: implement.**

```bash
cp "$TRIAL/move.go" "$TRIAL/tree.go" services/aidevassist/internal/flow/
cmp "$TRIAL/go.sum" services/aidevassist/go.sum
cp "$TRIAL/go.mod" services/aidevassist/go.mod
git diff services/aidevassist/internal/flow/tree.go services/aidevassist/go.mod
```

Expected: `cmp` prints nothing. When it reports a difference, also copy `go.sum`, add it to the commit of step 6, and let `go mod tidy -diff` in step 5 decide. In `tree.go` only `moveAcross` and its comment are gone; every import stays (`gitWithout` uses `os/exec`, `syscall` and `maxGitMessage`). In `go.mod` only `golang.org/x/sys v0.50.0` moves from the indirect block to the first `require` block and loses `// indirect`.

**Step 4: compare `move.go` with the requirements.** Report every difference; fix it with a test that fails first.

R1, order of `moveAcross`:

1. `inside(from, to)` is true: error `cannot move <from> into itself`. Nothing is created.
2. `src := nofollow.Root(filepath.Dir(from))`, `dst := nofollow.Root(filepath.Dir(to))`, `base := filepath.Base(from)`.
3. Choose `tmp` and register the deferred cleanup (R8).
4. Look at `ctx.Err()`, then copy the top entry `base` of `src` to `tmp` in `dst` (R2).
5. Walk the slice of directories with `for i := 0; i < len(dirs); i++`, never `range len(dirs)`, because records appended on the way must be visited. For each: open `nofollow.Dir(src, path.Join(base, rel))` and `nofollow.Dir(dst, path.Join(tmp, rel))`, `Fstat` the source handle into the record, read the names with `Readdirnames(1024)` until `io.EOF`, look at `ctx.Err()` before each name and copy the entry. Close both handles before the next directory.
6. Set the directory attributes (R5).
7. Look at `ctx.Err()`.
8. `os.Rename(filepath.Join(filepath.Dir(to), tmp), to)`.
9. `dst.Sync()`.
10. Remove the source with the removal helper (R7).

The rename is the point of no return: after it `ctx` is not looked at and the cleanup does nothing. No extra check for an existing `to`: `tree.move` removes it before, and `os.Rename` decides.

One record per directory, in one slice: `copiedDir{rel string; mode uint32; mtime unix.Timespec; uid, gid uint32}`. `rel` is below the top entry, `""` for the top entry; `mode` is `Mode & 0o7777`. The other fields come from `unix.Fstat` on the opened source directory, not from the `Fstatat` that found it.

R2, one entry: type it with `unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW)` and `st.Mode & unix.S_IFMT`. The copy name is `name`, for the top entry `tmp`.

- `S_IFDIR`: `unix.Mkdirat(copyDirfd, copyName, 0o700)`, append the record only after it succeeded, no descent here.
- `S_IFLNK`: `unix.Readlinkat` with a buffer of 256 bytes, doubled while the returned length equals the buffer length; `unix.Symlinkat`; `unix.UtimesNanoAt(copyDirfd, copyName, []unix.Timespec{{Nsec: unix.UTIME_OMIT}, st.Mtim}, unix.AT_SYMLINK_NOFOLLOW)`. A link has no mode and is not synced by itself.
- `S_IFREG`: R3.
- anything else: error.

R3, one regular file, both handles closed on every path:

1. `nofollow.Openat(dirfd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)`.
2. `unix.Fstat` on the handle must say `S_IFREG`; mode, time and owner of the copy come from this `Fstat`.
3. `unix.Openat(copyDirfd, copyName, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)`.
4. `io.Copy`, both as `*os.File`.
5. `unix.Fstat` on the copy; take `src.Mode & 0o7777`, clear `unix.S_ISUID` when the uids differ and `unix.S_ISGID` when the gids differ; `unix.Fchmod`.
6. `unix.UtimesNanoAt` with `{UTIME_OMIT, src.Mtim}` and `AT_SYMLINK_NOFOLLOW`.
7. `Sync`, then `Close`; both errors count.

R4: below the two parents every entry is reached through a directory handle. An entry swapped for another type makes the copy fail (file for link: `ELOOP`; file for pipe, socket or directory: the open or the `Fstat`; directory for anything else: `ENOTDIR`). A directory swapped for another directory is copied. Opening a pipe never blocks.

R5, after the whole tree is copied, the slice read backwards (deepest first), on one handle `nofollow.Dir(dst, path.Join(tmp, rel))`, in this order: `unix.UtimesNanoAt(fd, ".", ...)` with the mtime; `unix.Fchmod` with setuid and setgid cleared as in R3; `Sync`. The time comes first, because `.` cannot be resolved without search permission.

R6, sync order: every file, every directory, the rename, the parent of `to`, and only then the removal of the source. The parents that `tree.move` creates are not synced.

R7, removal helper (parent handle, top name, slice), used for the source and for the temporary copy: (1) in slice order, for each record with `mode&0o700 != 0o700`, open with `nofollow.Dir(parent, path.Join(top, rel))` and `unix.Fchmod(fd, mode|0o700)`, collecting errors; (2) `os.RemoveAll(filepath.Join(parent.Name(), top))`; (3) if it succeeds return nil and drop the errors of step 1, else `errors.Join` of all. No mode is changed by a path, and the parent of the top entry is never changed.

R8: a deferred call runs the removal helper on `dst` and `tmp` on every return before a successful rename, also with a cancelled context, joins its error to the first one with `errors.Join` (named result), and does not look at `ctx`. A killed process leaves `.aidevassist-move-*` behind; no code lists or removes it.

EINTR: every raw call (`nofollow.Openat` and each `unix.*` call) is repeated while `errors.Is(err, unix.EINTR)`, through one small helper. `nofollow.Root`, `nofollow.Dir` and `*os.File` methods already retry.

Not to be used: `os.Root`, `filepath.WalkDir`, `os.CopyFS`, `unix.Syncfs`, `os.MkdirTemp`, `nofollow.Open` (it refuses files over 2 MiB).

Errors, every wrapping with `%w`:

| Case                                                 | Error                                                                                      | State afterwards                             |
| ---------------------------------------------------- | ------------------------------------------------------------------------------------------ | -------------------------------------------- |
| source missing                                       | `errors.Is(err, fs.ErrNotExist)`                                                           | nothing created                              |
| `to` equal to or below `from`                        | `cannot move <from> into itself`                                                           | nothing created                              |
| failure while copying an entry or setting attributes | `copy "<p>": <cause>` with `fmt.Errorf("copy %q: %w", p, err)`, `p = path.Join(base, rel)` | source complete, no `to`, no temporary entry |
| special file                                         | the same; the cause is `no regular file, directory or symbolic link`                       | the same                                     |
| context ended before the rename                      | the `ctx.Err()`                                                                            | the same                                     |
| rename fails                                         | the error of `os.Rename`                                                                   | the same                                     |
| sync of the parent of `to` fails                     | that error                                                                                 | `to` complete, source complete               |
| removal of the source fails                          | `the copy at <to> is complete, but the source could not be removed: <cause>`               | `to` complete, source partly there           |

Accepted limits, write no code for them: a sync per file is slow; changes to the source during the copy can be lost; the parents and `os.RemoveAll` work by path; the time grows with the square of the depth; `os.RemoveAll` needs one handle per level.

**Step 5: see it pass.** In `services/aidevassist`:

```bash
go test -race -count=1 -run 'TestMoveAcross' -v ./internal/flow
go vet ./...
go test -count=1 -p 3 ./...
go test -race -count=1 ./internal/flow
golangci-lint run
go mod tidy -diff
grep -n 'golang.org/x/sys v0.50.0' go.mod
grep -rnE 'exec\.Command(Context)?\([^)]*"mv"' . --include='*.go' --exclude='*_test.go'
grep -n 'func moveAcross(ctx context.Context, from, to string)' internal/flow/move.go
grep -rn 'TestMoveAcrossOwnProcessGroup' .
```

Expected: all tests `ok`; skipped at most the two rows "setgid of another group" without a supplementary group, and as root also "unreadable, real" and "removal fails". `go vet`, `golangci-lint run` and `go mod tidy -diff` report nothing. The first `grep` prints one line without `// indirect`, the second prints nothing, the third one line, the fourth nothing.

**Step 6: commit.**

```bash
git add services/aidevassist/internal/flow/move.go services/aidevassist/internal/flow/move_test.go services/aidevassist/internal/flow/tree.go services/aidevassist/internal/flow/tree_test.go services/aidevassist/go.mod
git -c user.name=Kwitsch -c user.email=10324063+kwitsch@users.noreply.github.com commit -m "Move across file systems in the process: mv is no longer needed"
git status --porcelain
```

Expected: `git status --porcelain` prints nothing.

### Task 2: Documentation of step 5

Files:

- Change: `docs/external-programs.md`, `docs/handover.md`
- Test: the `grep` and `dprint` commands below (documents have no unit test)

Consumes: `moveAcross` (the behavior that the text describes). Produces: nothing. The files below `docs/build/` stay as they are.

When another change has meanwhile altered one of the old sentences below (step 4a or 4b of `docs/external-programs.md`), add step 5 to what is there.

**Step 1: see the check fail.**

```bash
grep -c 'steps 1 to 3 and 5' docs/external-programs.md
grep -c 'no longer starts `mv`' docs/handover.md
```

Expected: `0` twice.

**Step 2: change `docs/external-programs.md`.**

Line 3, in the status, replace `steps 1 to 3 implemented, the others planned` with `steps 1 to 3 and 5 implemented, the others planned`.

Line 5, at the end of the first sentence, replace the first fragment with the second:

```text
since the steps 1 to 3 it no longer starts `gitleaks`, `rg` and `bash-language-server`.
since the steps 1 to 3 and 5 it no longer starts `gitleaks`, `rg`, `bash-language-server` and `mv`.
```

Result table, row 5, becomes:

```markdown
| 5    | `mv`                   | a move across file systems in Go (done)                           | [below](#step-5-mv)                 |
```

Section "Step 5: `mv`": keep the heading (`handover.md` links its anchor). Replace its opening sentence and all five bullets by:

```markdown
`moveAcross` in `internal/flow/move.go` moves an entry in Go when a rename fails with `EXDEV`; the binary starts no `mv`.

- It moves regular files, directories and symbolic links. A link is recreated, never followed.
- Mode and modification time are kept. Anything else (a socket, a device, a named pipe) is an error, and the source stays.
- Not kept: hard links, extended attributes and ACLs, owner and group, access time and the holes of a sparse file; setuid and setgid stay only with the same owner or group.
- It copies to a temporary name next to the target, syncs, renames, and removes the source last. A move that ends before the rename leaves the source complete and no partial target. When only the removal fails, the target is complete and the move is an error.
```

**Step 3: change `docs/handover.md`.** In the table "Replacing external programs", row 5, the column "Done when" becomes the text below; keep the column padded to its width.

```text
done: the section [Step 5](external-programs.md#step-5-mv) is implemented and the binary no longer starts `mv`
```

**Step 4: see the check pass.**

```bash
grep -c 'steps 1 to 3 and 5' docs/external-programs.md
grep -c 'no longer starts `mv`' docs/handover.md
dprint check --allow-no-files docs/external-programs.md docs/handover.md --excludes-override '**/node_modules' '**/pnpm-lock.yaml' '**/*.mjs' '**/*.bats' 'plugins/*/plugin/**'
git diff --stat
```

Expected: `2`, then `1`; `dprint` reports nothing (otherwise run it with `fmt` and check the diff); only the two documents are changed.

**Step 5: commit.**

```bash
git add docs/external-programs.md docs/handover.md
git -c user.name=Kwitsch -c user.email=10324063+kwitsch@users.noreply.github.com commit -m "Docs: step 5 of the external programs is implemented"
git status --porcelain
```

Expected: `git status --porcelain` prints nothing.

## Machine-readable tasks

```json
[
  {
    "id": 1,
    "title": "`moveAcross` copies in Go",
    "files": [
      "services/aidevassist/internal/flow/move.go",
      "services/aidevassist/internal/flow/move_test.go",
      "services/aidevassist/internal/flow/tree.go",
      "services/aidevassist/internal/flow/tree_test.go",
      "services/aidevassist/go.mod"
    ],
    "consumes": [],
    "produces": ["moveAcross"],
    "complexity": "standard"
  },
  {
    "id": 2,
    "title": "Documentation of step 5",
    "files": ["docs/external-programs.md", "docs/handover.md"],
    "consumes": ["moveAcross"],
    "produces": [],
    "complexity": "trivial"
  }
]
```
