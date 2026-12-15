#!/usr/bin/env node

import { access } from "node:fs/promises";

const entryUrl = new URL("../dist/index.js", import.meta.url);

try {
  await access(entryUrl);
} catch {
  console.error("veriforge is not built yet. Run `npm run build` from the repository root.");
  // Exit 2 per the documented contract: 1 is reserved for review findings.
  process.exit(2);
}

const { runCli } = await import(entryUrl);
process.exitCode = await runCli(process.argv.slice(2));
