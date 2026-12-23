# aidevassist

- The MCP server in `mcp.template.json` is the Go binary installed by `install/install.sh`, not a bundled TypeScript server. Keep its `command` a non-`.ts` path so the preset copies the entry unchanged.
- The `PreToolUse` hook in `hooks.template.json` names the tool as Claude Code does: `mcp__plugin_<plugin>_<server>__advise`. Renaming the plugin or the server breaks it without an error.
- The mod must stay fail-open: when the daemon is unreachable, hooks pass every call through unchanged.
- `MIN_VERSION` in `src/mod/version.ts` is the oldest binary the plugin works with. Raise it in the change that starts to use something newer, after that binary is released; name it in `assets/README.md` too.
