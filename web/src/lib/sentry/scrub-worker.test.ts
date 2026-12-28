// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createPrng } from "../../test/mbt-engine";
import { pathPattern, scrubText } from "../error-reports";
import type { Scrubbers } from "./scrub";
import type { ScrubWorkerReply, ScrubWorkerRequest } from "./scrub.worker";
import { GZIP_FROM, prepareEnvelope, prepareEnvelopeSync, resetScrubWorkerForTests, setScrubWorkerTimeoutForTests, startScrubWorker, stopScrubWorker } from "./scrub-worker";

const scrubbers: Scrubbers = {
  pathPattern,
  scrubText,
  page: (url) => (url.includes("/sessions/") ? "session.chat" : "assistant"),
  control: () => "",
  origin: "https://hub.example.com",
  base: "",
};

const bigBody = () => JSON.stringify({ dsn: "https://hub.example.com/1" }) + "\n"
  + JSON.stringify({ type: "event" }) + "\n"
  + JSON.stringify({ message: "x".repeat(GZIP_FROM + 1024) });

const recordingEnvelope = (url = "https://hub.example.com/sessions/abc123") => {
  const payload = JSON.stringify({ segment_id: 0 }) + "\n" + JSON.stringify([{ type: 4, data: { href: url, width: 800, height: 600 } }]);
  const len = new TextEncoder().encode(payload).length;
  return `{"event_id":"e1"}\n{"type":"replay_event"}\n{"replay_id":"r1"}\n{"type":"replay_recording","length":${len}}\n${payload}\n`;
};

class FakeWorker {
  static instances: FakeWorker[] = [];
  static handler: ((w: FakeWorker, req: ScrubWorkerRequest) => void) | null = null;
  static throwOnConstruct = false;

  onmessage: ((ev: MessageEvent<ScrubWorkerReply>) => void) | null = null;
  onerror: ((ev: Event) => void) | null = null;
  onmessageerror: (() => void) | null = null;
  posted: ScrubWorkerRequest[] = [];
  terminated = false;

  constructor() {
    if (FakeWorker.throwOnConstruct) throw new Error("worker blocked");
    FakeWorker.instances.push(this);
  }

  postMessage(msg: ScrubWorkerRequest) {
    this.posted.push(msg);
    FakeWorker.handler?.(this, msg);
  }

  reply(msg: ScrubWorkerReply) {
    this.onmessage?.({ data: msg } as MessageEvent<ScrubWorkerReply>);
  }

  crash() {
    this.onerror?.(new Event("error"));
  }

  terminate() {
    this.terminated = true;
  }
}

const origWorker = globalThis.Worker;
const origVisibility = Object.getOwnPropertyDescriptor(document, "visibilityState");

beforeEach(() => {
  FakeWorker.instances = [];
  FakeWorker.handler = null;
  FakeWorker.throwOnConstruct = false;
  resetScrubWorkerForTests();
  Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "visible" });
});

afterEach(() => {
  resetScrubWorkerForTests();
  if (origWorker === undefined) delete (globalThis as { Worker?: typeof Worker }).Worker;
  else globalThis.Worker = origWorker;
  if (origVisibility) Object.defineProperty(document, "visibilityState", origVisibility);
  else delete (document as { visibilityState?: DocumentVisibilityState }).visibilityState;
  vi.restoreAllMocks();
});

describe("sentry scrub-worker", () => {
  it("offloads scrubbed recording envelopes to Worker and resolves need-pages requests", async () => {
    (globalThis as { Worker: unknown }).Worker = FakeWorker;
    const seenUrls: string[] = [];
    const s: Scrubbers = {
      ...scrubbers,
      page: (url) => { seenUrls.push(url); return "session.chat"; },
    };
    let step = 0;
    FakeWorker.handler = (w, req) => {
      if (step === 0) {
        step = 1;
        w.reply({ kind: "need-pages", id: req.id, urls: ["https://hub.example.com/sessions/abc123"] });
      } else {
        expect(req.pages["https://hub.example.com/sessions/abc123"]).toBe("session.chat");
        const buf = new TextEncoder().encode("scrubbed-ok").buffer;
        w.reply({ kind: "done", id: req.id, body: buf, gzip: true });
      }
    };

    const res = await prepareEnvelope(recordingEnvelope(), s);
    expect(FakeWorker.instances).toHaveLength(1);
    expect(seenUrls).toContain("https://hub.example.com/sessions/abc123");
    expect(res?.size).toBe(11);
    expect(res?.gzip).toBe(true);
    expect((res?.body as ArrayBuffer).byteLength).toBe(11);

    stopScrubWorker();
    expect(FakeWorker.instances[0].terminated).toBe(true);
  });

  it("bypasses Worker for small non-scrubbed envelopes and binary envelopes", async () => {
    (globalThis as { Worker: unknown }).Worker = FakeWorker;
    const small = JSON.stringify({}) + "\n" + JSON.stringify({ type: "event" }) + "\n" + JSON.stringify({ ok: true });
    const res = await prepareEnvelope(small, scrubbers);
    expect(FakeWorker.instances).toHaveLength(0);
    expect(res?.gzip).toBe(false);
    expect(res?.size).toBe(new TextEncoder().encode(small).length);

    // Binary envelope containing replay_recording is dropped (null) without spawning worker
    const binaryRecording = new TextEncoder().encode(recordingEnvelope());
    expect(await prepareEnvelope(binaryRecording, scrubbers)).toBeNull();
    expect(FakeWorker.instances).toHaveLength(0);
  });

  it("falls back to main thread when Worker is unavailable or errors mid-flight", async () => {
    delete (globalThis as { Worker?: typeof Worker }).Worker;
    const noWorkerRes = await prepareEnvelope(recordingEnvelope(), scrubbers);
    expect(noWorkerRes).not.toBeNull();
    expect(noWorkerRes!.size).toBeGreaterThan(0);

    // Mid-flight worker error falls back cleanly without dropping the envelope
    resetScrubWorkerForTests();
    (globalThis as { Worker: unknown }).Worker = FakeWorker;
    FakeWorker.handler = (w) => { queueMicrotask(() => w.crash()); };
    const crashedRes = await prepareEnvelope(recordingEnvelope(), scrubbers);
    expect(FakeWorker.instances).toHaveLength(1);
    expect(FakeWorker.instances[0].terminated).toBe(true);
    expect(crashedRes).not.toBeNull();
    expect(crashedRes!.size).toBeGreaterThan(0);
  });

  it("falls back synchronously when document is hidden or pagehide/beforeunload fires so zero events are lost", async () => {
    (globalThis as { Worker: unknown }).Worker = FakeWorker;
    Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "hidden" });
    const hiddenRes = await prepareEnvelope(bigBody(), scrubbers);
    expect(FakeWorker.instances).toHaveLength(0);
    expect(hiddenRes).not.toBeNull();

    // Visible again, then pagehide triggers unloading guard
    Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "visible" });
    // First spawn worker while visible
    FakeWorker.handler = (w, req) => {
      w.reply({ kind: "done", id: req.id, body: new TextEncoder().encode("ok").buffer, gzip: false });
    };
    await prepareEnvelope(recordingEnvelope(), scrubbers);
    expect(FakeWorker.instances).toHaveLength(1);

    // Fire pagehide: subsequent prepareEnvelope must stay on main thread (not posted to worker)
    window.dispatchEvent(new Event("pagehide"));
    const postedBefore = FakeWorker.instances[0].posted.length;
    const unloadRes = await prepareEnvelope(recordingEnvelope(), scrubbers);
    expect(FakeWorker.instances[0].posted.length).toBe(postedBefore);
    expect(unloadRes).not.toBeNull();

    // pageshow restores Worker usage
    window.dispatchEvent(new Event("pageshow"));
    await prepareEnvelope(recordingEnvelope(), scrubbers);
    expect(FakeWorker.instances[0].posted.length).toBe(postedBefore + 1);

    // Direct prepareEnvelopeSync matches expectations
    const syncRes = await prepareEnvelopeSync(recordingEnvelope(), scrubbers);
    expect(syncRes).not.toBeNull();
  });

  it("drains in-flight envelopes via main thread on stopScrubWorker and prevents zombie worker spawns until startScrubWorker", async () => {
    (globalThis as { Worker: unknown }).Worker = FakeWorker;
    // Worker never replies (simulating in-flight flush when stop() runs)
    FakeWorker.handler = () => {};
    const inflight = prepareEnvelope(recordingEnvelope(), scrubbers);
    expect(FakeWorker.instances).toHaveLength(1);

    stopScrubWorker();
    expect(FakeWorker.instances[0].terminated).toBe(true);
    // In-flight envelope must be rescued by main-thread fallback, never dropped (null)
    const drained = await inflight;
    expect(drained).not.toBeNull();
    expect(drained!.size).toBeGreaterThan(0);

    // Subsequent close(2_000) flush must stay on main thread and NEVER spawn a zombie Worker
    const afterStop = await prepareEnvelope(recordingEnvelope(), scrubbers);
    expect(FakeWorker.instances).toHaveLength(1);
    expect(afterStop).not.toBeNull();

    // Re-starting Sentry re-enables Worker offloading
    startScrubWorker();
    FakeWorker.handler = (w, req) => {
      w.reply({ kind: "done", id: req.id, body: new TextEncoder().encode("restarted").buffer, gzip: false });
    };
    const restarted = await prepareEnvelope(recordingEnvelope(), scrubbers);
    expect(FakeWorker.instances).toHaveLength(2);
    expect(restarted?.size).toBe(9);
  });

  it("drains in-flight pending envelopes synchronously on pagehide and visibilitychange=hidden", async () => {
    (globalThis as { Worker: unknown }).Worker = FakeWorker;
    FakeWorker.handler = () => {};

    const p1 = prepareEnvelope(recordingEnvelope(), scrubbers);
    window.dispatchEvent(new Event("pagehide"));
    const r1 = await p1;
    expect(r1).not.toBeNull();
    expect(r1!.size).toBeGreaterThan(0);

    window.dispatchEvent(new Event("pageshow"));
    const p2 = prepareEnvelope(recordingEnvelope(), scrubbers);
    Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "hidden" });
    document.dispatchEvent(new Event("visibilitychange"));
    const r2 = await p2;
    expect(r2).not.toBeNull();
    expect(r2!.size).toBeGreaterThan(0);
  });

  it("falls back on worker error replies and per-request timeout, disabling worker after repeated errors", async () => {
    (globalThis as { Worker: unknown }).Worker = FakeWorker;
    FakeWorker.handler = (w, req) => {
      queueMicrotask(() => w.reply({ kind: "error", id: req.id }));
    };
    const e1 = await prepareEnvelope(recordingEnvelope(), scrubbers);
    expect(e1).not.toBeNull();
    expect(FakeWorker.instances[0].terminated).toBe(false);

    // Second consecutive error trips failWorker() and permanently falls back
    const e2 = await prepareEnvelope(recordingEnvelope(), scrubbers);
    expect(e2).not.toBeNull();
    expect(FakeWorker.instances[0].terminated).toBe(true);

    // Timeout fallback test
    resetScrubWorkerForTests();
    (globalThis as { Worker: unknown }).Worker = FakeWorker;
    setScrubWorkerTimeoutForTests(25);
    FakeWorker.handler = () => {};
    const timedOut = await prepareEnvelope(recordingEnvelope(), scrubbers);
    expect(timedOut).not.toBeNull();
    expect(timedOut!.size).toBeGreaterThan(0);
  });

  it("clears unloading state on startScrubWorker when page is visible after pagehide + stopScrubWorker", async () => {
    (globalThis as { Worker: unknown }).Worker = FakeWorker;
    FakeWorker.handler = (w, req) => {
      w.reply({ kind: "done", id: req.id, body: new TextEncoder().encode("ok").buffer, gzip: false });
    };
    await prepareEnvelope(recordingEnvelope(), scrubbers);
    expect(FakeWorker.instances).toHaveLength(1);

    // pagehide sets unloading=true, then stopScrubWorker detaches pageshow listener.
    window.dispatchEvent(new Event("pagehide"));
    stopScrubWorker();
    window.dispatchEvent(new Event("pageshow")); // missed because listener was detached

    // Restarting on a visible page must not stay permanently stuck in unloading=true.
    startScrubWorker();
    const res = await prepareEnvelope(recordingEnvelope(), scrubbers);
    expect(FakeWorker.instances).toHaveLength(2);
    expect(res?.size).toBe(2);
  });

  it("recovers worker offloading when startScrubWorker runs while hidden or after a canceled beforeunload", async () => {
    (globalThis as { Worker: unknown }).Worker = FakeWorker;
    FakeWorker.handler = (w, req) => {
      w.reply({ kind: "done", id: req.id, body: new TextEncoder().encode("ok").buffer, gzip: false });
    };
    await prepareEnvelope(recordingEnvelope(), scrubbers);
    expect(FakeWorker.instances).toHaveLength(1);

    // pagehide -> stopScrubWorker -> hidden -> startScrubWorker while hidden -> visibilitychange back to visible
    window.dispatchEvent(new Event("pagehide"));
    stopScrubWorker();
    Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "hidden" });
    startScrubWorker();

    // While hidden, stays on main thread (does not spawn worker #2 yet)
    const hiddenRes = await prepareEnvelope(recordingEnvelope(), scrubbers);
    expect(hiddenRes).not.toBeNull();
    expect(FakeWorker.instances).toHaveLength(1);

    // Switching back to visible must allow spawning worker #2
    Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "visible" });
    document.dispatchEvent(new Event("visibilitychange"));
    const visibleRes = await prepareEnvelope(recordingEnvelope(), scrubbers);
    expect(FakeWorker.instances).toHaveLength(2);
    expect(visibleRes?.size).toBe(2);

    // Canceled beforeunload heals when visibilitychange fires on a visible page
    const postedBefore = FakeWorker.instances[1]!.posted.length;
    window.dispatchEvent(new Event("beforeunload"));
    await prepareEnvelope(recordingEnvelope(), scrubbers);
    expect(FakeWorker.instances[1]!.posted.length).toBe(postedBefore);
    document.dispatchEvent(new Event("visibilitychange"));
    await prepareEnvelope(recordingEnvelope(), scrubbers);
    expect(FakeWorker.instances[1]!.posted.length).toBe(postedBefore + 1);
  });

  it("preserves FSM invariants across deterministic bounded seeded interleavings", async () => {
    vi.useFakeTimers();
    try {
      const SEEDS = 64;
      const STEPS = 50;
      const TIMEOUT_MS = 20;
      const MAX_CONSECUTIVE_ERRORS = 2;

      for (let seed = 1; seed <= SEEDS; seed++) {
        resetScrubWorkerForTests();
        FakeWorker.instances = [];
        FakeWorker.throwOnConstruct = false;
        setScrubWorkerTimeoutForTests(TIMEOUT_MS);
        (globalThis as { Worker: unknown }).Worker = FakeWorker;

        const rng = createPrng(seed * 7919);
        let visible = true;
        const setVisibility = (v: boolean) => {
          visible = v;
          Object.defineProperty(document, "visibilityState", {
            configurable: true,
            get: () => (visible ? "visible" : "hidden"),
          });
        };
        setVisibility(true);

        let throwOnNextPost = false;
        let syncCrashAndThrowOnNextPost = false;
        let throwOnNextPage = false;

        type TrackedWorker = {
          worker: FakeWorker;
          savedOnMessage: FakeWorker["onmessage"];
          savedOnError: FakeWorker["onerror"];
          savedOnMessageError: FakeWorker["onmessageerror"];
          receivedIds: number[];
        };
        const trackedWorkers: TrackedWorker[] = [];

        // Independent shadow FSM model (never copies state from SUT properties like activeWorker.terminated).
        let activeWorker: FakeWorker | null = null;
        let modelStopped = false;
        let modelUnloading = false;
        let modelUnloadListening = false;
        let modelFailed = false;
        let modelErrors = 0;
        const modelPending = new Map<number, { worker: FakeWorker; retries: number; expiresAtMs: number }>();

        const modelFail = () => {
          modelFailed = true;
          modelUnloadListening = false;
          activeWorker = null;
          modelPending.clear();
        };

        const modelRecordError = (source: FakeWorker) => {
          if (activeWorker !== source) return;
          modelErrors++;
          if (modelErrors >= MAX_CONSECUTIVE_ERRORS) modelFail();
        };

        // Track every in-flight promise and verify zero hangs and valid outcomes.
        type TrackedPromise = {
          promise: Promise<Awaited<ReturnType<typeof prepareEnvelope>>>;
          expectNull: boolean;
          settled: boolean;
          result?: Awaited<ReturnType<typeof prepareEnvelope>>;
        };
        const allPromises: TrackedPromise[] = [];

        const dynamicScrubbers: Scrubbers = {
          ...scrubbers,
          page: (url) => {
            if (throwOnNextPage) {
              throwOnNextPage = false;
              throw new Error("page lookup boom");
            }
            return url.includes("session") ? "session.chat" : "home";
          },
        };

        FakeWorker.handler = (w, req) => {
          let tw = trackedWorkers.find((t) => t.worker === w);
          if (!tw) {
            tw = {
              worker: w,
              savedOnMessage: w.onmessage,
              savedOnError: w.onerror,
              savedOnMessageError: w.onmessageerror,
              receivedIds: [],
            };
            trackedWorkers.push(tw);
            activeWorker = w;
          }
          tw.receivedIds.push(req.id);
          const existing = modelPending.get(req.id);
          if (existing) {
            existing.expiresAtMs = Date.now() + TIMEOUT_MS;
          } else {
            modelPending.set(req.id, {
              worker: w,
              retries: 0,
              expiresAtMs: Date.now() + TIMEOUT_MS,
            });
          }
          if (syncCrashAndThrowOnNextPost) {
            syncCrashAndThrowOnNextPost = false;
            w.crash();
            modelFail();
            throw new Error("postMessage boom after sync crash");
          }
          if (throwOnNextPost) {
            throwOnNextPost = false;
            modelFail();
            throw new Error("postMessage boom");
          }
        };

        const canUseWorker = () => !modelStopped && !modelFailed && !modelUnloading && visible;

        for (let step = 0; step < STEPS; step++) {
          const op = rng.int(13);
          const beforeInstances = FakeWorker.instances.length;

          if (op <= 3) {
            // Issue an overlapping prepareEnvelope call (recording, big text, tiny text, or binary recording)
            const kind = rng.int(5);
            let body: string | Uint8Array;
            let expectNull = false;
            if (kind === 0 || kind === 1) {
              body = recordingEnvelope(`https://hub.example.com/s/m-${seed}/s-${step}`);
            } else if (kind === 2) {
              body = bigBody();
            } else if (kind === 3) {
              body = '{"type":"event"}\n{"message":"small"}';
            } else {
              body = new TextEncoder().encode(recordingEnvelope());
              expectNull = true;
            }
            const couldUseBefore = canUseWorker();
            const hadActiveBefore = activeWorker !== null;
            const shouldAttemptWorker = typeof body === "string" && kind <= 2 && couldUseBefore;
            if (shouldAttemptWorker && rng.next() < 0.08) throwOnNextPost = true;
            else if (shouldAttemptWorker && rng.next() < 0.05) syncCrashAndThrowOnNextPost = true;
            if (shouldAttemptWorker && kind <= 1 && rng.next() < 0.1) throwOnNextPage = true;

            const promise = prepareEnvelope(body, dynamicScrubbers);
            throwOnNextPage = false;
            throwOnNextPost = false;
            syncCrashAndThrowOnNextPost = false;

            const tracked: TrackedPromise = {
              promise,
              expectNull,
              settled: false,
            };
            tracked.promise.then((res) => {
              tracked.settled = true;
              tracked.result = res;
            });
            allPromises.push(tracked);

            // Assert both positive worker spawning and negative non-spawning against the independent shadow model.
            if (shouldAttemptWorker && !hadActiveBefore) {
              expect(FakeWorker.instances.length).toBe(beforeInstances + 1);
              const newest = FakeWorker.instances[beforeInstances]!;
              if (!trackedWorkers.some((t) => t.worker === newest)) {
                trackedWorkers.push({
                  worker: newest,
                  savedOnMessage: newest.onmessage,
                  savedOnError: newest.onerror,
                  savedOnMessageError: newest.onmessageerror,
                  receivedIds: [],
                });
              }
              if (!modelFailed) {
                activeWorker = newest;
                modelUnloadListening = true;
              }
            } else {
              expect(FakeWorker.instances.length).toBe(beforeInstances);
            }
          } else if (op === 4 && activeWorker) {
            // Deliver a worker reply ("done", "need-pages", or "error") to a known id
            const live = activeWorker;
            const tw = trackedWorkers.find((t) => t.worker === live);
            if (tw && tw.receivedIds.length > 0) {
              const id = tw.receivedIds[rng.int(tw.receivedIds.length)]!;
              const pendingItem = modelPending.get(id);
              const isLivePending = pendingItem !== undefined && pendingItem.worker === live;
              const replyKind = rng.int(4);
              if (replyKind === 0 || replyKind === 1) {
                live.reply({ kind: "done", id, body: new TextEncoder().encode("scrubbed").buffer, gzip: false });
                if (isLivePending) {
                  modelPending.delete(id);
                  modelErrors = 0;
                }
              } else if (replyKind === 2) {
                const pageThrows = rng.next() < 0.2;
                if (pageThrows) throwOnNextPage = true;
                live.reply({ kind: "need-pages", id, urls: [`https://hub.example.com/s/m/u-${step}`] });
                throwOnNextPage = false;
                if (isLivePending) {
                  if (pendingItem.retries >= 2 || pageThrows) {
                    modelPending.delete(id);
                  } else {
                    pendingItem.retries++;
                    pendingItem.expiresAtMs = Date.now() + TIMEOUT_MS;
                  }
                }
              } else {
                live.reply({ kind: "error", id });
                if (isLivePending) {
                  modelPending.delete(id);
                  modelRecordError(live);
                }
              }
            }
          } else if (op === 5) {
            // Advance fake timers to exercise per-request timeouts; predict expiration independently.
            vi.advanceTimersByTime(TIMEOUT_MS + 1);
            const now = Date.now();
            for (const [id, item] of [...modelPending.entries()]) {
              if (item.expiresAtMs <= now) {
                modelPending.delete(id);
                modelRecordError(item.worker);
                if (modelFailed) break;
              }
            }
          } else if (op === 6 && activeWorker) {
            // Crash active worker via onerror or onmessageerror
            const victim = activeWorker;
            if (rng.next() < 0.5) victim.crash();
            else victim.onmessageerror?.();
            modelFail();
          } else if (op === 7) {
            // Stop scrub worker (drains pending to main thread, terminates active worker)
            stopScrubWorker();
            modelStopped = true;
            modelUnloadListening = false;
            activeWorker = null;
            modelPending.clear();
          } else if (op === 8) {
            // Restart scrub worker
            startScrubWorker();
            modelStopped = false;
            modelUnloading = false;
            if (!modelFailed) modelUnloadListening = true;
          } else if (op === 9) {
            // Fire pagehide / beforeunload (drains pending)
            window.dispatchEvent(new Event(rng.next() < 0.5 ? "pagehide" : "beforeunload"));
            if (modelUnloadListening) {
              modelUnloading = true;
              modelPending.clear();
            }
          } else if (op === 10) {
            // Fire pageshow
            window.dispatchEvent(new Event("pageshow"));
            if (modelUnloadListening) {
              modelUnloading = false;
            }
          } else if (op === 11) {
            // Toggle document visibilityState + visibilitychange
            setVisibility(!visible);
            document.dispatchEvent(new Event("visibilitychange"));
            if (modelUnloadListening) {
              if (!visible) modelPending.clear();
              else modelUnloading = false;
            }
          } else if (op === 12) {
            // Deliver a stale callback from an already-terminated worker; must NEVER kill current activeWorker
            const dead = trackedWorkers.find((t) => t.worker !== activeWorker);
            if (dead) {
              const kind = rng.int(3);
              if (kind === 0) dead.savedOnError?.(new Event("error"));
              else if (kind === 1) dead.savedOnMessageError?.();
              else dead.savedOnMessage?.({ data: { kind: "error", id: dead.receivedIds[0] ?? 999 } } as MessageEvent<ScrubWorkerReply>);
            }
          }

          // Verify real SUT worker lifecycle matches the independent shadow FSM after every step.
          for (const w of FakeWorker.instances) {
            expect(w.terminated).toBe(w !== activeWorker);
          }
        }

        // Drain any remaining in-flight worker requests
        vi.advanceTimersByTime(TIMEOUT_MS * 4);
        stopScrubWorker();
        await Promise.all(allPromises.map((p) => p.promise));

        for (const entry of allPromises) {
          expect(entry.settled).toBe(true);
          if (entry.expectNull) {
            expect(entry.result).toBeNull();
          } else {
            expect(entry.result).not.toBeNull();
            expect(entry.result!.size).toBeGreaterThan(0);
          }
        }
        for (const w of FakeWorker.instances) {
          expect(w.terminated).toBe(true);
        }
      }
    } finally {
      vi.useRealTimers();
    }
  });
});
