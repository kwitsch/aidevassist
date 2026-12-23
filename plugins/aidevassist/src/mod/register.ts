import type { Register } from "claude-code";
import { commitIn, gateFailure, gateInput, rejection, showArgs } from "./commit.ts";
import { EXPLORE_HINT, isBroadSearch, isExploreAgent } from "./search.ts";
import { COMMIT_CHECK_MIN_VERSION, MIN_VERSION, versionProblem } from "./version.ts";

const TIMEOUT_MS = 3000;
const GATE_TIMEOUT_MS = 8000;
const TOAST_MS = 15_000;
const INSTALL = "Install or update it: https://github.com/kwitsch/aidevassist#install";

const binaryIn = (home: string | undefined) => `${home ?? ""}/.local/bin/aidevassist`;
const stdoutOf = (result: unknown) => typeof result === "object" && result !== null && "stdout" in result ? result.stdout : undefined;

/**
 * Mod entry of the plugin. At the start of a session with a person it compares the installed binary with the version
 * the plugin needs and shows a hint. The first broad search or exploring subagent of a session gets one line that names
 * the MCP tool `explore`. With the option `commitCheck` it asks the decision model after each commit whether the message
 * describes the diff and adds a note when it does not. All of it is advice: no call is refused or changed, and a failure
 * leaves the session as it is.
 *
 * @param on - The engine's hook registrar.
 * @param options - The plugin's options as declared in `userConfig`.
 */
export const register: Register = (on, options) => {
  const commitCheck = options["commitCheck"] === true;
  let hinted = false;
  let unavailable = false;

  on("session.start", async ($, e, next) => {
    hinted = false;
    unavailable = false;

    const started = await next(e);

    if (!e.isInteractive) {
      return started;
    }

    let problem: string | undefined;

    try {
      const bin = binaryIn(await $.env.get("HOME"));
      const { stdout } = await $.process.run([bin, "version", "--json"], { timeoutMs: TIMEOUT_MS });

      problem = versionProblem(stdout, commitCheck ? COMMIT_CHECK_MIN_VERSION : MIN_VERSION);
    } catch (error) {
      unavailable = true;
      problem = "the binary ~/.local/bin/aidevassist cannot be run";
      $.ui.log(`${problem}: ${error instanceof Error ? error.message : String(error)}`, { to: "debug" });
    }

    if (problem !== undefined) {
      $.ui.toast(`${problem}. ${INSTALL}`, { timeoutMs: TOAST_MS });
    }

    return started;
  });

  on("session.end", (_$, e, next) => {
    if (e.reason === "clear") {
      hinted = false;
    }

    return next(e);
  });

  on("tool.call", async (_$, e, next) => {
    const done = await next(e);

    if (hinted || unavailable || done.deny !== undefined || !isBroadSearch(e)) {
      return done;
    }

    hinted = true;

    return { ...done, context: [...(done.context ?? []), EXPLORE_HINT] };
  });

  on("classic.SubagentStart", async (_$, e, next) => {
    const started = await next(e);

    if (hinted || unavailable || !isExploreAgent(e.agent_type)) {
      return started;
    }

    hinted = true;

    return { ...started, additionalContext: [...(started.additionalContext ?? []), EXPLORE_HINT] };
  });

  if (!commitCheck) {
    return;
  }

  on("tool.call", { tool: "Bash" }, async ($, e, next) => {
    const done = await next(e);

    if (done.deny !== undefined) {
      return done;
    }

    const skip = (reason: string) => {
      $.ui.log(`commit check skipped: ${reason}`, { to: "debug" });

      return done;
    };

    let step = "the result of the command could not be read";

    try {
      const sha = commitIn(e.command, done.isError === true ? done.text : stdoutOf(done.result));

      if (sha === undefined) {
        return done;
      }

      step = "git show could not start or took over 3 s";

      const shown = await $.process.run(showArgs(sha), { timeoutMs: TIMEOUT_MS });

      if (shown.exitCode !== 0) {
        return skip(`git show exited with ${shown.exitCode}`);
      }

      const stdin = gateInput(shown.stdout);

      if (stdin === undefined) {
        return done;
      }

      step = "cli gate could not start or took over 8 s";

      const bin = binaryIn(await $.env.get("HOME"));
      const asked = await $.process.run([bin, "cli", "gate"], { stdin, timeoutMs: GATE_TIMEOUT_MS });

      if (asked.exitCode !== 0) {
        return skip(gateFailure(asked.exitCode, asked.stderr));
      }

      step = "the answer of cli gate is not usable";

      const note = rejection(sha, asked.stdout);

      return note === undefined ? done : { ...done, context: [...(done.context ?? []), note] };
    } catch {
      return skip(step);
    }
  });
};
