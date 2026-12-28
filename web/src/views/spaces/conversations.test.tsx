// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { credentialOwner, setToken } from "../../lib/api";
import { reset as resetStore } from "../../lib/store";
import type { Session } from "../../lib/types";
import { createPrng } from "../../test/mbt-engine";

interface PendingListReq {
  id: number;
  slug: string;
  owner: string;
  signal?: AbortSignal;
  settled: boolean;
  resolve: (value: { machine_id: string; conversations: Session[] }) => void;
  reject: (err: Error) => void;
}

const mocks = vi.hoisted(() => ({
  pending: [] as PendingListReq[],
  noted: [] as string[],
  helloHandlers: new Set<(msg: Record<string, unknown>) => void>(),
}));

vi.mock("../../lib/tracks", async (orig) => {
  const actual = await orig<typeof import("../../lib/tracks")>();
  return {
    ...actual,
    spaceConversationsBackoffMs: () => 0,
    spaceConversationsBackoffError: () => "",
    listSpaceConversations: vi.fn((slug: string, opts?: { signal?: AbortSignal }) =>
      new Promise<{ machine_id: string; conversations: Session[] }>((resolve, reject) => {
        const entry: PendingListReq = {
          id: mocks.pending.length + 1,
          slug,
          owner: credentialOwner(),
          signal: opts?.signal,
          settled: false,
          resolve: (v) => {
            entry.settled = true;
            resolve(v);
          },
          reject: (e) => {
            entry.settled = true;
            reject(e);
          },
        };
        mocks.pending.push(entry);
      }),
    ),
  };
});

vi.mock("../../lib/manager-choice", async (orig) => {
  const actual = await orig<typeof import("../../lib/manager-choice")>();
  return {
    ...actual,
    noteConversation: vi.fn((sid: string) => {
      mocks.noted.push(sid);
    }),
  };
});

vi.mock("../../lib/store", async (orig) => {
  const actual = await orig<typeof import("../../lib/store")>();
  return {
    ...actual,
    onHubEvent: vi.fn((type: string, handler: (msg: Record<string, unknown>) => void) => {
      if (type === "hello") mocks.helloHandlers.add(handler);
      return () => {
        if (type === "hello") mocks.helloHandlers.delete(handler);
      };
    }),
  };
});

import { useSpaceConversations } from "./conversations";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

interface Observed {
  slug: string;
  owner: string;
  list: Session[] | null;
  mid: string | undefined;
  error: string;
  reload: () => Promise<void>;
}

function makeSession(owner: string, slug: string, seq: number): Session {
  return {
    machine_id: `mac-${owner}-${slug}`,
    session_id: `sid-${owner}-${slug}-${seq}`,
    title: `Chat ${owner}/${slug} #${seq}`,
    space: slug,
    cwd: "/workspace",
    status: "idle",
    updated_at: "2026-12-20T10:00:00Z",
  };
}

describe("useSpaceConversations scope and credential fencing", () => {
  let host: HTMLDivElement;
  let root: Root;
  let latest: Observed | null = null;
  const snapshots: Array<{ slug: string; owner: string; list: Session[] | null; mid: string | undefined; error: string }> = [];

  function Harness({ slug }: { slug: string }) {
    const owner = credentialOwner();
    const res = useSpaceConversations(slug);
    latest = { slug, owner, ...res };
    snapshots.push({ slug, owner, list: res.list, mid: res.mid, error: res.error });
    return (
      <div
        data-slug={slug}
        data-mid={res.mid ?? ""}
        data-error={res.error}
        data-sids={(res.list ?? []).map((s) => s.session_id).join(",")}
      />
    );
  }

  const flush = async () => {
    for (let i = 0; i < 6; i++) {
      await act(async () => {
        await Promise.resolve();
      });
    }
  };

  beforeEach(async () => {
    mocks.pending.length = 0;
    mocks.noted.length = 0;
    mocks.helloHandlers.clear();
    snapshots.length = 0;
    latest = null;
    resetStore();
    await act(async () => setToken("conv-init"));
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    resetStore();
  });

  it("synchronously clears list, mid, and error on slug switch and fences ABA transitions", async () => {
    await act(async () => setToken("conv-owner-a"));
    await act(async () => root.render(<Harness slug="space-a" />));
    await flush();

    expect(mocks.pending).toHaveLength(1);
    const reqA1 = mocks.pending[0]!;
    await act(async () =>
      reqA1.resolve({
        machine_id: "mac-a",
        conversations: [makeSession(reqA1.owner, "space-a", 1)],
      }),
    );
    await flush();
    expect(latest?.mid).toBe("mac-a");
    expect(latest?.list?.map((s) => s.session_id)).toEqual([`sid-${reqA1.owner}-space-a-1`]);

    // Switch to space-b: the very first render for space-b must not expose space-a's list or mid.
    snapshots.length = 0;
    await act(async () => root.render(<Harness slug="space-b" />));
    expect(snapshots.length).toBeGreaterThan(0);
    for (const snap of snapshots) {
      if (snap.slug === "space-b") {
        expect(snap.list).toBeNull();
        expect(snap.mid).toBeUndefined();
        expect(snap.error).toBe("");
      }
    }
    expect(mocks.pending).toHaveLength(2);
    const reqB1 = mocks.pending[1]!;

    // Switch back to space-a before space-b resolves (ABA): must stay null until the fresh space-a read completes.
    snapshots.length = 0;
    await act(async () => root.render(<Harness slug="space-a" />));
    expect(latest?.list).toBeNull();
    expect(latest?.mid).toBeUndefined();
    expect(mocks.pending).toHaveLength(3);

    // Late resolution from space-b must be ignored.
    await act(async () =>
      reqB1.resolve({
        machine_id: "mac-b",
        conversations: [makeSession(reqB1.owner, "space-b", 1)],
      }),
    );
    await flush();
    expect(latest?.list).toBeNull();
    expect(latest?.mid).toBeUndefined();
  });

  it("reloads and isolates state across credentialOwner switches and ignores late owner responses", async () => {
    await act(async () => setToken("conv-owner-1"));
    const owner1 = credentialOwner();
    await act(async () => root.render(<Harness slug="space-a" />));
    await flush();

    expect(mocks.pending).toHaveLength(1);
    const req1 = mocks.pending[0]!;
    await act(async () =>
      req1.resolve({
        machine_id: "mac-1",
        conversations: [makeSession(owner1, "space-a", 1)],
      }),
    );
    await flush();
    expect(latest?.mid).toBe("mac-1");

    // Start a reload under owner 1, then switch to owner 2 before it settles.
    await act(async () => {
      void latest?.reload();
    });
    expect(mocks.pending).toHaveLength(2);
    const staleReq = mocks.pending[1]!;

    snapshots.length = 0;
    await act(async () => setToken("conv-owner-2"));
    const owner2 = credentialOwner();
    expect(owner2).not.toBe(owner1);
    await flush();

    // Must synchronously clear owner 1's data and issue a new read for owner 2.
    for (const snap of snapshots) {
      if (snap.owner === owner2) {
        expect(snap.list).toBeNull();
        expect(snap.mid).toBeUndefined();
        expect(snap.error).toBe("");
      }
    }
    expect(mocks.pending.length).toBeGreaterThanOrEqual(3);
    const reqOwner2 = mocks.pending[mocks.pending.length - 1]!;
    expect(reqOwner2.owner).toBe(owner2);

    // Resolving owner 1's in-flight request even if transport ignored abort must not leak into owner 2.
    const notedBefore = mocks.noted.length;
    await act(async () =>
      staleReq.resolve({
        machine_id: "mac-stale-1",
        conversations: [makeSession(owner1, "space-a", 99)],
      }),
    );
    await flush();
    expect(latest?.mid).toBeUndefined();
    expect(latest?.list).toBeNull();
    expect(mocks.noted.length).toBe(notedBefore);

    // Resolving owner 2's request updates owner 2 cleanly.
    await act(async () =>
      reqOwner2.resolve({
        machine_id: "mac-2",
        conversations: [makeSession(owner2, "space-a", 2)],
      }),
    );
    await flush();
    expect(latest?.mid).toBe("mac-2");
    expect(latest?.list?.map((s) => s.session_id)).toEqual([`sid-${owner2}-space-a-2`]);
  });

  it("maintains strict (owner, slug) isolation under bounded seeded MBT interleavings", async () => {
    const slugs = ["space-a", "space-b", "space-c"] as const;
    const tokens = ["mbt-conv-a", "mbt-conv-b"] as const;
    const seeds = [11, 29, 73, 197];
    let slugSwitches = 0;
    let ownerSwitches = 0;
    let staleSettled = 0;
    let freshApplied = 0;
    let reloadCount = 0;

    for (const seed of seeds) {
      const rng = createPrng(seed);
      mocks.pending.length = 0;
      snapshots.length = 0;

      let activeSlug: string = slugs[0];
      let activeToken: string = tokens[0];
      await act(async () => setToken(activeToken));
      await act(async () => root.render(<Harness slug={activeSlug} />));
      await flush();

      for (let step = 0; step < 50; step++) {
        const openReqs = mocks.pending.filter((r) => !r.settled);
        const choice = rng.int(6);
        if (choice === 0) {
          const nextSlug = rng.pick(slugs);
          if (nextSlug !== activeSlug) slugSwitches++;
          activeSlug = nextSlug;
          await act(async () => root.render(<Harness slug={activeSlug} />));
        } else if (choice === 1) {
          const nextToken = rng.pick(tokens);
          if (nextToken !== activeToken) ownerSwitches++;
          activeToken = nextToken;
          await act(async () => setToken(activeToken));
        } else if (choice === 2 && latest) {
          reloadCount++;
          await act(async () => {
            void latest!.reload();
          });
        } else if (choice === 3) {
          await act(async () => {
            for (const h of mocks.helloHandlers) h({ type: "hello" });
          });
        } else if (openReqs.length > 0) {
          const req = rng.bool(0.45) ? openReqs[openReqs.length - 1]! : rng.pick(openReqs);
          const curOwner = credentialOwner();
          const isStale = req.slug !== activeSlug || req.owner !== curOwner || Boolean(req.signal?.aborted);
          if (rng.bool(0.75)) {
            await act(async () =>
              req.resolve({
                machine_id: `mac-${req.owner}-${req.slug}`,
                conversations: [makeSession(req.owner, req.slug, req.id)],
              }),
            );
          } else {
            await act(async () => req.reject(new Error(`err-${req.owner}-${req.slug}-${req.id}`)));
          }
          await flush();
          if (isStale) staleSettled++;
          else if (latest?.mid === `mac-${req.owner}-${req.slug}`) freshApplied++;
        }

        // Invariant: observed state must never belong to a different (owner, slug).
        const curOwner = credentialOwner();
        expect(latest).not.toBeNull();
        if (latest!.mid !== undefined) {
          expect(latest!.mid).toBe(`mac-${curOwner}-${activeSlug}`);
        }
        if (latest!.list !== null) {
          for (const s of latest!.list) {
            expect(s.session_id.startsWith(`sid-${curOwner}-${activeSlug}-`)).toBe(true);
          }
        }
        if (latest!.error) {
          expect(latest!.error).toContain(`err-${curOwner}-${activeSlug}-`);
        }
      }
    }

    expect(slugSwitches).toBeGreaterThan(10);
    expect(ownerSwitches).toBeGreaterThan(10);
    expect(staleSettled).toBeGreaterThan(10);
    expect(freshApplied).toBeGreaterThan(5);
    expect(reloadCount).toBeGreaterThan(5);
  });
});
