// Semantic `--p-*` Design Token bridge for HTML cards and MCP Apps (RFC 3.4, Phase 1).
// Reads the live computed tokens on `document.documentElement` — covering Light/Dark,
// `graphite`/`dimmed`/`warm`/`midnight` tones, accent presets, and active extension themes
// (`extension-theme.ts`) — and hot-updates running frames without recreating them.

/** All 25 semantic `--p-*` tokens injected into sandboxed HTML documents. */
export const P_TOKEN_MAP = {
  "--p-page": "--page",
  "--p-canvas": "--canvas",
  "--p-surface": "--surface",
  "--p-inset": "--inset",
  "--p-hover": "--hover",
  "--p-ink": "--ink",
  "--p-ink-2": "--ink-2",
  "--p-ink-3": "--ink-3",
  "--p-border": "--line",
  "--p-border-strong": "--line-strong",
  "--p-accent": "--accent",
  "--p-accent-ink": "--accent-ink",
  "--p-accent-tint": "--accent-tint",
  "--p-green": "--green",
  "--p-green-tint": "--green-tint",
  "--p-orange": "--orange",
  "--p-orange-tint": "--orange-tint",
  "--p-red": "--red",
  "--p-red-tint": "--red-tint",
  "--p-ai": "--ai",
  "--p-ai-tint": "--ai-tint",
  "--p-font-sans": "--font-sans",
  "--p-font-mono": "--font-mono",
  "--p-radius-card": "--radius-card",
  "--p-radius-control": "--radius-control",
} as const;

export type PTokenName = keyof typeof P_TOKEN_MAP;
export type SemanticThemeTokens = Record<PTokenName, string>;

export const P_TOKEN_NAMES: readonly PTokenName[] = Object.keys(P_TOKEN_MAP) as PTokenName[];

const DEFAULT_LIGHT: SemanticThemeTokens = {
  "--p-page": "#ffffff",
  "--p-canvas": "#f6f6f4",
  "--p-surface": "#f6f6f4",
  "--p-inset": "#ecece8",
  "--p-hover": "#e4e4df",
  "--p-ink": "#18181b",
  "--p-ink-2": "#6e6e75",
  "--p-ink-3": "#9a9aa2",
  "--p-border": "rgba(24, 24, 27, 0.07)",
  "--p-border-strong": "rgba(24, 24, 27, 0.14)",
  "--p-accent": "#3b6399",
  "--p-accent-ink": "#33578a",
  "--p-accent-tint": "rgba(59, 99, 153, 0.1)",
  "--p-green": "#397867",
  "--p-green-tint": "rgba(57, 120, 103, 0.09)",
  "--p-orange": "#c98a55",
  "--p-orange-tint": "rgba(201, 138, 85, 0.12)",
  "--p-red": "#bf6550",
  "--p-red-tint": "rgba(191, 101, 80, 0.1)",
  "--p-ai": "#6d62a6",
  "--p-ai-tint": "rgba(109, 98, 166, 0.1)",
  "--p-font-sans": 'Inter, -apple-system, BlinkMacSystemFont, "SF Pro Text", "PingFang SC", system-ui, sans-serif',
  "--p-font-mono": '"JetBrains Mono", "SF Mono", ui-monospace, Menlo, Consolas, monospace',
  "--p-radius-card": "20px",
  "--p-radius-control": "12px",
};

const DEFAULT_DARK: SemanticThemeTokens = {
  "--p-page": "#0f0f11",
  "--p-canvas": "#0f0f11",
  "--p-surface": "#18181b",
  "--p-inset": "#222226",
  "--p-hover": "#27272b",
  "--p-ink": "#f0f0f2",
  "--p-ink-2": "#a1a1aa",
  "--p-ink-3": "#6c6c74",
  "--p-border": "rgba(255, 255, 255, 0.08)",
  "--p-border-strong": "rgba(255, 255, 255, 0.15)",
  "--p-accent": "#729ad1",
  "--p-accent-ink": "#84a8dc",
  "--p-accent-tint": "rgba(114, 154, 209, 0.14)",
  "--p-green": "#5da590",
  "--p-green-tint": "rgba(93, 165, 144, 0.13)",
  "--p-orange": "#d89f6e",
  "--p-orange-tint": "rgba(216, 159, 110, 0.14)",
  "--p-red": "#dc8671",
  "--p-red-tint": "rgba(220, 134, 113, 0.14)",
  "--p-ai": "#9c92d4",
  "--p-ai-tint": "rgba(156, 146, 212, 0.14)",
  "--p-font-sans": 'Inter, -apple-system, BlinkMacSystemFont, "SF Pro Text", "PingFang SC", system-ui, sans-serif',
  "--p-font-mono": '"JetBrains Mono", "SF Mono", ui-monospace, Menlo, Consolas, monospace',
  "--p-radius-card": "20px",
  "--p-radius-control": "12px",
};

/** Semantic color roles kept in the v3.5 muted editorial palette unless the user selects a custom accent or extension theme. */
const EDITORIAL_SEMANTIC_KEYS: ReadonlySet<PTokenName> = new Set([
  "--p-accent",
  "--p-accent-ink",
  "--p-accent-tint",
  "--p-green",
  "--p-green-tint",
  "--p-orange",
  "--p-orange-tint",
  "--p-red",
  "--p-red-tint",
  "--p-ai",
  "--p-ai-tint",
]);

/** Safe CSS custom-property value: strips any CSS escape, URL loader, rule delimiter or HTML tag breaker. */
export function sanitizeThemeValue(raw: string): string {
  const v = raw.trim();
  if (!v || v.length > 256) return "";
  if (/[;{}<>\\]|url\s*\(|@import|expression\s*\(|javascript:/i.test(v)) return "";
  return v;
}

/** Default semantic tokens for a light or dark scheme (used as fallback when stylesheets are absent). */
export function defaultThemeTokens(dark: boolean): SemanticThemeTokens {
  return { ...(dark ? DEFAULT_DARK : DEFAULT_LIGHT) };
}

/** Snapshot of the page's current scheme and all 25 `--p-*` semantic tokens. */
export interface ThemeSnapshot {
  dark: boolean;
  vars: SemanticThemeTokens;
}

/**
 * Reads all 25 `--p-*` semantic CSS variables from the active document (`styles.css` Light/Dark,
 * `graphite`/`dimmed`/`warm`/`midnight` tones, accent presets, and `extension-theme.ts` overrides).
 */
export function readPageThemeTokens(doc?: Document): ThemeSnapshot {
  const targetDoc = doc ?? (typeof document !== "undefined" ? document : undefined);
  const root = targetDoc?.documentElement;
  const dark = Boolean(root?.classList.contains("dark"));
  const fallback = defaultThemeTokens(dark);
  if (!root || typeof getComputedStyle !== "function") {
    return { dark, vars: fallback };
  }
  const computed = getComputedStyle(root);
  const customSemanticTheme = Boolean(root.hasAttribute("data-accent") || root.hasAttribute("data-extension-theme"));
  const vars = { ...fallback };
  for (const pName of P_TOKEN_NAMES) {
    const cssVar = P_TOKEN_MAP[pName];
    const inlineVal = sanitizeThemeValue(root.style.getPropertyValue(cssVar));
    if (inlineVal) {
      vars[pName] = inlineVal;
      continue;
    }
    if (!customSemanticTheme && EDITORIAL_SEMANTIC_KEYS.has(pName)) continue;
    const computedVal = sanitizeThemeValue(computed.getPropertyValue(cssVar));
    if (computedVal) vars[pName] = computedVal;
  }
  return { dark, vars };
}

/** Builds the inline `:root{...}` CSS declaration block for `frameShell` and native Tier 1 / Lane 2B documents. */
export function serializeThemeVarsCss(dark: boolean, vars?: Readonly<Record<string, string>>): string {
  const merged: Record<string, string> = { ...defaultThemeTokens(dark) };
  if (vars) {
    for (const [k, raw] of Object.entries(vars)) {
      if (!/^--p-[a-z0-9-]+$/.test(k)) continue;
      const clean = sanitizeThemeValue(String(raw ?? ""));
      if (clean) merged[k] = clean;
    }
  }
  const decls = [`color-scheme:${dark ? "dark" : "light"}`];
  for (const [k, v] of Object.entries(merged)) {
    decls.push(`${k}:${v}`);
  }
  return `:root{${decls.join(";")}}`;
}

/**
 * Observes live theme / tone / accent / extension-theme changes on `document.documentElement`
 * and invokes `onChange` whenever the serialized `--p-*` snapshot changes.
 */
export function observePageThemeTokens(onChange: (snap: ThemeSnapshot) => void, doc?: Document): () => void {
  const targetDoc = doc ?? (typeof document !== "undefined" ? document : undefined);
  const root = targetDoc?.documentElement;
  if (!root || typeof window === "undefined") return () => {};

  let lastKey = "";
  const emit = () => {
    const snap = readPageThemeTokens(targetDoc);
    const key = `${snap.dark ? "d" : "l"}:${JSON.stringify(snap.vars)}`;
    if (key === lastKey) return;
    lastKey = key;
    onChange(snap);
  };
  emit();

  let mo: MutationObserver | undefined;
  if (typeof MutationObserver === "function") {
    mo = new MutationObserver(() => emit());
    mo.observe(root, {
      attributes: true,
      attributeFilter: ["class", "style", "data-light-theme", "data-dark-theme", "data-accent", "data-extension-theme", "data-text-size"],
    });
  }
  const media = typeof window.matchMedia === "function" ? window.matchMedia("(prefers-color-scheme: dark)") : null;
  const onMedia = () => emit();
  media?.addEventListener?.("change", onMedia);
  const onStorage = () => emit();
  window.addEventListener("storage", onStorage);
  return () => {
    mo?.disconnect();
    media?.removeEventListener?.("change", onMedia);
    window.removeEventListener("storage", onStorage);
  };
}
