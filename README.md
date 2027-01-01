# aidevassist

Lets Claude Code and opencode hand work to cheaper local executors: a per-user Go daemon for code exploration and delegated tasks, plugins for Claude Code and opencode that connect to it, and an install script that sets everything up in the home directory without root.

**Status: pre-alpha (0.x).** Exploration, delegation, the installer and the releases work; the hooks of the plugin work. Versions below 1.0.0 make no compatibility promise.

| Part                                 | Path                    | State                                                                                                                                                                                                                                                                                                                                                                                                                                          |
| ------------------------------------ | ----------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Daemon, session wrapper and CLI (Go) | `services/aidevassist/` | tool `explore`; delegate tools `gate`, `rank`, `judge`, `size`, `triage`, `summarize`, `draft`, `run_task`; a second opinion from a stronger model with `advise` ([docs/advise.md](docs/advise.md), off by default); `doctor`, `config`, `trust`, `lsp warm`, `flow plan_load`, `flow verify`, `flow ci`, `flow merge`; see [docs/daemon.md](docs/daemon.md)                                                                                   |
| Claude Code plugin (TypeScript)      | `plugins/aidevassist/`  | connects sessions to the daemon (MCP server `aidevassist`); the mod points Claude to `explore` at the first broad search of a session and, with the option `commitCheck`, checks whether a commit message describes its diff; the skills `/aidevassist:setup`, `/aidevassist:explore` and `/aidevassist:build` (takes a task through design, plan, implementation and review to a pull request) and the read-only subagent `aidevassist:scout` |
| opencode plugin (TypeScript)         | `opencode/aidevassist/` | connects opencode sessions to the daemon and points the model to `explore`; installed by the install script                                                                                                                                                                                                                                                                                                                                    |
| Install script (Bash)                | `install/install.sh`    | tools, binary, units, configuration, plugin and verification without root; `--uninstall --purge`                                                                                                                                                                                                                                                                                                                                               |
| systemd user units                   | `units/`                | socket-activated service                                                                                                                                                                                                                                                                                                                                                                                                                       |

## Install

```bash
curl -fsSL https://github.com/kwitsch/aidevassist/releases/latest/download/install.sh | bash
```

It needs an installed Claude Code or opencode 2 (or `--no-plugin`) and asks before it installs missing tools or the plugin. `aidevassist doctor` checks the result, including whether each language server is already in its cache (`aidevassist lsp warm` fills a cold one).

Linux with systemd only. Which endpoints the daemon can use and how to run them: [docs/local-stack.md](docs/local-stack.md).

### With opencode

The script puts the plugin for opencode into `~/.local/share/aidevassist/opencode-plugin` and prints the entry for opencode's configuration, which it does not edit. Use the absolute path:

```json
{ "plugins": ["/home/<user>/.local/share/aidevassist/opencode-plugin"] }
```

The plugin only connects sessions. Who does the child work (summaries, plans, concept lenses, decisions, `advise`) is a setting of the daemon: Claude by default, or opencode with the value `opencode_run` and a model. Without Claude Code the script asks whether to switch; code then goes to the provider of the model you choose. The script does not check the version of opencode; `aidevassist doctor` does once a setting uses `opencode_run`, and needs version 2 or newer. See [opencode children](docs/daemon.md#opencode-children).

### Verify a download

Every file of a release after `v0.2.0` has a build provenance attestation; checking it needs the [GitHub CLI](https://cli.github.com), signed in.

```bash
tag=v<X.Y.Z>
gh release download "$tag" --repo kwitsch/aidevassist --dir aidevassist-release
for file in aidevassist-release/*; do
  gh attestation verify "$file" --repo kwitsch/aidevassist --signer-workflow kwitsch/aidevassist/.github/workflows/binary-release.yml --source-ref "refs/tags/$tag" || echo "NOT VERIFIED: $file"
done
```

If every file verifies, install with `bash aidevassist-release/install.sh --version "$tag"`; the script downloads the archive again and checks it against `checksums.txt`, not against the attestation.

## Development

The dev container (`.devcontainer/`) holds every tool except Claude Code.

```bash
pnpm install
pnpm build && pnpm test && pnpm lint
node development/scripts/check-plugin-layout.ts plugins/aidevassist

cd services/aidevassist && go vet ./... && go test -race ./... && golangci-lint run

shellcheck install/install.sh && bats install/test
bash .github/scripts/install-e2e.sh # needs docker, go, pnpm, openssl, python3 and network
dprint check
```

Run the daemon without systemd:

```bash
go run ./cmd/aidevassist daemon --foreground --socket /tmp/aidevassist.sock
curl --unix-socket /tmp/aidevassist.sock http://daemon/v1/health
```

## Releases

| What                                           | Trigger                                                                | Result                                                                                                                                   |
| ---------------------------------------------- | ---------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------- |
| Binary, units, opencode plugin, install script | tag `v<X.Y.Z>` on `main`                                               | GitHub release with `aidevassist_<version>_linux_<arch>.tar.gz`, `checksums.txt`, `install.sh`, each with a build provenance attestation |
| Plugin                                         | merge to `main` that changes the plugin's build inputs and its version | tag `aidevassist-<X.Y.Z>`, plugin synced to the [kwitsch-plugins](https://github.com/kwitsch/claude-plugins) marketplace                 |

Plugin publishing is off until both exist in the repository settings:

- variable `PLUGIN_RELEASE` = `true`
- secret `RELEASE_TOKEN`: fine-grained PAT with Contents read/write on `kwitsch/claude-plugins`

The marketplace entry (`aidevassist` in `.claude-plugin/marketplace.json` of `kwitsch/claude-plugins`) is added by hand once.

## License

MIT
