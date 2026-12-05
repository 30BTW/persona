/// <reference types="node" />
import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";

const read = (file: string) => readFileSync(new URL(file, import.meta.url), "utf8");
const staticImports = (source: string) => [...source.matchAll(/^import[^;]*from\s+["']([^"']+)["']/gm)].map((m) => m[1]);

describe("attention card loading", () => {
  it("keeps the card out of Home's first-screen chunk and ExtensionChart behind OverviewChart", () => {
    const home = read("../../Home.tsx");
    const lazy = read("./AttentionCard.lazy.tsx");
    const card = read("./AttentionCard.tsx");
    expect(staticImports(home)).toContain("./overview/attention/AttentionCard.lazy");
    expect(staticImports(home)).not.toContain("./overview/attention/AttentionCard");
    expect(home).toMatch(/<Suspense fallback=\{null\}>\s*<AttentionCard \/>/);
    expect(lazy).toMatch(/lazyPage\(\(\) => import\("\.\/AttentionCard"\).*\{ idle: true \}/);
    expect(staticImports(card)).toContain("../charts/OverviewChart");
    expect(staticImports(card).some((path) => path.endsWith("/ExtensionChart"))).toBe(false);
  });

  it("keeps manager routing and hub push reads independent", () => {
    const api = read("./api.ts");
    expect(api).toContain("Promise.allSettled");
    expect(api).toContain("stampedHeaders(chosenManager()");
    expect(api).toContain("fetchPushDailyStats(14");
    expect(api).not.toContain("hub.ln_intercepts");
  });
  it("resolves the deferred component", async () => {
    const loaded = await import("./AttentionCard");
    expect(typeof loaded.AttentionMetricsCard).toBe("function");
  });
});
