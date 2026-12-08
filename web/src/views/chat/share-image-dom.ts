// DOM redaction, decoupled scanning, cross-tag quote highlighting, and redacted plain-text assembly for Share-Image Studio.
import type { ExportMessage } from "../../lib/pick-export";
import {
  anonymizeSpeaker,
  applyRedactionToElement,
  findSensitiveMatches,
  redactPlainText,
  type RedactCategory,
  type RedactMatch,
  type RedactMode,
  type RedactOptions,
} from "../../lib/share-redact";
import type { ShareHighlight, ShareRedactToggleCategories } from "./share-image-prefs";

export interface ShareDomStats {
  counts: Record<RedactCategory, number>;
  total: number;
  active: number;
  exempt: number;
  appliedMatches: RedactMatch[];
}

export interface ShareTokenTooltips {
  exempt: string;
  redact: string;
  solid: string;
  mosaic: string;
  highlight: string;
}

const HIGHLIGHT_BLOCKS = "p, li, td, th, blockquote, h1, h2, h3, h4, h5, h6, [data-share-user-bubble]";
const HIGHLIGHT_SKIP = "[data-redact-id], pre, .code-block, [data-code-block], .share-ellipsis, [data-export-brand-footer], .quote-hl, .katex, svg";
const PLACEHOLDER_SPLIT_RE = /\[(?:redacted|email|phone|card|ID|IP|已隐藏|已遮盖|邮箱|手机号|银行卡|证件号|メール|電話|カード|秘匿)\]|<token>|~\/?|••••/gi;

/** Rewrites SVG element IDs and internal url(#…)/href="#…" references inside a cloned subtree so they never collide
 *  with the offscreen staging tree (fixes <PersonaAvatar>, <SessionMark>, and Mermaid SVGs in live preview). */
function dedupeSvgIds(root: HTMLElement): void {
  root.querySelectorAll("svg").forEach((svg, svgIdx) => {
    const map = new Map<string, string>();
    svg.querySelectorAll("[id]").forEach((el) => {
      const oldId = el.getAttribute("id");
      if (!oldId) return;
      const newId = `${oldId}-pv${svgIdx}`;
      map.set(oldId, newId);
      el.setAttribute("id", newId);
    });
    if (map.size === 0) return;
    const rewrite = (val: string) => val.replace(/url\(\s*#([^)\s'"]+)\s*\)/g, (m, id: string) => {
      const next = map.get(id);
      return next ? `url(#${next})` : m;
    });
    for (const el of [svg, ...Array.from(svg.querySelectorAll("*"))]) {
      for (const attr of Array.from(el.attributes)) {
        if ((attr.name === "href" || attr.name === "xlink:href") && attr.value.startsWith("#")) {
          const next = map.get(attr.value.slice(1));
          if (next) el.setAttribute(attr.name, `#${next}`);
        } else if (attr.value.includes("url(#")) {
          const next = rewrite(attr.value);
          if (next !== attr.value) el.setAttribute(attr.name, next);
        }
      }
    }
  });
}

/** Runs a full-category scan (decoupled from active switches/mode), applies the user's redaction mode to `root`,
 *  decorates `[data-redact-id]` spans with Studio styles/tooltips, and wraps quote highlights across inline tags. */
export function processShareCardDom(
  root: HTMLElement,
  opts: {
    mode: RedactMode;
    categories: ShareRedactToggleCategories;
    customTerms: readonly string[];
    manualTerms: readonly string[];
    exemptIds: ReadonlySet<string>;
    labels?: RedactOptions["labels"];
    tooltips: ShareTokenTooltips;
    highlights: readonly ShareHighlight[];
  },
): ShareDomStats {
  dedupeSvgIds(root);
  // 1. Always scan all categories on a detached clone so chip counts and the header warning badge stay honest even
  //    when mode === "off" or individual categories are switched off.
  const scanClone = root.cloneNode(true) as HTMLElement;
  const scanResult = applyRedactionToElement(scanClone, {
    mode: "redact",
    categories: { secrets: true, pii: true, networkPaths: true, custom: true },
    customTerms: opts.customTerms,
    manualTerms: opts.manualTerms,
    labels: opts.labels,
  });

  // 2. Apply active redaction to the live preview subtree.
  let active = 0;
  let exempt = 0;
  let appliedMatches: RedactMatch[] = [];
  if (opts.mode !== "off") {
    const applied = applyRedactionToElement(root, {
      mode: opts.mode,
      categories: {
        secrets: opts.categories.secrets,
        pii: opts.categories.pii,
        networkPaths: opts.categories.networkPaths,
        custom: true,
      },
      customTerms: opts.customTerms,
      manualTerms: opts.manualTerms,
      exemptIds: opts.exemptIds,
      labels: opts.labels,
    });
    active = applied.summary.active;
    exempt = applied.summary.exempt;
    appliedMatches = applied.matches;

    root.querySelectorAll<HTMLElement>("[data-redact-id]").forEach((span) => {
      const isExempt = span.dataset.redactExempt === "true";
      const tokenMode = span.dataset.redactMode;
      span.classList.add("r-token");
      if (isExempt) {
        span.classList.add("is-exempt");
        span.title = opts.tooltips.exempt;
      } else if (tokenMode === "redact") {
        span.classList.add("mode-redact");
        span.title = opts.tooltips.redact;
      } else if (tokenMode === "mask-solid") {
        span.classList.add("mode-solid");
        const ch = span.style.getPropertyValue("--redact-ch") || "8";
        span.style.setProperty("--r-ch", ch);
        span.title = opts.tooltips.solid;
      } else if (tokenMode === "mask-mosaic") {
        span.classList.add("mode-mosaic");
        const ch = span.style.getPropertyValue("--redact-ch") || "8";
        span.style.setProperty("--r-ch", ch);
        span.title = opts.tooltips.mosaic;
      }
    });
  }

  // 3. Apply quote highlights (supports selections spanning <strong>, <code>, <em>, etc.).
  if (opts.highlights.length > 0) {
    applyHighlightsToElement(root, opts.highlights, opts.tooltips.highlight);
  }

  return {
    counts: scanResult.summary.byCategory,
    total: scanResult.summary.total,
    active,
    exempt,
    appliedMatches,
  };
}

/** Highlights matching text across inline elements within each text block without disturbing redacted spans or code blocks. */
export function applyHighlightsToElement(
  root: HTMLElement,
  highlights: readonly ShareHighlight[],
  title: string,
): void {
  const doc = root.ownerDocument ?? document;
  const blocks = root.querySelectorAll<HTMLElement>(HIGHLIGHT_BLOCKS);
  for (const block of blocks) {
    for (const hit of highlights) {
      if (!hit.text) continue;
      const walker = doc.createTreeWalker(block, NodeFilter.SHOW_TEXT);
      const segs: { node: Text; start: number; end: number; val: string }[] = [];
      let full = "";
      for (let n = walker.nextNode(); n; n = walker.nextNode()) {
        const textNode = n as Text;
        if (textNode.parentElement?.closest(HIGHLIGHT_SKIP)) continue;
        const v = textNode.nodeValue ?? "";
        if (!v) continue;
        segs.push({ node: textNode, start: full.length, end: full.length + v.length, val: v });
        full += v;
      }
      if (!full) continue;

      let pos = full.indexOf(hit.text);
      let matchLen = hit.text.length;
      if (pos < 0) {
        const normalized = hit.text.replace(/\s+/g, " ").trim();
        if (normalized.length >= 2) {
          const best = normalized
            .split(PLACEHOLDER_SPLIT_RE)
            .map((s) => s.trim())
            .filter((s) => s.length >= 2)
            .sort((a, b) => b.length - a.length)[0];
          if (best) {
            pos = full.indexOf(best);
            matchLen = best.length;
          }
        }
      }
      if (pos < 0) continue;

      const mStart = pos;
      const mEnd = pos + matchLen;
      for (const seg of segs) {
        const oStart = Math.max(mStart, seg.start);
        const oEnd = Math.min(mEnd, seg.end);
        if (oStart >= oEnd) continue;
        const ls = oStart - seg.start;
        const le = oEnd - seg.start;
        const frag = doc.createDocumentFragment();
        if (ls > 0) frag.appendChild(doc.createTextNode(seg.val.slice(0, ls)));
        const mark = doc.createElement("span");
        mark.className = "quote-hl";
        mark.dataset.hl = hit.text;
        mark.dataset.hlColor = hit.color;
        mark.dataset.hlStyle = hit.style;
        mark.title = title;
        mark.textContent = seg.val.slice(ls, le);
        frag.appendChild(mark);
        if (le < seg.val.length) frag.appendChild(doc.createTextNode(seg.val.slice(le)));
        seg.node.replaceWith(frag);
      }
    }
  }
}

/** Extracts unredacted text segments from a live drag Range for single-use manual masking. */
export function extractMaskOnceFragments(range: Range, fallbackText: string): string[] {
  const frag = range.cloneContents();
  const doc = range.startContainer.ownerDocument ?? document;
  const walker = doc.createTreeWalker(frag, NodeFilter.SHOW_TEXT);
  const pieces: string[] = [];
  for (let n = walker.nextNode(); n; n = walker.nextNode()) {
    const parent = (n as Text).parentElement;
    if (parent?.closest("[data-redact-id]")) continue;
    const v = (n.nodeValue ?? "").trim();
    if (v && !/^[\s：:，,。.、；;（）()\[\]]+$/.test(v)) pieces.push(v);
  }
  return pieces.length > 0 ? pieces : [fallbackText];
}

/** Builds clean plain text matching the active Studio settings and passes it through `redactPlainText`. */
export function buildSharePlainText(input: {
  heading: boolean;
  title?: string;
  subtitle?: string;
  messages: readonly ExportMessage[];
  selection?: { role: "user" | "assistant"; author: string; plainText: string };
  anonSender: boolean;
  speakerLabels: { user: string; assistant: string };
  redactOptions: Omit<RedactOptions, "exemptIds">;
  appliedMatches?: readonly RedactMatch[];
}): string {
  const sections: string[] = [];
  if (input.heading) {
    const headLines = [input.title?.trim(), input.subtitle?.trim()].filter(Boolean);
    if (headLines.length > 0) sections.push(headLines.join("\n"));
  }
  for (const m of input.messages) {
    const role = m.role === "user" ? "user" : "assistant";
    const speaker = anonymizeSpeaker({
      role,
      name: m.author,
      anonymous: input.anonSender,
      labels: input.speakerLabels,
    });
    const body = m.text.trim();
    if (!body) continue;
    sections.push(`${speaker}:\n${body}`);
  }
  if (input.selection) {
    const body = input.selection.plainText.trim();
    if (body) {
      const speaker = anonymizeSpeaker({
        role: input.selection.role,
        name: input.selection.author,
        anonymous: input.anonSender,
        labels: input.speakerLabels,
      });
      sections.push(`${speaker}:\n${body}`);
    }
  }
  const raw = sections.join("\n\n");
  if (!raw) return "";
  if (input.redactOptions.mode === "off") return raw;

  // Map per-category exempted occurrence indices from the live DOM to plain-text match IDs.
  let mappedExemptIds: Set<string> | undefined;
  const applied = input.appliedMatches ?? [];
  if (applied.some((m) => m.exempt)) {
    const exemptOrdinals = new Map<RedactCategory, Set<number>>();
    const seen = new Map<RedactCategory, number>();
    for (const m of applied) {
      const ord = seen.get(m.category) ?? 0;
      seen.set(m.category, ord + 1);
      if (m.exempt) {
        let bucket = exemptOrdinals.get(m.category);
        if (!bucket) {
          bucket = new Set<number>();
          exemptOrdinals.set(m.category, bucket);
        }
        bucket.add(ord);
      }
    }
    const plainMatches = findSensitiveMatches(raw, input.redactOptions);
    const plainSeen = new Map<RedactCategory, number>();
    mappedExemptIds = new Set<string>();
    for (const pm of plainMatches) {
      const ord = plainSeen.get(pm.category) ?? 0;
      plainSeen.set(pm.category, ord + 1);
      if (exemptOrdinals.get(pm.category)?.has(ord)) {
        mappedExemptIds.add(pm.id);
      }
    }
  }

  return redactPlainText(raw, {
    ...input.redactOptions,
    ...(mappedExemptIds && mappedExemptIds.size > 0 ? { exemptIds: mappedExemptIds } : {}),
  }).text;
}
