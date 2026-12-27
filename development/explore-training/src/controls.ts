const STOP_WORDS = new Set(["the", "and", "with", "that", "this", "from", "they", "them", "must", "should", "when", "where", "which", "without", "instead", "every", "only", "even", "into", "have", "does", "not", "for", "are", "its", "our", "but", "add", "one", "also", "same", "stay", "need", "next", "time", "make"]);

/** The words of the task as text searches: what a caller gets without any model. */
export const wordLenses = (task: string, maxLenses: number) => {
  const words = [...task.matchAll(/[\w./*-]*\w/g)].flatMap(([word]) => (word.length > 3 && !STOP_WORDS.has(word.toLowerCase()) ? [word] : []));

  return [...new Set(words)]
    .toSorted((a, b) => b.length - a.length)
    .slice(0, maxLenses)
    .map((word, index) => ({ id: `l${index + 1}`, kind: "text", query: word }));
};

/** Picks files with a fixed seed, so that the control is the same in every run. */
export const pickRandom = (files: ReadonlyArray<string>, count: number, seed: string) => {
  const weight = (text: string) => [...`${seed}${text}`].reduce((hash, char) => Math.imul(hash ^ char.charCodeAt(0), 16_777_619) >>> 0, 2_166_136_261);

  return files.toSorted((a, b) => weight(a) - weight(b)).slice(0, count);
};
