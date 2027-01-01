/** A local MCP server as opencode takes it. */
export interface LocalServer {
  type: "local";
  command: Array<string>;
  cwd: string;
  environment: Record<string, string>;
}

/** What the handler of `ctx.mcp.transform` gets. */
export interface McpEditor {
  set: (name: string, server: LocalServer) => void;
}

/** One part of the system prompt. */
export interface SystemPart {
  type: "text";
  text: string;
  metadata?: unknown;
}

/** The mutable input of a model request; `tools` is keyed by the name of the tool. */
export interface ContextEvent {
  system: Array<SystemPart>;
  tools?: object;
}

/** The part of opencode's plugin context that this plugin uses. */
export interface PluginContext {
  location: { directory: string };
  mcp: { transform: (edit: (editor: McpEditor) => void) => Promise<void> | void };
  session: { hook: (name: "context", handler: (event: ContextEvent) => void) => Promise<void> | void };
}
