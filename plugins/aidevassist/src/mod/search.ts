/** The fields of a tool call that tell a broad search. The input is untrusted, so each is checked before use. */
export interface ToolCallFields {
  readonly tool?: unknown;
  readonly command?: unknown;
  readonly path?: unknown;
  readonly pattern?: unknown;
}

/** The hint, given once per session. */
export const EXPLORE_HINT = "Hint from the aidevassist plugin: the MCP tool mcp__plugin_aidevassist_aidevassist__explore answers a search across the repository in one call. Pass the question as `task`; it returns places in files (definitions, references, callers, text matches). This hint is shown once per session.";

const SEARCH = /(?:^|[;&\n(]|\|\|)\s*(rg|grep|find)(?=\s)((?:"[^"]*"|'[^']*'|\d*>&\d|[^;|&\n"'])*)/g;
const REDIRECTION = /\d*(?:>&\d|>>?\s*\S+|<\s*\S+)/g;
const RECURSIVE = /\s(?:-[a-zA-Z]*[rR]|--(?:dereference-)?recursive\b)/;
const FILE = /\.\w+$/;

/**
 * Whether a tool call searches a whole tree. This is a heuristic: a miss costs a hint, a false match one line of context.
 *
 * @param call - The tool and its arguments.
 * @returns True for a search that `explore` answers in one call.
 */
export const isBroadSearch = ({ tool, command, path, pattern }: ToolCallFields): boolean => {
  if (tool === "Grep") {
    return path === undefined || (typeof path === "string" && !FILE.test(path));
  }

  if (tool === "Glob") {
    return typeof pattern === "string" && pattern.includes("**");
  }

  return tool === "Bash" && typeof command === "string" && isBroadCommand(command);
};

/**
 * Whether a subagent type is made for exploring code.
 *
 * @param type - The name of the subagent type, with or without a plugin prefix.
 * @returns True for `Explore` and types named explorer.
 */
export const isExploreAgent = (type: string): boolean => /\bexplorer?\b/i.test(type);

const isBroadCommand = (command: string) => {
  const [text] = command.split("<<", 1);

  return [...text.matchAll(SEARCH)].some(([, name, args]) => searchesTree(name, args));
};

const searchesTree = (name: string, args: string) => {
  if (name === "find") {
    return !/\s-maxdepth\b/.test(args);
  }

  return (name === "rg" || RECURSIVE.test(args)) && !endsInFile(args);
};

const endsInFile = (args: string) => {
  const last = args.replaceAll(REDIRECTION, " ").trim().split(/\s+/).at(-1) ?? "";

  return FILE.test(last) && !last.includes("*");
};
