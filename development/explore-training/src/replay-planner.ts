#!/usr/bin/env node
import { existsSync, readFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

import type { Case } from "./case.ts";
import { replayed } from "./dump.ts";
import type { Lens } from "./found.ts";

/** The answer of a planner that chose these lenses, in the form the daemon reads. */
export const planOf = (lenses: ReadonlyArray<Lens>) => ({
  lenses: lenses.map(({ kind, query, symbol, at, scope }) => ({
    kind,
    target: kind === "outline" ? at?.path ?? query : symbol ?? query,
    ...(scope === undefined || kind === "outline" ? null : { scope }),
  })),
});

/**
 * The stored plan for a planner prompt: of the case whose task the prompt holds, and of the run of that
 * case that is being measured. The harness writes that run into the folder `state` before the call.
 */
export const nextPlan = (prompt: string, cases: ReadonlyArray<Case>, folder: string, state: string) => {
  const task = cases.filter((candidate) => prompt.includes(candidate.task)).toSorted((a, b) => b.task.length - a.task.length)[0];

  if (task === undefined) {
    throw new Error("the prompt holds the task of no case");
  }

  const marker = path.join(state, task.id);

  if (!existsSync(marker)) {
    throw new Error(`no run of ${task.id} is marked in ${state}`);
  }

  const run = Number(readFileSync(marker, "utf8"));

  return planOf(replayed(folder, task.id, run));
};

const main = () => {
  const folder = process.env["AIDEVASSIST_TRAIN_REPLAY"];
  const state = process.env["AIDEVASSIST_TRAIN_REPLAY_STATE"];

  if (folder === undefined || state === undefined) {
    throw new Error("AIDEVASSIST_TRAIN_REPLAY and AIDEVASSIST_TRAIN_REPLAY_STATE must name folders");
  }

  // oxlint-disable-next-line typescript/no-unsafe-type-assertion -- the cases of this package
  const { cases } = JSON.parse(readFileSync(fileURLToPath(new URL("../cases.json", import.meta.url)), "utf8")) as { cases: Array<Case> };

  console.log(JSON.stringify({ is_error: false, result: "", structured_output: nextPlan(readFileSync(0, "utf8"), cases, folder, state) }));
};

if (import.meta.main) {
  main();
}
