// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const mocks = vi.hoisted(() => {
  const listeners = new Set<() => void>();
  const state = { features: [] as string[] };
  return {
    state,
    fetchConversationTopics: vi.fn(),
    setFeatures(next: string[]) {
      state.features = next;
      listeners.forEach((l) => l());
    },
    subscribe(l: () => void) {
      listeners.add(l);
      return () => { listeners.delete(l); };
    },
  };
});

vi.mock("../../lib/store", () => ({
  hubHas: (features: string[], feature: string) => features.includes(feature),
  onHubEvent: () => () => {},
  useStore: <T,>(sel: (s: typeof mocks.state) => T): T => {
    const [, bump] = (globalThis as unknown as { __reactUseState?: typeof import("react").useState }).__reactUseState?.(0) ?? [0, () => {}];
    void bump;
    return sel(mocks.state);
  },
}));

vi.mock("../../lib/conversation-topics", async (orig) => {
  const actual = await orig<typeof import("../../lib/conversation-topics")>();
  return {
    ...actual,
    fetchConversationTopics: mocks.fetchConversationTopics,
  };
});

import { ConversationTopicsSlot } from "./ConversationTopicsSlot";

let host: HTMLDivElement;
let root: Root;
const storageKey = "persona.conversation-topics-bar";

const readyBoardResponse = {
  capability: "available" as const,
  board: {
    logical_conversation_id: "chat-1",
    goal: "Review quarterly goals",
    version: 1,
    freshness: "fresh" as const,
    persistent: false,
    updated_at: "2026-11-30T10:00:00Z",
    counts: { needs_action: 1, handed_off: 0, resolved: 0, total: 1 },
    topics: [
      {
        id: "t1",
        title: "Confirm milestones",
        status: "needs_action" as const,
        source_state: "unknown" as const,
        user_override: false,
        updated_at: "2026-11-30T10:00:00Z",
      },
    ],
  },
};

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  mocks.state.features = ["conversation_topics"];
  mocks.fetchConversationTopics.mockReset();
  mocks.fetchConversationTopics.mockResolvedValue(readyBoardResponse);
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

async function renderSlot(sid = "chat-1") {
  await act(async () => {
    root.render(
      <ConversationTopicsSlot
        key={sid}
        sid={sid}
        mid="m1"
        onJumpToItem={vi.fn()}
        onOpenTodo={vi.fn()}
      />,
    );
  });
  await act(async () => { await vi.dynamicImportSettled(); });
}

describe("ConversationTopicsSlot", () => {
  it("stays unmounted when enabled but the hub does not advertise conversation_topics", async () => {
    localStorage.setItem(storageKey, "true");
    mocks.state.features = ["sessions_list"];
    await renderSlot();
    expect(host.innerHTML).toBe("");
    expect(mocks.fetchConversationTopics).not.toHaveBeenCalled();
  });

  it.each([null, "invalid", "false", "0"])("stays unmounted with stored preference %j", async (stored) => {
    if (stored !== null) localStorage.setItem(storageKey, stored);
    await renderSlot();
    expect(host.innerHTML).toBe("");
    expect(mocks.fetchConversationTopics).not.toHaveBeenCalled();
  });

  it("stays unmounted when browser storage is blocked", async () => {
    const storage = vi.spyOn(window, "localStorage", "get").mockImplementation(() => {
      throw new DOMException("The operation is insecure.", "SecurityError");
    });
    try {
      await renderSlot();
      expect(host.innerHTML).toBe("");
      expect(mocks.fetchConversationTopics).not.toHaveBeenCalled();
    } finally {
      storage.mockRestore();
    }
  });

  it.each(["true", "1"])("mounts for stored preference %j and returns to the default when hidden", async (stored) => {
    localStorage.setItem(storageKey, stored);
    await renderSlot();
    expect(host.querySelector('[data-conversation-topics-bar="ready"]')).not.toBeNull();
    expect(mocks.fetchConversationTopics).toHaveBeenCalledTimes(1);

    const hideBtn = host.querySelector<HTMLButtonElement>('[data-testid="topics-bar-hide"]');
    expect(hideBtn).not.toBeNull();
    expect(hideBtn!.getAttribute("aria-label")).toBe("Hide top conversation topics bar");
    await act(async () => {
      hideBtn!.click();
    });
    expect(localStorage.getItem(storageKey)).toBeNull();
    expect(host.innerHTML).toBe("");

    // Remounting while hidden stays unmounted and makes zero /topics requests.
    mocks.fetchConversationTopics.mockClear();
    await renderSlot("chat-2");
    expect(host.innerHTML).toBe("");
    expect(mocks.fetchConversationTopics).not.toHaveBeenCalled();
  });

  it("mounts and unmounts when another tab enables and removes the preference", async () => {
    await renderSlot();
    expect(host.innerHTML).toBe("");

    localStorage.setItem(storageKey, "true");
    await act(async () => {
      dispatchEvent(new StorageEvent("storage", { key: storageKey, newValue: "true" }));
    });
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(host.querySelector('[data-conversation-topics-bar="ready"]')).not.toBeNull();

    localStorage.removeItem(storageKey);
    await act(async () => {
      dispatchEvent(new StorageEvent("storage", { key: storageKey, oldValue: "true" }));
    });
    expect(host.innerHTML).toBe("");
  });

  it("shows the unavailable state when the hub feature drops while enabled and can still be hidden", async () => {
    localStorage.setItem(storageKey, "true");
    await renderSlot();
    expect(host.querySelector('[data-conversation-topics-bar="ready"]')).not.toBeNull();
    mocks.state.features = ["sessions_list"];
    await renderSlot();
    const unavailable = host.querySelector('[data-conversation-topics-bar="unavailable"]');
    expect(unavailable).not.toBeNull();
    expect(unavailable?.textContent).not.toMatch(/\b0\b/);

    const hideBtn = host.querySelector<HTMLButtonElement>('[data-testid="topics-bar-hide"]');
    expect(hideBtn).not.toBeNull();
    await act(async () => {
      hideBtn!.click();
    });
    expect(host.innerHTML).toBe("");
    expect(localStorage.getItem(storageKey)).toBeNull();
  });
});
