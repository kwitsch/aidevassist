import { existsSync } from "node:fs";
import { homedir } from "node:os";
import path from "node:path";
import type { ContextEvent, PluginContext } from "./types/opencode.ts";

const EXPLORE_LINE = "For a broad search in this repository call tools.aidevassist.explore through the tool execute, with the task alone, before you search file by file.";

const isSet = (name: string) => (process.env[name] ?? "") !== "";

const say = (text: string) => {
  process.stderr.write(`aidevassist: ${text}\n`);
};

const addHint = (event: ContextEvent) => {
  try {
    if (Object.keys(event.tools ?? {}).length > 0) {
      event.system.push({ type: "text", text: EXPLORE_LINE });
    }
  } catch {
    say("the hint for explore could not be added");
  }
};

/**
 * Connects an opencode session to the daemon: the MCP server `aidevassist` and one line that names its tool `explore`. It
 * does nothing inside a child that the daemon started. A failure leaves the session as it is.
 *
 * @param ctx - The plugin context of opencode.
 */
export const setup = async (ctx: PluginContext) => {
  if (isSet("EXPLORE_DEPTH") || isSet("AIDEVASSIST_DECIDE_CHILD")) {
    return;
  }

  try {
    const bin = path.join(process.env["HOME"] ?? homedir(), ".local/bin/aidevassist");

    if (!existsSync(bin)) {
      say(`${bin} does not exist; install it: https://github.com/kwitsch/aidevassist#install`);

      return;
    }

    const { directory } = ctx.location;

    await ctx.mcp.transform((editor) => {
      editor.set("aidevassist", {
        type: "local",
        command: [bin, "mcp"],
        cwd: directory,
        environment: { CLAUDE_PROJECT_DIR: directory, CLAUDE_CODE_SESSION_ID: "", AIDEVASSIST_CLIENT: "opencode" },
      });
    });

    await ctx.session.hook("context", addHint);
  } catch {
    say("the plugin could not be set up");
  }
};
