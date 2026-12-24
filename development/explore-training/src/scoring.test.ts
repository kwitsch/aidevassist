import { expect, test } from "vitest";

import { fromExplore, fromReport, resolvePath } from "./extract.ts";
import { compare, minstd, summary } from "./report.ts";
import { score } from "./score.ts";
import { NO_USAGE, NOTHING } from "./types.ts";
import type { Exploration, Row, Truth } from "./types.ts";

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
  score: { coreRecall: 1, recall: 1, precision: 1, targetRecall: 1, files: 1, outputTokens: 1, total },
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
