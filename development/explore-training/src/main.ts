#!/usr/bin/env node
import { mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";

import { ARMS, dumpName, dumpOf } from "./arms.ts";
import type { Candidate, Context, Dump } from "./arms.ts";
import { fromExplore, merge } from "./extract.ts";
import { compare, guards, summary } from "./report.ts";
import { score } from "./score.ts";
import { readTruth } from "./truth.ts";
import { NO_USAGE, NOTHING } from "./types.ts";
import type { Case, Exploration, Found, Row, Truth } from "./types.ts";
import { checkout, Daemon, gitIn } from "./workspace.ts";

const home = fileURLToPath(new URL("..", import.meta.url));

const USAGE = `usage:
  main.ts run --arm <name>[,<name>] --bin <aidevassist> --work <dir> --out <file>
              [--split train|holdout|all] [--cases <id>,<id>] [--runs <n>] [--jobs <n>] [--candidate <file>] [--dump <dir>]
  main.ts compare <before.json> <after.json> [--arm <name>] [--min <difference>]
  main.ts rescore <dump dir> --out <file>
arms: ${Object.keys(ARMS).join(", ")}`;

// oxlint-disable-next-line typescript/no-unsafe-type-assertion -- files of this package or written by it
const readJson = <T>(file: string): T => JSON.parse(readFileSync(file, "utf8")) as T;

export const readCases = (): Array<Case> => readJson<{ cases: Array<Case> }>(path.join(home, "cases.json")).cases;

const readCandidate = (file: string): Candidate => {
  const raw = readJson<Omit<Candidate, "template" | "followUp"> & { prompt: string; followUp?: string }>(file);

  const read = (prompt: string) => readFileSync(path.resolve(path.dirname(file), prompt), "utf8");

  return { ...raw, template: read(raw.prompt), followUp: raw.followUp === undefined ? undefined : read(raw.followUp), replay: raw.replay === undefined ? undefined : path.resolve(path.dirname(file), raw.replay) };
};

const measure = async (arm: string, context: Context, dump?: string): Promise<Row> => {
  const start = Date.now();
  const explorer = ARMS[arm];

  if (explorer === undefined) {
    throw new Error(`unknown arm ${arm}\n${USAGE}`);
  }

  let result: Omit<Exploration, "ms">;

  try {
    result = await explorer(context);
  } catch (error) {
    result = { found: NOTHING, usage: NO_USAGE, error: error instanceof Error ? error.message : String(error) };
  }

  if (dump !== undefined) {
    writeFileSync(path.join(dump, dumpName(arm, context.task.id, context.run)), dumpOf(context.truth, result));
  }

  const row: Row = {
    arm,
    caseId: context.task.id,
    split: context.task.split,
    run: context.run,
    score: score(context.truth, result),
    usage: result.usage,
    ms: Date.now() - start,
    files: result.found.files.toSorted(),
    ...(result.lenses === undefined ? null : { lenses: result.lenses }),
    ...(result.error === undefined ? null : { error: result.error }),
  };

  console.log(`${arm} ${row.caseId} #${row.run}: total ${row.score.total.toFixed(2)}, core ${row.score.coreRecall.toFixed(2)}, ${row.score.files} files, ${(row.ms / 1000).toFixed(1)} s${row.error === undefined ? "" : ` (${row.error})`}`);

  return row;
};

const foundIn = ({ answer, answers, report }: Dump): Found => {
  if (report !== undefined) {
    return { ...report, text: answer, prose: true };
  }

  if (answers !== undefined) {
    return answers.map((one) => fromExplore(one)).reduce(merge);
  }

  return answer === "" ? NOTHING : fromExplore(answer);
};

/** Scores the dump of one run again, as `run` would have: the way to apply a changed scorer to stored answers. */
export const rescored = (name: string, dump: string, cases: ReadonlyArray<Case>): Row => {
  const [, arm = "", caseId = "", run = ""] = /^(?<arm>.+)-(?<id>pr-\d+)-(?<run>\d+)\.json$/.exec(name) ?? [];
  const split = cases.find(({ id }) => id === caseId)?.split;

  if (split === undefined) {
    throw new Error(`the dump ${name} belongs to no case (${caseId})`);
  }

  // oxlint-disable-next-line typescript/no-unsafe-type-assertion -- a dump this package wrote
  const stored = JSON.parse(dump) as Dump;
  const { truth, error } = stored;
  const found = foundIn(stored);

  return {
    arm,
    caseId,
    split,
    run: Number(run),
    score: score({ ...truth, tracked: [] }, { found }),
    usage: NO_USAGE,
    ms: 0,
    files: found.files.toSorted(),
    ...(error === undefined ? null : { error }),
  };
};

/** The changed source files of the training cases except `task`, most often changed first. */
export const frequentFiles = (task: Case, truths: ReadonlyMap<Case, Truth>): Array<string> => {
  const counts = new Map<string, number>();

  for (const [other, truth] of truths) {
    if (other.split === "train" && other.id !== task.id) {
      for (const file of truth.core) {
        counts.set(file, (counts.get(file) ?? 0) + 1);
      }
    }
  }

  return [...counts].toSorted(([a, x], [b, y]) => y - x || a.localeCompare(b)).map(([file]) => file);
};

/** Makes one job of the jobs with the same key, which runs them one after the other. */
export const inTurn = <T>(items: ReadonlyArray<T>, key: (item: T) => string, job: (item: T) => Promise<void>): Array<() => Promise<void>> => {
  const queues = new Map<string, Array<T>>();

  for (const item of items) {
    queues.set(key(item), [...queues.get(key(item)) ?? [], item]);
  }

  return [...queues.values()].map((queue) => async () => {
    for (const item of queue) {
      await job(item);
    }
  });
};

const pool = async (jobs: Array<() => Promise<void>>, size: number): Promise<void> => {
  const queue = jobs.values();

  await Promise.all(Array.from({ length: size }, async () => {
    for (const job of queue) {
      await job();
    }
  }));
};

const required = (name: string, value: string | undefined): string => {
  if (value === undefined) {
    throw new Error(`--${name} is missing\n${USAGE}`);
  }

  return value;
};

interface Flags {
  arm?: string;
  bin?: string;
  work?: string;
  out?: string;
  split: string;
  cases?: string;
  runs: string;
  jobs: string;
  candidate?: string;
  dump?: string;
}

const SPLITS = ["train", "holdout", "all"];

const count = (name: string, value: string): number => {
  if (!/^[1-9]\d*$/.test(value)) {
    throw new Error(`--${name} needs a whole number of at least 1, got "${value}"\n${USAGE}`);
  }

  return Number(value);
};

/** The checked flags of a run. A wrong one is a usage error before anything is started or written. */
export const runPlan = (flags: Pick<Flags, "arm" | "split" | "runs" | "jobs">): { arms: Array<string>; split: string; runs: number; jobs: number } => {
  const arms = required("arm", flags.arm).split(",");
  const unknown = arms.filter((arm) => !Object.hasOwn(ARMS, arm));

  if (unknown.length > 0) {
    throw new Error(`unknown arm ${unknown.join(", ")}\n${USAGE}`);
  }

  if (!SPLITS.includes(flags.split)) {
    throw new Error(`--split needs one of ${SPLITS.join(", ")}, got "${flags.split}"\n${USAGE}`);
  }

  return { arms, split: flags.split, runs: count("runs", flags.runs), jobs: count("jobs", flags.jobs) };
};

const runArms = async (flags: Flags): Promise<void> => {
  const { arms, split, runs, jobs: size } = runPlan(flags);
  const work = path.resolve(required("work", flags.work));
  const out = path.resolve(required("out", flags.out));
  const git = gitIn(gitIn(home)("rev-parse", "--show-toplevel").trim());
  const truths = new Map(readCases().map((task) => [task, readTruth(git, task)]));
  const ids = flags.cases?.split(",");
  const chosen = [...truths].filter(([task]) => (split === "all" || task.split === split) && (ids === undefined || ids.includes(task.id)));
  const candidate = readCandidate(path.resolve(flags.candidate ?? path.join(home, "candidate.json")));

  const rows: Array<Row> = [];
  const writeRows = (): void => writeFileSync(out, `${JSON.stringify(rows, undefined, 1)}\n`);

  const save = (row: Row): void => {
    rows.push(row);

    writeRows();
  };

  if (arms.includes("replay") && arms.length > 1) {
    throw new Error("the arm replay replaces the planner of the daemon and runs alone");
  }

  mkdirSync(work, { recursive: true });

  const dump = flags.dump === undefined ? undefined : path.resolve(flags.dump);

  if (dump !== undefined) {
    mkdirSync(dump, { recursive: true });
  }

  const daemon = await Daemon.start(path.resolve(required("bin", flags.bin)), work, candidate.config, arms.includes("replay") ? candidate.replay : undefined);

  try {
    const planned = arms.flatMap((arm) => Array.from({ length: runs }, (_, index) => index + 1).flatMap((run) => chosen.map(([task, truth]) => ({ arm, run, task, truth }))));
    let started = 0;

    const jobs = inTurn(planned, ({ task }) => (arms.includes("replay") ? task.id : String(started += 1)), async ({ arm, run, task, truth }) => save(await measure(arm, { task, truth, run, daemon, candidate, cwd: checkout(home, work, task), frequent: frequentFiles(task, truths) }, dump)));

    await pool(jobs, size);

    rows.sort((a, b) => arms.indexOf(a.arm) - arms.indexOf(b.arm) || a.run - b.run || a.caseId.localeCompare(b.caseId));

    writeRows();

    console.log(`\n${summary(rows)}\n\nwritten to ${out}`);
  } finally {
    daemon.stop();
  }
};

const main = async (): Promise<void> => {
  const { values, positionals } = parseArgs({
    allowPositionals: true,
    options: {
      arm: { type: "string" },
      bin: { type: "string" },
      work: { type: "string" },
      out: { type: "string" },
      split: { type: "string", default: "train" },
      cases: { type: "string" },
      runs: { type: "string", default: "1" },
      jobs: { type: "string", default: "2" },
      candidate: { type: "string" },
      dump: { type: "string" },
      min: { type: "string" },
    },
  });

  const [command, before, after] = positionals;

  if (command === "run") {
    await runArms(values);
  } else if (command === "compare" && before !== undefined && after !== undefined) {
    const pick = (file: string): Array<Row> => readJson<Array<Row>>(file).filter((row) => values.arm === undefined || row.arm === values.arm);
    const { difference, low, high, verdict } = compare(pick(before), pick(after), values.min === undefined ? undefined : Number(values.min));

    console.log(`${verdict}: ${difference >= 0 ? "+" : ""}${difference.toFixed(3)} total (90 % interval ${low.toFixed(3)} to ${high.toFixed(3)}); ${guards(pick(before), pick(after))}`);
  } else if (command === "rescore" && before !== undefined) {
    const rows = readdirSync(before).filter((name) => name.endsWith(".json")).map((name) => rescored(name, readFileSync(path.join(before, name), "utf8"), readCases()));

    rows.sort((a, b) => a.arm.localeCompare(b.arm) || a.run - b.run || a.caseId.localeCompare(b.caseId));

    writeFileSync(path.resolve(required("out", values.out)), `${JSON.stringify(rows, undefined, 1)}\n`);

    console.log(summary(rows));
  } else {
    console.error(USAGE);

    process.exitCode = 2;
  }
};

if (import.meta.main) {
  await main();
}
