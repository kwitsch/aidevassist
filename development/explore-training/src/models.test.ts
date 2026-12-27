import { beforeAll, expect, test } from "vitest";

import { run } from "./models.ts";

const input = "x".repeat(1024 * 1024);

const results: Array<PromiseSettledResult<string>> = [];

beforeAll(async () => {
  const command = { cwd: process.cwd(), stdin: input, timeoutMs: 10_000 };

  results.push(
    ...await Promise.allSettled([
      run({ ...command, bin: "sh", args: ["-c", "exec <&-; sleep 0.2; exit 3"] }),
      run({ ...command, bin: "sh", args: ["-c", "exec <&-; sleep 0.2; echo done"] }),
    ]),
  );
});

test("a child that ends before it read its input is reported by its exit code", () => {
  expect(results).toEqual([
    { status: "rejected", reason: expect.objectContaining({ message: expect.stringContaining("sh ended with 3") }) },
    { status: "fulfilled", value: "done\n" },
  ]);
});
