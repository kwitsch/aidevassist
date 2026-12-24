import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { createServer } from "node:net";
import type { Server } from "node:net";
import os from "node:os";
import path from "node:path";
import { afterAll, expect, test } from "vitest";

import type { Case } from "./types.ts";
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

test("a checkout that was interrupted after git init is done again, a complete one is kept", () => {
  const { repo, task } = repositoryWithOneCommit();
  const work = dirIn("work-checkout");
  const dir = dirIn("work-checkout", "repos", task.id);

  gitIn(dir)("init", "-q");

  expect(checkout(repo, work, task)).toBe(dir);
  expect(readFileSync(path.join(dir, "a.go"), "utf8")).toBe("package a\n");
  expect(gitIn(dir)("rev-parse", "HEAD").trim()).toBe(task.base);

  writeFileSync(path.join(dir, "note"), "kept\n");

  checkout(repo, work, task);

  expect(existsSync(path.join(dir, "note"))).toBe(true);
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

test("a daemon that already answers on the socket is not taken for the new one", async () => {
  const work = dirIn("work-live");

  const server = await listening(path.join(work, "daemon.sock"));

  try {
    await expect(Daemon.start(fakeDaemon("dies-live", DIES_ON_THE_LOCK), work, {})).rejects.toThrow("already answers");
  } finally {
    server.close();
  }
});

test("a socket file nobody listens on does not count as a started daemon", async () => {
  const work = dirIn("work-stale");
  const socket = path.join(work, "daemon.sock");

  writeFileSync(socket, "");

  await expect(Daemon.start(fakeDaemon("dies-stale", DIES_ON_THE_LOCK), work, {})).rejects.toThrow("the daemon ended with 1");
});

test("a daemon that listens on its socket is started and stopped", async () => {
  const work = dirIn("work-start");
  const bin = fakeDaemon("listens", "#!/usr/bin/env node\nrequire(\"node:net\").createServer((connection) => connection.end()).listen(process.argv[process.argv.indexOf(\"--socket\") + 1]);\n");

  const daemon = await Daemon.start(bin, work, {});

  daemon.stop();

  expect(daemon).toBeInstanceOf(Daemon);
});
