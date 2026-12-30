// Vitest setup (vite.config.ts): Node's compile cache for the test workers (#23131). Every test file runs in a fresh
// worker process that loads jsdom, React and Vitest's own runtime again; with NODE_COMPILE_CACHE set for the workers
// (test-scheduling.ts testCompileCacheEnv), Node reuses the code V8 compiled for those files instead of compiling them
// once per file. Node writes what it compiled when the process exits, but Vitest stops each worker with SIGTERM, so
// the cache would never fill: this writes it as the file's tests end.
//
// In CI containers (`CI=true`), every shard starts with a fresh workspace and many parallel workers finishing heavy
// jsdom files at once can contend on the shared cache directory and stall `flushCompileCache()` past Vitest's hook
// timeout. Skip the per-file synchronous flush under CI and flush at most once per worker process locally.
import module from "node:module";
import { afterAll } from "vitest";

const FLUSHED = Symbol.for("persona.compileCacheFlushed");

afterAll(() => {
  if (process.env.CI) return;
  const g = globalThis as Record<PropertyKey, unknown>;
  if (g[FLUSHED]) return;
  g[FLUSHED] = true;
  module.flushCompileCache?.();
}, 30_000);
