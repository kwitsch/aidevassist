import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { afterAll, beforeAll, expect, test } from "vitest";

import { ARMS } from "./arms.ts";
import type { Case, Truth } from "./case.ts";
import { pickRandom, wordLenses } from "./controls.ts";
import { dumpName, dumpOf, replayed } from "./dump.ts";
import { NOTHING } from "./found.ts";
import type { Lens } from "./found.ts";
import { frequentFiles, inTurn, readCases, runPlan } from "./main.ts";
import { baseUrl } from "./models.ts";
import { fillPrompt, parsePlan } from "./plan.ts";
import { planned } from "./planned.ts";
import { nextPlan, planOf } from "./replay-planner.ts";
import { declarations, isCompanion, oldRanges, readTruth } from "./truth.ts";
import { NO_USAGE } from "./usage.ts";
import { gitIn, markRun, replayStub, toml } from "./workspace.ts";

const tmp = mkdtempSync(path.join(os.tmpdir(), "explore-training-"));

afterAll(() => rmSync(tmp, { recursive: true, force: true }));

test("declarations carry their line ranges", () => {
  const source = "package a\n\nconst x = 1\n\nfunc (c *C) Run(a int) error {\n\treturn nil\n}\n\nvar list = []int{\n\t1,\n}\n";

  expect(declarations("a.go", source)).toEqual([
    { path: "a.go", symbol: "x", start: 3, end: 3 },
    { path: "a.go", symbol: "Run", start: 5, end: 7 },
    { path: "a.go", symbol: "list", start: 9, end: 11 },
  ]);

  expect(declarations("i.sh", "main() {\n  echo\n}\n")).toEqual([{ path: "i.sh", symbol: "main", start: 1, end: 3 }]);
});

test("a diff gives the changed lines of the old side", () => {
  expect(oldRanges("@@ -3 +3 @@ x\n-a\n@@ -10,2 +10,0 @@\n@@ -20,0 +19,4 @@\n")).toEqual([[3, 3], [10, 11], [20, 20]]);
});

test("tests, documents and manifests are companions", () => {
  expect(["a/b_test.go", "docs/x.md", "README.md", "install/test/i.bats", "go.mod", "src/x.test.ts"].filter((file) => !isCompanion(file))).toEqual([]);
  expect(["a/b.go", "install/install.sh", ".github/workflows/pr.yml", "a/latest.go"].filter((file) => isCompanion(file))).toEqual([]);
});

const truths: Array<Truth> = [];

beforeAll(() => {
  const git = gitIn(tmp);

  const commit = (files: Record<string, string>): string => {
    for (const [file, content] of Object.entries(files)) {
      writeFileSync(path.join(tmp, file), content);
    }

    git("add", ".");

    git("-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "c");

    return git("rev-parse", "HEAD").trim();
  };

  git("init", "-q");

  const base = commit({ "a.go": "func Keep() {\n\told()\n}\n\nfunc Edit() {\n\told()\n}\n", "a_test.go": "x\n" });
  const change = commit({ "a.go": "func Keep() {\n\told()\n}\n\nfunc Added() {\n}\n\nfunc Edit() {\n\tnewer()\n}\n", "a_test.go": "y\n", "b.go": "func New() {\n}\n" });

  truths.push(readTruth(git, { id: "t", split: "train", base, change, task: "" }));
});

test("the truth leaves out created files and declarations that only got a new neighbor", () => {
  expect(truths).toMatchObject([{ tracked: ["a.go", "a_test.go"], core: ["a.go"], companion: ["a_test.go"], targets: [{ symbol: "Edit" }] }]);
});

test("a plan becomes lenses; fences, unknown kinds, duplicates and the surplus are dropped", () => {
  const plan = "```json\n{\"lenses\":[{\"kind\":\"outline\",\"target\":\"a.go\"},{\"kind\":\"concept\",\"target\":\"x\"},{\"kind\":\"symbol\",\"target\":\"Run\",\"scope\":[\"a/**\"]},{\"kind\":\"symbol\",\"target\":\"Run\"},{\"kind\":\"text\",\"target\":\"y\"}]}\n```";

  expect(parsePlan(plan, 2)).toEqual([
    { id: "l1", kind: "outline", query: "structure of a.go", at: { path: "a.go", line: 1 } },
    { id: "l2", kind: "symbol", query: "Run", symbol: "Run", scope: ["a/**"] },
  ]);

  expect(() => parsePlan("no plan", 2)).toThrow("no usable lens");
  expect(() => parsePlan("{\"lenses\":[]}", 2)).toThrow("no usable lens");
});

test("a plan with a missing brace or a broken entry keeps its good lenses", () => {
  const cut = String.raw`{"lenses":[{"kind":"text","target":"a"},{"kind":"text","target":"s1\."},{"kind":"outline","target":"b.go"}]`;

  expect(parsePlan(cut, 9).map(({ query }) => query)).toEqual(["a", "structure of b.go"]);
});

test("a value in the prompt is inserted as it is and an unknown placeholder is an error", () => {
  expect(fillPrompt("{{A}} {{A}}", { A: "$& {{B}}" })).toBe("$& {{B}} $& {{B}}");
  expect(() => fillPrompt("{{X}}", {})).toThrow("{{X}}");
});

test("every run of a planner sends its own prompt", async () => {
  const prompts: Array<string> = [];
  const candidate = { template: "{{TASK}}", maxLenses: 1, files: "paths" as const, claude_p: { model: "m" }, external: { reasoningEffort: "low" }, budget: {}, config: {} };

  const daemon = { explore: async () => await Promise.resolve({ files: [], locations: [], text: "" }) };

  const arm = planned(async (_, prompt) => {
    prompts.push(prompt);

    return await Promise.resolve({ text: "{\"kind\":\"text\",\"target\":\"x\"}", usage: { claudeTokens: 0, costUsd: 0, externalTokens: 0 } });
  });

  for (const run of [1, 2]) {
    await arm({ task: { id: "c", split: "train", base: "", change: "", task: "t" }, truth: { tracked: [], core: [], companion: [], targets: [] }, cwd: "", daemon, candidate, frequent: [], run });
  }

  expect(new Set(prompts).size).toBe(2);
});

test("a follow-up round that fails leaves the result of the first round", async () => {
  const usage = { claudeTokens: 1, costUsd: 0, externalTokens: 0 };
  const candidate = { template: "{{TASK}}", followUp: "{{FOUND}}", maxLenses: 1, files: "paths" as const, claude_p: { model: "m" }, external: { reasoningEffort: "low" }, budget: {}, config: {} };
  const found = { files: ["a.go"], locations: [], text: "first" };

  const context = { task: { id: "c", split: "train" as const, base: "", change: "", task: "t" }, truth: { tracked: [], core: [], companion: [], targets: [] }, cwd: "", daemon: { explore: async () => await Promise.resolve(found) }, candidate, frequent: [], run: 1 };

  let calls = 0;

  const arm = planned(async () => {
    calls += 1;

    if (calls === 2) {
      throw new Error("the planner is gone");
    }

    return await Promise.resolve({ text: "{\"kind\":\"text\",\"target\":\"x\"}", usage });
  });

  expect(await arm(context)).toMatchObject({ found, usage });

  expect(calls).toBe(2);
});

test("the flags of a run are checked before anything starts", () => {
  const flags = { arm: "claude_p,tool", split: "holdout", runs: "3", jobs: "2" };

  expect(runPlan(flags)).toEqual({ arms: ["claude_p", "tool"], split: "holdout", runs: 3, jobs: 2 });

  expect(() => runPlan({ ...flags, arm: undefined })).toThrow("--arm is missing");
  expect(() => runPlan({ ...flags, arm: "claude_p,nope" })).toThrow("unknown arm nope");
  expect(() => runPlan({ ...flags, arm: "toString" })).toThrow("unknown arm toString");
  expect(() => runPlan({ ...flags, split: "trian" })).toThrow("--split");

  for (const count of ["0", "-1", "1.5", "x", ""]) {
    expect(() => runPlan({ ...flags, runs: count })).toThrow("--runs");
    expect(() => runPlan({ ...flags, jobs: count })).toThrow("--jobs");
  }
});

test("a dump keeps the plan of a run, and the arm replay lets the daemon plan again", async () => {
  const folder = mkdtempSync(path.join(tmp, "dump-"));
  const lenses: Array<Lens> = [{ id: "l1", kind: "outline", query: "structure of a.go", at: { path: "a.go", line: 1 } }];
  const truth: Truth = { tracked: ["a.go", "b.go"], core: ["a.go"], companion: [], targets: [] };
  const answer = JSON.stringify({ plan: { lenses }, lenses: [] });

  writeFileSync(path.join(folder, dumpName("tool", "c", 2)), dumpOf(truth, { found: { ...NOTHING, text: answer }, usage: NO_USAGE }));

  writeFileSync(path.join(folder, dumpName("claude_p", "d", 1)), dumpOf(truth, { found: { ...NOTHING, text: "{}" }, usage: NO_USAGE, lenses }));

  writeFileSync(path.join(folder, dumpName("tool", "e", 1)), dumpOf(truth, { found: NOTHING, usage: NO_USAGE, error: "failed" }));

  expect(readFileSync(path.join(folder, dumpName("tool", "c", 2)), "utf8")).not.toContain("b.go");
  expect(replayed(folder, "c", 2)).toEqual(lenses);
  expect(replayed(folder, "d", 1)).toEqual(lenses);
  expect(() => replayed(folder, "c", 1)).toThrow("no dump of c run 1");
  expect(() => replayed(folder, "e", 1)).toThrow("holds no plan");

  const asked: Array<Array<Lens>> = [];

  const daemon = {
    explore: async (_cwd: string, _task: string, given: Array<Lens>) => {
      asked.push(given);

      return await Promise.resolve(NOTHING);
    },
  };

  const candidate = { template: "", maxLenses: 12, files: "paths" as const, claude_p: { model: "m" }, external: { reasoningEffort: "low" }, budget: {}, config: {} };
  const context = { task: { id: "c", split: "train" as const, base: "", change: "", task: "t" }, truth, cwd: "", daemon, frequent: [], run: 2 };

  await ARMS["replay"]?.({ ...context, candidate: { ...candidate, replay: folder } });

  expect(asked).toEqual([[]]);

  await expect(ARMS["replay"]?.({ ...context, candidate })).rejects.toThrow("needs `replay`");
});

test("a stored plan is given to the daemon as the answer of its planner, run by run", () => {
  const folder = mkdtempSync(path.join(tmp, "replay-"));
  const state = path.join(folder, "state");
  const truth: Truth = { tracked: [], core: ["a.go"], companion: [], targets: [] };
  const cases: Array<Case> = [{ id: "pr-1", split: "train", base: "", change: "", task: "Fix the retry" }, { id: "pr-2", split: "train", base: "", change: "", task: "Fix the retry of the client" }];

  const plans: Array<Array<Lens>> = [
    [{ id: "l1", kind: "outline", query: "structure of a.go", at: { path: "a.go", line: 1 } }, { id: "l2", kind: "symbol", query: "Run", symbol: "Run", scope: ["a/**"] }],
    [{ id: "l1", kind: "text", query: "retry_ms" }],
  ];

  for (const [index, lenses] of plans.entries()) {
    writeFileSync(path.join(folder, dumpName("tool", "pr-2", index + 1)), dumpOf(truth, { found: { ...NOTHING, text: JSON.stringify({ plan: { lenses }, lenses: [] }) }, usage: NO_USAGE }));
  }

  expect(planOf(plans[0] ?? [])).toEqual({ lenses: [{ kind: "outline", target: "a.go" }, { kind: "symbol", target: "Run", scope: ["a/**"] }] });

  const prompt = "Task:\nFix the retry of the client\n\nThe repository";

  expect(() => nextPlan(prompt, cases, folder, state)).toThrow("no run of pr-2 is marked");

  markRun(state, "pr-2", 2);

  expect(nextPlan(prompt, cases, folder, state)).toEqual({ lenses: [{ kind: "text", target: "retry_ms" }] });
  expect(nextPlan(prompt, cases, folder, state)).toEqual({ lenses: [{ kind: "text", target: "retry_ms" }] });

  markRun(state, "pr-2", 1);

  expect(nextPlan(prompt, cases, folder, state)).toEqual(planOf(plans[0] ?? []));

  markRun(state, "pr-2", 3);

  expect(() => nextPlan(prompt, cases, folder, state)).toThrow("no dump of pr-2 run 3");
  expect(() => nextPlan("Task:\nsomething else", cases, folder, state)).toThrow("no case");
});

test("a replay puts the stored planner in the place of claude", () => {
  expect(replayStub("/usr/bin/node", "/x/replay-planner.ts")).toBe("#!/bin/sh\nexec '/usr/bin/node' '/x/replay-planner.ts'\n");
});

test("settings of the candidate go into the daemon configuration", () => {
  expect(toml({ "explore.evidence_per_lens": 16 }, "http://h/v1")).toBe("explore.evidence_per_lens = 16\ndecide.url = \"http://h\"\n");
  expect(toml({}, undefined, "http://e/v1")).toBe("decide.backend = \"claude_p\"\nembed.url = \"http://e/v1\"\n");
});

test("the controls are deterministic", () => {
  const files = Array.from({ length: 50 }, (_, index) => `f${index}`);

  expect(pickRandom(files, 5, "a")).toEqual(pickRandom(files, 5, "a"));
  expect(pickRandom(files, 5, "a")).not.toEqual(pickRandom(files, 5, "b"));
  expect(wordLenses("The retry of requests must wait", 2).map(({ query }) => query)).toEqual(["requests", "retry"]);
});

const entry = (id: string, split: Case["split"], core: Array<string>): [Case, Truth] => [{ id, split, base: "", change: "", task: "" }, { tracked: [], core, companion: [], targets: [] }];

test("frequent files leave out the case itself and the holdout", () => {
  const truths = new Map([entry("1", "train", ["a", "b"]), entry("2", "train", ["b"]), entry("3", "holdout", ["c"])]);

  expect(frequentFiles([...truths.keys()][1], truths)).toEqual(["a", "b"]);
});

test("the base URL works with and without /v1", () => {
  expect(["http://h", "http://h/", "http://h/v1", "http://h/v1/"].map((url) => baseUrl(url))).toEqual(Array.from({ length: 4 }, () => "http://h"));
});

const read = (file: string): string => readFileSync(fileURLToPath(new URL(`../${file}`, import.meta.url)), "utf8");
const tracked = execFileSync("git", ["ls-files", ":/"], { cwd: fileURLToPath(new URL(".", import.meta.url)), encoding: "utf8" }).split("\n").filter((file) => file.includes("/"));

test("no task names a file, so the answer is not in the question", () => {
  const names = tracked.map((file) => path.basename(file)).filter((name) => name.includes("."));

  for (const { id, task } of readCases()) {
    expect({ id, named: names.filter((name) => task.includes(name)) }).toEqual({ id, named: [] });
  }
});

test("the planner prompt knows nothing about the repository it is trained on", () => {
  const prompt = read("../../services/aidevassist/internal/plan/planner.md");
  const folders = new Set(tracked.flatMap((file) => path.dirname(file).split("/")).filter((name) => name.length > 5));

  expect([...folders].filter((name) => new RegExp(`\\b${name.replaceAll(".", String.raw`\.`)}/`).test(prompt))).toEqual([]);
});

test("both splits hold cases and every id is unique", () => {
  const cases = readCases();

  expect(new Set(cases.map(({ id }) => id)).size).toBe(cases.length);
  expect(cases.filter(({ split }) => split === "train").length).toBeGreaterThanOrEqual(8);
  expect(cases.filter(({ split }) => split === "holdout").length).toBeGreaterThanOrEqual(5);
});

test("a replay does not pick between the dumps of two arms", () => {
  const folder = mkdtempSync(path.join(tmp, "two-arms-"));

  for (const arm of ["claude_p", "tool"]) {
    writeFileSync(path.join(folder, dumpName(arm, "c", 1)), "{}");
  }

  expect(() => replayed(folder, "c", 1)).toThrow("claude_p-c-1.json, tool-c-1.json");
});

test("jobs with the same key run one after the other", async () => {
  const log: Array<string> = [];

  const jobs = inTurn(["a1", "b1", "a2"], (item) => item.charAt(0), async (item) => {
    log.push(`start ${item}`);

    await Promise.resolve();

    log.push(`end ${item}`);
  });

  await Promise.all(jobs.map(async (job) => await job()));

  expect(jobs).toHaveLength(2);
  expect(log.indexOf("end a1")).toBeLessThan(log.indexOf("start a2"));
});
