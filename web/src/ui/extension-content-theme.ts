import {
  THEME_BORDER_STRENGTHS, THEME_BUBBLE_STYLES, THEME_DENSITIES, THEME_SHADOWS, THEME_TYPOGRAPHIES,
  type ThemeTextSurface, type ThemeTokens,
} from "../lib/extension-wire";
import { contrast, MIN_TEXT_CONTRAST } from "./extension-theme";
import type { ThemeIdentity } from "./extension-theme-choice";

export interface ContentTheme extends ThemeIdentity {
  tokens: ThemeTokens;
}

function record(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function closed(value: unknown, keys: readonly string[]): value is Record<string, unknown> {
  return record(value) && Object.keys(value).every((key) => keys.includes(key));
}

function hex(value: unknown): value is string {
  return typeof value === "string" && value.length === 7 && /^#[0-9a-f]{6}$/i.test(value);
}

function textSurface(value: unknown): boolean {
  if (!closed(value, ["surface", "text", "muted_text"]) || !hex(value.surface) || !hex(value.text)) return false;
  return contrast(value.text, value.surface) >= MIN_TEXT_CONTRAST &&
    (!Object.hasOwn(value, "muted_text") || (hex(value.muted_text) && contrast(value.muted_text, value.surface) >= MIN_TEXT_CONTRAST));
}

function palette(value: unknown): boolean {
  return closed(value, ["content", "bubble"]) && textSurface(value.content) &&
    (!Object.hasOwn(value, "bubble") || textSurface(value.bubble));
}

function radius(value: unknown): boolean {
  return typeof value === "number" && Number.isInteger(value) && value >= 0 && value <= 24;
}

const oneOf = (values: readonly string[]) => (value: unknown) => typeof value === "string" && values.includes(value);
const checks = {
  colors: (value) => closed(value, ["light", "dark"]) && palette(value.light) && palette(value.dark),
  radii: (value) => closed(value, ["panel", "bubble"]) && radius(value.panel) && radius(value.bubble),
  shadow: oneOf(THEME_SHADOWS),
  border_strength: oneOf(THEME_BORDER_STRENGTHS),
  density: oneOf(THEME_DENSITIES),
  typography: oneOf(THEME_TYPOGRAPHIES),
  bubble_style: oneOf(THEME_BUBBLE_STYLES),
} satisfies Record<keyof ThemeTokens, (value: unknown) => boolean>;

export function validThemeTokens(value: unknown): value is ThemeTokens {
  return closed(value, Object.keys(checks)) && Object.keys(value).length > 0 &&
    Object.keys(checks).every((key) => !Object.hasOwn(value, key) || checks[key as keyof ThemeTokens](value[key]));
}

export function allowedContentTheme(value: unknown): value is ContentTheme {
  const id = /^[a-z0-9][a-z0-9_-]{0,31}$/;
  return record(value) && typeof value.extension === "string" && id.test(value.extension) &&
    typeof value.id === "string" && id.test(value.id) &&
    typeof value.name === "string" && !!value.name.trim() &&
    typeof value.extension_name === "string" && !!value.extension_name.trim() &&
    validThemeTokens(value.tokens);
}

// Style only the transcript's ordinary prose and words. If a reply or bubble mixes text and UI, paint the ordinary
// siblings, never the wrapper that holds both. Controls and complex blocks keep their own rendering even inside a reply.
const PROSE_TAGS = ":is(a,br,code,del,em,h1,h2,h3,h4,h5,h6,hr,li,ol,p,small,span,strong,sub,sup,ul)";
const NON_PROSE = `:has(:not(${PROSE_TAGS}), [role])`;
const TEXT_ONLY = `:not([role], ${NON_PROSE})`;
const REPLY = "[data-answer] > .prose-j";
const BALLOON = "[data-user-bubble] [data-hit-target]";
const WORDS = "[data-bubble-text]";
const PLAIN_BUBBLE = `${BALLOON}:has(> ${WORDS}:only-child):not(:has(${WORDS} :not(${PROSE_TAGS}), ${WORDS}[role], ${WORDS} [role]))`;
const SURFACES = {
  content: `:is(${REPLY}${TEXT_ONLY}, ${REPLY}${NON_PROSE} > :is(p,h1,h2,h3,h4,h5,h6,ol,ul)${TEXT_ONLY})`,
  bubble: `:is(${PLAIN_BUBBLE}, ${BALLOON} > ${WORDS}:not(:only-child)${TEXT_ONLY})`,
};

const FONT: Record<string, string> = { system: "system-ui", sans: "var(--font-sans)", serif: "ui-serif, Georgia, serif" };
const SHADOW: Record<string, string> = { none: "", subtle: "var(--shadow-card)", raised: "var(--shadow-raised)" };
const BORDER: Record<string, number> = { subtle: 13, standard: 22, strong: 34 };
const PADDING: Record<string, string> = {
  compact: "calc(var(--spacing) * 1.5) calc(var(--spacing) * 2.5)",
  comfortable: "calc(var(--spacing) * 2.5) calc(var(--spacing) * 4)",
  spacious: "calc(var(--spacing) * 4) calc(var(--spacing) * 5)",
};

function surfaceRules(root: string, scope: keyof typeof SURFACES, tokens: ThemeTokens, pair?: ThemeTextSurface): string {
  const bubble = scope === "bubble";
  const selector = `${root} ${SURFACES[scope]}`;
  const radius = tokens.radii?.[bubble ? "bubble" : "panel"];
  const padding = tokens.density ? PADDING[tokens.density] : !bubble && pair ? PADDING.comfortable : undefined;
  const outlined = bubble && tokens.bubble_style === "outlined";
  const plain = bubble && tokens.bubble_style === "plain";
  const border = plain ? 0 : BORDER[tokens.border_strength ?? (outlined ? "standard" : "")];
  const stroke = border && `inset 0 0 0 ${outlined ? 2 : 1}px color-mix(in srgb, currentColor ${border}%, transparent)`;
  const shadows = [stroke, SHADOW[tokens.shadow ?? ""]].filter(Boolean);
  const declarations = [
    pair && `background-color: ${pair.surface}; color: ${pair.text};`,
    !pair && (outlined || plain) && "background-color: var(--canvas); color: var(--ink);",
    radius !== undefined && `border-radius: ${radius}px;`,
    padding && `padding: ${padding};`,
    tokens.typography && `font-family: ${FONT[tokens.typography]};`,
    (shadows.length || tokens.shadow === "none" || plain) && `box-shadow: ${shadows.join(", ") || "none"};`,
  ].filter(Boolean);
  if (!declarations.length) return "";
  const colors = pair && [
    `${selector} :is(a, a code) { color: ${pair.text}; }`,
    `${selector} :is(h4, small, code:not(a code)), ${selector} li::marker { color: ${pair.muted_text ?? pair.text}; }`,
  ].join("\n");
  return `${selector} { ${declarations.join(" ")} }\n${colors ?? ""}`;
}

/** Insert rules for both schemes so switching appearance updates the entire pair in the same paint. */
export function applyContentTheme(tokens: ThemeTokens): (() => void) | undefined {
  if (!validThemeTokens(tokens)) return;
  const style = document.createElement("style");
  style.dataset.extensionThemeTokens = "";
  style.textContent = (["light", "dark"] as const).map((scheme) => {
    const root = scheme === "dark" ? ":root.dark" : ":root:not(.dark)";
    const colors = tokens.colors?.[scheme];
    return [surfaceRules(root, "content", tokens, colors?.content), surfaceRules(root, "bubble", tokens, colors?.bubble)].join("\n");
  }).join("\n");
  document.head.appendChild(style);
  return () => style.remove();
}
