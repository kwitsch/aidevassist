# aidevassist

Lets Claude Code hand work to cheaper local executors: a per-user Go daemon for code exploration and delegated tasks, a Claude Code plugin that connects to it, and an install script that sets everything up in the home directory without root.

**Status: scaffold.** The three parts build, test and release stubs; the functionality follows.

| Part                                 | Path                    | State                                                                                                                                                                    |
| ------------------------------------ | ----------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| Daemon, session wrapper and CLI (Go) | `services/aidevassist/` | `version`, `daemon`, `config`, `trust`, `cli` (`health`, `explore` without backends); `mcp` and `doctor` are not implemented yet                                         |
| Claude Code plugin (TypeScript)      | `plugins/aidevassist/`  | MCP entry for `aidevassist mcp`, empty mod                                                                                                                               |
| Install script (Bash)                | `install/install.sh`    | option parsing, preflight, tool check, release download, binary and unit install; configuration, language-server warm-up, plugin and verification; `--uninstall --purge` |
| systemd user units                   | `units/`                | socket-activated service                                                                                                                                                 |

Linux with systemd only.

## Development

The dev container (`.devcontainer/`) holds every tool except Claude Code.

```bash
pnpm install
pnpm build && pnpm test && pnpm lint
node development/scripts/check-plugin-layout.ts plugins/aidevassist

cd services/aidevassist && go vet ./... && go test -race ./... && golangci-lint run

shellcheck install/install.sh && bats install/test
bash .github/scripts/install-e2e.sh # needs docker, go, openssl, python3 and network
dprint check
```

Run the daemon without systemd:

```bash
go run ./cmd/aidevassist daemon --foreground --socket /tmp/aidevassist.sock
curl --unix-socket /tmp/aidevassist.sock http://daemon/v1/health
```

## Releases

| What                          | Trigger                                                                | Result                                                                                                                   |
| ----------------------------- | ---------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------ |
| Binary, units, install script | tag `v<X.Y.Z>` on `main`                                               | GitHub release with `aidevassist_<version>_linux_<arch>.tar.gz`, `checksums.txt`, `install.sh`                           |
| Plugin                        | merge to `main` that changes the plugin's build inputs and its version | tag `aidevassist-<X.Y.Z>`, plugin synced to the [kwitsch-plugins](https://github.com/kwitsch/claude-plugins) marketplace |

Plugin publishing is off until both exist in the repository settings:

- variable `PLUGIN_RELEASE` = `true`
- secret `RELEASE_TOKEN`: fine-grained PAT with Contents read/write on `kwitsch/claude-plugins`

The marketplace entry (`aidevassist` in `.claude-plugin/marketplace.json` of `kwitsch/claude-plugins`) is added by hand once. The first release, `aidevassist-0.1.0`, is made by pushing that tag after enabling publishing.

## License

MIT
