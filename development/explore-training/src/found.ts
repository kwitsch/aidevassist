import type { Usage } from "./usage.ts";

export interface Location {
  path: string;
  start: number;
  end: number;
}

export interface Evidence {
  path: string;
  line: number;
  endLine?: number;
  symbol?: string;
}

/** What an exploration gives to the designer, reduced to what can be scored. */
export interface Found {
  files: Array<string>;
  locations: Array<Location>;
  /** The places as explore returned them. */
  evidence?: Array<Evidence>;
  /** The full text the caller reads. */
  text: string;
  /** Per file the names the answer gives for it. Without it a name counts anywhere in `text`, as in a prose report. */
  names?: Record<string, string>;
  /** True for a prose report. */
  prose?: boolean;
  /** The answers of explore one by one, when a planner asked in more than one round. */
  answers?: Array<string>;
}

export interface Lens {
  id: string;
  kind: string;
  query: string;
  symbol?: string;
  at?: { path: string; line: number };
  scope?: Array<string>;
}

/** The result of one arm on one case. `error` marks a run that gave no exploration; it scores zero. */
export interface Exploration {
  found: Found;
  usage: Usage;
  ms: number;
  lenses?: Array<Lens>;
  error?: string;
}

export const NOTHING: Found = { files: [], locations: [], text: "" };
