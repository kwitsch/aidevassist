import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import plugin from "./index.ts";
import { setup } from "./setup.ts";
import type { ContextEvent, LocalServer, PluginContext, SystemPart } from "./types/opencode.ts";

const LINE = "For a broad search in this repository call tools.aidevassist.explore through the tool execute, with the task alone, before you search file by file.";
const FIRST: SystemPart = { type: "text", text: "first" };

let home = "";

const written = () => vi.mocked(process.stderr.write).mock.calls.map(([text]) => String(text));

interface Fake {
  ctx: PluginContext;
  servers: Map<string, LocalServer>;
  hooks: Array<(event: ContextEvent) => void>;
}

const fake = (): Fake => {
  const servers = new Map<string, LocalServer>();
  const hooks: Array<(event: ContextEvent) => void> = [];

  return {
    servers,
    hooks,
    ctx: {
      location: { directory: "/work/repo" },
      mcp: { transform: (edit) => edit({ set: (name, server) => servers.set(name, server) }) },
      session: { hook: (_name, handler) => void hooks.push(handler) },
    },
  };
};

beforeEach(() => {
  home = mkdtempSync(path.join(tmpdir(), "aidevassist-opencode-"));

  mkdirSync(path.join(home, ".local/bin"), { recursive: true });

  writeFileSync(path.join(home, ".local/bin/aidevassist"), "");

  vi.stubEnv("HOME", home);

  vi.stubEnv("EXPLORE_DEPTH", "");

  vi.stubEnv("AIDEVASSIST_DECIDE_CHILD", "");

  vi.spyOn(process.stderr, "write");
});

afterEach(() => {
  vi.restoreAllMocks();

  vi.unstubAllEnvs();

  rmSync(home, { recursive: true, force: true });
});

test("the module is an opencode plugin", () => {
  expect(plugin).toEqual({ id: "aidevassist", setup });
});

test.each(["EXPLORE_DEPTH", "AIDEVASSIST_DECIDE_CHILD"])("a child with %s gets nothing", async (name) => {
  vi.stubEnv(name, "1");

  const { ctx, servers, hooks } = fake();

  await setup(ctx);

  expect([servers.size, hooks.length, written().length]).toEqual([0, 0, 0]);
});

test("a missing binary is one line and nothing else", async () => {
  rmSync(path.join(home, ".local/bin/aidevassist"));

  const { ctx, servers, hooks } = fake();

  await setup(ctx);

  expect([servers.size, hooks.length]).toEqual([0, 0]);
  expect(written()).toHaveLength(1);
  expect(written()[0]).toMatch(/^aidevassist: .*\.local\/bin\/aidevassist does not exist.*\n$/u);
});

test("the MCP server runs for the directory of the session", async () => {
  const { ctx, servers } = fake();

  await setup(ctx);

  expect([...servers]).toEqual([["aidevassist", {
    type: "local",
    command: [path.join(home, ".local/bin/aidevassist"), "mcp"],
    cwd: "/work/repo",
    environment: { CLAUDE_PROJECT_DIR: "/work/repo", CLAUDE_CODE_SESSION_ID: "", AIDEVASSIST_CLIENT: "opencode" },
  }]]);

  expect(written()).toEqual([]);
});

test("the context gets one line, and none without tools", async () => {
  const { ctx, hooks } = fake();

  await setup(ctx);

  const withTools: ContextEvent = { system: [FIRST], tools: { execute: {} } };

  hooks[0]?.(withTools);

  expect(withTools.system).toEqual([FIRST, { type: "text", text: LINE }]);

  for (const tools of [{}, undefined]) {
    const event: ContextEvent = { system: [FIRST], tools };

    hooks[0]?.(event);

    expect(event.system).toEqual([FIRST]);
  }
});

test("an error in the hook is one fixed line", async () => {
  const { ctx, hooks } = fake();

  await setup(ctx);

  const event: ContextEvent = { system: [FIRST], tools: { execute: {} } };

  Object.freeze(event.system);

  expect(() => hooks[0]?.(event)).not.toThrow();
  expect(event.system).toEqual([FIRST]);
  expect(written()).toEqual(["aidevassist: the hint for explore could not be added\n"]);
});

test("an error in setup is one fixed line", async () => {
  const { ctx } = fake();

  ctx.mcp.transform = () => {
    throw new Error("private text");
  };

  await expect(setup(ctx)).resolves.toBeUndefined();

  expect(written()).toEqual(["aidevassist: the plugin could not be set up\n"]);
});
