// node scripts/heap.mjs <command> [args...]: runs one step of an npm script (tsc, vite) with Node's old-space heap
// cap at HEAP_MB, unless NODE_OPTIONS already sets a cap, which then wins (a machine with less memory, or a CI job that
// needs more, sets its own). The whole web type graph no longer fits Node's default cap of about 4 GB (docs/web/web.md,
// "Type-check and build memory"). A launcher rather than `export NODE_OPTIONS=…` in package.json: npm runs scripts
// through cmd.exe on Windows, where the desktop release builds the web bundle.
import { spawnSync } from "node:child_process";
import { constants } from "node:os";
import { fileURLToPath } from "node:url";

export const HEAP_MB = 8192;

// nodeOptions returns NODE_OPTIONS with the cap added, or as it is when it already names one.
export function nodeOptions(current = "") {
  const options = current.trim();
  if (/(^|\s)--max-old-space-size(=|\s)/.test(options)) return options;
  return `${options} --max-old-space-size=${HEAP_MB}`.trim();
}

function main(argv) {
  if (argv.length === 0) {
    console.error("usage: node scripts/heap.mjs <command> [args...]");
    return 2;
  }
  const [command, ...args] = argv;
  const env = { ...process.env, NODE_OPTIONS: nodeOptions(process.env.NODE_OPTIONS ?? "") };
  // On Windows the npm bin shims are .cmd files, which only a shell runs.
  const result = spawnSync(command, args, { stdio: "inherit", env, shell: process.platform === "win32" });
  if (result.error) {
    console.error(`heap.mjs: ${command}: ${result.error.message}`);
    return 127;
  }
  if (result.signal) return 128 + (constants.signals[result.signal] ?? 1);
  return result.status ?? 1;
}

if (process.argv[1] === fileURLToPath(import.meta.url)) process.exit(main(process.argv.slice(2)));
