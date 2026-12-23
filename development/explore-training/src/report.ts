import type { Row } from "./types.ts";

export const mean = (values: ReadonlyArray<number>): number => (values.length === 0 ? 0 : values.reduce((sum, value) => sum + value, 0) / values.length);

const deviation = (values: ReadonlyArray<number>): number => {
  if (values.length < 2) {
    return 0;
  }

  const average = mean(values);

  return Math.sqrt(values.reduce((sum, value) => sum + (value - average) ** 2, 0) / (values.length - 1));
};

const groups = <T>(items: ReadonlyArray<T>, key: (item: T) => string): Map<string, Array<T>> => {
  const map = new Map<string, Array<T>>();

  for (const item of items) {
    map.set(key(item), [...(map.get(key(item)) ?? []), item]);
  }

  return map;
};

/** The total of every run over all its cases, so that runs can be compared with each other. */
export const runTotals = (rows: ReadonlyArray<Row>): Array<number> => [...groups(rows, (row) => String(row.run)).values()].map((run) => mean(run.map((row) => row.score.total)));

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
  const head = "| arm | runs | failed | total | core recall | precision | targets | all files recall | files | output tokens | Claude tokens | USD | external tokens | seconds |";

  return [head, head.replaceAll(/[^|]+/g, " --- "), ...[...groups(rows, (row) => row.arm)].map((entry) => line(entry))].join("\n");
};

export interface Comparison {
  difference: number;
  /** Bounds of the 90 % interval of the mean difference over the cases. */
  low: number;
  high: number;
  verdict: "better" | "worse" | "undecided";
}

const RESAMPLES = 5000;

/** The smallest difference that counts. Runs of the same candidate differ by up to 0.04 from each other. */
export const MIN_DIFFERENCE = 0.05;

const verdictOf = (difference: number, low: number, high: number) => {
  if (Math.abs(difference) < MIN_DIFFERENCE || (low <= 0 && high >= 0)) {
    return "undecided";
  }

  return difference > 0 ? "better" : "worse";
};

/** Compares two sets of rows case by case with a paired bootstrap over the cases (fixed seed). */
export const compare = (before: ReadonlyArray<Row>, after: ReadonlyArray<Row>): Comparison => {
  const perCase = (rows: ReadonlyArray<Row>): Map<string, number> => new Map([...groups(rows, (row) => row.caseId)].map(([id, all]) => [id, mean(all.map((row) => row.score.total))]));
  const old = perCase(before);

  const differences = [...perCase(after)].flatMap(([id, total]) => {
    const base = old.get(id);

    return base === undefined ? [] : [total - base];
  });

  if (differences.length === 0) {
    throw new Error("the two results share no case");
  }

  let state = 1;

  const next = (): number => {
    state = Math.imul(state, 48_271) % 2_147_483_647;

    state = state <= 0 ? state + 2_147_483_646 : state;

    return state / 2_147_483_647;
  };

  const means = Array.from({ length: RESAMPLES }, () => mean(differences.map(() => differences[Math.floor(next() * differences.length)] ?? 0))).toSorted((a, b) => a - b);
  const low = means[Math.floor(RESAMPLES * 0.05)] ?? 0;
  const high = means[Math.floor(RESAMPLES * 0.95)] ?? 0;

  return { difference: mean(differences), low, high, verdict: verdictOf(mean(differences), low, high) };
};
