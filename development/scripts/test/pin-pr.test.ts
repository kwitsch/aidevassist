import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import path from "node:path";
import { afterAll, test } from "vitest";
import { release, repoFile, sandbox, setPin } from "./support/pin-scripts.test-utils.ts";

const box = sandbox("pin-pr-");
const script = repoFile(".github/scripts/pin-pr.sh");
const real = readFileSync(repoFile("install/install.sh"), "utf8");
const cbmAt = (version: string) => setPin(real, "CBM_VERSION", version);

afterAll(() => rmSync(box.root, { recursive: true, force: true }));

const FOREIGN = { GIT_AUTHOR_NAME: "Somebody", GIT_AUTHOR_EMAIL: "somebody@example.com", GIT_COMMITTER_NAME: "Somebody", GIT_COMMITTER_EMAIL: "somebody@example.com" };

type Files = Array<[string, string]>;

type Fixtures = Parameters<typeof box.prepare>[1];

function project() {
  const dir = mkdtempSync(path.join(box.root, "case-"));
  const work = path.join(dir, "work");
  const tmp = path.join(dir, "tmp");
  const origin = path.join(dir, "origin.git");
  const env = box.env(dir, { ...FOREIGN, GIT_CONFIG_GLOBAL: "/dev/null", GIT_CONFIG_NOSYSTEM: "1", GITHUB_REPOSITORY: "octo/demo", GH_TOKEN: "stub", TMPDIR: tmp });

  mkdirSync(path.join(work, "install"), { recursive: true });

  mkdirSync(tmp);

  function git(...args: Array<string>) {
    const r = spawnSync("git", args, { cwd: work, env, encoding: "utf8" });

    assert.equal(r.status, 0, `git ${args.join(" ")}: ${r.stderr}`);

    return r.stdout.trim();
  }

  function commit(message: string, files: Files) {
    for (const [file, content] of files) {
      writeFileSync(path.join(work, file), content);
    }

    git("add", "-A");

    git("commit", "-q", "-m", message);
  }

  function pushBranch(branch: string, commits: Array<[string, Files]>) {
    git("checkout", "-q", "-b", branch);

    for (const [message, files] of commits) {
      commit(message, files);
    }

    git("push", "-q", "origin", branch);

    git("checkout", "-q", "main");

    git("branch", "-q", "-D", branch);
  }

  const tip = (branch: string) => git("ls-remote", "origin", `refs/heads/${branch}`).split("\t")[0];
  const inOrigin = (...args: Array<string>) => git("--git-dir", origin, ...args);

  function run(fixtures: Fixtures) {
    box.prepare(dir, fixtures);

    const r = spawnSync("bash", [script, "codebase-memory-mcp"], { cwd: work, env, encoding: "utf8" });
    const calls = box.calls(dir);

    return {
      status: r.status,
      output: `${r.stdout}${r.stderr}`,
      calls,
      writes: calls.map((call) => call.filter((arg) => !arg.includes("\n")).join(" ")).filter((line) => !line.startsWith("pr list ") && !line.includes("/releases?")),
      body: calls.flat().find((arg) => arg.includes("\n")) ?? "",
      branches: inOrigin("for-each-ref", "--format=%(refname:short)", "refs/heads").split("\n"),
      leftovers: [...readdirSync(tmp), ...git("worktree", "list", "--porcelain").split("\n").filter((line) => line.startsWith("worktree ")).slice(1)],
    };
  }

  git("init", "-q", "--bare", "-b", "main", origin);

  git("init", "-q", "-b", "main");

  git("remote", "add", "origin", origin);

  commit("base", [["install/install.sh", cbmAt("9.0.0")], ["README.md", "demo\n"]]);

  git("push", "-q", "origin", "main");

  return { run, tip, inOrigin, pushBranch };
}

const titleOf = (headRefName: string) => `Installer: update the codebase-memory-mcp pin to ${headRefName.replace("pins/codebase-memory-mcp-", "")}`;
const pull = (headRefName: string, state: string, isCrossRepository = false, title = titleOf(headRefName)) => ({ number: 7, headRefName, isCrossRepository, state, title });

const RELEASES = [release("v10.0.0")];
const BRANCH = "pins/codebase-memory-mcp-10.0.0";
const OLDER = "pins/codebase-memory-mcp-9.5.0";
const TITLE = "Installer: update the codebase-memory-mcp pin to 10.0.0";
const createCall = (branch: string, title: string) => `pr create --base main --head ${branch} --title ${title} --body`;
const dispatches = (branch: string) => [`workflow run pr.yml --ref ${branch}`, `workflow run pins.yml --ref ${branch}`];
const SUBJECTS = "--format=%s";

const freshProject = project();
const fresh = freshProject.run({ releases: RELEASES });
const freshCommits = freshProject.inOrigin("log", "--format=%an|%ae|%cn|%ce|%s", `main..${BRANCH}`);
const freshFiles = freshProject.inOrigin("diff", "--name-only", "main", BRANCH);

const olderProject = project();

olderProject.pushBranch(OLDER, [["first", [["install/install.sh", cbmAt("9.5.0")]]], ["note", [["notes.md", "kept\n"]]]]);

const older = olderProject.run({ releases: RELEASES, prs: [pull(OLDER, "OPEN")] });
const olderCommits = olderProject.inOrigin("log", SUBJECTS, `main..${OLDER}`);
const olderFile = olderProject.inOrigin("show", `${OLDER}:install/install.sh`);

const currentProject = project();

currentProject.pushBranch(BRANCH, [["first", [["install/install.sh", cbmAt("10.0.0")]]]]);

const currentTip = currentProject.tip(BRANCH);
const current = currentProject.run({ releases: RELEASES, prs: [pull(BRANCH, "OPEN")] });
const currentTipAfter = currentProject.tip(BRANCH);

const forkOpen = project().run({ releases: RELEASES, prs: [pull(BRANCH, "OPEN", true)] });
const forkClosed = project().run({ releases: RELEASES, prs: [pull(BRANCH, "CLOSED", true)] });
const closed = project().run({ releases: RELEASES, prs: [pull(BRANCH, "CLOSED")] });
const afterClosed = project().run({ releases: [release("v10.1.0"), ...RELEASES], prs: [pull(BRANCH, "CLOSED")] });

const closedAfterUpdate = project().run({ releases: RELEASES, prs: [pull(OLDER, "CLOSED", false, TITLE)] });
const merged = project().run({ releases: RELEASES, prs: [pull(OLDER, "MERGED", false, TITLE)] });

const interruptedProject = project();

interruptedProject.pushBranch(OLDER, [["first", [["install/install.sh", cbmAt("9.5.0")]]]]);

const interruptedTip = interruptedProject.tip(OLDER);
const interrupted = interruptedProject.run({ releases: RELEASES, prs: [pull(OLDER, "OPEN")], fail: ["api --method PATCH"] });
const interruptedTipAfter = interruptedProject.tip(OLDER);
const repaired = interruptedProject.run({ releases: RELEASES, prs: [pull(OLDER, "OPEN")] });
const repairedCommits = interruptedProject.inOrigin("log", SUBJECTS, `main..${OLDER}`);

const refusedProject = project();
const refused = refusedProject.run({ releases: RELEASES, fail: ["pr create"] });
const refusedTip = refusedProject.tip(BRANCH);
const retried = refusedProject.run({ releases: RELEASES });
const retriedTip = refusedProject.tip(BRANCH);

const staleProject = project();

staleProject.pushBranch(BRANCH, [["first", [["install/install.sh", cbmAt("10.0.0")]]]]);

const staleTip = staleProject.tip(BRANCH);
const stale = staleProject.run({ releases: RELEASES });
const staleTipAfter = staleProject.tip(BRANCH);

const firstDispatchFails = project().run({ releases: RELEASES, fail: ["pr.yml"] });
const bothDispatchesFail = project().run({ releases: RELEASES, fail: ["pr.yml", "pins.yml"] });
const updateFails = project().run({ releases: RELEASES, fail: ["releases"] });

const RUNS = [fresh, older, current, forkOpen, forkClosed, closed, afterClosed, refused, retried, firstDispatchFails, bothDispatchesFail, updateFails, closedAfterUpdate, merged, interrupted, repaired, stale];

test("no pull request -> one commit on a new branch, a pull request and both dispatches", () => {
  assert.equal(fresh.status, 0, fresh.output);

  assert.deepEqual(fresh.branches, ["main", BRANCH]);

  assert.equal(freshFiles, "install/install.sh");

  assert.deepEqual(fresh.writes, [createCall(BRANCH, TITLE), ...dispatches(BRANCH)]);
});

test("the commit belongs to github-actions[bot], whatever identity the environment holds", () => {
  const bot = "github-actions[bot]|41898282+github-actions[bot]@users.noreply.github.com";

  assert.equal(freshCommits, `${bot}|${bot}|${TITLE}`);
});

test("the pull request body names version, release page, hash check, review steps and the way to start missing checks", () => {
  assert.ok(fresh.body.includes("https://github.com/DeusData/codebase-memory-mcp/releases/tag/v10.0.0"), fresh.body);

  assert.match(fresh.body, /`codebase-memory-mcp`.*10\.0\.0/);

  assert.match(fresh.body, /match the upstream checksum file/);

  assert.match(fresh.body, /release notes/);

  assert.match(fresh.body, /`codebase-memory-mcp`.*`explore`/);

  assert.match(fresh.body, /no auto-merge/);

  assert.match(fresh.body, /`workflow_dispatch`.*close and reopen/);
});

test("an open pull request with an older version -> commit on top of its head, title and body edited, both dispatches", () => {
  assert.equal(older.status, 0, older.output);

  assert.equal(olderCommits, `${TITLE}\nnote\nfirst`);

  assert.match(olderFile, /^readonly PIN_CBM_VERSION="10\.0\.0"$/m);

  assert.deepEqual(older.branches, ["main", OLDER]);

  assert.deepEqual(older.writes, [`api --method PATCH repos/octo/demo/pulls/7 -f title=${TITLE} -f`, ...dispatches(OLDER)]);

  assert.match(older.body, /^body=/);
});

test("an open pull request that is current -> no push, edit or dispatch", () => {
  assert.equal(current.status, 0, current.output);

  assert.match(current.output, /^codebase-memory-mcp: up to date$/m);

  assert.equal(currentTipAfter, currentTip);

  assert.deepEqual(current.writes, []);
});

test.each([["open", forkOpen], ["closed", forkClosed]] as const)("an %s fork pull request with the same head name is ignored", (_state, run) => {
  assert.equal(run.status, 0, run.output);

  assert.deepEqual(run.writes, [createCall(BRANCH, TITLE), ...dispatches(BRANCH)]);
});

test("a closed pull request of the same version -> notice, nothing pushed or opened", () => {
  assert.equal(closed.status, 0, closed.output);

  assert.match(closed.output, /^::notice::codebase-memory-mcp 10\.0\.0: pull request was closed without a merge, not opened again$/m);

  assert.deepEqual(closed.branches, ["main"]);

  assert.deepEqual(closed.writes, []);
});

test("a closed pull request that was updated to the version from an older branch -> notice, nothing pushed or opened", () => {
  assert.equal(closedAfterUpdate.status, 0, closedAfterUpdate.output);

  assert.match(closedAfterUpdate.output, /^::notice::codebase-memory-mcp 10\.0\.0: pull request was closed without a merge, not opened again$/m);

  assert.deepEqual(closedAfterUpdate.branches, ["main"]);

  assert.deepEqual(closedAfterUpdate.writes, []);
});

test("a merged pull request does not reject its version", () => {
  assert.equal(merged.status, 0, merged.output);

  assert.deepEqual(merged.writes, [createCall(BRANCH, TITLE), ...dispatches(BRANCH)]);
});

test("a refused edit -> exit 1, nothing pushed; the next run pushes, edits and dispatches", () => {
  assert.equal(interrupted.status, 1, interrupted.output);

  assert.match(interrupted.output, /^::error::codebase-memory-mcp: cannot edit pull request 7$/m);

  assert.equal(interruptedTipAfter, interruptedTip);

  assert.equal(repaired.status, 0, repaired.output);

  assert.equal(repairedCommits, `${TITLE}\nfirst`);

  assert.deepEqual(repaired.writes, [`api --method PATCH repos/octo/demo/pulls/7 -f title=${TITLE} -f`, ...dispatches(OLDER)]);
});

test("a newer version than the closed one -> a new pull request", () => {
  assert.equal(afterClosed.status, 0, afterClosed.output);

  assert.deepEqual(afterClosed.writes, [createCall("pins/codebase-memory-mcp-10.1.0", "Installer: update the codebase-memory-mcp pin to 10.1.0"), ...dispatches("pins/codebase-memory-mcp-10.1.0")]);
});

test("a refused creation -> exit 1 with the compare link, no dispatch; the next run opens it without a second push", () => {
  assert.equal(refused.status, 1, refused.output);

  assert.ok(refused.output.includes("::error::codebase-memory-mcp: cannot open the pull request; open it by hand: https://github.com/octo/demo/compare/main...pins/codebase-memory-mcp-10.0.0?expand=1 (or allow GitHub Actions to create pull requests in the repository settings)"), refused.output);

  assert.deepEqual(refused.writes, [createCall(BRANCH, TITLE)]);

  assert.equal(retried.status, 0, retried.output);

  assert.deepEqual(retried.writes, [createCall(BRANCH, TITLE), ...dispatches(BRANCH)]);

  assert.notEqual(refusedTip, "");

  assert.equal(retriedTip, refusedTip);
});

test("a leftover branch with other hashes -> exit 1, nothing pushed or opened", () => {
  assert.equal(stale.status, 1, stale.output);

  assert.match(stale.output, /^::error::codebase-memory-mcp: the branch pins\/codebase-memory-mcp-10\.0\.0 of an earlier run holds other hashes than the release has now; look into it, then delete the branch$/m);

  assert.deepEqual(stale.writes, []);

  assert.equal(staleTipAfter, staleTip);
});

test("a failed dispatch -> exit 1, the other workflow is still tried, every failed one is named", () => {
  assert.equal(firstDispatchFails.status, 1, firstDispatchFails.output);

  assert.deepEqual(firstDispatchFails.writes, [createCall(BRANCH, TITLE), ...dispatches(BRANCH)]);

  assert.match(firstDispatchFails.output, /^::error::codebase-memory-mcp: cannot start pr\.yml on /m);

  assert.equal(bothDispatchesFail.status, 1, bothDispatchesFail.output);

  assert.match(bothDispatchesFail.output, /^::error::codebase-memory-mcp: cannot start pr\.yml pins\.yml on /m);
});

test("a failed update -> exit 1, nothing pushed or opened", () => {
  assert.equal(updateFails.status, 1, updateFails.output);

  assert.match(updateFails.output, /^::error::codebase-memory-mcp: cannot load the releases of DeusData\/codebase-memory-mcp$/m);

  assert.deepEqual(updateFails.branches, ["main"]);

  assert.deepEqual(updateFails.writes, []);
});

test("every run removes its worktree and temporary files", () => {
  assert.deepEqual(RUNS.flatMap((run) => run.leftovers), []);
});

test("no call merges a pull request or enables auto-merge, the script never forces", () => {
  for (const call of RUNS.flatMap((run) => run.calls)) {
    assert.notEqual(call.slice(0, 2).join(" "), "pr merge");

    assert.doesNotMatch(call.filter((arg) => !arg.includes("\n")).join(" "), /--auto\b|auto.?merge/i);
  }

  assert.doesNotMatch(readFileSync(script, "utf8"), /--force|pr merge/);
});

const workflow = (name: string) => readFileSync(repoFile(`.github/workflows/${name}`), "utf8");

test("pin-update.yml has one matrix job per installable tool of install.sh", () => {
  const installable = [...real.matchAll(/^ {2}"([^|"]+)\|[^|"]+\|yes"$/gm)].map((match) => match[1]);
  const matrix = /^ {8}tool: \[([^\]]+)\]$/m.exec(workflow("pin-update.yml"))?.[1]?.split(", ") ?? [];

  assert.equal(installable.length, 2);

  assert.equal(matrix.length, installable.length);

  assert.deepEqual(new Set(matrix), new Set(installable));
});

test("pin-update.yml reads by default, its job has exactly three write permissions and no secret", () => {
  const text = workflow("pin-update.yml");
  const granted = /^ {4}permissions:\n((?: {6}\S.*\n)+)/m.exec(text)?.[1] ?? "";

  assert.match(text, /^permissions:\n {2}contents: read\n\njobs:$/m);

  assert.deepEqual(granted.trimEnd().split("\n").map((line) => line.replace(/ #.*$/, "").trim()), ["contents: write", "pull-requests: write", "actions: write"]);

  assert.equal([...text.matchAll(/permissions:/g)].length, 2);

  assert.doesNotMatch(text, /secrets\b|RELEASE_TOKEN/);

  assert.match(text, /^ {4}if: github\.ref == 'refs\/heads\/main'$/m);

  assert.match(text, /^ {8}run: bash \.github\/scripts\/pin-pr\.sh "\$TOOL"$/m);
});

test("pr.yml can be dispatched and takes the base branch from one fallback expression", () => {
  const text = workflow("pr.yml");

  assert.match(text, /^on:\n {2}pull_request:\n {2}workflow_dispatch:$/m);

  assert.match(text, /^env:\n(?: {2}#.*\n)* {2}BASE: \$\{\{ github\.base_ref \|\| 'main' \}\}$/m);

  assert.equal([...text.matchAll(/github\.base_ref/g)].length, 1);

  assert.equal([...text.matchAll(/^ *BASE:/gm)].length, 1);

  assert.match(text, /&& env\.BASE == 'main'$/m);

  assert.match(text, /^ {2}changed-plugins:$/m);
});

test("dependabot-automerge.yml leaves updates of Betterleaks to a person", () => {
  const text = workflow("dependabot-automerge.yml");

  assert.match(text, /^ {6}- if: .*&& !contains\(steps\.meta\.outputs\.dependency-names, 'github\.com\/betterleaks\/betterleaks'\)\n {8}run: gh pr merge /m);

  assert.equal([...text.matchAll(/gh pr merge/g)].length, 1);
});
