import { expect, test } from "claude-code/testing";

const INSTALL = "Install or update it: https://github.com/kwitsch/aidevassist#install";
const ok = (stdout: string, exitCode = 0) => ({ value: { exitCode, stdout, stderr: "", isStdoutTruncated: false, isStderrTruncated: false } });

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
