import cloudflare from "@cloudflare/oxlint-config";
import landmines from "@interfere/landmines/configs/all.json" with { type: "json" };
import { defineConfig } from "oxlint";
import type { OxlintConfig } from "oxlint";

const debt = {
  "landmines/no-scripts-directory": "off",
  "landmines/package-scripts": "off",
  "landmines/no-github-scripts": "off",
} as const;

const relaxedInTests = {
  "typescript/no-unsafe-member-access": "off",
  "typescript/no-unsafe-call": "off",
  "typescript/no-unsafe-assignment": "off",
  "typescript/no-unsafe-argument": "off",
  "typescript/no-unsafe-return": "off",
  "typescript/require-await": "off",
} as const;

export default defineConfig({
  // oxlint-disable-next-line typescript/no-unsafe-type-assertion -- the preset is imported as plain JSON
  extends: [cloudflare, landmines as OxlintConfig],
  env: { ...cloudflare.env, builtin: true, node: true },
  plugins: ["eslint", "typescript"],
  categories: { correctness: "error" },
  options: { typeAware: true, typeCheck: true },
  ignorePatterns: [
    ...(cloudflare.ignorePatterns ?? []),
    ".claude/**",
    "**/plugin/**",
    "**/hook-inputs.d.ts",
  ],
  rules: {
    ...debt,
    "vitest/expect-expect": ["error", { assertFunctionNames: ["expect", "expect*", "assert", "assert.*"] }],
    "no-case-declarations": "error",
    "no-empty": ["error", { allowEmptyCatch: true }],
    "no-fallthrough": "error",
    "no-prototype-builtins": "error",
    "no-regex-spaces": "error",
    "no-unexpected-multiline": "error",
    "preserve-caught-error": "error",
    "no-var": "error",
    "prefer-const": "error",
    "prefer-rest-params": "error",
    "prefer-spread": "error",
    "no-array-constructor": "error",
    "typescript/ban-ts-comment": "error",
    "typescript/no-empty-object-type": "error",
    "typescript/no-explicit-any": "error",
    "typescript/no-misused-promises": "error",
    "typescript/no-namespace": "error",
    "typescript/no-require-imports": "error",
    "typescript/no-unnecessary-type-assertion": "error",
    "typescript/no-unnecessary-type-constraint": "error",
    "typescript/no-unsafe-argument": "error",
    "typescript/no-unsafe-assignment": "error",
    "typescript/no-unsafe-call": "error",
    "typescript/no-unsafe-enum-comparison": "error",
    "typescript/no-unsafe-function-type": "error",
    "typescript/no-unsafe-member-access": "error",
    "typescript/no-unsafe-return": "error",
    "typescript/only-throw-error": "error",
    "typescript/prefer-promise-reject-errors": "error",
    "typescript/require-await": "error",
    "typescript/restrict-plus-operands": "error",
    "typescript/no-misused-spread": "off",
  },
  overrides: [
    {
      files: ["plugins/*/vitest.config.ts", "development/scripts/test/ships.test.ts"],
      rules: { "landmines/declared-test-inputs": "off" },
    },
    {
      files: ["development/scripts/test/ships.test.ts", "development/scripts/test/pins.test.ts"],
      rules: { "landmines/no-cold-start-in-test": "off" },
    },
    {
      files: ["**/*.test.ts", "**/test/**"],
      rules: { "landmines/no-explicit-return-types": "off" },
    },
    {
      files: ["development/scripts/*.ts", "development/explore-training/src/*.ts"],
      rules: { "no-console": "off" },
    },
    {
      files: ["**/test/**", "**/*.test.ts"],
      rules: relaxedInTests,
    },
  ],
});
