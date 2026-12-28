// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { credentialOwner, setToken } from "../../../lib/api";
import type { SpaceRecordingRow } from "../../../lib/space-entries";
import { createPrng } from "../../../test/mbt-engine";

interface PendingRecReq {
  id: number;
  owner: string;
  signal?: AbortSignal;
  settled: boolean;
  resolve: (rows: SpaceRecordingRow[]) => void;
  reject: (err: Error) => void;
}

const mocks = vi.hoisted(() => ({
  pending: [] as PendingRecReq[],
}));

vi.mock("../../../lib/router", () => ({ navigate: vi.fn() }));

vi.mock("../../../lib/space-entries", async (orig) => {
  const actual = await orig<typeof import("../../../lib/space-entries")>();
  return {
    ...actual,
    listRecordings: vi.fn((signal?: AbortSignal) =>
      new Promise<SpaceRecordingRow[]>((resolve, reject) => {
        const entry: PendingRecReq = {
          id: mocks.pending.length + 1,
          owner: credentialOwner(),
          signal,
          settled: false,
          resolve: (rows) => {
            entry.settled = true;
            resolve(rows);
          },
          reject: (err) => {
            entry.settled = true;
            reject(err);
          },
        };
        mocks.pending.push(entry);
      }),
    ),
  };
});

import { SpaceRecordingsEntryPanel } from "./SpaceRecordingsEntryPanel";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function makeRow(owner: string, slug: string, seq: number): SpaceRecordingRow {
  return {
    id: `rec-${owner}-${slug}-${seq}`,
    name: `Recording ${owner} ${slug} #${seq}`,
    kind: "meeting",
    space: slug,
    started_at: "2026-12-20T10:00:00Z",
    recap_state: "ready",
  };
}

describe("SpaceRecordingsEntryPanel fencing", () => {
  let host: HTMLDivElement;
  let root: Root;

  const flush = async () => {
    for (let i = 0; i < 6; i++) {
      await act(async () => {
        await Promise.resolve();
      });
    }
  };

  beforeEach(async () => {
    mocks.pending.length = 0;
    await act(async () => setToken("rec-init"));
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
  });

  it("clears stale rows synchronously on slug switch, aborts prior reads, and fences out-of-order responses", async () => {
    await act(async () => setToken("rec-owner-a"));
    const ownerA = credentialOwner();
    await act(async () => root.render(<SpaceRecordingsEntryPanel slug="space-a" spaceTitle="Space A" />));
    await flush();

    expect(mocks.pending).toHaveLength(1);
    const reqA1 = mocks.pending[0]!;
    await act(async () => reqA1.resolve([makeRow(ownerA, "space-a", 1)]));
    await flush();
    expect(host.textContent).toContain(`Recording ${ownerA} space-a #1`);

    // Switch to space-b while request is pending: space-a's rows must disappear immediately.
    await act(async () => root.render(<SpaceRecordingsEntryPanel slug="space-b" spaceTitle="Space B" />));
    expect(host.textContent).not.toContain(`Recording ${ownerA} space-a #1`);
    expect(mocks.pending).toHaveLength(2);
    const reqB1 = mocks.pending[1]!;

    // Switch to space-c while space-b is still in flight -> reqB1 must be aborted.
    await act(async () => root.render(<SpaceRecordingsEntryPanel slug="space-c" spaceTitle="Space C" />));
    expect(reqB1.signal?.aborted).toBe(true);
    expect(mocks.pending).toHaveLength(3);
    const reqC1 = mocks.pending[2]!;

    // Resolve space-c, then resolve stale space-b late: space-b must not overwrite space-c or trigger error.
    await act(async () => reqC1.resolve([makeRow(ownerA, "space-c", 3)]));
    await flush();
    expect(host.textContent).toContain(`Recording ${ownerA} space-c #3`);

    await act(async () => reqB1.reject(new Error("stale-b-error")));
    await flush();
    expect(host.querySelector('[data-testid="space-entry-error-recordings"]')).toBeNull();
    expect(host.textContent).toContain(`Recording ${ownerA} space-c #3`);
  });

  it("reloads and isolates recordings across credentialOwner switches and ignores stale owner completions", async () => {
    await act(async () => setToken("rec-cred-1"));
    const owner1 = credentialOwner();
    await act(async () => root.render(<SpaceRecordingsEntryPanel slug="space-a" spaceTitle="Space A" />));
    await flush();

    const req1 = mocks.pending[0]!;
    await act(async () => req1.resolve([makeRow(owner1, "space-a", 1)]));
    await flush();
    expect(host.textContent).toContain(`Recording ${owner1} space-a #1`);

    // Switch credential owner while staying on space-a: clears owner 1's rows and starts a fresh read for owner 2.
    await act(async () => setToken("rec-cred-2"));
    const owner2 = credentialOwner();
    await flush();
    expect(host.textContent).not.toContain(`Recording ${owner1} space-a #1`);
    expect(mocks.pending).toHaveLength(2);
    const req2 = mocks.pending[1]!;
    expect(req2.owner).toBe(owner2);

    // Switch to owner 3 before owner 2 settles; stale owner 2 completion must not bleed into owner 3.
    await act(async () => setToken("rec-cred-3"));
    const owner3 = credentialOwner();
    await flush();
    expect(req2.signal?.aborted).toBe(true);
    expect(mocks.pending).toHaveLength(3);
    const req3 = mocks.pending[2]!;
    expect(req3.owner).toBe(owner3);

    await act(async () => req2.resolve([makeRow(owner2, "space-a", 2)]));
    await flush();
    expect(host.textContent).not.toContain(`Recording ${owner2} space-a #2`);

    await act(async () => req3.resolve([makeRow(owner3, "space-a", 3)]));
    await flush();
    expect(host.textContent).toContain(`Recording ${owner3} space-a #3`);
  });

  it("preserves (owner, slug) isolation across bounded seeded MBT interleavings", async () => {
    const slugs = ["space-a", "space-b", "space-c"] as const;
    const tokens = ["mbt-rec-1", "mbt-rec-2"] as const;
    const seeds = [13, 37, 89, 211];
    let slugSwitches = 0;
    let ownerSwitches = 0;
    let staleSettled = 0;
    let freshRendered = 0;
    let retryClicks = 0;

    for (const seed of seeds) {
      const rng = createPrng(seed);
      mocks.pending.length = 0;
      let activeSlug: string = slugs[0];
      let activeToken: string = tokens[0];
      await act(async () => setToken(activeToken));
      await act(async () => root.render(<SpaceRecordingsEntryPanel slug={activeSlug} spaceTitle={activeSlug} />));
      await flush();

      for (let step = 0; step < 50; step++) {
        const openReqs = mocks.pending.filter((r) => !r.settled);
        const choice = rng.int(5);
        if (choice === 0) {
          const nextSlug = rng.pick(slugs);
          if (nextSlug !== activeSlug) slugSwitches++;
          activeSlug = nextSlug;
          await act(async () => root.render(<SpaceRecordingsEntryPanel slug={activeSlug} spaceTitle={activeSlug} />));
        } else if (choice === 1) {
          const nextToken = rng.pick(tokens);
          if (nextToken !== activeToken) ownerSwitches++;
          activeToken = nextToken;
          await act(async () => setToken(activeToken));
        } else if (choice === 2 && host.querySelector('[data-testid="space-entry-error-recordings"] button')) {
          retryClicks++;
          await act(async () => {
            host.querySelector<HTMLButtonElement>('[data-testid="space-entry-error-recordings"] button')?.click();
          });
        } else if (openReqs.length > 0) {
          const req = rng.bool(0.5) ? openReqs[openReqs.length - 1]! : rng.pick(openReqs);
          const curOwner = credentialOwner();
          const isStale = req.owner !== curOwner || Boolean(req.signal?.aborted);
          if (rng.bool(0.75)) {
            await act(async () =>
              req.resolve(slugs.map((s) => makeRow(req.owner, s, req.id))),
            );
          } else {
            await act(async () => req.reject(new Error(`rec-err-${req.id}`)));
          }
          await flush();
          if (isStale) staleSettled++;
          else if (host.textContent?.includes(`Recording ${curOwner} ${activeSlug} #${req.id}`)) freshRendered++;
        }

        const curOwner = credentialOwner();
        const renderedRows = [...host.querySelectorAll('[data-testid="space-recording-row"]')].map((el) => el.textContent ?? "");
        for (const text of renderedRows) {
          expect(text).toContain(`Recording ${curOwner} ${activeSlug} #`);
        }
      }
    }

    expect(slugSwitches).toBeGreaterThan(10);
    expect(ownerSwitches).toBeGreaterThan(10);
    expect(staleSettled).toBeGreaterThan(10);
    expect(freshRendered).toBeGreaterThan(5);
    expect(retryClicks).toBeGreaterThan(0);
  });
});
