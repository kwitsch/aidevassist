import type { Arm, Context, Result } from "./context.ts";
import { merge } from "./extract.ts";
import { NOTHING } from "./found.ts";
import type { Found, Lens } from "./found.ts";
import { describe } from "./map.ts";
import type { Answer } from "./models.ts";
import { fillPrompt, parsePlan } from "./plan.ts";
import { addUsage, NO_USAGE } from "./usage.ts";

/** Asks the daemon with given lenses. */
export const explore = async ({ daemon, cwd, task, candidate }: Context, lenses: Array<Lens>, usage = NO_USAGE) => ({
  found: await daemon.explore(cwd, task.task, lenses, candidate.budget),
  usage,
  lenses,
});

/**
 * A planner with explore behind it, in one or two rounds. Gateways answer an equal prompt from a
 * cache, so every run marks its prompt; otherwise repeated runs would only look stable. A second
 * round that fails or gives no usable plan leaves the result of the first.
 */
export const planned = (ask: (context: Context, prompt: string) => Promise<Answer>) => {
  const arm: Arm = async (context) => {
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

    let { usage } = result;

    try {
      const second = await plan(candidate.followUp, { FOUND: outlineOf(result.found) });

      usage = addUsage(usage, second.usage);

      const more = await explore(context, parsePlan(second.text, candidate.maxLenses));

      return { found: merge(result.found, more.found), usage, lenses: [...result.lenses ?? [], ...more.lenses ?? []] };
    } catch {
      return { ...result, usage };
    }
  };

  return arm;
};

/** What a round found, one line per file with the names and lines of its evidence. */
export const outlineOf = ({ files, evidence = [] }: Found) =>
  files.map((file) => {
    const places = evidence.filter((item) => item.path === file && item.line > 0).map(({ line, symbol }) => (symbol === undefined ? String(line) : `${symbol}:${line}`));

    return places.length === 0 ? file : `${file} | ${[...new Set(places)].slice(0, 20).join(" ")}`;
  }).join("\n");
