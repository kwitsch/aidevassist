import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { afterAll, beforeAll, expect, test } from "vitest";

import type { Truth } from "./case.ts";
import { dumpOf } from "./dump.ts";
import { fromExplore, fromReport, merge, resolvePath } from "./extract.ts";
import { NOTHING } from "./found.ts";
import type { Exploration } from "./found.ts";
import { readCases, rescored } from "./main.ts";
import { compare, guards, minstd, summary } from "./report.ts";
import type { Row } from "./row.ts";
import { score } from "./score.ts";
import { NO_USAGE } from "./usage.ts";

const truth: Truth = {
  tracked: ["a/main.go", "b/main.go", "a/run.go", "a/run_test.go", "docs/x.md", ".github/pr.yml"],
  core: ["a/run.go", "b/main.go"],
  companion: ["a/run_test.go"],
  targets: [{ path: "a/run.go", symbol: "Run", start: 10, end: 20 }, { path: "b/main.go", symbol: "main", start: 1, end: 5 }],
};

const exploration = (part: Partial<Exploration["found"]>): Exploration => ({ found: { ...NOTHING, ...part }, usage: NO_USAGE, ms: 0 });

const row = (caseId: string, total: number, run = 1): Row => ({
  arm: "x",
  caseId,
  split: "train",
  run,
  usage: NO_USAGE,
  ms: 1000,
  files: [],
  score: { coreRecall: 1, recall: 1, precision: 1, targetRecall: 1, targetRange: 1, files: 1, outputTokens: 1, total },
});

test("an exploration that finds everything and nothing else scores 1", () => {
  const all = exploration({ files: ["a/run.go", "b/main.go"], locations: [{ path: "a/run.go", start: 12, end: 12 }, { path: "b/main.go", start: 5, end: 9 }] });

  expect(score(truth, all)).toMatchObject({ total: 1, coreRecall: 1, precision: 1, targetRecall: 1, recall: 2 / 3 });
});

test("an empty or failed exploration scores 0, also when the change has no known declaration", () => {
  expect(score(truth, exploration({})).total).toBe(0);
  expect(score({ ...truth, targets: [] }, exploration({})).total).toBe(0);
});

test("a found test or document costs no precision when it was changed and earns no core recall", () => {
  expect(score(truth, exploration({ files: ["a/run_test.go"] }))).toMatchObject({ precision: 1, coreRecall: 0, total: 0 });
});

test("a missed file costs more than a spare one", () => {
  const spare = score(truth, exploration({ files: ["a/run.go", "b/main.go", "docs/x.md"] })).total;
  const missed = score(truth, exploration({ files: ["a/run.go"] })).total;

  expect(spare).toBeGreaterThan(missed);
});

test("a declaration counts when it is pointed at or named in a file that was found", () => {
  const named = (text: string, files = ["a/run.go"]): number => score(truth, exploration({ files, text })).targetRecall;

  expect(named("a/run.go: Run starts it")).toBe(0.5);
  expect(named("a/run.go: Runner starts it")).toBe(0);
  expect(named("Run starts it", ["docs/x.md"])).toBe(0);
  expect(score(truth, exploration({ files: ["a/run.go"], locations: [{ path: "a/run.go", start: 21, end: 30 }] })).targetRecall).toBe(0);
});

const answerOf = (lenses: Array<object>, plan: Array<object> = []): string => JSON.stringify({ plan: { lenses: plan }, lenses });

test("in an answer of explore a name counts only in the evidence of its own file", () => {
  const elsewhere = answerOf([{ evidence: [{ path: "a/run.go", line: 1, symbol: "Other" }, { path: "b/main.go", line: 40, symbol: "Run" }] }], [{ kind: "symbol", query: "Run" }]);
  const own = answerOf([{ evidence: [{ path: "a/run.go", line: 1, symbol: "(*T).Run" }] }]);

  expect(score(truth, exploration(fromExplore(elsewhere)))).toMatchObject({ targetRecall: 0, targetRange: 0 });
  expect(score(truth, exploration(fromExplore(own)))).toMatchObject({ targetRecall: 0.5, targetRange: 0 });
});

test("the declarations an outline only names count for its file, without a range", () => {
  const answer = answerOf([{ kind: "outline", evidence: [{ path: "a/run.go", line: 1, endLine: 3, symbol: "A" }], more: "Run:10 B:30" }, { evidence: [{ path: "b/main.go", line: 2, endLine: 4, symbol: "main" }] }]);

  expect(score(truth, exploration(fromExplore(answer)))).toMatchObject({ targetRecall: 1, targetRange: 0.5 });
  expect(score(truth, exploration(fromExplore(answer.replace("Run:10", "Runner:10"))))).toMatchObject({ targetRecall: 0.5 });
});

test("a dump is scored again without a daemon", () => {
  const answer = answerOf([{ evidence: [{ path: "a/run.go", line: 12, symbol: "Run" }] }]);
  const dump = JSON.stringify({ truth: { core: truth.core, companion: truth.companion, targets: truth.targets }, answer });
  const cases = [{ id: "pr-7", split: "holdout" as const, base: "", change: "", task: "" }];

  expect(rescored("tool-pr-7-2.json", dump, cases)).toMatchObject({ arm: "tool", caseId: "pr-7", run: 2, split: "holdout", files: ["a/run.go"], score: { coreRecall: 0.5, targetRange: 0.5 } });
  expect(rescored("tool-pr-7-3.json", JSON.stringify({ truth, error: "timeout", answer: "" }), cases)).toMatchObject({ run: 3, error: "timeout", score: { total: 0 } });
  expect(() => rescored("tool-pr-8-1.json", dump, cases)).toThrow("pr-8");
});

test("paths of a report are matched exactly or by a suffix that only one file has", () => {
  expect(resolvePath(truth.tracked, "run.go")).toBe("a/run.go");
  expect(resolvePath(truth.tracked, "main.go")).toBeUndefined();
  expect(resolvePath(truth.tracked, "./b/main.go")).toBe("b/main.go");
  expect(resolvePath(truth.tracked, "/tmp/repo/b/main.go")).toBe("b/main.go");
  expect(resolvePath(truth.tracked, "new.go")).toBeUndefined();
});

test("a report gives files and line ranges", () => {
  const { files, locations } = fromReport(truth.tracked, "See `a/run.go:12-14`, (b/main.go) and .github/pr.yml:3. Ignore v1.2 and e.g. this.");

  expect(files).toEqual(["a/run.go", "b/main.go", ".github/pr.yml"]);
  expect(locations).toEqual([{ path: "a/run.go", start: 12, end: 14 }, { path: ".github/pr.yml", start: 3, end: 3 }]);
});

test("the answer of explore gives files and lines; companions have no line", () => {
  const answer = JSON.stringify({ lenses: [{ evidence: [{ path: "a/run.go", line: 3, endLine: 9 }, { path: "a/run_test.go", line: 0 }] }, { evidence: [{ path: "a/run.go", line: 30 }] }] });

  expect(fromExplore(answer)).toMatchObject({ files: ["a/run.go", "a/run_test.go"], locations: [{ path: "a/run.go", start: 3, end: 9 }, { path: "a/run.go", start: 30, end: 30 }] });
});

test("compare pairs the cases and only calls a clear difference", () => {
  const before = ["a", "b", "c", "d", "e", "f"].map((id, index) => row(id, 0.4 + index / 20));
  const shifted = (by: (index: number) => number): Array<Row> => before.map((old, index) => row(old.caseId, old.score.total + by(index)));

  expect(compare(before, shifted((index) => 0.1 + index / 100)).verdict).toBe("better");
  expect(compare(before, shifted((index) => -0.1 - index / 100)).verdict).toBe("worse");
  expect(compare(before, shifted((index) => (index % 2 === 0 ? 0.1 : -0.1))).verdict).toBe("undecided");
  expect(compare(before, shifted((index) => 0.03 + index / 1000)).verdict).toBe("undecided");
  expect(() => compare(before, [row("z", 1)])).toThrow("share no case");
  expect(compare(before, shifted((index) => 0.03 + index / 1000), 0.02).verdict).toBe("better");
});

test("the summary shows the spread between runs, not between cases", () => {
  expect(summary([row("a", 0.2), row("b", 0.8), row("a", 0.4, 2), row("b", 0.6, 2)])).toContain("| x | 2 | 0 | 0.50 ± 0.00 |");
});

test("the bootstrap draws from MINSTD: the 10000th state after seed 1 is 399268537", () => {
  const next = minstd(1);
  const values = Array.from({ length: 10_000 }, () => next());

  expect(Math.round((values.at(-1) ?? 0) * 2_147_483_647)).toBe(399_268_537);
  expect(values.every((value) => value > 0 && value < 1)).toBe(true);
});

const measured = (caseId: string, coreRecall: number, recall: number, run = 1): Row => {
  const base = row(caseId, 1, run);

  return { ...base, score: { ...base.score, coreRecall, recall } };
};

test("the guards average over the cases both results share", () => {
  const before = [measured("a", 0.4, 0.2), measured("a", 0.6, 0.4, 2), measured("b", 1, 1)];
  const after = [measured("a", 1, 0.8), measured("c", 0, 0)];

  expect(guards(before, after)).toBe("core recall 0.500 to 1.000, all files recall 0.300 to 0.800");
});

const work = mkdtempSync(path.join(os.tmpdir(), "explore-training-cli-"));
const rescoredFile = path.join(work, "rescored.json");
const caseId = readCases()[0]?.id ?? "";
const printed = { byDefault: "", withMin: "", rescore: "" };

const cli = (...args: Array<string>): string => execFileSync(process.execPath, [fileURLToPath(new URL("main.ts", import.meta.url)), ...args], { encoding: "utf8" });

const written = (name: string, content: unknown): string => {
  const file = path.join(work, name);

  writeFileSync(file, JSON.stringify(content));

  return file;
};

beforeAll(() => {
  const rows = (total: number): Array<Row> => ["a", "b", "c"].map((id) => row(id, total));
  const before = written("before.json", rows(0.5));
  const after = written("after.json", [...rows(0.53), { ...row("a", 0), arm: "other" }]);
  const dumps = mkdtempSync(path.join(work, "dumps-"));

  for (const run of [2, 1]) {
    writeFileSync(path.join(dumps, `tool-${caseId}-${run}.json`), JSON.stringify({ truth, answer: "" }));
  }

  writeFileSync(path.join(dumps, "notes.txt"), "not a dump");

  printed.byDefault = cli("compare", before, after, "--arm", "x");
  printed.withMin = cli("compare", before, after, "--arm", "x", "--min", "0.02");
  printed.rescore = cli("rescore", dumps, "--out", rescoredFile);
}, 30_000);

afterAll(() => rmSync(work, { recursive: true, force: true }));

test("compare prints the verdict for the given smallest difference and arm, with the guards", () => {
  expect(printed.byDefault).toBe("undecided: +0.030 total (90 % interval 0.030 to 0.030); core recall 1.000 to 1.000, all files recall 1.000 to 1.000\n");
  expect(printed.withMin).toMatch(/^better: \+0\.030 total/);
});

test("rescore writes the rows of a dump directory in order and prints their summary", () => {
  expect(printed.rescore).toContain("| tool | 2 |");
  expect(JSON.parse(readFileSync(rescoredFile, "utf8"))).toMatchObject([{ arm: "tool", caseId, run: 1 }, { arm: "tool", caseId, run: 2 }]);
});

const answerWith = (file: string, symbol: string): string => JSON.stringify({ lenses: [{ evidence: [{ path: file, line: 1, symbol }] }] });

test("after a merge a name still counts only for its own file", () => {
  const found = merge(fromExplore(answerWith("a.go", "Stop")), fromExplore(answerWith("b.go", "Run")));
  const truth: Truth = { tracked: [], core: ["a.go"], companion: [], targets: [{ path: "a.go", symbol: "Run", start: 5, end: 9 }] };

  expect(found.names?.["a.go"]).not.toContain("Run");
  expect(found.evidence).toHaveLength(2);
  expect(score(truth, { found }).targetRecall).toBe(0);
});

test("prose and two-round dumps are scored again", () => {
  const cases = [{ id: "pr-7", split: "train" as const, base: "a", change: "b", task: "t" }];
  const truth: Truth = { tracked: ["a/run.go"], core: ["a/run.go"], companion: [], targets: [{ path: "a/run.go", symbol: "Run", start: 1, end: 3 }] };
  const prose = dumpOf(truth, { found: fromReport(truth.tracked, "See a/run.go:2 for Run."), usage: NO_USAGE });
  const two = dumpOf(truth, { found: merge(fromExplore(answerWith("b.go", "x")), fromExplore(answerWith("a/run.go", "Run"))), usage: NO_USAGE });

  for (const dump of [prose, two]) {
    expect(rescored("tool-pr-7-1.json", dump, cases)).toMatchObject({ score: { coreRecall: 1, targetRecall: 1 } });
  }
});

test("rows of the older scorer are not compared", () => {
  const row: Row = { arm: "tool", caseId: "pr-1", split: "train", run: 1, score: { coreRecall: 1, recall: 1, precision: 1, targetRecall: 1, targetRange: 1, files: 1, outputTokens: 1, total: 1 }, usage: NO_USAGE, ms: 0, files: [] };
  const old = Object.assign(structuredClone(row.score), { targetRange: undefined });

  expect(() => compare([{ ...row, score: old }], [row])).toThrow("targetRange");
});
