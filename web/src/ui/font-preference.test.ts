// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import * as fontFaces from "./font-faces";
import { applyFonts, cacheSharedFonts, fontSettings, setBrowserFonts, FONT_FALLBACKS, FONT_KEY, FONT_PRESETS, FONT_SERIF, SERIF_LATIN_RANGE, SERIF_PROSE_CSS, fontPreference, normalizeFonts, quoteFont, setFontChoice, validFontFamily } from "./font-preference";

const bootstrap = [...readFileSync("index.html", "utf8").matchAll(/<script>([\s\S]*?)<\/script>/g)].map((m) => m[1]).find((s) => s.includes('"persona.font"'))!;
new Function(bootstrap)();
const style = () => document.getElementById("persona-font");
beforeEach(() => { localStorage.clear(); document.documentElement.removeAttribute("style"); applyFonts(); });
afterEach(() => { localStorage.clear(); document.documentElement.removeAttribute("style"); applyFonts(); });

describe("browser-local font preference", () => {
  it("adds nothing by default, changes families independently, and removes the stylesheet on reset", () => {
    expect(style()).toBeNull();
    setFontChoice("sans", { preset: "georgia" });
    expect(style()!.textContent).toContain('"Georgia", ' + FONT_FALLBACKS.sans);
    expect(style()!.textContent).not.toContain("--font-mono:");
    setFontChoice("mono", { preset: "menlo" });
    setFontChoice("sans", { preset: "default" });
    expect(style()!.textContent).toContain('"Menlo"');
    expect(style()!.textContent).not.toContain("--font-sans:");
    setFontChoice("mono", { preset: "default" });
    expect(style()).toBeNull();
    expect(fontSettings().browser).toBe(true);
  });
  it("keeps the theme default behind an explicit choice, notices late theme changes, and restores it without touching the inline token", async () => {
    document.documentElement.style.setProperty("--font-sans", "Arial, sans-serif");
    setFontChoice("sans", { preset: "georgia" });
    expect(style()!.textContent).toContain('"Georgia", Arial, sans-serif !important');
    document.documentElement.style.setProperty("--font-sans", "Verdana, sans-serif");
    await Promise.resolve();
    expect(style()!.textContent).toContain('"Georgia", Verdana, sans-serif !important');
    setFontChoice("sans", { preset: "default" });
    expect(style()).toBeNull();
    expect(document.documentElement.style.getPropertyValue("--font-sans")).toBe("Verdana, sans-serif");
  });
  it("follows another tab's changes and storage resets", () => {
    localStorage.setItem(FONT_KEY, JSON.stringify({ mono: { preset: "consolas" } }));
    dispatchEvent(new StorageEvent("storage", { key: FONT_KEY }));
    expect(style()!.textContent).toContain('"Consolas"');
    localStorage.clear(); dispatchEvent(new StorageEvent("storage", { key: null }));
    expect(style()).toBeNull();
  });
  it("rejects malformed values and CSS injection while quoting installed family names", () => {
    for (const family of ["", " ", "A,B", "A; color:red", "A{X}", "</style>", "A\nB", "X".repeat(101), null]) expect(validFontFamily(family)).toBe(false);
    const family = 'A "B" \\ C';
    setFontChoice("sans", { preset: "custom", family });
    expect(fontPreference().sans.family).toBe(family);
    expect(style()!.textContent).toContain(quoteFont(family));
    expect(normalizeFonts({ mono: { preset: "__proto__" } }).mono.preset).toBe("default");
    localStorage.setItem(FONT_KEY, "{"); applyFonts(); expect(style()).toBeNull();
  });
  it("renders the exact runtime CSS before paint for every preset, custom escaping and invalid stored shape", () => {
    const cases: unknown[] = [null, [], 1, "bad", {}, { sans: null, mono: [] }, { sans: { preset: "__proto__" } }];
    for (const kind of ["sans", "mono"] as const) for (const preset of Object.keys(FONT_PRESETS[kind])) cases.push({ [kind]: { preset } });
    for (const family of ['A "B" \\ C', " 本地字体 ", "A; color:red", "A\nB", "X".repeat(101)]) cases.push({ sans: { preset: "custom", family }, mono: { preset: "menlo" } }); // i18n-ignore
    for (const value of cases) {
      localStorage.setItem(FONT_KEY, JSON.stringify(value)); applyFonts();
      const expected = style()?.textContent ?? null;
      style()?.remove();
      dispatchEvent(new StorageEvent("storage", { key: FONT_KEY }));
      expect(style()?.textContent ?? null, JSON.stringify(value)).toBe(expected);
      expect(document.querySelectorAll("#persona-font").length).toBeLessThanOrEqual(1);
    }
  });

  it("keeps a legacy choice local and caches Hub defaults behind it until the override is disabled", () => {
    localStorage.setItem(FONT_KEY, JSON.stringify({ sans: { preset: "georgia" }, mono: { preset: "consolas" } }));
    const shared = normalizeFonts({ sans: { preset: "inter" }, mono: { preset: "jetbrains" } });
    cacheSharedFonts(shared);
    expect(fontSettings()).toEqual({
      fonts: normalizeFonts({ sans: { preset: "georgia" }, mono: { preset: "consolas" } }),
      shared,
      browser: true,
    });
    setBrowserFonts(false);
    expect(fontSettings()).toEqual({ fonts: shared, shared, browser: false });
    const css = style()?.textContent;
    style()?.remove();
    dispatchEvent(new StorageEvent("storage", { key: FONT_KEY }));
    expect(style()?.textContent).toBe(css);
  });
  it("puts the adjusted local faces immediately after the webfonts before paint and at runtime", () => {
    expect(FONT_FALLBACKS.sans).toMatch(/^Inter, "Inter Fallback", /);
    expect(FONT_FALLBACKS.mono).toMatch(/^"JetBrains Mono", "JetBrains Mono Fallback", /);
    localStorage.setItem(FONT_KEY, JSON.stringify({ sans: { preset: "system" }, mono: { preset: "system" } }));
    dispatchEvent(new StorageEvent("storage", { key: FONT_KEY }));
    const early = style()!.textContent;
    expect(early).toContain(`--font-sans: system-ui, ${FONT_FALLBACKS.sans} !important;`);
    expect(early).toContain(`--font-mono: ui-monospace, ${FONT_FALLBACKS.mono} !important;`);
    applyFonts();
    expect(style()!.textContent).toBe(early);
  });
  it("retains CJK and symbol fallbacks and makes no font download declaration", () => {
    setFontChoice("sans", { preset: "custom", family: "Arial" });
    setFontChoice("mono", { preset: "system" });
    expect(style()!.textContent).toContain('"PingFang SC"');
    expect(style()!.textContent).toContain("ui-monospace");
    expect(style()!.textContent).not.toMatch(/@font-face|url\(/);
  });
  it("keeps the serif stack with metric-adjusted fallbacks, calibrated x-height/leading, and no SimSun identical to before-paint bootstrap", () => {
    expect(FONT_SERIF).toMatch(/^"Source Serif 4 Variable", "Source Serif 4 Fallback", "Source Serif 4 Fallback Times", "Source Serif 4 Fallback DejaVu", Georgia, /);
    expect(FONT_SERIF).not.toContain("SimSun");
    for (const family of ["Songti SC", "Hiragino Mincho ProN", "Noto Serif CJK SC", "Source Han Serif SC"]) {
      expect(FONT_SERIF).toContain(`"${family}"`);
    }
    expect(bootstrap).not.toContain("SimSun");
    expect(bootstrap).toContain(FONT_SERIF);
    expect(bootstrap).toContain(SERIF_LATIN_RANGE);
    const loadSerif = vi.spyOn(fontFaces, "loadSerifFontFaces").mockResolvedValue(undefined);
    try {
      localStorage.setItem(FONT_KEY, JSON.stringify({ sans: { preset: "default" } }));
      applyFonts();
      expect(loadSerif).not.toHaveBeenCalled();

      localStorage.setItem(FONT_KEY, JSON.stringify({ sans: { preset: "inter" }, mono: { preset: "menlo" } }));
      applyFonts();
      expect(loadSerif).not.toHaveBeenCalled();

      localStorage.setItem(FONT_KEY, JSON.stringify({ sans: { preset: "serif" } }));
      applyFonts();
      expect(loadSerif).toHaveBeenCalledTimes(1);
      const css = style()!.textContent!;
      expect(css).toBe(SERIF_PROSE_CSS);
      expect(css).toContain(`font-family: ${FONT_SERIF};`);
      expect(css).toContain("font-size: calc(0.9375rem * var(--text-scale, 1));");
      expect(css).toContain("line-height: 1.78;");
      expect(css).toContain("font-size: calc(var(--chat-body) * 15 / 14 * var(--text-scale, 1)) !important; line-height: 1.68 !important;");
      expect(css).toContain("font-size: calc(.88em * 14 / 15);");
      expect(css).toContain("font-size: calc(.92em * 14 / 15);");
      expect(css).toContain("font-size: calc(.94em * 14 / 15);");
      expect(css).not.toContain("url(");
      expect(css).not.toMatch(/--font-sans:/);

      style()?.remove();
      dispatchEvent(new StorageEvent("storage", { key: FONT_KEY }));
      expect(style()!.textContent).toBe(css);
    } finally {
      loadSerif.mockRestore();
    }
  });

  it("keeps font-startup deferred serif loading off default sans and enables it only for serif preset", async () => {
    const loadFaces = vi.fn(async () => undefined);
    const loadSerif = vi.fn(async () => undefined);
    vi.doMock("./font-faces", () => ({ loadFontFaces: loadFaces, loadSerifFontFaces: loadSerif }));
    try {
      vi.resetModules();
      await import("./font-startup");
      localStorage.clear();
      dispatchEvent(new Event("persona-font-startup"));
      expect(loadFaces).toHaveBeenCalledTimes(1);
      expect(loadSerif).not.toHaveBeenCalled();

      vi.resetModules();
      await import("./font-startup");
      localStorage.setItem(FONT_KEY, JSON.stringify({ sans: { preset: "serif" } }));
      dispatchEvent(new Event("persona-font-startup"));
      expect(loadFaces).toHaveBeenCalledTimes(2);
      expect(loadSerif).toHaveBeenCalledTimes(1);
    } finally {
      vi.doUnmock("./font-faces");
      vi.resetModules();
    }
  });
});
