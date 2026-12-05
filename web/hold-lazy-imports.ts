import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import type { Plugin } from "vite";
import earlyEntries from "./src/i18n/early-entries.json";

const sourceDir = join(dirname(fileURLToPath(import.meta.url)), "src");
export const earlyEntryIds = new Set(earlyEntries.map((entry) => join(sourceDir, entry).replace(/\\/g, "/")));

// Vite can preload a lazy chunk and its static dependencies while its import waits for strings. startupPreload
// checks the statically reachable code of both the unwrapped startup imports and the early entries.
export const holdLazyImports = {
  name: "hold-lazy-imports",
  apply: "build",
  renderDynamicImport: ({ moduleId, targetModuleId }: { moduleId: string; targetModuleId: string | null }) => {
    if (moduleId.includes("/src/admin/") || targetModuleId?.startsWith("\0i18n-catalog:") || /\/src\/modules\/[^/]+\/standalone\.tsx$/.test(targetModuleId ?? "")) return null;
    const early = earlyEntryIds.has(targetModuleId ?? "");
    if (!early && moduleId.endsWith("/src/main.tsx")) return null;
    const gate = early ? "__personaI18nEarly" : "__personaI18nRest";
    return { left: `Promise.resolve(globalThis.${gate}?.()).then(()=>import(`, right: "))" };
  },
} satisfies Plugin;
