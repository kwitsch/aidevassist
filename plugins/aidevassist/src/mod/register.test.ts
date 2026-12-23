import type { On, ToolCallResult } from "claude-code";
import { expect, test } from "claude-code/testing";
import { EXPLORE_HINT } from "./search.ts";

const INSTALL = "Install or update it: https://github.com/kwitsch/aidevassist#install";
const ok = (stdout: string, exitCode = 0, stderr = "") => ({ value: { exitCode, stdout, stderr, isStdoutTruncated: false, isStderrTruncated: false } });

const startable = (on: On, version = "dev") => {
  on("session.start", async (_$, e) => ({ cwd: e.cwd }));
  on("env.get", () => ({ value: "/home/u" }));
  on("process.run", () => ok(JSON.stringify({ version })));
};

type Reply = ReturnType<typeof ok> | { deny: string };

interface Run {
  argv: ReadonlyArray<string>;
  stdin: string | undefined;
  timeoutMs: number | undefined;
}

const MARKER = "SECRET-IN-DIFF";
const CHECKED = { options: { commitCheck: true } };
const COMMIT = { tool: "Bash", command: "git commit -am update" } as const;
const COMMITTED = { result: { stdout: `[main 1a2b3c4] Add ${MARKER}\n 1 file changed\n`, stderr: "", interrupted: false } };
const SHOWN = ok(`Add ${MARKER}\n\u0000\n\ndiff --git a/a.txt b/a.txt\n+${MARKER}\n`);
const REJECTED = ok("{\"verdict\":\"reject\",\"p\":0.03}");
const NOTE = "Commit check of the aidevassist plugin: the decision model found the message of commit 1a2b3c4 to be about another change than its diff (probability of a match 0.03). Compare the two. If the message is wrong and the commit is not pushed, amend it; otherwise go on. The check reads only the start of long diffs and can be wrong.";

const committing = (on: On, done: ToolCallResult, git: Reply, gate: Reply) => {
  const runs: Array<Run> = [];
  const logs: Array<string> = [];

  on("tool.call", () => done);
  on("env.get", () => ({ value: "/home/u" }));
  on("process.run", (_$, e) => {
    runs.push({ argv: e.argv, stdin: e.init?.stdin, timeoutMs: e.init?.timeoutMs });

    return e.argv[0] === "git" ? git : gate;
  });
  on("ui.log", (_$, e) => {
    logs.push(`${e.to}: ${e.text}`);

    return { value: undefined };
  });

  return { logs, runs };
};

const FAILURES: Array<{ name: string; git: Reply; gate: Reply; reason: string }> = [
  { name: "git show cannot start", git: { deny: `spawn ${MARKER}` }, gate: REJECTED, reason: "git show could not start or took over 3 s" },
  { name: "git show fails", git: ok(MARKER, 128, `fatal: ${MARKER}`), gate: REJECTED, reason: "git show exited with 128" },
  { name: "cli gate cannot start", git: SHOWN, gate: { deny: `spawn ${MARKER}` }, reason: "cli gate could not start or took over 8 s" },
  { name: "cli gate reports a known error", git: SHOWN, gate: ok("", 1, `aidevassist cli gate: upstream: the server answered ${MARKER} with 500`), reason: "cli gate exited with 1 (upstream)" },
  { name: "cli gate reports another error", git: SHOWN, gate: ok("", 1, `no daemon ${MARKER}`), reason: "cli gate exited with 1" },
  { name: "the answer is not JSON", git: SHOWN, gate: ok(`${MARKER} is not JSON`), reason: "the answer of cli gate is not usable" },
  { name: "the answer has no known verdict", git: SHOWN, gate: ok(`{"verdict":"${MARKER}"}`), reason: "the answer of cli gate is not usable" },
];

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

test("after /clear the hint comes again, after another session end it does not", async ($, on) => {
  on("session.end", async (_$, e) => ({ sessionId: e.sessionId }));
  on("tool.call", () => ({ result: "ok" }));

  expect(await $.tool.call({ tool: "Bash", command: "rg foo" })).toEqual({ result: "ok", context: [EXPLORE_HINT] });

  await $.session.end({ reason: "resume", sessionId: "s1", resume: { id: "s1" } });

  expect(await $.tool.call({ tool: "Bash", command: "rg foo" })).toEqual({ result: "ok" });

  await $.session.end({ reason: "clear", sessionId: "s1", resume: { id: "s1" } });

  expect(await $.tool.call({ tool: "Bash", command: "rg foo" })).toEqual({ result: "ok", context: [EXPLORE_HINT] });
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

  on("session.end", async (_$, e) => ({ sessionId: e.sessionId }));

  await $.session.start({ cwd: "/proj", surface: "terminal", isInteractive: true });

  expect(await $.tool.call({ tool: "Bash", command: "rg foo" })).toEqual({ result: "ok" });

  await $.session.end({ reason: "clear", sessionId: "s1", resume: { id: "s1" } });

  expect(await $.tool.call({ tool: "Bash", command: "rg foo" })).toEqual({ result: "ok" });
});

test("by default a commit is not checked", async ($, on) => {
  const { logs, runs } = committing(on, COMMITTED, SHOWN, REJECTED);

  expect(await $.tool.call(COMMIT)).toBe(COMMITTED);
  expect(runs).toEqual([]);
  expect(logs).toEqual([]);
});

test("a rejected commit keeps its result and gets one note", CHECKED, async ($, on) => {
  const { logs, runs } = committing(on, { ...COMMITTED, context: ["other"] }, SHOWN, REJECTED);
  const done = await $.tool.call(COMMIT);

  expect(done).toEqual({ ...COMMITTED, context: ["other", NOTE] });
  expect((done.context ?? []).join("\n")).not.toContain(MARKER);
  expect(runs).toEqual([
    { argv: ["git", "show", "--no-color", "--no-ext-diff", "--no-textconv", "--no-show-signature", "--format=%B%x00", "1a2b3c4"], stdin: undefined, timeoutMs: 3000 },
    {
      argv: ["/home/u/.local/bin/aidevassist", "cli", "gate"],
      stdin: JSON.stringify({ catalog: "commit-message-matches-diff", text: `Commit message:\nAdd ${MARKER}\n\nDiff:\ndiff --git a/a.txt b/a.txt\n+${MARKER}` }),
      timeoutMs: 8000,
    },
  ]);
  expect(logs).toEqual([]);
});

test("a commit in a call that failed afterwards is checked too", CHECKED, async ($, on) => {
  committing(on, { isError: true, result: undefined, text: "Exit code 1\n[main 1a2b3c4] Update\nrejected" }, SHOWN, REJECTED);

  expect((await $.tool.call(COMMIT)).context).toEqual([NOTE]);
});

for (const verdict of ["accept", "uncertain"]) {
  test(`the verdict ${verdict} leaves the result unchanged`, CHECKED, async ($, on) => {
    const { logs, runs } = committing(on, COMMITTED, SHOWN, ok(JSON.stringify({ verdict, p: 0.5 })));

    expect(await $.tool.call(COMMIT)).toBe(COMMITTED);
    expect(runs).toHaveLength(2);
    expect(logs).toEqual([]);
  });
}

test("a refused commit is not checked", CHECKED, async ($, on) => {
  const { runs } = committing(on, { deny: "no" }, SHOWN, REJECTED);

  expect(await $.tool.call(COMMIT)).toEqual({ deny: "no" });
  expect(runs).toEqual([]);
});

test("another command is not checked", CHECKED, async ($, on) => {
  const { logs, runs } = committing(on, COMMITTED, SHOWN, REJECTED);

  expect(await $.tool.call({ tool: "Bash", command: "ls" })).toBe(COMMITTED);
  expect(runs).toEqual([]);
  expect(logs).toEqual([]);
});

test("a commit without a diff costs no decision", CHECKED, async ($, on) => {
  const { logs, runs } = committing(on, COMMITTED, ok("Merge a branch\n\u0000\n"), REJECTED);

  expect(await $.tool.call(COMMIT)).toBe(COMMITTED);
  expect(runs).toHaveLength(1);
  expect(logs).toEqual([]);
});

for (const { name, git, gate, reason } of FAILURES) {
  test(`the commit check fails open and leaks nothing when ${name}`, CHECKED, async ($, on) => {
    const { logs } = committing(on, COMMITTED, git, gate);

    expect(await $.tool.call(COMMIT)).toBe(COMMITTED);
    expect(logs).toEqual([`debug: commit check skipped: ${reason}`]);
    expect(logs.join("\n")).not.toContain(MARKER);
  });
}

test("the commit check fails open when the result cannot be read", CHECKED, async ($, on) => {
  const unreadable = {
    result: {
      get stdout(): string {
        throw new Error(MARKER);
      },
    },
  };
  const { logs, runs } = committing(on, unreadable, SHOWN, REJECTED);

  expect(await $.tool.call(COMMIT)).toBe(unreadable);
  expect(runs).toEqual([]);
  expect(logs).toEqual(["debug: commit check skipped: the result of the command could not be read"]);
});

const OLD_BINARY = [
  { name: "a 0.2.0 binary is too old when the commit check is on", options: CHECKED, expected: [`the binary is 0.2.0, the plugin needs 0.3.0 or newer. ${INSTALL}`] },
  { name: "a 0.2.0 binary is new enough without the commit check", options: {}, expected: [] },
];

for (const { name, options, expected } of OLD_BINARY) {
  test(name, options, async ($, on) => {
    const toasts: Array<string> = [];

    startable(on, "0.2.0");
    on("ui.toast", (_$, e) => {
      toasts.push(e.text);

      return { value: undefined };
    });

    await $.session.start({ cwd: "/proj", surface: "terminal", isInteractive: true });

    expect(toasts).toEqual(expected);
  });
}
