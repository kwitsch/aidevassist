const COMMIT_COMMAND = /\bgit\b[^;|&\n]*\bcommit\b/;
const SUMMARY = /^\[[^\n]*?\b([0-9a-f]{7,40})\] /gm;
const ERROR_CODE = /^aidevassist cli gate: (bad_request|config|protocol|scope|internal|upstream): /;
const MAX_TEXT = 8000;
const MAX_MESSAGE = 2000;
// The header of a file with a long path takes about 250 characters; the rest is room for changed lines.
const MIN_SHARE = 400;
const COMBINED = /^diff --(?:cc|combined) /;
const CUT = "\n[cut]\n";

/**
 * The abbreviated hash of the last commit a Bash call reported.
 *
 * @param command - The command that ran.
 * @param output - What it printed.
 * @returns The hash, or undefined when the command made no commit or printed no summary line.
 */
export const commitIn = (command: string, output: unknown): string | undefined => {
  if (typeof output !== "string" || !COMMIT_COMMAND.test(command)) {
    return undefined;
  }

  return [...output.matchAll(SUMMARY)].at(-1)?.[1];
};

/**
 * Arguments of git that print message, NUL, diff of a commit. The flags keep the configuration of a repository from
 * running programs or adding text.
 *
 * @param sha - The hash of the commit.
 * @returns The command and its arguments.
 */
export const showArgs = (sha: string): ReadonlyArray<string> => ["git", "show", "--no-color", "--no-ext-diff", "--no-textconv", "--no-show-signature", "--format=%B%x00", sha];

/**
 * The JSON input of `cli gate`. A long text is cut, because the decision model takes longer for a longer text (docs/llm-endpoints.md).
 *
 * @param shown - What git printed for `showArgs`.
 * @returns The input, or undefined when message or diff is empty or the commit is a merge: git shows only the resolved conflicts of a merge.
 */
export const gateInput = (shown: string): string | undefined => {
  const end = shown.indexOf("\u0000");
  const message = shown.slice(0, Math.max(end, 0)).trim();
  const diff = shown.slice(end + 1).trim();

  if (message === "" || diff === "" || COMBINED.test(diff)) {
    return undefined;
  }

  const head = `Commit message:\n${cut(message, MAX_MESSAGE)}\n\nDiff:\n`;

  return JSON.stringify({ catalog: "commit-message-matches-diff", text: head + cutDiff(diff, MAX_TEXT - head.length) });
};

/**
 * Why `cli gate` failed, in fixed words: stderr can quote the commit, so only a known error code is taken from it.
 *
 * @param exitCode - The exit code of the CLI.
 * @param stderr - What the CLI printed to stderr.
 * @returns The reason, free of text of the commit.
 */
export const gateFailure = (exitCode: number, stderr: string): string => {
  const code = ERROR_CODE.exec(stderr)?.[1];

  return `cli gate exited with ${exitCode}${code === undefined ? "" : ` (${code})`}`;
};

/**
 * The note for a rejected verdict. It throws when the answer has no known verdict.
 *
 * @param sha - The hash of the commit.
 * @param stdout - What `cli gate` printed.
 * @returns The note, or undefined for any other verdict.
 */
export const rejection = (sha: string, stdout: string): string | undefined => {
  const { verdict, p } = readAnswer(stdout);

  if (verdict === "accept" || verdict === "uncertain") {
    return undefined;
  }

  if (verdict !== "reject") {
    throw new Error("the answer has no known verdict");
  }

  const match = typeof p === "number" ? ` (probability of a match ${p.toFixed(2)})` : "";

  return `Commit check of the aidevassist plugin: the decision model found the message of commit ${sha} to be about another change than its diff${match}. Compare the two. If the message is wrong and the commit is not pushed, amend it; otherwise go on. The check reads only the start of long diffs and can be wrong.`;
};

const readAnswer = (stdout: string) => {
  const answer: unknown = JSON.parse(stdout);

  if (typeof answer !== "object" || answer === null) {
    throw new Error("the answer is not an object");
  }

  return { verdict: "verdict" in answer ? answer.verdict : undefined, p: "p" in answer ? answer.p : undefined };
};

const cut = (text: string, max: number) => text.length <= max ? text : text.slice(0, max - CUT.length) + CUT;

const cutDiff = (diff: string, room: number) => {
  if (diff.length <= room) {
    return diff;
  }

  const files = diff.split(/^(?=diff --git )/m).slice(0, Math.floor(room / MIN_SHARE));
  const share = Math.floor(room / files.length);

  return files.map((file) => cut(file, share)).join("");
};
