// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createPrng } from "../../test/mbt-engine";

const { hubListeners } = vi.hoisted(() => ({
  hubListeners: new Map<string, Set<(msg: Record<string, unknown>) => void>>(),
}));

vi.mock("../../lib/store", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../lib/store")>();
  return {
    ...actual,
    onHubEvent: (type: string, listener: (msg: Record<string, unknown>) => void) => {
      let bucket = hubListeners.get(type);
      if (!bucket) {
        bucket = new Set();
        hubListeners.set(type, bucket);
      }
      bucket.add(listener);
      const off = actual.onHubEvent(type, listener);
      return () => {
        bucket?.delete(listener);
        off();
      };
    },
  };
});

import { isAbort, setToken } from "../../lib/api";
import { resetRoster, setRoster } from "../../lib/managers";
import {
  EXTERNAL_POLICY_BATCH_MAX,
  externalFinishedBindingSummary,
  readDirectionTaskDetail,
  readExternalPoliciesBatch,
  resetExternalPolicyBatchSupport,
  type ExternalRef,
} from "./api";

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (reason?: unknown) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function emitHubEvent(type: string, msg: Record<string, unknown> = {}) {
  for (const listener of hubListeners.get(type) ?? []) listener(msg);
}

interface PendingFetch {
  path: string;
  method: string;
  query: URLSearchParams;
  auth: string | null;
  body: unknown;
  gate: Deferred<Response>;
}

const okJson = (data: unknown, status = 200) =>
  ({
    ok: status >= 200 && status < 300,
    status,
    headers: new Headers({ "content-type": "application/json" }),
    text: async () => JSON.stringify(data),
    json: async () => data,
  }) as unknown as Response;

const makeRef = (id: string): ExternalRef => ({
  provider: "lark",
  channel: "chan-1",
  container: { kind: "chat", id },
});

const MANAGER = "mgr-alpha";

function switchOwner(token: string) {
  setToken(token);
  setRoster({
    default: MANAGER,
    managers: [{ id: MANAGER, name: "Alpha", online: true }],
  });
}

describe("external-sources api fencing", () => {
  let pending: PendingFetch[];
  let recorded: Array<{ path: string; method: string; query: string; auth: string | null }>;

  beforeEach(() => {
    pending = [];
    recorded = [];
    resetExternalPolicyBatchSupport();
    resetRoster();
    switchOwner("owner-a");
    vi.stubGlobal(
      "fetch",
      vi.fn((input: string | URL | Request, init?: RequestInit) => {
        const rawUrl = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
        const url = new URL(rawUrl, "https://app.example.test");
        const path = url.pathname.replace(/^\/api\/v1/, "");
        const method = init?.method ?? "GET";
        const auth = new Headers(init?.headers).get("Authorization");
        const body = typeof init?.body === "string" ? JSON.parse(init.body) : null;
        recorded.push({ path, method, query: url.search, auth });
        const gate = deferred<Response>();
        pending.push({ path, method, query: url.searchParams, auth, body, gate });
        if (init?.signal) {
          const onAbort = () => gate.reject(new DOMException("aborted", "AbortError"));
          if (init.signal.aborted) onAbort();
          else init.signal.addEventListener("abort", onAbort, { once: true });
        }
        return gate.promise;
      }),
    );
  });

  afterEach(() => {
    resetExternalPolicyBatchSupport();
    resetRoster();
    setToken("");
    vi.unstubAllGlobals();
  });

  it("does not re-poison batch support when a pre-hello 501 settles after a hub hello reset", async () => {
    const refs = [makeRef("c1"), makeRef("c2")];
    const first = readExternalPoliciesBatch(MANAGER, refs);
    expect(pending).toHaveLength(1);
    expect(pending[0]!.path).toBe("/assistant/external-source-policies/batch");

    // Hub reconnects/upgrades and emits hello, clearing the unsupported-batch cache.
    emitHubEvent("hello", {});

    // Pre-hello batch POST now settles with 501.
    pending[0]!.gate.resolve(okJson({ code: "not_implemented" }, 501));
    for (let i = 0; i < 16; i += 1) await Promise.resolve();

    // Fallback per-ref GETs run for this still-current call.
    const fallbacks = pending.slice(1);
    expect(fallbacks).toHaveLength(2);
    for (let i = 0; i < fallbacks.length; i += 1) {
      fallbacks[i]!.gate.resolve(okJson({ external_ref: refs[i], policy: { mode: "digest" } }));
    }
    const firstRes = await first;
    expect(firstRes.policies).toHaveLength(2);

    // Next batch call MUST probe /policies/batch again rather than being poisoned by the pre-hello 501.
    const beforeBatchCount = recorded.filter((r) => r.path === "/assistant/external-source-policies/batch").length;
    const second = readExternalPoliciesBatch(MANAGER, refs);
    const afterBatchCount = recorded.filter((r) => r.path === "/assistant/external-source-policies/batch").length;
    expect(afterBatchCount).toBe(beforeBatchCount + 1);
    pending.at(-1)!.gate.resolve(
      okJson({ policies: refs.map((external_ref) => ({ external_ref, policy: { mode: "realtime" } })) }),
    );
    const secondRes = await second;
    expect(secondRes.policies).toHaveLength(2);
  });

  it("rejects partial fallback results with AbortError when credentials switch mid-fallback", async () => {
    const refs = [makeRef("f1"), makeRef("f2")];
    const req = readExternalPoliciesBatch(MANAGER, refs);
    expect(pending).toHaveLength(1);
    // Trigger fallback via 404.
    pending[0]!.gate.resolve(okJson({ code: "not_found" }, 404));
    for (let i = 0; i < 16; i += 1) await Promise.resolve();
    expect(pending).toHaveLength(3);

    // First per-ref GET resolves under owner-a, then credentials switch to owner-b before the second settles.
    pending[1]!.gate.resolve(okJson({ external_ref: refs[0], policy: { mode: "realtime" } }));
    for (let i = 0; i < 4; i += 1) await Promise.resolve();
    switchOwner("owner-b");

    const err = await req.catch((e: unknown) => e);
    expect(isAbort(err)).toBe(true);
  });

  it("blocks malformed-response fallback and multi-chunk follow-up after credential switch or abort", async () => {
    // 1) Malformed batch response resolves just before credential switch: fallback GETs must NOT fire under owner-b.
    const refs = [makeRef("c1"), makeRef("c2")];
    const malformedReq = readExternalPoliciesBatch(MANAGER, refs);
    expect(pending).toHaveLength(1);
    expect(pending[0]!.auth).toBe("Bearer owner-a");

    pending[0]!.gate.resolve(okJson({ unexpected: true }));
    switchOwner("owner-b");

    const err1 = await malformedReq.catch((e: unknown) => e);
    expect(isAbort(err1)).toBe(true);
    expect(recorded.filter((r) => r.path === "/assistant/external-source-policies")).toHaveLength(0);
    expect(recorded.filter((r) => r.auth === "Bearer owner-b")).toHaveLength(0);

    // 2) Signal aborted just as malformed response resolves: fallback GETs must NOT fire.
    const controller = new AbortController();
    const abortedMalformed = readExternalPoliciesBatch(MANAGER, refs, controller.signal);
    const p2 = pending.at(-1)!;
    p2.gate.resolve(okJson({ unexpected: true }));
    controller.abort();

    const err2 = await abortedMalformed.catch((e: unknown) => e);
    expect(isAbort(err2)).toBe(true);
    expect(recorded.filter((r) => r.path === "/assistant/external-source-policies")).toHaveLength(0);
  });

  it("fences externalFinishedBindingSummary fallback from finished to all across credential switch and abort", async () => {
    // 1) A sibling subscriber sharing the in-flight "finished" read switches credentials right after
    //    the "finished" response succeeds under owner-a; fallback "all" must NOT fire under owner-b.
    const sibling = externalFinishedBindingSummary(MANAGER, "lark", "chan-1", undefined, true).then(
      () => undefined,
      () => undefined,
    );
    // Wait: both share the deduplicated "finished" GET; attach an owner switch right when the response resolves
    // via a microtask queued ahead of the continuation.
    const req1 = externalFinishedBindingSummary(MANAGER, "lark", "chan-1", undefined, true);
    expect(pending).toHaveLength(1);
    expect(pending[0]!.query.get("done_only")).toBe("true");
    expect(pending[0]!.auth).toBe("Bearer owner-a");

    // Simulate credential switch taking effect between "finished" resolving and "all" starting.
    const origText = () =>
      Promise.resolve(JSON.stringify({ bindings: [], done_only_supported: false })).then((txt) => {
        // Schedule owner switch right after client.read's verifyResponse() passes under owner-a.
        void Promise.resolve()
          .then(() => Promise.resolve())
          .then(() => Promise.resolve())
          .then(() => switchOwner("owner-b"));
        return txt;
      });
    pending[0]!.gate.resolve({
      ok: true,
      status: 200,
      headers: new Headers({ "content-type": "application/json" }),
      text: origText,
      json: async () => ({ bindings: [], done_only_supported: false }),
    } as unknown as Response);

    const err1 = await req1.catch((e: unknown) => e);
    await sibling;
    expect(isAbort(err1)).toBe(true);
    expect(recorded.filter((r) => r.query.includes("include_done=true"))).toHaveLength(0);
    expect(recorded.filter((r) => r.auth === "Bearer owner-b")).toHaveLength(0);

    // 2) Signal aborted just as finished response resolves: fallback "all" must NOT fire.
    const controller = new AbortController();
    const req2 = externalFinishedBindingSummary(MANAGER, "lark", "chan-1", controller.signal, true);
    const p2 = pending.at(-1)!;
    p2.gate.resolve(okJson({ bindings: [], done_only_supported: false }));
    controller.abort();

    const err2 = await req2.catch((e: unknown) => e);
    expect(err2 instanceof Error || err2 instanceof DOMException || (typeof err2 === "object" && err2 !== null)).toBe(true);
    expect((err2 as { name?: string }).name).toBe("AbortError");
    expect(recorded.filter((r) => r.query.includes("include_done=true"))).toHaveLength(0);
  });

  it("rejects readDirectionTaskDetail with AbortError when a 404 settles after credential switch", async () => {
    const req = readDirectionTaskDetail(MANAGER, "todo-42");
    expect(pending).toHaveLength(1);
    expect(pending[0]!.auth).toBe("Bearer owner-a");

    // Resolve the HTTP 404 right before switching credentials so client.read rejects with ApiError(404)
    // as the new credential owner becomes active.
    pending[0]!.gate.resolve(okJson({ code: "task_not_found" }, 404));
    switchOwner("owner-b");

    const err = await req.catch((e: unknown) => e);
    expect(isAbort(err)).toBe(true);
  });

  it("bounded seeded MBT: preserves owner/epoch isolation across interleaved batch, fallback, hello, abort, and owner switches", async () => {
    const stats = {
      validCompletions: 0,
      crossEpochBlocked: 0,
      helloPoisonPrevented: 0,
      fallbackPartialAborted: 0,
      finishedFallbackBlocked: 0,
    };

    const owners = ["mbt-a", "mbt-b"] as const;

    for (const seed of [101, 202, 303]) {
      const prng = createPrng(seed);
      resetExternalPolicyBatchSupport();
      let ownerIdx = 0;
      let credEpoch = 0;
      let helloEpoch = 0;
      switchOwner(owners[ownerIdx]!);

      interface LogicalFlight {
        kind: "batch-single" | "batch-multi" | "finished";
        owner: string;
        credEpoch: number;
        helloEpoch: number;
        controller: AbortController;
        settled: boolean;
        sawFallback: boolean;
        promise: Promise<void>;
      }

      const flights: LogicalFlight[] = [];
      const fetchMeta = new Map<PendingFetch, LogicalFlight>();

      const flushMicrotasks = async () => {
        for (let i = 0; i < 16; i += 1) await Promise.resolve();
      };

      const startFlight = (kind: LogicalFlight["kind"]) => {
        const owner = owners[ownerIdx]!;
        const startCredEpoch = credEpoch;
        const startHelloEpoch = helloEpoch;
        const controller = new AbortController();
        const beforeLen = pending.length;
        const flight: LogicalFlight = {
          kind,
          owner,
          credEpoch: startCredEpoch,
          helloEpoch: startHelloEpoch,
          controller,
          settled: false,
          sawFallback: false,
          promise: Promise.resolve(),
        };

        const rawPromise =
          kind === "batch-single"
            ? readExternalPoliciesBatch(MANAGER, [makeRef(`s-${seed}-${flights.length}`), makeRef(`s2-${seed}-${flights.length}`)], controller.signal)
            : kind === "batch-multi"
              ? readExternalPoliciesBatch(
                  MANAGER,
                  Array.from({ length: EXTERNAL_POLICY_BATCH_MAX + 2 }, (_, idx) => makeRef(`m-${seed}-${flights.length}-${idx}`)),
                  controller.signal,
                )
              : externalFinishedBindingSummary(MANAGER, "lark", "chan-mbt", controller.signal, true);

        flight.promise = rawPromise.then(
          () => {
            flight.settled = true;
            // Core invariant: a flight can NEVER succeed after a credential switch or abort.
            expect(credEpoch).toBe(flight.credEpoch);
            expect(owners[ownerIdx]).toBe(flight.owner);
            expect(flight.controller.signal.aborted).toBe(false);
            stats.validCompletions += 1;
          },
          (err: unknown) => {
            flight.settled = true;
            if (flight.sawFallback && flight.credEpoch !== credEpoch && isAbort(err)) {
              stats.fallbackPartialAborted += 1;
            }
          },
        );

        for (let i = beforeLen; i < pending.length; i += 1) {
          const entry = pending[i]!;
          expect(entry.auth).toBe(`Bearer ${flight.owner}`);
          fetchMeta.set(entry, flight);
        }
        flights.push(flight);
      };

      const livePending = () => pending.filter((p) => fetchMeta.has(p));

      for (let step = 0; step < 95; step += 1) {
        const roll = prng.int(100);
        if (roll < 34 || livePending().length === 0) {
          const kindRoll = prng.int(3);
          startFlight(kindRoll === 0 ? "batch-single" : kindRoll === 1 ? "batch-multi" : "finished");
        } else if (roll < 78) {
          const candidates = livePending();
          const chosen = candidates[prng.int(candidates.length)]!;
          const flight = fetchMeta.get(chosen)!;
          fetchMeta.delete(chosen);

          const beforePending = pending.length;
          const staleCred = flight.credEpoch !== credEpoch;
          const staleHello = flight.helloEpoch !== helloEpoch;
          const resolveAndSwitch = !staleCred && prng.int(4) === 0;

          if (chosen.path === "/assistant/external-source-policies/batch") {
            const mode = prng.int(3);
            if (mode === 0 && flight.kind === "batch-single") {
              chosen.gate.resolve(okJson({ code: "not_found" }, 404));
            } else if (mode === 1 && flight.kind === "batch-single") {
              chosen.gate.resolve(okJson({ malformed: true }));
            } else {
              const reqRefs = (chosen.body as { external_refs?: ExternalRef[] } | null)?.external_refs ?? [];
              chosen.gate.resolve(okJson({ policies: reqRefs.map((external_ref) => ({ external_ref, policy: { mode: "realtime" } })) }));
            }
          } else if (chosen.path === "/assistant/external-source-bindings/summary") {
            if (chosen.query.get("done_only") === "true") {
              chosen.gate.resolve(okJson({ bindings: [], done_only_supported: false }));
            } else {
              chosen.gate.resolve(okJson({ bindings: [] }));
            }
          } else {
            chosen.gate.resolve(okJson({ external_ref: makeRef("fb"), policy: { mode: "digest" } }));
          }

          if (resolveAndSwitch) {
            ownerIdx = (ownerIdx + 1) % owners.length;
            credEpoch += 1;
            helloEpoch += 1;
            switchOwner(owners[ownerIdx]!);
          }

          await flushMicrotasks();

          const spawned = pending.slice(beforePending);
          for (const nextFetch of spawned) {
            // Core invariant: follow-up requests MUST carry the initiating flight's credential owner and epoch!
            expect(nextFetch.auth).toBe(`Bearer ${flight.owner}`);
            expect(flight.credEpoch).toBe(credEpoch);
            if (nextFetch.path === "/assistant/external-source-policies") flight.sawFallback = true;
            fetchMeta.set(nextFetch, flight);
          }

          if (staleCred || resolveAndSwitch) {
            expect(spawned).toHaveLength(0);
            stats.crossEpochBlocked += 1;
            if (flight.kind === "finished" && chosen.query.get("done_only") === "true") {
              stats.finishedFallbackBlocked += 1;
            }
          } else if (staleHello && chosen.path === "/assistant/external-source-policies/batch") {
            const beforeBatch = recorded.filter((r) => r.path === "/assistant/external-source-policies/batch").length;
            startFlight("batch-single");
            const afterBatch = recorded.filter((r) => r.path === "/assistant/external-source-policies/batch").length;
            expect(afterBatch).toBe(beforeBatch + 1);
            stats.helloPoisonPrevented += 1;
          }
        } else if (roll < 86) {
          ownerIdx = (ownerIdx + 1) % owners.length;
          credEpoch += 1;
          helloEpoch += 1;
          switchOwner(owners[ownerIdx]!);
        } else if (roll < 94) {
          emitHubEvent("hello", {});
          helloEpoch += 1;
        } else {
          const active = flights.filter((f) => !f.settled && !f.controller.signal.aborted);
          if (active.length > 0) {
            active[prng.int(active.length)]!.controller.abort();
            await flushMicrotasks();
          }
        }
      }

      for (const flight of flights) {
        if (!flight.settled) flight.controller.abort();
      }
      await flushMicrotasks();
      await Promise.all(flights.map((f) => f.promise));
    }

    // Anti-vacuity assertions
    expect(stats.validCompletions).toBeGreaterThan(5);
    expect(stats.crossEpochBlocked).toBeGreaterThan(5);
    expect(stats.helloPoisonPrevented).toBeGreaterThan(0);
    expect(stats.finishedFallbackBlocked).toBeGreaterThan(0);
    expect(stats.fallbackPartialAborted).toBeGreaterThan(0);
  });
});
