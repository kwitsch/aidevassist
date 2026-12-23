import type { Found, Location } from "./types.ts";

const PATH_WITH_LINES = /(?<path>[\w./@-]*[\w@-]\.\w+|[\w./@-]+\/[\w.@-]+)(?::(?<start>\d+)(?:-(?<end>\d+))?)?/g;

/** Maps a path as an explorer writes it to a tracked file: exact, or a suffix only one file has. */
export const resolvePath = (tracked: ReadonlyArray<string>, written: string): string | undefined => {
  const path = written.replace(/^\.\//, "").replace(/\.$/, "");

  if (tracked.includes(path)) {
    return path;
  }

  const candidates = tracked.filter((file) => file.endsWith(`/${path}`) || (path.startsWith("/") && path.endsWith(`/${file}`)));

  return candidates.length === 1 ? candidates[0] : undefined;
};

/** Reads the files and line references out of a prose report. */
export const fromReport = (tracked: ReadonlyArray<string>, text: string): Found => {
  const files = new Set<string>();
  const locations: Array<Location> = [];

  for (const { groups } of text.matchAll(PATH_WITH_LINES)) {
    const path = resolvePath(tracked, groups?.["path"] ?? "");

    if (path === undefined) {
      continue;
    }

    files.add(path);

    if (groups?.["start"] !== undefined) {
      const start = Number(groups["start"]);

      locations.push({ path, start, end: Number(groups["end"] ?? start) });
    }
  }

  return { files: [...files], locations, text };
};

interface Evidence {
  path: string;
  line: number;
  endLine?: number;
}

interface ExploreOutput {
  lenses: Array<{ evidence: Array<Evidence> }>;
}

/** Reads the answer of `aidevassist cli explore`. */
export const fromExplore = (json: string): Found => {
  // oxlint-disable-next-line typescript/no-unsafe-type-assertion -- the daemon's documented output
  const output = JSON.parse(json) as ExploreOutput;
  const evidence = output.lenses.flatMap((lens) => lens.evidence);

  return {
    files: [...new Set(evidence.map(({ path }) => path))],
    locations: evidence.filter(({ line }) => line > 0).map(({ path, line, endLine }) => ({ path, start: line, end: endLine ?? line })),
    text: json,
  };
};
