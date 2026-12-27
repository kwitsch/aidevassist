import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { createServer } from "node:net";
import type { Server } from "node:net";
import os from "node:os";
import path from "node:path";
import { afterAll, beforeAll, expect, test } from "vitest";

import type { Case } from "./case.ts";
import { checkout, Daemon, gitIn } from "./workspace.ts";

const tmp = mkdtempSync(path.join(os.tmpdir(), "explore-training-"));

afterAll(() => rmSync(tmp, { recursive: true, force: true }));

const dirIn = (...parts: Array<string>): string => {
  const dir = path.join(tmp, ...parts);

  mkdirSync(dir, { recursive: true });

  return dir;
};

const repositoryWithOneCommit = (): { repo: string; task: Case } => {
  const repo = dirIn("origin");
  const git = gitIn(repo);

  git("init", "-q");

  writeFileSync(path.join(repo, "a.go"), "package a\n");

  git("add", ".");

  git("-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "c");

  return { repo, task: { id: "case", split: "train", base: git("rev-parse", "HEAD").trim(), change: "", task: "" } };
};

const checkouts: Array<{ inPlace: boolean; source: string; atBase: boolean; noteKept: boolean }> = [];

beforeAll(() => {
  const { repo, task } = repositoryWithOneCommit();
  const work = dirIn("work-checkout");
  const dir = dirIn("work-checkout", "repos", task.id);
  const git = gitIn(dir);

  git("init", "-q");

  const inPlace = checkout(repo, work, task) === dir;
  const source = readFileSync(path.join(dir, "a.go"), "utf8");
  const atBase = git("rev-parse", "HEAD").trim() === task.base;

  writeFileSync(path.join(dir, "note"), "kept\n");

  checkout(repo, work, task);

  checkouts.push({ inPlace, source, atBase, noteKept: existsSync(path.join(dir, "note")) });
});

test("a checkout that was interrupted after git init is done again, a complete one is kept", () => {
  expect(checkouts).toEqual([{ inPlace: true, source: "package a\n", atBase: true, noteKept: true }]);
});

const fakeDaemon = (name: string, script: string): string => {
  const bin = path.join(tmp, name);

  writeFileSync(bin, script);

  chmodSync(bin, 0o755);

  return bin;
};

const listening = async (socket: string): Promise<Server> =>
  await new Promise((resolve) => {
    const server = createServer((connection) => connection.end());

    server.listen(socket, () => resolve(server));
  });

const DIES_ON_THE_LOCK = "#!/bin/sh\nsleep 0.3\nexit 1\n";

const LISTENS = "#!/usr/bin/env node\nrequire(\"node:net\").createServer((connection) => connection.end()).listen(process.argv[process.argv.indexOf(\"--socket\") + 1]);\n";

const starts = new Map<string, PromiseSettledResult<Daemon>>();

const start = async (name: string, script: string, work: string) => {
  const [result] = await Promise.allSettled([Daemon.start(fakeDaemon(name, script), work, {})]);

  if (result.status === "fulfilled") {
    result.value.stop();
  }

  starts.set(name, result);
};

beforeAll(async () => {
  const live = dirIn("work-live");
  const stale = dirIn("work-stale");

  const server = await listening(path.join(live, "daemon.sock"));

  writeFileSync(path.join(stale, "daemon.sock"), "");

  try {
    await Promise.all([
      start("dies-live", DIES_ON_THE_LOCK, live),
      start("dies-stale", DIES_ON_THE_LOCK, stale),
      start("listens", LISTENS, dirIn("work-start")),
    ]);
  } finally {
    server.close();
  }
});

const failure = (message: string) => ({ status: "rejected", reason: expect.objectContaining({ message: expect.stringContaining(message) }) });

test("a daemon that already answers on the socket is not taken for the new one", () => {
  expect(starts.get("dies-live")).toEqual(failure("already answers"));
});

test("a socket file nobody listens on does not count as a started daemon", () => {
  expect(starts.get("dies-stale")).toEqual(failure("the daemon ended with 1"));
});

test("a daemon that listens on its socket is started and stopped", () => {
  expect(starts.get("listens")).toEqual({ status: "fulfilled", value: expect.any(Daemon) });
});
