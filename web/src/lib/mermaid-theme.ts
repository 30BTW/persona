// Persona-native Mermaid visual theme and SVG post-processing (loaded only inside the lazy Mermaid render frame).

const FONT = `"Inter","Inter Fallback",-apple-system,BlinkMacSystemFont,"Segoe UI","PingFang SC","Hiragino Sans GB","Noto Sans CJK SC",sans-serif`;
// Map to Persona's @theme typography tokens with exact rem fallbacks for the isolated about:blank render frame (1rem = 16px).
const FONT_SIZE_NODE = "var(--text-meta, 0.8125rem)";
const FONT_SIZE_EDGE = "var(--text-submeta, 0.71875rem)";
const FONT_SIZE_MESSAGE = "var(--text-tree-row, 0.78125rem)";

export interface PersonaPalette {
  surface: string;
  page: string;
  inset: string;
  ink: string;
  ink2: string;
  ink3: string;
  line: string;
  lineStrong: string;
  accent: string;
}

const DEFAULT_LIGHT_PALETTE: PersonaPalette = {
  surface: "#ffffff",
  page: "#f7f7f9",
  inset: "#f5f5f7",
  ink: "#111113",
  ink2: "#505059",
  ink3: "#7c7c88",
  line: "#e4e4e9",
  lineStrong: "#d0d0d8",
  accent: "#0285ff",
};

const DEFAULT_DARK_PALETTE: PersonaPalette = {
  surface: "#161618",
  page: "#111113",
  inset: "#101012",
  ink: "#f0f0f4",
  ink2: "#a3a3ab",
  ink3: "#747482",
  line: "#26262e",
  lineStrong: "#363640",
  accent: "#3d9aff",
};

function readHostVar(style: CSSStyleDeclaration | null, name: string, fallback: string): string {
  const val = style?.getPropertyValue(name).trim();
  return val && /^#[0-9a-f]{3,8}$|^rgba?\(/i.test(val) ? val : fallback;
}

/** Read Persona's live theme tokens from the host document so custom tones (Graphite/Warm/Cool) stay synced. */
export function resolvePersonaPalette(dark: boolean, hostDoc?: Document | null): PersonaPalette {
  const base = dark ? DEFAULT_DARK_PALETTE : DEFAULT_LIGHT_PALETTE;
  try {
    const root = hostDoc?.documentElement;
    const cs = root ? hostDoc.defaultView?.getComputedStyle(root) ?? null : null;
    if (!cs) return base;
    return {
      surface: readHostVar(cs, "--surface", base.surface),
      page: readHostVar(cs, "--page", base.page),
      inset: readHostVar(cs, "--inset", base.inset),
      ink: readHostVar(cs, "--ink", base.ink),
      ink2: readHostVar(cs, "--ink-2", base.ink2),
      ink3: readHostVar(cs, "--ink-3", base.ink3),
      line: readHostVar(cs, "--line", base.line),
      lineStrong: readHostVar(cs, "--line-strong", base.lineStrong),
      accent: readHostVar(cs, "--accent", base.accent),
    };
  } catch {
    return base;
  }
}

function mixHex(a: string, b: string, weightA: number): string {
  const ra = parseColor(a), rb = parseColor(b);
  if (!ra || !rb) return a;
  const mix = (i: number) => Math.round(ra[i] * weightA + rb[i] * (1 - weightA)).toString(16).padStart(2, "0");
  return `#${mix(0)}${mix(1)}${mix(2)}`;
}

function buildThemeVars(dark: boolean, p: PersonaPalette) {
  const nodeFill = dark ? mixHex(p.ink, p.surface, 0.055) : p.page;
  const secondFill = dark ? mixHex(p.ink, p.surface, 0.03) : p.inset;
  const clusterFill = dark ? mixHex(p.page, p.inset, 0.5) : p.inset;
  const edgeLine = dark ? mixHex(p.ink2, p.surface, 0.56) : mixHex(p.ink2, p.surface, 0.62);
  const edgeBg = dark ? mixHex(p.ink, p.surface, 0.035) : p.surface;
  return {
    darkMode: dark,
    background: p.surface,
    fontFamily: FONT,
    fontSize: FONT_SIZE_NODE,
    primaryColor: nodeFill,
    primaryTextColor: p.ink,
    primaryBorderColor: p.lineStrong,
    secondaryColor: secondFill,
    secondaryTextColor: p.ink2,
    secondaryBorderColor: p.line,
    tertiaryColor: clusterFill,
    tertiaryTextColor: p.ink2,
    tertiaryBorderColor: p.line,
    mainBkg: nodeFill,
    secondBkg: secondFill,
    nodeBorder: p.lineStrong,
    nodeTextColor: p.ink,
    textColor: p.ink,
    titleColor: p.ink,
    lineColor: edgeLine,
    arrowheadColor: edgeLine,
    edgeLabelBackground: edgeBg,
    clusterBkg: clusterFill,
    clusterBorder: p.lineStrong,
    defaultLinkColor: edgeLine,
    actorBkg: nodeFill,
    actorBorder: p.lineStrong,
    actorTextColor: p.ink,
    actorLineColor: p.lineStrong,
    signalColor: edgeLine,
    signalTextColor: p.ink,
    labelBoxBkgColor: secondFill,
    labelBoxBorderColor: p.line,
    labelTextColor: p.ink2,
    loopTextColor: p.ink2,
    noteBkgColor: secondFill,
    noteBorderColor: p.lineStrong,
    noteTextColor: p.ink2,
    activationBkgColor: dark ? mixHex(p.ink, p.surface, 0.1) : p.line,
    activationBorderColor: p.ink3,
    sequenceNumberColor: dark ? p.page : p.surface,
    attributeBackgroundColorOdd: secondFill,
    attributeBackgroundColorEven: nodeFill,
    labelColor: p.ink,
    fillType0: nodeFill,
    fillType1: secondFill,
    fillType2: dark ? "#172336" : "#eef4ff",
    fillType3: dark ? "#14291e" : "#f0fdf4",
    fillType4: dark ? "#2c2313" : "#fffbeb",
    fillType5: dark ? "#2f191c" : "#fef2f2",
    cScale0: nodeFill,
    cScale1: secondFill,
    cScale2: dark ? "#1e324d" : "#dbeafe",
    cScale3: dark ? "#193626" : "#dcfce7",
    cScale4: dark ? "#382c16" : "#fef3c7",
    cScale5: dark ? "#3d1e22" : "#fee2e2",
  };
}

function buildThemeCSS(dark: boolean, p: PersonaPalette): string {
  const edgeBg = dark ? mixHex(p.ink, p.surface, 0.04) : p.surface;
  const edgeBorder = dark ? mixHex(p.lineStrong, p.line, 0.5) : p.line;
  const edgeText = p.ink2;
  const clusterTitle = p.ink2;
  return [
    // Strip Mermaid v12's default neo gray drop-shadow (rgba(185,185,185,1)), which looks like double-border ghosting in dark mode.
    `[data-look="neo"].node rect, [data-look="neo"].node polygon, [data-look="neo"].node path, [data-look="neo"].node circle, [data-look="neo"].node ellipse, [data-look="neo"].cluster rect, [data-look="neo"].node .outer-path, .node rect, .node polygon, .node path, .cluster rect { filter: none !important; }`,
    `.node rect, .node circle, .node ellipse, .node polygon, .node path { stroke-width: 1.2px; }`,
    `.node .label rect { fill: none !important; stroke: none !important; }`,
    `.node polygon, .node path.persona-decision { stroke-linejoin: round; }`,
    // Match exact 13px / 400 / 1.5 iframe layout metrics so CJK fonts never overflow or clip node borders.
    `.node .label, .nodeLabel, .node foreignObject div, .node foreignObject p { line-height: 1.5; font-size: ${FONT_SIZE_NODE}; font-weight: 400; }`,
    `.flowchart-link, .edgePath .path, .edge-pattern-solid { stroke-width: 1.25px; stroke-linecap: round; stroke-linejoin: round; }`,
    // Single clean rounded pill for edge labels (suppress the secondary Mermaid rect behind labelBkg to avoid double borders).
    `.edgeLabel { font-size: ${FONT_SIZE_EDGE}; font-weight: 500; color: ${edgeText}; }`,
    `.edgeLabel rect { fill: transparent !important; stroke: none !important; opacity: 0 !important; }`,
    `.edgeLabel p, .edgeLabel span { background-color: transparent !important; color: ${edgeText}; padding: 0 2px; line-height: 1.3; }`,
    `.edgeLabel .labelBkg { background-color: ${edgeBg} !important; border: 1px solid ${edgeBorder}; border-radius: 6px; padding: 1px 6px; opacity: 1 !important; }`,
    // Clean solid hairline subgraphs.
    `.cluster rect { rx: 10px; ry: 10px; stroke-width: 1px; stroke-dasharray: none; }`,
    `.cluster-label .nodeLabel, .cluster-label span { font-size: ${FONT_SIZE_EDGE}; font-weight: 600; letter-spacing: 0.01em; color: ${clusterTitle}; }`,
    // Refined sequence diagram boxes & thin dashed lifelines.
    `.actor { rx: 7px; ry: 7px; stroke-width: 1.15px; }`,
    `line.actor-line, .actor-line { stroke-dasharray: 4 4; stroke-width: 1px; opacity: 0.72; }`,
    `.note { rx: 7px; ry: 7px; stroke-width: 1px; }`,
    `.messageText { font-size: ${FONT_SIZE_MESSAGE}; font-weight: 400; }`,
  ].join("\n");
}

export function personaMermaidConfig(dark: boolean, chartColors: Record<string, string>, palette?: PersonaPalette) {
  const p = palette ?? (dark ? DEFAULT_DARK_PALETTE : DEFAULT_LIGHT_PALETTE);
  const pie: Record<string, string> = dark
    ? { ...chartColors, pieStrokeColor: p.surface, pieTitleTextColor: p.ink, pieLegendTextColor: p.ink2 }
    : { ...chartColors, pieTitleTextColor: p.ink, pieLegendTextColor: p.ink2 };
  return {
    startOnLoad: false,
    securityLevel: "strict" as const,
    look: "classic" as const,
    theme: "base" as const,
    fontFamily: FONT,
    suppressErrorRendering: true,
    themeVariables: { ...buildThemeVars(dark, p), ...pie } as Record<string, string | boolean>,
    themeCSS: buildThemeCSS(dark, p),
    flowchart: {
      curve: "basis" as const,
      padding: 12,
      nodeSpacing: 40,
      rankSpacing: 44,
      wrappingWidth: 200,
      htmlLabels: true,
    },
    sequence: {
      mirrorActors: false,
      bottomMarginAdj: 2,
      actorMargin: 44,
      boxMargin: 10,
      messageMargin: 34,
      noteMargin: 10,
      height: 44,
    },
  };
}

export const MERMAID_FRAME_BASE_CSS = `html,body{font-family:${FONT};}body,div,span,p{font-family:${FONT};font-size:${FONT_SIZE_NODE};font-weight:400;line-height:1.5;}body{margin:0;-webkit-font-smoothing:antialiased;}`;

/** Snap subpixel getBoundingClientRect() width drift near a nowrap element's px maxWidth (e.g. 199.989px vs 200px at 90%/110% zoom). */
export function snapZoomMeasuredWidth(measuredWidth: number, maxWidth: string | undefined, whiteSpace: string | undefined): number | null {
  if (!maxWidth || !maxWidth.endsWith("px") || whiteSpace !== "nowrap") return null;
  const target = Number.parseFloat(maxWidth);
  if (!Number.isFinite(target) || target <= 0) return null;
  const delta = Math.abs(measuredWidth - target);
  return delta > 0 && delta < 1.25 ? target : null;
}

/** Mermaid v12 checks strict float equality (`bbox.width === wrappingWidth`) when deciding whether to wrap HTML labels;
 *  at non-100% browser zoom (e.g. 90% / 110%), Chrome returns `199.989px` and breaks wrapping on every long node. */
export async function withZoomSafeMeasure<T>(fn: () => Promise<T> | T): Promise<T> {
  const proto = HTMLElement.prototype;
  const orig = proto.getBoundingClientRect;
  proto.getBoundingClientRect = function patchedGetBoundingClientRect(this: HTMLElement): DOMRect {
    const rect = orig.call(this);
    const snapped = snapZoomMeasuredWidth(rect.width, this.style?.maxWidth, this.style?.whiteSpace);
    if (snapped !== null) {
      return new DOMRect(rect.x, rect.y, snapped, rect.height);
    }
    return rect;
  };
  try {
    return await fn();
  } finally {
    proto.getBoundingClientRect = orig;
  }
}

type RGB = [number, number, number];

const NAMED_COLORS: Record<string, RGB> = {
  white: [255, 255, 255],
  black: [0, 0, 0],
  red: [220, 38, 38],
  green: [22, 163, 74],
  blue: [37, 99, 235],
  gray: [128, 128, 128],
  grey: [128, 128, 128],
  lightgray: [211, 211, 211],
  lightgrey: [211, 211, 211],
  whitesmoke: [245, 245, 245],
  snow: [255, 250, 250],
  ivory: [255, 255, 240],
};

function parseColor(raw: string): RGB | null {
  const s = raw.trim().toLowerCase().replace(/\s*!important$/, "");
  if (!s || s === "none" || s === "transparent" || s === "inherit" || s === "currentcolor" || s.startsWith("url(") || s.startsWith("var(")) {
    return null;
  }
  if (Object.hasOwn(NAMED_COLORS, s)) return NAMED_COLORS[s];
  const hex = /^#([0-9a-f]{3}|[0-9a-f]{6})$/.exec(s);
  if (hex) {
    const v = hex[1];
    if (v.length === 3) {
      return [parseInt(v[0] + v[0], 16), parseInt(v[1] + v[1], 16), parseInt(v[2] + v[2], 16)];
    }
    return [parseInt(v.slice(0, 2), 16), parseInt(v.slice(2, 4), 16), parseInt(v.slice(4, 6), 16)];
  }
  const rgb = /^rgba?\(\s*([0-9.]+)\s*,\s*([0-9.]+)\s*,\s*([0-9.]+)(?:\s*,\s*([0-9.]+))?\s*\)$/.exec(s);
  if (rgb) {
    if (rgb[4] !== undefined && Number(rgb[4]) < 0.25) return null;
    return [Number(rgb[1]), Number(rgb[2]), Number(rgb[3])];
  }
  return null;
}

function rgbToHsl([r, g, b]: RGB): [number, number, number] {
  const rn = r / 255, gn = g / 255, bn = b / 255;
  const max = Math.max(rn, gn, bn), min = Math.min(rn, gn, bn);
  const l = (max + min) / 2;
  if (max === min) return [0, 0, l];
  const d = max - min;
  const s = l > 0.5 ? d / (2 - max - min) : d / (max + min);
  let h = 0;
  if (max === rn) h = (gn - bn) / d + (gn < bn ? 6 : 0);
  else if (max === gn) h = (bn - rn) / d + 2;
  else h = (rn - gn) / d + 4;
  return [h * 60, s, l];
}

function hslToHex(h: number, s: number, l: number): string {
  const c = (1 - Math.abs(2 * l - 1)) * s;
  const x = c * (1 - Math.abs(((h / 60) % 2) - 1));
  const m = l - c / 2;
  let r = 0, g = 0, b = 0;
  if (h < 60) [r, g, b] = [c, x, 0];
  else if (h < 120) [r, g, b] = [x, c, 0];
  else if (h < 180) [r, g, b] = [0, c, x];
  else if (h < 240) [r, g, b] = [0, x, c];
  else if (h < 300) [r, g, b] = [x, 0, c];
  else [r, g, b] = [c, 0, x];
  const byte = (n: number) => Math.round((n + m) * 255).toString(16).padStart(2, "0");
  return `#${byte(r)}${byte(g)}${byte(b)}`;
}

function relativeLuminance([r, g, b]: RGB): number {
  const lin = (v: number) => {
    const s = v / 255;
    return s <= 0.03928 ? s / 12.92 : ((s + 0.055) / 1.055) ** 2.4;
  };
  return 0.2126 * lin(r) + 0.7152 * lin(g) + 0.0722 * lin(b);
}

function rgbChroma([r, g, b]: RGB): number {
  return (Math.max(r, g, b) - Math.min(r, g, b)) / 255;
}

function remapDarkFill(raw: string, semanticStrokeRgb?: RGB | null): string | null {
  const rgb = parseColor(raw);
  if (!rgb) return null;
  if (relativeLuminance(rgb) <= 0.62) return null;
  const [h, s] = rgbToHsl(rgb);
  if (rgbChroma(rgb) < 0.06 || s < 0.14) {
    if (semanticStrokeRgb && rgbChroma(semanticStrokeRgb) >= 0.2) {
      const [sh, ss] = rgbToHsl(semanticStrokeRgb);
      return hslToHex(sh, Math.min(ss * 0.42, 0.34), 0.145);
    }
    return "#212126";
  }
  return hslToHex(h, Math.min(s, 0.45), 0.18);
}

function remapDarkStroke(raw: string): string | null {
  const rgb = parseColor(raw);
  if (!rgb) return null;
  const lum = relativeLuminance(rgb);
  if (lum >= 0.36) return null;
  const [h, s] = rgbToHsl(rgb);
  if (rgbChroma(rgb) < 0.2) return "#3e3e49";
  return hslToHex(h, Math.min(Math.max(s, 0.55), 0.8), 0.62);
}

function remapDarkText(raw: string): string | null {
  const rgb = parseColor(raw);
  if (!rgb) return null;
  const lum = relativeLuminance(rgb);
  if (lum >= 0.44) return null;
  const [h, s, l] = rgbToHsl(rgb);
  if (rgbChroma(rgb) < 0.2) return l > 0.32 ? "#b4b4be" : "#f0f0f4";
  return hslToHex(h, Math.min(Math.max(s, 0.58), 0.82), 0.77);
}

function extractStyleProp(style: string, target: string): string | null {
  for (const decl of style.split(";")) {
    const colon = decl.indexOf(":");
    if (colon <= 0) continue;
    if (decl.slice(0, colon).trim().toLowerCase() === target) {
      return decl.slice(colon + 1).trim();
    }
  }
  return null;
}

function rewriteInlineStyle(style: string, dark: boolean, isTextNode: boolean, fallbackStrokeAttr?: string | null): string {
  const parts = style.split(";").map((part) => part.trim()).filter(Boolean);
  const rawStroke = extractStyleProp(style, "stroke") ?? fallbackStrokeAttr ?? null;
  const strokeRgb = rawStroke ? parseColor(rawStroke) : null;
  let changed = false;
  const next = parts.map((decl) => {
    const colon = decl.indexOf(":");
    if (colon <= 0) return decl;
    const prop = decl.slice(0, colon).trim().toLowerCase();
    const val = decl.slice(colon + 1).trim();
    const important = /\s*!important$/i.test(val) ? " !important" : "";
    if (!dark) return decl;
    if (prop === "fill") {
      const mapped = isTextNode ? remapDarkText(val) : remapDarkFill(val, strokeRgb);
      if (mapped) {
        changed = true;
        return `${prop}:${mapped}${important}`;
      }
    } else if (prop === "background" || prop === "background-color") {
      const mapped = remapDarkFill(val, strokeRgb);
      if (mapped) {
        changed = true;
        return `${prop}:${mapped}${important}`;
      }
    } else if (prop === "stroke") {
      const mapped = remapDarkStroke(val);
      if (mapped) {
        changed = true;
        return `${prop}:${mapped}${important}`;
      }
    } else if (prop === "color") {
      const mapped = remapDarkText(val);
      if (mapped) {
        changed = true;
        return `${prop}:${mapped}${important}`;
      }
    }
    return decl;
  });
  return changed ? next.join(";") : style;
}

function parseTranslate(transform: string | null): [number, number] | null {
  if (!transform) return null;
  const m = /translate\(\s*(-?[0-9.]+)\s*[,\s]\s*(-?[0-9.]+)\s*\)/.exec(transform);
  return m ? [Number(m[1]), Number(m[2])] : null;
}

function roundedPointsPath(pts: Array<[number, number]>, radius: number): string | null {
  if (pts.length < 3) return null;
  const fmt = (n: number) => Number(n.toFixed(2));
  const segs: string[] = [];
  const n = pts.length;
  for (let i = 0; i < n; i++) {
    const prev = pts[(i - 1 + n) % n];
    const curr = pts[i];
    const next = pts[(i + 1) % n];
    const dx1 = prev[0] - curr[0], dy1 = prev[1] - curr[1];
    const dx2 = next[0] - curr[0], dy2 = next[1] - curr[1];
    const d1 = Math.hypot(dx1, dy1), d2 = Math.hypot(dx2, dy2);
    if (d1 < 1 || d2 < 1) return null;
    const r = Math.min(radius, d1 * 0.22, d2 * 0.22);
    const ax = curr[0] + (dx1 / d1) * r;
    const ay = curr[1] + (dy1 / d1) * r;
    const bx = curr[0] + (dx2 / d2) * r;
    const by = curr[1] + (dy2 / d2) * r;
    segs.push(i === 0 ? `M${fmt(ax)},${fmt(ay)}` : `L${fmt(ax)},${fmt(ay)}`);
    segs.push(`Q${fmt(curr[0])},${fmt(curr[1])} ${fmt(bx)},${fmt(by)}`);
  }
  segs.push("Z");
  return segs.join(" ");
}

interface FlattenedDiamond {
  nodeKey: string;
  cx: number;
  cy: number;
  oldHW: number;
  oldHH: number;
  newHW: number;
  newHH: number;
}

/** Flatten Mermaid's square 1:1 decision diamond into a sleek ~1.65:1 rounded diamond and return its geometry for edge snapping. */
function flattenDecisionPolygon(poly: Element, dark: boolean, doc: Document): FlattenedDiamond | null {
  const points = poly.getAttribute("points");
  if (!points) return null;
  const nums = points.trim().split(/[\s,]+/).map(Number).filter((n) => Number.isFinite(n));
  if (nums.length !== 8 && nums.length !== 10) return null;
  const pts: Array<[number, number]> = [];
  for (let i = 0; i < nums.length; i += 2) {
    const x = nums[i], y = nums[i + 1];
    const prev = pts[pts.length - 1];
    if (!prev || Math.hypot(x - prev[0], y - prev[1]) > 0.5) pts.push([x, y]);
  }
  if (pts.length > 2 && Math.hypot(pts[0][0] - pts[pts.length - 1][0], pts[0][1] - pts[pts.length - 1][1]) <= 0.5) {
    pts.pop();
  }
  if (pts.length !== 4) return null;

  const xs = pts.map((p) => p[0]), ys = pts.map((p) => p[1]);
  const minX = Math.min(...xs), maxX = Math.max(...xs);
  const minY = Math.min(...ys), maxY = Math.max(...ys);
  const oldHW = (maxX - minX) / 2;
  const oldHH = (maxY - minY) / 2;
  const localCx = (minX + maxX) / 2;
  const localCy = (minY + maxY) / 2;
  if (oldHW < 10 || oldHH < 10) return null;

  // Keep enough vertical height and horizontal room for the label while making square diamonds noticeably flatter (~1.65:1).
  const nodeEl = poly.closest(".node");
  const foEl = nodeEl?.querySelector("foreignObject");
  const foHeight = Number(foEl?.getAttribute("height") ?? 24);
  const foWidth = Number(foEl?.getAttribute("width") ?? 0);
  const minHH = Math.max(28, (Number.isFinite(foHeight) ? foHeight : 24) * 0.95 + 16);
  const newHH = Math.min(oldHH, Math.max(minHH, oldHH * 0.62));
  const minHW = Number.isFinite(foWidth) && foWidth > 0 ? foWidth * 0.68 + 24 : 0;
  const newHW = Math.max(oldHW * 1.06, minHW);
  const scaleY = newHH / oldHH;
  const scaleX = newHW / oldHW;

  const flatPts: Array<[number, number]> = pts.map(([x, y]) => [
    localCx + (x - localCx) * scaleX,
    localCy + (y - localCy) * scaleY,
  ]);
  const d = roundedPointsPath(flatPts, 10);
  if (!d) return null;

  const path = doc.createElementNS("http://www.w3.org/2000/svg", "path");
  for (const attr of [...poly.attributes]) {
    if (attr.name === "points") continue;
    path.setAttribute(attr.name, attr.value);
  }
  path.setAttribute("d", d);
  const existingClass = path.getAttribute("class") ?? "";
  path.setAttribute("class", existingClass ? `${existingClass} persona-decision` : "persona-decision");
  const style = path.getAttribute("style") ?? "";
  const strokeRaw = extractStyleProp(style, "stroke") ?? path.getAttribute("stroke");
  const strokeRgb = strokeRaw ? parseColor(strokeRaw) : null;
  const isNeutral = !strokeRgb || rgbChroma(strokeRgb) < 0.2;
  if (isNeutral && !extractStyleProp(style, "fill") && !path.getAttribute("fill")) {
    path.setAttribute("fill", dark ? "#24242c" : "#f3f4f8");
    path.setAttribute("stroke", dark ? "#444452" : "#c7cad4");
  }
  poly.replaceWith(path);

  const nodeId = nodeEl?.getAttribute("id") ?? "";
  const idMatch = /-flowchart-(.+)-\d+$/.exec(nodeId);
  const nodePos = parseTranslate(nodeEl?.getAttribute("transform") ?? null);
  const polyPos = parseTranslate(path.getAttribute("transform"));
  if (!idMatch || !nodePos) return null;
  const cx = nodePos[0] + (polyPos ? polyPos[0] + localCx : localCx);
  const cy = nodePos[1] + (polyPos ? polyPos[1] + localCy : localCy);
  return { nodeKey: idMatch[1], cx, cy, oldHW, oldHH, newHW, newHH };
}

/** Extend incoming/outgoing edge path endpoints so arrows stay flush against flattened decision diamonds with zero gaps. */
function snapEdgesToFlattenedDiamonds(root: Element, diamonds: Map<string, FlattenedDiamond>) {
  if (!diamonds.size) return;
  const fmt = (n: number) => Number(n.toFixed(2));
  const boundaryY = (d: FlattenedDiamond, x: number, side: "top" | "bottom"): number => {
    const ratio = Math.min(1, Math.abs(x - d.cx) / d.newHW);
    const dy = d.newHH * (1 - ratio);
    return side === "top" ? d.cy - dy : d.cy + dy;
  };

  for (const edge of root.querySelectorAll("path.flowchart-link")) {
    const id = edge.getAttribute("id") ?? "";
    const dAttr = edge.getAttribute("d");
    if (!dAttr) continue;
    const m = /L_(.+)_\d+$/.exec(id);
    if (!m) continue;
    const pair = m[1];

    let nextD = dAttr;
    // Match outgoing edge starting from a flattened diamond (`L_<src>_<dst>_<n>`).
    for (const [key, dm] of diamonds) {
      if (pair.startsWith(`${key}_`)) {
        const start = /^M\s*(-?[0-9.]+)[,\s]+(-?[0-9.]+)/.exec(nextD);
        if (start) {
          const sx = Number(start[1]), sy = Number(start[2]);
          if (Math.abs(sx - dm.cx) <= dm.newHW + 2 && Math.abs(sy - dm.cy) > 6 && Math.abs(sy - dm.cy) <= dm.oldHH + 10) {
            const side = sy < dm.cy ? "top" : "bottom";
            const newY = boundaryY(dm, sx, side);
            if ((side === "bottom" && newY < sy - 1) || (side === "top" && newY > sy + 1)) {
              nextD = `M${fmt(sx)},${fmt(newY)}L${fmt(sx)},${fmt(sy)}` + nextD.slice(start[0].length);
            }
          }
        }
      }
      // Match incoming edge ending at a flattened diamond.
      if (pair.endsWith(`_${key}`)) {
        const end = /(-?[0-9.]+)[,\s]+(-?[0-9.]+)\s*$/.exec(nextD);
        if (end) {
          const ex = Number(end[1]), ey = Number(end[2]);
          if (Math.abs(ex - dm.cx) <= dm.newHW + 2 && Math.abs(ey - dm.cy) > 6 && Math.abs(ey - dm.cy) <= dm.oldHH + 14) {
            const side = ey < dm.cy ? "top" : "bottom";
            const gap = 4;
            const newY = boundaryY(dm, ex, side) + (side === "top" ? -gap : gap);
            if ((side === "top" && newY > ey + 1) || (side === "bottom" && newY < ey - 1)) {
              nextD = `${nextD}L${fmt(ex)},${fmt(newY)}`;
            }
          }
        }
      }
    }
    if (nextD !== dAttr) edge.setAttribute("d", nextD);
  }
}

const SHAPE_TAGS = new Set(["rect", "polygon", "path", "circle", "ellipse"]);
const TEXT_TAGS = new Set(["text", "tspan", "span", "p", "div"]);

/** Polish rendered Mermaid SVG geometry and harmonize light-mode author inline styles in dark mode. */
export function polishMermaidSvg(svg: string, dark: boolean, doc: Document = document): string {
  const host = doc.createElement("div");
  host.innerHTML = svg;
  const root = host.firstElementChild;
  if (!root || root.localName !== "svg") return svg;

  // 1. Round sharp rectangular node/cluster boxes, drop Mermaid's empty inner label rects, and add subtle horizontal cushion for CJK metrics.
  for (const rect of [...root.querySelectorAll("rect")]) {
    if (rect.parentElement?.classList.contains("label") && !rect.getAttribute("width") && !rect.getAttribute("height")) {
      rect.remove();
      continue;
    }
    const rx = rect.getAttribute("rx");
    if (!rx || rx === "0" || rx === "0px") {
      if (rect.closest(".edgeLabel")) {
        rect.setAttribute("rx", "6");
        rect.setAttribute("ry", "6");
      } else if (rect.closest(".cluster")) {
        rect.setAttribute("rx", "10");
        rect.setAttribute("ry", "10");
      } else if (rect.classList.contains("actor") || rect.classList.contains("note")) {
        rect.setAttribute("rx", "7");
        rect.setAttribute("ry", "7");
      } else if (rect.closest(".node")) {
        rect.setAttribute("rx", "8");
        rect.setAttribute("ry", "8");
      }
    }
    if (rect.closest(".node") && rect.classList.contains("label-container")) {
      const w = Number(rect.getAttribute("width"));
      const x = Number(rect.getAttribute("x"));
      if (Number.isFinite(w) && Number.isFinite(x) && w > 0) {
        rect.setAttribute("x", String(Number((x - 7).toFixed(2))));
        rect.setAttribute("width", String(Number((w + 14).toFixed(2))));
      }
    }
  }

  // 2. Give node foreignObjects clean vertical/horizontal breathing room without forcing single-line labels to wrap into clipped space.
  for (const fo of root.querySelectorAll(".node foreignObject")) {
    const w = Number(fo.getAttribute("width"));
    const h = Number(fo.getAttribute("height"));
    const labelDiv = fo.querySelector("div");
    const divStyle = labelDiv?.getAttribute("style") ?? "";
    const isSingleLine = /white-space\s*:\s*nowrap/i.test(divStyle);
    const padX = isSingleLine && Number.isFinite(w) && w > 0 ? 14 : 0;
    const padY = Number.isFinite(h) && h > 0 ? 6 : 0;
    if (padX > 0) {
      fo.setAttribute("width", String(Number((w + padX).toFixed(2))));
      // Keep single-line labels dead-center inside the widened foreignObject without max-width capping.
      if (labelDiv) {
        const base = divStyle
          .replace(/display\s*:\s*[^;]+;?/gi, "")
          .replace(/max-width\s*:\s*[^;]+;?/gi, "")
          .replace(/width\s*:\s*[^;]+;?/gi, "")
          .trim();
        const sep = base && !base.endsWith(";") ? ";" : "";
        labelDiv.setAttribute("style", `${base}${sep}display:block;width:100%;max-width:none;text-align:center`);
      }
    }
    if (padY > 0) {
      fo.setAttribute("height", String(Number((h + padY).toFixed(2))));
    }
    if (padX > 0 || padY > 0) {
      const labelGroup = fo.closest("g.label");
      const pos = parseTranslate(labelGroup?.getAttribute("transform") ?? null);
      if (labelGroup && pos) {
        const nx = Number((pos[0] - padX / 2).toFixed(2));
        const ny = Number((pos[1] - padY / 2).toFixed(2));
        labelGroup.setAttribute("transform", `translate(${nx}, ${ny})`);
      }
    }
  }

  // 3. Flatten & round decision diamonds (`{...}`) and snap connected edge endpoints flush to the new silhouette.
  const diamonds = new Map<string, FlattenedDiamond>();
  for (const poly of [...root.querySelectorAll(".node polygon")]) {
    const flat = flattenDecisionPolygon(poly, dark, doc);
    if (flat) diamonds.set(flat.nodeKey, flat);
  }
  snapEdgesToFlattenedDiamonds(root, diamonds);

  if (dark) {
    // 4. Harmonize author-authored light-mode inline styles (`style X fill:#fff,stroke:#dc2626,color:#0f172a`).
    for (const el of root.querySelectorAll("*")) {
      const tag = el.localName.toLowerCase();
      const isText = TEXT_TAGS.has(tag) || el.classList.contains("nodeLabel") || el.classList.contains("edgeLabel");
      const isShape = SHAPE_TAGS.has(tag);
      const isDecision = el.classList.contains("persona-decision");
      const style = el.getAttribute("style");
      if (style) {
        const rewritten = rewriteInlineStyle(style, true, isText && !isShape, el.getAttribute("stroke"));
        if (rewritten !== style) el.setAttribute("style", rewritten);
        if (isDecision) {
          const updated = el.getAttribute("style") ?? "";
          if (updated.includes("fill:#212126")) {
            el.setAttribute("style", updated.replace("fill:#212126", "fill:#25252e").replace("stroke:#3e3e49", "stroke:#484857"));
          }
        }
      }
      if (isShape) {
        const strokeAttr = el.getAttribute("stroke");
        const strokeRgb = strokeAttr ? parseColor(strokeAttr) : null;
        const fill = el.getAttribute("fill");
        if (fill) {
          const mapped = remapDarkFill(fill, strokeRgb);
          if (mapped) el.setAttribute("fill", isDecision && mapped === "#212126" ? "#25252e" : mapped);
        }
        if (strokeAttr) {
          const mapped = remapDarkStroke(strokeAttr);
          if (mapped) el.setAttribute("stroke", isDecision && mapped === "#3e3e49" ? "#484857" : mapped);
        }
      } else if (isText) {
        const fill = el.getAttribute("fill");
        if (fill) {
          const mapped = remapDarkText(fill);
          if (mapped) el.setAttribute("fill", mapped);
        }
      }
    }
  }

  return root.outerHTML;
}
