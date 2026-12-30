// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { storedKeyAlias } from "../../lib/compatibility";
import { setToken } from "../../lib/api";
import { runMbtAsync, type AsyncMbtModel, type Prng } from "../../test/mbt-engine";
import { AvatarPosterLoader, resetAvatarPosterCache, type AvatarPosterFetch } from "./avatar-poster";

interface Deferred<T> {
  promise: Promise<T>;
  resolve: (v: T) => void;
  reject: (err: unknown) => void;
}

function deferred<T>(): Deferred<T> {
  let resolve!: (v: T) => void;
  let reject!: (err: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

const blobTags = new WeakMap<Blob, string>();
const makeBlob = (tag: string): Blob => {
  const b = new Blob([tag]);
  blobTags.set(b, tag);
  return b;
};
const readTag = (b: Blob): string => blobTags.get(b) ?? "";

const flush = async () => {
  for (let i = 0; i < 8; i++) await Promise.resolve();
};

function switchCredentialViaStorage(nextToken: string): void {
  const prev = localStorage.getItem("persona.token");
  localStorage.setItem("persona.token", nextToken);
  localStorage.setItem(storedKeyAlias("persona.token")!, nextToken);
  window.dispatchEvent(
    new StorageEvent("storage", {
      key: "persona.token",
      oldValue: prev,
      newValue: nextToken,
      storageArea: localStorage,
    }),
  );
}

let tokSeq = 0;
const switchOwner = (label: string, crossTab = false) => {
  const tok = `poster-${label}-${++tokSeq}`;
  if (crossTab) switchCredentialViaStorage(tok);
  else setToken(tok);
};

beforeEach(() => {
  localStorage.clear();
  resetAvatarPosterCache();
  switchOwner("owner-a");
});

afterEach(() => {
  resetAvatarPosterCache();
  localStorage.clear();
  vi.restoreAllMocks();
});

describe("AvatarPosterLoader credential fencing", () => {
  it("clears cached posters on credential switch so a new owner never inherits the prior owner's portrait", async () => {
    const released: string[] = [];
    let onChangeCount = 0;
    const loaderA = new AvatarPosterLoader({
      cacheKey: "voice-ext",
      fetchPoster: async () => ({ blob: makeBlob("owner-a-v1"), version: "v1" }),
      decode: async (blob) => {
        const tag = readTag(blob);
        return { url: `blob:${tag}`, backdrop: "rgb(10, 20, 30)", release: () => released.push(tag) };
      },
      onChange: () => {
        onChangeCount += 1;
      },
    });

    loaderA.want("v1");
    await flush();
    expect(loaderA.getSnapshot()).toEqual({
      avatarPosterState: "ready",
      avatarPoster: "blob:owner-a-v1",
      avatarPosterBackdrop: "rgb(10, 20, 30)",
    });

    // Switch credentials (cross-tab storage event): Owner A's active loader and module cache must clear immediately.
    const changesBefore = onChangeCount;
    switchOwner("owner-b", true);
    expect(loaderA.getSnapshot()).toEqual({
      avatarPosterState: "none",
      avatarPoster: null,
      avatarPosterBackdrop: null,
    });
    expect(loaderA.backdrop()).toBeNull();
    expect(released).toEqual(["owner-a-v1"]);
    expect(onChangeCount).toBeGreaterThan(changesBefore);

    // Owner B constructing a new loader with the exact same cacheKey must NOT receive Owner A's portrait.
    const fetchB = deferred<AvatarPosterFetch | null>();
    const loaderB = new AvatarPosterLoader({
      cacheKey: "voice-ext",
      fetchPoster: () => fetchB.promise,
      decode: async (blob) => {
        const tag = readTag(blob);
        return { url: `blob:${tag}`, backdrop: "rgb(40, 50, 60)", release: () => released.push(tag) };
      },
      onChange: () => {},
    });
    loaderB.want("v1");
    expect(loaderB.getSnapshot()).toEqual({
      avatarPosterState: "loading",
      avatarPoster: null,
      avatarPosterBackdrop: null,
    });

    fetchB.resolve({ blob: makeBlob("owner-b-v1"), version: "v1" });
    await flush();
    expect(loaderB.getSnapshot().avatarPoster).toBe("blob:owner-b-v1");
    loaderB.end();
  });

  it("drops and releases stale in-flight poster fetch and decode settlements after a credential switch", async () => {
    const fetchA = deferred<AvatarPosterFetch | null>();
    const decodeGateA = deferred<void>();
    const released: string[] = [];
    let decodeCalls = 0;

    const loaderA = new AvatarPosterLoader({
      cacheKey: "voice-ext",
      fetchPoster: () => fetchA.promise,
      decode: async (blob) => {
        decodeCalls += 1;
        const tag = readTag(blob);
        await decodeGateA.promise;
        return { url: `blob:${tag}`, backdrop: "rgb(1, 2, 3)", release: () => released.push(tag) };
      },
      onChange: () => {},
    });

    // 1. In-flight decode when credentials switch: decoded URL must be released immediately and never cached.
    loaderA.want("v1");
    fetchA.resolve({ blob: makeBlob("owner-a-decode"), version: "v1" });
    await flush();
    expect(decodeCalls).toBe(1);

    switchOwner("owner-b");
    decodeGateA.resolve();
    await flush();
    expect(released).toEqual(["owner-a-decode"]);
    expect(loaderA.getSnapshot().avatarPoster).toBeNull();

    // 2. In-flight fetch when credentials switch: fetch settling late must not even start decoding or populate cache.
    const fetchB = deferred<AvatarPosterFetch | null>();
    let decodeCallsB = 0;
    const loaderB = new AvatarPosterLoader({
      cacheKey: "voice-ext",
      fetchPoster: () => fetchB.promise,
      decode: async (blob) => {
        decodeCallsB += 1;
        const tag = readTag(blob);
        return { url: `blob:${tag}`, backdrop: "rgb(4, 5, 6)", release: () => released.push(tag) };
      },
      onChange: () => {},
    });
    loaderB.want("v2");
    switchOwner("owner-c");
    fetchB.resolve({ blob: makeBlob("owner-b-late"), version: "v2" });
    await flush();
    expect(decodeCallsB).toBe(0);

    // Owner C starts fresh with empty cache.
    const loaderC = new AvatarPosterLoader({
      cacheKey: "voice-ext",
      fetchPoster: () => new Promise(() => {}),
      onChange: () => {},
    });
    loaderC.want("v2");
    expect(loaderC.getSnapshot().avatarPosterState).toBe("loading");
    expect(loaderC.getSnapshot().avatarPoster).toBeNull();
    loaderC.end();
  });

  it("MBT: preserves strict credential isolation and single-release cleanup across bounded seeded interleavings", async () => {
    interface PendingFetch {
      id: number;
      owner: string;
      version: string;
      d: Deferred<AvatarPosterFetch | null>;
    }
    interface PendingDecode {
      id: number;
      owner: string;
      tag: string;
      d: Deferred<void>;
    }
    type Action =
      | { kind: "switchOwner"; crossTab: boolean }
      | { kind: "newLoader" }
      | { kind: "want"; version: string | null }
      | { kind: "settleFetch"; id: number; ok: boolean }
      | { kind: "settleDecode"; id: number; ok: boolean };

    const cov = {
      switchWithPendingFetch: 0,
      switchWithPendingDecode: 0,
      switchWithCachedPoster: 0,
      staleFetchDropped: 0,
      staleDecodeReleased: 0,
      freshPosterCommitted: 0,
      crossTabSwitches: 0,
    };

    const runSeed = async (seed: number, steps: number) => {
      resetAvatarPosterCache();
      let ownerIdx = 1;
      let owner = `mbt-s${seed}-o${ownerIdx}`;
      let nextId = 1;
      const fetches = new Map<number, PendingFetch>();
      const decodes = new Map<number, PendingDecode>();
      const releaseCounts = new Map<string, number>();
      let activeLoader: AvatarPosterLoader | null = null;
      let activeHasCache = false;
      const loaders: AvatarPosterLoader[] = [];

      const makeLoader = (forOwner: string) => {
        const loader = new AvatarPosterLoader({
          cacheKey: "shared-ext",
          fetchPoster: () => {
            const id = nextId++;
            const d = deferred<AvatarPosterFetch | null>();
            fetches.set(id, { id, owner: forOwner, version: `v${(id % 3) + 1}`, d });
            return d.promise;
          },
          decode: async (blob) => {
            const tag = readTag(blob);
            const id = nextId++;
            const d = deferred<void>();
            decodes.set(id, { id, owner: forOwner, tag, d });
            await d.promise;
            return {
              url: `blob:${tag}`,
              backdrop: "rgb(12, 34, 56)",
              release: () => {
                releaseCounts.set(tag, (releaseCounts.get(tag) ?? 0) + 1);
              },
            };
          },
          onChange: () => {},
        });
        loaders.push(loader);
        return loader;
      };

      interface ModelState {
        owner: string;
      }

      const model: AsyncMbtModel<ModelState, Action, { poster: string | null; doubleReleases: number }> = {
        name: "avatar-poster-credential-fencing",
        initial() {
          switchOwner(owner);
          activeLoader = makeLoader(owner);
          activeLoader.want("v1");
          return { owner };
        },
        actions(_state: ModelState, rng: Prng): readonly Action[] {
          const choices: Action[] = [
            { kind: "switchOwner", crossTab: rng.bool(0.4) },
            { kind: "newLoader" },
            { kind: "want", version: rng.pick(["v1", "v2", "v3", null]) },
          ];
          if (fetches.size > 0) {
            const picked = rng.pick([...fetches.values()]);
            choices.push({ kind: "settleFetch", id: picked.id, ok: rng.bool(0.8) });
          }
          if (decodes.size > 0) {
            const picked = rng.pick([...decodes.values()]);
            choices.push({ kind: "settleDecode", id: picked.id, ok: rng.bool(0.85) });
          }
          return choices;
        },
        async step(_state: ModelState, action: Action) {
          switch (action.kind) {
            case "switchOwner": {
              if ([...fetches.values()].some((f) => f.owner === owner)) cov.switchWithPendingFetch += 1;
              if ([...decodes.values()].some((d) => d.owner === owner)) cov.switchWithPendingDecode += 1;
              if (activeHasCache) cov.switchWithCachedPoster += 1;
              if (action.crossTab) cov.crossTabSwitches += 1;
              ownerIdx += 1;
              owner = `mbt-s${seed}-o${ownerIdx}`;
              activeHasCache = false;
              switchOwner(owner, action.crossTab);
              await flush();
              activeLoader = makeLoader(owner);
              activeLoader.want("v1");
              break;
            }
            case "newLoader": {
              activeLoader?.end();
              activeLoader = makeLoader(owner);
              activeLoader.want("v1");
              break;
            }
            case "want": {
              activeLoader?.want(action.version);
              break;
            }
            case "settleFetch": {
              const req = fetches.get(action.id)!;
              fetches.delete(action.id);
              const tag = `${req.owner}:${req.version}:${req.id}`;
              if (action.ok) req.d.resolve({ blob: makeBlob(tag), version: req.version });
              else req.d.resolve(null);
              await flush();
              if (req.owner !== owner) cov.staleFetchDropped += 1;
              break;
            }
            case "settleDecode": {
              const req = decodes.get(action.id)!;
              decodes.delete(action.id);
              if (action.ok) req.d.resolve();
              else req.d.reject(new Error("decode failed"));
              await flush();
              if (req.owner !== owner) {
                if (action.ok) cov.staleDecodeReleased += 1;
              } else if (action.ok && activeLoader?.getSnapshot().avatarPoster === `blob:${req.tag}`) {
                cov.freshPosterCommitted += 1;
                activeHasCache = true;
              }
              break;
            }
          }
          const poster = activeLoader?.getSnapshot().avatarPoster ?? null;
          const doubleReleases = [...releaseCounts.values()].filter((n) => n > 1).length;
          return { state: { owner }, observed: { poster, doubleReleases } };
        },
        invariants({ stateAfter, observed }) {
          const errs: string[] = [];
          if (observed.poster !== null && !observed.poster.startsWith(`blob:${stateAfter.owner}:`)) {
            errs.push(`foreign poster ${observed.poster} leaked into active owner ${stateAfter.owner}`);
          }
          if (observed.doubleReleases > 0) {
            errs.push(`poster object URL released more than once (${observed.doubleReleases})`);
          }
          return errs;
        },
      };

      const res = await runMbtAsync(model, seed, { steps });
      for (const l of loaders) l.end();
      expect(res.ok, res.violation ? JSON.stringify(res.violation) : undefined).toBe(true);
    };

    for (let seed = 1; seed <= 30; seed++) {
      await runSeed(seed, 25);
    }

    expect(cov.switchWithPendingFetch).toBeGreaterThan(0);
    expect(cov.switchWithPendingDecode).toBeGreaterThan(0);
    expect(cov.switchWithCachedPoster).toBeGreaterThan(0);
    expect(cov.staleFetchDropped).toBeGreaterThan(0);
    expect(cov.staleDecodeReleased).toBeGreaterThan(0);
    expect(cov.freshPosterCommitted).toBeGreaterThan(0);
    expect(cov.crossTabSwitches).toBeGreaterThan(0);
  });
});
