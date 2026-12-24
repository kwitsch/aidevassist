#!/usr/bin/env node
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { replayed } from "./arms.ts";
import type { Case, Lens } from "./types.ts";

/** The answer of a planner that chose these lenses, in the form the daemon reads. */
export const planOf = (lenses: ReadonlyArray<Lens>) => ({
  lenses: lenses.map(({ kind, query, symbol, at, scope }) => ({
    kind,
    target: kind === "outline" ? at?.path ?? query : symbol ?? query,
    ...(scope === undefined || kind === "outline" ? null : { scope }),
  })),
});

/**
 * The stored plan for a planner prompt: of the case whose task the prompt holds, and of the next run of
 * that case. `state` is a folder that counts the calls per case, so that run n gets the plan of run n.
 */
export const nextPlan = (prompt: string, cases: ReadonlyArray<Case>, folder: string, state: string) => {
  const task = cases.filter((candidate) => prompt.includes(candidate.task)).toSorted((a, b) => b.task.length - a.task.length)[0];

  if (task === undefined) {
    throw new Error("the prompt holds the task of no case");
  }

  const counter = path.join(state, task.id);
  const run = (existsSync(counter) ? Number(readFileSync(counter, "utf8")) : 0) + 1;

  mkdirSync(state, { recursive: true });

  writeFileSync(counter, String(run));

  return planOf(replayed(folder, task.id, run));
};

const main = (): void => {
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
