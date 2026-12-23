import { describe, expect, test } from "vitest";
import { COMMIT_CHECK_MIN_VERSION, MIN_VERSION, versionProblem } from "./version.ts";

const answer = (version: unknown): string => JSON.stringify({ version, commit: "abc", protocol: 1 });

describe("versionProblem", () => {
  test.each([MIN_VERSION, "0.2.1", "0.3.0", "0.10.0", "1.0.0", "dev"])("%s is good enough", (version) => {
    expect(versionProblem(answer(version))).toBeUndefined();
  });

  test.each(["0.1.2", "0.0.10"])("%s is too old", (version) => {
    expect(versionProblem(answer(version))).toBe(`the binary is ${version}, the plugin needs ${MIN_VERSION} or newer`);
  });

  test("0.2.0 is good enough by default and too old for the commit check", () => {
    expect(versionProblem(answer("0.2.0"))).toBeUndefined();
    expect(versionProblem(answer("0.2.0"), COMMIT_CHECK_MIN_VERSION)).toBe("the binary is 0.2.0, the plugin needs 0.3.0 or newer");
  });

  test.each(["0.3.0", "0.3.1", "1.0.0", "dev"])("%s is good enough for the commit check", (version) => {
    expect(versionProblem(answer(version), COMMIT_CHECK_MIN_VERSION)).toBeUndefined();
  });

  test.each(["", "aidevassist 0.1.0", "null", "[]", answer(undefined), answer(1), answer("one")])("%j is no version", (stdout) => {
    expect(versionProblem(stdout)).toBe("the binary does not report a version");
  });
});
