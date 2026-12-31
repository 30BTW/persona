// @vitest-environment jsdom
// Regression tests for JumpPill docking with AssistantActionBar capsule rows and 2D vs spatial-ready header button sizing.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { FULL_TASK_TRAY, placeEntries } from "../../test/placed-entries";
import { initI18n, t } from "../../i18n";
import type { Item, Session } from "../../lib/types";
import type { Todo } from "../../lib/todos";
import "../../test/agent-menu";

await initI18n("en");

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia ??= (q: string) => ({
    matches: false, media: q, onchange: null,
    addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
  });
  g.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver ??= class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

const transcript = vi.hoisted(() => ({ items: [] as Item[], loading: false, error: "", hasMore: false, streaming: "" }));
vi.mock("./useTranscript", () => ({ useTranscript: () => transcript }));
vi.mock("../../lib/panel", async (importOriginal) => ({ ...(await importOriginal<typeof import("../../lib/panel")>()), usePanel: () => null }));
vi.mock("../../lib/router", async (importOriginal) => ({ ...(await importOriginal<typeof import("../../lib/router")>()), useRoute: () => ({ name: "persona" }) }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));

import { getFeedState, loadFeed } from "../../lib/feed";
import { loadPages } from "../../lib/lazy-page";
import { applyCompleteSessions, getState, refreshTodos, reset } from "../../lib/store";
import { ChatView, Header } from "../shell/chat/ChatView";

await loadPages();
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const at = "2026-11-10T08:00:00Z";
const now = new Date("2026-11-10T09:00:00Z");
let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
};

async function scrollAway() {
  const sc = host.querySelector<HTMLElement>("[data-chat-scroll]")!;
  Object.defineProperty(sc, "scrollHeight", { configurable: true, value: 3000 });
  Object.defineProperty(sc, "clientHeight", { configurable: true, value: 500 });
  await act(async () => sc.dispatchEvent(new WheelEvent("wheel", { deltaY: -120, bubbles: true })));
  await flush();
}

beforeEach(() => {
  localStorage.clear();
  placeEntries(FULL_TASK_TRAY);
  vi.stubGlobal("fetch", vi.fn(async () => Response.json({})));
  transcript.items = Array.from({ length: 12 }, (_, i): Item => ({
    id: `m${i}#0`, seq: i + 1, role: i % 2 ? "assistant" : "user", kind: "text", text: `message ${i}`, ts: `2026-11-10T08:00:${String(i).padStart(2, "0")}Z`,
  }));
  delete document.documentElement.dataset.spatial;
  delete document.documentElement.dataset.spatialReady;
  document.documentElement.classList.remove("is-spatial");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  vi.useRealTimers();
  act(() => root.unmount());
  host.remove();
  delete document.documentElement.dataset.spatial;
  delete document.documentElement.dataset.spatialReady;
  document.documentElement.classList.remove("is-spatial");
  reset();
  delete getFeedState().feeds["c-capsule"];
  delete getFeedState().trays["c-capsule"];
  vi.unstubAllGlobals();
});

describe("JumpPill docking with AssistantActionBar capsule row", () => {
  it("docks JumpPill inline inside AssistantActionBar when a tray capsule row is visible and floats when no capsule row exists", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(now);
    const convSession: Session = {
      machine_id: "hub", session_id: "c-capsule", title: "Assistant chat", cwd: "/",
      assistant: true, state: "idle", status: "idle", updated_at: at,
    };
    const worker: Session = {
      machine_id: "demo", session_id: "w1", title: "Worker", cwd: "/work",
      state: "working", status: "working", updated_at: at,
    };
    const activeTodo: Todo = {
      id: "t-run", title: "Background build", origin: "c-capsule",
      created_at: at, updated_at: at,
      agents: [{ machine_id: "demo", session_id: "w1", linked_at: at }],
    };

    let todosServed: Todo[] = [activeTodo];
    let trayRunning: number | undefined = 1;
    vi.stubGlobal("fetch", vi.fn(async (url: string) => {
      const path = String(url);
      if (path.includes("/feed")) {
        return Response.json({
          items: [],
          plans: {},
          ...(trayRunning !== undefined ? { tray: { epoch: "e1", rev: 1, as_of: 0, entries: { running: { n: trayRunning } } } } : {}),
        });
      }
      if (path.includes("/todos")) return Response.json({ todos: todosServed });
      return Response.json({});
    }));

    await act(async () => {
      applyCompleteSessions([convSession, worker]);
      await loadFeed("c-capsule");
      await refreshTodos();
    });

    act(() => root.render(<ChatView mid="hub" sid="c-capsule" assistant onToggleSidebar={() => {}} />));
    await flush();

    // Capsule row is visible (In progress) with zero decisions/turnAsks.
    expect(host.querySelector('[data-assistant-actionbar] [data-tray-entry="running"]')).not.toBeNull();
    await scrollAway();

    const dockedPill = host.querySelector<HTMLElement>("[data-jump-pill]");
    expect(dockedPill).not.toBeNull();
    expect(dockedPill!.closest("[data-assistant-actionbar]")).not.toBeNull();
    expect(host.querySelectorAll("[data-jump-pill]")).toHaveLength(1);

    // Clear all capsules: JumpPill falls back to floating outside the dock.
    todosServed = [];
    trayRunning = undefined;
    await act(async () => {
      applyCompleteSessions([convSession]);
      delete getFeedState().trays["c-capsule"];
      await refreshTodos();
    });
    await flush();

    expect(host.querySelector("[data-assistant-actionbar]")).toBeNull();
    const floatingPill = host.querySelector<HTMLElement>("[data-jump-pill]");
    expect(floatingPill).not.toBeNull();
    expect(floatingPill!.closest("[data-chat-dock]")).toBeNull();
  });
});

describe("Header spatial window button sizing", () => {
  const agentSession: Session = {
    machine_id: "demo", session_id: "agent-1", title: "Agent session", cwd: "/work",
    agent: "claude", state: "idle", status: "idle",
  };

  it("keeps compact 28px sizing in 2D spatial preview headers and switches to 60px only when data-spatial-ready is true", async () => {
    Object.assign(getState(), { machines: [{ id: "demo", name: "Example Mac", online: true }] });
    document.documentElement.dataset.spatial = "true";
    document.documentElement.classList.add("is-spatial");

    act(() => root.render(<Header session={agentSession} title="Agent session" machineName="Example Mac" siblings={[]} onInterrupt={() => {}} />));
    await flush();

    const header = host.querySelector<HTMLElement>("header[data-chat-header]")!;
    const spatialBtn = () => host.querySelector<HTMLButtonElement>(`button[aria-label="${t("agentmenus.open_spatial_window")}"]`)!;

    // Plain PICO browser / 2D spatial preview (without data-spatial-ready="true"): standard 28px compact button inside h-14 header.
    expect(spatialBtn()).not.toBeNull();
    expect(spatialBtn().style.width).toBe("28px");
    expect(spatialBtn().style.height).toBe("28px");
    expect(spatialBtn().classList.contains("sp-spatial-action")).toBe(false);
    expect(header.classList.contains("h-14")).toBe(true);
    expect(header.classList.contains("min-h-16")).toBe(false);

    // Genuine WebSpatial XR mode (data-spatial-ready="true"): expands to 60px hit target and expands header height.
    await act(async () => {
      document.documentElement.dataset.spatialReady = "true";
      await new Promise((r) => setTimeout(r, 0));
    });
    expect(spatialBtn().style.width).toBe("60px");
    expect(spatialBtn().style.height).toBe("60px");
    expect(spatialBtn().classList.contains("sp-spatial-action")).toBe(true);
    expect(header.classList.contains("min-h-16")).toBe(true);

    // Exiting spatial-ready mode restores compact 28px sizing.
    await act(async () => {
      delete document.documentElement.dataset.spatialReady;
      await new Promise((r) => setTimeout(r, 0));
    });
    expect(spatialBtn().style.width).toBe("28px");
    expect(spatialBtn().style.height).toBe("28px");
    expect(spatialBtn().classList.contains("sp-spatial-action")).toBe(false);
  });
});
