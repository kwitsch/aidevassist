# Repository instructions

## Language

Keep this repository entirely in English: all text, code, identifiers, comments, documentation, commit messages, pull request titles and descriptions, issues, and review comments.

## Workflow

- Never work in the main checkout. Start every task by creating a new worktree with `EnterWorktree` and make all changes there.
- Finish every task with a pull request: commit, push the worktree branch, and open a PR against `main`.
- Before the PR, confirm the result with a live test: run the real binary or plugin the way a user does (for example a real stdio MCP session against a foreground daemon) and check that the outcome matches the expectation. Unit tests and CI do not replace it. State in the PR description what the live test did and what it showed; if a live test is impossible, say why.

## Repository layout and commands

| Path                            | Content                                                                                                                     |
| ------------------------------- | --------------------------------------------------------------------------------------------------------------------------- |
| `plugins/<name>/`               | Claude Code plugins (TypeScript); the directory is named after its plugin                                                   |
| `opencode/aidevassist/`         | plugin for opencode (TypeScript): the MCP server and one hint; shipped in the release archive, without a version of its own |
| `services/aidevassist/`         | Go module: daemon, session wrapper and CLI in one binary                                                                    |
| `install/`                      | Bash install script and its bats tests                                                                                      |
| `units/`                        | systemd user units, shipped in the release archive                                                                          |
| `development/scripts/`          | developer tooling, not a plugin                                                                                             |
| `development/explore-training/` | cases and harness to train `explore`, see `docs/explore-training.md`                                                        |
| `policy/`                       | contract fixtures of the gate catalog (`services/aidevassist/internal/gates/catalog/`)                                      |

```bash
pnpm install
pnpm -r build
pnpm -r test
pnpm lint
pnpm --filter <name> build
pnpm --filter <name> test
claude plugin validate plugins/<name>/plugin
```

`pnpm lint` includes the workspace type check. Use a package's own scripts for targeted linting or tests where available.

## Plugin development

- Handwritten modules use TypeScript. Build output such as `.mjs` files and `plugin/hooks/*.js` is generated; never edit files under `plugin/` by hand. Change sources, assets, templates, or build configuration and rebuild.
- Plugin runtime code uses Node built-ins only, except explicitly bundled third-party packages.
- Use `src/mod/register.ts` for function-hook modules, `src/hooks/` for command-hook scripts, `src/bin/` for executable and MCP entry points, `src/skills/` for skill scripts, `assets/` for shipped documentation, and `src/types/` for shipped TypeScript contracts.
- Keep `$` and hook registration calls in the mod entry. Pass closures or plain data to `$`-free helpers; do not pass the mods API into imported modules.
- Validate tool inputs at runtime. Await permission-checked calls inside the hook that makes them. Do not weaken existing permission decisions. Log handled failures; do not add empty catches.
- Keep modules focused and within lint limits. Do not use `oxlint-disable` to bypass design or size rules.
- Tests import source, not generated `plugin/` output. Keep unit tests beside their modules, share test fakes under `test/support/`, and run the relevant package tests after changes.
- Keep plugin descriptions in `package.json` concise, user-facing, in English, and about the capability rather than implementation details.
- Dependency versions belong in the workspace catalog; package manifests use `catalog:` entries.
- A change to a plugin's build inputs requires a version bump in that plugin's `package.json` in the same change. The CI scripts define build inputs and release behavior. Tests, developer instructions, and other non-build files do not require a plugin version bump.

## Hooks, files, and MCP

- A module listed as a mods entry is the only module that may use `$`. Avoid bare `$.<noun>` values and dynamic `import()` in mod code.
- Treat hook and tool inputs as untrusted. A hook-served tool failure should use the repository's established deny response, not a success-shaped fallback.
- Permission-checked calls from a mod must be awaited inside a running hook. Handle failures explicitly and preserve the host's permission verdict.
- Hook behavior that depends on Claude Code itself should be verified with the `live-verify` skill when unit tests cannot demonstrate it.
- When reading or writing user files, resolve and re-check paths immediately before writes; account for symlinks, exclusions, and changes between reads and writes.
- MCP servers normally support both protocol eras (`initialize` and `server/discover`) and declare task support only when needed. A plugin's `AGENTS.md` documents any deliberate exception.
- Keep generated files, caches, and temporary artifacts out of commits.

## Skills

- Use `$ARGUMENTS` when a skill needs the full argument string; a named argument receives only the first word.
- In `claude -p`, `AskUserQuestion` is disabled. Do not rely on an interactive skill flow in a headless run.
- `Glob` may return at most 100 files. Use `git ls-files` or `find` when complete enumeration is required.
- Read a destination before asking Claude Code's `Write` tool to overwrite it.

## Go

- Run in `services/aidevassist`: `go vet ./...`, `go test -race ./...`, `golangci-lint run`.
- The binary is static (`CGO_ENABLED=0`). Prefer the standard library; a new dependency needs a reason.
- `.golangci.yml` enables the standard linters plus the usual bug, style and security linters (among them `gosec`, `revive`, `gocritic`, `errorlint`, `modernize`) and the formatters `gofmt` and `goimports` (`golangci-lint fmt`). Fix a finding instead of silencing it; a `//nolint` names its linter and gives the reason.
- Tests make and drive git repositories with `internal/gittest`, which keeps `GIT_DIR` and the git settings of the developer out.
- Import rules are enforced by `depguard` in `.golangci.yml`: the session wrapper (`internal/front`, `internal/rpc`) imports no domain packages, and only `internal/loop` imports `internal/llm`.
- The daemon takes its environment from the systemd unit, never from a session. Child processes get absolute binary paths from the configuration.
- Every configuration key is declared in `internal/config/schema.go` with a class (`strict`, `policy`, `tuning`, `restrict`). A new key that names an endpoint, a binary, a limit or a check is `strict`; a policy value that sends data to a new recipient is listed in `External` so that a project file needs trust for it. A `restrict` list only narrows: a project adds to it without trust. `docs/daemon.md` describes the behavior.

## Compatibility

- Releases below 1.0.0 (0.x.y) carry no compatibility promise: a breaking change needs no migration path, deprecation period, fallback or release note. Remove the old behavior instead of keeping it alongside the new one.
- Compatibility is preserved from 1.0.0 on.

## Install script

- `install/install.sh` is the only source of the script; releases attach it unchanged. Check it with `shellcheck` and `bats install/test`.
- It never installs Claude Code or opencode: it aborts with exit 2 only when both `claude` and `opencode` are missing (unless `--no-plugin`). It never switches a backend to opencode under `--yes`. If the plugin `aidevassist@kwitsch-plugins` is installed it runs `claude plugin update`; otherwise it asks before installing it.
- It never calls `sudo`, writes only below the user's home directory, and reads answers from `/dev/tty` because stdin is the download pipe.
- All code lives in functions; the last line `main "$@"` starts it.
- Units live only in `units/`; do not copy their content into the script.

## Tests and commits

- Design the unit test first wherever possible: write the test that states the expected behavior before the logic, watch it fail for the right reason, then implement. This applies to new features and to bug fixes (the regression test comes first).
- Logic that has no unit tests yet is covered by unit tests when you touch it or its neighborhood; do not leave untested logic behind in code you change.
- Add focused tests for behavior changed or introduced. Regression tests must fail without the fix and cover relevant boundaries.
- Do not add a `Co-authored-by:` trailer or a `Generated with` footer to commit messages.
