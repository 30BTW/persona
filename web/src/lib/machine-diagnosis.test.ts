// What is using a computer (#8037): how a failed diagnosis reads (an older node, an older hub, a device that isn't
// fully trusted, the computer away), and the capability index's tools read: three at a time, kept 10 minutes.
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { usageFailure } from "./usage-map";
import { ApiError, setPairedToken } from "./api";
import { diagnosisFailure, onToolsReconnect, requestTools, resetTools, retryable, toolsOf, type Diagnosis } from "./machine-diagnosis";

const err = (status: number, body: Record<string, unknown> = {}, json = true) => new ApiError(status, String(body.error ?? "failed"), body, json);

describe("computer status reads", () => {
  for (const classify of [diagnosisFailure, usageFailure]) {
    it(`${classify.name} reserves offline for an explicit disconnect`, () => {
      for (const code of ["deadline", "timeout", "node_rpc_timeout"]) {
        expect(classify(err(503, { code })).kind).toBe("deadline");
      }
      expect(classify(err(503, { code: "assistant_offline" })).kind).toBe("error");
      expect(classify(err(503)).kind).toBe("error");
      expect(classify(err(503, { code: "machine_offline" })).kind).toBe("offline");
    });
  }
});

describe("diagnosisFailure", () => {
  it("tells an older node by its 409 code", () => {
    const f = diagnosisFailure(err(409, { error: "too old", code: "node_outdated" }));
    expect(f.kind).toBe("node_outdated");
    expect(f.text).toContain("更新这台电脑上的 Persona");
    expect(retryable(f)).toBe(false);
  });

  it("tells an older hub by a 404 without a code, or one that is not JSON", () => {
    expect(diagnosisFailure(err(404, { error: "not found" })).kind).toBe("hub_outdated");
    expect(diagnosisFailure(err(404, {}, false)).kind).toBe("hub_outdated");
    expect(diagnosisFailure(err(404, { error: "not found" })).text).toContain("更新 Persona 服务器");
    // the manager's own 404 names a code: an unknown computer, not an old hub
    expect(diagnosisFailure(err(404, { error: "unknown machine", code: "not_found" })).kind).toBe("error");
  });

  it("says only a fully trusted device can see it on a 403", () => {
    expect(diagnosisFailure(err(403, { code: "forbidden" })).kind).toBe("forbidden");
  });

  it("says the computer is away or slow, and that those can be tried again", () => {
    const off = diagnosisFailure(err(503, { code: "machine_offline" }));
    expect(off.kind).toBe("offline");
    expect(retryable(off)).toBe(true);
    expect(diagnosisFailure(err(504, { code: "deadline" })).kind).toBe("deadline");
  });

  it("keeps the hub's own words for anything else", () => {
    const f = diagnosisFailure(err(400, { error: "unknown section x", code: "bad_request" }));
    expect(f).toEqual({ kind: "error", text: "unknown section x" });
  });
});

describe("the tools read", () => {
  afterEach(resetTools);
  const settle = () => new Promise((r) => setTimeout(r, 0));

  it("asks at most three computers at a time, and each once", async () => {
    let running = 0, most = 0;
    const asked: string[] = [];
    const answers: (() => void)[] = [];
    const fetcher = (mid: string) => {
      asked.push(mid);
      running++;
      most = Math.max(most, running);
      return new Promise<Diagnosis>((resolve) => answers.push(() => { running--; resolve({ machine_id: mid, at: 1, tools: [{ id: "git", version: "2.47" }] }); }));
    };
    for (const mid of ["a", "b", "c", "d", "e"]) requestTools(mid, fetcher);
    requestTools("a", fetcher);
    expect(asked).toEqual(["a", "b", "c"]);
    expect(toolsOf("a")).toEqual({ state: "loading" });
    while (answers.length) {
      answers.shift()!();
      await settle();
    }
    expect(asked).toEqual(["a", "b", "c", "d", "e"]);
    expect(most).toBe(3);
    expect(toolsOf("e")).toEqual({ state: "ok", tools: [{ id: "git", version: "2.47" }] });
  });

  it("keeps an answer 10 minutes, and an outdated node's too", async () => {
    let calls = 0;
    requestTools("old", () => { calls++; return Promise.reject(err(409, { code: "node_outdated" })); });
    await settle();
    expect(toolsOf("old")).toMatchObject({ state: "failed", failure: { kind: "node_outdated" } });
    requestTools("old", () => { calls++; return Promise.reject(err(409, { code: "node_outdated" })); });
    expect(calls).toBe(1);
    expect(toolsOf("old", Date.now() + 11 * 60_000)).toBeUndefined();
  });

  it("asks again soon after a failure that can be retried", async () => {
    requestTools("away", () => Promise.reject(err(503, { code: "machine_offline" })));
    await settle();
    expect(toolsOf("away")).toMatchObject({ state: "failed" });
    expect(toolsOf("away", Date.now() + 31_000)).toBeUndefined();
  });
});

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (value: T) => void;
  reject: (err: unknown) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (value: T) => void;
  let reject!: (err: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

function lcg(seed: number) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s;
  };
}

describe("tools cache credential, concurrency, and reconnect fencing", () => {
  beforeEach(() => {
    expect(typeof window).toBe("undefined");
    setPairedToken("owner-a");
    resetTools();
  });

  afterEach(() => {
    resetTools();
  });

  const flush = async () => {
    for (let i = 0; i < 6; i++) await Promise.resolve();
  };

  it("clears tools cache on credential switch and keeps TOOLS_PARALLEL capped when stale flights settle", async () => {
    const staleFlights: Deferred<Diagnosis>[] = [];
    for (const mid of ["m1", "m2", "m3"]) {
      requestTools(mid, () => {
        const d = deferred<Diagnosis>();
        staleFlights.push(d);
        return d.promise;
      });
    }
    expect(staleFlights).toHaveLength(3);

    // Switch credentials while all 3 Owner A flights are in flight.
    setPairedToken("owner-b");
    expect(toolsOf("m1")).toBeUndefined();

    // Let Owner A's stale flights settle: they must NOT write into Owner B's cache or underflow toolsRunning.
    staleFlights[0].resolve({ machine_id: "m1", at: 1, tools: [{ id: "git", version: "owner-a" }] });
    staleFlights[1].reject(err(403, { code: "forbidden" }));
    staleFlights[2].resolve({ machine_id: "m3", at: 1, tools: [{ id: "go", version: "owner-a" }] });
    await flush();

    expect(toolsOf("m1")).toBeUndefined();
    expect(toolsOf("m2")).toBeUndefined();
    expect(toolsOf("m3")).toBeUndefined();

    // Owner B queues 5 machines: concurrency MUST still be capped at 3 (not 6 from toolsRunning underflow).
    let running = 0;
    let maxRunning = 0;
    const ownerBFlights: Deferred<Diagnosis>[] = [];
    for (const mid of ["b1", "b2", "b3", "b4", "b5"]) {
      requestTools(mid, () => {
        running++;
        maxRunning = Math.max(maxRunning, running);
        const d = deferred<Diagnosis>();
        ownerBFlights.push(d);
        return d.promise.finally(() => { running--; });
      });
    }
    expect(ownerBFlights).toHaveLength(3);
    expect(maxRunning).toBe(3);

    while (ownerBFlights.length) {
      const next = ownerBFlights.shift()!;
      next.resolve({ machine_id: "b", at: 2, tools: [{ id: "node", version: "owner-b" }] });
      await flush();
    }
    expect(maxRunning).toBe(3);
    expect(toolsOf("b5")).toEqual({ state: "ok", tools: [{ id: "node", version: "owner-b" }] });
  });

  it("drops retryable failures on hub reconnect and avoids caching pre-reconnect retryable errors", async () => {
    const pre = deferred<Diagnosis>();
    let calls = 0;
    requestTools("m1", () => {
      calls++;
      return pre.promise;
    });
    expect(calls).toBe(1);

    // Hub reconnects while m1 diagnosis is in flight.
    onToolsReconnect();
    pre.reject(err(503, { code: "machine_offline" }));
    await flush();

    // Must not stay poisoned in 30s retryable failure cache.
    expect(toolsOf("m1")).toBeUndefined();
    requestTools("m1", () => {
      calls++;
      return Promise.resolve({ machine_id: "m1", at: 2, tools: [{ id: "rust", version: "1.85" }] });
    });
    await flush();
    expect(calls).toBe(2);
    expect(toolsOf("m1")).toEqual({ state: "ok", tools: [{ id: "rust", version: "1.85" }] });
  });

  it("preserves owner isolation and parallel cap across 24 seeded interleavings", async () => {
    const owners = ["owner-a", "owner-b", "owner-c"];
    const mids = ["m1", "m2", "m3", "m4", "m5"];

    for (let seed = 1; seed <= 24; seed++) {
      const nextInt = lcg(seed);
      let currentOwner = owners[0];
      setPairedToken(currentOwner);
      resetTools();

      type Pending = {
        mid: string;
        owner: string;
        gen: number;
        epoch: number;
        d: Deferred<Diagnosis>;
      };
      const active: Pending[] = [];
      let activeCurrentGen = 0;
      let modelGen = 0;
      let modelEpoch = 0;
      const modelOk = new Map<string, string>();

      const makeFetcher = (mid: string) => {
        const genAtStart = modelGen;
        const ownerAtStart = currentOwner;
        const epochAtStart = modelEpoch;
        if (genAtStart === modelGen) {
          activeCurrentGen++;
          expect(activeCurrentGen).toBeLessThanOrEqual(3);
        }
        const d = deferred<Diagnosis>();
        active.push({ mid, owner: ownerAtStart, gen: genAtStart, epoch: epochAtStart, d });
        return d.promise;
      };

      for (let step = 0; step < 32; step++) {
        const op = nextInt() % 7;
        if (op <= 2) {
          const mid = mids[nextInt() % mids.length];
          requestTools(mid, () => makeFetcher(mid));
        } else if (op === 3 && active.length > 0) {
          const idx = nextInt() % active.length;
          const req = active.splice(idx, 1)[0];
          const ver = `${req.owner}:${req.mid}`;
          if (req.gen === modelGen) activeCurrentGen = Math.max(0, activeCurrentGen - 1);
          req.d.resolve({ machine_id: req.mid, at: step, tools: [{ id: "git", version: ver }] });
          await flush();
          if (req.gen === modelGen && req.owner === currentOwner) {
            modelOk.set(req.mid, ver);
          }
        } else if (op === 4 && active.length > 0) {
          const idx = nextInt() % active.length;
          const req = active.splice(idx, 1)[0];
          if (req.gen === modelGen) activeCurrentGen = Math.max(0, activeCurrentGen - 1);
          req.d.reject(err(503, { code: "machine_offline" }));
          await flush();
        } else if (op === 5) {
          modelEpoch++;
          onToolsReconnect();
        } else {
          currentOwner = owners[(owners.indexOf(currentOwner) + 1 + (nextInt() % 2)) % owners.length];
          modelGen++;
          modelEpoch++;
          activeCurrentGen = 0;
          modelOk.clear();
          setPairedToken(currentOwner);
        }

        // Invariant: any cached "ok" tool version belongs exclusively to currentOwner and matches modelOk.
        for (const mid of mids) {
          const got = toolsOf(mid);
          if (got?.state === "ok") {
            expect(got.tools[0]?.version).toBe(modelOk.get(mid));
            expect(got.tools[0]?.version.startsWith(`${currentOwner}:`)).toBe(true);
          }
        }
      }

      while (active.length > 0) {
        const req = active.shift()!;
        const ver = `${req.owner}:late`;
        if (req.gen === modelGen) activeCurrentGen = Math.max(0, activeCurrentGen - 1);
        req.d.resolve({ machine_id: req.mid, at: 999, tools: [{ id: "git", version: ver }] });
        await flush();
      }
      for (const mid of mids) {
        const got = toolsOf(mid);
        if (got?.state === "ok") {
          expect(got.tools[0]?.version.startsWith(`${currentOwner}:`)).toBe(true);
        }
      }
    }
  });
});
