interface HighlightBucket {
  base: Range[];
  pulsed: Range[];
}

const HIGHLIGHT_NAME = "persona-comment";
const HIGHLIGHT_FLASH_NAME = "persona-comment-flash";

// CSS.highlights is document-global. Publish the union of ranges from chat panes and file previews.
const highlightBuckets = new Map<symbol, HighlightBucket>();

export function supportsCustomHighlight(): boolean {
  return typeof CSS !== "undefined" && Boolean(CSS.highlights) && typeof Highlight !== "undefined";
}

function publishCustomHighlights(): void {
  if (!supportsCustomHighlight()) return;
  const base: Range[] = [];
  const pulsed: Range[] = [];
  for (const bucket of highlightBuckets.values()) {
    for (const r of bucket.base) base.push(r);
    for (const r of bucket.pulsed) pulsed.push(r);
  }
  if (base.length) CSS.highlights.set(HIGHLIGHT_NAME, new Highlight(...base));
  else CSS.highlights.delete(HIGHLIGHT_NAME);
  if (pulsed.length) CSS.highlights.set(HIGHLIGHT_FLASH_NAME, new Highlight(...pulsed));
  else CSS.highlights.delete(HIGHLIGHT_FLASH_NAME);
}

export function setInstanceHighlights(owner: symbol, base: Range[], pulsed: Range[]): void {
  if (base.length || pulsed.length) {
    highlightBuckets.set(owner, { base, pulsed });
    publishCustomHighlights();
  } else {
    clearInstanceHighlights(owner);
  }
}

export function clearInstanceHighlights(owner: symbol): void {
  if (highlightBuckets.delete(owner)) publishCustomHighlights();
}
