import { spawn } from "node:child_process";
import { readFileSync } from "node:fs";
import { setTimeout as sleep } from "node:timers/promises";

import type { Usage } from "./types.ts";

export interface Answer {
  text: string;
  usage: Usage;
}

export interface ClaudeOptions {
  cwd: string;
  prompt: string;
  model: string;
  effort?: string;
  /** Agent and JSON schema of a reference stage; without an agent the child gets no tools. */
  agent?: string;
  schema?: object;
  timeoutMs: number;
}

interface ModelUsage {
  inputTokens: number;
  outputTokens: number;
  cacheReadInputTokens: number;
  cacheCreationInputTokens: number;
}

interface Envelope {
  is_error: boolean;
  result: string;
  structured_output?: unknown;
  total_cost_usd: number;
  modelUsage: Record<string, ModelUsage>;
}

export interface Command {
  bin: string;
  args: Array<string>;
  cwd: string;
  env?: NodeJS.ProcessEnv;
  stdin: string;
  timeoutMs: number;
}

/**
 * Runs a command to its end and returns stdout; a non-zero exit or the timeout rejects. A child
 * that ends before it read its input breaks the pipe: its exit code reports that, not the pipe.
 */
export const run = async ({ bin, args, cwd, env, stdin, timeoutMs }: Command): Promise<string> => {
  const child = spawn(bin, args, { cwd, env: env ?? process.env, stdio: ["pipe", "pipe", "pipe"], timeout: timeoutMs });
  const out: Array<string> = [];
  const err: Array<string> = [];

  child.stdout.setEncoding("utf8").on("data", (part: string) => out.push(part));

  child.stderr.setEncoding("utf8").on("data", (part: string) => err.push(part));

  const code = await new Promise<number | null>((resolve, reject) => {
    child.on("error", reject).on("close", resolve);

    child.stdin.on("error", (error: NodeJS.ErrnoException) => {
      if (error.code !== "EPIPE") {
        reject(error);
      }
    }).end(stdin);
  });

  if (code !== 0) {
    throw new Error(`${bin} ended with ${code ?? "a signal (timeout)"}: ${(err.join("") || out.join("")).trim().slice(0, 300)}`);
  }

  return out.join("");
};

/** Asks a `claude -p` child without user settings, MCP servers or memory. */
export const askClaude = async (options: ClaudeOptions): Promise<Answer> => {
  const { cwd, prompt, model, effort, agent, schema, timeoutMs } = options;
  const args = ["-p", "--output-format", "json", "--no-session-persistence", "--strict-mcp-config", "--setting-sources", "", "--permission-mode", "dontAsk", "--model", model];

  args.push(...(agent === undefined ? ["--tools", ""] : ["--agent", agent]));

  if (effort !== undefined) {
    args.push("--effort", effort);
  }

  if (schema !== undefined) {
    args.push("--json-schema", JSON.stringify(schema));
  }

  const { CLAUDECODE: _, ...env } = process.env;

  // oxlint-disable-next-line typescript/no-unsafe-type-assertion -- the CLI's documented result envelope
  const envelope = JSON.parse(await run({ bin: "claude", args, cwd, env, stdin: prompt, timeoutMs })) as Envelope;

  if (envelope.is_error) {
    throw new Error(`claude reported an error: ${envelope.result.slice(0, 300)}`);
  }

  const claudeTokens = Object.values(envelope.modelUsage)
    .reduce((sum, use) => sum + use.inputTokens + use.outputTokens + use.cacheReadInputTokens + use.cacheCreationInputTokens, 0);

  return {
    text: envelope.structured_output === undefined ? envelope.result : JSON.stringify(envelope.structured_output),
    usage: { claudeTokens, costUsd: envelope.total_cost_usd, externalTokens: 0 },
  };
};

export interface ExternalOptions {
  prompt: string;
  reasoningEffort: string;
  timeoutMs: number;
}

interface ChatAnswer {
  choices: Array<{ finish_reason?: string; message: { content?: string } }>;
  usage?: { total_tokens?: number };
}

const RETRIES = [2000, 10_000];
const TRANSIENT = new Set([429, 502, 503, 504]);

const required = (name: string): string => {
  const value = process.env[name];

  if (value === undefined || value === "") {
    throw new Error(`set ${name}`);
  }

  return value;
};

/** The base URL of an endpoint without a trailing slash or /v1, as the daemon reads it. */
export const baseUrl = (url: string): string => url.replace(/\/+$/, "").replace(/\/v1$/, "");

/** Asks the external endpoint the way the daemon's LLM client does: same request, same retries. */
export const askExternal = async ({ prompt, reasoningEffort, timeoutMs }: ExternalOptions): Promise<Answer> => {
  const tokenFile = process.env["AIDEVASSIST_TRAIN_LLM_TOKEN_FILE"];
  const headers: Record<string, string> = { "Content-Type": "application/json" };

  if (tokenFile !== undefined && tokenFile !== "") {
    headers["Authorization"] = `Bearer ${readFileSync(tokenFile, "utf8").trim()}`;
  }

  const body = JSON.stringify({
    model: required("AIDEVASSIST_TRAIN_LLM_MODEL"),
    messages: [{ role: "user", content: prompt }],
    reasoning_effort: reasoningEffort,
  });

  const signal = AbortSignal.timeout(timeoutMs);

  const send = async (): Promise<Response> => await fetch(`${baseUrl(required("AIDEVASSIST_TRAIN_LLM_URL"))}/v1/chat/completions`, { method: "POST", headers, body, signal, redirect: "manual" });

  let response = await send();

  for (const wait of RETRIES) {
    if (!TRANSIENT.has(response.status)) {
      break;
    }

    await sleep(wait);

    response = await send();
  }

  if (!response.ok) {
    throw new Error(`the external endpoint answered ${response.status}`);
  }

  // oxlint-disable-next-line typescript/no-unsafe-type-assertion -- OpenAI-compatible answer
  const answer = await response.json() as ChatAnswer;

  const [choice] = answer.choices;

  if (choice?.message.content === undefined || choice.message.content === "" || choice.finish_reason === "length") {
    throw new Error("the external endpoint gave no finished answer");
  }

  return { text: choice.message.content, usage: { claudeTokens: 0, costUsd: 0, externalTokens: answer.usage?.total_tokens ?? 0 } };
};
