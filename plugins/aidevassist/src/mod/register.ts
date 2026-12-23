import type { Register } from "claude-code";
import { versionProblem } from "./version.ts";

const TIMEOUT_MS = 3000;
const TOAST_MS = 15_000;
const INSTALL = "Install or update it: https://github.com/kwitsch/aidevassist#install";

/**
 * Mod entry of the plugin. At the start of a session with a person it compares the installed binary with the version
 * the plugin needs and shows a hint; it never stops a session. Routing and gating follow.
 *
 * @param on - The engine's hook registrar.
 */
export const register: Register = (on) => {
  on("session.start", async ($, e, next) => {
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
      problem = "the binary ~/.local/bin/aidevassist cannot be run";
      $.ui.log(`${problem}: ${error instanceof Error ? error.message : String(error)}`, { to: "debug" });
    }

    if (problem !== undefined) {
      $.ui.toast(`${problem}. ${INSTALL}`, { timeoutMs: TOAST_MS });
    }

    return started;
  });
};
