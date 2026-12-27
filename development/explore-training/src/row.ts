import type { Split } from "./case.ts";
import type { Lens } from "./found.ts";
import type { Usage } from "./usage.ts";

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
