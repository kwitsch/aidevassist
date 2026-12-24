# aidevassist

- The MCP server in `mcp.template.json` is the Go binary installed by `install/install.sh`, not a bundled TypeScript server. Keep its `command` a non-`.ts` path so the preset copies the entry unchanged.
- The `PreToolUse` hook in `hooks.template.json` names the tool as Claude Code does: `mcp__plugin_<plugin>_<server>__advise`. `EXPLORE_HINT` in `src/mod/search.ts`, the skill `explore` and `assets/agents/scout.md` name `mcp__plugin_<plugin>_<server>__explore` the same way; `test/assets.test.ts` checks the skill and the agent. Renaming the plugin or the server breaks the hook and the hint without an error.
- Skills (`assets/skills/<name>/SKILL.md`) and agents (`assets/agents/<name>.md`) are hand-written; the build copies them unchanged.
- The mod must stay fail-open: when the daemon is unreachable, hooks pass every call through unchanged. Debug lines of the commit check are fixed texts plus an exit code and a known error code, because errors of git, of the CLI and of `JSON.parse` can quote the commit.
- `MIN_VERSION` in `src/mod/version.ts` is the oldest binary the plugin works with. Raise it in the change that starts to use something newer, either after that binary is released, or in the change that the next binary release will contain, which is then released right after the merge. Name it in `assets/README.md` and `assets/skills/setup/SKILL.md` too.
