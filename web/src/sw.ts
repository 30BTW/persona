// The web client's service worker (docs/web/web.md "Install as an app"): built on its own to /sw.js (vite.config.ts) and
// registered by lib/pwa.ts. It makes the installed app start fast and still open when the hub can't be reached: the
// shell (index.html) comes from the hub when it answers in time, else from the cache (but anything a layer in front of
// the hub answers with, a redirect, 0/401/403/407/511, reaches the browser; a sign-in page is never cached); hashed assets from the cache.
// A persona.keep-shell message fetches and caches the current shell with its first-screen assets.
// The API is never touched (lib/sw-routes.ts). It also shows what the hub pushes while no page is open (Web Push, #7459,
// lib/sw-push.ts).
import { bounded, cachedAsset, fetchAsset, openCache } from "./lib/sw-assets";
import { clickNotification, type ClickClients } from "./lib/sw-click";
import { applyPushBadge, pushedNotification, type WorkerBadgingNavigator } from "./lib/sw-push";
import { afterPaintIn, ASSET_CACHE, ASSET_LIMIT, assetsIn, SHELL_CACHE, SHELL_TIMEOUT_MS, strategy } from "./lib/sw-routes";
import { dropShellIfMissingAsset, ensureKeptShell, isCacheableAsset, keepCompleteShell, onKeepShellMessage, pageFirst, restoreShellIfCached, shellKeeper, shellResponse, trimAssetCache, verifiedCachedShell, type CacheLike } from "./lib/sw-shell";

// The tsconfig has the DOM's types, not the worker's: the few this file uses.
interface ExtendableEvent extends Event {
  waitUntil(p: Promise<unknown>): void;
}
interface NotificationEvent extends ExtendableEvent {
  notification: Notification;
  /** The button clicked; "" for the notification itself. */
  action: string;
}
interface FetchEvent extends ExtendableEvent {
  clientId: string;
  request: Request;
  respondWith(r: Promise<Response>): void;
}
interface PushEvent extends ExtendableEvent {
  data: { json(): unknown } | null;
}
const worker = self as unknown as {
  location: Location;
  navigator?: WorkerBadgingNavigator;
  registration: ServiceWorkerRegistration;
  skipWaiting(): Promise<void>;
  clients: ClickClients & { get(id: string): Promise<{ postMessage(data: string): void } | undefined>; claim(): Promise<void> };
  addEventListener(type: "install" | "activate", f: (e: ExtendableEvent) => void): void;
  addEventListener(type: "notificationclick", f: (e: NotificationEvent) => void): void;
  addEventListener(type: "fetch", f: (e: FetchEvent) => void): void;
  addEventListener(type: "message", f: (e: MessageEvent<unknown> & ExtendableEvent) => void): void;
  addEventListener(type: "push", f: (e: PushEvent) => void): void;
};

// Keep speculative downloads off the first screen. An explicit pre-update request still runs immediately.
const KEEP_DELAY_MS = 15_000;

// The page's requests for hashed files while they download (asset below), for keepShell to wait on rather than fetch
// the same file beside the page (lib/sw-shell.ts pageFirst).
const downloading = new Map<string, Promise<unknown>>();
let askedAt = 0;
const pageRequests = { pending: (url: string) => downloading.get(url), lastAsked: () => askedAt };

let isUpdate = false;
let lastKeptShell: Response | undefined;
const openShellCache = () => openCache(SHELL_CACHE);

// Startup assets are required. Keep the after-paint files on a best-effort basis for offline visits.
async function keepShell(res: Response, patience = 0) {
  const copy = res.clone();
  const assets = await openCache(ASSET_CACHE);
  const download = patience > 0 ? pageFirst(assets, patience, fetchAsset, [], pageRequests) : fetchAsset;
  const ok = await bounded(
    keepCompleteShell(res, openShellCache, assets, download, ASSET_LIMIT, assetsIn, afterPaintIn),
    25_000,
  );
  if (ok && isUpdate) lastKeptShell = copy;
  return ok;
}

// Give the hub the same response budget as a navigation so a stalled fetch cannot block later messages.
const fetchShell = () => fetch("/", { cache: "no-cache", signal: AbortSignal.timeout(SHELL_TIMEOUT_MS) });
const keepNow = shellKeeper(fetchShell, (r) => keepShell(r, 0));
const keepDeferred = shellKeeper(fetchShell, (r) => keepShell(r, 2000));
// Read the current shell after the delay so an old navigation cannot overwrite a newer build.
let scheduled: Promise<boolean> | undefined;
function keepLater() {
  scheduled ??= new Promise<void>((resolve) => setTimeout(resolve, KEEP_DELAY_MS))
    .then(keepDeferred).finally(() => { scheduled = undefined; });
  return scheduled;
}
worker.addEventListener("message", (e) => {
  if (e.data === "persona.keep-later") e.waitUntil(keepLater());
  else onKeepShellMessage(e, keepNow);
});

// Oldest first: Cache.keys() is in insertion order; never evict assets required by the kept shell.
async function trim(cache: CacheLike) {
  const keys = await cache.keys();
  if (keys.length <= ASSET_LIMIT) return;
  let keep: Set<string> | undefined;
  try {
    const saved = await (await openCache(SHELL_CACHE)).match("/", { ignoreVary: true });
    if (saved) {
      const html = await bounded(saved.clone().text());
      keep = new Set([...assetsIn(html), ...afterPaintIn(html)]);
    }
  } catch {
    // A cache timeout gives no evidence that the saved shell is disposable.
    return;
  }
  await trimAssetCache(cache, ASSET_LIMIT, keep);
}

// Verify after claiming clients that an open stale tab did not delete or overwrite the shell kept during install (#48590).
async function ensureUpdateShell() {
  isUpdate = false;
  const kept = lastKeptShell;
  lastKeptShell = undefined;
  try {
    await ensureKeptShell(openShellCache, kept, keepNow);
  } catch {
    // Best effort: never block activation on transient storage or network errors.
  }
}

worker.addEventListener("install", (e) => {
  // Cold first visits defer shell caching to keep-later off the first screen (#48615); deploy updates keep the new shell.
  isUpdate = Boolean(worker.registration.active || worker.registration.waiting);
  e.waitUntil(
    (isUpdate ? keepNow().catch(() => {}) : Promise.resolve())
      .then(() => worker.skipWaiting()),
  );
});

worker.addEventListener("activate", (e) => {
  const mine = [SHELL_CACHE, ASSET_CACHE];
  e.waitUntil(
    bounded(caches.keys()
      .then((names) => Promise.all(names.filter((n) => n.startsWith("persona-") && !mine.includes(n)).map((n) => caches.delete(n))))).catch(() => {})
      .then(() => worker.clients.claim())
      .then(() => (isUpdate ? ensureUpdateShell() : undefined)),
  );
});

worker.addEventListener("fetch", (e) => {
  const req = e.request;
  switch (strategy(new URL(req.url), worker.location.origin, req.method, req.mode)) {
    case "shell":
      return e.respondWith(shell(e));
    case "asset":
      return e.respondWith(asset(e));
    case "static":
      return e.respondWith(fresh(req));
    // Pass-through requests, including recovery navigations, keep the browser's normal network and redirect handling.
    case "pass":
      return;
  }
});

// Drops the built-in shell and asset caches and unregisters this worker when the hub starts serving a custom web_shell,
// so built-in cached /assets/ never bleed across shells or interfere with custom shell recovery (#15396).
async function dropBuiltInCaches() {
  await Promise.allSettled([caches.delete(SHELL_CACHE), caches.delete(ASSET_CACHE), worker.registration.unregister()]);
}

// When Cookie Store API is available and a custom web_shell cookie is active, skip the cached built-in shell fallback so
// a slow first bundle RPC cannot lose the race to a stale cached built-in page.
async function hasActiveCustomShellCookie(): Promise<boolean> {
  const store = (worker as unknown as {
    cookieStore?: {
      get?: (name: string) => Promise<{ value?: string } | null>;
      getAll?: (name: string) => Promise<Array<{ value?: string }>>;
    };
  }).cookieStore;
  const name = worker.location.protocol === "https:" ? "__Host-persona_web_shell" : "persona_web_shell";
  try {
    let value = "";
    if (store?.getAll) {
      const all = await store.getAll(name);
      if (all.length !== 1) return false;
      value = all[0]?.value ?? "";
    } else if (store?.get) {
      const c = await store.get(name);
      value = c?.value ?? "";
    } else {
      return false;
    }
    const raw = value ? decodeURIComponent(value).trim() : "";
    return Boolean(raw) && raw !== "builtin" && raw !== "default" && raw.includes("/");
  } catch {
    return false;
  }
}

async function keepFromNavigation(res: Response) {
  try {
    await restoreShellIfCached(openShellCache, await openCache(ASSET_CACHE), res, assetsIn);
  } catch {
    // Fall through to the normal delayed refresh.
  }
  return keepLater();
}

// The hub's shell when it answers within SHELL_TIMEOUT_MS (and it's kept for next time); the cached one when it's slow,
// unreachable or fails; a redirect or 401/403 (an expired sign-in) goes to the browser so it follows it
// (lib/sw-shell.ts). Without a verified bootable cached shell, whatever the hub does.
function shell(e: FetchEvent): Promise<Response> {
  return shellResponse({
    fetch: () => fetch(e.request),
    cached: () => bounded((async () => {
      if (await hasActiveCustomShellCookie()) return undefined;
      const [shells, assets] = await Promise.all([openCache(SHELL_CACHE), openCache(ASSET_CACHE)]);
      return verifiedCachedShell(shells, assets, assetsIn);
    })(), 1200).catch(() => undefined),
    keep: keepFromNavigation,
    onCustomShell: () => dropBuiltInCaches(),
    waitUntil: (p) => e.waitUntil(p),
    timeoutMs: SHELL_TIMEOUT_MS,
  });
}

async function asset(event: FetchEvent): Promise<Response> {
  const req = event.request;
  const hit = await cachedAsset(req);
  if (hit) return hit;
  const path = new URL(req.url).pathname;
  askedAt = Date.now();
  const notify = event.clientId && /\.(js|css)$/.test(path) ? () => {
    void worker.clients.get(event.clientId).then((client) => client?.postMessage("persona.boot-bytes")).catch(() => {});
  } : undefined;
  const got = fetchAsset(req, notify);
  // Clone before respondWith consumes the body. A blocked write or trim never holds up the page.
  const settled = got.then(async (r) => {
    if (isCacheableAsset(r)) {
      const copy = r.clone();
      const cache = await openCache(ASSET_CACHE);
      await cache.put(req, copy);
      await trim(cache);
    } else if (r.status === 404) {
      await dropShellIfMissingAsset(await openCache(SHELL_CACHE), path, assetsIn);
    }
  }).catch(() => {}).finally(() => {
    if (downloading.get(path) === settled) downloading.delete(path);
  });
  downloading.set(path, settled);
  event.waitUntil(settled);
  return got.catch(async () => (await cachedAsset(req)) ?? Response.error());
}

// The icons and the manifest: the hub's, kept with the shell; the kept copy when the hub can't be reached.
async function fresh(req: Request): Promise<Response> {
  try {
    const r = await fetchAsset(req);
    if (isCacheableAsset(r)) {
      const cache = await openCache(SHELL_CACHE).catch(() => undefined);
      await cache?.put(req, r.clone()).catch(() => {});
    }
    return r;
  } catch {
    const cache = await openCache(SHELL_CACHE).catch(() => undefined);
    return (await cache?.match(req, { ignoreVary: true }).catch(() => undefined)) ?? Response.error();
  }
}

// A notification the page had the worker show (lib/notify.ts postNotification: where the page can't make one itself, or
// a permission card's, with Allow / Deny): clicking it brings an open window of the app forward on the agent's
// conversation, or opens one; a button is answered by an open window without bringing it forward (lib/sw-click.ts).
worker.addEventListener("notificationclick", (e) => {
  e.notification.close();
  e.waitUntil(clickNotification(worker.clients, e.notification.data as { url?: string; ix?: string } | null, e.action));
});

// What the hub pushed while no page of the app was open (Web Push, #7459): always shown, as the browser asks of a push
// (userVisibleOnly), under the tag the page gives the same event, so the page takes it back once the event is over.
// Its click is the notificationclick above: the conversation, the card or the to-do it is about.
worker.addEventListener("push", (e) => {
  let raw: unknown;
  try {
    raw = e.data?.json();
  } catch {
    raw = undefined; // not JSON: still a notification, the app's name
  }
  const n = pushedNotification(raw, worker.registration.scope);
  e.waitUntil(
    Promise.all([
      worker.registration.showNotification(n.title, n.options),
      applyPushBadge(raw, worker.navigator, worker.clients).catch(() => false),
    ]),
  );
});
