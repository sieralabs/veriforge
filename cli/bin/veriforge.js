#!/usr/bin/env node

import { access } from "node:fs/promises";

const entryUrl = new URL("../dist/index.js", import.meta.url);

try {
  await access(entryUrl);
} catch {
  console.error("veriforge is not built yet. Run `npm run build` from the repository root.");
  process.exit(1);
}

const { runCli } = await import(entryUrl);
process.exitCode = await runCli(process.argv.slice(2));
