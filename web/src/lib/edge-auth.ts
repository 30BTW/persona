// A sign-in layer in front of the hub (a gateway or proxy with its own login) that has expired answers the hub's own
// requests with a redirect or its login page. The service worker already hands such a page load to the browser
// (lib/sw-shell.ts); this is the running page's side: an /api call, or the probe after the socket fails, that sees one
// reloads the page once so the layer takes over and sends the browser to its sign-in. Never a retry loop: one reload per
// RELOAD_GUARD_MS, and a plain network failure (offline) is not an interception.
import { BASE } from "./base";
import { contentTypeEssence } from "./error-hook";
import { restoreImportLink } from "./import-link";
import { noteSignInRecovered, preserveForSignInReload } from "./sign-in-preservation";

export const RELOAD_GUARD_MS = 60_000;
export const RELOAD_LOCK_LEASE_MS = 15_000;
export const CROSS_TAB_RELOAD_LOCK_KEY = "persona.edge-reload-lock";
export const EDGE_AUTH_CHANNEL_NAME = "persona.edge-auth";
const LOCK_CLOCK_SKEW_MS = 5_000;
export const EDGE_AUTH_ERROR_CODE = "edge_auth_required";
const KEY = "persona.edge-reload";
export const HUB_AUTH_HEADER = "X-Persona-Auth";
const HUB_AUTH_REJECTED = "rejected";
const REQUEST_ID_HEADER = "X-Request-Id";
const EDGE_AUTH_STATUSES = new Set([401, 403, 407, 511]);

type LockStorage = Pick<Storage, "getItem" | "setItem"> & Partial<Pick<Storage, "removeItem">>;
type ChannelSender = Pick<BroadcastChannel, "postMessage">;

interface ReloadLease {
  owner: string;
  nonce: string;
  at: number;
  expiresAt: number;
}

type EdgeAuthChannelMessage =
  | { type: "reload-claimed"; owner: string; at: number; expiresAt: number }
  | { type: "reload-released"; owner: string }
  | { type: "recovered"; owner: string };

export interface ReloadForSignInOptions {
  lockStorage?: LockStorage | null;
  channel?: ChannelSender | null;
  ownerId?: string;
}

let tabOwnerId = "";
let leaseSeq = 0;
let inTabReloadLease: ReloadLease | null = null;
let peerReloadLease: { owner: string; at: number; expiresAt: number } | null = null;
let sharedChannel: BroadcastChannel | null | undefined;

function currentTabOwnerId(): string {
  if (!tabOwnerId) {
    const rand = typeof crypto !== "undefined" && typeof crypto.randomUUID === "function"
      ? crypto.randomUUID()
      : `${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`;
    tabOwnerId = `tab-${rand}`;
  }
  return tabOwnerId;
}

function nextLeaseNonce(): string {
  leaseSeq += 1;
  return `${leaseSeq}-${Math.random().toString(36).slice(2, 8)}`;
}

function isLeaseActive(lease: { at: number; expiresAt: number } | null | undefined, now: number): boolean {
  if (!lease) return false;
  if (!Number.isFinite(lease.at) || !Number.isFinite(lease.expiresAt)) return false;
  if (lease.expiresAt <= now) return false;
  // Ignore future-dated or abnormally long leases so clock jumps or corrupt storage cannot permanently wedge redirects.
  if (lease.at > now + LOCK_CLOCK_SKEW_MS) return false;
  if (lease.expiresAt - lease.at > RELOAD_LOCK_LEASE_MS + LOCK_CLOCK_SKEW_MS) return false;
  return true;
}

function parseStoredLease(raw: string | null | undefined): ReloadLease | null {
  if (!raw) return null;
  try {
    const parsed = JSON.parse(raw) as Partial<ReloadLease> | null;
    if (!parsed || typeof parsed !== "object") return null;
    if (typeof parsed.owner !== "string" || !parsed.owner) return null;
    if (typeof parsed.nonce !== "string" || !parsed.nonce) return null;
    if (typeof parsed.at !== "number" || typeof parsed.expiresAt !== "number") return null;
    return { owner: parsed.owner, nonce: parsed.nonce, at: parsed.at, expiresAt: parsed.expiresAt };
  } catch {
    return null;
  }
}

function handleChannelMessage(raw: unknown): void {
  if (!raw || typeof raw !== "object") return;
  const msg = raw as Partial<EdgeAuthChannelMessage>;
  if (typeof msg.owner !== "string" || !msg.owner) return;
  if (msg.type === "reload-claimed") {
    if (msg.owner === currentTabOwnerId()) return;
    if (
      typeof msg.at !== "number" || typeof msg.expiresAt !== "number"
      || !Number.isFinite(msg.at) || !Number.isFinite(msg.expiresAt)
      || msg.expiresAt <= msg.at
    ) return;
    if (msg.expiresAt - msg.at > RELOAD_LOCK_LEASE_MS + LOCK_CLOCK_SKEW_MS) return;
    if (!isLeaseActive(peerReloadLease, Date.now()) || msg.expiresAt > peerReloadLease!.expiresAt) {
      peerReloadLease = { owner: msg.owner, at: msg.at, expiresAt: msg.expiresAt };
    }
    return;
  }
  if (msg.type === "reload-released") {
    if (peerReloadLease?.owner === msg.owner) peerReloadLease = null;
    return;
  }
  if (msg.type === "recovered") {
    peerReloadLease = null;
    inTabReloadLease = null;
    noteSignInRecovered();
    notifyEdgeAuthRecovered();
  }
}

function defaultBroadcastChannel(): BroadcastChannel | null {
  if (sharedChannel !== undefined) return sharedChannel;
  try {
    if (typeof BroadcastChannel === "undefined") {
      sharedChannel = null;
      return null;
    }
    const ch = new BroadcastChannel(EDGE_AUTH_CHANNEL_NAME);
    ch.onmessage = (ev: MessageEvent) => handleChannelMessage(ev.data);
    (ch as unknown as { unref?: () => void }).unref?.();
    sharedChannel = ch;
    return ch;
  } catch {
    sharedChannel = null;
    return null;
  }
}

function ensureBroadcastChannel(channel?: ChannelSender | null): ChannelSender | null {
  if (channel !== undefined) return channel;
  return defaultBroadcastChannel();
}

function postChannelMessage(channel: ChannelSender | null | undefined, msg: EdgeAuthChannelMessage): void {
  const target = ensureBroadcastChannel(channel);
  if (!target) return;
  try {
    target.postMessage(msg);
  } catch {
    /* BroadcastChannel unavailable or closed: degrade cleanly */
  }
}

// Subscribe eagerly in browser tabs so a sibling tab that has not yet called reloadForSignIn
// still receives the very first cross-tab reload-claimed broadcast when localStorage is unavailable.
if (typeof window !== "undefined") {
  ensureBroadcastChannel();
}

function safeLocalStorage(): LockStorage | undefined {
  try {
    return typeof localStorage === "undefined" ? undefined : localStorage;
  } catch {
    return undefined;
  }
}

function clearStoredLease(lockStorage: LockStorage | null | undefined, owner?: string): void {
  if (!lockStorage) return;
  try {
    if (owner) {
      const current = parseStoredLease(lockStorage.getItem(CROSS_TAB_RELOAD_LOCK_KEY));
      if (current && current.owner !== owner) return;
    }
    if (typeof lockStorage.removeItem === "function") lockStorage.removeItem(CROSS_TAB_RELOAD_LOCK_KEY);
    else lockStorage.setItem(CROSS_TAB_RELOAD_LOCK_KEY, "");
  } catch {
    /* storage unavailable */
  }
}

function tryAcquireReloadLease(
  now: number,
  lockStorage: LockStorage | null | undefined,
  force: boolean,
  owner: string,
  channel: ChannelSender | null | undefined,
): ReloadLease | null {
  ensureBroadcastChannel(channel);
  if (!force) {
    if (inTabReloadLease?.owner === owner && isLeaseActive(inTabReloadLease, now)) return null;
    if (peerReloadLease && peerReloadLease.owner !== owner && isLeaseActive(peerReloadLease, now)) return null;
    if (lockStorage) {
      try {
        const stored = parseStoredLease(lockStorage.getItem(CROSS_TAB_RELOAD_LOCK_KEY));
        if (isLeaseActive(stored, now)) return null;
      } catch {
        /* unreadable cross-tab lock: degrade to in-tab + BroadcastChannel */
      }
    }
  }
  const lease: ReloadLease = { owner, nonce: nextLeaseNonce(), at: now, expiresAt: now + RELOAD_LOCK_LEASE_MS };
  if (lockStorage) {
    try {
      lockStorage.setItem(CROSS_TAB_RELOAD_LOCK_KEY, JSON.stringify(lease));
      if (!force) {
        const confirmed = parseStoredLease(lockStorage.getItem(CROSS_TAB_RELOAD_LOCK_KEY));
        if (confirmed && isLeaseActive(confirmed, now) && (confirmed.owner !== lease.owner || confirmed.nonce !== lease.nonce)) {
          return null;
        }
      }
    } catch {
      /* storage unavailable: in-tab + BroadcastChannel still suppress duplicate reloads */
    }
  }
  if (owner === currentTabOwnerId()) inTabReloadLease = lease;
  postChannelMessage(channel, { type: "reload-claimed", owner: lease.owner, at: lease.at, expiresAt: lease.expiresAt });
  return lease;
}

function releaseReloadLease(
  lease: ReloadLease,
  lockStorage: LockStorage | null | undefined,
  channel: ChannelSender | null | undefined,
): void {
  if (inTabReloadLease?.nonce === lease.nonce) inTabReloadLease = null;
  clearStoredLease(lockStorage, lease.owner);
  postChannelMessage(channel, { type: "reload-released", owner: lease.owner });
}

/** Clear any active cross-tab reload lock after a confirmed hub response shows sign-in has recovered. */
export function clearEdgeAuthReloadLock(options?: Pick<ReloadForSignInOptions, "lockStorage" | "channel" | "ownerId">): void {
  ensureBroadcastChannel(options?.channel);
  const lockStorage = options && "lockStorage" in options ? options.lockStorage : safeLocalStorage();
  const hadLocal = inTabReloadLease !== null || peerReloadLease !== null;
  let hadStored = false;
  if (lockStorage) {
    try {
      hadStored = Boolean(lockStorage.getItem(CROSS_TAB_RELOAD_LOCK_KEY));
    } catch {
      hadStored = false;
    }
  }
  inTabReloadLease = null;
  peerReloadLease = null;
  if (hadStored) clearStoredLease(lockStorage);
  if (hadLocal || hadStored) {
    postChannelMessage(options?.channel, { type: "recovered", owner: options?.ownerId ?? currentTabOwnerId() });
  }
  notifyEdgeAuthRecovered();
}

/** Test isolation: clear in-memory probe/reload lock state and close any lazily opened BroadcastChannel. */
export function resetEdgeAuthForTests(lockStorage: LockStorage | null | undefined = safeLocalStorage()): void {
  activeProbe = null;
  inTabReloadLease = null;
  peerReloadLease = null;
  tabOwnerId = "";
  leaseSeq = 0;
  if (sharedChannel) {
    try { sharedChannel.close(); } catch { /* ignore */ }
  }
  sharedChannel = undefined;
  clearStoredLease(lockStorage);
}

/** The Hub's own credential refusal, marked so an upstream proxy's identical status can be told apart. */
export function hubAuthRejected(r: Pick<Response, "status" | "headers">): boolean {
  return r.status === 401 && (r.headers?.get(HUB_AUTH_HEADER) ?? "").trim().toLowerCase() === HUB_AUTH_REJECTED;
}

/** The request id the Hub's logger puts on every response, including a manager's relayed error. */
export function hubRequestId(r: Pick<Response, "headers">): string | undefined {
  return r.headers?.get(REQUEST_ID_HEADER)?.trim() || undefined;
}

/** The media type without parameters (charset, boundary), lower-cased for diagnostics. */
export function responseContentType(headers: Headers | undefined): string {
  return contentTypeEssence(headers?.get("Content-Type"));
}

function jsonContentType(headers: Headers | undefined): boolean {
  const ct = responseContentType(headers);
  return ct === "application/json" || ct.endsWith("+json");
}

/** Statuses a front sign-in layer commonly uses; the API also checks the parsed body. */
export function edgeAuthStatus(status: number): boolean {
  return EDGE_AUTH_STATUSES.has(status);
}

/** True for what an intercepting layer answers with instead of the hub: a (manual-mode) redirect, a followed redirect,
 *  status 0, an HTML page where the hub only speaks JSON, an explicit challenge, or a non-JSON auth refusal
 *  at a status a sign-in layer uses. A Hub-marked 401, or an auth-status response carrying the Hub's request id (which
 *  covers non-JSON errors relayed by the Hub itself), is never the edge. */
export function intercepted(r: Pick<Response, "type" | "redirected" | "status" | "headers">, jsonBody = false): boolean {
  if (hubAuthRejected(r)) return false;
  if (r.type === "opaqueredirect" || r.redirected || r.status === 0 || (r.status >= 300 && r.status < 400)) return true;
  if (r.status === 200) return responseContentType(r.headers) === "text/html";
  if (!edgeAuthStatus(r.status) || hubRequestId(r)) return false;
  // An edge can return the same JSON error shape as a legacy Hub, but only the edge challenges the browser.
  if (r.status === 401 && r.headers?.get("WWW-Authenticate")?.trim()) return true;
  if (r.status === 407 && r.headers?.get("Proxy-Authenticate")?.trim()) return true;
  return !jsonBody && !jsonContentType(r.headers);
}

function notifyEdgeAuthExpired(): void {
  if (typeof window !== "undefined" && typeof window.dispatchEvent === "function" && typeof CustomEvent === "function") {
    window.dispatchEvent(new CustomEvent("persona:edge-auth-expired", { cancelable: true }));
  }
}

function notifyEdgeAuthRecovered(): void {
  if (typeof window !== "undefined" && typeof window.dispatchEvent === "function" && typeof CustomEvent === "function") {
    window.dispatchEvent(new CustomEvent("persona:edge-auth-recovered"));
  }
}

/** Reloads the page once (within the guard window and cross-tab single-flight lease) so the layer in front can
 *  redirect to its sign-in without concurrent tabs flooding external OIDC/WebAuthn challenges.
 *  Unsaved drafts and in-flight payloads get a synchronous flush first. If anything is still held here, the reload is
 *  deferred and the persistent sign-in notice takes over; `force` is only for that notice's explicit action after its
 *  asynchronous writes have finished. */
export function reloadForSignIn(
  now = Date.now(),
  storage?: Pick<Storage, "getItem" | "setItem">,
  reload: () => void = () => location.reload(),
  force = false,
  options?: ReloadForSignInOptions,
): boolean {
  if (!force && !preserveForSignInReload()) return false;
  const guardStorage = storage ?? safeStorage();
  const lockStorage = options && "lockStorage" in options
    ? options.lockStorage
    : (storage === undefined ? safeLocalStorage() : storage);
  const owner = options?.ownerId ?? currentTabOwnerId();
  const channel = options?.channel;
  if (!force) {
    let last = 0;
    try { last = Number(guardStorage?.getItem(KEY) ?? 0); } catch { /* unreadable guard: try the reload */ }
    if (last && now - last < RELOAD_GUARD_MS) {
      notifyEdgeAuthExpired();
      return false;
    }
  }
  const lease = tryAcquireReloadLease(now, lockStorage, force, owner, channel);
  if (!lease) {
    if (!force) notifyEdgeAuthExpired();
    return false;
  }
  try {
    guardStorage?.setItem(KEY, String(now));
  } catch {
    // The guard prevents loops, but an explicit owner action must still reload when sessionStorage is unavailable.
    if (!force) {
      releaseReloadLease(lease, lockStorage, channel);
      notifyEdgeAuthExpired();
      return false;
    }
  }
  // a provider import link not opened yet would be lost: the reloaded page opens it again (#5420)
  restoreImportLink();
  try {
    reload();
  } catch (err) {
    // Synchronous reload failure must never leave the single-flight lock held until lease timeout.
    releaseReloadLease(lease, lockStorage, channel);
    throw err;
  }
  return true;
}

function safeStorage(): Storage | undefined {
  try {
    return typeof sessionStorage === "undefined" ? undefined : sessionStorage;
  } catch {
    return undefined;
  }
}

async function readProbeError(r: Response): Promise<string> {
  try {
    const ct = (r.headers?.get("Content-Type") ?? "").toLowerCase();
    if (ct.includes("application/json")) {
      const body = (await r.json()) as { error?: unknown; message?: unknown };
      const msg = typeof body?.error === "string" ? body.error : typeof body?.message === "string" ? body.message : "";
      if (msg.trim()) return msg.trim();
    }
  } catch {
    /* fall through to HTTP status */
  }
  return r.statusText ? `HTTP ${r.status} ${r.statusText}` : `HTTP ${r.status}`;
}

interface ProbeOutcome {
  reloaded: boolean;
  abandoned: boolean;
}

let activeProbe: { promise: Promise<ProbeOutcome>; signal?: AbortSignal; isCurrent?: () => boolean } | null = null;

function awaitWithSignal(promise: Promise<ProbeOutcome>, signal: AbortSignal | undefined, stale: () => boolean): Promise<ProbeOutcome> {
  if (!signal) return promise.then((value) => (stale() ? { reloaded: false, abandoned: false } : value));
  if (signal.aborted) return Promise.resolve({ reloaded: false, abandoned: false });
  return new Promise<ProbeOutcome>((resolve) => {
    const onAbort = () => resolve({ reloaded: false, abandoned: false });
    signal.addEventListener("abort", onAbort, { once: true });
    promise.then(
      (value) => {
        signal.removeEventListener("abort", onAbort);
        resolve(stale() ? { reloaded: false, abandoned: false } : value);
      },
      () => {
        signal.removeEventListener("abort", onAbort);
        resolve({ reloaded: false, abandoned: false });
      },
    );
  });
}

/** After the live socket failed: one request to the hub that follows no redirect. Concurrent non-stale calls coalesce
 *  onto the active in-tab single-flight promise so only one probe and at most one reload proceed at a time. An
 *  interception reloads the page; a network failure changes nothing. When the hub itself answered (anything below 500:
 *  a proxy's 502/503/504 for a hub that is down is not the hub), it refused the socket rather than being out of reach,
 *  and `answered` runs (store.ts asks whether this browser's credential still works); its promise is awaited. When a
 *  5xx response carries an error detail, `onServerError` surfaces it so the connection pill shows why the upgrade
 *  failed. Passing `signal` or `isCurrent` fences stale probes (on WS hello, disconnect, or credential switch) so late
 *  responses never trigger `reloadForSignIn`, `answered`, or `onServerError`, and never block a subsequent disconnect
 *  episode from probing. */
export async function probeEdge(
  fetcher: typeof fetch = fetch,
  answered?: () => Promise<unknown>,
  onServerError?: (reason: string) => void,
  signal?: AbortSignal,
  isCurrent?: () => boolean,
): Promise<boolean> {
  ensureBroadcastChannel();
  const stale = () => Boolean(signal?.aborted) || isCurrent?.() === false;
  if (stale()) return false;
  while (activeProbe && !activeProbe.signal?.aborted && activeProbe.isCurrent?.() !== false) {
    const outcome = await awaitWithSignal(activeProbe.promise, signal, stale);
    if (stale()) return false;
    if (!outcome.abandoned) return outcome.reloaded;
  }
  let settled = false;
  const entry: { promise: Promise<ProbeOutcome>; signal?: AbortSignal; isCurrent?: () => boolean } = {
    promise: Promise.resolve({ reloaded: false, abandoned: false }),
    signal,
    isCurrent,
  };
  entry.promise = (async (): Promise<ProbeOutcome> => {
    try {
      const r = await fetcher(`${BASE}/api/v1/health`, { redirect: "manual", cache: "no-store", ...(signal ? { signal } : {}) });
      if (stale()) return { reloaded: false, abandoned: true };
      if (intercepted(r)) return { reloaded: reloadForSignIn(), abandoned: false };
      if (r.status < 500) {
        clearEdgeAuthReloadLock();
        noteSignInRecovered();
        await answered?.();
      } else {
        const reason = await readProbeError(r);
        if (!stale()) onServerError?.(reason);
      }
      return { reloaded: false, abandoned: false };
    } catch {
      return { reloaded: false, abandoned: stale() };
    } finally {
      settled = true;
      if (activeProbe === entry) activeProbe = null;
    }
  })();
  if (!settled) activeProbe = entry;
  const outcome = await entry.promise;
  return outcome.reloaded;
}
