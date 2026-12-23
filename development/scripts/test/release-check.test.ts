import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { fileURLToPath, URL as NodeURL } from "node:url";
import { test } from "vitest";

const repoFile = (file: string): string => fileURLToPath(new NodeURL(`../../../${file}`, import.meta.url));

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
