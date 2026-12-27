import type { Case, Target, Truth } from "./case.ts";

/** Runs git in the repository that holds the history and returns its output. */
export type Git = (...args: Array<string>) => string;

const COMPANION = /(^|\/)(AGENTS|CLAUDE|README|LICENSE)(\.md)?$|^docs\/|\.md$|_test\.go$|\.test\.ts$|\.bats$|(^|\/)test\/|(^|\/)(package\.json|go\.mod|go\.sum|pnpm-lock\.yaml|pnpm-workspace\.yaml)$/;

const DECLARATIONS = [
  /^func (?:\([^)]*\) )?(?<name>\w+)/,
  /^(?:type|var|const) (?<name>\w+)/,
  /^(?:export )?(?:default )?(?:async )?(?:function|const|class|interface|type) (?<name>\w+)/,
  /^(?<name>\w+)\(\) ?\{/,
];

const lines = (text: string) => text.split("\n").filter((line) => line !== "");

export const isCompanion = (path: string) => COMPANION.test(path);

const declared = (line: string) => {
  for (const pattern of DECLARATIONS) {
    const name = pattern.exec(line)?.groups?.["name"];

    if (name !== undefined) {
      return name;
    }
  }

  return undefined;
};

/** The top-level declarations of a source text with their 1-based line ranges. */
export const declarations = (path: string, source: string) => {
  const rows = source.split("\n");
  const found: Array<Target> = [];

  for (const [index, row] of rows.entries()) {
    const symbol = declared(row);

    if (symbol === undefined) {
      continue;
    }

    const open = /[{([]\s*$/.test(row);
    const length = open ? rows.slice(index + 1).findIndex((next) => /^[})\]]/.test(next)) + 1 : 0;

    found.push({ path, symbol, start: index + 1, end: index + 1 + length });
  }

  return found;
};

/** The old-side line ranges of a zero-context diff; an insertion is the line it follows. */
export const oldRanges = (diff: string) =>
  [...diff.matchAll(/^@@ -(?<start>\d+)(?:,(?<count>\d+))? /gm)].map((match) => {
    const start = Number(match.groups?.["start"]);
    const count = Number(match.groups?.["count"] ?? 1);

    const range: [number, number] = [start, start + Math.max(count, 1) - 1];

    return range;
  });

const targetsOf = (git: Git, task: Case, path: string) => {
  const ranges = oldRanges(git("diff", "-U0", task.base, task.change, "--", path));

  return declarations(path, git("show", `${task.base}:${path}`))
    .filter((target) => ranges.some(([start, end]) => start <= target.end && end >= target.start && !(start === target.end && end === target.end && target.end > target.start)));
};

/** Reads what the change of a case touched. Files the change created cannot be found and do not count, nor does a declaration that only got a new neighbor behind its closing line. */
export const readTruth = (git: Git, task: Case) => {
  const tracked = lines(git("ls-tree", "-r", "--name-only", task.base));
  const changed = lines(git("diff", "--no-renames", "--diff-filter=MD", "--name-only", task.base, task.change));
  const core = changed.filter((path) => !isCompanion(path));

  if (core.length === 0 || core.some((path) => !tracked.includes(path))) {
    throw new Error(`${task.id}: the change touches no source file that existed before, or git does not run at the top level`);
  }

  const truth: Truth = {
    tracked,
    core,
    companion: changed.filter((path) => isCompanion(path)),
    targets: core.flatMap((path) => targetsOf(git, task, path)),
  };

  return truth;
};
