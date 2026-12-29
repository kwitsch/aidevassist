# Design: move across file systems without `mv`

Step 5 of `docs/external-programs.md`. Paths are relative to the checkout; the Go commands run in `services/aidevassist`.

## Goal

`moveAcross(ctx context.Context, from, to string) error` moves a regular file, a directory or a symbolic link to another file system in Go. The binary no longer starts `mv`.

- Mode and modification time are kept. A link is recreated, never followed.
- A socket, device or named pipe anywhere in the tree is an error, and the source stays.
- The copy is made under a temporary name next to the target, synced and renamed. The source is removed last.
- A move that ends before the rename leaves the source complete and no partial target.

## Non-goals

- No change to `tree.move`, `tree.moveAll`, `vanished`, or the `os.Rename` then `EXDEV` fallback.
- No keeping of hard links, extended attributes (ACLs included), owner, group, access time or sparse holes.
- No cleanup job or listing for leftovers of a killed process.
- No change to how an earlier stray is removed (`os.RemoveAll(to)` in `tree.move`, `os.RemoveAll(stray)` in `run.prepareOut`).
- No configuration key, installer, `doctor`, pin or plugin change: none of them names `mv` as a program the binary starts. No plugin version bump.

## Chosen approach

One new file, `services/aidevassist/internal/flow/move.go`. `moveAcross` leaves `tree.go`; its signature stays. Linux only, as `services/aidevassist/internal/nofollow` already is.

### Access to entries

Every entry is reached through an open directory handle, never through a path that could hold a link.

- Both parents (`filepath.Dir(from)`, `filepath.Dir(to)`) are opened once with `nofollow.Root`.
- A directory inside the tree is opened with `nofollow.Dir(parent, rel)`: one `openat` with `O_DIRECTORY|O_NOFOLLOW` per component. This has no `PATH_MAX` limit.
- An entry is typed with `unix.Fstatat(dirfd, name, AT_SYMLINK_NOFOLLOW)`.
  - Directory: `unix.Mkdirat` in the copy with `0o700`, then queued.
  - Link: `unix.Readlinkat` (grow the buffer until the text fits), `unix.Symlinkat` with the same text.
  - Regular file: opened with `nofollow.Openat` and `O_RDONLY|O_NOFOLLOW|O_NONBLOCK|O_CLOEXEC`, then `Fstat` on the handle must say regular file. The copy is created with `O_WRONLY|O_CREAT|O_EXCL|O_NOFOLLOW|O_CLOEXEC`, `0o600`.
  - Anything else: error.

The `Fstat` after the open is what counts. A file swapped for a link fails with `ELOOP`; one swapped for a named pipe or socket cannot block and fails the open or the `Fstat`; one swapped for a directory fails the `Fstat`. A directory swapped for anything else fails with `ENOTDIR`; one swapped for another directory is copied. The `Fstatat` before only keeps device nodes from being opened at all.

`nofollow.Open` is not used: it refuses files over `MaxSize` (2 MiB).

The raw `nofollow.Openat` and `unix.*` calls retry `EINTR`, as `openAt` in `nofollow` does: the CLI catches SIGINT in the very process that copies, and a Ctrl-C must not fail a clean that is meant to finish.

### When types are checked

During the copy, in one pass; no scan before it. The source is not touched until the whole copy is renamed into place, so any error found during the copy still finds the source complete. A first scan would add a second walk and would not close the window in which an entry changes.

### Depth and size

No recursion in the new code. One slice holds the directories of the tree (relative path, and mode, mtime, uid and gid from `Fstat` on the opened handle). It is filled while it is walked (`for i := 0; i < len(dirs); i++`), so a parent always stands before its children. The same slice, read backwards, sets directory attributes, and read forwards, prepares removal. Names are read in batches. During the copy only the parents and the handles of the current directory and file are open. This does not hold during the removal: `os.RemoveAll` needs one handle per level. Memory grows with the number of directories times their path length, the time with the square of the depth (see Risks).

`inside(from, to)` (from `verify.go`) refuses a move of a directory into itself before anything is created.

### Attributes

- Mode: the bits `0o7777` (permission, setuid, setgid, sticky) of the source, set with `unix.Fchmod` on the open handle, so the umask plays no part.
- setuid is set only when the copy has the uid of the source, setgid only when it has the gid. Without this, a run as root would turn another user's setuid file into a setuid root file. GNU `mv` also drops these bits when it cannot keep the owner.
- Modification time: nanoseconds, `unix.UtimesNanoAt` with `AT_SYMLINK_NOFOLLOW` and `UTIME_OMIT` for the access time. This covers links too. Links have no mode on Linux.
- File: write, mode, time, sync. Writing would clear setuid and setgid, so the mode comes after the content.
- Directory: after all its children, deepest first: time (`UtimesNanoAt(fd, ".")`), then mode, then sync, all on one handle. A directory without write or search permission therefore gets its mode last, and `.` is still reachable when its time is set.

### Temporary name

`filepath.Join(filepath.Dir(to), ".aidevassist-move-"+rand.Text())` (`crypto/rand`). The top entry of the copy is created under this name instead of its own.

- Unique: 128 random bits, and every create is exclusive (`O_EXCL`, `Mkdirat`, `Symlinkat`).
- The name does not contain the entry's name, so a long name cannot exceed `NAME_MAX`.
- A sibling, not a wrapper directory: renaming a directory into another parent needs write permission on it, which a `0o555` tree does not give.
- Removed by a deferred call on every error and on a cancelled context, with the helper under "Removal". Its error is joined to the first one (`errors.Join`).

A killed process leaves this entry in the parent of `to`, inside the stray directory, possibly partial. Nothing lists it: the `stray` field of the result comes from the keys of `tree.stray`, not from the directory. `flow verify` removes it with the next run of the same branch and label (`os.RemoveAll(stray)` in `prepareOut`). Nothing removes `merge-stray-<target>-<hash>`, so there it stays until a person deletes it. `tree.move` only replaces entries of the same name, so it never reuses a leftover.

### Sync

1. Every regular file, after its attributes: its content must be on disk before the source goes. The two file systems have no write order between them.
2. Every directory, after its attributes: it holds the names and the links (a link cannot be synced by itself).
3. `os.Rename(tmp, to)`.
4. The parent of `to`: the new name must be durable before the source is removed.
5. Only then the source is removed.

The parents that `tree.move` creates with `os.MkdirAll` (on the first move of every run) are not synced. The guarantee is for the entry in its parent, not for the path down to that parent.

`mv` synced nothing. A failed sync or rename is an error and the source stays. If only the parent sync fails, `to` already holds the complete copy; it is left there, and the source too.

### Context

`ctx.Err()` is checked before each entry and last right before the rename. A file is copied with one `io.Copy`: no production path cancels this context (below), so a check inside a file would serve no caller. The rename is the point of no return: the sync of the parent and the removal of the source run regardless. Cleanup ignores `ctx`.

Both production paths into `tree.clean` pass `context.WithoutCancel` (`run.runStep` in `verify.go`, `takeBack` in `merge.go`), so cancellation is a contract of the function, tested directly. It stays so: cleaning must finish.

The same two facts replace the process group of `mv`: the CLI turns SIGINT, SIGTERM and SIGHUP into a cancelled context (`here`, `interruptContext` in `cmd/aidevassist/flow.go`), so they do not kill the process, and `clean` does not see the cancellation.

### Removal

One helper for the source after the move and for the temporary copy after a failure:

1. Walk the recorded directories parents first. One without owner `rwx` is opened with `nofollow.Dir` and gets it with `Fchmod` on the handle.
2. `os.RemoveAll`. It never follows a link.

A failure of step 1 is reported only when step 2 fails as well, joined to its error.

Compared with `mv`: GNU `mv` removes like `rm -r` and does not change modes, so as a normal user it leaves a tree with a read-only directory half removed, with the target complete (documented behavior of GNU tools, not run here). The new code removes such a tree, which also matches the same-file-system case, where a rename succeeds. A directory owned by another user still fails. The parent of `from` is outside the moved tree and is never changed.

### Half-failed removal

`moveAcross` returns an error that names `to`, for example `the copy at <to> is complete, but the source could not be removed: ...`.

- `tree.move` returns it and removes no parent directories.
- `tree.moveAll` asks `vanished`. The top entry is removed last, so it still exists: the error is wrapped as `move the new file ...` and the entry is **not** in `tree.stray`.
- `clean` fails: `verify` returns no result, and `merge` records that the checkout may not be as before.

It must not count as moved: a later pass of `cleanWorktree` would run `os.RemoveAll(to)` and copy only the remainder, destroying the complete copy. If `vanished` is true, the source is gone entirely and there is nothing to report, as today.

## Rejected alternatives

| Alternative                                                 | Reason                                                                                                                                                                         |
| ----------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `os.Root` for the walk                                      | it follows links that stay inside the root (see the comment on `nofollow.Dir` and `openConfined` in `internal/egress/payload.go`), and it has no way to set the time of a link |
| `filepath.WalkDir` or `os.CopyFS`                           | path based, so a swapped parent is followed; no attributes, no named temporary copy                                                                                            |
| only `syscall`, without `golang.org/x/sys`                  | `syscall` exports no `Readlinkat`, `Symlinkat`, `Fstatat` or `UtimesNanoAt`                                                                                                    |
| one `unix.Syncfs` instead of a sync per file and directory  | flushes all unrelated data of the target file system, and older kernels do not report write errors through it; see Risks for the cost of the chosen way                        |
| recursion per directory level                               | depth is chosen by the repository                                                                                                                                              |
| scan the tree for special files first                       | second walk, no gain (see above)                                                                                                                                               |
| temporary wrapper directory (`os.MkdirTemp`)                | breaks the rename of a read-only directory                                                                                                                                     |
| chmod the source before copying, to read unreadable entries | changes the source before the target is complete                                                                                                                               |

## Components and interfaces

| Where                                                   | Change                                                                                                          |
| ------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------- |
| `services/aidevassist/internal/flow/move.go` (new)      | `moveAcross` and its unexported helpers: copy one entry, copy one file, set directory attributes, remove a tree |
| `services/aidevassist/internal/flow/tree.go`            | `moveAcross` removed. `maxGitMessage` and the `os/exec` import stay, `gitWithout` uses them                     |
| `services/aidevassist/internal/flow/move_test.go` (new) | the new tests                                                                                                   |
| `services/aidevassist/internal/flow/tree_test.go`       | `TestMoveAcrossOwnProcessGroup` removed with its now unused imports `strconv` and `syscall`                     |
| `services/aidevassist/go.mod`                           | `golang.org/x/sys v0.50.0` moves from indirect to a direct requirement                                          |

Reused: `nofollow.Root`, `nofollow.Dir`, `nofollow.Openat`, `inside`. `depguard` has no rule against `flow` importing `nofollow`.

## Error handling

| Case                                                                                   | Result                                                                         |
| -------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------ |
| source missing                                                                         | error, nothing created                                                         |
| `to` inside `from`                                                                     | error, nothing created                                                         |
| special file, unreadable file or directory, entry gone or changed type during the copy | error with the relative path; temporary copy removed; source complete; no `to` |
| write, attribute, sync or rename error; no space                                       | the same                                                                       |
| context ended before the rename                                                        | error wrapping `ctx.Err()`; the same                                           |
| sync of the parent of `to` fails                                                       | error; `to` complete; source complete                                          |
| removal of the source fails                                                            | error naming `to`; `to` complete; source partly there                          |

`tree.move` removes `to` before it calls, so `moveAcross` adds no check for an existing target; `os.Rename` decides.

## Tests

Tests first. All call `moveAcross` directly on one file system (`EXDEV` cannot be relied on). Tests that leave read-only directories restore the modes in `t.Cleanup`, or `t.TempDir` cannot remove them. Tests that replace `nofollow.Openat` are not parallel and restore it.

Kept unchanged: `TestMoveAcross` (a directory named `-from`, and a missing source).

Removed: `TestMoveAcrossOwnProcessGroup`. It puts a fake `mv` on `PATH` and records its process group. The section says the tests stay "except for the one that expects the message of `mv`"; no test asserts a message, and this is the one that cannot pass without `mv`.

New:

| Test                                 | Checks                                                                                                                                                                                                                    |
| ------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| tree with links                      | relative, absolute, dangling and outward directory links keep their text and mtime; nothing outside is copied or removed; a link as `from` itself                                                                         |
| modes and times                      | executable file, `0o444` file, sticky and setgid directory, setuid file (same owner), mtimes of files and directories to the nanosecond                                                                                   |
| read-only directories                | a `0o555` directory with content, also as the top entry, arrives with its mode; the source is gone                                                                                                                        |
| large file                           | content of several MiB is equal                                                                                                                                                                                           |
| special files                        | a named pipe nested and as `from`, and a socket (`syscall.Mknod` with `S_IFSOCK`, no privilege needed): error, source complete, no target, no temporary entry; run with a deadline so that a blocking open fails the test |
| swapped entry                        | the `nofollow.Openat` hook replaces a file by a link, then by a pipe, right before the open: error, nothing followed, no block                                                                                            |
| unreadable file, injected            | the hook returns `EACCES` for one name: the same checks, also as root                                                                                                                                                     |
| unreadable file, real                | mode `0o000`; skipped when `os.Geteuid() == 0`, as in `internal/nofollow/nofollow_test.go`                                                                                                                                |
| cancelled context                    | cancelled before the call: `context.Canceled`, source complete, parent of the target empty                                                                                                                                |
| cancelled between entries            | the `nofollow.Openat` hook cancels the context at the second file of a tree: the same checks                                                                                                                              |
| rename fails after all modes are set | a tree with a non-empty `0o555` directory, and a non-empty directory standing at `to`: error, source complete, no temporary entry. The only test of the removal of a copy that has its final modes                        |
| removal fails                        | parent of `from` without write permission: the error names `to` and `to` holds the complete content. A directory as `from`: its top entry still exists, its content is gone. A file as `from`: unchanged. Skipped as root |
| into itself                          | `to` below `from`: error, source unchanged                                                                                                                                                                                |

Run `go vet ./...`, `go test -race ./...`, `golangci-lint run`.

### Live test

`aidevassist flow verify` in a repository whose git directory is on another file system than the checkout (for example `git init --separate-git-dir` below `/dev/shm`), so that the default out directory gives `EXDEV`. The plan's command leaves a link and an executable file, and a nested repository with a link in it: git lists single files, so only a nested repository (`nested/`) makes `moveAcross` copy a directory. Check the `stray` field, the link texts, modes and times in the stray directory, that the checkout is clean, and that no `.aidevassist-move-*` entry is left. `stat -c %d` on both sides shows that the devices differ.

## Documents

- `docs/external-programs.md`: status line (steps 1 to 3 and 5 implemented); the sentence that says what the binary no longer starts (add `mv`); row 5 of the table ("done"); section "Step 5: `mv`" in the state after the change, heading unchanged because `handover.md` links its anchor, with one line on what is not kept.
- `docs/handover.md`: row 5 of "Replacing external programs" says done.
- No other current document names `mv` as a program the binary starts (the matches in `docs/build/` are history or speak of a user's `mv`, and stay).

## Acceptance criteria

1. No `.go` file outside tests under `services/aidevassist` passes `"mv"` to `exec.Command` or `exec.CommandContext`.
2. `moveAcross` is in `services/aidevassist/internal/flow/move.go` with the unchanged signature.
3. The tests above, and those the spec adds, exist and pass; as root the two marked ones skip, and a test that needs a supplementary group skips without one.
4. `go vet ./...`, `go test -race ./...` and `golangci-lint run` pass.
5. `services/aidevassist/go.mod` lists `golang.org/x/sys` as a direct requirement, at the same version, and no new module.
6. The live test shows the results above and is described in the pull request.
7. The two documents say that step 5 is done.

## Risks

- A sync per file is slow, and `mv` did not sync. This holds for single files too, not only for trees: outside a nested repository every file is one `moveAcross` of its own (`status` uses `--untracked-files=all`). Measured on ext4 on an SSD with 2,000 files of 4 KiB: as one tree 7.2 s (0.22 s without syncs), as 2,000 single moves 13.8 s (0.46 s). The order stays. `Syncfs` would not reduce the number of calls for single moves; if it has to become faster, start the writeback per file and sync in a second pass.
- The time grows with the square of the depth (1,000 levels 4.5 s, 2,000 levels 18.8 s on tmpfs), and `os.RemoveAll` needs one open handle per level: a tree deeper than the hard limit of open files arrives complete and leaves a partial source, or after a failure a temporary entry.
- A process killed while the source is removed leaves the target complete and the source partial, and the next run of the same branch and label removes the stray directory, with the complete copy, without any message.
- Files written into the source after their directory was copied, or changed after their own copy, are lost with the removal. `mv` behaves the same.
- A file that a process appends to without end is copied without end; only a kill stops it, as with `mv`.
- The parents of `from` and `to` are opened by path and removal is by path, as `os.Rename` and `mv` are. Only the entries of the moved tree are protected against swapped links.
- A kept read-only directory in a stray makes a later `os.RemoveAll` of it fail for a normal user. The same is true today after a rename or `mv`; not changed here.
- After a half-failed removal the next `verify` run of the same branch and label removes the stray directory with the complete copy, before it blocks on the unclean checkout. The error names the path so that it can be saved first. `mv` behaves the same.
- Newly created parents of `to` (from `os.MkdirAll` in `tree.move`) are not synced (see "Sync").

## Decisions

1. One pass; types are checked on the open handle during the copy.
2. `nofollow` handles and `golang.org/x/sys/unix`, not `os.Root`.
3. Mode `0o7777`, with setuid and setgid only for an equal owner or group; mtime for files, directories and links.
4. Not kept: hard links (each name becomes its own file), extended attributes and ACLs, owner and group, access time, sparse holes. `mv` kept most of these where it could; the section asks only for mode and time.
5. Read-only source directories are made writable after the target is durable.
6. A half-failed removal is an error and the entry does not count as moved.
7. Sync per file and directory, then rename, then the parent.
8. `TestMoveAcrossOwnProcessGroup` is removed.
9. No code for leftovers of a killed process.

## Open questions

None.
