import { execFileSync, spawn } from "node:child_process";
import type { ChildProcess } from "node:child_process";
import { existsSync, mkdirSync, rmSync, writeFileSync } from "node:fs";
import { connect } from "node:net";
import path from "node:path";
import { setTimeout as sleep } from "node:timers/promises";
import { fileURLToPath } from "node:url";

import { fromExplore } from "./extract.ts";
import { baseUrl, run } from "./models.ts";
import type { Git } from "./truth.ts";
import type { Case, Found, Lens } from "./types.ts";

const EXPLORE_TIMEOUT_MS = 120_000;
const START_TRIES = 50;

/** Writes the run of a case that is being measured into the state folder of a replay. */
export const markRun = (state: string, id: string, run: number): void => {
  mkdirSync(state, { recursive: true });

  writeFileSync(path.join(state, id), String(run));
};

export const gitIn = (dir: string): Git => (...args) => execFileSync("git", args, { cwd: dir, encoding: "utf8", maxBuffer: 64 * 1024 * 1024, stdio: ["ignore", "pipe", "pipe"] });

const checkedOut = (dir: string, base: string): boolean => {
  if (!existsSync(path.join(dir, ".git"))) {
    return false;
  }

  try {
    return gitIn(dir)("rev-parse", "--verify", "HEAD").trim() === base;
  } catch {
    return false;
  }
};

/**
 * Checks a case out at its base commit into a repository of its own. Only the base commit and its
 * ancestors are fetched, so an explorer that reads the history cannot see the solution. Git moves
 * HEAD to the base commit only after it wrote the files, so a checkout whose HEAD is elsewhere was
 * left unfinished by an earlier run and is done again.
 */
export const checkout = (repo: string, work: string, task: Case): string => {
  const dir = path.join(work, "repos", task.id);

  if (!checkedOut(dir, task.base)) {
    rmSync(dir, { recursive: true, force: true });

    mkdirSync(dir, { recursive: true });

    const git = gitIn(dir);

    git("init", "-q");

    git("fetch", "-q", "--no-tags", path.resolve(repo, gitIn(repo)("rev-parse", "--git-common-dir").trim()), task.base);

    git("checkout", "-q", "-B", "main", task.base);
  }

  return dir;
};

/** The scratch configuration: the candidate's settings, then the decision backend of the machine. */
export const toml = (settings: Record<string, string | number | boolean>, decideUrl?: string, embedUrl?: string) =>
  [
    ...Object.entries(settings).map(([key, value]) => `${key} = ${JSON.stringify(value)}`),
    ...(decideUrl === undefined ? ["decide.backend = \"claude_p\""] : [`decide.url = ${JSON.stringify(baseUrl(decideUrl))}`]),
    ...(embedUrl === undefined ? [] : [`embed.url = ${JSON.stringify(embedUrl)}`]),
    "",
  ].join("\n");

/** The script that stands in for claude in a replay: it answers the planner prompt with a stored plan. */
export const replayStub = (node: string, script: string) => `#!/bin/sh\nexec '${node}' '${script}'\n`;

const acceptsConnections = async (socket: string): Promise<boolean> =>
  await new Promise((resolve) => {
    const connection = connect(socket);

    connection.once("connect", () => {
      connection.destroy();

      resolve(true);
    }).once("error", () => resolve(false));
  });

/**
 * A foreground daemon with a scratch configuration; explore runs through its real CLI. It is
 * started only when it accepts connections itself: a daemon of an earlier run would keep the
 * socket, the new one would end on its lock and every call would go to the old one.
 */
export class Daemon {
  readonly #bin: string;
  readonly #socket: string;
  readonly #child: ChildProcess;
  readonly #state: string;

  private constructor(bin: string, socket: string, child: ChildProcess, state: string) {
    this.#bin = bin;
    this.#socket = socket;
    this.#child = child;
    this.#state = state;
  }

  /** Says which run of a case the next call measures, for the stored planner of a replay. Runs of one case must not overlap. */
  markRun(id: string, run: number): void {
    markRun(this.#state, id, run);
  }

  /** With `replay`, the folder of a dump, the daemon plans with the stored plans of that dump in place of claude. */
  static async start(bin: string, work: string, given: Record<string, string | number | boolean>, replay?: string): Promise<Daemon> {
    const config = path.join(work, "config", "aidevassist");
    const socket = path.join(work, "daemon.sock");
    const stub = path.join(work, "replay-claude");
    const state = path.join(work, "replay-state");
    const settings = replay === undefined ? given : { ...given, "explore.plan.mode": "claude_p", "explore.bin.claude": stub };

    if (await acceptsConnections(socket)) {
      throw new Error(`a daemon already answers on ${socket}; stop it first`);
    }

    mkdirSync(config, { recursive: true });

    rmSync(state, { recursive: true, force: true });

    if (replay !== undefined) {
      writeFileSync(stub, replayStub(process.execPath, fileURLToPath(new URL("replay-planner.ts", import.meta.url))), { mode: 0o755 });
    }

    writeFileSync(path.join(config, "config.toml"), toml(settings, process.env["AIDEVASSIST_TRAIN_DECIDE_URL"], process.env["AIDEVASSIST_TRAIN_EMBED_URL"]));

    const env = { ...process.env, XDG_CONFIG_HOME: path.join(work, "config"), XDG_STATE_HOME: path.join(work, "state"), ...(replay === undefined ? null : { AIDEVASSIST_TRAIN_REPLAY: replay, AIDEVASSIST_TRAIN_REPLAY_STATE: state }) };
    const child = spawn(bin, ["daemon", "--foreground", "--socket", socket], { env, stdio: "ignore" });

    for (let attempt = 0; attempt < START_TRIES; attempt += 1) {
      await sleep(100);

      const ready = await acceptsConnections(socket);

      if (child.exitCode !== null || child.signalCode !== null) {
        throw new Error(`the daemon ended with ${child.exitCode ?? child.signalCode}`);
      }

      if (ready) {
        return new Daemon(bin, socket, child, state);
      }
    }

    child.kill();

    throw new Error("the daemon did not open its socket");
  }

  async explore(cwd: string, task: string, lenses: Array<Lens>, budget: object): Promise<Found> {
    return fromExplore(
      await run({
        bin: this.#bin,
        args: ["cli", "explore", "--project", cwd, "--socket", this.#socket],
        cwd,
        stdin: JSON.stringify({ task, budget, ...(lenses.length > 0 ? { lenses } : null) }),
        timeoutMs: EXPLORE_TIMEOUT_MS,
      }),
    );
  }

  stop(): void {
    this.#child.kill();
  }
}
