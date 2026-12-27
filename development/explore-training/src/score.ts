import type { Target, Truth } from "./case.ts";
import type { Exploration, Found } from "./found.ts";
import type { Score } from "./row.ts";

const BETA_SQUARED = 4;
const CHARS_PER_TOKEN = 4;

const FILE_WEIGHT = 0.7;

const share = (part: number, whole: number) => (whole === 0 ? 1 : part / whole);

const isWord = (text: string, word: string) => new RegExp(`(?<![\\w])${word}(?![\\w])`).test(text);

const pointed = (found: Found, target: Target) => found.locations.some((place) => place.path === target.path && place.start <= target.end && place.end >= target.start);

const named = (found: Found, target: Target) => (found.names === undefined ? found.files.includes(target.path) && isWord(found.text, target.symbol) : isWord(found.names[target.path] ?? "", target.symbol));

const hits = (found: Found, target: Target) => pointed(found, target) || named(found, target);

/**
 * Scores an exploration against the change that solved the task.
 *
 * Recall weighs twice as much as precision: a missed file costs the designer more than a spare one.
 * `total` = 0.7 * F2(core recall, precision) + 0.3 * target recall. Core recall ignores tests and
 * documents, because naming the same documents for every task would raise it without any insight.
 * An exploration without a file scores 0. A change without a known declaration is scored by files.
 * In an answer of explore a name counts only in the evidence of its own file; a prose report is searched as a whole.
 */
export const score = (truth: Truth, { found }: Pick<Exploration, "found">) => {
  const changed = new Set([...truth.core, ...truth.companion]);
  const files = [...new Set(found.files)];
  const correct = files.filter((path) => changed.has(path));
  const coreRecall = share(truth.core.filter((path) => files.includes(path)).length, truth.core.length);
  const precision = files.length === 0 ? 0 : correct.length / files.length;
  const targetRecall = files.length === 0 ? 0 : share(truth.targets.filter((target) => hits(found, target)).length, truth.targets.length);
  const targetRange = files.length === 0 ? 0 : share(truth.targets.filter((target) => pointed(found, target)).length, truth.targets.length);
  const weighted = BETA_SQUARED * precision + coreRecall;
  const fileScore = weighted === 0 ? 0 : ((1 + BETA_SQUARED) * precision * coreRecall) / weighted;

  const result: Score = {
    coreRecall,
    recall: share(correct.length, changed.size),
    precision,
    targetRecall,
    targetRange,
    files: files.length,
    outputTokens: Math.ceil(found.text.length / CHARS_PER_TOKEN),
    total: truth.targets.length === 0 ? fileScore : FILE_WEIGHT * fileScore + (1 - FILE_WEIGHT) * targetRecall,
  };

  return result;
};
