// Off-main-thread envelope scrubbing and gzip compression for Sentry telemetry (lib/sentry/sentry-start.ts).
// Uses a lazy dedicated Worker (scrub.worker.ts) while the page is visible and online; falls back synchronously to the
// main thread when Worker is unavailable, when the worker errors/times out, when stopped, or when the page is
// hidden/unloading (pagehide / beforeunload / visibilitychange) — draining all in-flight envelopes so zero events are lost.

import { scrubEnvelope, type Scrubbers } from "./scrub";
import type { ScrubWorkerReply, ScrubWorkerRequest } from "./scrub.worker";

/** A body bigger than this goes gzipped (Content-Encoding: gzip, which the server takes). */
export const GZIP_FROM = 16_384;
/** The items whose payload the transport scrubs itself (scrub.ts scrubEnvelope): replay recordings and profiles. */
export const SCRUBBED_ITEMS = /"type":"(?:replay_recording|profile_chunk|profile)"/;

const MAX_SENT_PAGES = 256;
const DEFAULT_REQUEST_TIMEOUT_MS = 10_000;
const MAX_CONSECUTIVE_ERRORS = 2;

export interface PreparedEnvelope {
  body: BodyInit;
  size: number;
  gzip: boolean;
}

const ENCODER = new TextEncoder();
const DECODER = new TextDecoder();

type Pending = {
  req: Omit<ScrubWorkerRequest, "id" | "pages">;
  scrubbers: Scrubbers;
  retries: number;
  timer: ReturnType<typeof setTimeout> | null;
  resolve: (result: PreparedEnvelope | null) => void;
};

let worker: Worker | null = null;
let workerFailed = false;
let workerErrors = 0;
let stopped = false;
let unloading = false;
let unloadListening = false;
let requestTimeoutMs = DEFAULT_REQUEST_TIMEOUT_MS;
let nextId = 1;
const pending = new Map<number, Pending>();
const sentPages = new Map<string, string>();

function rememberSentPage(url: string, page: string): void {
  if (!sentPages.has(url) && sentPages.size >= MAX_SENT_PAGES) {
    const oldest = sentPages.keys().next().value;
    if (oldest !== undefined) sentPages.delete(oldest);
  }
  sentPages.set(url, page);
}

function clearPendingTimer(item: Pending): void {
  if (item.timer !== null) {
    clearTimeout(item.timer);
    item.timer = null;
  }
}

function fallbackItem(item: Pending): void {
  clearPendingTimer(item);
  void prepareEnvelopeSync(item.req.body, item.scrubbers, item.req.gzipFrom)
    .then(item.resolve, () => item.resolve(null));
}

function drainPendingToMainThread(): void {
  if (pending.size === 0) return;
  const queued = [...pending.values()];
  pending.clear();
  for (const item of queued) fallbackItem(item);
}

function terminateWorker(w: Worker | null): void {
  if (!w) return;
  w.onmessage = null;
  w.onerror = null;
  w.onmessageerror = null;
  w.terminate();
}

const onUnload = () => {
  unloading = true;
  drainPendingToMainThread();
};

const onPageShow = () => {
  unloading = false;
};

const onVisibilityChange = () => {
  if (typeof document === "undefined") return;
  if (document.visibilityState === "hidden") {
    drainPendingToMainThread();
  } else if (document.visibilityState === "visible") {
    unloading = false;
  }
};

function attachUnloadListeners(): void {
  if (unloadListening || typeof window === "undefined") return;
  unloadListening = true;
  window.addEventListener("pagehide", onUnload);
  window.addEventListener("beforeunload", onUnload);
  window.addEventListener("pageshow", onPageShow);
  if (typeof document !== "undefined") {
    document.addEventListener("visibilitychange", onVisibilityChange);
  }
}

function detachUnloadListeners(): void {
  if (!unloadListening || typeof window === "undefined") return;
  unloadListening = false;
  window.removeEventListener("pagehide", onUnload);
  window.removeEventListener("beforeunload", onUnload);
  window.removeEventListener("pageshow", onPageShow);
  if (typeof document !== "undefined") {
    document.removeEventListener("visibilitychange", onVisibilityChange);
  }
}

/** Main-thread preparation path: scrubs and optionally gzips an envelope directly. */
export async function prepareEnvelopeSync(
  body: string | Uint8Array,
  s: Scrubbers,
  gzipFrom = GZIP_FROM,
): Promise<PreparedEnvelope | null> {
  let bytes: Uint8Array;
  if (typeof body === "string") {
    const text = SCRUBBED_ITEMS.test(body) ? scrubEnvelope(body, s) : body;
    if (text === null) return null;
    bytes = ENCODER.encode(text);
  } else {
    // a binary envelope is one with a compressed recording, which cannot be scrubbed: never sent
    if (SCRUBBED_ITEMS.test(DECODER.decode(body))) return null;
    bytes = body;
  }
  if (bytes.length > gzipFrom && typeof CompressionStream === "function" && typeof ReadableStream === "function") {
    try {
      const gz = await new Response(
        new ReadableStream<BufferSource>({
          start(c) {
            c.enqueue(bytes as BufferSource);
            c.close();
          },
        }).pipeThrough(new CompressionStream("gzip")),
      ).arrayBuffer();
      return { body: gz, size: gz.byteLength, gzip: true };
    } catch {
      // Compression failed: send uncompressed bytes rather than dropping the envelope.
    }
  }
  return { body: bytes as BodyInit, size: bytes.length, gzip: false };
}

function shouldUseMainThread(): boolean {
  if (stopped || workerFailed || unloading || typeof Worker === "undefined") return true;
  if (typeof document !== "undefined" && document.visibilityState === "hidden") return true;
  return false;
}

function failWorker(target?: Worker): void {
  if (target && worker !== target) return;
  workerFailed = true;
  const dead = worker;
  worker = null;
  terminateWorker(dead);
  detachUnloadListeners();
  sentPages.clear();
  drainPendingToMainThread();
}

function recordWorkerError(source: Worker): void {
  if (worker !== source) return;
  workerErrors++;
  if (workerErrors >= MAX_CONSECUTIVE_ERRORS) failWorker(source);
}

function armTimeout(source: Worker, id: number, item: Pending): void {
  clearPendingTimer(item);
  item.timer = setTimeout(() => {
    const current = pending.get(id);
    if (current !== item) return;
    pending.delete(id);
    fallbackItem(item);
    recordWorkerError(source);
  }, requestTimeoutMs);
}

function sendToWorker(source: Worker, id: number, item: Pending, pages: Record<string, string>): void {
  if (worker !== source || pending.get(id) !== item) return;
  try {
    armTimeout(source, id, item);
    const message: ScrubWorkerRequest = { ...item.req, id, pages };
    source.postMessage(message);
  } catch {
    failWorker(source);
  }
}

function receive(source: Worker, reply: ScrubWorkerReply): void {
  if (worker !== source) return;
  const item = pending.get(reply.id);
  if (!item) return;
  if (reply.kind === "need-pages") {
    if (item.retries >= 2) {
      pending.delete(reply.id);
      fallbackItem(item);
      return;
    }
    item.retries++;
    const resolved: Record<string, string> = {};
    try {
      for (const url of reply.urls) {
        const page = item.scrubbers.page(url);
        rememberSentPage(url, page);
        resolved[url] = page;
      }
    } catch {
      if (pending.get(reply.id) === item) {
        pending.delete(reply.id);
        fallbackItem(item);
      }
      return;
    }
    sendToWorker(source, reply.id, item, resolved);
    return;
  }
  if (reply.kind === "error") {
    pending.delete(reply.id);
    fallbackItem(item);
    recordWorkerError(source);
    return;
  }
  workerErrors = 0;
  clearPendingTimer(item);
  pending.delete(reply.id);
  if (reply.body === null) {
    item.resolve(null);
    return;
  }
  item.resolve({ body: reply.body, size: reply.body.byteLength, gzip: reply.gzip });
}

function spawnWorker(): Worker | null {
  if (shouldUseMainThread()) return null;
  if (worker) return worker;
  attachUnloadListeners();
  try {
    const created = new Worker(new URL("./scrub.worker.ts", import.meta.url), { type: "module", name: "persona-sentry-scrub" });
    worker = created;
    created.onmessage = (event: MessageEvent<ScrubWorkerReply>) => receive(created, event.data);
    created.onerror = (event) => {
      event.preventDefault?.();
      failWorker(created);
    };
    created.onmessageerror = () => failWorker(created);
    return created;
  } catch {
    workerFailed = true;
    worker = null;
    detachUnloadListeners();
    return null;
  }
}

/** Enables worker offloading when Sentry starts (re-enables after a previous stopScrubWorker). */
export function startScrubWorker(): void {
  stopped = false;
  unloading = false;
  if (!workerFailed) attachUnloadListeners();
}

/** Prepares an envelope for transport: scrubs recordings/profiles and gzips large payloads in a Worker when active,
 *  or on the main thread for tiny non-scrubbed payloads, hidden/unloading/stopped pages, or unsupported environments. */
export async function prepareEnvelope(
  body: string | Uint8Array,
  s: Scrubbers,
  gzipFrom = GZIP_FROM,
): Promise<PreparedEnvelope | null> {
  if (typeof body !== "string") return prepareEnvelopeSync(body, s, gzipFrom);
  const needsScrub = SCRUBBED_ITEMS.test(body);
  // Small, non-scrubbed envelopes (e.g. error/span batches <= gzipFrom) have nothing to scrub or compress.
  if (!needsScrub && body.length <= gzipFrom) return prepareEnvelopeSync(body, s, gzipFrom);
  const activeWorker = spawnWorker();
  if (!activeWorker) return prepareEnvelopeSync(body, s, gzipFrom);

  const pages: Record<string, string> = {};
  if (needsScrub && typeof location !== "undefined" && location.href) {
    const href = location.href;
    if (!sentPages.has(href)) {
      try {
        const page = s.page(href);
        rememberSentPage(href, page);
        pages[href] = page;
      } catch {
        return prepareEnvelopeSync(body, s, gzipFrom);
      }
    }
  }
  if (worker !== activeWorker || shouldUseMainThread()) return prepareEnvelopeSync(body, s, gzipFrom);
  const id = nextId++;
  return new Promise<PreparedEnvelope | null>((resolve) => {
    const item: Pending = {
      req: { body, origin: s.origin, base: s.base, gzipFrom, needsScrub },
      scrubbers: s,
      retries: 0,
      timer: null,
      resolve,
    };
    pending.set(id, item);
    sendToWorker(activeWorker, id, item, pages);
  });
}

/** Terminates the scrub worker, detaches unload listeners, drains any in-flight envelopes via main-thread fallback
 *  so zero final flushed envelopes are lost, and prevents spawning a zombie worker during Sentry close(). */
export function stopScrubWorker(): void {
  stopped = true;
  const active = worker;
  worker = null;
  terminateWorker(active);
  detachUnloadListeners();
  sentPages.clear();
  drainPendingToMainThread();
}

/** Tests: override per-request worker timeout (ms). */
export function setScrubWorkerTimeoutForTests(ms: number): void {
  requestTimeoutMs = ms;
}

/** Tests: reset worker state, failure flag, stopped flag, and unload flag. */
export function resetScrubWorkerForTests(): void {
  const active = worker;
  worker = null;
  terminateWorker(active);
  detachUnloadListeners();
  sentPages.clear();
  for (const item of pending.values()) clearPendingTimer(item);
  pending.clear();
  stopped = false;
  workerFailed = false;
  workerErrors = 0;
  unloading = false;
  requestTimeoutMs = DEFAULT_REQUEST_TIMEOUT_MS;
  nextId = 1;
}
