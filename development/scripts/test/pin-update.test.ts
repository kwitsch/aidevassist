import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import path from "node:path";
import { afterAll, test } from "vitest";
import { release, repoFile, sandbox, setPin, shaOf } from "./support/pin-scripts.test-utils.ts";

const box = sandbox("pin-update-");
const real = readFileSync(repoFile("install/install.sh"), "utf8");

afterAll(() => rmSync(box.root, { recursive: true, force: true }));

type Input = Parameters<typeof box.prepare>[1] & { before?: string };

function update(tool: string, { before = real, ...fixtures }: Input = {}) {
  const dir = mkdtempSync(path.join(box.root, "case-"));
  const file = path.join(dir, "install.sh");

  writeFileSync(file, before);

  box.prepare(dir, fixtures);

  const r = spawnSync("bash", [repoFile(".github/scripts/pin-update.sh"), tool, file], { cwd: dir, env: box.env(dir), encoding: "utf8" });

  return { status: r.status, stdout: r.stdout, stderr: r.stderr, before, after: readFileSync(file, "utf8"), curl: box.requested(dir), gh: box.calls(dir) };
}

function withPins(text: string, key: string, version: string, amd64: string, arm64: string) {
  const versioned = setPin(text, `${key}_VERSION`, version);

  return setPin(setPin(versioned, `${key}_SHA256_AMD64`, shaOf(amd64)), `${key}_SHA256_ARM64`, shaOf(arm64));
}

const nodeRelease = (version: string, { days = 30, lts = "Codename" }: { days?: number; lts?: string | false } = {}) => ({
  version,
  date: release(version, { days }).published_at.slice(0, 10),
  lts,
});

const NODE_INDEX = "https://nodejs.org/dist/index.json";
const NODE_DIR = "https://nodejs.org/dist/v26.10.0";
const RG_DIR = "https://github.com/BurntSushi/ripgrep/releases/download/10.0.0";
const CBM_DIR = "https://github.com/DeusData/codebase-memory-mcp/releases/download/v0.10.0";
const GITLEAKS_DIR = "https://github.com/gitleaks/gitleaks/releases/download/v8.10.0";
const RG_AMD64 = `${RG_DIR}/ripgrep-10.0.0-x86_64-unknown-linux-musl.tar.gz`;
const RG_ARM64_FILE = "ripgrep-10.0.0-aarch64-unknown-linux-gnu.tar.gz";
const RG_ARM64 = `${RG_DIR}/${RG_ARM64_FILE}`;

const rgAt = (version: string) => setPin(real, "RG_VERSION", version);
const nodeAt = (version: string) => setPin(real, "NODE_VERSION", version);
const releasesCall = (repository: string) => ["api", `repos/${repository}/releases?per_page=100`];

const rg = update("rg", { before: rgAt("9.9.9"), releases: [release("10.0.0"), release("9.9.9")] });
const cbm = update("codebase-memory-mcp", { before: setPin(real, "CBM_VERSION", "0.9.0"), releases: [release("v0.10.0")] });

const UPDATED = [
  {
    tool: "node",
    key: "NODE",
    run: update("node", { before: nodeAt("26.9.0"), index: [nodeRelease("v26.10.0")] }),
    line: "26.9.0 26.10.0 https://github.com/nodejs/node/releases/tag/v26.10.0\n",
    version: "26.10.0",
    amd64: `${NODE_DIR}/node-v26.10.0-linux-x64.tar.xz`,
    arm64: `${NODE_DIR}/node-v26.10.0-linux-arm64.tar.xz`,
    sums: [`${NODE_DIR}/SHASUMS256.txt`, `${NODE_DIR}/SHASUMS256.txt`],
    first: [NODE_INDEX],
    gh: [],
  },
  {
    tool: "rg",
    key: "RG",
    run: rg,
    line: "9.9.9 10.0.0 https://github.com/BurntSushi/ripgrep/releases/tag/10.0.0\n",
    version: "10.0.0",
    amd64: RG_AMD64,
    arm64: RG_ARM64,
    sums: [`${RG_AMD64}.sha256`, `${RG_ARM64}.sha256`],
    first: [],
    gh: [releasesCall("BurntSushi/ripgrep")],
  },
  {
    tool: "codebase-memory-mcp",
    key: "CBM",
    run: cbm,
    line: "0.9.0 0.10.0 https://github.com/DeusData/codebase-memory-mcp/releases/tag/v0.10.0\n",
    version: "0.10.0",
    amd64: `${CBM_DIR}/codebase-memory-mcp-linux-amd64-portable.tar.gz`,
    arm64: `${CBM_DIR}/codebase-memory-mcp-linux-arm64-portable.tar.gz`,
    sums: [`${CBM_DIR}/checksums.txt`, `${CBM_DIR}/checksums.txt`],
    first: [],
    gh: [releasesCall("DeusData/codebase-memory-mcp")],
  },
  {
    tool: "gitleaks",
    key: "GITLEAKS",
    run: update("gitleaks", { before: setPin(real, "GITLEAKS_VERSION", "8.9.0"), releases: [release("v8.10.0")] }),
    line: "8.9.0 8.10.0 https://github.com/gitleaks/gitleaks/releases/tag/v8.10.0\n",
    version: "8.10.0",
    amd64: `${GITLEAKS_DIR}/gitleaks_8.10.0_linux_x64.tar.gz`,
    arm64: `${GITLEAKS_DIR}/gitleaks_8.10.0_linux_arm64.tar.gz`,
    sums: [`${GITLEAKS_DIR}/gitleaks_8.10.0_checksums.txt`, `${GITLEAKS_DIR}/gitleaks_8.10.0_checksums.txt`],
    first: [],
    gh: [releasesCall("gitleaks/gitleaks")],
  },
];

test.each(UPDATED)("$tool: version and both hashes are updated, nothing else changes", ({ key, run, line, version, amd64, arm64 }) => {
  assert.equal(run.status, 0, run.stderr);

  assert.equal(run.stdout, line);

  assert.equal(run.after, withPins(run.before, key, version, amd64, arm64));

  assert.notEqual(run.after, run.before);
});

test.each(UPDATED)("$tool: both archives and the upstream checksum file are requested", ({ run, amd64, arm64, sums, first, gh }) => {
  assert.deepEqual(run.curl, [...first, amd64, sums[0], arm64, sums[1]]);

  assert.deepEqual(run.gh, gh);
});

const SELECTED: Array<[string, ReturnType<typeof update>, string]> = [
  ["a release younger than 7 days is passed over", update("rg", { before: rgAt("9.0.0"), releases: [release("10.1.0", { days: 6 }), release("10.0.0", { days: 8 })] }), "9.0.0 10.0.0 "],
  ["an old release with a recently replaced asset is passed over", update("rg", { before: rgAt("9.0.0"), releases: [release("10.1.0", { assetDays: 2 }), release("10.0.0")] }), "9.0.0 10.0.0 "],
  [
    "drafts, prereleases and tags that are no X.Y.Z are ignored",
    update("rg", { before: rgAt("9.0.0"), releases: [release("12.0.0", { draft: true }), release("11.0.0", { prerelease: true }), release("15.0.0-rc1"), release("nightly"), release("10.0.0")] }),
    "9.0.0 10.0.0 ",
  ],
  ["10.0.0 ranks above 9.9.9", update("rg", { before: rgAt("9.0.0"), releases: [release("9.9.9"), release("10.0.0"), release("9.10.0")] }), "9.0.0 10.0.0 "],
  [
    "node ignores a newer major, a non-LTS entry and a young one",
    update("node", { before: nodeAt("26.9.0"), index: [nodeRelease("v27.1.0"), nodeRelease("v26.12.0", { lts: false }), nodeRelease("v26.11.0", { days: 5 }), nodeRelease("v26.10.0")] }),
    "26.9.0 26.10.0 ",
  ],
];

test.each(SELECTED)("%s", (_name, run, start) => {
  assert.equal(run.status, 0, run.stderr);

  assert.ok(run.stdout.startsWith(start), run.stdout);
});

const CURRENT: Array<[string, ReturnType<typeof update>]> = [
  ["equal to", update("rg", { before: rgAt("10.0.0"), releases: [release("10.0.0"), release("9.9.9")] })],
  ["higher than", update("rg", { before: rgAt("10.1.0"), releases: [release("10.1.0", { days: 2 }), release("10.0.0")] })],
];

test.each(CURRENT)("a current version %s the newest eligible one -> no output, no archive requested", (_name, run) => {
  assert.equal(run.status, 0, run.stderr);

  assert.equal(run.stdout, "");

  assert.equal(run.after, run.before);

  assert.deepEqual(run.curl, []);
});

const due = { before: rgAt("9.0.0"), releases: [release("10.0.0")] };

const REFUSED: Array<[string, ReturnType<typeof update>, string]> = [
  ["a hash that differs from the upstream file", update("rg", { ...due, wrong: [RG_ARM64_FILE] }), `::error::rg: arm64: sha256 of ${RG_ARM64_FILE} is ${shaOf(RG_ARM64)}, ${RG_ARM64}.sha256 says ${"0".repeat(64)}\n`],
  ["a checksum file without the entry", update("rg", { ...due, missing: [RG_ARM64_FILE] }), `::error::rg: arm64: ${RG_ARM64}.sha256 has no entry for ${RG_ARM64_FILE} (sha256 ${shaOf(RG_ARM64)})\n`],
  ["a failed archive download", update("rg", { ...due, fail: [RG_AMD64] }), `::error::rg: amd64: download of ${RG_AMD64} failed\n`],
  ["a failed checksum download", update("rg", { ...due, fail: [`${RG_AMD64}.sha256`] }), `::error::rg: amd64: download of ${RG_AMD64}.sha256 failed\n`],
  ["a failed release list", update("rg", { ...due, fail: ["releases"] }), "::error::rg: cannot load the releases of BurntSushi/ripgrep\n"],
  ["a failed node index", update("node", { before: nodeAt("26.9.0"), fail: [NODE_INDEX] }), `::error::node: cannot load ${NODE_INDEX}\n`],
  ["no eligible release", update("rg", { before: rgAt("9.0.0"), releases: [release("10.0.0", { days: 1 })] }), "::error::rg: no eligible release found\n"],
  ["an unknown tool", update("ripgrep"), "::error::ripgrep: unknown tool\n"],
  ["a wrong last line", update("rg", { ...due, before: `${due.before}true\n` }), "last line is not main \"$@\"; refusing to source it\n"],
  ["a missing version line", update("rg", { ...due, before: due.before.replace("readonly PIN_RG_VERSION=", "PIN_RG_VERSION=") }), "no line readonly PIN_RG_VERSION=\"X.Y.Z\"\n"],
];

test.each(REFUSED)("%s -> exit 1 with an ::error::, file unchanged", (_name, run, message) => {
  assert.equal(run.status, 1, `${run.stdout}${run.stderr}`);

  assert.match(run.stderr, /^::error::/m);

  assert.ok(run.stderr.includes(message), run.stderr);

  assert.equal(run.stdout, "");

  assert.equal(run.after, run.before);
});

function mergeOfNeighbours() {
  const dir = mkdtempSync(path.join(box.root, "merge-"));
  const base = setPin(rgAt("9.9.9"), "CBM_VERSION", "0.9.0");

  writeFileSync(path.join(dir, "base"), base);

  writeFileSync(path.join(dir, "rg"), withPins(base, "RG", "10.0.0", RG_AMD64, RG_ARM64));

  writeFileSync(path.join(dir, "cbm"), update("codebase-memory-mcp", { before: base, releases: [release("v0.10.0")] }).after);

  return spawnSync("git", ["merge-file", "-p", "rg", "base", "cbm"], { cwd: dir, encoding: "utf8" });
}

const merged = mergeOfNeighbours();

test("the updates of two neighbouring tools merge without a conflict", () => {
  assert.equal(merged.status, 0, merged.stderr);

  assert.equal(
    merged.stdout,
    withPins(withPins(real, "RG", "10.0.0", RG_AMD64, RG_ARM64), "CBM", "0.10.0", `${CBM_DIR}/codebase-memory-mcp-linux-amd64-portable.tar.gz`, `${CBM_DIR}/codebase-memory-mcp-linux-arm64-portable.tar.gz`),
  );
});
