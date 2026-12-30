// The before-paint cache holds the effective font choices for this origin.
import { useSyncExternalStore } from "react";
import { loadSerifFontFaces } from "./font-faces";
export const FONT_KEY = "persona.font";
export const FONT_STYLE_ID = "persona-font";
export const FONT_PRESETS = {
  sans: { inter: "Inter", jetbrains: "JetBrains Mono", system: "system-ui", serif: "Georgia", georgia: "Georgia", sourceHan: "Source Han Serif SC" },
  mono: { jetbrains: "JetBrains Mono", system: "ui-monospace", sfMono: "SF Mono", fira: "Fira Code", cascadia: "Cascadia Code", menlo: "Menlo", consolas: "Consolas" },
} as const;
export type FontKind = keyof typeof FONT_PRESETS;
export interface FontChoice { preset: string; family?: string }
export interface FontPreference { sans: FontChoice; mono: FontChoice }
export const SERIF_LATIN_RANGE = "U+20-7E,U+A0-FF,U+131,U+152-153,U+1D5-1D8,U+1DB-1DC,U+2BB-2BC,U+2C6,U+2DA,U+2DC,U+300-304,U+308-309,U+323,U+329,U+1EA0-1EA1,U+1EA4-1EAD,U+1EB8-1EB9,U+1EBE-1EC7,U+1ECC-1ECD,U+1ED0-1ED9,U+2002,U+2009,U+200B,U+2013-2014,U+2018-201A,U+201C-201E,U+2022,U+2026,U+2032-2033,U+2039-203A,U+2044,U+20AC,U+2122,U+2191,U+2193,U+2212,U+2215";
export const FONT_SERIF = '"Source Serif 4 Variable", "Source Serif 4 Fallback", "Source Serif 4 Fallback Times", "Source Serif 4 Fallback DejaVu", Georgia, "Songti SC", "Hiragino Mincho ProN", "Noto Serif CJK SC", "Source Han Serif SC", serif';
// Metric-adjusted local fallbacks matching Source Serif 4 Variable (ascent 103.6%, descent 33.5%, line-gap 0%)
// so serif cold loads avoid FOUT layout shift while adding zero bytes to FIRST_SCREEN_BUDGET on default sans.
const SERIF_FALLBACK_FACES = [
  ['"Source Serif 4 Fallback"', "normal", "100 500", 'local("Georgia")', "101%", "102.57%", "33.17%"],
  ['"Source Serif 4 Fallback"', "normal", "600 900", 'local("Georgia Bold")', "96%", "107.92%", "34.90%"],
  ['"Source Serif 4 Fallback"', "italic", "100 900", 'local("Georgia Italic")', "97%", "106.80%", "34.54%"],
  ['"Source Serif 4 Fallback Times"', "normal", "100 500", 'local("Times New Roman"), local("Liberation Serif")', "117%", "88.55%", "28.63%"],
  ['"Source Serif 4 Fallback Times"', "normal", "600 900", 'local("Times New Roman Bold"), local("Liberation Serif Bold")', "113%", "91.68%", "29.65%"],
  ['"Source Serif 4 Fallback Times"', "italic", "100 900", 'local("Times New Roman Italic"), local("Liberation Serif Italic")', "107%", "96.82%", "31.31%"],
  ['"Source Serif 4 Fallback DejaVu"', "normal", "100 500", 'local("DejaVu Serif")', "92%", "112.61%", "36.41%"],
  ['"Source Serif 4 Fallback DejaVu"', "normal", "600 900", 'local("DejaVu Serif Bold")', "86%", "120.47%", "38.95%"],
  ['"Source Serif 4 Fallback DejaVu"', "italic", "100 900", 'local("DejaVu Serif Italic"), local("DejaVu Serif")', "85%", "121.88%", "39.41%"],
].map(([family, style, weight, src, adjust, ascent, descent]) =>
  `@font-face { font-family: ${family}; font-style: ${style}; font-weight: ${weight}; src: ${src}; size-adjust: ${adjust}; ascent-override: ${ascent}; descent-override: ${descent}; line-gap-override: 0%; unicode-range: ${SERIF_LATIN_RANGE}; }`
).join(" ");
// Calibrate serif prose x-height (~1.07x / 15px equivalent for 14px Inter) and leading (+0.08) without
// hard-coded px sizes, preserving --text-scale and counter-scaling inline code (14/15) so monospace stays unchanged.
export const SERIF_PROSE_CSS =
  `@layer properties, theme, base, components, utilities; ${SERIF_FALLBACK_FACES} ` +
  `.prose-j.prose-j { font-family: ${FONT_SERIF}; font-size: calc(0.9375rem * var(--text-scale, 1)); line-height: 1.78; } ` +
  `.prose-j.prose-j.prose-sm { font-size: calc(0.8125rem * 15 / 14 * var(--text-scale, 1)); line-height: 1.73; } ` +
  `.prose-j.prose-j.prose-compact { font-size: calc(0.8125rem * 15 / 14 * var(--text-scale, 1)); line-height: 1.63; } ` +
  `.prose-j.prose-j code:not(pre code) { font-size: calc(.88em * 14 / 15); } ` +
  `.prose-j.prose-j:where(.prose-compact, .card-ui *, [data-export-sheet] *, [data-work-detail] *) code:not(pre code) { font-size: calc(.94em * 14 / 15); } ` +
  `[data-chat-scroll] [data-answer]:not(:where([data-work-detail] *, .card-ui *, [data-export-sheet] *)) > .prose-j.prose-j:not(.prose-compact):lang(zh) code:not(pre code):not(:where(.card-ui *, [data-export-sheet] *)) { font-size: calc(.92em * 14 / 15); } ` +
  `@layer utilities { :is([data-answer], [data-share-body-root]) .prose-j.prose-j:not(.prose-compact), [data-share-user-bubble].prose-j.prose-j { font-size: calc(var(--chat-body) * 15 / 14 * var(--text-scale, 1)) !important; line-height: 1.68 !important; } [data-chat-scroll] [data-answer]:not(:where([data-work-detail] *, .card-ui *, [data-export-sheet] *)) > .prose-j.prose-j:not(.prose-compact):lang(zh) { line-height: 1.78 !important; } }`;
const DEFAULT: FontChoice = { preset: "default" };
// index.html's before-paint copy is checked against this implementation by font-preference.test.ts.
export const FONT_FALLBACKS = {
  sans: 'Inter, "Inter Fallback", "Inter Fallback DejaVu", -apple-system, BlinkMacSystemFont, "SF Pro Text", "PingFang SC", "Hiragino Sans GB", "Microsoft YaHei", ui-sans-serif, system-ui, sans-serif',
  mono: '"JetBrains Mono", "JetBrains Mono Fallback", "SF Mono", "DejaVu Sans Mono", "Liberation Mono", ui-monospace, Menlo, Consolas, monospace',
};
/** One installed family, not CSS, a list, a URL, or a control sequence. */
export function validFontFamily(value: unknown): value is string {
  return typeof value === "string" && value.trim().length > 0 && value.trim().length <= 100 && !/[\u0000-\u001f\u007f,;{}<>]/u.test(value);
}
export function normalizeFonts(raw: unknown): FontPreference {
  const obj = raw && typeof raw === "object" ? raw as Record<string, unknown> : {};
  const one = (kind: FontKind): FontChoice => {
    const value = obj[kind];
    if (!value || typeof value !== "object") return DEFAULT;
    const { preset, family } = value as FontChoice;
    if (preset === "custom" && validFontFamily(family)) return { preset, family: family.trim() };
    if (typeof preset === "string" && Object.hasOwn(FONT_PRESETS[kind], preset)) return { preset };
    return DEFAULT;
  };
  return { sans: one("sans"), mono: one("mono") };
}
interface FontSettings {
  fonts: FontPreference;
  browser: boolean;
  shared: FontPreference;
}
const stored = () => {
  try { return localStorage.getItem(FONT_KEY); }
  catch { return null; }
};
function readSettings(cached: string | null): FontSettings {
  let raw;
  try { raw = JSON.parse(cached ?? "null"); } catch { raw = null; }
  const fonts = normalizeFonts(raw);
  // Treat choices made before Hub sync as a browser override. Never upload them implicitly.
  const browser = raw?.browser === true || (raw?.browser === undefined && Object.values(fonts).some((choice) => choice.preset !== "default"));
  return { fonts, browser, shared: browser ? normalizeFonts(raw?.shared) : fonts };
}
export const fontSettings = () => readSettings(stored());
export const fontPreference = () => fontSettings().fonts;
export function fontFamily(kind: FontKind, choice: FontChoice): string | null {
  if (choice.preset === "custom") return validFontFamily(choice.family) ? choice.family.trim() : null;
  return (FONT_PRESETS[kind] as Record<string, string>)[choice.preset] ?? null;
}
export const quoteFont = (family: string) => `"${family.replace(/\\/g, "\\\\").replace(/"/g, '\\"')}"`;
export function fontCSS(value: FontPreference, inline: CSSStyleDeclaration): string {
  const declarations = (["sans", "mono"] as const).flatMap((kind) => {
    if (kind === "sans" && value.sans.preset === "serif") return [];
    const family = fontFamily(kind, value[kind]);
    if (!family) return [];
    const first = value[kind].preset === "system" ? family : quoteFont(family);
    // Explicit choices win over inline theme defaults. Reset removes only the chosen family's declaration.
    return [`--font-${kind}: ${first}, ${inline.getPropertyValue(`--font-${kind}`) || FONT_FALLBACKS[kind]} !important;`, ...(kind === "mono" ? ["--font-inline-code: var(--font-mono);"] : [])];
  });
  const rule = declarations.length ? `:root { ${declarations.join(" ")} }` : "";
  return rule + (value.sans.preset === "serif" ? SERIF_PROSE_CSS : "");
}
export function applyFonts(doc: Document = document) {
  const pref = fontPreference();
  const css = fontCSS(pref, doc.documentElement.style);
  if (pref.sans.preset === "serif" && doc === document) void loadSerifFontFaces();
  let style = doc.getElementById(FONT_STYLE_ID);
  if (!css) { style?.remove(); return; }
  if (!style) { style = doc.createElement("style"); style.id = FONT_STYLE_ID; doc.head.append(style); }
  if (style.textContent !== css) style.textContent = css;
}
const listeners = new Set<() => void>();
const subscribe = (listener: () => void) => { listeners.add(listener); return () => { listeners.delete(listener); }; };
export function useFontSettings(): FontSettings {
  return readSettings(useSyncExternalStore(subscribe, stored));
}
function storeFonts({ fonts, browser, shared }: FontSettings) {
  try {
    localStorage.setItem(FONT_KEY, JSON.stringify({ ...fonts, browser, ...(browser ? { shared } : {}) }));
  } catch { return false; }
  applyFonts();
  listeners.forEach((l) => l());
  return true;
}
export function cacheSharedFonts(shared: FontPreference) {
  const current = fontSettings();
  return storeFonts({ fonts: current.browser ? current.fonts : shared, browser: current.browser, shared });
}
export function setBrowserFonts(browser: boolean) {
  const current = fontSettings();
  return storeFonts({ ...current, browser, fonts: browser ? current.fonts : current.shared });
}
export function setFontChoice(kind: FontKind, choice: FontChoice) {
  const current = fontSettings();
  return storeFonts({ ...current, browser: true, fonts: normalizeFonts({ ...current.fonts, [kind]: choice }) });
}
if (typeof window !== "undefined") {
  addEventListener("storage", (event) => {
    if (event.key !== null && event.key !== FONT_KEY) return;
    if (fontPreference().sans.preset === "serif") void loadSerifFontFaces();
    listeners.forEach((l) => l());
  });
}
