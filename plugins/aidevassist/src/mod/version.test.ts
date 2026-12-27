import { describe, expect, test } from "vitest";
import { MIN_VERSION, versionProblem } from "./version.ts";

const answer = (version: unknown): string => JSON.stringify({ version, commit: "abc", protocol: 1 });

describe("versionProblem", () => {
  test.each(["0.4.0", "0.4.1", "0.10.0", "1.0.0", "dev"])("%s is good enough", (version) => {
    expect(versionProblem(answer(version))).toBeUndefined();
  });

  test.each(["0.3.0", "0.3.1", "0.2.0", "0.0.10"])("%s is too old", (version) => {
    expect(versionProblem(answer(version))).toBe(`the binary is ${version}, the plugin needs ${MIN_VERSION} or newer`);
  });

  test.each(["", "aidevassist 0.1.0", "null", "[]", answer(undefined), answer(1), answer("one")])("%j is no version", (stdout) => {
    expect(versionProblem(stdout)).toBe("the binary does not report a version");
  });
});
