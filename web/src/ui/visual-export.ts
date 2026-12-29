// On-demand PNG capture, clipboard copy, and download for declarative visual cards and SVG diagrams
// (UI v14 `persona-view` cards, `CardDisplayModal`, `MermaidBlock`, `MermaidViewer`).
// Keeps `html-to-image` lazily loaded through dynamic `import()` so first-screen and idle chunks stay untouched.
import { t } from "../i18n";
import { SCHEME_ATTR } from "../lib/terminal-scheme-attr";
import { checkImageClipboardAvailability, copyExportedImage, type CopyImageResult } from "../views/chat/share-image-clipboard";
import { toast } from "./atoms";

const CAPTURE_EXCLUDE_SELECTOR =
  "[data-card-export-actions], [data-html-card-actions], [data-mermaid-actions], [data-mermaid-source-head], [data-table-copy], [data-code-bar] button";

function exportFilter(node: HTMLElement): boolean {
  if (node instanceof HTMLElement && node.closest(CAPTURE_EXCLUDE_SELECTOR)) return false;
  return true;
}

/** High-DPI export scale capped at 2x so large diagrams stay sharp without exceeding canvas memory limits. */
function exportPixelRatio(): number {
  const dpr = typeof window !== "undefined" && typeof window.devicePixelRatio === "number" ? window.devicePixelRatio : 2;
  return Math.min(Math.max(dpr || 2, 1.5), 2);
}

function sanitizeFileStem(name: string | undefined, fallback: string): string {
  const cleaned = (name ?? "")
    .trim()
    .replace(/[^\p{L}\p{N}_-]+/gu, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 64);
  return cleaned || fallback;
}

function isTransparentColor(value: string): boolean {
  const v = value.trim().toLowerCase();
  if (!v || v === "transparent" || v === "none") return true;
  const rgba = v.match(/^rgba?\(([^)]+)\)$/);
  if (!rgba) return false;
  const parts = rgba[1]!.split(/[\s,/]+/).filter(Boolean);
  return parts.length >= 4 && Number(parts[3]) === 0;
}

/** Resolve an opaque themed background color (light or dark) so exported PNGs never have dark ink on transparent pixels. */
export function resolveThemedBackground(element: HTMLElement): string {
  for (let cur: HTMLElement | null = element; cur; cur = cur.parentElement) {
    const bg = getComputedStyle(cur).backgroundColor;
    if (!isTransparentColor(bg)) return bg;
  }
  const rootStyle = getComputedStyle(document.documentElement);
  for (const prop of ["--v14-card-bg", "--surface", "--page"]) {
    const value = rootStyle.getPropertyValue(prop).trim();
    if (value && !value.startsWith("var(") && !isTransparentColor(value)) return value;
  }
  const dark = document.documentElement.classList.contains("dark");
  const probe = document.createElement("div");
  probe.style.cssText = "position:fixed;left:-10000px;top:0;visibility:hidden;background:var(--surface,var(--page));";
  document.body.appendChild(probe);
  try {
    const computed = getComputedStyle(probe).backgroundColor;
    if (!isTransparentColor(computed)) return computed;
  } finally {
    probe.remove();
  }
  return dark ? "rgb(28, 28, 30)" : "rgb(255, 255, 255)";
}

function inlineSvgComputedStyles(source: HTMLElement, clone: HTMLElement) {
  const srcSvgs = source.querySelectorAll("svg");
  const dstSvgs = clone.querySelectorAll("svg");
  const SVG_PROPS = [
    "fill",
    "fill-opacity",
    "stroke",
    "stroke-opacity",
    "stroke-width",
    "stroke-dasharray",
    "color",
    "font-family",
    "font-size",
    "font-weight",
  ] as const;
  for (let i = 0; i < srcSvgs.length && i < dstSvgs.length; i++) {
    const srcSvg = srcSvgs[i]!;
    const dstSvg = dstSvgs[i]!;
    const srcEls = [srcSvg, ...srcSvg.querySelectorAll("*")];
    const dstEls = [dstSvg, ...dstSvg.querySelectorAll("*")];
    for (let j = 0; j < srcEls.length && j < dstEls.length; j++) {
      const s = srcEls[j]!;
      const d = dstEls[j]!;
      if (!(d instanceof SVGElement || d instanceof HTMLElement)) continue;
      const computed = getComputedStyle(s);
      for (const prop of SVG_PROPS) {
        const attrVal = s.getAttribute(prop);
        const inlineVal = (s as ElementCSSInlineStyle).style?.getPropertyValue(prop);
        if ((attrVal && attrVal.includes("var(")) || (inlineVal && inlineVal.includes("var("))) {
          const resolved = computed.getPropertyValue(prop).trim();
          if (resolved) d.style.setProperty(prop, resolved);
        }
      }
    }
  }
}

export interface CapturePngOptions {
  /** Extra padding (CSS px) around the cloned target when capturing standalone diagrams/SVGs. */
  padding?: number;
  /** Reset CSS transform on the cloned element (e.g. MermaidViewer's panned/zoomed stage). */
  resetTransform?: boolean;
}

/** Render a DOM container (card, v14 diagram, or Mermaid SVG wrapper) to a crisp themed PNG Blob. */
export async function captureElementToPng(element: HTMLElement, options: CapturePngOptions = {}): Promise<Blob> {
  const { toBlob, getFontEmbedCSS } = await import("html-to-image");
  await document.fonts?.ready;

  const backgroundColor = resolveThemedBackground(element);
  const rect = element.getBoundingClientRect();
  const naturalWidth = Math.max(1, Math.round(rect.width || element.scrollWidth || element.offsetWidth || 640));
  const captureHost = document.createElement("div");
  captureHost.setAttribute("aria-hidden", "true");
  captureHost.style.cssText = `position:fixed;left:-10000px;top:0;width:${naturalWidth + (options.padding ?? 0) * 2}px;pointer-events:none;`;

  const rootEl = document.documentElement;
  if (rootEl.classList.contains("dark")) captureHost.classList.add("dark");
  const scheme = rootEl.getAttribute(SCHEME_ATTR);
  if (scheme) captureHost.setAttribute(SCHEME_ATTR, scheme);
  for (const attr of ["data-light-theme", "data-dark-theme", "data-theme-tone", "data-accent"]) {
    const val = rootEl.getAttribute(attr);
    if (val !== null) captureHost.setAttribute(attr, val);
  }

  const wrapper = document.createElement("div");
  wrapper.style.backgroundColor = backgroundColor;
  wrapper.style.boxSizing = "border-box";
  if (options.padding) wrapper.style.padding = `${options.padding}px`;

  const clone = element.cloneNode(true) as HTMLElement;
  clone.querySelectorAll(CAPTURE_EXCLUDE_SELECTOR).forEach((el) => el.remove());
  if (options.resetTransform) {
    clone.style.position = "static";
    clone.style.transform = "none";
    clone.style.left = "auto";
    clone.style.top = "auto";
    clone.style.pointerEvents = "auto";
  }
  clone.style.margin = "0";
  clone.style.maxHeight = "none";
  clone.style.overflow = "visible";

  inlineSvgComputedStyles(element, clone);
  wrapper.appendChild(clone);
  captureHost.appendChild(wrapper);
  document.body.appendChild(captureHost);

  try {
    let fontEmbedCSS = "";
    try {
      fontEmbedCSS = await getFontEmbedCSS(wrapper);
    } catch {
      fontEmbedCSS = "";
    }
    const blob = await toBlob(wrapper, {
      pixelRatio: exportPixelRatio(),
      backgroundColor,
      fontEmbedCSS,
      filter: exportFilter,
    });
    if (!blob?.size || blob.type !== "image/png") {
      throw new Error(t("chat-exportimage.failed"));
    }
    return blob;
  } finally {
    captureHost.remove();
  }
}

/** Copy a rendered element as a PNG image to the clipboard, preserving synchronous user activation. */
export async function copyElementAsPng(element: HTMLElement | null, options?: CapturePngOptions): Promise<CopyImageResult> {
  if (!element) {
    toast(t("chat-exportimage.copy_failed"), "error");
    return { ok: false, reason: "failed" };
  }
  const availability = checkImageClipboardAvailability();
  if (availability === "insecure_context") {
    toast(t("chat-exportimage.copy_requires_secure_context"), "error");
    return { ok: false, reason: "insecure_context" };
  }
  if (availability === "unsupported") {
    toast(t("chat-exportimage.copy_unsupported"), "error");
    return { ok: false, reason: "unsupported" };
  }
  const result = await copyExportedImage(async () => [await captureElementToPng(element, options)]);
  if (result.ok) {
    toast(t("chat-exportimage.copied"), "ok");
  } else if (result.reason === "insecure_context") {
    toast(t("chat-exportimage.copy_requires_secure_context"), "error");
  } else if (result.reason === "unsupported") {
    toast(t("chat-exportimage.copy_unsupported"), "error");
  } else {
    toast(t("chat-exportimage.copy_failed"), "error");
  }
  return result;
}

/** Render a target element to PNG and trigger a browser download. */
export async function downloadElementAsPng(
  element: HTMLElement | null,
  fileStem?: string,
  options?: CapturePngOptions,
): Promise<boolean> {
  if (!element) {
    toast(t("chat-exportimage.failed"), "error");
    return false;
  }
  try {
    const blob = await captureElementToPng(element, options);
    const url = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = url;
    a.download = `${sanitizeFileStem(fileStem, "Persona-diagram")}.png`;
    document.body.appendChild(a);
    try {
      a.click();
    } finally {
      a.remove();
      window.setTimeout(() => URL.revokeObjectURL(url), 1000);
    }
    return true;
  } catch {
    toast(t("chat-exportimage.failed"), "error");
    return false;
  }
}

/** True when a right-click should leave the browser's own context menu alone (Shift+right-click, active text selection inside scope, or link/input). */
export function shouldDeferImageContextMenu(event: React.MouseEvent<HTMLElement>, scope: HTMLElement | null): boolean {
  if (event.shiftKey && !window.personaDesktop) return true;
  const sel = typeof window !== "undefined" ? window.getSelection() : null;
  if (sel && !sel.isCollapsed && sel.anchorNode && scope?.contains(sel.anchorNode)) return true;
  const target = event.target instanceof Element ? event.target : null;
  if (target?.closest("a, input, textarea, select, [contenteditable='true']")) return true;
  return false;
}
