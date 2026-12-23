import type { Lens } from "./types.ts";

export const LENS_KINDS = new Set(["outline", "symbol", "text"]);

interface Fields {
  kind?: unknown;
  target?: unknown;
  scope?: unknown;
}

const isRecord = (value: unknown): value is Fields => typeof value === "object" && value !== null && !Array.isArray(value);

const text = (value: unknown): string => (typeof value === "string" ? value.trim() : "");

/** Fills the planner template; `$` in a value has no special meaning. */
export const fillPrompt = (template: string, values: Record<string, string>): string =>
  template.replaceAll(/\{\{(?<name>\w+)\}\}/g, (_, name: string) => {
    const value = values[name];

    if (value === undefined) {
      throw new Error(`the planner prompt uses the unknown placeholder {{${name}}}`);
    }

    return value;
  });

const toLens = (raw: unknown, id: string): Lens | undefined => {
  if (!isRecord(raw) || !LENS_KINDS.has(text(raw.kind))) {
    return undefined;
  }

  const kind = text(raw.kind);
  const target = text(raw.target);

  if (target === "") {
    return undefined;
  }

  const scope = Array.isArray(raw.scope) ? raw.scope.map((glob) => text(glob)).filter((glob) => glob !== "") : [];

  if (kind === "outline") {
    return { id, kind, query: `structure of ${target}`, at: { path: target, line: 1 } };
  }

  return { id, kind, query: target, ...(kind === "symbol" ? { symbol: target } : null), ...(scope.length > 0 ? { scope } : null) };
};

const parseLens = (json: string) => {
  try {
    const value: unknown = JSON.parse(json);

    return value;
  } catch {
    return undefined;
  }
};

/**
 * Reads the planner's answer `{"lenses":[{"kind","target","scope"?}]}`. Every lens object is read on
 * its own: models often add a code fence, forget the last brace or break one entry, and the rest of
 * the plan is still good. An answer without a usable lens throws.
 */
export const parsePlan = (answer: string, maxLenses: number) => {
  const lenses = new Map<string, Lens>();

  for (const [json] of answer.matchAll(/\{[^{}]*\}/g)) {
    const lens = toLens(parseLens(json), `l${lenses.size + 1}`);

    if (lens !== undefined && !lenses.has(`${lens.kind} ${lens.query}`)) {
      lenses.set(`${lens.kind} ${lens.query}`, lens);
    }
  }

  if (lenses.size === 0) {
    throw new Error(`the plan holds no usable lens: ${answer.slice(0, 200)}`);
  }

  return [...lenses.values()].slice(0, maxLenses);
};
