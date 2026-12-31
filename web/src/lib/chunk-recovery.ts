// Stale-chunk reload recovery shared by startup (main.tsx) and route boundaries (views/PageBoundary.tsx).
// Kept free of React and i18n so main.tsx can recover before either has loaded.

/** sw-routes.ts SHELL_CACHE, written again: importing a value from the worker's module splits it into a shared chunk
 *  that classic sw.js cannot import (sw-entry-check.ts); tested equal in startup-recovery.test.ts. */
export const SHELL_CACHE_NAME = "persona-shell-v2";

const RELOADED = "persona.chunkReload";
const RELOAD_WINDOW_MS = 60_000;
const SW_UPDATE_MS = 2_000;

// Diagnostics are installed by the post-render version checker.
export let recordReloadReason: (entry: string, detail?: string) => void = () => {};
export function trackReloads(record: typeof recordReloadReason) {
  recordReloadReason = record;
}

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

function pageEntry(): string {
  const src = typeof document === "undefined"
    ? ""
    : document.querySelector<HTMLScriptElement>('script[type="module"][src*="assets/"]')?.src ?? "";
  return /\/assets\/[^"'?#\s]+/.exec(src)?.[0] ?? "";
}

function lastReload(): number | null {
  try {
    const raw = sessionStorage.getItem(RELOADED);
    if (!raw) return null;
    const sep = raw.indexOf("|");
    const v = Number(sep >= 0 ? raw.slice(0, sep) : raw);
    if (!Number.isFinite(v) || v <= 0) return null;
    const prevEntry = sep >= 0 ? raw.slice(sep + 1) : "";
    const curEntry = pageEntry();
    // If the previous recovery reload actually booted a different entry script, it succeeded and must not block a fresh deploy.
    if (prevEntry && curEntry && prevEntry !== curEntry) return null;
    return v;
  } catch {
    return null;
  }
}

/** Reloads the current page (extracted so jsdom tests can observe chunk-recovery reloads without mutating window.location). */
export const reloadPage = () => location.reload();

/** Drops this page's stale cached built-in shell entry so a recovery reload cannot boot the same stale HTML from
 *  Service Worker cache, without deleting the whole cache bucket (which detaches concurrent worker handles, #48590)
 *  or wiping a newer build's shell that the worker has already cached. */
export async function clearShellCache(): Promise<void> {
  try {
    if (!("caches" in globalThis)) return;
    if (typeof caches.open !== "function") {
      await caches.delete(SHELL_CACHE_NAME);
      return;
    }
    const cache = await caches.open(SHELL_CACHE_NAME);
    const saved = await cache.match("/", { ignoreVary: true });
    if (!saved) return;
    const entry = pageEntry();
    const html = await saved.text();
    if (entry && html.includes("/assets/") && !html.includes(entry)) return;
    await cache.delete("/", { ignoreVary: true });
  } catch {
    // CacheStorage blocked or unavailable
  }
}

function updateServiceWorker(timeoutMs = SW_UPDATE_MS): Promise<void> {
  const sw = typeof navigator === "undefined" ? undefined : navigator.serviceWorker;
  if (!sw?.getRegistration) return Promise.resolve();
  let timer: ReturnType<typeof setTimeout> | undefined;
  const done = sw.getRegistration().then((reg) => reg?.update()).then(() => {}, () => {});
  const limit = new Promise<void>((resolve) => {
    timer = setTimeout(resolve, timeoutMs);
  });
  return Promise.race([done, limit]).finally(() => clearTimeout(timer));
}

function refreshShell(run: () => void): void {
  const hasCaches = "caches" in globalThis;
  const hasSw = typeof navigator !== "undefined" && !!navigator.serviceWorker?.getRegistration;
  if (!hasCaches && !hasSw) {
    run();
    return;
  }
  const tasks: Promise<unknown>[] = [];
  if (hasCaches) tasks.push(clearShellCache());
  if (hasSw) tasks.push(updateServiceWorker());
  void Promise.all(tasks).finally(run);
}

/** Reloads the page after clearing any stale cached shell and nudging the Service Worker update check (bounded). */
export function reloadClearingShell(reload: () => void = reloadPage, reason = "manual-or-boundary-reload"): void {
  recordReloadReason("chunk-recovery", reason);
  refreshShell(reload);
}

// Shared by the Vite listener and route boundaries. Keep the import rejection available to local fallbacks.
export let updating = false;
export function setBuildWaiting(value: boolean) {
  updating = value;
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
  let url: URL;
  try {
    url = new URL(target ?? "", page?.baseURI);
  } catch {
    return false;
  }
  if (!target || typeof fetch !== "function") return false;
  // A timer of its own, not AbortSignal.timeout, which older browsers lack (Safari before 16): the reload waits at most
  // ASK_MS for the answer wherever it runs.
  const abort = typeof AbortController === "function" ? new AbortController() : undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;
  const late = new Promise<boolean>((resolve) => {
    timer = setTimeout(() => {
      abort?.abort();
      resolve(false);
    }, ASK_MS);
  });
  const ask = fetch(url, { method: "HEAD", cache: "no-store", credentials: "same-origin", signal: abort?.signal }).then(
    (r) => r.status === 404 || r.status === 410,
    () => false,
  );
  try {
    return await Promise.race([ask, late]);
  } finally {
    clearTimeout(timer);
  }
}

let reloading = false;

function canReloadChunk(error: unknown, match: (error: unknown) => boolean = isChunkError): boolean {
  if (reloading) return match(error);
  if (updating) return false;
  if (typeof navigator !== "undefined" && navigator.onLine === false) return false;
  if (typeof location !== "undefined" && new URLSearchParams(location.search).getAll("no_boot_reload").includes("1")) return false;
  return reloadsFor(error, lastReload(), Date.now(), match);
}

function reserveReload(): boolean {
  try {
    const entry = pageEntry();
    sessionStorage.setItem(RELOADED, entry ? `${Date.now()}|${entry}` : String(Date.now()));
    return true;
  } catch {
    // Without sessionStorage, avoid an infinite reload loop when this navigation is already a reload.
    const nav = typeof performance !== "undefined"
      ? (performance.getEntriesByType?.("navigation")[0] as PerformanceNavigationTiming | undefined)
      : undefined;
    return nav?.type !== "reload";
  }
}

function releaseReload(): void {
  try {
    sessionStorage.removeItem(RELOADED);
  } catch {
    // storage blocked: nothing was kept
  }
}

function runReload(reload: () => void): void {
  reloading = false;
  if (!updating) {
    recordReloadReason("chunk-recovery", "stale-chunk");
    reload();
    return;
  }
  releaseReload();
}

/** Reloads once when a hashed chunk fails to load (e.g. after a hub redeploy); returns true when a reload was started.
 *  The cached shell is dropped first only when the server says the build is gone (staleBuild). */
export function reloadForStaleChunk(
  error: unknown,
  reload: () => void = reloadPage,
  match: (error: unknown) => boolean = isChunkError,
): boolean {
  if (reloading) return match(error);
  if (!canReloadChunk(error, match) || !reserveReload()) return false;
  reloading = true;
  // The reload follows the server's answer (at most ASK_MS) whatever the address does meanwhile: the app rewrites it on
  // the same page (?at=, ?session=, a conversation's tab address), so it cannot tell a new page from the same one.
  // The one exception is a new build found while asking: its own reload is coming and the shell it has just cached
  // stays, so this reload is given back.
  void staleBuild(error)
    .then((stale) => (stale && !updating ? Promise.all([clearShellCache(), updateServiceWorker()]) : undefined))
    .finally(() => runReload(reload));
  return true;
}

let pendingStale: { check: Promise<boolean>; reloaded: boolean } | null = null;

/** For post-mount chunk errors (`vite:preloadError`, `PageBoundary`, lazy loaders): reloads once only when the server
 *  confirms this page's build is gone (404 or 410). Offline or unreachable failures leave the mounted page alone without
 *  reloading or spending the 60 s reload slot, share one in-flight probe across concurrent failures, and run `onSkip`. */
export function reloadIfStaleBuild(
  error: unknown,
  reload: () => void = reloadPage,
  match: (error: unknown) => boolean = isChunkError,
  onSkip?: () => void,
): boolean {
  if (reloading) return match(error);
  if (!canReloadChunk(error, match)) return false;
  const probe = (pendingStale ??= { check: staleBuild(error), reloaded: false });
  void probe.check.then((stale) => {
    if (pendingStale === probe) pendingStale = null;
    if (probe.reloaded || reloading) return;
    if (!stale || !canReloadChunk(error, match) || !reserveReload()) {
      onSkip?.();
      return;
    }
    probe.reloaded = true;
    reloading = true;
    refreshShell(() => runReload(reload));
  }, () => {
    if (pendingStale === probe) pendingStale = null;
    onSkip?.();
  });
  return true;
}
