// Canonical `<persona-context>` formatting matching web/src/lib/context-body.ts and web/src/lib/context-xml.ts.

import "./compatibility.js";

const { legacyContextTag } = globalThis.PersonaCompatibility;
export const CONTEXT_TAG_RE = new RegExp(`<(\\s*\\/?\\s*(?:persona-context|${legacyContextTag})\\b)`, "gi");
export const MAX_SELECTION_CHARS = 16_000;
export const DEFAULT_COMMENT = "Look at the passage above.";

/**
 * Escapes `<` in any literal opening or closing `<persona-context>` tag, or the pre-rename one (lib/compatibility.js),
 * inside the selected passage so untrusted page content can never break block boundaries.
 */
export function contextBody(text) {
  const s = String(text ?? "");
  return s.includes("<") ? s.replace(CONTEXT_TAG_RE, "&lt;$1") : s;
}

/** Escapes XML attribute values. */
export function escapeAttr(value) {
  return String(value ?? "")
    .replace(/&/g, "&amp;")
    .replace(/"/g, "&quot;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;");
}

/** Keeps only http(s) URLs in the url attribute; returns empty string otherwise. */
export function safeHttpUrl(raw) {
  const trimmed = String(raw ?? "").trim();
  if (!trimmed) return "";
  try {
    const parsed = new URL(trimmed);
    if (parsed.protocol === "http:" || parsed.protocol === "https:") {
      return parsed.toString();
    }
  } catch {
    // ignore invalid URL
  }
  return "";
}

/** Clamps excessively long selections to keep payloads bounded. */
export function clampSelection(raw, maxChars = MAX_SELECTION_CHARS) {
  const trimmed = String(raw ?? "").trim();
  if (!trimmed) return "";
  const chars = [...trimmed];
  if (chars.length <= maxChars) return trimmed;
  return `${chars.slice(0, maxChars).join("")}…`;
}

/**
 * Formats a `<persona-context kind="context" title="…" url="…">` block plus the user's comment
 * (or a default prompt when left blank), matching Persona iOS / Android / Web clients.
 */
export function formatSelectionMessage({ title = "", url = "", selection = "", comment = "", defaultComment = DEFAULT_COMMENT }) {
  const quote = clampSelection(selection);
  if (!quote) {
    throw new Error("selection is empty");
  }
  const cleanTitle = String(title ?? "").replace(/[\r\n]+/g, " ").trim();
  const cleanUrl = safeHttpUrl(url);
  const body = String(comment ?? "").trim() || String(defaultComment ?? DEFAULT_COMMENT).trim() || DEFAULT_COMMENT;
  const xml = `<persona-context kind="context" title="${escapeAttr(cleanTitle)}" url="${escapeAttr(cleanUrl)}">\n${contextBody(quote)}\n</persona-context>`;
  return `${xml}\n\n${body}`;
}
