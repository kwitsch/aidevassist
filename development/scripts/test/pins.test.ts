import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import type { SpawnSyncReturns } from "node:child_process";
import { createHash } from "node:crypto";
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath, URL as NodeURL } from "node:url";
import { afterAll, test } from "vitest";

const script = (name: string): string => fileURLToPath(new NodeURL(`../../../.github/scripts/${name}`, import.meta.url));
const realInstall = fileURLToPath(new NodeURL("../../../install/install.sh", import.meta.url));
const tmp = mkdtempSync(path.join(os.tmpdir(), "pins-"));
const stubDir = path.join(tmp, "bin");

afterAll(() => rmSync(tmp, { recursive: true, force: true }));

const CURL_STUB = [
  "#!/usr/bin/env bash",
  "set -euo pipefail",
  "url=${!#}",
  "echo \"$url\" >>\"$STUB_DIR/curl.log\"",
  "out=''",
  "while [ $# -gt 0 ]; do",
  "  if [ \"$1\" = -o ]; then",
  "    out=$2",
  "    shift",
  "  fi",
  "  shift",
  "done",
  "if [ -f \"$STUB_DIR/fail\" ] && grep -qxF -- \"$url\" \"$STUB_DIR/fail\"; then exit 22; fi",
  "printf '%s\\n' \"${url##*/}\" >\"$out\"",
  "",
].join("\n");

mkdirSync(stubDir);

writeFileSync(path.join(stubDir, "curl"), CURL_STUB);

chmodSync(path.join(stubDir, "curl"), 0o755);

const sha = (text: string): string => createHash("sha256").update(text).digest("hex");
const urlOf = (key: string): string => `https://example.test/${key}.tar.gz`;
const KEYS = ["alpha-amd64", "alpha-arm64", "gamma-amd64", "gamma-arm64"];
const ALL = KEYS.map(urlOf);

function fakeInstall(dir: string, wrong: Partial<Record<string, string>> = {}, lastLine = "main \"$@\""): string {
  const arms = KEYS.map((key) => `  ${key}) SRC_SHA256=${wrong[key] ?? sha(`${key}.tar.gz\n`)} ;;`);
  const file = path.join(dir, "install.sh");

  writeFileSync(
    file,
    [
      "#!/usr/bin/env bash",
      "set -euo pipefail",
      "readonly TOOLS=(",
      "  \"alpha|required|yes\"",
      "  \"beta|base|no\"",
      "  \"gamma|optional|yes\"",
      ")",
      "tool_source() {",
      "  SRC_URL=\"https://example.test/$1-$ARCH.tar.gz\"",
      "  SRC_FILE=${SRC_URL##*/}",
      "  case \"$1-$ARCH\" in",
      ...arms,
      "  esac",
      "}",
      `main() { touch "${path.join(dir, "main-ran")}"; }`,
      lastLine,
      "",
    ].join("\n"),
  );

  return file;
}

const newCase = (): string => mkdtempSync(path.join(tmp, "case-"));

function run(caseDir: string, installScript: string): SpawnSyncReturns<string> {
  return spawnSync("bash", [script("pins.sh"), installScript], {
    env: { ...process.env, PATH: `${stubDir}:${process.env.PATH ?? ""}`, STUB_DIR: caseDir },
    encoding: "utf8",
  });
}

const requested = (caseDir: string): Array<string> => readFileSync(path.join(caseDir, "curl.log"), "utf8").trim().split("\n");

test("every hash matches -> exit 0, one download per installable tool and arch, main never runs", () => {
  const c = newCase();
  const r = run(c, fakeInstall(c));

  assert.equal(r.status, 0, `${r.stdout}${r.stderr}`);

  assert.deepEqual(requested(c), ALL);

  assert.match(r.stdout, /^ok alpha amd64 alpha-amd64\.tar\.gz$/m);

  assert.match(r.stdout, /^ok gamma arm64 gamma-arm64\.tar\.gz$/m);

  assert.equal(existsSync(path.join(c, "main-ran")), false);
});

test("one wrong pin -> exit 1 with an ::error:: naming tool and arch, every archive still requested", () => {
  const c = newCase();
  const r = run(c, fakeInstall(c, { "gamma-amd64": "0".repeat(64) }));

  assert.equal(r.status, 1, `${r.stdout}${r.stderr}`);

  assert.match(r.stdout, /^::error::gamma amd64: sha256 [0-9a-f]{64}, pinned 0{64} \(https:\/\/example\.test\/gamma-amd64\.tar\.gz\)$/m);

  assert.deepEqual(requested(c), ALL);
});

test("one failed download -> exit 1 with a download ::error::, the other archives still requested", () => {
  const c = newCase();

  writeFileSync(path.join(c, "fail"), `${urlOf("gamma-arm64")}\n`);

  const r = run(c, fakeInstall(c));

  assert.equal(r.status, 1, `${r.stdout}${r.stderr}`);

  assert.match(r.stdout, /^::error::gamma arm64: download of https:\/\/example\.test\/gamma-arm64\.tar\.gz failed$/m);

  assert.deepEqual(requested(c), ALL);

  assert.match(r.stdout, /^ok alpha arm64 alpha-arm64\.tar\.gz$/m);
});

test("a script whose last line is not main \"$@\" is never sourced -> exit 1, no download", () => {
  const c = newCase();
  const r = run(c, fakeInstall(c, {}, "true"));

  assert.equal(r.status, 1, `${r.stdout}${r.stderr}`);

  assert.match(r.stdout, /^::error::.*install\.sh: last line is not main "\$@"; refusing to source it$/m);

  assert.equal(existsSync(path.join(c, "curl.log")), false);

  assert.equal(existsSync(path.join(c, "main-ran")), false);
});

test("the real install/install.sh sources cleanly and yields 8 distinct https URLs (4 tools x 2 arches)", () => {
  const c = newCase();
  const r = run(c, realInstall);

  assert.equal(r.status, 1, `${r.stdout}${r.stderr}`);

  const urls = requested(c);

  assert.equal(urls.length, 8, urls.join("\n"));

  assert.equal(new Set(urls).size, 8, urls.join("\n"));

  for (const url of urls) {
    assert.match(url, /^https:\/\//);
  }

  assert.doesNotMatch(r.stderr, /unbound variable/);
});
