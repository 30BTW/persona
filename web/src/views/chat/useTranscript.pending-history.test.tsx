// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ItemsEvent } from "../../lib/store";
import type { Item, ItemsPage } from "../../lib/types";
import { clearMemoryPages } from "../../lib/feed-cache";

interface Pending {
  url: string;
  resolve: (p: ItemsPage) => void;
  reject: (e: unknown) => void;
}
const calls: Pending[] = [];
const listeners = new Map<string, Set<{ items?: (e: ItemsEvent) => void; reconnected?: () => void }>>();

vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: (url: string) => new Promise((resolve, reject) => calls.push({ url, resolve, reject })),
}));
vi.mock("../../lib/store", async (orig) => ({
  ...(await orig<typeof import("../../lib/store")>()),
  listenSession: (mid: string, sid: string, h: { items?: (e: ItemsEvent) => void; reconnected?: () => void }) => {
    const k = `${mid}/${sid}`;
    let set = listeners.get(k);
    if (!set) {
      set = new Set();
      listeners.set(k, set);
    }
    set.add(h);
    return () => {
      set.delete(h);
      if (!set.size) listeners.delete(k);
    };
  },
  send: () => {},
}));

import { useTranscript, type Transcript } from "./useTranscript";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let shown: Transcript;
let readingIds: readonly string[] | undefined;

function Probe({ sid }: { sid: string }) {
  shown = useTranscript("m", sid, {
    reading: () => readingIds,
  });
  return null;
}

const render = (sid: string) => act(() => root.render(<Probe key={sid} sid={sid} />));
let views: Record<string, Transcript> = {};
function DualProbe({ sid }: { sid: string }) {
  views.a = useTranscript("m", sid);
  views.b = useTranscript("m", sid);
  return null;
}
const renderDual = (sid: string) => act(() => root.render(<DualProbe key={sid} sid={sid} />));
async function answerAt(index: number, page: ItemsPage) {
  expect(calls.length).toBeGreaterThan(index);
  const [c] = calls.splice(index, 1);
  await act(async () => {
    c.resolve(page);
    await vi.dynamicImportSettled();
  });
}
const item = (id: string, seq: number, text = id, role: Item["role"] = "assistant"): Item => ({
  id,
  seq,
  role,
  kind: "text",
  text,
});
const push = (sid: string, event: Omit<ItemsEvent, "machine_id" | "session_id">) => {
  act(() => {
    for (const h of listeners.get(`m/${sid}`) ?? []) h.items?.({ machine_id: "m", session_id: sid, ...event });
  });
};

async function answer(parts: string[], page: ItemsPage) {
  const i = calls.findIndex((c) => parts.every((p) => c.url.includes(p)));
  expect(i, `expected request matching ${parts.join(" ")}`).toBeGreaterThanOrEqual(0);
  const [c] = calls.splice(i, 1);
  await act(async () => {
    c.resolve(page);
    await vi.dynamicImportSettled();
  });
}

async function flushAsync() {
  await act(async () => {
    await vi.dynamicImportSettled();
    await Promise.resolve();
    await Promise.resolve();
  });
}

const ids = () => shown.items.map((i) => i.id);

beforeEach(() => {
  localStorage.clear();
  localStorage.setItem("persona.token", "tok");
  calls.length = 0;
  listeners.clear();
  readingIds = undefined;
  views = {};
  clearMemoryPages();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  clearMemoryPages();
  localStorage.clear();
  vi.useRealTimers();
});

describe("useTranscript pendingFrames history filtering", () => {
  it("excludes untagged live pushes buffered during a replacing window from items and coverage spans", async () => {
    vi.useFakeTimers();
    render("s-untagged-replace");
    await answer(["turns=2"], {
      history: "h1",
      has_more: false,
      to_seq: 1,
      items: [item("h1-1", 1)],
    });

    // Enter replacing window for h2.
    push("s-untagged-replace", { history: "h2", from_seq: 0, to_seq: 1, items: [] });
    expect(shown.replacing).toBe(true);

    // Untagged live push arrives while replacing (could belong to h1).
    push("s-untagged-replace", { from_seq: 1, to_seq: 5, items: [item("untagged-5", 5)] });

    // Replacement page for h2 commits at seq 1.
    await answer(["turns=2"], {
      history: "h2",
      has_more: false,
      to_seq: 1,
      items: [item("h2-1", 1)],
    });

    // The untagged frame must NOT be merged into h2 and must NOT advance covered past 1.
    expect(shown.history).toBe("h2");
    expect(shown.replacing).toBe(false);
    expect(ids()).toEqual(["h2-1"]);

    // Verify covered remained 1: a subsequent push starting at seq 3 (> 1) triggers gap-fill from after_seq=1.
    push("s-untagged-replace", { history: "h2", from_seq: 3, to_seq: 4, items: [item("h2-4", 4)] });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1500);
    });
    expect(calls.some((c) => c.url.includes("after_seq=1"))).toBe(true);
  });

  it("excludes cross-history pending frames buffered before carry-over replacement enters replacing", async () => {
    vi.useFakeTimers();
    render("s-cross-history");
    await answer(["turns=2"], {
      history: "h1",
      has_more: false,
      to_seq: 1,
      items: [item("h1-1", 1, "first")],
    });

    // Enable reading anchor so carryOver.readBack sets replacing=true and pendingHistory="h2"
    // without clearing the h1 frame buffered while reload() was already in flight.
    readingIds = ["h1-1"];
    act(() => shown.reload());

    // Live push from h1 is buffered under the reload ticket before the h2 page returns.
    push("s-cross-history", {
      history: "h1",
      from_seq: 1,
      to_seq: 5,
      items: [item("h1-stale-5", 5, "stale from h1")],
    });

    // Reload returns h2 with no overlap; carryOver calls begin("h2") -> replacing=true, pendingHistory="h2".
    await answer(["turns=2"], {
      history: "h2",
      has_more: false,
      to_seq: 1,
      items: [item("h2-1", 1, "fresh from h2")],
    });
    await flushAsync();

    // h1-stale-5 must NOT interleave into h2 or advance covered to 5.
    expect(shown.history).toBe("h2");
    expect(ids()).toEqual(["h2-1"]);

    // Subsequent push starting at seq 3 triggers gap-fill from after_seq=1 (not skipped as covered by 5).
    push("s-cross-history", { history: "h2", from_seq: 3, to_seq: 4, items: [item("h2-4", 4)] });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1500);
    });
    expect(calls.some((c) => c.url.includes("after_seq=1"))).toBe(true);
  });

  it("preserves same-history incremental pushes during replacing and advances coverage", async () => {
    vi.useFakeTimers();
    render("s-same-history-replace");
    await answer(["turns=2"], {
      history: "h1",
      has_more: false,
      to_seq: 1,
      items: [item("h1-1", 1)],
    });

    push("s-same-history-replace", { history: "h2", from_seq: 0, to_seq: 1, items: [] });
    expect(shown.replacing).toBe(true);

    // Same-history push arrives during replacing window.
    push("s-same-history-replace", {
      history: "h2",
      from_seq: 1,
      to_seq: 2,
      items: [item("h2-2", 2)],
    });

    await answer(["turns=2"], {
      history: "h2",
      has_more: false,
      to_seq: 1,
      items: [item("h2-1", 1)],
    });

    expect(shown.history).toBe("h2");
    expect(ids()).toEqual(["h2-1", "h2-2"]);

    // Coverage advanced to 2, so seq 3 attaches contiguously with no gap-fill.
    push("s-same-history-replace", { history: "h2", from_seq: 2, to_seq: 3, items: [item("h2-3", 3)] });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1500);
    });
    expect(calls).toHaveLength(0);
    expect(ids()).toEqual(["h2-1", "h2-2", "h2-3"]);
  });

  it("handles A -> B -> A history round trips without leaking B frames into A", async () => {
    vi.useFakeTimers();
    render("s-aba");
    await answer(["turns=2"], {
      history: "A",
      has_more: false,
      to_seq: 1,
      items: [item("a1", 1)],
    });

    // Rewrite A -> B, buffer a B push.
    push("s-aba", { history: "B", from_seq: 0, to_seq: 5, items: [] });
    push("s-aba", { history: "B", from_seq: 5, to_seq: 6, items: [item("b6", 6)] });
    expect(shown.replacing).toBe(true);

    // Rewrite B -> A before B settles, buffer an A push.
    push("s-aba", { history: "A", from_seq: 0, to_seq: 2, items: [] });
    push("s-aba", { history: "A", from_seq: 2, to_seq: 3, items: [item("a3", 3)] });

    // Answer the latest turns=2 request (the A rewrite read).
    const latestIdx = calls.findLastIndex((c) => c.url.includes("turns=2"));
    expect(latestIdx).toBeGreaterThanOrEqual(0);
    await answerAt(latestIdx, {
      history: "A",
      has_more: false,
      to_seq: 2,
      items: [item("a1", 1), item("a2", 2)],
    });

    expect(shown.history).toBe("A");
    expect(shown.replacing).toBe(false);
    expect(ids()).toEqual(["a1", "a2", "a3"]);

    // Settle the late superseded B response: it must not overwrite A or inflate covered to 6.
    const lateBIdx = calls.findIndex((c) => c.url.includes("turns=2"));
    expect(lateBIdx).toBeGreaterThanOrEqual(0);
    await answerAt(lateBIdx, {
      history: "B",
      has_more: false,
      to_seq: 6,
      items: [item("b6", 6)],
    });
    expect(shown.history).toBe("A");
    expect(ids()).toEqual(["a1", "a2", "a3"]);

    // Covered is 3, so next push at 3->4 attaches cleanly with no after_seq gap-fill.
    push("s-aba", { history: "A", from_seq: 3, to_seq: 4, items: [item("a4", 4)] });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1500);
    });
    expect(calls.some((c) => c.url.includes("after_seq="))).toBe(false);
    expect(ids()).toEqual(["a1", "a2", "a3", "a4"]);

    // Covered is exactly 4 (not 6 from late B): a push starting at 5 triggers gap-fill from after_seq=4.
    push("s-aba", { history: "A", from_seq: 5, to_seq: 6, items: [item("a6", 6)] });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1500);
    });
    expect(calls.some((c) => c.url.includes("after_seq=4"))).toBe(true);
  });

  it("does not resurrect untagged frames from a newer ticket on second commit in dual views", async () => {
    vi.useFakeTimers();
    renderDual("s-dual-drop");
    // Both initial reads share the session pageHub. Settle them to establish h1.
    while (calls.length > 0) {
      await answerAt(0, {
        history: "h1",
        has_more: false,
        to_seq: 1,
        items: [item("h1-1", 1)],
      });
    }
    expect(views.a.history).toBe("h1");
    expect(views.b.history).toBe("h1");

    // Start history replacement h1 -> h2: both views issue new turns=2 reads with distinct tickets (A: lower, B: higher).
    push("s-dual-drop", { history: "h2", from_seq: 0, to_seq: 1, items: [] });
    expect(calls.length).toBe(2);

    // While the higher ticket is latest, buffer an untagged push (seq 5) that could belong to h1.
    push("s-dual-drop", { from_seq: 1, to_seq: 5, items: [item("untagged-5", 5)] });

    // Lower ticket commits first with h2 at seq 1 (clears replacing=true and drains <= lower ticket).
    await answerAt(0, {
      history: "h2",
      has_more: false,
      to_seq: 1,
      items: [item("h2-1", 1)],
    });
    expect(views.a.history).toBe("h2");
    expect(views.b.history).toBe("h2");
    expect(views.a.items.map((i) => i.id)).toEqual(["h2-1"]);
    expect(views.b.items.map((i) => i.id)).toEqual(["h2-1"]);

    // Higher ticket commits second with h2 at seq 1: neither view may resurrect untagged-5.
    await answerAt(0, {
      history: "h2",
      has_more: false,
      to_seq: 1,
      items: [item("h2-1", 1)],
    });
    expect(views.a.items.map((i) => i.id)).toEqual(["h2-1"]);
    expect(views.b.items.map((i) => i.id)).toEqual(["h2-1"]);

    // Verify covered remained 1 on both views: a push at 3->4 triggers gap-fill from after_seq=1.
    push("s-dual-drop", { history: "h2", from_seq: 3, to_seq: 4, items: [item("h2-4", 4)] });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1500);
    });
    expect(calls.some((c) => c.url.includes("after_seq=1"))).toBe(true);
  });

  it("preserves legitimate same-history frames from a newer ticket across dual-view replacement commits", async () => {
    vi.useFakeTimers();
    renderDual("s-dual-keep");
    while (calls.length > 0) {
      await answerAt(0, {
        history: "h1",
        has_more: false,
        to_seq: 1,
        items: [item("h1-1", 1)],
      });
    }

    push("s-dual-keep", { history: "h2", from_seq: 0, to_seq: 1, items: [] });
    expect(calls.length).toBe(2);

    // Same-history push (h2, seq 2) and untagged push (seq 5) both arrive under the higher ticket.
    push("s-dual-keep", { history: "h2", from_seq: 1, to_seq: 2, items: [item("h2-2", 2)] });
    push("s-dual-keep", { from_seq: 1, to_seq: 5, items: [item("untagged-5", 5)] });

    // Lower ticket commits first, then higher ticket commits.
    await answerAt(0, {
      history: "h2",
      has_more: false,
      to_seq: 1,
      items: [item("h2-1", 1)],
    });
    await answerAt(0, {
      history: "h2",
      has_more: false,
      to_seq: 1,
      items: [item("h2-1", 1)],
    });

    // Only h2-2 is merged; untagged-5 is dropped.
    expect(views.a.items.map((i) => i.id)).toEqual(["h2-1", "h2-2"]);
    expect(views.b.items.map((i) => i.id)).toEqual(["h2-1", "h2-2"]);

    // Covered advanced to 2 (not 5): seq 3 attaches cleanly without gap-fill.
    push("s-dual-keep", { history: "h2", from_seq: 2, to_seq: 3, items: [item("h2-3", 3)] });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1500);
    });
    expect(calls.some((c) => c.url.includes("after_seq="))).toBe(false);
    expect(views.a.items.map((i) => i.id)).toEqual(["h2-1", "h2-2", "h2-3"]);
    expect(views.b.items.map((i) => i.id)).toEqual(["h2-1", "h2-2", "h2-3"]);
  });

  it("does not resurrect untagged frames after a rejected old-history fallback during A -> B -> A in dual views", async () => {
    vi.useFakeTimers();
    renderDual("s-dual-fallback-aba");
    while (calls.length > 0) {
      await answerAt(0, {
        history: "A",
        has_more: false,
        to_seq: 1,
        items: [item("a1", 1)],
      });
    }
    expect(views.a.history).toBe("A");
    expect(views.b.history).toBe("A");

    // Rewrite A -> B, then back B -> A so both views hold active replacing reads targeting history A.
    push("s-dual-fallback-aba", { history: "B", from_seq: 0, to_seq: 1, items: [] });
    const supersededBCount = calls.length;
    push("s-dual-fallback-aba", { history: "A", from_seq: 0, to_seq: 1, items: [] });
    // Settle the superseded B reads so their pageHub.reading signals finish cleanly.
    for (let i = 0; i < supersededBCount; i++) {
      await answerAt(0, {
        history: "B",
        has_more: false,
        to_seq: 1,
        items: [item("b1-superseded", 1)],
      });
    }
    expect(calls.length).toBe(2);

    // Under the higher ticket, buffer a valid tagged A2 push and an untagged push (seq 5).
    push("s-dual-fallback-aba", { history: "A", from_seq: 1, to_seq: 2, items: [item("a2", 2)] });
    push("s-dual-fallback-aba", { from_seq: 2, to_seq: 5, items: [item("untagged-5", 5)] });

    // Lower ticket returns a degraded fallback from old history B (rejected).
    await answerAt(0, {
      history: "B",
      fallback: true,
      partial: true,
      has_more: false,
      to_seq: 1,
      items: [item("b1-fallback", 1)],
    });

    // Higher ticket commits the authoritative A page.
    await answerAt(0, {
      history: "A",
      has_more: false,
      to_seq: 1,
      items: [item("a1", 1)],
    });

    expect(views.a.history).toBe("A");
    expect(views.b.history).toBe("A");
    expect(views.a.items.map((i) => i.id)).toEqual(["a1", "a2"]);
    expect(views.b.items.map((i) => i.id)).toEqual(["a1", "a2"]);

    // Verify covered remained 2 (not 5): a push at 4->5 triggers gap-fill from after_seq=2.
    push("s-dual-fallback-aba", { history: "A", from_seq: 4, to_seq: 5, items: [item("a5", 5)] });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1500);
    });
    expect(calls.some((c) => c.url.includes("after_seq=2"))).toBe(true);
  });

  it("stays backward compatible with older backends that omit history on pages and pushes", async () => {
    vi.useFakeTimers();
    render("s-legacy");

    // Push without history arrives while initial page (also without history) is in flight.
    push("s-legacy", { from_seq: 1, to_seq: 2, items: [item("legacy-2", 2)] });
    await answer(["turns=2"], {
      has_more: false,
      to_seq: 1,
      items: [item("legacy-1", 1)],
    });

    expect(ids()).toEqual(["legacy-1", "legacy-2"]);

    // Covered advanced to 2, so seq 3 attaches with no gap-fill.
    push("s-legacy", { from_seq: 2, to_seq: 3, items: [item("legacy-3", 3)] });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(1500);
    });
    expect(calls).toHaveLength(0);
    expect(ids()).toEqual(["legacy-1", "legacy-2", "legacy-3"]);
  });
});
