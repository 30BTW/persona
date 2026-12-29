// Port presence cache fencing: Node-safe credential isolation, reconnect outage non-poisoning, and seeded MBT interleavings.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const hub = vi.hoisted(() => ({
  calls: [] as string[],
  handler: (_path: string): Promise<{ listening?: boolean; title?: string }> => Promise.resolve({ listening: true, title: "App" }),
}));

vi.mock("./api", async (orig) => {
  const real = await orig<typeof import("./api")>();
  return {
    ...real,
    api: <T,>(path: string) => {
      hub.calls.push(path);
      return hub.handler(path) as Promise<T>;
    },
  };
});

const { setPairedToken } = await import("./api");
const { askPorts, onReconnect, portState, resetPortPresence } = await import("./port-presence");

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
  for (let i = 0; i < 6; i++) await Promise.resolve();
};

function lcg(seed: number) {
  let s = seed >>> 0;
  return () => {
    s = (Math.imul(1664525, s) + 1013904223) >>> 0;
    return s;
  };
}

describe("port-presence credential and reconnect fencing", () => {
  beforeEach(() => {
    expect(typeof window).toBe("undefined");
    hub.calls = [];
    hub.handler = () => Promise.resolve({ listening: true, title: "App" });
    setPairedToken("owner-a");
    resetPortPresence();
  });

  afterEach(() => {
    resetPortPresence();
  });

  it("clears cached port states and drops in-flight answers across credential switches without window", async () => {
    const reqA = deferred<{ listening?: boolean; title?: string }>();
    hub.handler = () => reqA.promise;

    askPorts("m1", [3000], []);
    expect(hub.calls).toEqual(["/machines/m1/ports/3000"]);

    // Owner A resolves and populates cache.
    reqA.resolve({ listening: true, title: "Owner A Secret" });
    await flush();
    expect(portState("m1", 3000, [])).toEqual({ kind: "live", title: "Owner A Secret" });

    // Start a second probe for Owner A, then switch to Owner B before it settles.
    const reqA2 = deferred<{ listening?: boolean; title?: string }>();
    hub.handler = () => reqA2.promise;
    askPorts("m1", [4000], []);

    setPairedToken("owner-b");
    expect(portState("m1", 3000, [])).toBeUndefined();

    // Owner A's late response must not leak into Owner B's cache.
    reqA2.resolve({ listening: true, title: "Stale Owner A" });
    await flush();
    expect(portState("m1", 4000, [])).toBeUndefined();

    // Owner B can immediately probe the same port and receive its own result.
    hub.handler = () => Promise.resolve({ listening: true, title: "Owner B App" });
    askPorts("m1", [4000], []);
    await flush();
    expect(portState("m1", 4000, [])).toEqual({ kind: "live", title: "Owner B App" });
  });

  it("does not poison cache with a pre-reconnect failure arriving after hub hello", async () => {
    const preReconnect = deferred<{ listening?: boolean; title?: string }>();
    let attempt = 0;
    hub.handler = () => {
      attempt++;
      if (attempt === 1) return preReconnect.promise;
      return Promise.resolve({ listening: true, title: "Recovered" });
    };

    askPorts("m1", [8080], []);
    expect(attempt).toBe(1);

    // Hub reconnects while the pre-reconnect request is still in flight.
    onReconnect();

    // Pre-reconnect failure lands after hello: must NOT negative-cache for 20 s.
    preReconnect.reject(new Error("offline"));
    await flush();
    expect(portState("m1", 8080, [])).toBeUndefined();

    // Immediate retry must issue a fresh request instead of being blocked by negative cache.
    askPorts("m1", [8080], []);
    await flush();
    expect(attempt).toBe(2);
    expect(portState("m1", 8080, [])).toEqual({ kind: "live", title: "Recovered" });
  });

  it("preserves owner isolation and reconnect non-poisoning across seeded interleavings", async () => {
    const owners = ["owner-a", "owner-b", "owner-c"];
    const ports = [3000, 4000, 8000];

    for (let seed = 1; seed <= 24; seed++) {
      const nextInt = lcg(seed);
      let currentOwner = owners[0];
      setPairedToken(currentOwner);
      resetPortPresence();

      type Pending = {
        port: number;
        owner: string;
        gen: number;
        epoch: number;
        d: Deferred<{ listening?: boolean; title?: string }>;
      };
      const pending: Pending[] = [];
      let modelGen = 0;
      let modelEpoch = 0;
      const modelKnown = new Map<number, { owner: string; kind: "live" | "gone" | "none"; title?: string }>();

      hub.handler = (path: string) => {
        const port = Number(path.split("/").pop());
        const d = deferred<{ listening?: boolean; title?: string }>();
        pending.push({ port, owner: currentOwner, gen: modelGen, epoch: modelEpoch, d });
        return d.promise;
      };

      for (let step = 0; step < 30; step++) {
        const op = nextInt() % 6;
        if (op <= 1) {
          const port = ports[nextInt() % ports.length];
          askPorts("m1", [port], []);
        } else if (op === 2 && pending.length > 0) {
          const idx = nextInt() % pending.length;
          const req = pending.splice(idx, 1)[0];
          const live = (nextInt() % 2) === 0;
          const title = `${req.owner}:${req.port}`;
          req.d.resolve(live ? { listening: true, title } : { listening: false });
          await flush();
          if (req.gen === modelGen && req.owner === currentOwner) {
            modelKnown.set(req.port, live ? { owner: req.owner, kind: "live", title } : { owner: req.owner, kind: "gone" });
          }
        } else if (op === 3 && pending.length > 0) {
          const idx = nextInt() % pending.length;
          const req = pending.splice(idx, 1)[0];
          req.d.reject(new Error("transient"));
          await flush();
          if (req.gen === modelGen && req.owner === currentOwner && req.epoch === modelEpoch) {
            modelKnown.set(req.port, { owner: req.owner, kind: "none" });
          }
        } else if (op === 4) {
          modelEpoch++;
          for (const [p, entry] of modelKnown) {
            if (entry.kind === "none") modelKnown.delete(p);
          }
          onReconnect();
        } else {
          const nextOwner = owners[(owners.indexOf(currentOwner) + 1 + (nextInt() % 2)) % owners.length];
          currentOwner = nextOwner;
          modelGen++;
          modelEpoch++;
          modelKnown.clear();
          setPairedToken(currentOwner);
        }

        // Invariant: observed portState always matches current-owner model and never exposes another owner's title.
        for (const p of ports) {
          const got = portState("m1", p, []);
          const exp = modelKnown.get(p);
          if (!exp || exp.kind === "none") {
            expect(got).toBeUndefined();
          } else if (exp.kind === "live") {
            expect(got).toEqual({ kind: "live", title: exp.title });
          } else {
            expect(got).toEqual({ kind: "gone" });
          }
        }
      }

      // Drain remaining pending requests and verify no stale data leaks.
      while (pending.length > 0) {
        const req = pending.shift()!;
        req.d.resolve({ listening: true, title: `${req.owner}:late` });
        await flush();
        if (req.gen === modelGen && req.owner === currentOwner) {
          modelKnown.set(req.port, { owner: req.owner, kind: "live", title: `${req.owner}:late` });
        }
      }
      for (const p of ports) {
        const got = portState("m1", p, []);
        if (got?.kind === "live" && got.title) {
          expect(got.title.startsWith(`${currentOwner}:`)).toBe(true);
        }
      }
    }
  });
});
