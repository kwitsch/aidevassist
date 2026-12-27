import { readdirSync, readFileSync } from "node:fs";
import path from "node:path";

import type { Truth } from "./case.ts";
import type { Result } from "./context.ts";
import type { Found, Lens } from "./found.ts";

/** The file name of the dump of one run. */
export const dumpName = (arm: string, id: string, run: number) => `${arm}-${id}-${run}.json`;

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

export const dumpOf = ({ core, companion, targets }: Truth, { found, lenses, error }: Result) => {
  const report = found.prose === true ? { files: found.files, locations: found.locations } : undefined;
  const dump: Dump = { truth: { core, companion, targets }, lenses, error, answer: found.text, answers: found.answers, report };

  return JSON.stringify(dump);
};

/** The lenses an earlier run planned for this case and run, read from its dump. */
export const replayed = (folder: string, id: string, run: number) => {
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
