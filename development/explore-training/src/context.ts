import type { Case, Truth } from "./case.ts";
import type { Exploration } from "./found.ts";
import type { Daemon } from "./workspace.ts";

/** What training changes: the planner prompt, the models' effort, the budget of the call and daemon settings. */
export interface Candidate {
  template: string;
  /** Prompt of a second round that sees what the first one found; without it there is one round. */
  followUp?: string;
  maxLenses: number;
  /** What the planner sees of the repository: file names, or a line per file with its declarations. */
  files: "paths" | "described";
  claude_p: { model: string; effort?: string };
  external: { reasoningEffort: string };
  budget: { tokensPerLens?: number; timeoutMs?: number };
  /** Daemon settings by their dotted key, for example explore.evidence_per_lens. */
  config: Record<string, string | number | boolean>;
  /** Folder of dumps (`--dump`): the daemon of the arm `replay` plans with their plans in place of claude, to compare two binaries on equal plans. */
  replay?: string;
}

export interface Context {
  task: Case;
  truth: Truth;
  cwd: string;
  daemon: Pick<Daemon, "explore"> & Partial<Pick<Daemon, "markRun">>;
  candidate: Candidate;
  /** Changed source files of the other training cases, most often changed first. */
  frequent: Array<string>;
  run: number;
}

export type Result = Omit<Exploration, "ms">;

export type Arm = (context: Context) => Promise<Result>;
