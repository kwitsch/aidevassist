export interface Usage {
  claudeTokens: number;
  costUsd: number;
  externalTokens: number;
}

export const NO_USAGE: Usage = { claudeTokens: 0, costUsd: 0, externalTokens: 0 };

/** The sum of two usages. */
export const addUsage = (a: Usage, b: Usage) => ({
  claudeTokens: a.claudeTokens + b.claudeTokens,
  costUsd: a.costUsd + b.costUsd,
  externalTokens: a.externalTokens + b.externalTokens,
});
