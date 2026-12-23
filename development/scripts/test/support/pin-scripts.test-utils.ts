import { createHash } from "node:crypto";
import { chmodSync, copyFileSync, mkdirSync, mkdtempSync, readFileSync, writeFileSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath, URL as NodeURL } from "node:url";

const DAY = 86_400_000;

type Fixtures = {
  releases?: Array<object>;
  index?: Array<object>;
  prs?: Array<object>;
  fail?: Array<string>;
  wrong?: Array<string>;
  missing?: Array<string>;
};

type ReleaseOptions = { days?: number; assetDays?: number; draft?: boolean; prerelease?: boolean };

const stamp = (days: number) => `${new Date(Date.now() - days * DAY).toISOString().slice(0, 19)}Z`;

export const repoFile = (file: string) => fileURLToPath(new NodeURL(`../../../../${file}`, import.meta.url));

export const shaOf = (url: string) => createHash("sha256").update(`${url}\n`).digest("hex");

export const setPin = (text: string, name: string, value: string) => text.replace(new RegExp(`^(readonly PIN_${name}=)".*"$`, "m"), `$1"${value}"`);

export function release(tag: string, { days = 30, assetDays = days, draft = false, prerelease = false }: ReleaseOptions = {}) {
  return { tag_name: tag, draft, prerelease, published_at: stamp(days), assets: [{ updated_at: stamp(days) }, { updated_at: stamp(assetDays) }] };
}

function prepare(dir: string, { releases = [], index = [], prs = [], fail = [], wrong = [], missing = [] }: Fixtures) {
  for (const [name, value] of Object.entries({ releases, index, prs })) {
    writeFileSync(path.join(dir, `${name}.json`), JSON.stringify(value));
  }

  for (const [name, lines] of Object.entries({ fail, wrong, missing })) {
    writeFileSync(path.join(dir, name), lines.map((line) => `${line}\n`).join(""));
  }

  for (const name of ["curl.log", "gh.log"]) {
    writeFileSync(path.join(dir, name), "");
  }
}

const requested = (dir: string) => readFileSync(path.join(dir, "curl.log"), "utf8").split("\n").slice(0, -1);

const calls = (dir: string) => readFileSync(path.join(dir, "gh.log"), "utf8").split("\0--end-of-call--\0").slice(0, -1).map((call) => call.split("\0"));

export function sandbox(prefix: string) {
  const root = mkdtempSync(path.join(os.tmpdir(), prefix));
  const bin = path.join(root, "bin");

  mkdirSync(bin);

  for (const name of ["curl", "gh"]) {
    copyFileSync(repoFile(`development/scripts/test/support/${name}.sh`), path.join(bin, name));

    chmodSync(path.join(bin, name), 0o755);
  }

  const inherited = Object.fromEntries(Object.entries(process.env).filter(([name]) => !name.startsWith("GIT_")));
  const env = (dir: string, extra: Record<string, string> = {}) => ({ ...inherited, PATH: `${bin}:${process.env.PATH ?? ""}`, STUB_DIR: dir, ...extra });

  return { root, env, prepare, calls, requested };
}
