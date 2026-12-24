import { execFileSync, spawn } from "node:child_process";
import type { ChildProcess } from "node:child_process";
import { existsSync, mkdirSync, rmSync, writeFileSync } from "node:fs";
import { connect } from "node:net";
import path from "node:path";
import { setTimeout as sleep } from "node:timers/promises";

import { fromExplore } from "./extract.ts";
import { baseUrl, run } from "./models.ts";
import type { Git } from "./truth.ts";
import type { Case, Found, Lens } from "./types.ts";

const EXPLORE_TIMEOUT_MS = 120_000;
const START_TRIES = 50;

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

  private constructor(bin: string, socket: string, child: ChildProcess) {
    this.#bin = bin;
    this.#socket = socket;
    this.#child = child;
  }

  static async start(bin: string, work: string, settings: Record<string, string | number | boolean>): Promise<Daemon> {
    const config = path.join(work, "config", "aidevassist");
    const socket = path.join(work, "daemon.sock");

    if (await acceptsConnections(socket)) {
      throw new Error(`a daemon already answers on ${socket}; stop it first`);
    }

    mkdirSync(config, { recursive: true });

    writeFileSync(path.join(config, "config.toml"), toml(settings, process.env["AIDEVASSIST_TRAIN_DECIDE_URL"], process.env["AIDEVASSIST_TRAIN_EMBED_URL"]));

    const env = { ...process.env, XDG_CONFIG_HOME: path.join(work, "config"), XDG_STATE_HOME: path.join(work, "state") };
    const child = spawn(bin, ["daemon", "--foreground", "--socket", socket], { env, stdio: "ignore" });

    for (let attempt = 0; attempt < START_TRIES; attempt += 1) {
      await sleep(100);

      const ready = await acceptsConnections(socket);

      if (child.exitCode !== null || child.signalCode !== null) {
        throw new Error(`the daemon ended with ${child.exitCode ?? child.signalCode}`);
      }

      if (ready) {
        return new Daemon(bin, socket, child);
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
