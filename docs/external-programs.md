# External programs: what the daemon can do itself

As of: 2026-12-29 · Status: steps 1 to 3 and 5 implemented, step 4a built, step 4b not started · Looked at: every program the binary starts, on `main` at `c9a9fd9`

The binary started `gitleaks`, `rg`, `codebase-memory-mcp` (CBM), `bash-language-server` and `mv` for work that a Go library or a small package can do in the process; since the steps 1 to 3 and 5 it no longer starts `gitleaks`, `rg`, `bash-language-server` and `mv`. This page says which programs go, which stay and in which order. Each large step has a spec in [specs/](specs/); the open work is listed in [handover.md](handover.md#replacing-external-programs).

## Result

| Step | Program                | Replacement                                                                                             | Spec                                |
| ---- | ---------------------- | ------------------------------------------------------------------------------------------------------- | ----------------------------------- |
| 1    | `gitleaks`             | the Go library Betterleaks v2 (done)                                                                    | [secret-scan](specs/secret-scan.md) |
| 2    | `rg`                   | an own package that searches the files git lists (done)                                                 | [text-search](specs/text-search.md) |
| 3    | `bash-language-server` | an own index on the shell parser `mvdan.cc/sh/v3` (done)                                                | [shell-index](specs/shell-index.md) |
| 4a   | `codebase-memory-mcp`  | a breadth-first walk over the language servers, compared with CBM (done: slower than CBM, so CBM stays) | [call-graph](specs/call-graph.md)   |
| 4b   | `codebase-memory-mcp`  | the switch: the lenses use the walk, the CBM adapter is removed (not started: 4a failed its acceptance) | [call-graph](specs/call-graph.md)   |
| 5    | `mv`                   | a move across file systems in Go (done)                                                                 | [below](#step-5-mv)                 |

Every step is one pull request, with its tests first and a live test before the pull request is opened. Step 4a needs step 3, and step 4b needs 4a and its acceptance numbers. Steps 1, 2, 3 and 5 are independent of each other.

## Rules for every step

- **One change removes the old way.** Below 1.0.0 there is no migration path: the pull request that brings the replacement removes the old adapter, its keys and its fixtures. Step 4 is split only because its result has to be measured first.
- **Removed keys.** The daemon refuses a configuration with an unknown key. `install.sh` already finds such keys and removes them after asking, or with `--yes`; no key gets an alias. The step checks this on an installation of the previous release.
- **Installer.** A tool that is no longer needed leaves `TOOLS`, `CONFIG_TOOL_KEYS`, `CONFIG_PATH_KEYS` and the pins. A copy that an earlier version installed stays in `installed-tools.tsv`, and `--uninstall --purge` must still remove it.
- **Everything that names the tool goes with it:** the check in `doctor`, `pin-update.sh`, `pin-pr.sh`, `pin-update.yml`, `pins.yml`, the installation in `pr.yml` and `install-e2e.sh`, their tests, and the documentation.
- **Plugin.** A change to a build input of `plugins/aidevassist` needs a version bump there.

## What stays external

| Program               | Reason                                                                                                                                                                  |
| --------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `git`                 | `flow merge` and `flow verify` depend on merges, linked worktrees, hooks and filters exactly as git runs them. A partial library would add a second behavior next to it |
| `gopls` through `go`  | its packages are `internal`, and it needs the Go toolchain anyway                                                                                                       |
| TypeScript 7          | its language server lives in `internal` packages; only unofficial forks export them. `npx` finds the package, so `node` stays, which the plugin needs too               |
| `claude`              | the backend itself                                                                                                                                                      |
| `opencode`            | the second backend for the same work (`opencode_run`); optional                                                                                                         |
| `gh`, `glab`          | they hold the user's sign-in for `flow ci`                                                                                                                              |
| `bash`                | `flow verify` runs the commands of a plan                                                                                                                               |
| `codebase-memory-mcp` | the walk that would replace it is slower at the 95th percentile of the first answer ([call-graph](specs/call-graph.md#measurements))                                    |

## Go or Rust

The daemon stays in Go. A move to Rust was considered because `rg` is written in it and its parts are libraries.

- **Search:** a plain Go search took 236 ms over 151 MB of Go sources, `rg --sort path` 239 ms. On this repository it was faster, because no process starts.
- **Secrets:** gitleaks and Betterleaks are Go libraries. Kingfisher, the closest Rust library, has its own rules.
- **Graph:** CBM is a program written in C and documents no library interface for either language.
- **git** would stay external in Rust as well.
- **Cost:** about 31,000 lines of Go and 43,000 lines of tests.

This is desk research on the Rust side; no Rust prototype was built. Look at it again when step 4 misses its acceptance numbers and only a Rust library would close the gap.

## Measurements

Taken on 2026-12-27 on a development machine with four cores, with throwaway programs that are not in the repository. They justify the plan; each step measures again. The row of the text search was measured with the finished search on 2026-12-28.

| What                                                                                            | Today                                    | Replacement                                                   |
| ----------------------------------------------------------------------------------------------- | ---------------------------------------- | ------------------------------------------------------------- |
| secret scan of 22 KB                                                                            | 0.9 to 1.2 s (a `gitleaks` process)      | 2 to 13 ms (Betterleaks), 21 to 37 ms (gitleaks as a library) |
| secret scan of 1 MB                                                                             | 1.3 s                                    | 0.72 s                                                        |
| start of the scanner                                                                            | part of every scan                       | 0.11 s, once                                                  |
| size of a static program with the scanner                                                       | –                                        | 6.0 MB more: the daemon has 19.98 MB, 13.95 MB on main        |
| text search in this repository                                                                  | 18 to 39 ms                              | 10 to 15 ms                                                   |
| parsing `install/install.sh` (83 functions)                                                     | not measured                             | 5 to 7 ms                                                     |
| first lens on a shell file of this repository, measured on 2026-12-29                           | about 3 s                                | 40 to 44 ms                                                   |
| direct callers of 10 Go functions                                                               | CBM agrees with `gopls`                  | the walk asks `gopls` itself                                  |
| direct callers of `cbm.Service.Trace`                                                           | CBM: 23, the two production callers miss | `gopls`: 25, with both callers that go through an interface   |
| first answer for callers of 40 Go functions at depth 3, 95th percentile, measured on 2026-12-29 | CBM: 194 ms                              | the walk: 897 ms                                              |

A graph built only from names, with tree-sitter, is ruled out: for `open`, `write` and `post` it found every real caller (1 to 4) and 47 or 48 wrong ones each.

## Step 5: `mv`

`moveAcross` in `internal/flow/move.go` moves an entry in Go when a rename fails with `EXDEV`; the binary starts no `mv`.

- It moves regular files, directories and symbolic links. A link is recreated, never followed.
- Mode and modification time are kept. Anything else (a socket, a device, a named pipe) is an error, and the source stays.
- Not kept: hard links, extended attributes and ACLs, owner and group, access time and the holes of a sparse file; setuid and setgid stay only with the same owner or group.
- It copies to a temporary name next to the target, syncs, renames, and removes the source last. A move that ends before the rename leaves the source complete and no partial target. When only the removal fails, the target is complete and the move is an error. A process that is killed meanwhile can leave an entry `.aidevassist-move-*` next to the target: an unfinished copy that can be deleted while no move runs.

## Decisions to confirm

The owner has confirmed both. The specs are written for the proposal.

1. **Languages without a language server lose the graph.** CBM parses many languages. After step 4b, callers and impact in Python, Rust or Java come from the text search with status `partial`. Confirmed by the owner on 2026-12-28: the loss is accepted. A further language is added through its language server, not through a second graph. The rejected alternative kept CBM as an optional backend.
2. **The new secret rules are stricter.** Betterleaks also reports passwords in URLs. Confirmed by the owner on 2026-12-27: the rule stays on.

## Sources

[Betterleaks](https://github.com/betterleaks/betterleaks) (MIT) · [gitleaks](https://github.com/gitleaks/gitleaks) · [mvdan.cc/sh](https://github.com/mvdan/sh) · [gotreesitter](https://github.com/odvcencio/gotreesitter) · [Kingfisher](https://github.com/mongodb/kingfisher) · [codebase-memory-mcp](https://github.com/DeusData/codebase-memory-mcp) · [typescript-go](https://github.com/microsoft/typescript-go)
