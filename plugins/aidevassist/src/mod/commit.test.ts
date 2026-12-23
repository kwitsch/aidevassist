import { describe, expect, test } from "vitest";
import { commitIn, gateFailure, gateInput, rejection, showArgs } from "./commit.ts";

const DIFF = "diff --git a/a.txt b/a.txt\n+one";
const shown = (message: string, diff: string) => `${message}\n\u0000\n\n${diff}\n`;
const textOf = (input: string | undefined): string => JSON.parse(input ?? "{}").text;
const fileDiff = (path: string, body: string) => `diff --git a/${path} b/${path}\n+${body}\n`;

describe("commitIn", () => {
  test.each([
    ["git commit -m x", "[main 1a2b3c4] Subject\n 1 file changed", "1a2b3c4"],
    ["git commit -m x", "[main (root-commit) 1a2b3c4] Subject", "1a2b3c4"],
    ["git commit -m x", "[detached HEAD 1a2b3c4] Subject", "1a2b3c4"],
    ["git add a && git -C x commit -m x", "[feature/a-b 1a2b3c4d5e] Subject", "1a2b3c4d5e"],
    ["git commit -m a; git commit -m b", "[main 1a2b3c4] a\n 1 file changed\n[main 5d6e7f8] b", "5d6e7f8"],
    ["git commit -m x && git push", "Exit code 1\n[main 1a2b3c4] Subject\nrejected", "1a2b3c4"],
  ])("%j with %j reports a commit", (command, output, sha) => {
    expect(commitIn(command, output)).toBe(sha);
  });

  test.each([
    ["git commit -q -m x", ""],
    ["git commit -q -m x && git log --oneline -1", "1a2b3c4 Subject"],
    ["git log -1", "[main 1a2b3c4] Subject"],
    ["git status; echo commit", "[main 1a2b3c4] Subject"],
    ["git commit -m x", undefined],
    ["git commit -m x", { stdout: "[main 1a2b3c4] Subject" }],
  ])("%j with %j reports none", (command, output) => {
    expect(commitIn(command, output)).toBeUndefined();
  });
});

test("showArgs keeps the repository's configuration out of the output", () => {
  expect(showArgs("1a2b3c4")).toEqual(["git", "show", "--no-color", "--no-ext-diff", "--no-textconv", "--no-show-signature", "--format=%B%x00", "1a2b3c4"]);
});

describe("gateInput", () => {
  test("a small commit is sent whole", () => {
    expect(gateInput(shown("Add a file", DIFF))).toBe(JSON.stringify({ catalog: "commit-message-matches-diff", text: `Commit message:\nAdd a file\n\nDiff:\n${DIFF}` }));
  });

  test("the text is split at the first NUL", () => {
    expect(textOf(gateInput(shown("Add a file", "+a\u0000b")))).toBe("Commit message:\nAdd a file\n\nDiff:\n+a\u0000b");
  });

  test("a long message is cut", () => {
    expect(textOf(gateInput(shown("m".repeat(3000), DIFF)))).toBe(`Commit message:\n${"m".repeat(1993)}\n[cut]\n\n\nDiff:\n${DIFF}`);
  });

  test("a large first file leaves the second one visible", () => {
    const text = textOf(gateInput(shown("Add a constant", fileDiff("pnpm-lock.yaml", "x".repeat(20_000)) + fileDiff("src/a.ts", "const a = 1;"))));

    expect(text.length).toBeLessThanOrEqual(8000);
    expect(text).toContain("diff --git a/pnpm-lock.yaml");
    expect(text).toContain("\n[cut]\n");
    expect(text).toContain("diff --git a/src/a.ts b/src/a.ts\n+const a = 1;");
  });

  test("one large file fills the text exactly", () => {
    expect(textOf(gateInput(shown("Add a file", fileDiff("a.txt", "x".repeat(20_000)))))).toHaveLength(8000);
  });

  test("of many files with long paths as many are sent as fit with their changed lines", () => {
    const files = Array.from({ length: 60 }, (_, i) => {
      const path = `services/aidevassist/internal/daemon/file_${i}.go`;

      return `diff --git a/${path} b/${path}\nindex 1a2b3c4..5d6e7f8 100644\n--- a/${path}\n+++ b/${path}\n@@ -10,3 +10,3 @@ func f() {\n-old${i}\n+new${i}\n${" context\n".repeat(50)}`;
    });

    const text = textOf(gateInput(shown("Change files", files.join(""))));
    const sent = text.split("diff --git ").slice(1);

    expect(text.length).toBeLessThanOrEqual(8000);
    expect(sent).toHaveLength(19);
    expect(sent.every((file, i) => file.includes(`\n+new${i}\n`))).toBe(true);
  });

  test.each(["diff --cc a.txt\n++one", "diff --combined a.txt\n++one"])("the combined diff of a merge, %j, gives nothing to ask", (diff) => {
    expect(gateInput(shown("Merge branch 'x'", diff))).toBeUndefined();
  });

  test.each([shown("", DIFF), shown("Merge a branch", ""), "no separator", ""])("%j gives nothing to ask", (text) => {
    expect(gateInput(text)).toBeUndefined();
  });
});

describe("gateFailure", () => {
  test.each(["bad_request", "config", "protocol", "scope", "internal", "upstream"])("the code %s is named without the text after it", (code) => {
    expect(gateFailure(1, `aidevassist cli gate: ${code}: the server answered 500: +const secret = 1;`)).toBe(`cli gate exited with 1 (${code})`);
  });

  test.each([
    "aidevassist cli gate: secret: +const secret = 1;",
    "+const secret = 1;",
    "aidevassist cli gate: dial failed, upstream: +const secret = 1;",
    "+const secret = 1;\naidevassist cli gate: upstream: x",
    "",
  ])("%j gives the exit code alone", (stderr) => {
    expect(gateFailure(1, stderr)).toBe("cli gate exited with 1");
  });
});

describe("rejection", () => {
  test.each(["accept", "uncertain"])("%s gives no note", (verdict) => {
    expect(rejection("1a2b3c4", JSON.stringify({ verdict, p: 0.5 }))).toBeUndefined();
  });

  test("reject names the commit and the probability", () => {
    expect(rejection("1a2b3c4", "{\"verdict\":\"reject\",\"p\":0.0312}")).toBe(
      "Commit check of the aidevassist plugin: the decision model found the message of commit 1a2b3c4 to be about another change than its diff (probability of a match 0.03). Compare the two. If the message is wrong and the commit is not pushed, amend it; otherwise go on. The check reads only the start of long diffs and can be wrong.",
    );
  });

  test.each(["{\"verdict\":\"reject\"}", "{\"verdict\":\"reject\",\"p\":\"0.03\"}"])("%s gives the note without a probability", (stdout) => {
    expect(rejection("1a2b3c4", stdout)).toBe(
      "Commit check of the aidevassist plugin: the decision model found the message of commit 1a2b3c4 to be about another change than its diff. Compare the two. If the message is wrong and the commit is not pushed, amend it; otherwise go on. The check reads only the start of long diffs and can be wrong.",
    );
  });

  test.each(["", "not JSON", "null", "[]", "{}", "{\"verdict\":\"maybe\"}", "{\"verdict\":1}"])("%j is no usable answer", (stdout) => {
    expect(() => rejection("1a2b3c4", stdout)).toThrow(/JSON|answer/);
  });
});
