import { expect, test } from "vitest";

import { run } from "./models.ts";

const input = "x".repeat(1024 * 1024);

test("a child that ends before it read its input is reported by its exit code", async () => {
  const command = { cwd: process.cwd(), stdin: input, timeoutMs: 10_000 };

  await expect(run({ ...command, bin: "sh", args: ["-c", "exec <&-; sleep 0.2; exit 3"] })).rejects.toThrow("sh ended with 3");

  await expect(run({ ...command, bin: "sh", args: ["-c", "exec <&-; sleep 0.2; echo done"] })).resolves.toBe("done\n");
});
