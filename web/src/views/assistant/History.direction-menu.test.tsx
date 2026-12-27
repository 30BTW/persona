// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import type { Session } from "../../lib/types";

const hub = vi.hoisted(() => ({
  fetched: [] as Session[],
  state: {
    features: ["conversation_pins_orthogonal"] as string[],
    assistant: null as unknown,
    sessions: {} as Record<string, unknown[]>,
  },
  listeners: new Set<() => void>(),
}));

vi.mock("../../lib/api", async (original) => {
  const real = await original<typeof import("../../lib/api")>();
  return {
    ...real,
    api: vi.fn(async (path: string) => {
      if (path === "/assistant?archived=1") return { conversations: hub.fetched };
      if (path === "/assistant/directions/lead/end") {
        const current = hub.state.assistant as { leaders?: string[] };
        hub.state = {
          ...hub.state,
          assistant: { ...current, leaders: [] },
        };
        hub.listeners.forEach((l) => l());
        return { ok: true };
      }
      if (path.startsWith("/assistant/directions/tree")) return { directions: [] };
      throw new real.ApiError(404, "not found", {});
    }),
  };
});

vi.mock("../../lib/store", async (original) => {
  const real = await original<typeof import("../../lib/store")>();
  const { useSyncExternalStore } = await import("react");
  return {
    ...real,
    refreshAssistant: async () => {},
    onHubEvent: () => () => {},
    useStore: <T,>(select: (s: ReturnType<typeof real.getState>) => T): T =>
      useSyncExternalStore(
        (l) => (hub.listeners.add(l), () => void hub.listeners.delete(l)),
        () => select({ ...real.getState(), ...hub.state } as ReturnType<typeof real.getState>),
      ),
  };
});

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.IS_REACT_ACT_ENVIRONMENT = true;
  g.matchMedia = (q: string) => ({ matches: q.includes("min-width"), addEventListener() {}, removeEventListener() {} });
  const css = ((globalThis as { CSS?: Partial<typeof CSS> }).CSS ??= {});
  css.escape ??= (s: string) => s.replace(/[^\w-]/g, (c) => `\\${c}`);
});

import { History } from "./History";

const conv = (sid: string, p: Partial<Session> = {}): Session =>
  ({
    machine_id: "server",
    session_id: sid,
    title: `Chat ${sid}`,
    status: "idle",
    assistant: true,
    updated_at: "2026-12-20T09:00:00Z",
    ...p,
  }) as Session;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 8; i++) {
    await act(async () => {
      await vi.dynamicImportSettled();
      await Promise.resolve();
    });
  }
};

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  await flush();
  host.remove();
  document.querySelectorAll("[data-menu-leaving]").forEach((el) => el.remove());
});

describe("History unified pin menu and retired direction filter (#44826)", () => {
  it("exposes instant Pin/Unpin without direction-filing menu items or DirectionAssignmentDialog", async () => {
    hub.fetched = [conv("main", { title: "Persona" }), conv("lead", { title: "Product direction" })];
    hub.state = {
      features: ["conversation_pins_orthogonal"],
      assistant: {
        machine_id: "server",
        main: "main",
        conversation_pins_supported: true,
        conversation_pins_orthogonal: true,
        conversations: hub.fetched,
        leaders: ["lead"],
        pinned_conversations: [{ conversation_id: "lead", machine_id: "server" }],
      },
      sessions: { server: hub.fetched },
    };

    act(() => root.render(<History onToggleSidebar={() => {}} />));
    await flush();

    const rowLink = [...host.querySelectorAll("a")].find((a) => a.getAttribute("href")?.includes("/persona/lead"));
    expect(rowLink).toBeDefined();
    const moreBtn = rowLink!.parentElement?.querySelector<HTMLButtonElement>("button[aria-label]");
    expect(moreBtn).not.toBeNull();
    moreBtn!.getBoundingClientRect = () =>
      ({ left: 600, right: 628, top: 180, bottom: 208, width: 28, height: 28, x: 600, y: 180, toJSON: () => ({}) }) as DOMRect;

    act(() => moreBtn!.click());
    await flush();

    const menuItems = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].map((el) => el.textContent ?? "");
    expect(menuItems.some((txt) => txt.includes(t("conversation-menu.unpin")))).toBe(true);
    expect(document.querySelector("[data-direction-assignment-dialog]")).toBeNull();
  });

  it("omits the Directions filter chip and falls back /history/directions to All (#44826)", async () => {
    hub.fetched = [
      conv("main", { title: "Persona" }),
      conv("lead-1", { title: "Release direction" }),
      conv("lead-2", { title: "Infra direction" }),
      conv("plain", { title: "Ordinary note" }),
    ];
    hub.state = {
      features: ["conversation_pins_orthogonal"],
      assistant: {
        machine_id: "server",
        main: "main",
        conversation_pins_orthogonal: true,
        conversations: hub.fetched,
        leaders: ["lead-1", "lead-2"],
        pinned_conversations: [{ conversation_id: "lead-1", machine_id: "server" }],
      },
      sessions: { server: hub.fetched },
    };

    act(() => root.render(<History onToggleSidebar={() => {}} />));
    await flush();

    expect(host.querySelector("[data-history-directions-filter]")).toBeNull();

    // Legacy /history/directions links safely fall back to showing all chats.
    act(() => root.render(<History origin="directions" onToggleSidebar={() => {}} />));
    await flush();

    expect(host.querySelector("[data-history-directions-filter]")).toBeNull();
    const hrefs = [...host.querySelectorAll<HTMLAnchorElement>("a[href*='/persona/']")].map((a) => a.getAttribute("href"));
    expect(hrefs).toContain("/persona/lead-1");
    expect(hrefs).toContain("/persona/plain");
  });
});
