import { fromReport } from "./extract.ts";
import { askClaude } from "./models.ts";
import type { Answer } from "./models.ts";
import type { Case, Exploration, Truth, Usage } from "./types.ts";

const MODEL = "haiku";
const MAX_LENSES = 4;
const TIMEOUT_MS = 300_000;

const NO_NARRATION = "No narrative text between tool calls — call tools silently and speak only in your final message (the report or structured output). Write that final message in English, whatever the language of the task or its inputs; commit messages are not covered.";

const SCOUT_SCHEMA = {
  type: "object",
  required: ["subsystems"],
  properties: {
    subsystems: {
      type: "array",
      items: { type: "object", required: ["name", "focus"], properties: { name: { type: "string" }, focus: { type: "string" } } },
    },
  },
};

const EXPLORE_SCHEMA = { type: "object", required: ["report"], properties: { report: { type: "string" } } };

interface Subsystem {
  name: string;
  focus: string;
}

const scoutPrompt = (task: string): string =>
  `${NO_NARRATION}\n\nYou are a read-only scout (never edit anything). Task to be designed:\n${task}\n
Survey the repository just enough to answer:
1. subsystems — the 1-${MAX_LENSES} lenses an explorer should each dig into
   (name: a short lens name of a few words, used as the job label and section
   header; focus: one line on what to find there). For a single-subsystem
   task, return exactly one subsystem covering the whole task.
Do not design anything. Structured output only.`;

const explorerPrompt = (task: string, lens: Subsystem): string =>
  `${NO_NARRATION}\n\nYou are a read-only codebase explorer (never edit anything). Task being
designed:\n${task}\n\n
Your lens: ${lens.name} — ${lens.focus}
Report for the designer: relevant files (exact paths), existing patterns and
conventions to follow, the real flow end to end, key signatures/interfaces the
design must match, recent related commits, constraints and pitfalls you can
see in the code. Dense and exact — file paths and symbol names, not prose
generalities. Structured output only.`;

const add = (a: Usage, b: Usage): Usage => ({
  claudeTokens: a.claudeTokens + b.claudeTokens,
  costUsd: a.costUsd + b.costUsd,
  externalTokens: a.externalTokens + b.externalTokens,
});

const explorer = async (cwd: string, prompt: string, schema: object): Promise<Answer> => await askClaude({ cwd, prompt, schema, model: MODEL, agent: "Explore", timeoutMs: TIMEOUT_MS });

/**
 * The part of the taskflow design workflow that explore is meant to replace: a scout picks 1 to 4
 * lenses from the task, one read-only explorer per lens writes a report, and the reports go to the
 * designer as one file. Prompts, schemas and model are those of taskflow 4.0.3
 * (build-task-design.workflow.js, path without graphmind). The scribe and size stages are left
 * out: they add nothing to what is found.
 */
export const reference = async (task: Case, truth: Truth, cwd: string): Promise<Omit<Exploration, "ms">> => {
  const scout = await explorer(cwd, scoutPrompt(task.task), SCOUT_SCHEMA);

  // oxlint-disable-next-line typescript/no-unsafe-type-assertion -- the CLI enforces the schema
  const { subsystems } = JSON.parse(scout.text) as { subsystems: Array<Subsystem> };
  const lenses = subsystems.length === 0 ? [{ name: "whole task", focus: task.task }] : subsystems.slice(0, MAX_LENSES);

  const settled = await Promise.allSettled(lenses.map(async (lens) => await explorer(cwd, explorerPrompt(task.task, lens), EXPLORE_SCHEMA)));

  const blocks: Array<string> = [];
  let { usage } = scout;

  for (const [index, result] of settled.entries()) {
    if (result.status === "rejected") {
      continue;
    }

    usage = add(usage, result.value.usage);

    // oxlint-disable-next-line typescript/no-unsafe-type-assertion -- the CLI enforces the schema
    const { report } = JSON.parse(result.value.text) as { report: string };

    blocks.push(`## Lens: ${lenses[index]?.name ?? ""}\n${report}`);
  }

  if (blocks.length === 0) {
    throw new Error("all explorers failed");
  }

  return { found: fromReport(truth.tracked, `# Exploration reports\n\n${blocks.join("\n\n")}`), usage };
};
