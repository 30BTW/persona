// What the service worker (src/sw.ts, docs/web/web.md "Install as an app") does with each request, kept apart so it can be tested.
// Only the client's own files: the API, its WebSocket and images (/api/) and the admin page (/admin) always go to the
// hub untouched, so nothing live is ever served from a cache.

/** index.html, kept under "/" whatever path loaded it (a `?token=` sign-in link never becomes a cache key). */
export const SHELL_CACHE = "persona-shell-v2";
/** Vite's content-hashed files under /assets/: immutable, kept until the newest ASSET_LIMIT. */
export const ASSET_CACHE = "persona-assets-v1";
/** About three builds' worth of chunks (a build has ~130), so a redeploy never evicts the running one's. */
export const ASSET_LIMIT = 400;
/** How long a page load waits for the hub before starting from the cached shell. */
export const SHELL_TIMEOUT_MS = 3500;

export type Strategy =
  | "shell" // a page load: the hub's index.html, else the cached one
  | "asset" // a hashed file: the cache, else the hub
  | "static" // the icons and the manifest at the root: the hub, else the cache
  | "pass"; // everything else: not touched

export function strategy(url: URL, origin: string, method: string, mode: string): Strategy {
  if (method !== "GET" || url.origin !== origin) return "pass";
  const p = url.pathname;
  if (p === "/api" || p.startsWith("/api/") || p === "/admin" || p.startsWith("/admin/")) return "pass";
  if (p === "/sw.js" || p === "/share" || p.startsWith("/share/") || p === "/share-assets" || p.startsWith("/share-assets/") || p === "/public-share" || p.startsWith("/public-share/") || p === "/r" || p.startsWith("/r/") || p === "/review-assets" || p.startsWith("/review-assets/") || p === "/public-review" || p.startsWith("/public-review/")) return "pass";
  if (url.searchParams.has("shell")) return "pass";
  if (mode === "navigate") return url.searchParams.getAll("safe_ui").includes("1") ? "pass" : "shell";
  if (p.startsWith("/assets/")) return "asset";
  if (/^\/[^/]+\.(png|webmanifest)$/.test(p)) return "static";
  return "pass";
}

/** The /assets/ files a shell loads up front (its static script/CSS/preloads plus startup-preload's dynamic first-screen
 * manifest in <head>), cached with it so it can boot offline or across a hub restart without missing chunks. The build
 * writes static tags relative to the page's <base> ("./assets/…", vite.config.ts), which is "/" wherever the worker runs
 * (lib/pwa.ts registers it only at the root). */
export function assetsIn(html: string): string[] {
  const out = new Set<string>();
  for (const m of html.matchAll(/(?:src|href)="(?:\.)?(\/assets\/[^"?#]+)"/g)) out.add(m[1]);
  if (out.size === 0) return [];
  const headEnd = html.indexOf("</head>");
  const head = headEnd >= 0 ? html.slice(0, headEnd) : html;
  // the minifier writes those names as template literals (`assets/…`), so a backtick counts as a quote too
  for (const m of head.matchAll(/["'`](?:\.?\/)?(assets\/[^"'`?#\s]+\.(?:js|css))["'`]/g)) out.add(`/${m[1]}`);
  for (const f of bootIn(html)) out.add(f);
  return [...out];
}

/** The tag the build writes into the page's <head> (vite.config.ts) naming the files of the chunk the page asks for
 *  right after its first render (views/after-paint.tsx): bare file names under /assets/, so that assetsIn, which reads
 *  every "assets/…" in the head, does not count them among the files a shell needs to start. */
export function afterPaintTag(files: readonly string[]): string {
  return `<meta name="persona-after-paint" content="${files.map((f) => f.replace(/^assets\//, "")).join(" ")}">`;
}

/** The files afterPaintTag names in a shell: kept with it and never trimmed while it is kept, but not needed to start
 *  it, so a shell is kept and served without them (src/sw.ts). */
export function afterPaintIn(html: string): string[] {
  const names = /<meta name="persona-after-paint" content="([^"]*)">/.exec(html)?.[1] ?? "";
  return names.split(" ").filter((name) => /^[A-Za-z0-9_.-]+\.(?:js|css)$/.test(name)).map((name) => `/assets/${name}`);
}

/** The tag the build writes into the page's <head> (vite.config.ts) naming the chunks main.tsx imports while it starts
 *  that no tag or preload list names: the small chunks Rolldown cuts for a lazy import of a module that lives in a
 *  startup chunk (they only re-export it). Bare file names under /assets/. */
export function bootTag(files: readonly string[]): string {
  return `<meta name="persona-boot" content="${files.map((f) => f.replace(/^assets\//, "")).join(" ")}">`;
}

/** The files bootTag names in a shell: needed to start it, so kept and checked with its other startup files. */
export function bootIn(html: string): string[] {
  const names = /<meta name="persona-boot" content="([^"]*)">/.exec(html)?.[1] ?? "";
  return names.split(" ").filter((name) => /^[A-Za-z0-9_.-]+\.js$/.test(name)).map((name) => `/assets/${name}`);
}

/** The files of a shell its page asks for only after the first screen: the whole stylesheet that takes the place of the
 *  first screen's part (lib/rest-styles.ts). */
export function laterIn(html: string): string[] {
  return [...html.matchAll(/data-whole-href="(?:\.)?(\/assets\/[^"?#]+)"/g)].map((m) => m[1]);
}
