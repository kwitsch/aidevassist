import type { Evidence, Found, Location } from "./found.ts";

const PATH_WITH_LINES = /(?<path>[\w./@-]*[\w@-]\.\w+|[\w./@-]+\/[\w.@-]+)(?::(?<start>\d+)(?:-(?<end>\d+))?)?/g;

/** Maps a path as an explorer writes it to a tracked file: exact, or a suffix only one file has. */
export const resolvePath = (tracked: ReadonlyArray<string>, written: string) => {
  const path = written.replace(/^\.\//, "").replace(/\.$/, "");

  if (tracked.includes(path)) {
    return path;
  }

  const candidates = tracked.filter((file) => file.endsWith(`/${path}`) || (path.startsWith("/") && path.endsWith(`/${file}`)));

  return candidates.length === 1 ? candidates[0] : undefined;
};

/** Reads the files and line references out of a prose report. */
export const fromReport = (tracked: ReadonlyArray<string>, text: string) => {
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

  const found: Found = { files: [...files], locations, text, prose: true };

  return found;
};

interface ExploreOutput {
  lenses: Array<{ evidence: Array<Evidence>; more?: string }>;
}

const namesOf = ({ lenses }: ExploreOutput) => {
  const names: Record<string, string> = {};

  const add = (path: string | undefined, text: string | undefined) => {
    if (path !== undefined && text !== undefined) {
      names[path] = `${names[path] ?? ""} ${text}`;
    }
  };

  for (const { evidence, more } of lenses) {
    for (const { path, symbol } of evidence) {
      add(path, symbol);
    }

    add(evidence[0]?.path, more);
  }

  return names;
};

/** Reads the answer of `aidevassist cli explore`. */
export const fromExplore = (json: string) => {
  // oxlint-disable-next-line typescript/no-unsafe-type-assertion -- the daemon's documented output
  const output = JSON.parse(json) as ExploreOutput;
  const evidence = output.lenses.flatMap((lens) => lens.evidence);

  const found: Found = {
    files: [...new Set(evidence.map(({ path }) => path))],
    locations: evidence.filter(({ line }) => line > 0).map(({ path, line, endLine }) => ({ path, start: line, end: endLine ?? line })),
    evidence,
    text: json,
    names: namesOf(output),
  };

  return found;
};

const mergeNames = (a: Found["names"], b: Found["names"]) => {
  if (a === undefined && b === undefined) {
    return undefined;
  }

  const names = { ...a };

  for (const [path, text] of Object.entries(b ?? {})) {
    names[path] = names[path] === undefined ? text : `${names[path]} ${text}`;
  }

  return names;
};

/** What two rounds of explore found together; a name still counts only for its own file. */
export const merge = (a: Found, b: Found) => {
  const both: Found = {
    files: [...new Set([...a.files, ...b.files])],
    locations: [...a.locations, ...b.locations],
    evidence: [...a.evidence ?? [], ...b.evidence ?? []],
    text: `${a.text}\n${b.text}`,
    names: mergeNames(a.names, b.names),
    answers: [...a.answers ?? [a.text], ...b.answers ?? [b.text]],
  };

  return both;
};
