import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError, setPairedToken } from "./api";
import {
  checkpointForPrompt, checkpointInSession, checkpointsUnreadable, checkpointsVersion, chooseCheckpointTurn, clearCheckpointSession, loadCheckpointPreview, requestCheckpoints, setCheckpointItems,
  subscribeCheckpoints, takeCheckpointTurn, watchCheckpointSession,
} from "./rewind-checkpoints";
import type { Item } from "./types";

const user = (id: string, text: string): Item => ({ id, seq: 0, role: "user", kind: "text", text });
const reply = (id: string): Item => ({ id, seq: 0, role: "assistant", kind: "text", text: "ok" });
const points = [
  { turn: 1, ref: "refs/persona/checkpoints/s/1", hash: "a", created_at: "", changed: 2 },
  { turn: 2, ref: "refs/persona/checkpoints/s/2", hash: "b", created_at: "", changed: 0 },
];

describe("checkpoint for a prompt", () => {
  const items = [user("a#0", "first"), reply("a1#0"), user("b#0", "second"), reply("b1#0"), user("c#0", "third"), reply("c1#0")];

  it("maps the state before the Nth prompt to turn N", () => {
    expect(checkpointForPrompt(items, "b#0", points)).toEqual(points[0]);
    expect(checkpointForPrompt(items, "c#0", points)).toEqual(points[1]);
  });

  it("has no checkpoint before the first prompt, or for a turn the node did not capture", () => {
    expect(checkpointForPrompt(items, "a#0", points)).toBeNull();
    expect(checkpointForPrompt(items, "c#0", points.slice(0, 1))).toBeNull();
  });

  it("counts one transcript entry once, even across its blocks", () => {
    const image: Item = { id: "b#1", seq: 0, role: "user", kind: "image", image: { mime: "image/png" } };
    const got = [user("a#0", "first"), reply("a1#0"), user("b#0", "second"), image, reply("b1#0"), user("c#0", "third")];
    expect(checkpointForPrompt(got, "c#0", points)).toEqual(points[1]);
  });
});

describe("checkpoints read on request (#36533)", () => {
  const first = [user("a#0", "first"), reply("a1#0"), user("b#0", "second"), reply("b1#0")];
  const later = [...first, user("c#0", "third"), reply("c1#0")];
  const settle = () => new Promise((resolve) => setTimeout(resolve, 0));
  const key = "m/on-request";
  afterEach(() => clearCheckpointSession(key));

  it("reads nothing until asked, then once, and again only after a new prompt", async () => {
    const load = vi.fn(async () => points);
    watchCheckpointSession(key, first, load);
    expect(load).not.toHaveBeenCalled();
    expect(checkpointInSession(key, "b#0")).toBeNull();

    requestCheckpoints(key);
    requestCheckpoints(key);
    await settle();
    expect(load).toHaveBeenCalledTimes(1);
    expect(checkpointInSession(key, "b#0")).toEqual({ turn: 1, changed: 2 });

    requestCheckpoints(key);
    await settle();
    expect(load).toHaveBeenCalledTimes(1);

    setCheckpointItems(key, later);
    expect(checkpointInSession(key, "c#0")).toEqual({ turn: 2, changed: 0 });
    requestCheckpoints(key);
    await settle();
    expect(load).toHaveBeenCalledTimes(2);
  });

  it("does not repeat a failed read before the next prompt", async () => {
    const load = vi.fn(async (): Promise<typeof points> => { throw new Error("502"); });
    watchCheckpointSession(key, first, load);
    requestCheckpoints(key);
    await settle();
    requestCheckpoints(key);
    await settle();
    expect(load).toHaveBeenCalledTimes(1);
    expect(checkpointInSession(key, "b#0")).toBeNull();
    setCheckpointItems(key, later);
    requestCheckpoints(key);
    await settle();
    expect(load).toHaveBeenCalledTimes(2);
  });

  it("tells listeners when the read lands, and drops a read the chat no longer waits for", async () => {
    let resolve: (value: typeof points) => void = () => {};
    let signal: AbortSignal | undefined;
    const load = vi.fn((s: AbortSignal) => { signal = s; return new Promise<typeof points>((r) => { resolve = r; }); });
    const heard = vi.fn();
    const stop = subscribeCheckpoints(heard);
    watchCheckpointSession(key, first, load);
    heard.mockClear();
    const before = checkpointsVersion();
    requestCheckpoints(key);
    resolve(points);
    await settle();
    expect(heard).toHaveBeenCalledTimes(1);
    expect(checkpointsVersion()).toBeGreaterThan(before);

    setCheckpointItems(key, later);
    requestCheckpoints(key);
    clearCheckpointSession(key);
    expect(signal?.aborted).toBe(true);
    resolve(points);
    await settle();
    expect(checkpointInSession(key, "c#0")).toBeNull();
    stop();
  });

  it("remembers when Git could not read the checkpoints, and forgets it once a read succeeds", async () => {
    let fail: unknown = new ApiError(409, "could not read the checkpoints", { code: "checkpoints_unreadable" });
    const load = vi.fn(async () => { if (fail) throw fail; return points; });
    watchCheckpointSession(key, first, load);
    requestCheckpoints(key);
    await settle();
    expect(checkpointsUnreadable(key)).toBe(true);
    fail = undefined;
    setCheckpointItems(key, later);
    requestCheckpoints(key);
    await settle();
    expect(checkpointsUnreadable(key)).toBe(false);
  });

  it("does not call another failure unreadable", async () => {
    watchCheckpointSession(key, first, async () => { throw new ApiError(502, "bad gateway", {}); });
    requestCheckpoints(key);
    await settle();
    expect(checkpointsUnreadable(key)).toBe(false);
  });

  it("reads nothing for a chat that was never registered (the Labs switch off)", () => {
    expect(() => requestCheckpoints("m/never")).not.toThrow();
    expect(checkpointInSession("m/never", "b#0")).toBeNull();
  });
});

describe("loadCheckpointPreview", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("returns normalized restore and remove lists from the preview endpoint", async () => {
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      expect(String(url)).toContain("/sessions/m1/s1/checkpoints/preview?turn=2");
      return new Response(JSON.stringify({
        turn: 2, ref: "refs/persona/checkpoints/s1/2", hash: "abc",
        restore_count: 1, remove_count: 1, restore_files: ["a.ts"], remove_files: ["b.ts"], limit: 50, truncated: false,
      }), { status: 200, headers: { "Content-Type": "application/json" } });
    }));
    const got = await loadCheckpointPreview("m1", "s1", 2);
    expect(got).toMatchObject({ turn: 2, restore_count: 1, remove_count: 1, restore_files: ["a.ts"], remove_files: ["b.ts"] });
  });

  it("returns null on 404 or 501 checkpoint_preview_unsupported so older hubs/nodes degrade gracefully", async () => {
    for (const [status, body] of [
      [404, { error: "not found" }],
      [501, { code: "checkpoint_preview_unsupported", error: "unsupported" }],
    ] as const) {
      vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } })));
      await expect(loadCheckpointPreview("m1", "s1", 1)).resolves.toBeNull();
    }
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

describe("rewind-checkpoints credential isolation and mid-flight reread queuing", () => {
  const flush = async () => {
    for (let i = 0; i < 6; i++) await Promise.resolve();
  };

  afterEach(() => {
    clearCheckpointSession("m/cred");
    clearCheckpointSession("m/reread");
  });

  it("aborts in-flight loads and clears sessions and pending turn across credential switches without window", async () => {
    expect(typeof window).toBe("undefined");
    setPairedToken("owner-a");
    const items = [user("a#0", "first"), reply("a1#0"), user("b#0", "second"), reply("b1#0")];
    const d = deferred<typeof points>();
    let aborted = false;
    watchCheckpointSession("m/cred", items, (signal) => {
      signal.addEventListener("abort", () => { aborted = true; });
      return d.promise;
    });
    chooseCheckpointTurn("m/cred", 1);
    requestCheckpoints("m/cred");

    setPairedToken("owner-b");
    expect(aborted).toBe(true);
    expect(takeCheckpointTurn("m/cred")).toBeUndefined();
    expect(checkpointInSession("m/cred", "b#0")).toBeNull();

    // Owner A's late resolution must not repopulate Owner B's session.
    d.resolve(points);
    await flush();
    expect(checkpointInSession("m/cred", "b#0")).toBeNull();
  });

  it("queues a follow-up read when requestCheckpoints is called for newer prompts while an older read is in flight", async () => {
    setPairedToken("owner-a");
    const first = [user("a#0", "first"), reply("a1#0"), user("b#0", "second"), reply("b1#0")];
    const later = [...first, user("c#0", "third"), reply("c1#0")];
    const d1 = deferred<typeof points>();
    const d2 = deferred<typeof points>();
    let calls = 0;
    watchCheckpointSession("m/reread", first, () => {
      calls++;
      return calls === 1 ? d1.promise : d2.promise;
    });

    requestCheckpoints("m/reread");
    expect(calls).toBe(1);

    // A third prompt arrives and the user opens the menu while read #1 is still in flight.
    setCheckpointItems("m/reread", later);
    requestCheckpoints("m/reread");
    expect(calls).toBe(1);

    // Once read #1 finishes with only turn 1, the queued reread must immediately launch to cover turn 2.
    d1.resolve(points.slice(0, 1));
    await flush();
    expect(calls).toBe(2);

    d2.resolve(points);
    await flush();
    expect(checkpointInSession("m/reread", "c#0")).toEqual({ turn: 2, changed: 0 });
  });

  it("preserves owner isolation and mid-flight reread convergence across 24 seeded interleavings", async () => {
    const owners = ["owner-a", "owner-b", "owner-c"];
    const baseItems = [user("a#0", "first"), reply("a1#0"), user("b#0", "second"), reply("b1#0")];

    for (let seed = 1; seed <= 24; seed++) {
      const nextInt = lcg(seed);
      let currentOwner = owners[0];
      setPairedToken(currentOwner);
      clearCheckpointSession("m/mbt");

      type Flight = {
        owner: string;
        gen: number;
        aborted: boolean;
        d: Deferred<typeof points>;
      };
      const flights: Flight[] = [];
      let modelGen = 0;
      let promptCount = 2;
      let registered = false;

      const register = () => {
        promptCount = 2;
        registered = true;
        const genAtReg = modelGen;
        const ownerAtReg = currentOwner;
        watchCheckpointSession("m/mbt", baseItems, (signal) => {
          const flight: Flight = { owner: ownerAtReg, gen: genAtReg, aborted: signal.aborted, d: deferred() };
          signal.addEventListener("abort", () => { flight.aborted = true; });
          flights.push(flight);
          return flight.d.promise;
        });
      };

      for (let step = 0; step < 30; step++) {
        const op = nextInt() % 6;
        if (op === 0) {
          register();
        } else if (op === 1 && registered) {
          promptCount++;
          const nextItems = Array.from({ length: promptCount }, (_, i) => [user(`u${i}#0`, `p${i}`), reply(`r${i}#0`)]).flat();
          setCheckpointItems("m/mbt", nextItems);
        } else if (op === 2) {
          requestCheckpoints("m/mbt");
        } else if (op === 3 && flights.length > 0) {
          const flight = flights.splice(nextInt() % flights.length, 1)[0];
          const ownerNum = owners.indexOf(flight.owner) + 1;
          flight.d.resolve([{ turn: 1, ref: `ref-${flight.owner}`, hash: "h", created_at: "", changed: ownerNum * 10 }]);
          await flush();
        } else if (op === 4) {
          chooseCheckpointTurn("m/mbt", owners.indexOf(currentOwner) + 1);
        } else {
          currentOwner = owners[(owners.indexOf(currentOwner) + 1 + (nextInt() % 2)) % owners.length];
          modelGen++;
          registered = false;
          setPairedToken(currentOwner);
          // Every prior flight must be aborted on credential switch.
          for (const f of flights) expect(f.aborted).toBe(true);
          expect(takeCheckpointTurn("m/mbt")).toBeUndefined();
          expect(checkpointInSession("m/mbt", "u1#0")).toBeNull();
          expect(checkpointInSession("m/mbt", "b#0")).toBeNull();
        }

        // Invariant: any visible checkpoint belongs exclusively to currentOwner.
        const cp = checkpointInSession("m/mbt", "b#0") ?? checkpointInSession("m/mbt", "u1#0");
        if (cp) {
          expect(cp.changed).toBe((owners.indexOf(currentOwner) + 1) * 10);
        }
      }

      while (flights.length > 0) {
        const flight = flights.shift()!;
        const ownerNum = owners.indexOf(flight.owner) + 1;
        flight.d.resolve([{ turn: 1, ref: `ref-${flight.owner}`, hash: "h", created_at: "", changed: ownerNum * 10 }]);
        await flush();
      }
      const cp = checkpointInSession("m/mbt", "b#0") ?? checkpointInSession("m/mbt", "u1#0");
      if (cp) {
        expect(cp.changed).toBe((owners.indexOf(currentOwner) + 1) * 10);
      }
      clearCheckpointSession("m/mbt");
    }
  });
});
