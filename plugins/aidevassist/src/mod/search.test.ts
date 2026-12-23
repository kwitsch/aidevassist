import { describe, expect, test } from "vitest";
import { EXPLORE_HINT, isBroadSearch, isExploreAgent } from "./search.ts";

const bash = (command: unknown) => ({ tool: "Bash", command });

describe("isBroadSearch", () => {
  test.each([
    bash("rg foo"),
    bash("rg \"a|b\" src"),
    bash("cd x && rg foo"),
    bash("ls; rg foo"),
    bash("false || rg foo"),
    bash("(rg foo)"),
    bash("ls\nrg foo"),
    bash("rg foo 2>/dev/null"),
    bash("rg foo \"src/*.ts\" src/*.ts"),
    bash("grep -rn foo ."),
    bash("grep -nR foo src"),
    bash("grep --recursive foo"),
    bash("grep --dereference-recursive foo"),
    bash("find . -name \"*.ts\""),
    { tool: "Grep", pattern: "foo" },
    { tool: "Grep", pattern: "foo", path: "src" },
    { tool: "Glob", pattern: "**/*.ts" },
  ])("%j is broad", (call) => {
    expect(isBroadSearch(call)).toBe(true);
  });

  test.each([
    bash("ls"),
    bash("cat x | rg foo"),
    bash("git log | grep -r foo"),
    bash("grep foo a.ts"),
    bash("grep --color foo src"),
    bash("rg foo src/a.ts"),
    bash("rg foo src/a.ts 2>/dev/null"),
    bash("rg foo src/a.ts 2>&1"),
    bash("rg foo src/a.ts >/dev/null 2>&1"),
    bash("grep -rn foo src/a.ts"),
    bash("find . -maxdepth 1"),
    bash("git commit -F - <<'EOF'\nfind the bug\nEOF"),
    bash("echo rg foo"),
    bash(undefined),
    bash(7),
    { tool: "Grep", pattern: "foo", path: "src/a.ts" },
    { tool: "Grep", pattern: "foo", path: 7 },
    { tool: "Glob", pattern: "src/*.ts" },
    { tool: "Glob", pattern: 7 },
    { tool: "Glob" },
    { tool: "Read", path: "src" },
    { tool: 7, command: "rg foo" },
    {},
  ])("%j is not broad", (call) => {
    expect(isBroadSearch(call)).toBe(false);
  });
});

describe("isExploreAgent", () => {
  test.each(["Explore", "taskflow:explorer", "feature-dev:code-explorer"])("%s explores", (type) => {
    expect(isExploreAgent(type)).toBe(true);
  });

  test.each(["Plan", "general-purpose", ""])("%j does not explore", (type) => {
    expect(isExploreAgent(type)).toBe(false);
  });
});

test("the hint names the tool as Claude Code does", () => {
  expect(EXPLORE_HINT).toBe(
    "Hint from the aidevassist plugin: the MCP tool mcp__plugin_aidevassist_aidevassist__explore answers a search across the repository in one call. Pass the question as `task`; it returns places in files (definitions, references, callers, text matches). This hint is shown once per session.",
  );
});
