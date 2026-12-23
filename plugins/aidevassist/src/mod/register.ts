import type { Register } from "claude-code";
import { EXPLORE_HINT, isBroadSearch, isExploreAgent } from "./search.ts";
import { versionProblem } from "./version.ts";

const TIMEOUT_MS = 3000;
const TOAST_MS = 15_000;
const INSTALL = "Install or update it: https://github.com/kwitsch/aidevassist#install";

/**
 * Mod entry of the plugin. At the start of a session with a person it compares the installed binary with the version
 * the plugin needs and shows a hint. The first broad search or exploring subagent of a session gets one line that names
 * the MCP tool `explore`. All of it is advice: no call is refused or changed, and a failure leaves the session as it is.
 *
 * @param on - The engine's hook registrar.
 */
export const register: Register = (on) => {
  let hinted = false;

  on("session.start", async ($, e, next) => {
    hinted = false;

    const started = await next(e);

    if (!e.isInteractive) {
      return started;
    }

    let problem: string | undefined;

    try {
      const bin = `${(await $.env.get("HOME")) ?? ""}/.local/bin/aidevassist`;
      const { stdout } = await $.process.run([bin, "version", "--json"], { timeoutMs: TIMEOUT_MS });

      problem = versionProblem(stdout);
    } catch (error) {
      hinted = true;
      problem = "the binary ~/.local/bin/aidevassist cannot be run";
      $.ui.log(`${problem}: ${error instanceof Error ? error.message : String(error)}`, { to: "debug" });
    }

    if (problem !== undefined) {
      $.ui.toast(`${problem}. ${INSTALL}`, { timeoutMs: TOAST_MS });
    }

    return started;
  });

  on("tool.call", async (_$, e, next) => {
    const done = await next(e);

    if (hinted || done.deny !== undefined || !isBroadSearch(e)) {
      return done;
    }

    hinted = true;

    return { ...done, context: [...(done.context ?? []), EXPLORE_HINT] };
  });

  on("classic.SubagentStart", async (_$, e, next) => {
    const started = await next(e);

    if (hinted || !isExploreAgent(e.agent_type)) {
      return started;
    }

    hinted = true;

    return { ...started, additionalContext: [...(started.additionalContext ?? []), EXPLORE_HINT] };
  });
};
