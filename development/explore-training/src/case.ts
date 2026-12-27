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
