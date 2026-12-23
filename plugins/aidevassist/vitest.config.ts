import claudeCodeMod from "@kwitsch/vitest-plugin-claude-code-mod";
import { readFileSync } from "node:fs";
import { URL } from "node:url";
import { defineConfig } from "vitest/config";

const pkg: unknown = JSON.parse(readFileSync(new URL("package.json", import.meta.url), "utf8"));
const claudePlugin = typeof pkg === "object" && pkg !== null && "claudePlugin" in pkg ? pkg.claudePlugin : undefined;
const userConfig = typeof claudePlugin === "object" && claudePlugin !== null && "userConfig" in claudePlugin ? claudePlugin.userConfig : undefined;

export default defineConfig({
  plugins: [claudeCodeMod({ mod: "./src/mod/register.ts", portable: "error", declared: Object.fromEntries(Object.entries(userConfig ?? {})) })],
});
