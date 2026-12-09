// 50–100 ms throttled `morphdom` streaming HTML diff engine (RFC 5.2, Phase 3).
// Incrementally diffs `<style>` and static DOM nodes while preserving focus, scroll position,
// input values, and CSS animations; strictly defers `<script>` execution until HTML stream close.

export const MORPH_MIN_MS = 50;
export const MORPH_MAX_MS = 100;
export const MORPH_DEFAULT_MS = 75;

export interface StreamingHtmlParts {
  /** Extracted `<style>` text contents (applied incrementally). */
  styles: string[];
  /** Static HTML markup with `<script>` blocks stripped until close. */
  bodyHtml: string;
  /** Deferred `<script>` blocks extracted in document order (never executed until close). */
  scripts: string[];
  /** Whether an unclosed `<script` tag was trimmed from the tail of the partial stream. */
  hasOpenScript: boolean;
}

/**
 * Splits a partial or complete HTML string into safe `<style>` blocks, static body markup,
 * and deferred `<script>` bodies. Any trailing unclosed `<script ...` tag is truncated out
 * of `bodyHtml` so half-generated JS never renders as text or throws syntax errors.
 */
export function extractStreamingHtmlParts(rawHtml: string): StreamingHtmlParts {
  const styles: string[] = [];
  const scripts: string[] = [];
  let hasOpenScript = false;

  // Strip full <script ...>...</script> blocks and capture their bodies for deferred hydration.
  let cleaned = rawHtml.replace(/<script\b[^>]*>([\s\S]*?)<\/script\s*>/gi, (_match, body: string) => {
    const trimmed = body.trim();
    if (trimmed) scripts.push(trimmed);
    return "";
  });

  // If a <script tag is opened near the streaming tail without a closing </script>, drop the tail.
  const openScriptIdx = cleaned.search(/<script\b/i);
  if (openScriptIdx >= 0) {
    hasOpenScript = true;
    cleaned = cleaned.slice(0, openScriptIdx);
  }

  // Extract complete <style> blocks for incremental stylesheet updates.
  cleaned = cleaned.replace(/<style\b[^>]*>([\s\S]*?)<\/style\s*>/gi, (_match, css: string) => {
    styles.push(css);
    return "";
  });
  // Drop trailing unclosed <style ... tail while streaming.
  const openStyleIdx = cleaned.search(/<style\b/i);
  if (openStyleIdx >= 0) {
    cleaned = cleaned.slice(0, openStyleIdx);
  }

  // Strip outer document wrappers if present so body markup diffs cleanly into the target root.
  cleaned = cleaned
    .replace(/<!doctype[^>]*>/gi, "")
    .replace(/<\/?(?:html|head|body)\b[^>]*>/gi, "")
    .replace(/<meta\b[^>]*>/gi, "")
    .replace(/<title\b[^>]*>[\s\S]*?<\/title\s*>/gi, "");

  return { styles, bodyHtml: cleaned, scripts, hasOpenScript };
}

function nodeKey(node: Node): string | null {
  if (node.nodeType !== 1) return null;
  const el = node as Element;
  return el.getAttribute("id") || el.getAttribute("data-key") || null;
}

function sameNodeKind(a: Node, b: Node): boolean {
  if (a.nodeType !== b.nodeType) return false;
  if (a.nodeType === 1) {
    const ea = a as Element;
    const eb = b as Element;
    return ea.tagName === eb.tagName && ea.namespaceURI === eb.namespaceURI;
  }
  return true;
}

function syncAttributes(fromEl: Element, toEl: Element): void {
  const fromAttrs = fromEl.attributes;
  for (let i = fromAttrs.length - 1; i >= 0; i--) {
    const name = fromAttrs[i].name;
    if (!toEl.hasAttribute(name)) {
      fromEl.removeAttribute(name);
    }
  }
  const toAttrs = toEl.attributes;
  for (let i = 0; i < toAttrs.length; i++) {
    const { name, value } = toAttrs[i];
    if (fromEl.getAttribute(name) !== value) {
      fromEl.setAttribute(name, value);
    }
  }
}

function syncFormControlState(fromEl: Element, toEl: Element): void {
  const doc = fromEl.ownerDocument;
  const isFocused = Boolean(doc && doc.activeElement === fromEl);
  if (fromEl.tagName === "INPUT" && toEl.tagName === "INPUT") {
    const a = fromEl as HTMLInputElement;
    const b = toEl as HTMLInputElement;
    if (!isFocused) {
      if (a.type !== "file" && a.value !== b.value) a.value = b.value;
      if (a.checked !== b.checked) a.checked = b.checked;
    }
  } else if (fromEl.tagName === "TEXTAREA" && toEl.tagName === "TEXTAREA") {
    const a = fromEl as HTMLTextAreaElement;
    const b = toEl as HTMLTextAreaElement;
    if (!isFocused && a.value !== b.value) a.value = b.value;
  } else if (fromEl.tagName === "OPTION" && toEl.tagName === "OPTION") {
    const a = fromEl as HTMLOptionElement;
    const b = toEl as HTMLOptionElement;
    if (a.selected !== b.selected) a.selected = b.selected;
  }
}

/**
 * Minimal in-place DOM diff (`morphdom`-compatible) that mutates `fromNode` to match `toNode`
 * while preserving element identity, active focus, scroll offsets, and user-typed input state.
 */
export function morphNode(fromNode: Node, toNode: Node): Node {
  if (fromNode === toNode) return fromNode;

  if (!sameNodeKind(fromNode, toNode)) {
    const clone = toNode.cloneNode(true);
    fromNode.parentNode?.replaceChild(clone, fromNode);
    return clone;
  }

  if (fromNode.nodeType === 3 || fromNode.nodeType === 8) {
    if (fromNode.nodeValue !== toNode.nodeValue) {
      fromNode.nodeValue = toNode.nodeValue;
    }
    return fromNode;
  }

  if (fromNode.nodeType === 1) {
    const fromEl = fromNode as Element;
    const toEl = toNode as Element;
    syncAttributes(fromEl, toEl);
    syncFormControlState(fromEl, toEl);
    morphChildren(fromEl, toEl);
  }
  return fromNode;
}

/** Morphs the child list of `fromParent` to match `toParent` with keyed reuse. */
export function morphChildren(fromParent: Element, toParent: Element): void {
  const toChildren = Array.from(toParent.childNodes);
  const targetKeys = new Set<string>();
  for (const child of toChildren) {
    const k = nodeKey(child);
    if (k) targetKeys.add(k);
  }

  const keyed = new Map<string, Element>();
  for (let i = 0; i < fromParent.childNodes.length; i++) {
    const child = fromParent.childNodes[i];
    const k = nodeKey(child);
    if (k && child.nodeType === 1 && targetKeys.has(k) && !keyed.has(k)) {
      keyed.set(k, child as Element);
    }
  }

  let curFrom = fromParent.firstChild;

  for (let i = 0; i < toChildren.length; i++) {
    const target = toChildren[i];
    const k = nodeKey(target);

    if (k && keyed.has(k)) {
      const matched = keyed.get(k)!;
      keyed.delete(k);
      if (matched !== curFrom) {
        fromParent.insertBefore(matched, curFrom);
      } else {
        curFrom = curFrom.nextSibling;
      }
      morphNode(matched, target);
      continue;
    }

    if (!curFrom) {
      fromParent.appendChild(target.cloneNode(true));
      continue;
    }

    // Preserve keyed nodes still needed later in the target list by inserting before them.
    const curKey = nodeKey(curFrom);
    if (curKey && keyed.get(curKey) === curFrom) {
      fromParent.insertBefore(target.cloneNode(true), curFrom);
      continue;
    }

    const next = curFrom.nextSibling;
    if (!curKey && !k && sameNodeKind(curFrom, target)) {
      morphNode(curFrom, target);
    } else {
      fromParent.replaceChild(target.cloneNode(true), curFrom);
    }
    curFrom = next;
  }

  // Remove any leftover trailing nodes from `curFrom` onward.
  while (curFrom) {
    const next = curFrom.nextSibling;
    fromParent.removeChild(curFrom);
    curFrom = next;
  }
}

export interface ThrottledMorpherOptions {
  /** Target container element whose children are morphed incrementally. */
  targetRoot: Element;
  /** Optional `<style>` element updated incrementally with extracted styles. */
  styleElement?: HTMLStyleElement | null;
  /** Throttle interval clamped to 50–100 ms (RFC 5.2). Default: 75 ms. */
  intervalMs?: number;
  /** Invoked once on `commit()` with the deferred `<script>` bodies (never called mid-stream). */
  onCommitScripts?: (scripts: readonly string[]) => void;
  /** Optional callback after each applied DOM morph pass (useful for height reporting / telemetry). */
  onApplied?: (stats: { morphCount: number; styleCount: number; deferredScripts: number }) => void;
}

export interface ThrottledHtmlMorpher {
  /** Queue a new cumulative partial HTML snapshot; coalesced on the 50–100 ms throttle window. */
  push(partialHtml: string): void;
  /** Flush any pending DOM diff immediately and release deferred `<script>` blocks for hydration. */
  commit(finalHtml?: string): readonly string[];
  /** Cancel pending timers and discard queued diffs. */
  dispose(): void;
  /** Current applied morph count (telemetry / tests). */
  readonly appliedCount: number;
  /** Effective clamped throttle window in milliseconds (50..100). */
  readonly intervalMs: number;
}

/**
 * Creates a 50–100 ms throttled streaming HTML `morphdom` controller.
 * Ensures `<style>` and static DOM nodes diff smoothly while `<script>` execution is strictly
 * deferred until `commit()` is called upon stream close.
 */
export function createThrottledHtmlMorpher(opts: ThrottledMorpherOptions): ThrottledHtmlMorpher {
  const rawInterval = typeof opts.intervalMs === "number" && Number.isFinite(opts.intervalMs) ? opts.intervalMs : MORPH_DEFAULT_MS;
  const intervalMs = Math.min(MORPH_MAX_MS, Math.max(MORPH_MIN_MS, Math.round(rawInterval)));
  let latestHtml: string | null = null;
  let lastAppliedAt = 0;
  let timer: ReturnType<typeof setTimeout> | null = null;
  let disposed = false;
  let committed = false;
  let appliedCount = 0;
  let lastScripts: string[] = [];

  const applyNow = (rawHtml: string) => {
    if (disposed) return;
    const parts = extractStreamingHtmlParts(rawHtml);
    lastScripts = parts.scripts;
    if (opts.styleElement) {
      const nextCss = parts.styles.join("\n");
      if (opts.styleElement.textContent !== nextCss) {
        opts.styleElement.textContent = nextCss;
      }
    }
    const doc = opts.targetRoot.ownerDocument;
    if (doc) {
      const template = doc.createElement("template");
      template.innerHTML = parts.bodyHtml;
      const wrapper = doc.createElement("div");
      wrapper.appendChild(template.content);
      morphChildren(opts.targetRoot, wrapper);
    }
    appliedCount += 1;
    lastAppliedAt = Date.now();
    opts.onApplied?.({
      morphCount: appliedCount,
      styleCount: parts.styles.length,
      deferredScripts: parts.scripts.length,
    });
  };

  const flushScheduled = () => {
    timer = null;
    if (disposed || latestHtml === null) return;
    const html = latestHtml;
    latestHtml = null;
    applyNow(html);
  };

  return {
    get appliedCount() {
      return appliedCount;
    },
    get intervalMs() {
      return intervalMs;
    },
    push(partialHtml: string) {
      if (disposed || committed) return;
      latestHtml = partialHtml;
      const elapsed = Date.now() - lastAppliedAt;
      if (lastAppliedAt === 0 || elapsed >= intervalMs) {
        if (timer !== null) {
          clearTimeout(timer);
          timer = null;
        }
        flushScheduled();
      } else if (timer === null) {
        timer = setTimeout(flushScheduled, Math.max(1, intervalMs - elapsed));
      }
    },
    commit(finalHtml?: string) {
      if (disposed || committed) return [];
      if (timer !== null) {
        clearTimeout(timer);
        timer = null;
      }
      if (typeof finalHtml === "string") {
        latestHtml = null;
        applyNow(finalHtml);
      } else if (latestHtml !== null) {
        const html = latestHtml;
        latestHtml = null;
        applyNow(html);
      }
      committed = true;
      const scripts = [...lastScripts];
      if (scripts.length > 0) {
        opts.onCommitScripts?.(scripts);
      }
      return scripts;
    },
    dispose() {
      disposed = true;
      latestHtml = null;
      if (timer !== null) {
        clearTimeout(timer);
        timer = null;
      }
    },
  };
}
