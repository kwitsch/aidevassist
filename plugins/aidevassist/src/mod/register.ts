import type { Register } from "claude-code";

/**
 * Mod entry of the plugin. It registers no hooks yet; routing and gating follow with the daemon.
 *
 * @param _on - The engine's hook registrar.
 */
export const register: Register = (_on) => {};
