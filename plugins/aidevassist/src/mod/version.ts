/** The oldest binary whose tools this plugin works with. Raise it when the plugin starts to use something newer. */
export const MIN_VERSION = "0.2.0";

/** The oldest binary with the gate catalog, which the option commitCheck needs. */
export const COMMIT_CHECK_MIN_VERSION = "0.3.0";

const NO_VERSION = "the binary does not report a version";

/**
 * Judges the output of `aidevassist version --json`.
 *
 * @param stdout - What the binary printed.
 * @param min - The oldest version that is good enough.
 * @returns What is wrong, or undefined when the version is new enough or a development build.
 */
export const versionProblem = (stdout: string, min: string = MIN_VERSION): string | undefined => {
  const version = readVersion(stdout);
  if (version === "dev") {
    return undefined;
  }

  const have = parts(version);
  if (have === undefined) {
    return NO_VERSION;
  }

  return isOlder(have, parts(min) ?? []) ? `the binary is ${version}, the plugin needs ${min} or newer` : undefined;
};

const readVersion = (stdout: string): string => {
  let answer: unknown;

  try {
    answer = JSON.parse(stdout);
  } catch {
    return "";
  }

  return typeof answer === "object" && answer !== null && "version" in answer && typeof answer.version === "string" ? answer.version : "";
};

const parts = (version: string) => /^(\d+)\.(\d+)\.(\d+)/.exec(version)?.slice(1).map(Number);

const isOlder = (have: ReadonlyArray<number>, want: ReadonlyArray<number>) => {
  const at = want.findIndex((n, i) => have[i] !== n);

  return at >= 0 && (have[at] ?? 0) < (want[at] ?? 0);
};
