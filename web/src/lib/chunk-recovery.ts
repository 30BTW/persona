// Stale-chunk reload recovery shared by startup (main.tsx) and route boundaries (views/PageBoundary.tsx).
// Kept free of React and i18n so main.tsx can recover before either has loaded.

/** sw-routes.ts SHELL_CACHE, written again: importing a value from the worker's module splits it into a shared chunk
 *  that classic sw.js cannot import (sw-entry-check.ts); tested equal in startup-recovery.test.ts. */
export const SHELL_CACHE_NAME = "persona-shell-v2";

const RELOADED = "persona.chunkReload";
const RELOAD_WINDOW_MS = 60_000;

/** Whether an error is a chunk that would not load (a dynamic import whose file is gone, a bad MIME type, or a network failure). */
export function isChunkError(e: unknown): boolean {
  const msg = e instanceof Error ? `${e.name} ${e.message}` : String(e);
  return /dynamically imported module|Importing a module script failed|error loading dynamically|not a valid JavaScript MIME type|ChunkLoadError/i.test(msg);
}

/** Whether to reload for this error: a chunk error, and not one we already reloaded for in the last minute. */
export function reloadsFor(
  e: unknown,
  lastReload: number | null,
  now: number,
  match: (error: unknown) => boolean = isChunkError,
): boolean {
  return match(e) && (lastReload === null || now - lastReload > RELOAD_WINDOW_MS);
}

function lastReload(): number | null {
  try {
    const v = Number(sessionStorage.getItem(RELOADED));
    return Number.isFinite(v) && v > 0 ? v : null;
  } catch {
    return null;
  }
}

/** Reloads the current page (extracted so jsdom tests can observe chunk-recovery reloads without mutating window.location). */
export const reloadPage = () => location.reload();

/** Drops the cached built-in shell so a recovery reload cannot boot the same stale HTML from Service Worker cache. */
export async function clearShellCache(): Promise<void> {
  try {
    if ("caches" in globalThis) await caches.delete(SHELL_CACHE_NAME);
  } catch {
    // CacheStorage blocked or unavailable
  }
}

/** Reloads the page after clearing any stale cached shell when CacheStorage is available. */
export function reloadClearingShell(reload: () => void = reloadPage): void {
  if ("caches" in globalThis) void clearShellCache().finally(reload);
  else reload();
}

/** How long the server gets to say whether the build is gone before the reload goes ahead without clearing. */
const ASK_MS = 4000;

/** Whether to drop the cached shell before the reload: only when this page's build is gone from the server (a redeploy:
 *  the file the error names, else the page's entry script, answers 404 or 410). When the file cannot be had at all (the
 *  server out of reach while the browser reports itself online) the reload must find the service worker's copy, so the
 *  shell stays. index.html's boot guard asks the same way (askServer). */
export async function staleBuild(error: unknown): Promise<boolean> {
  const msg = error instanceof Error ? error.message : String(error);
  const named = /(?:https?:\/\/[^\s'")]+)?\/assets\/[^\s'"?#)]+/.exec(msg)?.[0];
  const page = typeof document === "undefined" ? undefined : document;
  const target = named ?? page?.querySelector<HTMLScriptElement>('script[type="module"][src*="assets/"]')?.src;
  if (!target || typeof fetch !== "function") return false;
  try {
    const signal = typeof AbortSignal.timeout === "function" ? AbortSignal.timeout(ASK_MS) : undefined;
    const r = await fetch(new URL(target, page?.baseURI), { method: "HEAD", cache: "no-store", credentials: "same-origin", signal });
    return r.status === 404 || r.status === 410;
  } catch {
    return false;
  }
}

/** The query parameters the app takes off the address on the same page (the chat's ?at=, a sign-in link's ?token=, the
 *  boot guard's ?_boot_r=); the rest of the query is part of the route (lib/router.ts: /s/…?view=term). */
const TRANSIENT_PARAMS = ["at", "token", "_boot_r"];

/** The page the address shows: its path and route query, without the parameters the app removes on the same page. */
function pageAddress(): string {
  if (typeof location === "undefined") return "";
  const q = new URLSearchParams(location.search);
  for (const name of TRANSIENT_PARAMS) q.delete(name);
  q.sort();
  return `${location.pathname}?${q.toString()}`;
}

/** Reloads once when a hashed chunk fails to load (e.g. after a hub redeploy); returns true when a reload was started.
 *  The cached shell is dropped first only when the server says the build is gone (staleBuild). */
export function reloadForStaleChunk(
  error: unknown,
  reload: () => void = reloadPage,
  match: (error: unknown) => boolean = isChunkError,
): boolean {
  if (typeof navigator !== "undefined" && navigator.onLine === false) return false;
  if (typeof location !== "undefined" && new URLSearchParams(location.search).getAll("no_boot_reload").includes("1")) return false;
  if (!reloadsFor(error, lastReload(), Date.now(), match)) return false;
  let saved = false;
  try {
    sessionStorage.setItem(RELOADED, String(Date.now()));
    saved = true;
  } catch {
    // Without sessionStorage, avoid an infinite reload loop when this navigation is already a reload.
  }
  if (!saved) {
    const nav = typeof performance !== "undefined"
      ? (performance.getEntriesByType?.("navigation")[0] as PerformanceNavigationTiming | undefined)
      : undefined;
    if (nav?.type === "reload") return false;
  }
  // The page the error broke; if the user has gone to another meanwhile (a page boundary resets on a new route), that
  // page is not reloaded, and the reload this would have been is given back.
  const at = pageAddress();
  void staleBuild(error)
    .then((stale) => (stale ? clearShellCache() : undefined))
    .finally(() => {
      if (pageAddress() === at) return reload();
      try {
        sessionStorage.removeItem(RELOADED);
      } catch {
        // storage blocked: nothing was kept
      }
    });
  return true;
}
