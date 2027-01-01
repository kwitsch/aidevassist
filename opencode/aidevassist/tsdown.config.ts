import { writeFile } from "node:fs/promises";
import { URL } from "node:url";
import { defineConfig } from "tsdown";

const manifest = { type: "module", exports: { ".": "./index.mjs" } };

export default defineConfig({
  entry: { index: "src/index.ts" },
  format: "esm",
  platform: "node",
  outDir: "dist",
  dts: false,
  fixedExtension: true,
  hooks: {
    "build:done": async () => {
      await writeFile(new URL("dist/package.json", import.meta.url), `${JSON.stringify(manifest, undefined, 2)}\n`);
    },
  },
});
