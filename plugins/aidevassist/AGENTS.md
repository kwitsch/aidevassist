# aidevassist

- The MCP server in `mcp.template.json` is the Go binary installed by `install/install.sh`, not a bundled TypeScript server. Keep its `command` a non-`.ts` path so the preset copies the entry unchanged.
- The `PreToolUse` hook in `hooks.template.json` names the tool as Claude Code does: `mcp__plugin_<plugin>_<server>__advise`. `EXPLORE_HINT` in `src/mod/search.ts` names `mcp__plugin_<plugin>_<server>__explore` the same way. Renaming the plugin or the server breaks both without an error.
- The mod must stay fail-open: when the daemon is unreachable, hooks pass every call through unchanged. Debug lines of the commit check are fixed texts plus an exit code and a known error code, because errors of git, of the CLI and of `JSON.parse` can quote the commit.
- `MIN_VERSION` in `src/mod/version.ts` is the oldest binary the plugin works with, `COMMIT_CHECK_MIN_VERSION` the oldest one for the part behind the option `commitCheck`. Raise one in the change that starts to use something newer, after that binary is released; name it in `assets/README.md` too.
