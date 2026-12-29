// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { credentialOwner, setToken } from "../../../lib/api";
import type { AttentionReply, Capture, SpaceRecordingRow } from "../../../lib/space-entries";
type Task = Awaited<ReturnType<typeof import("../../../lib/space-entries").listAssistantTasks>>[number];
import { createPrng } from "../../../test/mbt-engine";

interface Deferred<T> {
  id: number;
  kind: "captures" | "attention" | "tasks" | "recordings";
  owner: string;
  signal?: AbortSignal;
  settled: boolean;
  resolve: (v: T) => void;
  reject: (e: Error) => void;
}

const mocks = vi.hoisted(() => ({
  pending: [] as Deferred<unknown>[],
}));

vi.mock("../../../lib/router", () => ({ navigate: vi.fn() }));
vi.mock("./SpaceRecordingsEntryPanel", () => ({
  SpaceRecordingsEntryPanel: ({ slug, onMutated }: { slug: string; onMutated?: () => void }) => (
    <div data-testid="mock-recordings-panel" data-slug={slug}>
      <button type="button" data-testid="mock-trigger-mutated" onClick={() => onMutated?.()}>
        mutate
      </button>
    </div>
  ),
}));

vi.mock("../../../lib/space-entries", async (orig) => {
  const actual = await orig<typeof import("../../../lib/space-entries")>();
  const enqueue = <T,>(kind: Deferred<T>["kind"], signal?: AbortSignal) =>
    new Promise<T>((resolve, reject) => {
      const entry: Deferred<T> = {
        id: mocks.pending.length + 1,
        kind,
        owner: credentialOwner(),
        signal,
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
      mocks.pending.push(entry as Deferred<unknown>);
    });
  return {
    ...actual,
    listCaptures: vi.fn((_status?: string, signal?: AbortSignal) => enqueue<Capture[]>("captures", signal)),
    getAttention: vi.fn((signal?: AbortSignal) => enqueue<AttentionReply>("attention", signal)),
    listAssistantTasks: vi.fn((signal?: AbortSignal) => enqueue<Task[]>("tasks", signal)),
    listRecordings: vi.fn((signal?: AbortSignal) => enqueue<SpaceRecordingRow[]>("recordings", signal)),
  };
});

import { t } from "../../../i18n";
import { SpaceEntriesSection } from "./SpaceEntriesSection";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function makeCaptures(count: number): Capture[] {
  return Array.from({ length: count }, (_, i) => ({
    id: `cap-${i}`,
    client_id: `cid-${i}`,
    created_at: "2026-12-20T10:00:00Z",
    source: "web",
    kind: "text",
    text: `Note ${i}`,
    status: "new",
    categories: [],
    tagged: true,
  }));
}

function makeTasks(slug: string, count: number): Task[] {
  return Array.from({ length: count }, (_, i) => ({
    id: `task-${slug}-${i}`,
    title: `Task ${slug} ${i}`,
    prompt: "Run",
    repeat: "daily",
    time: "09:00",
    weekdays: [],
    enabled: true,
    space: slug,
  }));
}

function makeRecordings(slug: string, count: number): SpaceRecordingRow[] {
  return Array.from({ length: count }, (_, i) => ({
    id: `rec-${slug}-${i}`,
    name: `Rec ${slug} ${i}`,
    kind: "meeting",
    space: slug,
  }));
}

function settleBatch(
  batch: Deferred<unknown>[],
  opts: { captures: number; mode: "normal" | "quiet" | "immersive" | "fragment"; tasksBySlug: Record<string, number>; recsBySlug: Record<string, number> },
) {
  for (const d of batch) {
    if (d.settled) continue;
    if (d.kind === "captures") d.resolve(makeCaptures(opts.captures));
    else if (d.kind === "attention") {
      d.resolve({
        attention: { mode: opts.mode, until: opts.mode === "normal" ? undefined : new Date(Date.now() + 3_600_000).toISOString() },
        modes: ["normal", "fragment", "immersive", "quiet"],
        can_write: true,
        max_minutes: 1440,
      });
    } else if (d.kind === "tasks") {
      const all: Task[] = [];
      for (const [slug, n] of Object.entries(opts.tasksBySlug)) all.push(...makeTasks(slug, n));
      d.resolve(all);
    } else if (d.kind === "recordings") {
      const all: SpaceRecordingRow[] = [];
      for (const [slug, n] of Object.entries(opts.recsBySlug)) all.push(...makeRecordings(slug, n));
      d.resolve(all);
    }
  }
}

describe("SpaceEntriesSection scope and credential fencing", () => {
  let host: HTMLDivElement;
  let root: Root;

  const flush = async () => {
    for (let i = 0; i < 8; i++) {
      await act(async () => {
        await Promise.resolve();
      });
    }
  };

  beforeEach(async () => {
    mocks.pending.length = 0;
    await act(async () => setToken("sec-init"));
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    document.body.innerHTML = "";
  });

  it("synchronously clears badges, closes open dialog, and aborts stale reloads on slug switch", async () => {
    await act(async () => setToken("sec-owner-a"));
    await act(async () => root.render(<SpaceEntriesSection slug="space-a" spaceTitle="Space A" />));
    await flush();

    const batchA1 = mocks.pending.slice(0, 4);
    expect(batchA1).toHaveLength(4);
    await act(async () =>
      settleBatch(batchA1, {
        captures: 3,
        mode: "quiet",
        tasksBySlug: { "space-a": 2 },
        recsBySlug: { "space-a": 4 },
      }),
    );
    await flush();

    expect(
      host.querySelector(`[aria-label="${t("space-entries.aria_recordings_count", { count: "4" })}"]`),
    ).not.toBeNull();
    // Open the recordings dialog on space-a.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="space-entry-card-recordings"]')?.click();
    });
    await flush();
    expect(document.querySelector('[data-testid="mock-recordings-panel"]')).not.toBeNull();

    // Switch to space-b: badges from space-a must disappear immediately and dialog must close.
    await act(async () => root.render(<SpaceEntriesSection slug="space-b" spaceTitle="Space B" />));
    expect(
      host.querySelector(`[aria-label="${t("space-entries.aria_recordings_count", { count: "4" })}"]`),
    ).toBeNull();
    expect(document.querySelector('[data-testid="mock-recordings-panel"]')).toBeNull();

    const batchB = mocks.pending.slice(4, 8);
    expect(batchB).toHaveLength(4);
    // Switch to space-c while space-b is still pending -> space-b's requests must be aborted.
    await act(async () => root.render(<SpaceEntriesSection slug="space-c" spaceTitle="Space C" />));
    for (const d of batchB) {
      expect(d.signal?.aborted).toBe(true);
    }

    const batchC = mocks.pending.slice(8, 12);
    await act(async () =>
      settleBatch(batchC, {
        captures: 0,
        mode: "normal",
        tasksBySlug: { "space-c": 1 },
        recsBySlug: { "space-c": 1 },
      }),
    );
    await flush();

    // Resolving stale space-b batch late must not overwrite space-c's badges.
    await act(async () =>
      settleBatch(batchB, {
        captures: 9,
        mode: "immersive",
        tasksBySlug: { "space-b": 7 },
        recsBySlug: { "space-b": 8 },
      }),
    );
    await flush();
    expect(
      host.querySelector(`[aria-label="${t("space-entries.aria_recordings_count", { count: "1" })}"]`),
    ).not.toBeNull();
    expect(
      host.querySelector(`[aria-label="${t("space-entries.aria_captures_count", { count: "9" })}"]`),
    ).toBeNull();
  });

  it("reloads across credentialOwner switches and fences out-of-order onMutated reloads", async () => {
    await act(async () => setToken("sec-cred-1"));
    await act(async () => root.render(<SpaceEntriesSection slug="space-a" spaceTitle="Space A" />));
    await flush();

    const batch1 = mocks.pending.slice(0, 4);
    await act(async () =>
      settleBatch(batch1, {
        captures: 5,
        mode: "quiet",
        tasksBySlug: { "space-a": 3 },
        recsBySlug: { "space-a": 2 },
      }),
    );
    await flush();
    expect(
      host.querySelector(`[aria-label="${t("space-entries.aria_captures_count", { count: "5" })}"]`),
    ).not.toBeNull();

    // Switch credential owner: owner 1 badges must clear immediately and new batch starts for owner 2.
    await act(async () => setToken("sec-cred-2"));
    const owner2 = credentialOwner();
    await flush();
    expect(
      host.querySelector(`[aria-label="${t("space-entries.aria_captures_count", { count: "5" })}"]`),
    ).toBeNull();
    const batch2 = mocks.pending.slice(4, 8);
    expect(batch2).toHaveLength(4);
    expect(batch2.every((d) => d.owner === owner2)).toBe(true);

    // Open dialog and trigger onMutated while batch2 is STILL in flight -> starts batch3, aborts batch2.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="space-entry-card-recordings"]')?.click();
    });
    await flush();
    await act(async () => {
      document.querySelector<HTMLButtonElement>('[data-testid="mock-trigger-mutated"]')?.click();
    });
    await flush();
    const batch3 = mocks.pending.slice(8, 12);
    expect(batch3).toHaveLength(4);
    for (const d of batch2) expect(d.signal?.aborted).toBe(true);

    // Resolve batch3 (newer), then resolve batch2 (older) late -> batch2 must NOT revert batch3's counts!
    await act(async () =>
      settleBatch(batch3, {
        captures: 1,
        mode: "normal",
        tasksBySlug: { "space-a": 1 },
        recsBySlug: { "space-a": 6 },
      }),
    );
    await flush();
    await act(async () =>
      settleBatch(batch2, {
        captures: 9,
        mode: "quiet",
        tasksBySlug: { "space-a": 9 },
        recsBySlug: { "space-a": 9 },
      }),
    );
    await flush();
    expect(
      host.querySelector(`[aria-label="${t("space-entries.aria_recordings_count", { count: "6" })}"]`),
    ).not.toBeNull();
    expect(
      host.querySelector(`[aria-label="${t("space-entries.aria_captures_count", { count: "9" })}"]`),
    ).toBeNull();
  });

  it("maintains strict (owner, slug) count isolation under bounded seeded MBT interleavings", async () => {
    const slugs = ["space-a", "space-b", "space-c"] as const;
    const tokens = ["mbt-sec-1", "mbt-sec-2"] as const;
    // Assign a distinct recording count per (tokenIndex, slugIndex) so any cross-scope leak is detectable.
    const expectedRecCount = (tokenIdx: number, slugIdx: number) => tokenIdx * 10 + slugIdx + 1;
    const seeds = [17, 43, 97, 223];
    let slugSwitches = 0;
    let ownerSwitches = 0;
    let staleBatches = 0;
    let freshBatches = 0;

    for (const seed of seeds) {
      const rng = createPrng(seed);
      mocks.pending.length = 0;
      const batches: Array<{ owner: string; tokenIdx: number; items: Deferred<unknown>[] }> = [];

      let activeSlugIdx = 0;
      let activeTokenIdx = 0;
      await act(async () => setToken(tokens[activeTokenIdx]!));
      await act(async () => root.render(<SpaceEntriesSection slug={slugs[activeSlugIdx]!} spaceTitle={slugs[activeSlugIdx]!} />));
      await flush();
      batches.push({ owner: credentialOwner(), tokenIdx: activeTokenIdx, items: mocks.pending.slice(0, 4) });
      let cursor = 4;

      const captureNewBatches = () => {
        while (mocks.pending.length - cursor >= 4) {
          const items = mocks.pending.slice(cursor, cursor + 4);
          cursor += 4;
          const owner = items[0]!.owner;
          const tokenIdx = owner === credentialOwner() ? activeTokenIdx : 1 - activeTokenIdx;
          batches.push({ owner, tokenIdx, items });
        }
      };

      for (let step = 0; step < 60; step++) {
        captureNewBatches();
        const openBatches = batches.filter((b) => b.items.some((d) => !d.settled));
        const choice = rng.int(4);
        if (choice === 0) {
          const nextSlugIdx = rng.int(slugs.length);
          if (nextSlugIdx !== activeSlugIdx) slugSwitches++;
          activeSlugIdx = nextSlugIdx;
          await act(async () => root.render(<SpaceEntriesSection slug={slugs[activeSlugIdx]!} spaceTitle={slugs[activeSlugIdx]!} />));
        } else if (choice === 1) {
          const nextTokenIdx = rng.int(tokens.length);
          if (nextTokenIdx !== activeTokenIdx) ownerSwitches++;
          activeTokenIdx = nextTokenIdx;
          await act(async () => setToken(tokens[activeTokenIdx]!));
        } else if (openBatches.length > 0) {
          const batch = rng.bool(0.35) ? openBatches[openBatches.length - 1]! : rng.pick(openBatches);
          const curOwner = credentialOwner();
          const isStale = batch.owner !== curOwner || batch.items.some((d) => d.signal?.aborted);
          const recsBySlug: Record<string, number> = {};
          for (let s = 0; s < slugs.length; s++) recsBySlug[slugs[s]!] = expectedRecCount(batch.tokenIdx, s);
          await act(async () =>
            settleBatch(batch.items, {
              captures: 0,
              mode: "normal",
              tasksBySlug: {},
              recsBySlug,
            }),
          );
          await flush();
          if (isStale) staleBatches++;
          else freshBatches++;
        }

        // Invariant: if a recordings count badge is visible, it MUST equal the active (owner, slug)'s count.
        const recCard = host.querySelector('[data-testid="space-entry-card-recordings"]');
        const badge = recCard?.querySelector("span[aria-label]");
        if (badge) {
          expect(badge.textContent?.trim()).toBe(String(expectedRecCount(activeTokenIdx, activeSlugIdx)));
        }
      }
    }

    expect(slugSwitches).toBeGreaterThan(10);
    expect(ownerSwitches).toBeGreaterThan(10);
    expect(staleBatches).toBeGreaterThan(10);
    expect(freshBatches).toBeGreaterThan(5);
  });
});
