// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { getFeedState, loadFeed, type FeedItem, type TaskPlan } from "../../lib/feed";
import {
  conversationTrayEpoch,
  conversationTrayRowKey,
  type ConversationTray,
} from "../../lib/conversation-tray-wire";
import { loadPages } from "../../lib/lazy-page";
import { closePanel } from "../../lib/panel";
import { getState, patchAssistant, refresh, refreshTodos, reset } from "../../lib/store";
import type { Todo } from "../../lib/todos";
import type { Session } from "../../lib/types";
import { AssistantActionBar } from "./Tasks";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
beforeAll(() => loadPages(), 60_000);

const at = "2026-12-29T09:40:00Z";
const now = new Date("2026-12-29T10:00:00Z");
const mainConv = "main-chat";
const dirConv = "dir-alpha";

let todos: Todo[];
let sessions: Session[];
let excludeOn: boolean;
let trays: Record<string, ConversationTray>;
let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  vi.useFakeTimers({ toFake: ["Date"] });
  vi.setSystemTime(now);
  excludeOn = false;
  sessions = [
    { machine_id: "m1", session_id: "s-main", cwd: "/work/a", title: "Main worker", state: "working", status: "running", state_since: "2026-12-29T09:55:00Z", updated_at: "2026-12-29T09:59:00Z" },
    { machine_id: "m1", session_id: "s-dir", cwd: "/work/b", title: "Direction worker", state: "working", status: "running", state_since: "2026-12-29T09:55:00Z", updated_at: "2026-12-29T09:59:00Z" },
  ];
  todos = [
    {
      id: "t-main", title: "Main own task", origin: mainConv, created_at: at, updated_at: "2026-12-29T09:59:00Z",
      agents: [{ machine_id: "m1", session_id: "s-main", linked_at: at }],
    },
    {
      id: "t-dir-run", title: "Direction running task", origin: dirConv, direction_id: dirConv, effective_direction_id: dirConv,
      created_at: at, updated_at: "2026-12-29T09:59:00Z",
      supervision: { supervisor: dirConv },
      agents: [{ machine_id: "m1", session_id: "s-dir", linked_at: at }],
    },
    {
      id: "t-dir-review", title: "Direction review task", origin: dirConv, direction_id: dirConv, effective_direction_id: dirConv,
      created_at: at, updated_at: "2026-12-29T09:50:00Z",
      supervision: { supervisor: dirConv, state: "pending_review", updated_at: "2026-12-29T09:50:00Z" },
    },
    {
      id: "t-dir-verify", title: "Direction verify task", origin: dirConv, direction_id: dirConv, effective_direction_id: dirConv,
      created_at: at, updated_at: "2026-12-29T09:50:00Z",
      supervision: { supervisor: dirConv, state: "user_check", updated_at: "2026-12-29T09:50:00Z" },
    },
    {
      id: "t-dir-needs", title: "Direction escalated decision", origin: dirConv, direction_id: dirConv, effective_direction_id: dirConv,
      created_at: at, updated_at: "2026-12-29T09:59:00Z",
      supervision: { supervisor: dirConv, state: "needs_user", updated_at: "2026-12-29T09:59:00Z" },
      ask: { verdict: "Approve release", outcome: "decide", asked_at: "2026-12-29T09:59:00Z" },
    },
  ];
  trays = {
    [mainConv]: {
      epoch: conversationTrayEpoch("e1"),
      rev: 1,
      as_of: now.getTime(),
      entries: {
        running: {
          n: 2,
          rows: [
            { key: conversationTrayRowKey("task:t-main") },
            { key: conversationTrayRowKey("task:t-dir-run") },
          ],
        },
        finished: { n: 0, rows: [] },
      },
    },
    [dirConv]: {
      epoch: conversationTrayEpoch("e1"),
      rev: 1,
      as_of: now.getTime(),
      entries: {
        running: { n: 1, rows: [{ key: conversationTrayRowKey("task:t-dir-run") }] },
        finished: { n: 0, rows: [] },
      },
    },
  };
  const plan: TaskPlan = { id: "p1", conversation: mainConv, state: "started", created_at: at, tasks: [] };
  const feed: FeedItem[] = [];
  vi.stubGlobal("fetch", vi.fn(async (url: string) => {
    const path = String(url);
    const conv = path.includes(dirConv) ? dirConv : mainConv;
    const body = path.includes("/push/grading") ? { enabled: false }
      : path.includes("/feed") ? { items: feed, plans: { [plan.id]: plan }, task_cards: [], tray: trays[conv] }
      : path.includes("/todos") ? { todos }
      : path.includes("/sessions") ? { sessions }
      : path.includes("/interactions") ? { interactions: [] }
      : /\/assistant(\?|$)/.test(path) ? {
          manager: "assistant",
          machine_id: "m1",
          main: mainConv,
          leaders: [dirConv],
          conversations: [],
          main_tray_exclude_directions: excludeOn,
        }
      : {};
    return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  vi.useRealTimers();
  act(() => root.unmount());
  host.remove();
  closePanel();
  localStorage.clear();
  reset();
  delete getFeedState().feeds[mainConv];
  delete getFeedState().feeds[dirConv];
  delete getFeedState().trays[mainConv];
  delete getFeedState().trays[dirConv];
  vi.unstubAllGlobals();
});

const entry = (key: string) => host.querySelector<HTMLButtonElement>(`[data-assistant-actionbar] [data-tray-entry="${key}"]`);
const entryCount = (key: string) => entry(key)?.querySelector("[data-tray-entry-count]")?.textContent ?? "";

describe("AssistantActionBar main_tray_exclude_directions", () => {
  it("shows aggregated counts when off, filters direction rows on main when on, and keeps Needs you and direction trays intact", async () => {
    await act(async () => {
      await refresh();
      await refreshTodos();
      await loadFeed(mainConv);
      root.render(<AssistantActionBar conversation={mainConv} />);
    });
    await act(() => vi.dynamicImportSettled());

    // Switch OFF (default): Main shows 2 running (main + dir), 1 review (dir), 1 verify (dir), 1 needs (escalated dir).
    expect(entryCount("running")).toBe("2");
    expect(entryCount("review")).toBe("1");
    expect(entryCount("verify")).toBe("1");
    expect(entryCount("needs")).toBe("1");

    // Toggle switch ON and receive the hub's updated filtered main tray.
    excludeOn = true;
    trays[mainConv] = {
      epoch: conversationTrayEpoch("e1"),
      rev: 2,
      as_of: now.getTime(),
      entries: {
        running: { n: 1, rows: [{ key: conversationTrayRowKey("task:t-main") }] },
        finished: { n: 0, rows: [] },
      },
    };
    await act(async () => {
      patchAssistant({ main_tray_exclude_directions: true });
      await loadFeed(mainConv);
    });
    await act(() => vi.dynamicImportSettled());

    // Switch ON: Main drops direction running + review + verify, retains Main's own task and escalated Needs you.
    expect(entryCount("running")).toBe("1");
    expect(entry("review")).toBeNull();
    expect(entry("verify")).toBeNull();
    expect(entryCount("needs")).toBe("1");

    // Expand Main's In progress tray and verify only Main's own task is rendered.
    await act(async () => {
      entry("running")?.click();
    });
    await act(() => vi.dynamicImportSettled());
    expect(host.textContent).toContain("Main own task");
    expect(host.textContent).not.toContain("Direction running task");

    // Switch to the direction conversation while the toggle remains ON: its own tray is completely unaffected.
    expect(getState().assistant?.main_tray_exclude_directions).toBe(true);
    await act(async () => {
      await loadFeed(dirConv);
      root.render(<AssistantActionBar conversation={dirConv} />);
    });
    await act(() => vi.dynamicImportSettled());
    expect(entryCount("running")).toBe("1");
    expect(entryCount("review")).toBe("1");
    expect(entryCount("verify")).toBe("1");
    expect(entryCount("needs")).toBe("1");
  });
});
