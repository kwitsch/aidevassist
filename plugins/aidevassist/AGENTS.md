# aidevassist

- The MCP server in `mcp.template.json` is the Go binary installed by `install/install.sh`, not a bundled TypeScript server. Keep its `command` a non-`.ts` path so the preset copies the entry unchanged.
- The mod must stay fail-open: when the daemon is unreachable, hooks pass every call through unchanged.
