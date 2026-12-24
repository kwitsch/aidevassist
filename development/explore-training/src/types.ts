export type Split = "train" | "holdout";

/** One task of the scenario: `base` is the commit before the change, `change` the commit that solved the task. */
export interface Case {
  id: string;
  split: Split;
  base: string;
  change: string;
  task: string;
}

/** A declaration the change touched, with its line range at the base commit. */
export interface Target {
  path: string;
  symbol: string;
  start: number;
  end: number;
}

/** What the change touched among the files that existed at the base commit. */
export interface Truth {
  /** Every tracked file at the base commit. */
  tracked: Array<string>;
  /** Changed source files: no tests, documents or manifests. */
  core: Array<string>;
  /** Changed tests, documents and manifests. */
  companion: Array<string>;
  targets: Array<Target>;
}

export interface Location {
  path: string;
  start: number;
  end: number;
}

export interface Evidence {
  path: string;
  line: number;
  endLine?: number;
  symbol?: string;
}

/** What an exploration gives to the designer, reduced to what can be scored. */
export interface Found {
  files: Array<string>;
  locations: Array<Location>;
  /** The places as explore returned them. */
  evidence?: Array<Evidence>;
  /** The full text the caller reads. */
  text: string;
  /** Per file the names the answer gives for it. Without it a name counts anywhere in `text`, as in a prose report. */
  names?: Record<string, string>;
  /** True for a prose report. */
  prose?: boolean;
  /** The answers of explore one by one, when a planner asked in more than one round. */
  answers?: Array<string>;
}

export interface Usage {
  claudeTokens: number;
  costUsd: number;
  externalTokens: number;
}

export interface Lens {
  id: string;
  kind: string;
  query: string;
  symbol?: string;
  at?: { path: string; line: number };
  scope?: Array<string>;
}

/** The result of one arm on one case. `error` marks a run that gave no exploration; it scores zero. */
export interface Exploration {
  found: Found;
  usage: Usage;
  ms: number;
  lenses?: Array<Lens>;
  error?: string;
}

export interface Score {
  /** Share of the changed source files that were found. */
  coreRecall: number;
  /** Share of all changed files that were found. */
  recall: number;
  /** Share of the found files that were changed. */
  precision: number;
  /** Share of the changed declarations that were named or pointed at. */
  targetRecall: number;
  /** Share of the changed declarations that a line range points at: the stricter part of `targetRecall`. */
  targetRange: number;
  files: number;
  outputTokens: number;
  /** The number to train on, see `score`. */
  total: number;
}

export interface Row {
  arm: string;
  caseId: string;
  split: Split;
  run: number;
  score: Score;
  usage: Usage;
  ms: number;
  files: Array<string>;
  lenses?: Array<Lens>;
  error?: string;
}

export const NO_USAGE: Usage = { claudeTokens: 0, costUsd: 0, externalTokens: 0 };
export const NOTHING: Found = { files: [], locations: [], text: "" };

/** The sum of two usages. */
export const addUsage = (a: Usage, b: Usage): Usage => ({
  claudeTokens: a.claudeTokens + b.claudeTokens,
  costUsd: a.costUsd + b.costUsd,
  externalTokens: a.externalTokens + b.externalTokens,
});
