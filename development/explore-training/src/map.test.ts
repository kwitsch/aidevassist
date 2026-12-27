import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import { afterAll, expect, test } from "vitest";

import type { Lens } from "./found.ts";
import { describe as describeFiles, summaryOf } from "./map.ts";
import { outlineOf, planned } from "./planned.ts";

const tmp = mkdtempSync(path.join(os.tmpdir(), "explore-map-"));

afterAll(() => rmSync(tmp, { recursive: true, force: true }));

test("a summary is the first sentence of the leading comment", () => {
  expect(summaryOf("// Package a does x\n// and y. More.\npackage a\n")).toBe("Package a does x and y.");
  expect(summaryOf("#!/bin/bash\n# Installs it.\nset -e\n")).toBe("Installs it.");
  expect(summaryOf("package a\n// later\n")).toBe("");
  expect(summaryOf("")).toBe("");
  expect(summaryOf(`// ${"a".repeat(300)}`).length).toBeLessThan(150);
});

test("the map describes sources and only lists tests and documents", () => {
  writeFileSync(path.join(tmp, "a.go"), "// Package a runs jobs.\npackage a\n\nfunc Run() {\n}\n\ntype Job struct {\n}\n");

  writeFileSync(path.join(tmp, "a_test.go"), "// never read\n");

  expect(describeFiles(tmp, ["a.go", "a_test.go"])).toBe("a.go | Package a runs jobs. | Run Job\na_test.go");
});

test("a round is summed up by file with names and lines", () => {
  expect(outlineOf({ files: ["a.go", "b.go"], locations: [], text: "", evidence: [{ path: "a.go", line: 4, symbol: "Run" }, { path: "a.go", line: 9 }, { path: "b.go", line: 0 }] })).toBe("a.go | Run:4 9\nb.go");
});

const runPlanner = async (answers: Array<string>, followUp?: string) => {
  const prompts: Array<string> = [];

  const arm = planned(async (_, prompt) => {
    prompts.push(prompt);

    return await Promise.resolve({ text: answers[prompts.length - 1] ?? "", usage: { claudeTokens: 10, costUsd: 0, externalTokens: 0 } });
  });

  const daemon = {
    explore: async (_cwd: string, _task: string, lenses: Array<Lens>) => await Promise.resolve({ files: lenses.map(({ query }) => query), locations: [], text: lenses.map(({ query }) => query).join(" ") }),
  };

  const candidate = { template: "{{TASK}}", followUp, maxLenses: 3, files: "paths" as const, claude_p: { model: "m" }, external: { reasoningEffort: "low" }, budget: {}, config: {} };

  const result = await arm({ task: { id: "c", split: "train", base: "", change: "", task: "t" }, truth: { tracked: [], core: [], companion: [], targets: [] }, cwd: "", daemon, candidate, frequent: [], run: 1 });

  return { result, prompts };
};

test("a second round sees the first and adds to it", async () => {
  const { result, prompts } = await runPlanner(["{\"kind\":\"text\",\"target\":\"x\"}", "{\"kind\":\"text\",\"target\":\"y\"}"], "missed after {{FOUND}}?");

  expect(prompts[1]).toContain("missed after x?");
  expect(result).toMatchObject({ found: { files: ["x", "y"], text: "x\ny" }, usage: { claudeTokens: 20 } });
});

test("a second round with nothing to add keeps the first", async () => {
  const { result } = await runPlanner(["{\"kind\":\"text\",\"target\":\"x\"}", "{\"lenses\":[]}"], "{{FOUND}}");

  expect(result).toMatchObject({ found: { files: ["x"] }, usage: { claudeTokens: 20 } });
  expect(result.error).toBeUndefined();
});
