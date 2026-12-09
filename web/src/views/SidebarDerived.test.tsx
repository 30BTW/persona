// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

import { getState, refreshAssistant, reset, upsertSession } from "../lib/store";
import { sidebarDerivedNav, writeSidebarDerivedNav } from "../lib/labs";
import type { Session } from "../lib/types";
import { Sidebar } from "./Sidebar";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function flush() {
  return act(async () => {
    await vi.dynamicImportSettled();
  });
}

describe("Sidebar Labs gating (sidebar-derived-nav)", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    localStorage.clear();
    reset();
    const conv: Session = {
      machine_id: "m1",
      manager: "assistant",
      session_id: "c1",
      title: "Main discussion",
      assistant: true,
      cwd: "",
      status: "idle",
      state: "idle",
      updated_at: "2026-12-06T06:00:00Z",
    };
    vi.stubGlobal(
      "fetch",
      vi.fn((url: string) => {
        const path = new URL(url, "http://x").pathname;
        const body = path === "/api/v1/assistant"
          ? { machine_id: "m1", main: "c1", name: "Assistant", conversations: [conv] }
          : path === "/api/v1/machines"
            ? { machines: [{ id: "m1", name: "Hub", online: true }] }
            : {};
        return Promise.resolve(new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } }));
      }),
    );
    upsertSession(conv);
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    vi.unstubAllGlobals();
    localStorage.clear();
    reset();
  });

  it("defaults to off and toggles cleanly between classic Sidebar and 3-tab SidebarDerived", async () => {
    await refreshAssistant();
    expect(sidebarDerivedNav()).toBe(false);

    await act(async () => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await flush();

    expect(host.querySelectorAll("[data-primary-tab]").length).toBe(0);

    await act(async () => {
      writeSidebarDerivedNav(true);
    });
    await flush();

    const tabs = [...host.querySelectorAll<HTMLElement>("[data-primary-tab]")].map((el) =>
      el.getAttribute("data-primary-tab"),
    );
    expect(tabs).toEqual(["chats", "dispatched", "local"]);

    await act(async () => {
      writeSidebarDerivedNav(false);
    });
    await flush();

    expect(host.querySelectorAll("[data-primary-tab]").length).toBe(0);
  });

  it("defers CompleteSessions (summary=0) while primaryTab is chats and enables it on dispatched", async () => {
    getState().features = ["sessions_list"];
    localStorage.setItem("persona.sidebarPrimaryTab", "chats");
    await refreshAssistant();
    writeSidebarDerivedNav(true);

    const fetchMock = globalThis.fetch as ReturnType<typeof vi.fn>;
    fetchMock.mockClear();

    await act(async () => {
      root.render(<Sidebar route={{ name: "persona" }} onSearch={() => {}} onNewAgent={() => {}} />);
    });
    await flush();

    const fullCallsOnChats = fetchMock.mock.calls.filter(([u]) => String(u).includes("summary=0"));
    expect(fullCallsOnChats.length).toBe(0);

    const dispatchedTab = host.querySelector<HTMLButtonElement>('[data-primary-tab="dispatched"]');
    expect(dispatchedTab).not.toBeNull();
    await act(async () => {
      dispatchedTab?.click();
    });
    await flush();

    const fullCallsOnDispatched = fetchMock.mock.calls.filter(([u]) => String(u).includes("summary=0"));
    expect(fullCallsOnDispatched.length).toBeGreaterThan(0);
  });
});
