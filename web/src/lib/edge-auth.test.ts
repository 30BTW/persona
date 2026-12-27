// @vitest-environment jsdom
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  clearEdgeAuthReloadLock,
  CROSS_TAB_RELOAD_LOCK_KEY,
  EDGE_AUTH_CHANNEL_NAME,
  hubRequestId,
  intercepted,
  probeEdge,
  RELOAD_GUARD_MS,
  RELOAD_LOCK_LEASE_MS,
  reloadForSignIn,
  resetEdgeAuthForTests,
} from "./edge-auth";
import { dropImportLink, holdImportLink } from "./import-link";
import { dismissSignInRequired, preserveForSignInReload, registerSignInPreserver, resetSignInPreservationForTests, signInPreservationState } from "./sign-in-preservation";

const res = (status: number, type = "basic", ct = "application/json", redirected = false, extra: Record<string, string> = {}) => ({ status, type, redirected, headers: new Headers({ "Content-Type": ct, ...extra }) }) as unknown as Response;
const store = () => {
  const m = new Map<string, string>();
  return {
    getItem: (k: string) => m.get(k) ?? null,
    setItem: (k: string, v: string) => void m.set(k, v),
    removeItem: (k: string) => void m.delete(k),
  };
};

afterEach(() => {
  resetEdgeAuthForTests();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("what a layer in front of the hub answers with", () => {
  it("recognises redirects, status 0, refusals and sign-in HTML", () => {
    expect(intercepted(res(0, "opaqueredirect"))).toBe(true);
    expect(intercepted(res(302))).toBe(true);
    expect(intercepted(res(200, "basic", "text/html; charset=utf-8"))).toBe(true);
    expect(intercepted(res(401, "basic", "text/html"))).toBe(true);
    expect(intercepted(res(401, "basic", "text/plain; charset=utf-8"))).toBe(true);
    expect(intercepted(res(401, "basic", ""))).toBe(true); // an empty body has no JSON content type either
    expect(intercepted(res(403, "basic", "text/plain"))).toBe(true);
    expect(intercepted(res(407, "basic", "text/plain"))).toBe(true);
    expect(intercepted(res(511, "basic", ""))).toBe(true);
    expect(intercepted(res(200, "basic", "application/json", true))).toBe(true);
    expect(intercepted(res(511, "basic", "text/html"))).toBe(true);
  });
  it("requires a matching challenge on JSON auth errors and gives Hub markers priority", () => {
    const challenge = { "WWW-Authenticate": "Bearer" };
    const json = "application/problem+json";
    expect(intercepted(res(401, "basic", json, false, challenge))).toBe(true);
    expect(intercepted(res(407, "basic", json, false, { "Proxy-Authenticate": "Basic" }))).toBe(true);
    expect(intercepted(res(407, "basic", json, false, challenge))).toBe(false);
    expect(intercepted(res(401, "basic", json, false, { "WWW-Authenticate": " " }))).toBe(false);
    expect(intercepted(res(401, "basic", json, false, { ...challenge, "X-Request-Id": "request" }))).toBe(false);
    expect(intercepted(res(401, "basic", json, false, { ...challenge, "X-Persona-Auth": "rejected" }))).toBe(false);
  });
  it("leaves the hub's own answers alone", () => {
    expect(intercepted(res(200))).toBe(false);
    expect(intercepted(res(401))).toBe(false); // the hub's JSON 401 is the token's business
    expect(intercepted(res(401, "basic", "application/problem+json"))).toBe(false);
    expect(intercepted(res(401, "basic", "text/plain", false, { "X-Persona-Auth": "rejected" }))).toBe(false);
    for (const status of [401, 403, 407, 511]) {
      // A manager or the Hub itself can relay a non-JSON error; its request id proves it reached the Hub.
      expect(intercepted(res(status, "basic", "text/plain", false, { "X-Request-Id": "1234abcd" }))).toBe(false);
    }
    expect(intercepted(res(500, "basic", "text/plain"))).toBe(false);
  });
  it("does not let a request id mask an edge redirect", () => {
    expect(intercepted(res(302, "basic", "text/plain", false, { "X-Request-Id": "1234abcd" }))).toBe(true);
  });
  it("trims a blank request id and reads lower-case header names", () => {
    const blank = res(401, "basic", "text/plain", false, { "X-Request-Id": "   " });
    expect(hubRequestId(blank)).toBeUndefined();
    expect(intercepted(blank)).toBe(true);
    const lower = res(403, "basic", "text/plain", false, { "x-request-id": " 1234abcd " });
    expect(hubRequestId(lower)).toBe("1234abcd");
    expect(intercepted(lower)).toBe(false);
  });
});

describe("reloading for the sign-in", () => {
  it("reloads once, not again inside the guard window, and again after it", () => {
    const s = store();
    const reload = vi.fn();
    expect(reloadForSignIn(1_000_000, s, reload)).toBe(true);
    expect(reloadForSignIn(1_000_000 + 5_000, s, reload)).toBe(false);
    expect(reloadForSignIn(1_000_000 + RELOAD_GUARD_MS + 1, s, reload)).toBe(true);
    expect(reload).toHaveBeenCalledTimes(2);
  });
  it("puts a provider import link not opened yet back in the address bar first, so the reloaded page opens it (#5420)", () => {
    history.replaceState(null, "", "/settings?tab=models");
    const link = `${location.origin}/settings?tab=models#import=eyJr`;
    holdImportLink(link);
    const at: string[] = [];
    const reload = vi.fn(() => void at.push(location.href));
    // inside the guard window nothing reloads, and the address bar stays clean
    const s = store();
    s.setItem("persona.edge-reload", String(1_000_000));
    expect(reloadForSignIn(1_000_000 + 5_000, s, reload)).toBe(false);
    expect(location.hash).toBe("");
    expect(reloadForSignIn(1_000_000 + RELOAD_GUARD_MS + 1, s, reload)).toBe(true);
    expect(at).toEqual([link]);
    dropImportLink();
    history.replaceState(null, "", "/settings?tab=models");
    expect(reloadForSignIn(1_000_000 + 3 * RELOAD_GUARD_MS, s, reload)).toBe(true);
    expect(at[1]).toBe(`${location.origin}/settings?tab=models`);
  });
  it("never reloads when the guard cannot be kept", () => {
    const reload = vi.fn();
    const broken = { getItem: () => null, setItem: () => { throw new Error("full"); } };
    expect(reloadForSignIn(1, broken, reload)).toBe(false);
    expect(reload).not.toHaveBeenCalled();
  });
  it("flushes held work and defers the synchronous reload until the notice's explicit action", () => {
    const flush = vi.fn();
    const unregister = registerSignInPreserver({ flush, hasWork: () => true });
    const s = store();
    const reload = vi.fn();
    try {
      expect(reloadForSignIn(1_000, s, reload)).toBe(false);
      expect(flush).toHaveBeenCalledOnce();
      expect(reload).not.toHaveBeenCalled();
      expect(signInPreservationState().required).toBe(true);
      expect(s.getItem("persona.edge-reload")).toBeNull();
    } finally {
      unregister();
    }
    dismissSignInRequired();
    expect(reloadForSignIn(1_000, s, reload)).toBe(true);
    expect(reload).toHaveBeenCalledOnce();
  });
  it("continues an explicit reload even when sessionStorage cannot keep the loop guard", () => {
    const reload = vi.fn();
    const broken = { getItem: () => null, setItem: () => { throw new Error("full"); } };
    expect(reloadForSignIn(1, broken, reload, true)).toBe(true);
    expect(reload).toHaveBeenCalledOnce();
  });
});

describe("probing after the socket failed", () => {
  it("does nothing when the network is down or the hub answers", async () => {
    expect(await probeEdge((async () => { throw new TypeError("offline"); }) as typeof fetch)).toBe(false);
    expect(await probeEdge((async () => res(200)) as typeof fetch)).toBe(false);
  });
  it("asks after the credential only when the hub itself answered (web usability audit item 38)", async () => {
    const answered = vi.fn(async () => {});
    await probeEdge((async () => { throw new TypeError("offline"); }) as typeof fetch, answered);
    expect(answered).not.toHaveBeenCalled();
    await probeEdge((async () => res(200)) as typeof fetch, answered);
    expect(answered).toHaveBeenCalledTimes(1);
    // the hub's own JSON refusal is the hub answering too
    await probeEdge((async () => res(401)) as typeof fetch, answered);
    expect(answered).toHaveBeenCalledTimes(2);
  });
  it("asks nothing more when a proxy in front answers for a hub that is down", async () => {
    const answered = vi.fn(async () => {});
    for (const status of [502, 503, 504]) {
      expect(await probeEdge((async () => res(status, "basic", "text/plain")) as typeof fetch, answered)).toBe(false);
    }
    expect(answered).not.toHaveBeenCalled();
  });
  it("asks without following redirects", async () => {
    const f = vi.fn(async (_u: RequestInfo | URL, _i?: RequestInit) => res(200));
    await probeEdge(f as unknown as typeof fetch);
    expect(f.mock.calls[0][1]).toMatchObject({ redirect: "manual" });
  });

  it("coalesces concurrent non-stale probes onto one in-tab single-flight promise and releases on error", async () => {
    let resolveFetch!: (r: Response) => void;
    const pending = new Promise<Response>((resolve) => { resolveFetch = resolve; });
    const fetcher = vi.fn(() => pending) as unknown as typeof fetch;
    const answered = vi.fn(async () => {});

    const p1 = probeEdge(fetcher, answered);
    const p2 = probeEdge(fetcher, answered);
    const abortWaiter = new AbortController();
    const p3 = probeEdge(fetcher, answered, undefined, abortWaiter.signal);
    expect(fetcher).toHaveBeenCalledTimes(1);

    abortWaiter.abort();
    expect(await p3).toBe(false);

    resolveFetch(res(200));
    expect(await Promise.all([p1, p2])).toEqual([false, false]);
    expect(answered).toHaveBeenCalledTimes(1);

    // A rejected fetch releases the single-flight slot so a subsequent probe runs immediately.
    const failFetcher = vi.fn(async () => { throw new TypeError("offline"); }) as unknown as typeof fetch;
    expect(await probeEdge(failFetcher)).toBe(false);
    const nextFetcher = vi.fn(async () => res(200)) as unknown as typeof fetch;
    expect(await probeEdge(nextFetcher)).toBe(false);
    expect(nextFetcher).toHaveBeenCalledTimes(1);
  });

  it("does not wedge the single-flight probe when fetcher throws synchronously", async () => {
    const syncThrowFetcher = vi.fn(() => { throw new TypeError("sync failure"); }) as unknown as typeof fetch;
    expect(await probeEdge(syncThrowFetcher)).toBe(false);
    expect(syncThrowFetcher).toHaveBeenCalledTimes(1);

    const answered = vi.fn(async () => {});
    const recoveryFetcher = vi.fn(async () => res(200)) as unknown as typeof fetch;
    expect(await probeEdge(recoveryFetcher, answered)).toBe(false);
    expect(recoveryFetcher).toHaveBeenCalledTimes(1);
    expect(answered).toHaveBeenCalledTimes(1);
  });

  it("lets a still-active coalesced waiter run a fresh probe if the leading caller turns stale", async () => {
    let resolveFirst!: (r: Response) => void;
    const firstPending = new Promise<Response>((resolve) => { resolveFirst = resolve; });
    const firstFetcher = vi.fn(() => firstPending) as unknown as typeof fetch;
    const secondFetcher = vi.fn(async () => res(200)) as unknown as typeof fetch;
    const firstAnswered = vi.fn(async () => {});
    const secondAnswered = vi.fn(async () => {});

    let firstCurrent = true;
    const p1 = probeEdge(firstFetcher, firstAnswered, undefined, undefined, () => firstCurrent);
    const p2 = probeEdge(secondFetcher, secondAnswered);
    expect(firstFetcher).toHaveBeenCalledTimes(1);
    expect(secondFetcher).not.toHaveBeenCalled();

    // Leading caller becomes stale before its fetch resolves: waiter must not silently drop recovery.
    firstCurrent = false;
    resolveFirst(res(200));

    expect(await Promise.all([p1, p2])).toEqual([false, false]);
    expect(firstAnswered).not.toHaveBeenCalled();
    expect(secondFetcher).toHaveBeenCalledTimes(1);
    expect(secondAnswered).toHaveBeenCalledTimes(1);

    // Same guarantee when the leading caller's AbortSignal rejects its fetch with AbortError.
    const leaderCtrl = new AbortController();
    const abortingFetcher = vi.fn((_url: RequestInfo | URL, init?: RequestInit) => new Promise<Response>((_resolve, reject) => {
      init?.signal?.addEventListener("abort", () => reject(new DOMException("aborted", "AbortError")), { once: true });
    })) as unknown as typeof fetch;
    const waiterAnswered = vi.fn(async () => {});
    const waiterFetcher = vi.fn(async () => res(200)) as unknown as typeof fetch;

    const p3 = probeEdge(abortingFetcher, firstAnswered, undefined, leaderCtrl.signal);
    const p4 = probeEdge(waiterFetcher, waiterAnswered);
    leaderCtrl.abort();

    expect(await Promise.all([p3, p4])).toEqual([false, false]);
    expect(waiterFetcher).toHaveBeenCalledTimes(1);
    expect(waiterAnswered).toHaveBeenCalledTimes(1);
  });
});

describe("cross-tab and single-flight reload locking", () => {
  it("converges same-origin sibling tabs through a localStorage timestamp lease without burning sibling guards", () => {
    const sharedLocal = store();
    const tabASession = store();
    const tabBSession = store();
    const reloadA = vi.fn();
    const reloadB = vi.fn();

    expect(reloadForSignIn(10_000, tabASession, reloadA, false, { lockStorage: sharedLocal, channel: null, ownerId: "tab-a" })).toBe(true);
    expect(reloadA).toHaveBeenCalledOnce();

    // Sibling tab is suppressed while lease is active and does not consume its own per-tab guard.
    expect(reloadForSignIn(10_500, tabBSession, reloadB, false, { lockStorage: sharedLocal, channel: null, ownerId: "tab-b" })).toBe(false);
    expect(reloadB).not.toHaveBeenCalled();
    expect(tabBSession.getItem("persona.edge-reload")).toBeNull();

    // After lease expires, sibling tab can recover cleanly.
    expect(reloadForSignIn(10_000 + RELOAD_LOCK_LEASE_MS + 1, tabBSession, reloadB, false, { lockStorage: sharedLocal, channel: null, ownerId: "tab-b" })).toBe(true);
    expect(reloadB).toHaveBeenCalledOnce();
  });

  it("suppresses the loser when a competing tab wins the localStorage write race", () => {
    const winner = JSON.stringify({ owner: "tab-winner", nonce: "n-1", at: 20_000, expiresAt: 20_000 + RELOAD_LOCK_LEASE_MS });
    const racingLocal = {
      reads: 0,
      getItem: () => {
        racingLocal.reads += 1;
        return racingLocal.reads === 1 ? null : winner;
      },
      setItem: vi.fn(),
    };
    const reload = vi.fn();
    expect(reloadForSignIn(20_000, store(), reload, false, { lockStorage: racingLocal, channel: null, ownerId: "tab-loser" })).toBe(false);
    expect(reload).not.toHaveBeenCalled();
  });

  it("coordinates through BroadcastChannel when localStorage throws and releases on recovery", () => {
    const channels: FakeBroadcastChannel[] = [];
    class FakeBroadcastChannel {
      onmessage: ((ev: MessageEvent) => void) | null = null;
      constructor(readonly name: string) {
        channels.push(this);
      }
      postMessage(data: unknown) {
        for (const ch of channels) {
          if (ch !== this && ch.name === this.name) {
            ch.onmessage?.({ data } as MessageEvent);
          }
        }
      }
      close() {
        const idx = channels.indexOf(this);
        if (idx >= 0) channels.splice(idx, 1);
      }
    }
    vi.stubGlobal("BroadcastChannel", FakeBroadcastChannel);

    const brokenLocal = {
      getItem: () => { throw new Error("storage disabled"); },
      setItem: () => { throw new Error("storage disabled"); },
    };
    const peerChannel = new FakeBroadcastChannel(EDGE_AUTH_CHANNEL_NAME);
    const reloadA = vi.fn();
    const reloadB = vi.fn();

    // First call initializes this tab's channel via a peer broadcast after claiming.
    expect(reloadForSignIn(30_000, store(), reloadA, false, { lockStorage: brokenLocal })).toBe(true);
    expect(reloadA).toHaveBeenCalledOnce();

    // Same tab is still blocked in memory while lease is active even when localStorage throws.
    expect(reloadForSignIn(31_000, store(), reloadA, false, { lockStorage: brokenLocal })).toBe(false);
    expect(reloadA).toHaveBeenCalledOnce();

    // Recovery broadcast clears both local and peer leases immediately.
    clearEdgeAuthReloadLock({ lockStorage: brokenLocal });
    peerChannel.postMessage({ type: "reload-claimed", owner: "peer-tab", at: 32_000, expiresAt: 32_000 + RELOAD_LOCK_LEASE_MS });
    expect(reloadForSignIn(33_000, store(), reloadB, false, { lockStorage: brokenLocal })).toBe(false);

    peerChannel.postMessage({ type: "reload-released", owner: "peer-tab" });
    expect(reloadForSignIn(33_500, store(), reloadB, false, { lockStorage: brokenLocal })).toBe(true);
    expect(reloadB).toHaveBeenCalledOnce();
  });

  it("ignores corrupt, future-skewed, or oversized leases and releases the lock if reload throws", () => {
    const sharedLocal = store();
    const reload = vi.fn();

    // Oversized lease TTL cannot permanently wedge redirects.
    sharedLocal.setItem(CROSS_TAB_RELOAD_LOCK_KEY, JSON.stringify({ owner: "tab-bad", nonce: "x", at: 40_000, expiresAt: 40_000 + 3_600_000 }));
    expect(reloadForSignIn(41_000, store(), reload, false, { lockStorage: sharedLocal, channel: null, ownerId: "tab-a" })).toBe(true);
    expect(reload).toHaveBeenCalledTimes(1);

    // Future-dated lease (clock jumped backwards) cannot wedge redirects.
    sharedLocal.setItem(CROSS_TAB_RELOAD_LOCK_KEY, JSON.stringify({ owner: "tab-future", nonce: "y", at: 90_000, expiresAt: 90_000 + RELOAD_LOCK_LEASE_MS }));
    expect(reloadForSignIn(50_000, store(), reload, false, { lockStorage: sharedLocal, channel: null, ownerId: "tab-b" })).toBe(true);
    expect(reload).toHaveBeenCalledTimes(2);

    // Synchronous reload failure releases the lock immediately so a retry can proceed.
    const posted: unknown[] = [];
    const channel = { postMessage: (msg: unknown) => { posted.push(msg); } };
    const throwingReload = vi.fn(() => { throw new Error("navigation blocked"); });
    expect(() => reloadForSignIn(80_000, store(), throwingReload, false, { lockStorage: sharedLocal, channel, ownerId: "tab-c" })).toThrow("navigation blocked");
    expect(sharedLocal.getItem(CROSS_TAB_RELOAD_LOCK_KEY)).toBeNull();
    expect(posted.some((m) => (m as { type?: string }).type === "reload-released")).toBe(true);

    expect(reloadForSignIn(80_500, store(), reload, false, { lockStorage: sharedLocal, channel, ownerId: "tab-d" })).toBe(true);
    expect(reload).toHaveBeenCalledTimes(3);
  });

  it("degrades cleanly when BroadcastChannel constructor throws", () => {
    vi.stubGlobal("BroadcastChannel", function BrokenChannel() { throw new Error("not permitted"); });
    const sharedLocal = store();
    const reload = vi.fn();
    expect(reloadForSignIn(100_000, store(), reload, false, { lockStorage: sharedLocal })).toBe(true);
    expect(reload).toHaveBeenCalledOnce();
  });

  it("subscribes eagerly in a fresh tab so the first peer reload-claimed broadcast suppresses reload when localStorage throws", async () => {
    const channels: FakeBroadcastChannel[] = [];
    class FakeBroadcastChannel {
      onmessage: ((ev: MessageEvent) => void) | null = null;
      constructor(readonly name: string) {
        channels.push(this);
      }
      postMessage(data: unknown) {
        for (const ch of channels) {
          if (ch !== this && ch.name === this.name) {
            ch.onmessage?.({ data } as MessageEvent);
          }
        }
      }
      close() {
        const idx = channels.indexOf(this);
        if (idx >= 0) channels.splice(idx, 1);
      }
    }
    vi.stubGlobal("BroadcastChannel", FakeBroadcastChannel);
    vi.resetModules();

    const freshEdgeAuth = await import("./edge-auth");
    try {
      const peerChannel = new FakeBroadcastChannel(EDGE_AUTH_CHANNEL_NAME);
      const brokenLocal = {
        getItem: () => { throw new Error("storage disabled"); },
        setItem: () => { throw new Error("storage disabled"); },
      };
      const reload = vi.fn();
      const now = Date.now();

      // Fresh tab has never called reloadForSignIn yet; peer broadcast must already be received.
      peerChannel.postMessage({ type: "reload-claimed", owner: "peer-tab-1", at: now, expiresAt: now + RELOAD_LOCK_LEASE_MS });
      expect(freshEdgeAuth.reloadForSignIn(now + 100, store(), reload, false, { lockStorage: brokenLocal })).toBe(false);
      expect(reload).not.toHaveBeenCalled();

      // Malformed non-finite timestamps are ignored and do not poison the peer lease.
      peerChannel.postMessage({ type: "reload-claimed", owner: "peer-bad", at: Number.NaN, expiresAt: Number.POSITIVE_INFINITY });
      peerChannel.postMessage({ type: "reload-released", owner: "peer-tab-1" });

      // An already-expired peer lease can be overwritten even by a valid lease with a smaller expiresAt.
      peerChannel.postMessage({ type: "reload-claimed", owner: "peer-old", at: now - 30_000, expiresAt: now - 20_000 });
      peerChannel.postMessage({ type: "reload-claimed", owner: "peer-fresh", at: now - 5_000, expiresAt: now + 5_000 });
      expect(freshEdgeAuth.reloadForSignIn(now, store(), reload, false, { lockStorage: brokenLocal })).toBe(false);
      expect(reload).not.toHaveBeenCalled();

      peerChannel.close();
    } finally {
      freshEdgeAuth.resetEdgeAuthForTests(null);
      vi.resetModules();
    }
  });

  it("dispatches persona:edge-auth-recovered and clears sign-in preservation on a BroadcastChannel recovered message", () => {
    const channels: FakeBroadcastChannel[] = [];
    class FakeBroadcastChannel {
      onmessage: ((ev: MessageEvent) => void) | null = null;
      constructor(readonly name: string) {
        channels.push(this);
      }
      postMessage(data: unknown) {
        for (const ch of channels) {
          if (ch !== this && ch.name === this.name) {
            ch.onmessage?.({ data } as MessageEvent);
          }
        }
      }
      close() {
        const idx = channels.indexOf(this);
        if (idx >= 0) channels.splice(idx, 1);
      }
    }
    vi.stubGlobal("BroadcastChannel", FakeBroadcastChannel);

    const onRecovered = vi.fn();
    window.addEventListener("persona:edge-auth-recovered", onRecovered);
    const peerChannel = new FakeBroadcastChannel(EDGE_AUTH_CHANNEL_NAME);
    let unregister: (() => void) | undefined;
    try {
      // Ensure this tab's channel is subscribed before registering unsent work.
      expect(reloadForSignIn(200_000, store(), vi.fn(), false, { lockStorage: store() })).toBe(true);
      unregister = registerSignInPreserver({ hasWork: () => true });
      expect(preserveForSignInReload()).toBe(false);
      expect(signInPreservationState().required).toBe(true);

      onRecovered.mockClear();
      peerChannel.postMessage({ type: "recovered", owner: "peer-tab" });

      expect(signInPreservationState().required).toBe(false);
      expect(onRecovered).toHaveBeenCalledTimes(1);
    } finally {
      peerChannel.close();
      unregister?.();
      resetSignInPreservationForTests();
      window.removeEventListener("persona:edge-auth-recovered", onRecovered);
    }
  });
});
