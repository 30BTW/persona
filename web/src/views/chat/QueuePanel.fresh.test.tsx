// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";
import { exactSession } from "../../lib/runtime-session";
import type { Session } from "../../lib/types";
import { QueuePanel } from "../shell/chat/QueuePanel";

const session = {
  machine_id: "m", session_id: "s", agent: "codex", assistant: true, state: "working",
  queued: ["A", "B"], capabilities: { queue_edit: true },
} as Session;
const page = (row: Session) => Response.json({
  sessions: [row], remove: [], total: 1, has_more: false, revision: "ok",
});
const settle = () => act(() => new Promise<void>(resolve => setTimeout(resolve, 0)));

// Keep the real API deduplication in place. A detail refresh started before the click
// still has the displayed queue, even if the peer has since upgraded or replaced a row.
it.each(["upgrade", "changed", "failed", "delete", "edit", "reorder", "unmount", "switch"])("Independent fresh %s", async mode => {
  const host = document.createElement("div");
  document.body.appendChild(host);
  const root = createRoot(host);
  const reads: { signal?: AbortSignal | null; resolve: (response: Response) => void }[] = [];
  const posts: unknown[] = [];
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("fetch", (path: string, init: RequestInit) => {
    if (init.method === "POST") {
      posts.push(JSON.parse(String(init.body)));
      return Promise.resolve(Response.json({ queue: session.queued }));
    }
    if (!path.includes("/sessions?")) throw new Error("Unexpected lookup");
    return new Promise<Response>(resolve => reads.push({ signal: init.signal, resolve }));
  });
  const draw = (row: Session) => <QueuePanel session={row} draftKey="fresh" canEdit onNotify={vi.fn()} onRestoreQueued={vi.fn()} />;
  try {
    act(() => root.render(draw(session)));
    const old = exactSession("m", "s", new AbortController().signal);
    await settle();
    expect(reads).toHaveLength(1);
    const action = mode === "reorder" ? "handle" : mode === "edit" ? "edit" : "delete";
    const control = host.querySelector<HTMLElement>(`[data-queue-row] [data-queue-${action}]`)!;
    act(() => {
      if (mode === "reorder") control.dispatchEvent(new KeyboardEvent("keydown", { key: "End", bubbles: true }));
      else control.click();
    });
    await settle();
    const afterClick = reads.length;
    await act(async () => {
      reads[0].resolve(page(session));
      await old;
    });
    await settle();
    expect.soft(posts).toEqual([]);
    expect(afterClick).toBe(2);
    const cancelled = mode === "unmount" || mode === "switch";
    if (cancelled) {
      act(() => root.render(mode === "unmount" ? null : draw({ ...session, session_id: "other" })));
      expect(reads[1].signal?.aborted).toBe(true);
    }
    const latest = mode === "upgrade" ? { ...session, capabilities: { ...session.capabilities, queue_revision: "new" } }
      : mode === "changed" ? { ...session, queued: ["X", "B"] } : session;
    reads[1].resolve(mode === "failed" ? Response.json({}, { status: 500 }) : page(latest));
    await settle();
    const allowed = ["delete", "edit", "reorder"].includes(mode);
    expect(posts).toEqual(allowed ? [{ keep: mode === "reorder" ? [1, 0] : [1], expected_queue: session.queued }] : []);
    expect(reads).toHaveLength(2);
  } finally {
    act(() => root.unmount());
    host.remove();
    vi.unstubAllGlobals();
  }
});
