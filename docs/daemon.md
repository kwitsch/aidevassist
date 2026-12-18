# Daemon

`aidevassist daemon` is one process per user. It holds the complete configuration and enforces it for every session. Sessions talk to it over a unix socket; it never opens a network listener.

## Start and stop

The daemon is started by systemd through socket activation (`units/`). There is no other way to start it in production and no auto-spawn.

| Action                      | Command                                                        |
| --------------------------- | -------------------------------------------------------------- |
| Enable                      | `systemctl --user enable --now aidevassist.socket`             |
| Reload the configuration    | `systemctl --user reload aidevassist.service` (sends `SIGHUP`) |
| Restart after an update     | `systemctl --user restart aidevassist.service`                 |
| Logs                        | `journalctl --user -u aidevassist`                             |
| Without systemd (CI, tests) | `aidevassist daemon --foreground --socket <path>`              |

- The daemon reads its configuration before it serves. An invalid file stops the start; an invalid file on reload keeps the running configuration.
- It exits with code 0 after `daemon.idle_exit_ms` without a connection. The socket unit stays active and the next connection starts it again.
- On `SIGTERM` it stops accepting requests and waits up to `daemon.drain_timeout_ms` for running ones.
- In foreground mode a lock file next to the socket (`<path>.lock`) allows one daemon per socket and lets a new start replace a stale socket file.
- Connections from another user are closed (`SO_PEERCRED`).

## Endpoints

HTTP/1.1 with JSON bodies over the unix socket, for example `curl --unix-socket "$XDG_RUNTIME_DIR/aidevassist/daemon.sock" http://x/v1/status`.

| Endpoint                          | Content                                                                             |
| --------------------------------- | ----------------------------------------------------------------------------------- |
| `GET /v1/health`                  | version, build, pid, uptime, protocol number                                        |
| `GET /v1/status`                  | health plus open connections, configuration path and required keys that are not set |
| `GET /v1/config?projectDir=<abs>` | effective configuration of a session with the source of every key                   |

Errors are `{"error": {"code", "message"}}`. A client that sends `X-Aidevassist-Protocol` with a number other than the daemon's gets `409` with code `protocol`: the binary was updated and the session has to be restarted.

## Configuration

The daemon configuration is `~/.config/aidevassist/config.toml` (`$XDG_CONFIG_HOME` is honored). The schema lives in `internal/config/schema.go`; every key has a class.

| Class    | Meaning                                                             | In a project file                                  |
| -------- | ------------------------------------------------------------------- | -------------------------------------------------- |
| `strict` | upstream endpoints, binary paths, limits, egress checks, trust rule | not allowed; the whole project file is rejected    |
| `policy` | where data may go                                                   | allowed; a value that adds a recipient needs trust |
| `tuning` | budgets and timeouts                                                | allowed; clamped to the daemon's bounds            |

```bash
aidevassist config check                 # required keys that are missing: key, default, prompt (exit 3)
aidevassist config set s1.url http://127.0.0.1:8080
aidevassist config show                  # key, value, source, class, note
aidevassist config show --project .      # merged with the project file of this repository
```

`config set` rewrites the file; comments in it are not kept.

## Project file and trust

A repository can carry `.aidevassist.toml` in its root. The daemon reads the file of the working tree a session runs in.

```toml
[loop]
backend = "external"

[explore]
tokens_per_lens = 400
```

- A strict or unknown key, a value outside its enum, a TOML error or a file that resolves to a path outside the repository rejects the file as a whole (error code `config`).
- A project chooses a mode only. Endpoints, models and keys always come from the daemon configuration.
- `loop.backend = "external"` sends data to a recipient other than this machine and Claude. Unless the daemon configuration already uses that backend, the value applies only after approval. Until then the daemon's value stays in force and the key's source is `project-untrusted`.
- Tightening (`external` to `claude_p`) applies at once.

```bash
aidevassist trust            # show the file and what it loosens, then ask at the terminal
aidevassist trust --list
aidevassist trust --revoke
```

An approval pins the SHA-256 of the file under the repository's git common directory in `~/.local/state/aidevassist/trust.json`. It covers every worktree whose file has the same content, and any change to the file withdraws it. `aidevassist trust` needs a terminal, so an agent session cannot approve a file for itself. The store belongs to the same user: it protects against loosening through a pull, a merge or a foreign repository, not against a process that edits the store.
