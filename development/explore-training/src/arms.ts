import { readdirSync, readFileSync } from "node:fs";
import path from "node:path";

import { merge } from "./extract.ts";
import { describe } from "./map.ts";
import { askClaude, askExternal } from "./models.ts";
import type { Answer } from "./models.ts";
import { fillPrompt, parsePlan } from "./plan.ts";
import { reference } from "./reference.ts";
import { NO_USAGE, NOTHING } from "./types.ts";
import type { Case, Exploration, Found, Lens, Truth, Usage } from "./types.ts";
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

const add = (a: Usage, b: Usage): Usage => ({
  claudeTokens: a.claudeTokens + b.claudeTokens,
  costUsd: a.costUsd + b.costUsd,
  externalTokens: a.externalTokens + b.externalTokens,
});

/**
 * A planner with explore behind it, in one or two rounds. Gateways answer an equal prompt from a
 * cache, so every run marks its prompt; otherwise repeated runs would only look stable. A second
 * round without a usable plan leaves the result of the first.
 */
export const planned = (ask: (context: Context, prompt: string) => Promise<Answer>): Arm => async (context) => {
  const { candidate, task, truth, cwd, run } = context;
  const files = candidate.files === "described" ? describe(cwd, truth.tracked) : truth.tracked.join("\n");
  const values = { TASK: task.task, MAX_LENSES: String(candidate.maxLenses), FILES: files };

  const plan = async (template: string, more: Record<string, string>) => await ask(context, `${fillPrompt(template, { ...values, ...more })}\n\n(run ${run})`);

  const first = await plan(candidate.template, {});

  let result: Result;

  try {
    result = await explore(context, parsePlan(first.text, candidate.maxLenses), first.usage);
  } catch (error) {
    return { found: NOTHING, usage: first.usage, error: error instanceof Error ? error.message : String(error) };
  }

  if (candidate.followUp === undefined) {
    return result;
  }

  const second = await plan(candidate.followUp, { FOUND: outlineOf(result.found) });

  const usage = add(result.usage, second.usage);

  try {
    const more = await explore(context, parsePlan(second.text, candidate.maxLenses));

    return { found: merge(result.found, more.found), usage, lenses: [...result.lenses ?? [], ...more.lenses ?? []] };
  } catch {
    return { ...result, usage };
  }
};

/** What a round found, one line per file with the names and lines of its evidence. */
export const outlineOf = ({ files, evidence = [] }: Found) =>
  files.map((file) => {
    const places = evidence.filter((item) => item.path === file && item.line > 0).map(({ line, symbol }) => (symbol === undefined ? String(line) : `${symbol}:${line}`));

    return places.length === 0 ? file : `${file} | ${[...new Set(places)].slice(0, 20).join(" ")}`;
  }).join("\n");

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

/** The file name of the dump of one run. */
export const dumpName = (arm: string, id: string, run: number): string => `${arm}-${id}-${run}.json`;

/**
 * What `--dump` keeps of one run: the solution without the file list, the plan and what is needed to
 * score the answer again. A prose report also keeps the places resolved in it, two rounds keep their
 * answers one by one.
 */
export interface Dump {
  truth: Pick<Truth, "core" | "companion" | "targets">;
  lenses?: Array<Lens>;
  error?: string;
  answer: string;
  answers?: Array<string>;
  report?: Pick<Found, "files" | "locations">;
}

export const dumpOf = ({ core, companion, targets }: Truth, { found, lenses, error }: Result): string => {
  const report = found.prose === true ? { files: found.files, locations: found.locations } : undefined;
  const dump: Dump = { truth: { core, companion, targets }, lenses, error, answer: found.text, answers: found.answers, report };

  return JSON.stringify(dump);
};

/** The lenses an earlier run planned for this case and run, read from its dump. */
export const replayed = (folder: string, id: string, run: number): Array<Lens> => {
  const files = readdirSync(folder).filter((name) => name.endsWith(`-${id}-${run}.json`));
  const [file] = files;

  if (file === undefined) {
    throw new Error(`no dump of ${id} run ${run} in ${folder}`);
  }

  if (files.length > 1) {
    throw new Error(`more than one dump of ${id} run ${run} in ${folder}: ${files.toSorted().join(", ")}`);
  }

  // oxlint-disable-next-line typescript/no-unsafe-type-assertion -- a dump this package wrote
  const dump = JSON.parse(readFileSync(path.join(folder, file), "utf8")) as Dump;
  const first = dump.report === undefined ? dump.answers?.[0] ?? dump.answer : "";
  // oxlint-disable-next-line typescript/no-unsafe-type-assertion -- the daemon's documented output
  const answer = (first === "" ? {} : JSON.parse(first)) as { plan?: { lenses: Array<Lens> } };
  const lenses = answer.plan?.lenses ?? dump.lenses;

  if (lenses === undefined || lenses.length === 0) {
    throw new Error(`the dump ${file} holds no plan`);
  }

  return lenses;
};

const tool: Arm = async ({ daemon, cwd, task }) => ({ found: await daemon.explore(cwd, task.task, [], {}), usage: NO_USAGE });

export const ARMS: Record<string, Arm> = {
  reference: async ({ task, truth, cwd }) => await reference(task, truth, cwd),
  claude_p: planned(async ({ cwd, candidate }, prompt) => await askClaude({ cwd, prompt, ...candidate.claude_p, timeoutMs: PLAN_TIMEOUT_MS })),
  external: planned(async ({ candidate }, prompt) => await askExternal({ prompt, ...candidate.external, timeoutMs: PLAN_TIMEOUT_MS })),
  tool,
  replay: async (context) => {
    if (context.candidate.replay === undefined) {
      throw new Error("the arm replay needs `replay` in the candidate: the folder of an earlier --dump");
    }

    context.daemon.markRun?.(context.task.id, context.run);

    return await tool(context);
  },
  oracle: async (context) => await explore(context, context.truth.core.slice(0, context.candidate.maxLenses).map((path, index) => outline(path, index))),
  words: async (context) => await explore(context, wordLenses(context.task.task, context.candidate.maxLenses)),
  frequent: async (context) => await explore(context, context.frequent.filter((path) => context.truth.tracked.includes(path)).slice(0, CONTROL_FILES).map((path, index) => outline(path, index))),
  random: async (context) => await explore(context, pickRandom(context.truth.tracked, CONTROL_FILES, `${context.task.id}/${context.run}`).map((path, index) => outline(path, index))),
};
