import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { expect, test } from "vitest";

const read = (file: string) => readFileSync(fileURLToPath(new URL(`../${file}`, import.meta.url)), "utf8");

const asset = (file: string) => {
  const [, head = "", body = ""] = /^---\n(.*?)\n---\n(.*)$/s.exec(read(`assets/${file}`)) ?? [];

  const meta = new Map(
    head.split("\n").map((line): [string, string] => {
      const colon = line.indexOf(":");

      return [line.slice(0, colon), line.slice(colon + 1).trim()];
    }),
  );

  return { body, meta };
};

const { name: plugin }: { name: string } = JSON.parse(read("package.json"));
const { mcpServers }: { mcpServers: Record<string, { command: string }> } = JSON.parse(read("mcp.template.json"));
const servers = Object.keys(mcpServers);
const [server = ""] = servers;
const EXPLORE = `mcp__plugin_${plugin}_${server}__explore`;

test("the plugin has one MCP server", () => {
  expect(servers).toHaveLength(1);
});

test.each(["agents/scout.md", "skills/explore/SKILL.md"])("%s names the tool as Claude Code does", (file) => {
  expect(asset(file).body).toContain(`\`${EXPLORE}\``);
});

test.each(["agents/scout.md", "skills/explore/SKILL.md"])("%s says what `more` of an outline is", (file) => {
  expect(asset(file).body).toContain("`more`");
  expect(asset(file).body).toContain("`name:line`");
});

test("scout has exactly the read-only tools", () => {
  const { meta } = asset("agents/scout.md");

  expect(meta.get("name")).toBe("scout");
  expect(meta.get("description")).toMatch(/\S/);
  expect(meta.get("tools")).toBe(`${EXPLORE}, Read, Grep, Glob`);
});

test.each(["setup", "explore"])("the skill %s is well-formed", (skill) => {
  const { body, meta } = asset(`skills/${skill}/SKILL.md`);

  expect(meta.get("name")).toBe(skill);
  expect(meta.get("description")).toMatch(/\S/);
  expect(meta.get("description")?.length).toBeLessThanOrEqual(1536);
  expect(meta.has("allowed-tools")).toBe(false);
  expect(meta.has("disable-model-invocation")).toBe(false);
  expect(body).toContain("$ARGUMENTS");
  expect(body).not.toMatch(/\$\d/);
});

test.each(["README.md", "skills/setup/SKILL.md"])("%s names the oldest binary the plugin works with", (file) => {
  const [, version = "no version"] = /MIN_VERSION = "([^"]+)"/.exec(read("src/mod/version.ts")) ?? [];

  expect(read(`assets/${file}`)).toContain(version);
});
