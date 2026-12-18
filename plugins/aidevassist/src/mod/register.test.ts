import { expect, test } from "claude-code/testing";

test("the mod passes a tool call through", async ($, on) => {
  on("session.start", async (_$, e) => ({ cwd: e.cwd }));

  on("tool.call", () => ({ result: "ok" }));

  await $.session.start({ cwd: "/proj", surface: "terminal", isInteractive: true });

  expect(await $.tool.call({ tool: "Bash", command: "ls" })).toEqual({ result: "ok" });
});
