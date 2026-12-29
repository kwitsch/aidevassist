# Spec: move across file systems without `mv`

Step 5 of `docs/external-programs.md`. Paths are relative to the checkout. Go commands run in `services/aidevassist`.

`moveAcross` in `services/aidevassist/internal/flow/tree.go` runs `mv` when a rename fails with `EXDEV`. It becomes Go code in the same package, in the new file `services/aidevassist/internal/flow/move.go`.

## Global constraints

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

## Interfaces used

Existing, unchanged:

| Name              | Signature                                                                                                      | Note                                                                                |
| ----------------- | -------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------- |
| `nofollow.Root`   | `func Root(name string) (*os.File, error)`                                                                     | opens a directory; follows links in `name`; `Name()` of the result is `name`        |
| `nofollow.Dir`    | `func Dir(root *os.File, rel string) (*os.File, error)`                                                        | opens `rel` below `root`, one `openat` with `O_DIRECTORY\|O_NOFOLLOW` per component |
| `nofollow.Openat` | package variable, `func(dirfd int, path string, flags int, mode uint32) (int, error)`, set to `syscall.Openat` | does not retry `EINTR`; tests replace it; `nofollow.Dir` uses it too                |
| `inside`          | `func inside(dir, path string) bool` in `services/aidevassist/internal/flow/verify.go`                         | true also when both are equal                                                       |

Package path: `github.com/kwitsch/aidevassist/services/aidevassist/internal/nofollow`. Do not use `nofollow.Open`: it refuses files over 2 MiB.

From `golang.org/x/sys/unix`: `Openat`, `Fstatat`, `Fstat`, `Mkdirat`, `Readlinkat`, `Symlinkat`, `Fchmod`, `UtimesNanoAt`, `Stat_t` (`Mode`, `Uid`, `Gid`, `Mtim`), `Timespec`.

Do not use `os.Root` (it follows links that stay inside the root), `filepath.WalkDir`, `os.CopyFS`, `unix.Syncfs` or a temporary wrapper directory (`os.MkdirTemp`).

### EINTR

The CLI catches SIGINT in the process that copies. Every raw call, `nofollow.Openat` and each `unix.*` call above, is repeated while it returns `EINTR` (`errors.Is(err, unix.EINTR)`). One small helper does it. `nofollow.Root`, `nofollow.Dir` and `*os.File` methods (`Read`, `Write`, `Sync`, `io.Copy`) already retry.

### Unexported structure of `move.go`

One record per directory of the moved tree, in one slice:

```go
type copiedDir struct {
	rel      string // below the top entry; "" for the top entry itself
	mode     uint32 // source Mode & 0o7777
	mtime    unix.Timespec
	uid, gid uint32
}
```

`mode`, `mtime`, `uid` and `gid` come from `unix.Fstat` on the opened source directory, not from the `Fstatat` that found it.

Helpers for: copying one entry, copying one regular file, setting the attributes of the copied directories, removing a tree. Their names and parameters are free. Keep functions within the lint limits.

## Requirements

### R1 Order of `moveAcross`

1. `inside(from, to)` is true: return an error (`cannot move <from> into itself`). Nothing is created.
2. `src := nofollow.Root(filepath.Dir(from))`, `dst := nofollow.Root(filepath.Dir(to))`. `base := filepath.Base(from)`.
3. Choose the temporary name `tmp` and register the deferred cleanup (R8).
4. Look at `ctx.Err()`, then copy the top entry `base` of `src` to `tmp` in `dst` (R2).
5. Walk the slice of directories with `for i := 0; i < len(dirs); i++`, never `range len(dirs)`: R2 appends to it, and the appended records must be visited. The loop body assigns the slice (`dirs, err = ...`), which also keeps the linter `intrange` quiet. For each: open the source directory `nofollow.Dir(src, path.Join(base, rel))` and the copy `nofollow.Dir(dst, path.Join(tmp, rel))`, `Fstat` the source handle into the record, read the names with `Readdirnames(1024)` until `io.EOF`, and for each name look at `ctx.Err()` and copy the entry (R2). Close both handles before the next directory.
6. Set the directory attributes (R5).
7. Look at `ctx.Err()`.
8. `os.Rename(filepath.Join(filepath.Dir(to), tmp), to)`.
9. `dst.Sync()`.
10. Remove the source with the removal helper (R7).

The rename is the point of no return: after it `ctx` is not looked at, and the cleanup does nothing.

### R2 Copying one entry

Type it with `unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW)`, then by `st.Mode & unix.S_IFMT`:

- `S_IFDIR`: `unix.Mkdirat(copyDirfd, copyName, 0o700)`, then append the record to the slice (only after `Mkdirat` succeeded). No descent here.
- `S_IFLNK`: read the text with `unix.Readlinkat`; start with a buffer of 256 bytes and double it while the returned length equals the buffer length. `unix.Symlinkat(text, copyDirfd, copyName)`. Then `unix.UtimesNanoAt(copyDirfd, copyName, []unix.Timespec{{Nsec: unix.UTIME_OMIT}, st.Mtim}, unix.AT_SYMLINK_NOFOLLOW)`. A link has no mode and is not synced by itself.
- `S_IFREG`: R3.
- anything else: error.

The copy name is `name`, except for the top entry, where it is `tmp`.

### R3 Copying one regular file

1. `nofollow.Openat(dirfd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)`.
2. `unix.Fstat` on the handle; it must be `S_IFREG`, else error. This check is what counts. Mode, time and owner of the copy come from this `Fstat`.
3. `unix.Openat(copyDirfd, copyName, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)`.
4. `io.Copy` from the source to the copy (both as `*os.File` from `os.NewFile`).
5. Mode: `unix.Fstat` on the copy; take `src.Mode & 0o7777`, clear `unix.S_ISUID` when the uids differ and `unix.S_ISGID` when the gids differ; `unix.Fchmod`.
6. Time: `unix.UtimesNanoAt(copyDirfd, copyName, {UTIME_OMIT, src.Mtim}, unix.AT_SYMLINK_NOFOLLOW)`.
7. `Sync`, then `Close`; both errors count.

Both handles are closed on every path.

### R4 No link is followed, no open blocks

Below the two parents every entry is reached through a directory handle from `nofollow.Dir` or the parents. An entry that is swapped for another type while the copy runs makes the copy fail:

- a file swapped for a link: `ELOOP`;
- a file swapped for a named pipe or socket: the open or the `Fstat`;
- a file swapped for a directory: the `Fstat`;
- a directory swapped for anything else: `ENOTDIR`.

A directory swapped for another directory is copied. Opening a named pipe never blocks (`O_NONBLOCK`).

### R5 Directory attributes

After the whole tree is copied, for the slice read backwards (deepest first), on one handle `nofollow.Dir(dst, path.Join(tmp, rel))`, in this order:

1. `unix.UtimesNanoAt(fd, ".", {UTIME_OMIT, mtime}, unix.AT_SYMLINK_NOFOLLOW)`
2. `unix.Fchmod(fd, mode)`, with setuid and setgid cleared as in R3 step 5 (compare with `Fstat` of the copy)
3. `Sync`

The time is set before the mode, because `.` cannot be resolved in a directory without search permission.

### R6 Sync

Every regular file (R3), every directory (R5), then the rename, then the parent of `to`, and only then the removal of the source. The parents that `tree.move` creates with `os.MkdirAll` are not synced: the guarantee is for the entry in its parent.

### R7 Removal helper

Used for the source after the move and for the temporary copy after a failure. Arguments: the parent handle, the top name, the slice of directories.

1. In slice order (parents first), for each record with `mode&0o700 != 0o700`: open it with `nofollow.Dir(parent, path.Join(top, rel))` and `unix.Fchmod(fd, mode|0o700)`. Collect errors, go on.
2. `os.RemoveAll(filepath.Join(parent.Name(), top))`.
3. `RemoveAll` succeeded: return nil and drop the errors of step 1. It failed: return `errors.Join` of its error and those of step 1.

No mode is changed by a path, and the parent of the top entry is never changed.

### R8 Cleanup of the temporary copy

A deferred call runs the removal helper on `dst` and `tmp` on every return before a successful rename, including a cancelled context. Its error is joined to the first one with `errors.Join`; for that the result of `moveAcross` is named. It does not look at `ctx`.

A killed process leaves `.aidevassist-move-*` behind. No code lists or removes it.

## Error handling

Every wrapping uses `%w`.

| Case                                                     | Error                                                                                                | State afterwards                             |
| -------------------------------------------------------- | ---------------------------------------------------------------------------------------------------- | -------------------------------------------- |
| source missing                                           | `errors.Is(err, fs.ErrNotExist)`                                                                     | nothing created                              |
| `to` equal to or below `from`                            | `cannot move <from> into itself`                                                                     | nothing created                              |
| any failure while copying an entry or setting attributes | `copy "<p>": <cause>` (`fmt.Errorf("copy %q: %w", p, err)`), `p = path.Join(base, rel)` of the entry | source complete, no `to`, no temporary entry |
| special file                                             | the same; the cause is `no regular file, directory or symbolic link`                                 | the same                                     |
| context ended before the rename                          | `errors.Is(err, context.Canceled)` or the other `ctx.Err()`                                          | the same                                     |
| rename fails                                             | the error of `os.Rename`                                                                             | the same                                     |
| sync of the parent of `to` fails                         | that error                                                                                           | `to` complete, source complete               |
| removal of the source fails                              | `the copy at <to> is complete, but the source could not be removed: <cause>`                         | `to` complete, source partly there           |

`moveAcross` adds no check for an existing `to`: `tree.move` removes it before, and `os.Rename` decides.

Effect on the callers, which stay as they are: after a failed removal the top entry still exists, so `vanished` is false, `tree.moveAll` returns `move the new file ...`, the entry is not in `tree.stray`, and `clean` fails.

## Changes to existing files

- `services/aidevassist/internal/flow/tree.go`: delete `moveAcross` and its comment. The imports stay (`gitWithout` uses `os/exec`, `syscall` and `maxGitMessage`).
- `services/aidevassist/internal/flow/tree_test.go`: delete `TestMoveAcrossOwnProcessGroup` with its comment, and the imports `strconv` and `syscall`. It runs a fake `mv` from `PATH`; SIGINT safety now comes from `interruptContext` in `services/aidevassist/cmd/aidevassist/flow.go` and `context.WithoutCancel` around `clean`. `TestMoveAcross` stays unchanged.
- `services/aidevassist/go.mod`: move `golang.org/x/sys v0.50.0` from the block of indirect requirements to the first `require` block and drop `// indirect` (`go mod tidy`).

## Tests

All in `move_test.go`, package `flow`, names starting with `TestMoveAcross`, all calling `moveAcross` on one file system. They run as a normal user and as root.

Common rules:

- Source and target lie in different parents, `<tmp>/src` and `<tmp>/dst`, so that "no temporary entry" is `os.ReadDir(<tmp>/dst)` without anything but what the test put there.
- "Source complete" means that every entry made by the setup still exists with its type, content, link text and mode.
- A test that makes a directory read-only registers, after `t.TempDir`, a `t.Cleanup` that walks all of `<tmp>` and sets every directory to `0o700`: after a successful move the read-only directories are at `to`.
- A test that replaces `nofollow.Openat` saves the old value, restores it in `t.Cleanup`, is not parallel, and delegates every call it does not handle. It picks file opens by the name and `flags&syscall.O_DIRECTORY == 0`.
- Existing helpers: `writeFile`, `readFile` (`tree_test.go`), `exists` (`verify_test.go`).

| Test                                      | Setup                                                                                                                                                                                                                                                                 | Expected                                                                                                                                                                                                                                                   |
| ----------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| tree with links                           | a file `<tmp>/outside/keep`; `from` is `<tmp>/src/tree` with a file `f` and links `rel -> f`, `abs -> <tmp>/outside/keep`, `dangling -> nowhere`, `dir -> ../../outside`; set each link's time with `unix.UtimesNanoAt(unix.AT_FDCWD, ..., unix.AT_SYMLINK_NOFOLLOW)` | success; each is a link with the same text and mtime; `outside/keep` unchanged; `from` gone                                                                                                                                                                |
| link as `from`                            | `from` is a link to a directory outside                                                                                                                                                                                                                               | `to` is a link with the same text; the directory and its content unchanged                                                                                                                                                                                 |
| modes and times                           | a `0o755` file, a `0o444` file, a setuid file that is not empty (`os.ModeSetuid`; writing clears the bit), a sticky directory, a setgid directory; fixed mtimes with nanoseconds on the files and, after their content is made, on the directories                    | permission, setuid, setgid, sticky and mtime equal, `time.Time.Equal`                                                                                                                                                                                      |
| setgid of another group                   | a file of a supplementary group of the user (`os.Getgroups`, not the gid that new files get): `os.Chown(p, -1, gid)`, then `os.Chmod` with `os.ModeSetgid`. Skip without such a group                                                                                 | success; the file arrives without setgid, with its permission bits                                                                                                                                                                                         |
| empty directory without search permission | a tree with an empty directory: set its fixed mtime, then mode `0o400`                                                                                                                                                                                                | success; mode `0o400` and mtime equal at `to`. As a normal user this fails when the mode is set before the time                                                                                                                                            |
| many names                                | a directory with 1,100 files, more than one `Readdirnames` batch                                                                                                                                                                                                      | success; all 1,100 names at `to`; `from` gone                                                                                                                                                                                                              |
| link text lengths                         | links whose text has 255, 256, 257 and 1,000 bytes (`strings.Repeat`; the targets need not exist)                                                                                                                                                                     | success; every text equal                                                                                                                                                                                                                                  |
| read-only directories                     | a `0o555` top directory with a file and a nested `0o555` directory with a file                                                                                                                                                                                        | success; same modes and contents at `to`; `from` gone                                                                                                                                                                                                      |
| large file                                | a file of 3 MiB and some bytes with a non-constant pattern                                                                                                                                                                                                            | content equal                                                                                                                                                                                                                                              |
| special files                             | three cases: a named pipe (`syscall.Mkfifo`) nested in a tree; a named pipe as `from`; a socket nested in a tree (`syscall.Mknod(p, syscall.S_IFSOCK\|0o600, 0)`, needs no privilege). Run `moveAcross` in a goroutine and fail the test after 10 s                   | error that contains the name of the special file; source complete; no `to`; no temporary entry; no block                                                                                                                                                   |
| swapped for a link                        | a tree with `f` and a file outside; the `Openat` hook, right before the open of `f`, replaces the source `f` by a link to the outside file                                                                                                                            | error; no `to`; no temporary entry; outside file unchanged                                                                                                                                                                                                 |
| swapped for a pipe                        | the same, the hook replaces `f` by a named pipe; 10 s deadline                                                                                                                                                                                                        | error; no `to`; no temporary entry; no block                                                                                                                                                                                                               |
| unreadable, injected                      | a tree with several files; the hook returns `-1, syscall.EACCES` for the file `secret`                                                                                                                                                                                | `errors.Is(err, syscall.EACCES)`; source complete; no `to`; no temporary entry                                                                                                                                                                             |
| unreadable, real                          | a file with mode `0o000`; skip when `os.Geteuid() == 0`, as `services/aidevassist/internal/nofollow/nofollow_test.go` does                                                                                                                                            | `errors.Is(err, fs.ErrPermission)`; the same state                                                                                                                                                                                                         |
| cancelled context                         | the context is cancelled before the call; case a: `from` is a tree, case b: `from` is a single file; the `Openat` hook counts the file opens                                                                                                                          | `errors.Is(err, context.Canceled)`; no file was opened; source complete; `<tmp>/dst` empty                                                                                                                                                                 |
| cancelled between entries                 | a tree with three files; the `Openat` hook counts the file opens and calls `cancel` at the second one, then delegates                                                                                                                                                 | the same state and error; the hook saw exactly 2 file opens                                                                                                                                                                                                |
| cancelled at the only file                | `from` is a single file; the hook calls `cancel` at its open, then delegates                                                                                                                                                                                          | `errors.Is(err, context.Canceled)`; source complete; `<tmp>/dst` empty. Only the check before the rename catches this                                                                                                                                      |
| interrupted call                          | a tree with a file; the hook returns `-1, syscall.EINTR` once for that file, then delegates                                                                                                                                                                           | success; content at `to`                                                                                                                                                                                                                                   |
| attributes fail                           | the hook returns `-1, syscall.EACCES` for the second open of the copied top directory (`O_DIRECTORY`, the temporary name)                                                                                                                                             | `errors.Is(err, syscall.EACCES)`; source complete; `<tmp>/dst` empty                                                                                                                                                                                       |
| setgid of another group on a directory    | the same as for the file, with a directory                                                                                                                                                                                                                            | the directory arrives without setgid, with its permission bits; the same skip                                                                                                                                                                              |
| handles                                   | two moves, one after the other                                                                                                                                                                                                                                        | the second leaves the number of entries in `/proc/self/fd` as it was                                                                                                                                                                                       |
| rename fails after all modes are set      | a source tree with a non-empty `0o555` directory; `to` already is a directory with a file in it                                                                                                                                                                       | error; source complete with its modes; `<tmp>/dst` holds only `to` with its old content. This is the only test of the removal of a copy that has its final modes                                                                                           |
| removal fails                             | skip when root; set `<tmp>/src` to `0o500` after making `from`. Case a: `from` is a directory with a file and a subdirectory with a file. Case b: `from` is a file                                                                                                    | the error contains `the copy at <to> is complete, but the source could not be removed` and `errors.Is(err, fs.ErrPermission)`; `to` holds the complete content. a: the directory `from` still exists, its content is gone. b: the file `from` is unchanged |
| into itself                               | `from` a directory with a file, `to` = `<from>/sub`                                                                                                                                                                                                                   | error; `from` unchanged                                                                                                                                                                                                                                    |

A missing source is covered by `TestMoveAcross`.

## Documents

If step 4 has changed one of these sentences meanwhile, add step 5 to what is there.

`docs/external-programs.md`, line 3, the status. Old, then new:

```text
steps 1 to 3 implemented, the others planned
steps 1 to 3 and 5 implemented, the others planned
```

`docs/external-programs.md`, line 5, the end of the first sentence. Old, then new:

```text
since the steps 1 to 3 it no longer starts `gitleaks`, `rg` and `bash-language-server`.
since the steps 1 to 3 and 5 it no longer starts `gitleaks`, `rg`, `bash-language-server` and `mv`.
```

`docs/external-programs.md`, result table, row 5: the column "Replacement" changes from "a move across file systems in Go" to "a move across file systems in Go (done)"; keep the columns aligned.

`docs/external-programs.md`, the section "Step 5": keep its heading (`handover.md` links the anchor). Replace its opening sentence and all its bullets by:

```markdown
`moveAcross` in `internal/flow/move.go` moves an entry in Go when a rename fails with `EXDEV`; the binary starts no `mv`.

- It moves regular files, directories and symbolic links. A link is recreated, never followed.
- Mode and modification time are kept. Anything else (a socket, a device, a named pipe) is an error, and the source stays.
- Not kept: hard links, extended attributes and ACLs, owner and group, access time and the holes of a sparse file; setuid and setgid stay only with the same owner or group.
- It copies to a temporary name next to the target, syncs, renames, and removes the source last. A move that ends before the rename leaves the source complete and no partial target. When only the removal fails, the target is complete and the move is an error.
```

`docs/handover.md`, table "Replacing external programs", row 5: the column "Done when" becomes:

```text
done: the section [Step 5](external-programs.md#step-5-mv) is implemented and the binary no longer starts `mv`
```

The files below `docs/build/` stay as they are.

## Live test

Before the pull request. Run from the checkout; the pull request text says what was done and what it showed.

1. Build the binary:

```bash
checkout=$(git rev-parse --show-toplevel)
bin=$(mktemp -d)/aidevassist
(cd "$checkout/services/aidevassist" && CGO_ENABLED=0 go build -o "$bin" ./cmd/aidevassist)
```

2. A repository whose git directory is on another file system, so that the default out directory gives `EXDEV`:

```bash
work=$(mktemp -d)
gitdir=$(mktemp -d -p /dev/shm)
git init -q -b main --separate-git-dir="$gitdir/repo.git" "$work/repo"
cd "$work/repo"
git -c user.name=a -c user.email=a@example.com -c commit.gpgsign=false -c core.hooksPath=/dev/null commit -q --allow-empty -m start
stat -c %d "$work/repo" "$gitdir/repo.git"
```

The two numbers must differ; otherwise the test shows nothing.

3. The command that leaves strays. git lists single files, so only the nested repository makes `moveAcross` copy a directory:

```bash
cat > "$work/leave.sh" <<'EOF'
set -eu
printf '#!/bin/sh\necho hi\n' > tool
chmod 755 tool
touch -d '2020-01-02T03:04:05.123456789Z' tool
ln -s nowhere link
touch -h -d '2021-01-02T03:04:05.5Z' link
git init -q -b main nested
cd nested
echo data > f
ln -s f inner
git add -A
git -c user.name=a -c user.email=a@example.com -c commit.gpgsign=false -c core.hooksPath=/dev/null commit -q -m nested
EOF
```

4. Run it:

```bash
printf '{"toolchain":{"setup":[],"test":"bash %s","lint":null,"format":null,"coverage":null},"branch":"main","label":"live"}' "$work/leave.sh" | "$bin" flow verify
```

Expected: exit 0, `"status":"green"`, `"stray":["link","nested/","tool"]`.

5. Check the result:

```bash
stray=$(echo "$gitdir"/repo.git/aidevassist/out/stray-main-live-*)
readlink "$stray/link"                  # nowhere
readlink "$stray/nested/inner"          # f
cat "$stray/nested/f"                   # data
TZ=UTC stat -c '%a %y %n' "$stray/tool" # 755 2020-01-02 03:04:05.123456789
TZ=UTC stat -c '%y' "$stray/link"       # 2021-01-02 03:04:05.500000000
git -C "$stray/nested" status --porcelain   # empty
git status --porcelain                      # empty
ls -A .                                     # .git only
find "$gitdir" "$work" -name '.aidevassist-move-*'   # nothing
```

6. A second run whose command also makes a read-only directory with a file inside the nested repository:

```bash
cat > "$work/leave-ro.sh" <<EOF
set -eu
bash "$work/leave.sh"
mkdir nested/ro
echo data > nested/ro/f
chmod 555 nested/ro
EOF
printf '{"toolchain":{"setup":[],"test":"bash %s","lint":null,"format":null,"coverage":null},"branch":"main","label":"ro"}' "$work/leave-ro.sh" | "$bin" flow verify
```

Expected: exit 0, `"status":"green"`, `"stray":["link","nested/","tool"]`. The released binary, which runs `mv`, ends this run with exit 1, `mv: cannot remove ... Permission denied` and a half cleaned checkout (seen in review).

```bash
ro=$(echo "$gitdir"/repo.git/aidevassist/out/stray-main-ro-*)
stat -c '%a' "$ro/nested/ro"            # 555
cat "$ro/nested/ro/f"                   # data
git status --porcelain                  # empty
ls -A .                                 # .git only
find "$gitdir" "$work" -name '.aidevassist-move-*'   # nothing
```

7. Remove the test data: `cd "$checkout" && chmod -R u+w "$work" "$gitdir" && rm -rf "$work" "$gitdir" "$(dirname "$bin")"`.

## Acceptance criteria

From the checkout unless said otherwise.

1. `grep -rnE 'exec\.Command(Context)?\([^)]*"mv"' services/aidevassist --include='*.go' --exclude='*_test.go'` prints nothing.
2. `grep -n 'func moveAcross(ctx context.Context, from, to string)' services/aidevassist/internal/flow/move.go` prints one line.
3. `grep -rn 'TestMoveAcrossOwnProcessGroup' services/aidevassist` prints nothing.
4. In `services/aidevassist`: `go test -race -count=1 -run 'TestMoveAcross' -v ./internal/flow` passes. Skipped at most: the two rows "setgid of another group" without a supplementary group, and as root also "unreadable, real" and "removal fails".
5. In `services/aidevassist`: `go vet ./...`, `go test -race ./...` and `golangci-lint run` pass.
6. In `services/aidevassist`: `go mod tidy -diff` prints nothing, and `grep -n 'golang.org/x/sys v0.50.0' go.mod` prints one line without `// indirect`.
7. `docs/external-programs.md` and `docs/handover.md` read as under "Documents".
8. The live test gave the results of its steps 4, 5 and 6 and is described in the pull request.

## Known limits

Accepted; no code for them.

- A sync per file is slow, for single files as for trees: outside a nested repository every file is one `moveAcross` (`status` uses `--untracked-files=all`). Measured on ext4 on an SSD with 2,000 files of 4 KiB: as one tree 7.2 s (0.22 s without syncs), as 2,000 single moves 13.8 s (0.46 s). `Syncfs` would not reduce the number of calls for single moves. If it has to become faster: start the writeback per file and sync in a second pass.
- Files written into the source after their directory was copied, or changed after their own copy, are lost with the removal, as with `mv`. A file appended to without end is copied without end.
- The parents of `from` and `to` are opened by path, and `os.RemoveAll` works by path.
- The time grows with the square of the depth, because `nofollow.Dir` opens a directory one component at a time: 1,000 levels 4.5 s, 2,000 levels 18.8 s on tmpfs.
- `os.RemoveAll` needs one open handle per level. A tree deeper than the hard limit of open files arrives complete and leaves a partial source, or after a failure a temporary entry.
- A kept read-only directory in a stray makes a later `os.RemoveAll` of it fail for a normal user, as after a rename today.
- After a failed removal the next `verify` run of the same branch and label removes the stray directory with the complete copy, before it blocks on the unclean checkout.
- A process killed while the source is removed leaves the target complete and the source partial, and the next run of the same branch and label removes the stray directory without any message.
- A leftover of a killed process below `merge-stray-*` stays until a person deletes it.
