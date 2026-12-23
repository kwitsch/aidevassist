import { readFileSync } from "node:fs";
import path from "node:path";

import { declarations, isCompanion } from "./truth.ts";

const MAX_NAMES = 14;
const MAX_SUMMARY = 140;
const COMMENT = /^\s*(?:\/\/|\/?\*+|#(?!!)|--)\s?(?<text>.*?)(?:\*\/)?\s*$/;

/** The first sentence of the comment a file starts with, "" without one. */
export const summaryOf = (source: string) => {
  const rows = source.split("\n");
  const start = rows.findIndex((row) => row.trim() !== "" && !row.startsWith("#!"));
  const words: Array<string> = [];

  for (const row of rows.slice(Math.max(start, 0))) {
    const text = COMMENT.exec(row)?.groups?.["text"];

    if (text === undefined || (text === "" && words.length > 0)) {
      break;
    }

    words.push(text);
  }

  const sentence = /^.*?[.:](?=\s|$)/.exec(words.join(" ").trim())?.[0] ?? words.join(" ").trim();

  return sentence.length > MAX_SUMMARY ? `${sentence.slice(0, MAX_SUMMARY)}…` : sentence;
};

/**
 * One line per file: its path, what its first comment says and the names it declares. It tells a
 * planner what a path does not, without a model. Tests, documents and manifests are listed by path.
 */
export const describe = (root: string, files: ReadonlyArray<string>) =>
  files.map((file) => {
    if (isCompanion(file)) {
      return file;
    }

    const source = readFileSync(path.join(root, file), "utf8");
    const names = [...new Set(declarations(file, source).map(({ symbol }) => symbol))];
    const listed = names.length > MAX_NAMES ? [...names.slice(0, MAX_NAMES), "…"] : names;

    return [file, summaryOf(source), listed.join(" ")].filter((part) => part !== "").join(" | ");
  }).join("\n");
