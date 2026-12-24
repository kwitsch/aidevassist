import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { expect, test } from "vitest";

const read = (file: string) => readFileSync(fileURLToPath(new URL(`../${file}`, import.meta.url)), "utf8");
const text = (file: string) => read(`assets/${file}`);

const asset = (file: string) => {
  const [, head = "", body = ""] = /^---\n(.*?)\n---\n(.*)$/s.exec(text(file)) ?? [];

  const meta = new Map(
    head.split("\n").map((line): [string, string] => {
      const colon = line.indexOf(":");

      return [line.slice(0, colon), line.slice(colon + 1).trim()];
    }),
  );

  return { body, meta };
};

const captures = (source: string, pattern: RegExp) => [...source.matchAll(pattern)].map(([, found = ""]) => found);

const { name: plugin }: { name: string } = JSON.parse(read("package.json"));
const { mcpServers }: { mcpServers: Record<string, { command: string }> } = JSON.parse(read("mcp.template.json"));
const servers = Object.keys(mcpServers);
const [server = ""] = servers;
const PREFIX = `mcp__plugin_${plugin}_${server}__`;
const EXPLORE = `${PREFIX}explore`;

const go = (file: string) => read(`../../services/aidevassist/${file}`);

const goFields = (file: string, type: string) => {
  const [, body = ""] = new RegExp(String.raw`^type ${type} struct \{\n(.*?)^\}`, "ms").exec(go(file)) ?? [];

  return captures(body, /`json:"([^",]+)/g);
};

const nested = (field: string, fields: Array<string>) => fields.map((name) => `${field}.${name}`);

const keyPaths = (value: unknown, prefix = ""): Array<string> => {
  if (Array.isArray(value)) {
    return value.flatMap((item) => keyPaths(item, prefix));
  }

  if (typeof value !== "object" || value === null) {
    return [];
  }

  return Object.entries(value).flatMap(([key, item]) => [`${prefix}${key}`, ...keyPaths(item, `${prefix}${key}.`)]);
};

const TOOLS = new Set([
  ...captures(go("internal/front/delegate.go"), /^\t\w+Tool\s+= "(\w+)"/gm),
  ...captures(go("internal/front/server.go"), /^const ToolName = "(\w+)"/gm),
]);

const AGENTS = ["designer", "planner", "implementer", "reviewer"];
const AGENT_FILES = AGENTS.map((name) => `agents/${name}.md`);
const BUILD_FILES = [...AGENT_FILES];
const HEREDOC = /aidevassist" flow (\w+)[^\n]*<<'JSON'\n(.*?)\n\s*JSON$/gms;
const INLINE = /`(?:mcp__\w+__|flow )?([a-z_]+)` with `(\{[^`]*\})`/g;

const EXAMPLES = BUILD_FILES.flatMap((file) => [HEREDOC, INLINE].flatMap((pattern) => [...text(file).matchAll(pattern)].map(([, name = "", json = ""]) => ({ name, json }))));

const INPUTS = new Map([
  ["explore", new Set([...goFields("internal/api/explore.go", "ExploreInput"), ...nested("lenses", goFields("internal/api/explore.go", "Lens"))])],
]);

test("the plugin has one MCP server", () => {
  expect(servers).toHaveLength(1);
});

test.each(["agents/scout.md", "skills/explore/SKILL.md", ...AGENT_FILES])("%s names the tool as Claude Code does", (file) => {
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

test.each([
  ["designer", "Read, Grep, Glob, Write, Edit", "opus"],
  ["planner", "Read, Grep, Glob, Write, Edit", "opus"],
  ["implementer", "Read, Grep, Glob, Write, Edit, Bash", "sonnet"],
  ["reviewer", "Read, Grep, Glob, Bash", "sonnet"],
])("the agent %s is well-formed", (name, tools, model) => {
  const { meta } = asset(`agents/${name}.md`);

  expect(meta.get("name")).toBe(name);
  expect(meta.get("description")).toMatch(/^Internal role of \/aidevassist:build\b/);
  expect(meta.get("description")?.length).toBeLessThanOrEqual(200);
  expect(meta.get("tools")).toBe(`${EXPLORE}, ${tools}`);
  expect(meta.get("model")).toBe(model);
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

  expect(text(file)).toContain(version);
});

test.each(BUILD_FILES)("%s names only MCP tools the binary has", (file) => {
  const known = new Set([...TOOLS].map((tool) => `${PREFIX}${tool}`));

  expect(captures(text(file), /(mcp__\w+)/g).filter((name) => !known.has(name))).toEqual([]);
});

test.each(EXAMPLES)("the example of $name uses fields of its Go input: $json", ({ name, json }) => {
  expect(keyPaths(JSON.parse(json)).filter((key) => !INPUTS.get(name)?.has(key))).toEqual([]);
});

test("every tool and command with an input has an example, and every JSON object is one", () => {
  const objects = BUILD_FILES.flatMap((file) => [...text(file).matchAll(/(?:^\s*|`)\{"/gm)]);

  expect(new Set(EXAMPLES.map(({ name }) => name))).toEqual(new Set(INPUTS.keys()));
  expect(EXAMPLES).toHaveLength(objects.length);
});

test("the planner writes the sections and toolchain lines the parser reads", () => {
  const source = go("internal/flow/plan.go");
  const headings = captures(source, /^\t\w+(?:Heading|Prefix)\s+= "(.+)"$/gm);
  const [names = ""] = captures(source, /toolchainNames\s+= \[\]string\{(.*)\}/g);
  const lines = captures(names, /"([^"]+)"/g).map((name) => `- ${name}:`);
  const planner = text("agents/planner.md");

  expect(headings).toHaveLength(4);
  expect(lines).toHaveLength(5);
  expect([...headings, ...lines].filter((part) => !planner.includes(part))).toEqual([]);
});

test.each(["direct", "isolated", "BRANCH:", "ROOT:"])("the implementer names `%s`", (part) => {
  expect(text("agents/implementer.md")).toContain(`\`${part}`);
});

test.each(["agents/scout.md", "skills/setup/SKILL.md", "skills/explore/SKILL.md", ...BUILD_FILES])("%s holds nothing Claude Code would replace or run", (file) => {
  expect(text(file)).not.toMatch(/\$\d|!`|^\s*(?:`{3,}|~{3,})\s*!/m);
});

test.each(BUILD_FILES)("%s fixes no base branch and names no other plugin", (file) => {
  expect(text(file)).not.toContain("origin/main");
  expect(text(file)).not.toMatch(/taskflow|decide plugin|jev-api|graphmind|ponytail|coderabbit/i);
});
