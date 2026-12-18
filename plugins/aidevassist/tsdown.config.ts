import { pluginConfig } from "@kwitsch/tsdown-preset-claude-code";
import type { PresetOptions } from "@kwitsch/tsdown-preset-claude-code";
import { readFileSync } from "node:fs";
import { URL } from "node:url";

const pkg: unknown = JSON.parse(readFileSync(new URL("package.json", import.meta.url), "utf8"));
const claudePlugin: PresetOptions["manifest"] = typeof pkg === "object" && pkg !== null && "claudePlugin" in pkg && typeof pkg.claudePlugin === "object" && pkg.claudePlugin !== null ? pkg.claudePlugin : undefined;

export default await pluginConfig({
  hooksTemplate: "hooks.template.json",
  mcpTemplate: "mcp.template.json",
  manifest: claudePlugin,
});
