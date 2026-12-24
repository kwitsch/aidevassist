import type { Row } from "./types.ts";

export const mean = (values: ReadonlyArray<number>): number => (values.length === 0 ? 0 : values.reduce((sum, value) => sum + value, 0) / values.length);

const deviation = (values: ReadonlyArray<number>): number => {
  if (values.length < 2) {
    return 0;
  }

  const average = mean(values);

  return Math.sqrt(values.reduce((sum, value) => sum + (value - average) ** 2, 0) / (values.length - 1));
};

/** The total of every run over all its cases, so that runs can be compared with each other. */
export const runTotals = (rows: ReadonlyArray<Row>): Array<number> => [...Map.groupBy(rows, (row) => row.run).values()].map((run) => mean(run.map((row) => row.score.total)));

const fixed = (value: number, digits = 2): string => value.toFixed(digits);

const line = ([arm, all]: [string, Array<Row>]): string => {
  const average = (pick: (row: Row) => number): number => mean(all.map((row) => pick(row)));
  const totals = runTotals(all);

  const cells = [
    arm,
    String(totals.length),
    String(all.filter((row) => row.error !== undefined).length),
    `${fixed(mean(totals))}${totals.length > 1 ? ` ± ${fixed(deviation(totals))}` : ""}`,
    fixed(average((row) => row.score.coreRecall)),
    fixed(average((row) => row.score.precision)),
    fixed(average((row) => row.score.targetRecall)),
    fixed(average((row) => row.score.targetRange)),
    fixed(average((row) => row.score.recall)),
    fixed(average((row) => row.score.files), 1),
    fixed(average((row) => row.score.outputTokens), 0),
    fixed(average((row) => row.usage.claudeTokens), 0),
    fixed(average((row) => row.usage.costUsd), 3),
    fixed(average((row) => row.usage.externalTokens), 0),
    fixed(average((row) => row.ms / 1000), 1),
  ];

  return `| ${cells.join(" | ")} |`;
};

/** One Markdown table line per arm; `±` is the standard deviation of the run totals. */
export const summary = (rows: ReadonlyArray<Row>): string => {
  const head = "| arm | runs | failed | total | core recall | precision | targets | with range | all files recall | files | output tokens | Claude tokens | USD | external tokens | seconds |";

  return [head, head.replaceAll(/[^|]+/g, " --- "), ...[...Map.groupBy(rows, (row) => row.arm)].map((entry) => line(entry))].join("\n");
};

export interface Comparison {
  difference: number;
  /** Bounds of the 90 % interval of the mean difference over the cases. */
  low: number;
  high: number;
  verdict: "better" | "worse" | "undecided";
}

const RESAMPLES = 5000;

/** The smallest difference that counts between runs that planned on their own: they differ by up to 0.04 from each other. */
export const MIN_DIFFERENCE = 0.05;

const verdictOf = (difference: number, low: number, high: number, least: number) => {
  if (Math.abs(difference) < least || (low <= 0 && high >= 0)) {
    return "undecided";
  }

  return difference > 0 ? "better" : "worse";
};

/**
 * The generator MINSTD (multiplier 48271, modulus 2^31 - 1): the same values in (0, 1) for the same
 * seed. The product stays below 2^53, so it is exact in a double.
 */
export const minstd = (seed: number): () => number => {
  let state = seed;

  return () => {
    state = state * 48_271 % 2_147_483_647;

    return state / 2_147_483_647;
  };
};

/**
 * Compares two sets of rows case by case with a paired bootstrap over the cases (fixed seed).
 * `least` is the smallest difference that counts; replays of the same plans have no planner noise and can use less.
 */
export const compare = (before: ReadonlyArray<Row>, after: ReadonlyArray<Row>, least = MIN_DIFFERENCE): Comparison => {
  if ([...before, ...after].some((row) => (row.score.targetRange as number | undefined) === undefined)) {
    throw new Error("a result holds rows without targetRange: they were scored by an older rule and cannot be compared");
  }

  const perCase = (rows: ReadonlyArray<Row>): Map<string, number> => new Map([...Map.groupBy(rows, (row) => row.caseId)].map(([id, all]) => [id, mean(all.map((row) => row.score.total))]));
  const old = perCase(before);

  const differences = [...perCase(after)].flatMap(([id, total]) => {
    const base = old.get(id);

    return base === undefined ? [] : [total - base];
  });

  if (differences.length === 0) {
    throw new Error("the two results share no case");
  }

  const next = minstd(1);

  const means = Array.from({ length: RESAMPLES }, () => mean(differences.map(() => differences[Math.floor(next() * differences.length)] ?? 0))).toSorted((a, b) => a - b);
  const low = means[Math.floor(RESAMPLES * 0.05)] ?? 0;
  const high = means[Math.floor(RESAMPLES * 0.95)] ?? 0;

  const difference = mean(differences);

  return { difference, low, high, verdict: verdictOf(difference, low, high, least) };
};

/** The measures a gain in `total` must not pay for: found source files and found files of any kind. */
export const guards = (before: ReadonlyArray<Row>, after: ReadonlyArray<Row>): string => {
  const old = new Set(before.map((row) => row.caseId));
  const shared = new Set(after.flatMap(({ caseId }) => (old.has(caseId) ? [caseId] : [])));
  const of = (rows: ReadonlyArray<Row>, pick: (row: Row) => number): string => mean([...Map.groupBy(rows.filter((row) => shared.has(row.caseId)), (row) => row.caseId).values()].map((all) => mean(all.map((row) => pick(row))))).toFixed(3);
  const change = (name: string, pick: (row: Row) => number): string => `${name} ${of(before, pick)} to ${of(after, pick)}`;

  return `${change("core recall", (row) => row.score.coreRecall)}, ${change("all files recall", (row) => row.score.recall)}`;
};
