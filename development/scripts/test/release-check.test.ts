import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath, URL as NodeURL } from "node:url";
import { afterAll, test } from "vitest";

const repoFile = (file: string): string => fileURLToPath(new NodeURL(`../../../${file}`, import.meta.url));
const tmp = mkdtempSync(path.join(os.tmpdir(), "release-check-"));
const stubDir = path.join(tmp, "bin");

afterAll(() => rmSync(tmp, { recursive: true, force: true }));

const FILES = ["aidevassist_linux_amd64.tar.gz", "aidevassist_linux_arm64.tar.gz", "checksums.txt", "install.sh"];

const GH_STUB = [
  "#!/usr/bin/env bash",
  "set -euo pipefail",
  "echo \"$*\" >>\"$STUB_DIR/gh.log\"",
  "case \"$1 $2\" in",
  "  \"release view\")",
  "    [ -n \"$STUB_LATEST\" ] || exit 1",
  "    echo \"$STUB_LATEST\"",
  "    ;;",
  "  \"release download\")",
  "    [ \"$STUB_DOWNLOAD\" = ok ] || exit 1",
  "    while [ \"$1\" != --dir ]; do shift; done",
  "    mkdir -p \"$2\"",
  `    (cd "$2" && touch ${FILES.join(" ")})`,
  "    ;;",
  "  \"attestation verify\") [ \"${3##*/}\" != \"$STUB_UNATTESTED\" ] ;;",
  "  *) exit 2 ;;",
  "esac",
  "",
].join("\n");

const CURL_STUB = [
  "#!/usr/bin/env bash",
  "echo \"$*\" >>\"$STUB_DIR/curl.log\"",
  "exit 22",
  "",
].join("\n");

const OK_STUB = "#!/usr/bin/env bash\nexit 0\n";

mkdirSync(stubDir);

for (const [name, content] of Object.entries({ gh: GH_STUB, curl: CURL_STUB, systemctl: OK_STUB, journalctl: OK_STUB })) {
  const file = path.join(stubDir, name);

  writeFileSync(file, content);

  chmodSync(file, 0o755);
}

type Stubs = { latest?: string; download?: string; unattested?: string };

const logLines = (file: string): Array<string> => existsSync(file) ? readFileSync(file, "utf8").trim().split("\n") : [];

function releaseCheck(version: string, { latest = "", download = "ok", unattested = "" }: Stubs = {}) {
  const dir = mkdtempSync(path.join(tmp, "case-"));

  const r = spawnSync("bash", [repoFile(".github/scripts/release-check.sh"), version], {
    cwd: dir,
    env: {
      ...process.env,
      CI: "true",
      HOME: dir,
      TMPDIR: dir,
      PATH: `${stubDir}:${process.env.PATH ?? ""}`,
      STUB_DIR: dir,
      STUB_LATEST: latest,
      STUB_DOWNLOAD: download,
      STUB_UNATTESTED: unattested,
    },
    encoding: "utf8",
  });

  return {
    status: r.status,
    output: `${r.stdout}${r.stderr}`,
    gh: logLines(path.join(dir, "gh.log")).map((line) => line.replace(/\S*\/release\b(?=\/| |$)\/?/, "")),
    curl: logLines(path.join(dir, "curl.log")),
  };
}

const VIEW = "release view --repo kwitsch/aidevassist --json tagName --jq .tagName";
const INSTALL = ["-fsSL https://github.com/kwitsch/aidevassist/releases/latest/download/install.sh"];
const downloadOf = (tag: string): string => `release download ${tag} --repo kwitsch/aidevassist --dir `;
const verifyOf = (file: string, tag: string): string => `attestation verify ${file} --repo kwitsch/aidevassist --signer-workflow kwitsch/aidevassist/.github/workflows/binary-release.yml --source-ref refs/tags/${tag}`;

const attested = releaseCheck("v0.2.1");
const resolved = releaseCheck("latest", { latest: "v0.10.0" });
const invalid = releaseCheck("v0.2.1", { unattested: "checksums.txt" });
const undownloadable = releaseCheck("v0.2.1", { download: "broken" });
const old = releaseCheck("v0.2.0");
const unresolved = releaseCheck("latest");
const noVersion = releaseCheck("latest", { latest: "nightly" });

test("binary-release.yml attests dist/* with a pinned action after the build and before the release", () => {
  const workflow = readFileSync(repoFile(".github/workflows/binary-release.yml"), "utf8");
  const build = workflow.indexOf("- name: Build archives");
  const attest = workflow.search(/uses: actions\/attest@[0-9a-f]{40}\b.*\n +with:\n +subject-path: dist\/\*\n/);
  const publish = workflow.indexOf("- name: Create the GitHub release");

  assert.notEqual(attest, -1, "no attest step pinned by commit SHA for dist/*");

  assert.ok(build !== -1 && build < attest, "the attest step must follow the build");

  assert.ok(attest < publish, "the attest step must precede the release");

  assert.match(workflow, /^ {2}release:\n {4}runs-on: ubuntu-latest\n {4}permissions:\n {6}contents: write\n {6}id-token: write\n {6}attestations: write\n/m);

  assert.match(workflow, /^ {2}check:\n {4}needs: release\n {4}permissions:\n {6}contents: read\n {6}attestations: read\n/m);
});

test("every action of the workflow that signs is pinned by commit SHA", () => {
  const uses = [...readFileSync(repoFile(".github/workflows/binary-release.yml"), "utf8").matchAll(/uses: (\S+)/g)].map((m) => m[1] ?? "");
  const actions = uses.filter((name) => !name.startsWith("./"));

  assert.ok(actions.length >= 3, uses.join(", "));

  assert.deepEqual(actions.filter((name) => !/@[0-9a-f]{40}$/.test(name)), []);
});

test("release-check.yml may read attestations and hands the script a token", () => {
  const workflow = readFileSync(repoFile(".github/workflows/release-check.yml"), "utf8");

  assert.match(workflow, /^permissions:\n {2}contents: read\n {2}attestations: read\n/m);

  assert.match(workflow, /GH_TOKEN: \$\{\{ github\.token \}\}\n(?: {10}.*\n)* {8}run: bash \.github\/scripts\/release-check\.sh/);
});

test("a tag after the last unattested release -> every file is verified, then the installation starts", () => {
  assert.equal(attested.status, 1, attested.output);

  assert.deepEqual(attested.gh, [downloadOf("v0.2.1"), ...FILES.map((file) => verifyOf(file, "v0.2.1"))]);

  assert.deepEqual(attested.curl, INSTALL);

  assert.match(attested.output, /^release check: install failed$/m);
});

test("latest -> resolved to its tag, which is compared as a version and bound as source ref", () => {
  assert.equal(resolved.status, 1, resolved.output);

  assert.deepEqual(resolved.gh, [VIEW, downloadOf("v0.10.0"), ...FILES.map((file) => verifyOf(file, "v0.10.0"))]);

  assert.deepEqual(resolved.curl, INSTALL);
});

test("a file without a valid attestation -> the message names file and tag, nothing is installed", () => {
  assert.equal(invalid.status, 1, invalid.output);

  assert.match(invalid.output, /^release check: checksums\.txt of v0\.2\.1 has no valid attestation$/m);

  assert.deepEqual(invalid.curl, []);
});

test("a failed download -> a message, nothing is verified or installed", () => {
  assert.equal(undownloadable.status, 1, undownloadable.output);

  assert.match(undownloadable.output, /^release check: cannot download the files of v0\.2\.1$/m);

  assert.deepEqual(undownloadable.gh, [downloadOf("v0.2.1")]);

  assert.deepEqual(undownloadable.curl, []);
});

test("the last unattested release -> skipped with a message, the installation starts", () => {
  assert.equal(old.status, 1, old.output);

  assert.match(old.output, /^skipped: v0\.2\.0 was released before attestations$/m);

  assert.deepEqual(old.gh, []);

  assert.deepEqual(old.curl, INSTALL);
});

test("latest cannot be resolved -> a message, nothing is downloaded or installed", () => {
  assert.equal(unresolved.status, 1, unresolved.output);

  assert.match(unresolved.output, /^release check: cannot resolve the latest release$/m);

  assert.deepEqual(unresolved.gh, [VIEW]);

  assert.deepEqual(unresolved.curl, []);
});

test("a tag that is no version -> fails instead of skipping the verification", () => {
  assert.equal(noVersion.status, 1, noVersion.output);

  assert.match(noVersion.output, /^release check: nightly is no release version$/m);

  assert.deepEqual(noVersion.curl, []);
});
