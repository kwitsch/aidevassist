import type { Arm } from "./context.ts";
import { pickRandom, wordLenses } from "./controls.ts";
import { askClaude, askExternal } from "./models.ts";
import { explore, planned } from "./planned.ts";
import { reference } from "./reference.ts";
import { NO_USAGE } from "./usage.ts";

const PLAN_TIMEOUT_MS = 180_000;
const CONTROL_FILES = 12;

const outline = (path: string, index: number) => ({ id: `l${index + 1}`, kind: "outline", query: `structure of ${path}`, at: { path, line: 1 } });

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
