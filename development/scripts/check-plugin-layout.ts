#!/usr/bin/env node
import { existsSync, lstatSync, readdirSync, readFileSync } from "node:fs";
import path from "node:path";

const ALLOWED = /^(?!(.*\/)?tests\/)(?!.*\.test\.)(?!(.*\/)?CLAUDE\.md$)(\.claude-plugin\/(plugin\.json|icon\.png|types\.d\.ts)|\.mcp\.json|README\.md|LICENSE(\.md|\.txt)?|hooks\/hooks\.json|agents\/[^/]+\.md|skills\/.+\/(SKILL|[^/]+\.reference)\.md|skills\/.+\.json|.+\.mjs|hooks\/[^/]+\.js)$/;

const dir = process.argv[2] ?? ".";
const root = path.join(dir, "plugin");
const assets: Array<string> = [];
const manifest = path.join(dir, "package.json");

const isStrings = (v: unknown): v is Array<string> => Array.isArray(v) && v.every((a) => typeof a === "string");

if (existsSync(manifest)) {
  const pkg: unknown = JSON.parse(readFileSync(manifest, "utf8"));
  const build = typeof pkg === "object" && pkg !== null && "pluginBuild" in pkg ? pkg.pluginBuild : undefined;
  const listed = (typeof build === "object" && build !== null && "assets" in build ? build.assets : undefined) ?? [];

  if (!isStrings(listed)) {
    console.error(`${manifest}: pluginBuild.assets must be an array of paths relative to plugin/ (globs allowed)`);

    process.exit(1);
  }

  for (const a of listed) {
    assets.push(a);
  }
}

if (existsSync(root) && lstatSync(root).isSymbolicLink()) {
  console.error(`${root} is a symlink: the build must not touch what it points at`);

  process.exit(1);
}

const list = (dir: string): Array<string> => readdirSync(dir, { withFileTypes: true }).flatMap((d) => d.isDirectory() ? list(path.join(dir, d.name)) : [path.join(dir, d.name)]);

const stray = (existsSync(root) ? list(root) : [])
  .map((f) => path.relative(root, f).split(path.sep).join("/"))
  .filter((f) => !(ALLOWED.test(f) || assets.some((a) => path.posix.matchesGlob(f, a))) || lstatSync(path.join(root, f)).isSymbolicLink());

if (stray.length) {
  console.error(`${root} holds files the shipped plugin may not contain (sources and tests belong in src/ and test/):`);

  for (const f of stray) {
    console.error(`  ${f}`);
  }

  process.exit(1);
}
