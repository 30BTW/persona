// @vitest-environment jsdom
// Regression for #42155: TaskPanel must keep ChatView mounted (and never flash TaskOverview / TaskPanelDetails)
// when a Core summary list row has no agents (archived/unlisted session) and detail.loading flips false -> true -> false.
import { act, useEffect } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const counts = vi.hoisted(() => ({
  chatMounts: 0,
  chatUnmounts: 0,
  detailsMounts: 0,
}));

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  globalThis.IntersectionObserver ??= class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } } as unknown as typeof IntersectionObserver;
  window.matchMedia ??= ((query: string) => ({
    matches: false, media: query, onchange: null,
    addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

vi.mock("./TaskPanelDetails", () => ({
  default: function MockTaskPanelDetails() {
    useEffect(() => {
      counts.detailsMounts += 1;
    }, []);
    return <div data-testid="mock-task-panel-details" />;
  },
}));

vi.mock("../chat/SwarmBoardSlot", () => ({
  SwarmBoardSlot: () => null,
}));

import { applyCompleteSessions, getState, putTodo, reset, updateTodoCache } from "../../lib/store";
import { taskSummaryToTodo } from "../../lib/todo-domain-wire";
import { todoReadsChanged } from "../../lib/todo-read-changes";
import type { TaskDetailRow, TaskSummary } from "../../features/tasks/types";
import { ChatSurfaceProvider } from "../chat/chat-surface";
import { TaskPanel } from "./TaskPanel";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const at = "2026-12-30T08:00:00Z";
const todoId = "task-archived-agent";
const manager = "default";
const archivedAgent = {
  machine_id: "machine-1",
  session_id: "session-archived-1",
  linked_at: at,
  title: "Archived worker",
};

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((res) => { resolve = res; });
  return { promise, resolve };
}

function StubChatView({ mid, sid }: { mid: string; sid: string }) {
  useEffect(() => {
    counts.chatMounts += 1;
    return () => { counts.chatUnmounts += 1; };
  }, []);
  return <div data-testid="stub-chat-view" data-target={`${mid}/${sid}`} />;
}

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  counts.chatMounts = 0;
  counts.chatUnmounts = 0;
  counts.detailsMounts = 0;
  reset();
  getState().features = ["tasks_contracts_v1"];
  applyCompleteSessions([]);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  reset();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("TaskPanel detail refresh mount stability", () => {
  it("keeps ChatView mounted without flashing TaskOverview while an open Core summary detail reloads (false -> true -> false)", async () => {
    const summary = taskSummaryToTodo({
      id: todoId,
      manager,
      title: "Open task with unlisted agent",
      phase: "working",
      updated_at: at,
      state_revision: 1,
    } as TaskSummary);
    expect(summary.core_summary).toBe(true);
    expect(summary.agents).toBeUndefined();
    putTodo(summary, true);

    const detailRow: TaskDetailRow = {
      id: todoId as TaskDetailRow["id"],
      manager: manager as TaskDetailRow["manager"],
      title: "Open task with unlisted agent",
      phase: "working",
      updated_at: at,
      created_at: at,
      notes: "Full notes",
      done_at: null,
      quiet: false,
      agents: [archivedAgent],
    };

    let detailCalls = 0;
    let heldSecondDetail: ReturnType<typeof deferred<Response>> | undefined;
    const fetchMock = vi.fn(async (url: string) => {
      if (String(url).endsWith(`/tasks/${todoId}`)) {
        detailCalls += 1;
        if (detailCalls === 2 && heldSecondDetail) return heldSecondDetail.promise;
        return Response.json({ task: detailRow });
      }
      return Response.json({});
    });
    vi.stubGlobal("fetch", fetchMock);

    await act(async () => {
      root.render(
        <ChatSurfaceProvider value={{ ChatView: StubChatView as never }}>
          <TaskPanel todoId={todoId} manager={manager} onClose={() => {}} />
        </ChatSurfaceProvider>,
      );
    });

    await vi.waitFor(() => {
      expect(host.querySelector('[data-testid="stub-chat-view"]')?.getAttribute("data-target"))
        .toBe(`${archivedAgent.machine_id}/${archivedAgent.session_id}`);
    });
    expect(detailCalls).toBe(1);
    expect(counts.chatMounts).toBe(1);
    expect(counts.chatUnmounts).toBe(0);
    // Record any pre-detail initial mount before testing the settled false -> true -> false reload cycle.
    const detailsBeforeReload = counts.detailsMounts;
    fetchMock.mockClear();

    // Trigger a broadcast refresh so detail.loading transitions false -> true while the request is in flight.
    heldSecondDetail = deferred<Response>();
    await act(async () => {
      todoReadsChanged();
      await Promise.resolve();
    });
    expect(detailCalls).toBe(2);
    // While detail.loading === true, ChatView must stay mounted and TaskPanelDetails must never mount.
    expect(host.querySelector('[data-testid="stub-chat-view"]')).not.toBeNull();
    expect(counts.chatMounts).toBe(1);
    expect(counts.chatUnmounts).toBe(0);
    expect(counts.detailsMounts).toBe(detailsBeforeReload);

    // Settle detail.loading back to false.
    await act(async () => {
      heldSecondDetail!.resolve(Response.json({ task: detailRow }));
      await Promise.resolve();
    });
    expect(host.querySelector('[data-testid="stub-chat-view"]')).not.toBeNull();
    expect(counts.chatMounts).toBe(1);
    expect(counts.chatUnmounts).toBe(0);
    expect(counts.detailsMounts).toBe(detailsBeforeReload);
    // No fallback overview requests were triggered during the reload cycle.
    const urls = fetchMock.mock.calls.map(([u]) => String(u));
    expect(urls.some((u) => u.includes("/journey") || u.includes("/repositories") || u.includes("/external-source-bindings"))).toBe(false);
  });

  it("skips broadcast reloads for an unchanged closed Core summary and keeps ChatView mounted across a targeted reload", async () => {
    const closedSummary = taskSummaryToTodo({
      id: todoId,
      manager,
      title: "Closed task with archived agent",
      phase: "done",
      done_at: at,
      updated_at: at,
      state_revision: 7,
    } as TaskSummary);
    expect(closedSummary.core_summary).toBe(true);
    expect(closedSummary.agents).toBeUndefined();
    putTodo(closedSummary, true);

    const detailRow: TaskDetailRow = {
      id: todoId as TaskDetailRow["id"],
      manager: manager as TaskDetailRow["manager"],
      title: "Closed task with archived agent",
      phase: "done",
      done_at: at,
      updated_at: at,
      created_at: at,
      notes: "Completed notes",
      quiet: false,
      agents: [archivedAgent],
    };

    let detailCalls = 0;
    let heldReload: ReturnType<typeof deferred<Response>> | undefined;
    const fetchMock = vi.fn(async (url: string) => {
      if (String(url).endsWith(`/tasks/${todoId}`)) {
        detailCalls += 1;
        if (detailCalls === 2 && heldReload) return heldReload.promise;
        return Response.json({ task: detailRow });
      }
      return Response.json({});
    });
    vi.stubGlobal("fetch", fetchMock);

    await act(async () => {
      root.render(
        <ChatSurfaceProvider value={{ ChatView: StubChatView as never }}>
          <TaskPanel todoId={todoId} manager={manager} onClose={() => {}} />
        </ChatSurfaceProvider>,
      );
    });

    await vi.waitFor(() => {
      expect(host.querySelector('[data-testid="stub-chat-view"]')?.getAttribute("data-target"))
        .toBe(`${archivedAgent.machine_id}/${archivedAgent.session_id}`);
    });
    expect(detailCalls).toBe(1);
    expect(counts.chatMounts).toBe(1);
    expect(counts.chatUnmounts).toBe(0);
    const detailsBeforeReload = counts.detailsMounts;

    // Unrelated broadcast pushes do not re-fetch the unchanged closed Core summary.
    await act(async () => {
      todoReadsChanged();
      todoReadsChanged("detail");
      await Promise.resolve();
    });
    expect(detailCalls).toBe(1);
    expect(counts.chatMounts).toBe(1);
    expect(counts.chatUnmounts).toBe(0);
    expect(counts.detailsMounts).toBe(detailsBeforeReload);

    // A targeted reload still drives detail.loading false -> true -> false without unmounting ChatView.
    heldReload = deferred<Response>();
    await act(async () => {
      todoReadsChanged({ id: todoId, manager });
      await Promise.resolve();
    });
    expect(detailCalls).toBe(2);
    expect(counts.chatMounts).toBe(1);
    expect(counts.chatUnmounts).toBe(0);
    expect(counts.detailsMounts).toBe(detailsBeforeReload);

    await act(async () => {
      heldReload!.resolve(Response.json({ task: detailRow }));
      await Promise.resolve();
    });
    expect(counts.chatMounts).toBe(1);
    expect(counts.chatUnmounts).toBe(0);
    expect(counts.detailsMounts).toBe(detailsBeforeReload);
  });

  it("keeps ChatView mounted when a closed Core summary updates seen_at/revision during an in-flight detail refresh", async () => {
    const closedSummary = taskSummaryToTodo({
      id: todoId,
      manager,
      title: "Closed task with archived agent",
      phase: "done",
      done_at: at,
      updated_at: at,
      state_revision: 7,
    } as TaskSummary);
    putTodo(closedSummary, true);

    const detailRow: TaskDetailRow = {
      id: todoId as TaskDetailRow["id"],
      manager: manager as TaskDetailRow["manager"],
      title: "Closed task with archived agent",
      phase: "done",
      done_at: at,
      updated_at: at,
      created_at: at,
      notes: "Completed notes",
      quiet: false,
      agents: [archivedAgent],
    };

    let detailCalls = 0;
    const signals: Array<AbortSignal | undefined> = [];
    const heldSecond = deferred<Response>();
    const heldThird = deferred<Response>();
    const fetchMock = vi.fn(async (url: string, init?: RequestInit) => {
      if (String(url).endsWith(`/tasks/${todoId}`)) {
        detailCalls += 1;
        signals.push(init?.signal ?? undefined);
        if (detailCalls === 2) return heldSecond.promise;
        if (detailCalls === 3) return heldThird.promise;
        return Response.json({ task: detailRow });
      }
      return Response.json({});
    });
    vi.stubGlobal("fetch", fetchMock);

    await act(async () => {
      root.render(
        <ChatSurfaceProvider value={{ ChatView: StubChatView as never }}>
          <TaskPanel todoId={todoId} manager={manager} onClose={() => {}} />
        </ChatSurfaceProvider>,
      );
    });

    await vi.waitFor(() => {
      expect(host.querySelector('[data-testid="stub-chat-view"]')?.getAttribute("data-target"))
        .toBe(`${archivedAgent.machine_id}/${archivedAgent.session_id}`);
    });
    expect(detailCalls).toBe(1);
    expect(counts.chatMounts).toBe(1);
    expect(counts.chatUnmounts).toBe(0);
    const detailsBeforeReload = counts.detailsMounts;
    fetchMock.mockClear();

    // Start a targeted detail reload and keep request #2 in flight.
    await act(async () => {
      todoReadsChanged({ id: todoId, manager });
      await Promise.resolve();
    });
    expect(detailCalls).toBe(2);
    expect(signals[1]?.aborted).toBe(false);
    expect(counts.chatMounts).toBe(1);
    expect(counts.chatUnmounts).toBe(0);

    // Update the list row's seen_at and state_revision (as a list refresh does) while request #2 is still in flight,
    // forcing pinnedVersion resubscription on the sole TaskPanel subscriber.
    const updatedClosedSummary = taskSummaryToTodo({
      id: todoId,
      manager,
      title: "Closed task with archived agent",
      phase: "done",
      done_at: at,
      updated_at: at,
      seen_at: "2026-12-30T08:05:00Z",
      state_revision: 8,
    } as TaskSummary);
    await act(async () => {
      updateTodoCache(() => ({ todos: [updatedClosedSummary], olderClosedTodos: [] }));
      await Promise.resolve();
    });

    // Request #2 is aborted and request #3 starts, while cached full.agents keeps ChatView mounted (0 unmounts).
    expect(signals[1]?.aborted).toBe(true);
    expect(detailCalls).toBe(3);
    expect(host.querySelector('[data-testid="stub-chat-view"]')?.getAttribute("data-target"))
      .toBe(`${archivedAgent.machine_id}/${archivedAgent.session_id}`);
    expect(counts.chatMounts).toBe(1);
    expect(counts.chatUnmounts).toBe(0);
    expect(counts.detailsMounts).toBe(detailsBeforeReload);

    // Settle request #3 back to loading: false and assert zero unmount/remount or overview fetches.
    await act(async () => {
      heldThird.resolve(Response.json({ task: { ...detailRow, seen_at: "2026-12-30T08:05:00Z" } }));
      await Promise.resolve();
    });
    expect(host.querySelector('[data-testid="stub-chat-view"]')?.getAttribute("data-target"))
      .toBe(`${archivedAgent.machine_id}/${archivedAgent.session_id}`);
    expect(counts.chatMounts).toBe(1);
    expect(counts.chatUnmounts).toBe(0);
    expect(counts.detailsMounts).toBe(detailsBeforeReload);
    const urls = fetchMock.mock.calls.map(([u]) => String(u));
    expect(urls.some((u) => u.includes("/journey") || u.includes("/repositories") || u.includes("/external-source-bindings"))).toBe(false);
  });
});
