import { spawnSync } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { beforeAll, expect, test } from "vitest";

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
const SKILL_FILES = ["SKILL.md", "implement.reference.md", "finish.reference.md"].map((file) => `skills/build/${file}`);
const SKILL_TEXT = SKILL_FILES.map(text).join("\n");
const BUILD_FILES = [...SKILL_FILES, ...AGENT_FILES];
const HEREDOC = /aidevassist" flow (\w+)[^\n]*<<'JSON'\n(.*?)\n\s*JSON$/gms;
const INLINE = /`(?:mcp__\w+__|flow )?([a-z_]+)` with `(\{[^`]*\})`/g;

const EXAMPLES = BUILD_FILES.flatMap((file) => [HEREDOC, INLINE].flatMap((pattern) => [...text(file).matchAll(pattern)].map(([, name = "", json = ""]) => ({ name, json }))));

const INPUTS = new Map([
  ["plan_load", new Set(goFields("cmd/aidevassist/flow.go", "planLoadInput"))],
  ["verify", new Set(goFields("internal/flow/verify.go", "VerifyInput"))],
  ["merge", new Set([...goFields("internal/flow/merge.go", "MergeInput"), ...nested("entries", goFields("internal/flow/merge.go", "MergeEntry"))])],
  ["ci", new Set(goFields("internal/flow/ci.go", "CIInput"))],
  ["size", new Set(goFields("internal/api/delegate.go", "SizeInput"))],
  ["triage", new Set([...goFields("internal/api/delegate.go", "TriageInput"), ...nested("findings", goFields("internal/api/delegate.go", "TriageFinding"))])],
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

test.each(["setup", "explore", "build"])("the skill %s is well-formed", (skill) => {
  const { body, meta } = asset(`skills/${skill}/SKILL.md`);

  expect(meta.get("name")).toBe(skill);
  expect(meta.get("description")).toMatch(/\S/);
  expect(meta.get("description")?.length).toBeLessThanOrEqual(1536);
  expect(meta.has("allowed-tools")).toBe(false);
  expect(meta.has("disable-model-invocation")).toBe(false);
  expect(body).toContain("$ARGUMENTS");
});

test.each([
  ["skills/build/SKILL.md", "size"],
  ["skills/build/finish.reference.md", "triage"],
])("%s names the tool %s as Claude Code does", (file, tool) => {
  expect(text(file)).toContain(`\`${PREFIX}${tool}\``);
});

test("the skill uses exactly the flow commands of the binary", () => {
  const used = captures(BUILD_FILES.map(text).join("\n"), /(?:aidevassist"? |`)flow (\w+)/g);
  const known = captures(go("cmd/aidevassist/flow.go"), /case "(\w+)":/g);

  expect(new Set(used)).toEqual(new Set(known));
});

test.each([
  ["internal/flow/plan.go", "Plan", ["status", "waves", "findings"]],
  ["internal/flow/plan.go", "Task", ["complexity"]],
  ["internal/flow/verify.go", "VerifyResult", ["status", "head", "failures", "evidence", "changed", "coverage"]],
  ["internal/flow/merge.go", "MergeResult", ["status"]],
  ["internal/flow/merge.go", "MergedEntry", ["cleanup"]],
  ["internal/flow/ci.go", "CIResult", ["status", "jobs"]],
  ["internal/flow/ci_platform.go", "CIJob", ["name", "state", "cause", "p", "rerunId", "reason", "log"]],
  ["internal/api/delegate.go", "SizeOutput", ["size", "confident", "probabilities"]],
  ["internal/api/delegate.go", "TriageOutput", ["git"]],
  ["internal/api/delegate.go", "TriageGit", ["clean", "branch", "head"]],
  ["internal/api/delegate.go", "TriagedFinding", ["where"]],
  ["internal/api/api.go", "BuildInfo", ["version"]],
])("the skill reads fields that %s has in %s", (file, type, fields) => {
  const named = captures(SKILL_TEXT, /`(?:git\.)?(\w+)`/g);

  expect(goFields(file, type)).toEqual(expect.arrayContaining(fields));
  expect(named).toEqual(expect.arrayContaining(fields));
});

test("a finding outside the changes has the word the tool returns", () => {
  const [outside = "no constant"] = captures(go("internal/api/delegate.go"), /WhereOutside\s+= "(\w+)"/g);

  expect(text("skills/build/finish.reference.md")).toContain(`\`${outside}\``);
});

test.each(["skills/setup/SKILL.md", "skills/explore/SKILL.md", ...SKILL_FILES])("every relative link of %s leads to a file", (file) => {
  const links = captures(text(file), /\]\((?!https?:|#)([^)#]+)/g);

  expect(links.filter((link) => !existsSync(new URL(link, new URL(`../assets/${file}`, import.meta.url))))).toEqual([]);
});

test("the skill links every reference file beside it", () => {
  const files = readdirSync(new URL("../assets/skills/build", import.meta.url)).filter((file) => file !== "SKILL.md");
  const links = captures(text("skills/build/SKILL.md"), /\]\(([^)#]+\.reference\.md)/g);

  expect(new Set(links)).toEqual(new Set(files));
});

test("the skill starts exactly the agents the plugin has for it", () => {
  expect(new Set(captures(SKILL_TEXT, /(?<!\/)aidevassist:([a-z]+)/g))).toEqual(new Set(AGENTS));
});

test("a merge entry takes the branch and the worktree the implementer returned", () => {
  const entries = EXAMPLES.flatMap(({ name, json }) => (name === "merge" ? [JSON.parse(json)] : []));

  expect(entries).toEqual([{ target: "<work branch>", entries: [{ id: 1, branch: "<BRANCH>", worktree: "<ROOT>" }] }]);
});

test("the texts of the skill stay short", () => {
  const sizes = BUILD_FILES.map((file) => Buffer.byteLength(text(file)));

  expect(Buffer.byteLength(text("skills/build/SKILL.md"))).toBeLessThanOrEqual(12_288);
  expect(sizes.reduce((sum, size) => sum + size, 0)).toBeLessThanOrEqual(40_960);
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

test.each(["agents/implementer.md", "skills/build/SKILL.md"])("%s forbids a way around a refused call", (file) => {
  expect(text(file)).toMatch(/refused[^.\n]*(?:tool|command)[^.\n]*\. Never reach the same effect another way/);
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

const PRIVATE_ADDRESS = "a private address (the name or address of a host in the user's network, or a personal e-mail address; loopback addresses and values that already stand in the repository are allowed)";

test.each(["designer", "planner", "reviewer"])("the agent %s defines a private address", (name) => {
  expect(text(`agents/${name}.md`)).toContain(PRIVATE_ADDRESS);
});

test.each(["designer", "planner"])("the agent %s writes a document that may be committed", (name) => {
  expect(text(`agents/${name}.md`)).toMatch(/may be committed[^\n]*relative to the checkout[^\n]*no secret[^\n]*home directory, the checkout or the session scratchpad/);
});

test("the reviewer blocks a secret or a local path in a document", () => {
  const [documentMode = ""] = text("agents/reviewer.md").split("## Mode `task`");

  expect(documentMode).toMatch(/A secret[^\n]*private address[^\n]*absolute path[^\n]*is `blocking`/);
});

test("the plan names the file of the spec, not its path", () => {
  expect(text("agents/planner.md")).toContain("the file name of the spec");
  expect(text("agents/planner.md")).not.toContain("the path of the spec");
});

const DOCUMENTS = ["design.md", "spec.md", "plan.md"];

test("the skill reads a key that the binary declares", () => {
  expect(text("skills/build/SKILL.md")).toContain("build.docs_dir");
  expect(go("internal/config/schema.go")).toContain("Name: \"build.docs_dir\"");
});

test("the skill reads the configuration in a form every binary knows", () => {
  const commands = captures(text("skills/build/SKILL.md"), /^(.*aidevassist" config show.*)$/gm);

  expect(commands).toHaveLength(1);
  expect(commands.join("")).not.toMatch(/--format|--json/);
});

test.each(DOCUMENTS)("the storing checks the path of %s and adds it by name", (file) => {
  const steps = text("skills/build/implement.reference.md");

  expect(steps).toContain(`git check-ignore -q -- <docs>/${file}; echo "$?"`);
  expect(captures(steps, /git add -- (.*)$/gm).join(" ")).toContain(`<docs>/${file}`);
});

test("the storing checks a document that changed after its last review", () => {
  const [, rest = ""] = text("skills/build/implement.reference.md").split("### 2. Documents");
  const [section = ""] = rest.split("\n### 3.");
  const [before = ""] = section.split("cp \"<run>/design.md\"");

  expect(before).toMatch(/changed after its last review[^\n]*`aidevassist:reviewer` in mode `document`[^\n]*secret[^\n]*private address[^\n]*absolute path/);
  expect(before).toMatch(/store none of them[^\n]*fallback without a clean-up/);
});

test.each(["## 1. Review of the branch", "## 7. Push and pull request"])("the section %s names the committed documents", (heading) => {
  const [, rest = ""] = text("skills/build/finish.reference.md").split(heading);
  const [section = ""] = rest.split("\n## ");

  expect(section).toContain("`<docs>`");
});

test.each(BUILD_FILES)("%s uses no command substitution", (file) => {
  expect(text(file)).not.toContain("$(");
});

const ignoreStatuses: Array<number | null> = [];

beforeAll(() => {
  const dir = mkdtempSync(path.join(tmpdir(), "aidevassist-build-"));
  const env = { GIT_CONFIG_NOSYSTEM: "1", HOME: "/nonexistent", PATH: process.env.PATH };
  const git = (...args: Array<string>) => spawnSync("git", ["-C", dir, ...args], { env }).status;
  const status = (file: string) => git("check-ignore", "-q", "--", file);

  try {
    const init = git("init", "-q");

    writeFileSync(path.join(dir, ".gitignore"), "ignored/\n");

    mkdirSync(path.join(dir, "target"));

    symlinkSync("target", path.join(dir, "link"));

    symlinkSync("missing", path.join(dir, "dangling"));

    ignoreStatuses.push(init, status("docs/run/design.md"), status("ignored/run/design.md"), status("link/run/design.md"), status("dangling/run/design.md"));
  } finally {
    rmSync(dir, { force: true, recursive: true });
  }
});

test("git check-ignore tells a new path from an ignored one and from one behind a link", () => {
  expect(ignoreStatuses).toEqual([0, 1, 0, 128, 128]);
});
