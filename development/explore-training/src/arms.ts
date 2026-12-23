import { askClaude, askExternal } from "./models.ts";
import type { Answer } from "./models.ts";
import { fillPrompt, parsePlan } from "./plan.ts";
import { reference } from "./reference.ts";
import { NO_USAGE, NOTHING } from "./types.ts";
import type { Case, Exploration, Lens, Truth } from "./types.ts";
import type { Daemon } from "./workspace.ts";

/** What training changes: the planner prompt, the models' effort, the budget of the call and daemon settings. */
export interface Candidate {
  template: string;
  maxLenses: number;
  claude_p: { model: string; effort?: string };
  external: { reasoningEffort: string };
  budget: { tokensPerLens?: number; timeoutMs?: number };
  /** Daemon settings by their dotted key, for example explore.evidence_per_lens. */
  config: Record<string, string | number | boolean>;
}

export interface Context {
  task: Case;
  truth: Truth;
  cwd: string;
  daemon: Pick<Daemon, "explore">;
  candidate: Candidate;
  /** Changed source files of the other training cases, most often changed first. */
  frequent: Array<string>;
  run: number;
}

type Result = Omit<Exploration, "ms">;

type Arm = (context: Context) => Promise<Result>;

const PLAN_TIMEOUT_MS = 180_000;
const CONTROL_FILES = 12;
const STOP_WORDS = new Set(["the", "and", "with", "that", "this", "from", "they", "them", "must", "should", "when", "where", "which", "without", "instead", "every", "only", "even", "into", "have", "does", "not", "for", "are", "its", "our", "but", "add", "one", "also", "same", "stay", "need", "next", "time", "make"]);

const outline = (path: string, index: number): Lens => ({ id: `l${index + 1}`, kind: "outline", query: `structure of ${path}`, at: { path, line: 1 } });

const explore = async ({ daemon, cwd, task, candidate }: Context, lenses: Array<Lens>, usage = NO_USAGE): Promise<Result> => ({
  found: await daemon.explore(cwd, task.task, lenses, candidate.budget),
  usage,
  lenses,
});

/** A planner with explore behind it. Gateways answer an equal prompt from a cache, so every run marks its prompt; otherwise repeated runs would only look stable. */
export const planned = (ask: (context: Context, prompt: string) => Promise<Answer>): Arm => async (context) => {
  const { candidate, task, truth } = context;
  const plan = fillPrompt(candidate.template, { TASK: task.task, MAX_LENSES: String(candidate.maxLenses), FILES: truth.tracked.join("\n") });
  const prompt = `${plan}\n\n(run ${context.run})`;

  const answer = await ask(context, prompt);

  try {
    return await explore(context, parsePlan(answer.text, candidate.maxLenses), answer.usage);
  } catch (error) {
    return { found: NOTHING, usage: answer.usage, error: error instanceof Error ? error.message : String(error) };
  }
};

/** The words of the task as text searches: what a caller gets without any model. */
export const wordLenses = (task: string, maxLenses: number): Array<Lens> => {
  const words = [...task.matchAll(/[\w./*-]*\w/g)].flatMap(([word]) => (word.length > 3 && !STOP_WORDS.has(word.toLowerCase()) ? [word] : []));

  return [...new Set(words)]
    .toSorted((a, b) => b.length - a.length)
    .slice(0, maxLenses)
    .map((word, index) => ({ id: `l${index + 1}`, kind: "text", query: word }));
};

/** Picks files with a fixed seed, so that the control is the same in every run. */
export const pickRandom = (files: ReadonlyArray<string>, count: number, seed: string): Array<string> => {
  const weight = (text: string): number => [...`${seed}${text}`].reduce((hash, char) => Math.imul(hash ^ char.charCodeAt(0), 16_777_619) >>> 0, 2_166_136_261);

  return files.toSorted((a, b) => weight(a) - weight(b)).slice(0, count);
};

export const ARMS: Record<string, Arm> = {
  reference: async ({ task, truth, cwd }) => await reference(task, truth, cwd),
  claude_p: planned(async ({ cwd, candidate }, prompt) => await askClaude({ cwd, prompt, ...candidate.claude_p, timeoutMs: PLAN_TIMEOUT_MS })),
  external: planned(async ({ candidate }, prompt) => await askExternal({ prompt, ...candidate.external, timeoutMs: PLAN_TIMEOUT_MS })),
  oracle: async (context) => await explore(context, context.truth.core.slice(0, context.candidate.maxLenses).map((path, index) => outline(path, index))),
  words: async (context) => await explore(context, wordLenses(context.task.task, context.candidate.maxLenses)),
  frequent: async (context) => await explore(context, context.frequent.filter((path) => context.truth.tracked.includes(path)).slice(0, CONTROL_FILES).map((path, index) => outline(path, index))),
  random: async (context) => await explore(context, pickRandom(context.truth.tracked, CONTROL_FILES, `${context.task.id}/${context.run}`).map((path, index) => outline(path, index))),
};
