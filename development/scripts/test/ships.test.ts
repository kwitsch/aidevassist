import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import type { SpawnSyncReturns } from "node:child_process";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath, URL as NodeURL } from "node:url";
import { afterAll, beforeAll, test } from "vitest";

// Tests for the release helpers in .github/scripts/, run against a throwaway git repository with plugins under plugins/<name>.

const script = (name: string): string => fileURLToPath(new NodeURL(`../../../.github/scripts/${name}`, import.meta.url));
const EMPTY_TREE = "4b825dc642cb6eb9a060e54bf8d69288fbee4904";
const tmp = mkdtempSync(path.join(os.tmpdir(), "ships-"));

afterAll(() => rmSync(tmp, { recursive: true, force: true }));

const env: NodeJS.ProcessEnv = Object.fromEntries(Object.entries(process.env).filter(([k]) => !k.startsWith("GIT_")));

env.GIT_CONFIG_NOSYSTEM = "1";
env.GIT_CONFIG_GLOBAL = "/dev/null";

function git(...args: Array<string>): string {
  const r = spawnSync("git", args, { cwd: tmp, env, encoding: "utf8" });

  assert.equal(r.status, 0, `git ${args.join(" ")}: ${r.stderr}`);

  return r.stdout.trim();
}

function write(file: string, content: string): void {
  const f = path.join(tmp, file);

  mkdirSync(path.dirname(f), { recursive: true });

  writeFileSync(f, content);
}

type PkgExtra = { description?: string; version?: string; scripts?: Record<string, string>; devDependencies?: Record<string, string> };

const pkg = (name: string, extra: PkgExtra = {}): string => `${JSON.stringify({ name, version: "1.0.0", scripts: { test: "vitest run" }, claudePlugin: {}, ...extra }, null, 2)}\n`;

let base = "";

beforeAll(() => {
  git("init", "-q");

  git("config", "user.name", "test");

  git("config", "user.email", "test@example.com");

  git("config", "commit.gpgsign", "false");

  write("plugins/p/package.json", pkg("p"));

  write("plugins/p/src/a.ts", "export const a = 1;\n");

  write("plugins/p/tsdown.config.ts", "export default {};\n");

  write("plugins/p/test/a.test.ts", "// test\n");

  write("plugins/p/plugin/x.mjs", "export{};\n");

  write("plugins/q/package.json", pkg("q"));

  write("plugins/q/src/b.ts", "export const b = 1;\n");

  write("services/aidevassist/main.go", "package main\n");

  git("add", "-A");

  git("commit", "-q", "-m", "base");

  base = git("rev-parse", "HEAD");
});

function change(files: Record<string, string | null>): void {
  git("checkout", "-q", "--detach", base);

  for (const [file, content] of Object.entries(files)) {
    if (content === null) {
      git("rm", "-q", file);
    } else {
      write(file, content);
    }
  }

  git("add", "-A");

  git("commit", "-q", "-m", "case");
}

function run(name: string, ...args: Array<string>): SpawnSyncReturns<string> {
  return spawnSync("bash", [script(name), ...args], { cwd: tmp, env, encoding: "utf8" });
}

function expectState(dir: string, state: string, from = base): void {
  const r = run("ships.sh", dir, from, "HEAD");

  assert.equal(r.stderr, "");

  assert.equal(r.status, 0);

  assert.equal(r.stdout, `${state}\n`);
}

test("a test file only -> none", () => {
  change({ "plugins/p/test/a.test.ts": "// changed\n" });

  expectState("plugins/p", "none");
});

test("a test file beside its module in src/ only -> none", () => {
  change({ "plugins/p/src/a.test.ts": "export {};\n" });

  expectState("plugins/p", "none");
});

test("deleting plugin/ (git-ignored build output) -> none", () => {
  change({ "plugins/p/plugin/x.mjs": null });

  expectState("plugins/p", "none");
});

test("scripts.test only -> none", () => {
  change({ "plugins/p/package.json": pkg("p", { scripts: { test: "vitest run --reporter dot" } }) });

  expectState("plugins/p", "none");
});

test("a change outside the plugin dir -> none", () => {
  change({ "services/aidevassist/main.go": "package main // changed\n" });

  expectState("plugins/p", "none");
});

test("src/ only -> content", () => {
  change({ "plugins/p/src/a.ts": "export const a = 2;\n" });

  expectState("plugins/p", "content");
});

test("description only -> content", () => {
  change({ "plugins/p/package.json": pkg("p", { description: "changed" }) });

  expectState("plugins/p", "content");
});

test("devDependencies only -> content", () => {
  change({ "plugins/p/package.json": pkg("p", { devDependencies: { tsdown: "0.23.8" } }) });

  expectState("plugins/p", "content");
});

test("an added assets/ file -> content", () => {
  change({ "plugins/p/assets/README.md": "# p\n" });

  expectState("plugins/p", "content");
});

test("version only -> version", () => {
  change({ "plugins/p/package.json": pkg("p", { version: "1.0.1" }) });

  expectState("plugins/p", "version");
});

test("src/ and version -> ship", () => {
  change({ "plugins/p/src/a.ts": "export const a = 2;\n", "plugins/p/package.json": pkg("p", { version: "1.0.1" }) });

  expectState("plugins/p", "ship");
});

test("a new plugin dir with package.json and src/ -> ship", () => {
  change({ "plugins/n/package.json": pkg("n"), "plugins/n/src/a.ts": "export const a = 1;\n" });

  expectState("plugins/n", "ship");
});

test("the empty tree as <from> (release.yml's first-push fallback) -> ship", () => {
  git("checkout", "-q", "--detach", base);

  expectState("plugins/p", "ship", EMPTY_TREE);
});

test("an unknown <from> revision -> non-zero exit", () => {
  git("checkout", "-q", "--detach", base);

  assert.notEqual(run("ships.sh", "plugins/p", "no-such-revision", "HEAD").status, 0);
});

test("an unknown <to> revision -> non-zero exit", () => {
  git("checkout", "-q", "--detach", base);

  assert.notEqual(run("ships.sh", "plugins/p", base, "no-such-revision").status, 0);
});

test("a version-only bump ships the inputs that changed since the previous release tag <name>-<version>", () => {
  git("tag", "-f", "p-1.0.0", base);

  change({ "plugins/p/src/a.ts": "export const a = 3;\n" });

  const unshipped = git("rev-parse", "HEAD");

  write("plugins/p/package.json", pkg("p", { version: "1.0.1" }));

  git("add", "-A");

  git("commit", "-q", "-m", "bump only");

  expectState("plugins/p", "ship", unshipped);
});

test("a version-only bump with no input change since the previous release stays version", () => {
  git("tag", "-f", "p-1.0.0", base);

  change({ "plugins/p/package.json": pkg("p", { version: "1.0.1" }) });

  expectState("plugins/p", "version", base);
});

test("changed-plugins.sh lists the changed plugin dirs as plugins/<name>, not other dirs", () => {
  change({ "plugins/p/src/a.ts": "export const a = 4;\n", "services/aidevassist/main.go": "package main // x\n", "development/other.txt": "x\n" });

  const r = run("changed-plugins.sh", base, "HEAD");

  assert.equal(r.status, 0);

  assert.equal(r.stdout, "plugins/p\n");
});

test("changed-plugins.sh lists each changed plugin once", () => {
  change({ "plugins/p/src/a.ts": "export const a = 5;\n", "plugins/p/assets/x.md": "x\n", "plugins/q/src/b.ts": "export const b = 2;\n" });

  assert.equal(run("changed-plugins.sh", base, "HEAD").stdout, "plugins/p\nplugins/q\n");
});

test("changed-plugins.sh prints nothing when no plugin changed", () => {
  change({ "services/aidevassist/main.go": "package main // y\n" });

  const r = run("changed-plugins.sh", base, "HEAD");

  assert.equal(r.status, 0);

  assert.equal(r.stdout, "");
});

test("is-plugin.sh accepts a dir whose package.json has claudePlugin and rejects others", () => {
  change({ "development/scripts/package.json": `${JSON.stringify({ name: "build-scripts" })}\n` });

  assert.equal(run("is-plugin.sh", "plugins/p").status, 0);

  assert.notEqual(run("is-plugin.sh", "development/scripts").status, 0);

  assert.notEqual(run("is-plugin.sh", "plugins/missing").status, 0);
});

test("ships-notice.sh prints one annotation per state and rejects another one", () => {
  for (const [state, level] of [["none", "notice"], ["version", "warning"], ["content", "notice"]]) {
    assert.match(run("ships-notice.sh", "plugins/p", state).stdout, new RegExp(`^::${level}::plugins/p: `));
  }

  assert.notEqual(run("ships-notice.sh", "plugins/p", "ship").status, 0);
});
