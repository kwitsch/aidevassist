import type { On } from "claude-code";
import { expect, test } from "claude-code/testing";
import { EXPLORE_HINT } from "./search.ts";

const INSTALL = "Install or update it: https://github.com/kwitsch/aidevassist#install";
const ok = (stdout: string, exitCode = 0) => ({ value: { exitCode, stdout, stderr: "", isStdoutTruncated: false, isStderrTruncated: false } });

const startable = (on: On) => {
  on("session.start", async (_$, e) => ({ cwd: e.cwd }));
  on("env.get", () => ({ value: "/home/u" }));
  on("process.run", () => ok("{\"version\":\"dev\"}"));
};

test("the mod passes a tool call through", async ($, on) => {
  on("session.start", async (_$, e) => ({ cwd: e.cwd }));
  on("env.get", () => ({ value: "/home/u" }));
  on("process.run", () => ok("{\"version\":\"dev\"}"));

  on("tool.call", () => ({ result: "ok" }));

  await $.session.start({ cwd: "/proj", surface: "terminal", isInteractive: true });

  expect(await $.tool.call({ tool: "Bash", command: "ls" })).toEqual({ result: "ok" });
});

test("a session with an old binary starts and shows a hint", async ($, on) => {
  const toasts: Array<string> = [];
  const runs: Array<ReadonlyArray<string>> = [];

  on("session.start", async (_$, e) => ({ cwd: e.cwd }));
  on("env.get", () => ({ value: "/home/u" }));
  on("process.run", (_$, e) => {
    runs.push(e.argv);

    return ok("{\"version\":\"0.0.1\"}");
  });
  on("ui.toast", (_$, e) => {
    toasts.push(e.text);

    return { value: undefined };
  });

  expect(await $.session.start({ cwd: "/proj", surface: "terminal", isInteractive: true })).toEqual({ cwd: "/proj" });
  expect(runs).toEqual([["/home/u/.local/bin/aidevassist", "version", "--json"]]);
  expect(toasts).toEqual([`the binary is 0.0.1, the plugin needs 0.2.0 or newer. ${INSTALL}`]);
});

test("a session without the binary starts and shows a hint", async ($, on) => {
  const toasts: Array<string> = [];
  const logs: Array<string> = [];

  on("session.start", async (_$, e) => ({ cwd: e.cwd }));
  on("env.get", () => ({ value: "/home/u" }));
  on("process.run", () => ({ deny: "spawn ENOENT" }));
  on("ui.log", (_$, e) => {
    logs.push(e.text);

    return { value: undefined };
  });
  on("ui.toast", (_$, e) => {
    toasts.push(e.text);

    return { value: undefined };
  });

  expect(await $.session.start({ cwd: "/proj", surface: "terminal", isInteractive: true })).toEqual({ cwd: "/proj" });
  expect(toasts).toEqual([`the binary ~/.local/bin/aidevassist cannot be run. ${INSTALL}`]);
  expect(logs).toEqual([expect.stringContaining("spawn ENOENT")]);
});

test("a session without a person checks nothing", async ($, on) => {
  let runs = 0;

  on("session.start", async (_$, e) => ({ cwd: e.cwd }));
  on("env.get", () => ({ value: "/home/u" }));
  on("process.run", () => {
    runs++;

    return ok("");
  });

  await $.session.start({ cwd: "/proj", surface: null, isInteractive: false });

  expect(runs).toBe(0);
});

test("the first broad search gets the hint after the context it already has, the second does not", async ($, on) => {
  on("tool.call", () => ({ result: "ok", context: ["other"] }));

  expect(await $.tool.call({ tool: "Bash", command: "ls" })).toEqual({ result: "ok", context: ["other"] });
  expect(await $.tool.call({ tool: "Bash", command: "rg foo" })).toEqual({ result: "ok", context: ["other", EXPLORE_HINT] });
  expect(await $.tool.call({ tool: "Bash", command: "rg bar" })).toEqual({ result: "ok", context: ["other"] });
});

test("two parallel searches give one hint", async ($, on) => {
  on("tool.call", () => ({ result: "ok" }));

  const done = await Promise.all([$.tool.call({ tool: "Bash", command: "rg foo" }), $.tool.call({ tool: "Bash", command: "rg bar" })]);

  expect(done.filter((d) => d.context !== undefined)).toEqual([{ result: "ok", context: [EXPLORE_HINT] }]);
});

test("a refused search stays refused and leaves the hint to the next one", async ($, on) => {
  on("tool.call", { tool: "Bash", command: "rg secret" }, () => ({ deny: "no" }));
  on("tool.call", () => ({ result: "ok" }));

  expect(await $.tool.call({ tool: "Bash", command: "rg secret" })).toEqual({ deny: "no" });
  expect(await $.tool.call({ tool: "Bash", command: "rg foo" })).toEqual({ result: "ok", context: [EXPLORE_HINT] });
});

test("a new session gets the hint again, also without a person", async ($, on) => {
  startable(on);
  on("tool.call", () => ({ result: "ok" }));

  await $.session.start({ cwd: "/proj", surface: "terminal", isInteractive: true });

  expect(await $.tool.call({ tool: "Bash", command: "rg foo" })).toEqual({ result: "ok", context: [EXPLORE_HINT] });

  await $.session.start({ cwd: "/proj", surface: null, isInteractive: false });

  expect(await $.tool.call({ tool: "Bash", command: "rg foo" })).toEqual({ result: "ok", context: [EXPLORE_HINT] });
  expect(await $.tool.call({ tool: "Bash", command: "rg foo" })).toEqual({ result: "ok" });
});

test("an exploring subagent gets the hint at its start and a following search does not", async ($, on) => {
  on("classic.SubagentStart", () => ({ additionalContext: ["other"] }));
  on("tool.call", () => ({ result: "ok" }));

  expect(await $.classic.SubagentStart({ agent_id: "a1", agent_type: "Explore" })).toEqual({ additionalContext: ["other", EXPLORE_HINT] });
  expect(await $.classic.SubagentStart({ agent_id: "a2", agent_type: "Explore" })).toEqual({ additionalContext: ["other"] });
  expect(await $.tool.call({ tool: "Bash", command: "rg foo" })).toEqual({ result: "ok" });
});

test("another subagent type gets no hint and uses none up", async ($, on) => {
  on("classic.SubagentStart", () => ({}));
  on("tool.call", () => ({ result: "ok" }));

  expect(await $.classic.SubagentStart({ agent_id: "a1", agent_type: "Plan" })).toEqual({});
  expect(await $.tool.call({ tool: "Bash", command: "rg foo" })).toEqual({ result: "ok", context: [EXPLORE_HINT] });
});

test("there is no hint when the binary cannot be run", async ($, on) => {
  on("session.start", async (_$, e) => ({ cwd: e.cwd }));
  on("env.get", () => ({ value: "/home/u" }));
  on("process.run", () => ({ deny: "spawn ENOENT" }));
  on("ui.log", () => ({ value: undefined }));
  on("ui.toast", () => ({ value: undefined }));
  on("tool.call", () => ({ result: "ok" }));

  await $.session.start({ cwd: "/proj", surface: "terminal", isInteractive: true });

  expect(await $.tool.call({ tool: "Bash", command: "rg foo" })).toEqual({ result: "ok" });
});
