// Turn cost price cache fencing: Node-safe credential isolation, microtask/generation fencing, reconnect recovery, and seeded MBT.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { PanelPrice } from "./model-panel";

type CatalogResp = { models?: { id: string; price?: PanelPrice }[] };
const hub = vi.hoisted(() => ({
  calls: [] as string[][],
  handler: (_ids: string[]): Promise<CatalogResp> => Promise.resolve({ models: [] }),
}));

vi.mock("./api", async (orig) => {
  const real = await orig<typeof import("./api")>();
  return {
    ...real,
    api: <T,>(_path: string, init?: { json?: { ids?: string[] } }) => {
      const ids = init?.json?.ids ?? [];
      hub.calls.push(ids);
      return hub.handler(ids) as Promise<T>;
    },
  };
});

const { setPairedToken } = await import("./api");
const { forgetPrices, onPricesReconnect, priceOf, pricesPending, requestPrices } = await import("./turn-cost");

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

const flush = async () => {
  for (let i = 0; i < 8; i++) await Promise.resolve();
};

function lcg(seed: number) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s;
  };
}

const price = (input: number): PanelPrice => ({ input, output: input * 2 });

describe("turn-cost credential, microtask, and reconnect fencing", () => {
  beforeEach(() => {
    expect(typeof window).toBe("undefined");
    hub.calls = [];
    hub.handler = () => Promise.resolve({ models: [] });
    setPairedToken("owner-a");
    forgetPrices();
  });

  afterEach(() => {
    forgetPrices();
  });

  it("clears cached prices and negative-cache failures on credential switch and drops stale in-flight/microtask work", async () => {
    const reqA = deferred<CatalogResp>();
    hub.handler = () => reqA.promise;

    requestPrices(["m-a"]);
    await flush();
    expect(hub.calls).toEqual([["m-a"]]);
    expect(pricesPending(["m-a"])).toBe(true);

    // Queue a second microtask-batched request for Owner A, then switch credentials BEFORE microtask flushes.
    requestPrices(["m-queued"]);
    setPairedToken("owner-b");
    expect(pricesPending(["m-a", "m-queued"])).toBe(false);

    // Owner B immediately requests m-b before the old microtask runs.
    const reqB = deferred<CatalogResp>();
    hub.handler = () => reqB.promise;
    requestPrices(["m-b"]);
    await flush();
    expect(hub.calls).toEqual([["m-a"], ["m-b"]]);

    // Stale Owner A answer arrives: must not overwrite cache or clear Owner B's pending state.
    reqA.resolve({ models: [{ id: "m-a", price: price(10) }] });
    await flush();
    expect(priceOf("m-a")).toBeUndefined();
    expect(pricesPending(["m-b"])).toBe(true);

    reqB.resolve({ models: [{ id: "m-b", price: price(20) }] });
    await flush();
    expect(priceOf("m-b")).toEqual(price(20));

    // Switching back clears Owner B's cached price immediately.
    setPairedToken("owner-c");
    expect(priceOf("m-b")).toBeUndefined();
  });

  it("does not negative-cache pre-reconnect catalog failures arriving after hub hello", async () => {
    const pre = deferred<CatalogResp>();
    let calls = 0;
    hub.handler = () => {
      calls++;
      if (calls === 1) return pre.promise;
      return Promise.resolve({ models: [{ id: "m1", price: price(5) }] });
    };

    requestPrices(["m1"]);
    await flush();
    expect(calls).toBe(1);

    // Hub reconnects while the pre-reconnect request is still in flight.
    onPricesReconnect();

    pre.reject(new Error("hub unreachable"));
    await flush();
    expect(pricesPending(["m1"])).toBe(false);
    expect(priceOf("m1")).toBeUndefined();

    // Must retry immediately instead of being stuck in 60s failure cooldown.
    requestPrices(["m1"]);
    await flush();
    expect(calls).toBe(2);
    expect(priceOf("m1")).toEqual(price(5));
  });

  it("drops in-flight results from before forgetPrices so they cannot clobber fresh requests", async () => {
    const first = deferred<CatalogResp>();
    const second = deferred<CatalogResp>();
    let n = 0;
    hub.handler = () => (++n === 1 ? first.promise : second.promise);

    requestPrices(["m1"]);
    await flush();
    forgetPrices();

    requestPrices(["m1"]);
    await flush();
    expect(pricesPending(["m1"])).toBe(true);

    first.resolve({ models: [{ id: "m1", price: price(1) }] });
    await flush();
    expect(priceOf("m1")).toBeUndefined();
    expect(pricesPending(["m1"])).toBe(true);

    second.resolve({ models: [{ id: "m1", price: price(9) }] });
    await flush();
    expect(priceOf("m1")).toEqual(price(9));
  });

  it("maintains owner isolation and reconnect recovery across 24 seeded interleavings", async () => {
    const owners = ["owner-a", "owner-b", "owner-c"];
    const models = ["m1", "m2", "m3"];

    for (let seed = 1; seed <= 24; seed++) {
      const nextInt = lcg(seed);
      let currentOwner = owners[0];
      setPairedToken(currentOwner);
      forgetPrices();

      type Pending = {
        ids: string[];
        owner: string;
        gen: number;
        epoch: number;
        d: Deferred<CatalogResp>;
      };
      const pending: Pending[] = [];
      let modelGen = 0;
      let modelEpoch = 0;
      const modelPrices = new Map<string, { owner: string; value: PanelPrice | null }>();

      hub.handler = (ids: string[]) => {
        const d = deferred<CatalogResp>();
        pending.push({ ids, owner: currentOwner, gen: modelGen, epoch: modelEpoch, d });
        return d.promise;
      };

      for (let step = 0; step < 30; step++) {
        const op = nextInt() % 7;
        if (op <= 1) {
          requestPrices([models[nextInt() % models.length]]);
          if ((nextInt() % 2) === 0) await flush();
        } else if (op === 2 && pending.length > 0) {
          const idx = nextInt() % pending.length;
          const req = pending.splice(idx, 1)[0];
          const base = owners.indexOf(req.owner) * 100 + 1;
          req.d.resolve({
            models: req.ids.map((id, i) => ({ id, price: price(base + i) })),
          });
          await flush();
          if (req.gen === modelGen && req.owner === currentOwner) {
            req.ids.forEach((id, i) => modelPrices.set(id, { owner: req.owner, value: price(base + i) }));
          }
        } else if (op === 3 && pending.length > 0) {
          const idx = nextInt() % pending.length;
          const req = pending.splice(idx, 1)[0];
          req.d.reject(new Error("transient"));
          await flush();
        } else if (op === 4) {
          modelEpoch++;
          onPricesReconnect();
        } else if (op === 5) {
          modelGen++;
          modelEpoch++;
          modelPrices.clear();
          forgetPrices();
        } else {
          currentOwner = owners[(owners.indexOf(currentOwner) + 1 + (nextInt() % 2)) % owners.length];
          modelGen++;
          modelEpoch++;
          modelPrices.clear();
          setPairedToken(currentOwner);
        }

        // Invariant: cached price always belongs to the current owner and matches the reference model.
        for (const m of models) {
          const got = priceOf(m);
          const exp = modelPrices.get(m);
          if (!exp) {
            expect(got).toBeUndefined();
          } else {
            expect(got).toEqual(exp.value);
          }
        }
      }

      // Drain remaining pending requests and verify no cross-owner leak.
      await flush();
      while (pending.length > 0) {
        const req = pending.shift()!;
        const base = owners.indexOf(req.owner) * 100 + 50;
        req.d.resolve({ models: req.ids.map((id) => ({ id, price: price(base) })) });
        await flush();
        if (req.gen === modelGen && req.owner === currentOwner) {
          req.ids.forEach((id) => modelPrices.set(id, { owner: req.owner, value: price(base) }));
        }
      }
      const ownerBase = owners.indexOf(currentOwner) * 100;
      for (const m of models) {
        const got = priceOf(m);
        if (got) {
          expect(got.input).toBeGreaterThanOrEqual(ownerBase);
          expect(got.input).toBeLessThan(ownerBase + 100);
        }
      }
    }
  });
});
