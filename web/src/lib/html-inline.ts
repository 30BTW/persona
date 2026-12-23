// Files a previewed HTML page uses from beside it (pictures, style sheets and their fonts / imports, scripts, icons),
// read from the machine through the hub and put into the page itself (data: URLs, inline <style> / <script>): the
// preview frame has no address to load them from and no network (docs/web/web.md "HTML preview", #1413). The page is parsed
// with DOMParser, whose documents load nothing and run nothing. With the page's scripts and network both on, only the
// files its read scope allows are read (html-read-scope.ts); the rest stay as written.
import { isRelativeRef, rewriteCssUrls } from "./html-preview";
import { localRef, pageFolder, readsFile, type HtmlReadScope } from "./html-read-scope";

export type ReadFile = (path: string, maxBytes: number) => Promise<Blob | null>;

export const INLINE_LIMITS = { files: 150, fileBytes: 10 << 20, totalBytes: 40 << 20 };

const MIME: Record<string, string> = {
  png: "image/png", jpg: "image/jpeg", jpeg: "image/jpeg", gif: "image/gif", webp: "image/webp", svg: "image/svg+xml", ico: "image/x-icon", avif: "image/avif", bmp: "image/bmp",
  woff: "font/woff", woff2: "font/woff2", ttf: "font/ttf", otf: "font/otf", mp4: "video/mp4", webm: "video/webm", mp3: "audio/mpeg", m4a: "audio/mp4", wav: "audio/wav", ogg: "audio/ogg",
};

/** `path` under the stand-in home folder `h`, written from `~` again; null when it is not under it. */
const underHome = (path: string | null, h: string) => (path === h ? "~" : path?.startsWith(h + "/") ? "~" + path.slice(h.length) : null);
const escapeStyleText = (css: string) => css.replace(/<\/style/gi, "<\\/style");
const IMPORT_RULE = /@import\s+(?:url\(\s*(?:(['"])([^'"]+)\1|([^'")\s]+))\s*\)|(['"])([^'"]+)\4)([^;]*);/gi;

function wrapImportConditions(body: string, rawCond: string): string {
  let rest = rawCond.trim();
  if (!body || !rest) return body;
  let hasLayer = false;
  let layerName = "";
  const layerFn = /^layer\(\s*([^)]*?)\s*\)\s*/i.exec(rest);
  if (layerFn) {
    hasLayer = true;
    layerName = layerFn[1].trim();
    rest = rest.slice(layerFn[0].length);
  } else {
    const bareLayer = /^layer(?![a-z0-9_-])\s*/i.exec(rest);
    if (bareLayer) {
      hasLayer = true;
      rest = rest.slice(bareLayer[0].length);
    }
  }
  let supportsCond = "";
  if (/^supports\(/i.test(rest)) {
    let depth = 0;
    let close = -1;
    for (let i = 8; i < rest.length; i++) {
      if (rest[i] === "(") depth++;
      else if (rest[i] === ")" && --depth === 0) {
        close = i;
        break;
      }
    }
    if (close > 8) {
      supportsCond = rest.slice(9, close).trim();
      rest = rest.slice(close + 1).trim();
    }
  }
  const mediaCond = rest.trim();
  let out = body;
  if (hasLayer) out = `@layer${layerName ? ` ${layerName}` : ""} {\n${out}\n}`;
  if (supportsCond) out = `@supports (${supportsCond}) {\n${out}\n}`;
  if (mediaCond) out = `@media ${mediaCond} {\n${out}\n}`;
  return out;
}

function assetType(blob: Blob, path: string): string {
  const ext = path.split(".").pop()?.toLowerCase() ?? "";
  return MIME[ext] || blob.type || "application/octet-stream";
}

async function dataURL(blob: Blob, path: string, signal?: AbortSignal): Promise<string> {
  signal?.throwIfAborted();
  const type = assetType(blob, path);
  const typed = blob.type === type ? blob : new Blob([blob], { type });
  const reader = new FileReader();
  const abort = () => reader.abort();
  signal?.addEventListener("abort", abort, { once: true });
  try {
    return await new Promise<string>((resolve, reject) => {
      reader.onload = () => resolve(String(reader.result));
      reader.onerror = () => reject(reader.error);
      reader.onabort = () => reject(new DOMException("Aborted", "AbortError"));
      reader.readAsDataURL(typed);
    });
  } finally {
    signal?.removeEventListener("abort", abort);
  }
}

/**
 * The page with what it uses from beside it inlined; how many files that took and how many could not be read. `scope`:
 * only the files it allows are read (scripts and network both on); without one, any file beside the page is read.
 * `home`: the computer's home folder, for a page named from it (`~/…`). Without it such a page's references are read
 * as written, the computer resolving `~`, but only when there is no scope (with one, the page has no folder to read in),
 * and never one refused for any page or one that climbs out of the home folder.
 */
export async function inlineSiblings(
  html: string,
  pagePath: string,
  read: ReadFile,
  signal?: AbortSignal,
  scope?: HtmlReadScope,
  home?: string | null,
): Promise<{ html: string; loaded: number; missing: number }> {
  const doc = new DOMParser().parseFromString(html, "text/html");
  const blobs = new Map<string, Promise<Blob | null>>();
  const placed = new Set<string>();
  let remaining = INLINE_LIMITS.totalBytes;
  let loaded = 0;
  let missing = 0;
  const forPlacement = async (path: string, binary: boolean): Promise<Blob | null> => {
    signal?.throwIfAborted();
    if (scope && !readsFile(scope, path)) { missing++; return null; }
    const limit = Math.min(INLINE_LIMITS.fileBytes, remaining);
    let pending = blobs.get(path);
    if (!pending) {
      if (!limit || blobs.size >= INLINE_LIMITS.files) { missing++; return null; }
      pending = read(path, limit).then(blob => blob && blob.size <= limit ? blob : null).catch(() => null);
      blobs.set(path, pending);
    }
    const blob = await pending;
    signal?.throwIfAborted();
    if (!blob) { missing++; return null; }
    const cost = binary ? 4 * Math.ceil(blob.size / 3) + 13 + assetType(blob, path).length : Math.max(1, blob.size);
    if (cost > remaining) {
      if (!placed.has(path)) blobs.set(path, Promise.resolve(null));
      missing++;
      return null;
    }
    if (!placed.has(path)) { placed.add(path); loaded++; }
    remaining -= cost;
    return blob;
  };
  const asData = async (path: string) => {
    const b = await forPlacement(path, true);
    return b ? dataURL(b, path, signal) : null;
  };
  const asText = async (path: string) => (await forPlacement(path, false))?.text() ?? null;

  // The page's folder on its computer (backslashes, drives and shares understood). A page named from the home folder
  // with the home unknown and no scope is read under a stand-in home (`/~`), through the same refusals as any page,
  // and its files are asked for as written (`~/…`, which the computer resolves). A reference that climbs out of the
  // home lands apart under two different stand-ins (it cannot come back into both), and is refused.
  const tildePage = !scope && !home && (pagePath === "~" || pagePath.startsWith("~/"));
  const folderOf = (p: string) => pageFolder(p, tildePage ? "/~" : home);
  const refOf = (d: string | null, ref: string) => {
    if (!tildePage || d == null) return localRef(d, ref);
    const path = underHome(localRef(d, ref), "/~");
    return path != null && path === underHome(localRef("/~~" + d.slice(2), ref), "/~~") ? path : null;
  };
  const rewriteOwnUrls = async (segment: string, baseDir: string | null): Promise<string> => {
    return rewriteCssUrls(segment, (u) => {
      const clean = u.trim();
      const path = isRelativeRef(clean) ? refOf(baseDir, clean) : null;
      return path ? asData(path) : null;
    });
  };

  /** A style sheet with its imports pulled in and its url()s inlined, relative to the folder it came from. */
  const sheet = async (css: string, dir: string | null, depth = 0): Promise<string> => {
    if (depth < 3) {
      const matches = [...css.matchAll(IMPORT_RULE)].filter((m) => isRelativeRef(m[2] ?? m[3] ?? m[5] ?? ""));
      if (matches.length) {
        let rebuilt = "";
        let cursor = 0;
        for (const m of matches) {
          const imp = (m[2] ?? m[3] ?? m[5] ?? "").trim();
          rebuilt += await rewriteOwnUrls(css.slice(cursor, m.index!), dir);
          const path = refOf(dir, imp);
          const text = path ? await asText(path) : null;
          rebuilt += text === null ? "" : wrapImportConditions(await sheet(text, folderOf(path!), depth + 1), m[6] ?? "");
          cursor = m.index! + m[0].length;
        }
        rebuilt += await rewriteOwnUrls(css.slice(cursor), dir);
        return rebuilt;
      }
    }
    return rewriteOwnUrls(css, dir);
  };

  // The page's folder on its computer (backslashes, drives and shares understood), or null: nothing is read. A page
  // named from the home folder whose own path climbs out of it has none either, by the same two stand-ins.
  const climbsOut = tildePage && underHome(pageFolder(pagePath, "/~"), "/~") !== underHome(pageFolder(pagePath, "/~~"), "/~~");
  const dir = climbsOut ? null : folderOf(pagePath);
  const inlineAttr = async (el: Element, name: string) => {
    const v = el.getAttribute(name);
    const path = v && isRelativeRef(v) ? refOf(dir, v) : null;
    if (!path) return;
    const data = await asData(path);
    if (data) el.setAttribute(name, data);
  };
  const relTokens = (el: Element) => (el.getAttribute("rel") ?? "").toLowerCase().trim().split(/\s+/);
  const media = async (selector: string, attr: string) => {
    const elements = doc.querySelectorAll(selector);
    for (let index = 0; index < elements.length;) {
      const count = Math.max(1, Math.min(4, Math.floor(remaining / INLINE_LIMITS.fileBytes)));
      const batch = [];
      for (let slot = 0; slot < count && index < elements.length; slot++) batch.push(inlineAttr(elements[index++], attr));
      await Promise.all(batch);
    }
  };
  await media('img[src], source[src], video[src], audio[src], input[type="image" i][src]', "src");
  await media("video[poster]", "poster");
  await media("image[href]", "href");
  for (const img of doc.querySelectorAll("img[srcset], source[srcset]")) if (img.getAttribute("srcset")!.split(",").some((c) => isRelativeRef(c.trim().split(/\s+/)[0]))) img.removeAttribute("srcset");
  const styles = doc.querySelectorAll("style");
  for (const link of doc.querySelectorAll("link[rel][href]")) {
    const rels = relTokens(link);
    if (rels.includes("icon")) await inlineAttr(link, "href");
    if (!rels.includes("stylesheet")) continue;
    const href = link.getAttribute("href")!;
    const path = isRelativeRef(href) ? refOf(dir, href) : null;
    if (!path) continue;
    const text = await asText(path);
    if (text === null) continue;
    const style = doc.createElement("style");
    const media = link.getAttribute("media");
    if (media) style.setAttribute("media", media);
    style.textContent = escapeStyleText(await sheet(text, folderOf(path)));
    link.replaceWith(style);
  }
  for (const style of styles) style.textContent = escapeStyleText(await sheet(style.textContent ?? "", dir));
  for (const el of doc.querySelectorAll("[style]")) {
    const s = el.getAttribute("style")!;
    if (/url\s*\(/i.test(s)) el.setAttribute("style", await rewriteOwnUrls(s, dir));
  }
  for (const script of doc.querySelectorAll("script[src]")) {
    const src = script.getAttribute("src")!;
    const path = isRelativeRef(src) ? refOf(dir, src) : null;
    if (!path) continue;
    const text = await asText(path);
    if (text === null) continue;
    script.removeAttribute("src");
    script.textContent = text.replace(/<\/script/gi, "<\\/script");
  }
  const doctype = /^\s*(?:<\?xml[^>]*>\s*)?<!doctype/i.test(html) ? "<!DOCTYPE html>" : "";
  return { html: doctype + doc.documentElement.outerHTML, loaded, missing };
}
