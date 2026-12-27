import type { MermaidFrameRender, MermaidFrameWindow } from "./mermaid-frame";
import {
  MERMAID_FRAME_BASE_CSS,
  personaMermaidConfig,
  polishMermaidSvg,
  resolvePersonaPalette,
  withZoomSafeMeasure,
} from "./mermaid-theme";

type Mermaid = (typeof import("mermaid"))["default"];

let loader: Promise<Mermaid> | null = null;
let themeKey: string | null = null;
let baseStyleReady = false;

function resolveFontFaceUrls(cssText: string, baseHref: string | null): string {
  if (!baseHref) return cssText;
  return cssText.replace(/url\(\s*(["']?)([^"')]+)\1\s*\)/gi, (match, quote: string, rawUrl: string) => {
    const trimmed = rawUrl.trim();
    if (!trimmed || /^(?:data:|blob:|https?:|\/\/)/i.test(trimmed)) return match;
    try {
      const resolved = new URL(trimmed, baseHref).href;
      return `url(${quote || '"'}${resolved}${quote || '"'})`;
    } catch {
      return match;
    }
  });
}

function syncHostFontFaces(): string {
  const rules: string[] = [];
  try {
    const sheets = window.parent?.document?.styleSheets;
    if (!sheets) return "";
    for (const sheet of sheets) {
      let cssRules: CSSRuleList;
      try {
        cssRules = sheet.cssRules;
      } catch {
        continue;
      }
      for (const rule of cssRules) {
        if (rule.type === CSSRule.FONT_FACE_RULE) {
          rules.push(resolveFontFaceUrls(rule.cssText, sheet.href));
        }
      }
    }
  } catch {
    return "";
  }
  return rules.join("\n");
}

function ensureBaseStyle() {
  if (baseStyleReady) return;
  baseStyleReady = true;
  const style = document.createElement("style");
  const fontFaces = syncHostFontFaces();
  style.textContent = fontFaces ? `${fontFaces}\n${MERMAID_FRAME_BASE_CSS}` : MERMAID_FRAME_BASE_CSS;
  document.head.append(style);
}

function load(signal: AbortSignal): Promise<Mermaid> {
  if (loader) return loader;
  const pending = import("mermaid").then((m) => m.default);
  loader = pending;
  const reset = () => { if (loader === pending) loader = null; };
  signal.addEventListener("abort", reset, { once: true });
  void pending.then(
    () => signal.removeEventListener("abort", reset),
    () => { reset(); signal.removeEventListener("abort", reset); },
  );
  return pending;
}

const render: MermaidFrameRender = async (id, code, dark, signal, chartColors) => {
  signal.throwIfAborted();
  ensureBaseStyle();
  const m = await load(signal);
  signal.throwIfAborted();
  const palette = resolvePersonaPalette(dark, window.parent?.document);
  const wantKey = `${dark ? "dark" : "light"}:${palette.surface}:${palette.ink}:${palette.lineStrong}:${palette.accent}`;
  if (themeKey !== wantKey) {
    m.initialize(personaMermaidConfig(dark, chartColors, palette));
    themeKey = wantKey;
  }
  try {
    await m.parse(code);
  } catch (error) {
    const message = error instanceof Error ? error.message : String(error);
    if (/parse error|syntax|expecting|lexical|no diagram type detected/i.test(message)) {
      throw Object.assign(new Error(message), { name: "MermaidSyntaxError" });
    }
    throw error;
  }
  signal.throwIfAborted();
  const scratch = document.createElement("div");
  document.body.append(scratch);
  try {
    if (document.fonts?.ready) {
      await Promise.race([document.fonts.ready, new Promise((r) => setTimeout(r, 150))]);
    }
    const { svg } = await withZoomSafeMeasure(() => m.render(id, code, scratch));
    signal.throwIfAborted();
    // Mermaid can emit absolute marker URLs. Keep them local to the returned SVG and independent of the frame URL.
    const localized = svg.replace(/(\bmarker-(?:start|mid|end)="url\()about\\?:(?:\\?\/\\?\/)?blank(?=#[\w-]+\)")/g, "$1");
    return polishMermaidSvg(localized, dark, document);
  } finally {
    scratch.remove();
  }
};

(window as MermaidFrameWindow).personaMermaidRender = render;
