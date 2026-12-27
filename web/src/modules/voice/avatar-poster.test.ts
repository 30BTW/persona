// The avatar poster loader (docs/assistant/voice.md 5.13 "Poster"): which fetch's answer it takes, what it keeps for
// the next call, and when it lets a picture's object URL go.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { AvatarPosterLoader, RELEASE_AFTER_MS, resetAvatarPosterCache, type AvatarPosterFetch } from "./avatar-poster";

function deferred<T>() {
  let resolve!: (v: T) => void;
  const promise = new Promise<T>((r) => (resolve = r));
  return { promise, resolve };
}

const flush = async () => {
  for (let i = 0; i < 10; i++) await Promise.resolve();
};

/** A loader whose fetches and decodes each wait until the test answers them. */
function harness(cacheKey?: string) {
  const fetches: ReturnType<typeof deferred<AvatarPosterFetch | null>>[] = [];
  const decodes: { version: string; done: () => void }[] = [];
  const released: string[] = [];
  const loader = new AvatarPosterLoader({
    cacheKey,
    fetchPoster: () => {
      const d = deferred<AvatarPosterFetch | null>();
      fetches.push(d);
      return d.promise;
    },
    decode: async (blob) => {
      const version = await blob.text();
      const gate = deferred<void>();
      decodes.push({ version, done: () => gate.resolve() });
      await gate.promise;
      return { url: `blob:${version}`, backdrop: `rgb(${version.length}, 0, 0)`, release: () => released.push(version) };
    },
    onChange: () => {},
  });
  /** The hub answers fetch i with poster `version` (null: none). */
  const answer = async (i: number, version: string | null) => {
    fetches[i]!.resolve(version ? { blob: new Blob([version]), version } : null);
    await flush();
  };
  /** Decode j finishes. */
  const decoded = async (j: number) => {
    decodes[j]!.done();
    await flush();
  };
  return { loader, fetches, decodes, released, answer, decoded };
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout"] });
  resetAvatarPosterCache();
});
afterEach(() => {
  resetAvatarPosterCache();
  vi.useRealTimers();
});

describe("AvatarPosterLoader", () => {
  it("takes only the newest fetch's answer: an older one that comes last never replaces it, and its picture goes at once", async () => {
    const h = harness("voice");
    h.loader.want("p1");
    h.loader.want("p22");
    expect(h.fetches).toHaveLength(2);

    // p22 first, then the slower p1: p22 stays; p1 is not even decoded.
    await h.answer(1, "p22");
    await h.decoded(0);
    expect(h.loader.getSnapshot().avatarPoster).toBe("blob:p22");
    await h.answer(0, "p1");
    expect(h.decodes.map((d) => d.version)).toEqual(["p22"]);
    expect(h.loader.getSnapshot().avatarPoster).toBe("blob:p22");

    // A decode under way when a newer version is asked for: its picture is let go at once, never shown or kept.
    h.loader.want("p333");
    await h.answer(2, "p333");
    h.loader.want("p4444");
    await h.decoded(1);
    expect(h.released).toEqual(["p333"]);
    expect(h.loader.getSnapshot().avatarPoster).toBe("blob:p22");
    await h.answer(3, "p4444");
    await h.decoded(2);
    expect(h.loader.getSnapshot().avatarPoster).toBe("blob:p4444");
    // And the next call starts from the newest.
    const next = new AvatarPosterLoader({ cacheKey: "voice", fetchPoster: async () => null, onChange: () => {} });
    next.want("p4444");
    expect(next.getSnapshot().avatarPoster).toBe("blob:p4444");
  });

  it("does not bring back a poster whose answer comes after the call was told there is none", async () => {
    const h = harness("voice");
    h.loader.want("p1");
    h.loader.want(null);
    await h.answer(0, "p1");
    expect(h.decodes).toHaveLength(0);
    expect(h.loader.getSnapshot().avatarPosterState).toBe("none");
    const next = harness("voice");
    next.loader.want("p1");
    expect(next.loader.getSnapshot().avatarPosterState).toBe("loading");
  });

  it("asks once when the hub already has a newer poster than the call was told of", async () => {
    const h = harness();
    h.loader.want("p1");
    await h.answer(0, "p22"); // the hub's ETag names p22
    await h.decoded(0);
    expect(h.loader.getSnapshot().avatarPoster).toBe("blob:p22");
    expect(h.fetches).toHaveLength(1);
    h.loader.want("p22"); // the call's next avatar frame names it
    expect(h.fetches).toHaveLength(1);
  });

  it("lets the picture a failed version replaces go, with or without a kept one", async () => {
    for (const key of [undefined, "voice"]) {
      resetAvatarPosterCache();
      const h = harness(key);
      h.loader.want("p1");
      await h.answer(0, "p1");
      await h.decoded(0);
      h.loader.want("p22");
      await h.answer(1, null); // the hub has no poster (404)
      expect(h.loader.getSnapshot().avatarPosterState).toBe("failed");
      vi.advanceTimersByTime(RELEASE_AFTER_MS);
      expect(h.released).toEqual(["p1"]);
      if (key) {
        const next = harness(key);
        next.loader.want("p1");
        expect(next.loader.getSnapshot().avatarPosterState).toBe("loading");
      }
    }
  });

  it("keeps the poster for the next call when a call ends, and forgets it when the extension has none any more", async () => {
    const a = harness("voice");
    a.loader.want("p1");
    await a.answer(0, "p1");
    await a.decoded(0);
    a.loader.end();
    expect(a.loader.getSnapshot().avatarPosterState).toBe("none");

    const b = harness("voice");
    b.loader.want("p1");
    expect(b.loader.getSnapshot().avatarPoster).toBe("blob:p1"); // at once, no fetch
    expect(b.fetches).toHaveLength(0);
    b.loader.want(null); // an avatar frame without a poster
    vi.advanceTimersByTime(RELEASE_AFTER_MS);
    expect(a.released).toEqual(["p1"]);

    const c = harness("voice");
    c.loader.want("p1");
    expect(c.loader.getSnapshot().avatarPosterState).toBe("loading");
  });

  it("falls back to the call's own avatar when the page cannot show the poster", async () => {
    const h = harness("voice");
    h.loader.want("p1");
    await h.answer(0, "p1");
    await h.decoded(0);
    h.loader.broken("blob:other"); // not the shown one: nothing
    expect(h.loader.getSnapshot().avatarPosterState).toBe("ready");
    h.loader.broken("blob:p1");
    expect(h.loader.getSnapshot().avatarPosterState).toBe("failed");
    vi.advanceTimersByTime(RELEASE_AFTER_MS);
    expect(h.released).toEqual(["p1"]);
    const next = harness("voice");
    next.loader.want("p1");
    expect(next.loader.getSnapshot().avatarPosterState).toBe("loading");
  });

  it("cancels a superseded in-flight fetch when want() returns to an already loaded or failed version", async () => {
    // 1. Loaded "p1" -> start fetching "p2" -> revert to "p1" before "p2" resolves: "p2" must never overwrite "p1".
    const h1 = harness("voice");
    h1.loader.want("p1");
    await h1.answer(0, "p1");
    await h1.decoded(0);
    expect(h1.loader.getSnapshot().avatarPoster).toBe("blob:p1");

    h1.loader.want("p2");
    expect(h1.fetches).toHaveLength(2);
    h1.loader.want("p1"); // already loaded: must still cancel the in-flight "p2" fetch
    await h1.answer(1, "p2");
    expect(h1.decodes.map((d) => d.version)).toEqual(["p1"]);
    expect(h1.loader.getSnapshot().avatarPoster).toBe("blob:p1");

    // 2. Failed "p1" -> start fetching "p2" -> revert to "p1" before "p2" resolves: must stay failed, never install "p2".
    resetAvatarPosterCache();
    const h2 = harness("voice");
    h2.loader.want("p1");
    await h2.answer(0, null);
    expect(h2.loader.getSnapshot().avatarPosterState).toBe("failed");

    h2.loader.want("p2");
    expect(h2.fetches).toHaveLength(2);
    h2.loader.want("p1"); // already failed: must cancel the in-flight "p2" fetch
    await h2.answer(1, "p2");
    expect(h2.decodes).toHaveLength(0);
    expect(h2.loader.getSnapshot().avatarPosterState).toBe("failed");
    expect(h2.loader.getSnapshot().avatarPoster).toBeNull();
  });

  it("preserves wanted-version consistency across bounded seeded want/fetch/decode/end interleavings", async () => {
    const versions = [null, "p1", "p2", "p3"] as const;
    for (let seed = 1; seed <= 40; seed++) {
      resetAvatarPosterCache();
      let s = seed >>> 0;
      const rand = () => {
        s = (Math.imul(s, 1664525) + 1013904223) >>> 0;
        return s;
      };
      const h = harness(`voice-${seed}`);
      const answered = new Set<number>();
      const finishedDecodes = new Set<number>();
      let wanted: string | null = null;
      let loadedVersion: string | null = null;

      for (let step = 0; step < 20; step++) {
        const op = rand() % 5;
        if (op === 0) {
          const next = versions[rand() % versions.length]!;
          wanted = next;
          if (next === null) loadedVersion = null;
          h.loader.want(next);
        } else if (op === 1 && h.fetches.length > answered.size) {
          const pendingIdx = [...h.fetches.keys()].filter((i) => !answered.has(i));
          const idx = pendingIdx[rand() % pendingIdx.length]!;
          answered.add(idx);
          const ans = rand() % 4 === 0 ? null : versions[1 + (rand() % 3)]!;
          await h.answer(idx, ans);
        } else if (op === 2 && h.decodes.length > finishedDecodes.size) {
          const pendingIdx = [...h.decodes.keys()].filter((i) => !finishedDecodes.has(i));
          const idx = pendingIdx[rand() % pendingIdx.length]!;
          finishedDecodes.add(idx);
          await h.decoded(idx);
        } else if (op === 3) {
          wanted = null;
          h.loader.end();
        } else if (op === 4) {
          const cur = h.loader.getSnapshot().avatarPoster;
          if (cur) {
            h.loader.broken(cur);
            loadedVersion = null;
          }
        }

        const snap = h.loader.getSnapshot();
        if (wanted === null) {
          expect(snap.avatarPosterState).toBe("none");
          expect(snap.avatarPoster).toBeNull();
        } else if (loadedVersion === wanted && snap.avatarPoster !== null) {
          expect(snap.avatarPoster).toBe(`blob:${wanted}`);
        }
        if (snap.avatarPoster?.startsWith("blob:")) {
          loadedVersion = snap.avatarPoster.slice("blob:".length);
        } else if (snap.avatarPosterState === "failed") {
          loadedVersion = null;
        }
      }
    }
  });
});
