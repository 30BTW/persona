// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { setPairedToken, setToken } from "../../lib/api";
import { getMessagePins, messagePinsStorageKey, pinMessage, resetMessagePinsForTests } from "../../lib/message-pins";
import { closePanel, getPanel, openPanel } from "../../lib/panel";
import { setStarredRows, starKey } from "../../lib/starred-rows";
import { setStarredEnabled, setStarredSummary } from "../../lib/starred-summary";
import { ChatActionsContext, type ChatActions } from "./chat-actions";
import { MessageActions } from "../shell/chat/MessageActions";
import { LatestReplyId } from "./latest-message-time";

const toastSpy = vi.hoisted(() => vi.fn());
vi.mock("../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../ui/atoms")>()), toast: toastSpy }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const chat: ChatActions = {
  draftKey: "m/s",
  canCompose: true,
  speaker: "Persona",
  title: "Study Guide",
  images: () => [],
};

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  resetMessagePinsForTests();
  toastSpy.mockClear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  closePanel();
  setToken("");
  localStorage.clear();
  resetMessagePinsForTests();
  setStarredRows(new Map());
  setStarredSummary(undefined, false);
  setStarredEnabled(false);
  vi.restoreAllMocks();
});

const settle = async () => {
  for (let i = 0; i < 4; i++) {
    await act(async () => {
      await vi.dynamicImportSettled();
      await new Promise((r) => setTimeout(r, 10));
    });
  }
};

describe("MessageActions & ReplyBar pin controls", () => {
  it("pins and unpins an assistant reply from ReplyBar and coexists cleanly with StarBadge", async () => {
    const origin = { mid: "m", sid: "s", item: "a1#0" };
    const key = starKey({ machine_id: "m", session_id: "s", item_id: "a1#0", conversation: "agent" });
    setStarredRows(new Map([[key, { id: "star-1" }]]));
    setStarredSummary(1, true);
    setStarredEnabled(true);

    act(() => {
      root.render(
        <ChatActionsContext.Provider value={chat}>
          <LatestReplyId.Provider value="a1#0">
            <MessageActions
              text="Architecture overview with key takeaways."
              itemId="a1#0"
              bar
              starSource={origin}
              pinSource={{ mid: "m", sid: "s", id: "a1#0", lineId: "seg:u1#0", role: "assistant" }}
            >
              <div data-answer="true">Architecture overview with key takeaways.</div>
            </MessageActions>
          </LatestReplyId.Provider>
        </ChatActionsContext.Provider>,
      );
    });
    await settle();

    const pinBtn = host.querySelector<HTMLButtonElement>("[data-reply-bar] [data-pin-toggle]")!;
    expect(pinBtn).not.toBeNull();
    expect(pinBtn.getAttribute("aria-pressed")).toBe("false");
    expect(host.querySelector("[data-pin-mark]")).toBeNull();
    expect(host.querySelector('[data-star-mark="saved"]')).not.toBeNull();

    act(() => pinBtn.click());
    expect(pinBtn.getAttribute("aria-pressed")).toBe("true");
    expect(host.querySelector('[data-pin-mark="pinned"]')).not.toBeNull();
    // Global star mark stays untouched beside pin mark.
    expect(host.querySelector('[data-star-mark="saved"]')).not.toBeNull();
    expect(getMessagePins("m", "s")).toHaveLength(1);

    act(() => pinBtn.click());
    expect(pinBtn.getAttribute("aria-pressed")).toBe("false");
    expect(host.querySelector("[data-pin-mark]")).toBeNull();
    expect(host.querySelector('[data-star-mark="saved"]')).not.toBeNull();
  });

  it("pins and unpins a user message from the context menu and notifies on the 4th pin", async () => {
    act(() => {
      root.render(
        <ChatActionsContext.Provider value={chat}>
          <MessageActions
            text="Please compare option A and option B."
            isUser
            side
            messageId="u1#0"
            pinSource={{ mid: "m", sid: "s", id: "u1#0", lineId: "seg:u1#0", role: "user" }}
          >
            <div data-user-bubble>Please compare option A and option B.</div>
          </MessageActions>
        </ChatActionsContext.Provider>,
      );
    });
    await settle();

    // Open context menu via right-click on the user message.
    const bubble = host.querySelector<HTMLElement>("[data-user-bubble]")!;
    act(() => {
      bubble.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, clientX: 120, clientY: 80 }));
    });
    await settle();

    const pinMenuItem = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')]
      .find((item) => item.textContent?.includes(t("chat-messagepins.pin")));
    expect(pinMenuItem).toBeTruthy();

    act(() => pinMenuItem!.click());
    expect(getMessagePins("m", "s").map((p) => p.id)).toEqual(["u1#0"]);
    expect(host.querySelector('[data-pin-mark="pinned"]')).not.toBeNull();

    // Fill remaining 2 slots so chat is at the 3-pin cap.
    pinMessage({ mid: "m", sid: "s", id: "a2#0", role: "assistant" }, "Pin two");
    pinMessage({ mid: "m", sid: "s", id: "a3#0", role: "assistant" }, "Pin three");

    // Attempt to pin a 4th message from ReplyBar -> toast informs user cleanly.
    act(() => {
      root.render(
        <ChatActionsContext.Provider value={chat}>
          <LatestReplyId.Provider value="a4#0">
            <MessageActions
              text="Fourth message candidate."
              itemId="a4#0"
              bar
              pinSource={{ mid: "m", sid: "s", id: "a4#0", lineId: "seg:u4#0", role: "assistant" }}
            >
              <div data-answer="true">Fourth message candidate.</div>
            </MessageActions>
          </LatestReplyId.Provider>
        </ChatActionsContext.Provider>,
      );
    });
    await settle();

    const fourthPinBtn = host.querySelector<HTMLButtonElement>("[data-reply-bar] [data-pin-toggle]")!;
    act(() => fourthPinBtn.click());
    expect(toastSpy).toHaveBeenCalledWith(t("chat-messagepins.limit_reached", { max: 3 }), "info");
    expect(getMessagePins("m", "s")).toHaveLength(3);
  });

  it("opens side-by-side reading from MessageMenu and upgrades folded text via loadFull", async () => {
    let resolveFull!: (value: string) => void;
    const loadFull = vi.fn(() => new Promise<string>((resolve) => {
      resolveFull = resolve;
    }));

    act(() => {
      root.render(
        <ChatActionsContext.Provider value={chat}>
          <LatestReplyId.Provider value="a9#0">
            <MessageActions
              text="Truncated preview..."
              itemId="a9#0"
              bar
              loadFull={loadFull}
              pinSource={{ mid: "m", sid: "s", id: "a9#0", lineId: "seg:u9#0", role: "assistant", ts: "2026-12-07T11:00:00Z" }}
            >
              <div data-answer="true">Truncated preview...</div>
            </MessageActions>
          </LatestReplyId.Provider>
        </ChatActionsContext.Provider>,
      );
    });
    await settle();

    // Open ReplyBar's More menu and click "Read in side panel".
    const moreBtn = host.querySelector<HTMLButtonElement>(`[data-reply-bar] button[aria-label="${t("chat-replybar.more_actions")}"]`)!;
    act(() => moreBtn.click());
    const sideReadItem = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')]
      .find((item) => item.textContent?.includes(t("chat-messagepins.open_side_panel")));
    expect(sideReadItem).toBeTruthy();

    act(() => sideReadItem!.click());
    expect(getPanel()).toMatchObject({
      kind: "message",
      mid: "m",
      sid: "s",
      id: "a9#0",
      role: "assistant",
      text: "Truncated preview...",
      speaker: "Persona",
    });
    // Opening directly without pinning first leaves pin store empty.
    expect(getMessagePins("m", "s")).toHaveLength(0);

    // Resolving loadFull upgrades the open side panel in place.
    await act(async () => {
      resolveFull("Complete loaded markdown body with full details.");
      await Promise.resolve();
    });
    expect(getPanel()).toMatchObject({
      kind: "message",
      mid: "m",
      sid: "s",
      id: "a9#0",
      text: "Complete loaded markdown body with full details.",
    });

    // User messages also expose "Read in side panel" in their context menu.
    act(() => {
      root.render(
        <ChatActionsContext.Provider value={chat}>
          <MessageActions
            text="User specification message"
            isUser
            side
            messageId="u10#0"
            pinSource={{ mid: "m", sid: "s", id: "u10#0", lineId: "seg:u10#0", role: "user" }}
          >
            <div data-user-bubble>User specification message</div>
          </MessageActions>
        </ChatActionsContext.Provider>,
      );
    });
    await settle();

    const bubble = host.querySelector<HTMLElement>("[data-user-bubble]")!;
    act(() => {
      bubble.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, clientX: 90, clientY: 90 }));
    });
    await settle();

    const userSideReadItem = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')]
      .find((item) => item.textContent?.includes(t("chat-messagepins.open_side_panel")));
    expect(userSideReadItem).toBeTruthy();
    act(() => userSideReadItem!.click());
    expect(getPanel()).toMatchObject({
      kind: "message",
      mid: "m",
      sid: "s",
      id: "u10#0",
      role: "user",
      text: "User specification message",
    });
  });

  it("refreshes a newly pinned message via loadFull within the same credential scope", async () => {
    setToken("jd_pin_same_scope_alpha_1001", "tok_alpha_1001");
    let resolveFull!: (value: string) => void;
    const loadFull = vi.fn(() => new Promise<string>((resolve) => {
      resolveFull = resolve;
    }));

    act(() => {
      root.render(
        <ChatActionsContext.Provider value={chat}>
          <LatestReplyId.Provider value="a11#0">
            <MessageActions
              text="Short preview..."
              itemId="a11#0"
              bar
              loadFull={loadFull}
              pinSource={{ mid: "m", sid: "s", id: "a11#0", lineId: "seg:u11#0", role: "assistant" }}
            >
              <div data-answer="true">Short preview...</div>
            </MessageActions>
          </LatestReplyId.Provider>
        </ChatActionsContext.Provider>,
      );
    });
    await settle();

    const pinBtn = host.querySelector<HTMLButtonElement>("[data-reply-bar] [data-pin-toggle]")!;
    act(() => pinBtn.click());
    expect(getMessagePins("m", "s")[0]?.text).toBe("Short preview...");

    await act(async () => {
      resolveFull("Complete full body loaded in same scope.");
      await Promise.resolve();
    });
    expect(getMessagePins("m", "s")[0]?.text).toBe("Complete full body loaded in same scope.");
  });

  it("fences in-flight toggle loadFull writes across account switch, logout, and same-token re-pair with epoch write failure", async () => {
    const tokenA = "jd_pin_toggle_alpha_2001";
    const tokenB = "jd_pin_toggle_beta_2002";

    const startToggleLoad = async (id: string, preview: string) => {
      let resolveFull!: (value: string) => void;
      const loadFull = vi.fn(() => new Promise<string>((resolve) => {
        resolveFull = resolve;
      }));
      act(() => {
        root.render(
          <ChatActionsContext.Provider value={chat}>
            <LatestReplyId.Provider value={id}>
              <MessageActions
                text={preview}
                itemId={id}
                bar
                loadFull={loadFull}
                pinSource={{ mid: "m", sid: "s", id, lineId: `seg:${id}`, role: "assistant" }}
              >
                <div data-answer="true">{preview}</div>
              </MessageActions>
            </LatestReplyId.Provider>
          </ChatActionsContext.Provider>,
        );
      });
      await settle();
      const pinBtn = host.querySelector<HTMLButtonElement>("[data-reply-bar] [data-pin-toggle]")!;
      act(() => pinBtn.click());
      expect(loadFull).toHaveBeenCalledTimes(1);
      return resolveFull;
    };

    // 1) Account switch while toggle loadFull is in flight.
    setToken(tokenA, "tok_a_2001");
    const resolveSwitch = await startToggleLoad("a20#0", "Account A preview");
    expect(getMessagePins("m", "s")[0]?.text).toBe("Account A preview");

    act(() => {
      setToken(tokenB, "tok_b_2002");
      pinMessage({ mid: "m", sid: "s", id: "a20#0", role: "assistant" }, "Account B pinned body", 200);
    });
    const keyB = messagePinsStorageKey();
    const storedB = localStorage.getItem(keyB);

    await act(async () => {
      resolveSwitch("Account A late full body");
      await Promise.resolve();
    });
    expect(getMessagePins("m", "s")).toMatchObject([{ id: "a20#0", text: "Account B pinned body" }]);
    expect(localStorage.getItem(keyB)).toBe(storedB);

    // 2) Logout while toggle loadFull is in flight.
    const resolveLogout = await startToggleLoad("a21#0", "Account B preview");
    act(() => {
      setToken("");
      pinMessage({ mid: "m", sid: "s", id: "a21#0", role: "assistant" }, "Signed-out scope pin", 210);
    });

    await act(async () => {
      resolveLogout("Account B late full body after logout");
      await Promise.resolve();
    });
    expect(getMessagePins("m", "s")).toMatchObject([{ id: "a21#0", text: "Signed-out scope pin" }]);

    // 3) Same-token re-pair while persona.credentialEpoch persistence fails.
    act(() => setToken(tokenA, "tok_a_2001"));
    const resolveRepair = await startToggleLoad("a22#0", "Before re-pair preview");

    const realSetItem = Storage.prototype.setItem;
    const setItemSpy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k: string, v: string) {
      if (k === "persona.credentialEpoch") throw new DOMException("QuotaExceededError", "QuotaExceededError");
      return realSetItem.call(this, k, v);
    });
    try {
      act(() => setPairedToken(tokenA, "tok_a_2001"));
    } finally {
      setItemSpy.mockRestore();
    }

    act(() => {
      pinMessage({ mid: "m", sid: "s", id: "a22#0", role: "assistant" }, "Re-paired session pinned body", 220);
    });
    const keyRepaired = messagePinsStorageKey();
    const storedRepaired = localStorage.getItem(keyRepaired);

    await act(async () => {
      resolveRepair("Pre-repair stale full body");
      await Promise.resolve();
    });
    expect(getMessagePins("m", "s")).toMatchObject([{ id: "a22#0", text: "Re-paired session pinned body" }]);
    expect(localStorage.getItem(keyRepaired)).toBe(storedRepaired);
  });

  it("fences in-flight sideReadAction loadFull from overwriting new-scope pins and side panel", async () => {
    const tokenA = "jd_side_read_alpha_3001";
    const tokenB = "jd_side_read_beta_3002";

    const startSideReadLoad = async (id: string, preview: string) => {
      let resolveFull!: (value: string) => void;
      const loadFull = vi.fn(() => new Promise<string>((resolve) => {
        resolveFull = resolve;
      }));
      act(() => {
        root.render(
          <ChatActionsContext.Provider value={chat}>
            <LatestReplyId.Provider value={id}>
              <MessageActions
                text={preview}
                itemId={id}
                bar
                loadFull={loadFull}
                pinSource={{ mid: "m", sid: "s", id, lineId: `seg:${id}`, role: "assistant" }}
              >
                <div data-answer="true">{preview}</div>
              </MessageActions>
            </LatestReplyId.Provider>
          </ChatActionsContext.Provider>,
        );
      });
      await settle();

      const moreBtn = host.querySelector<HTMLButtonElement>(`[data-reply-bar] button[aria-label="${t("chat-replybar.more_actions")}"]`)!;
      act(() => moreBtn.click());
      const sideReadItem = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')]
        .find((item) => item.textContent?.includes(t("chat-messagepins.open_side_panel")));
      expect(sideReadItem).toBeTruthy();
      act(() => sideReadItem!.click());
      expect(loadFull).toHaveBeenCalledTimes(1);
      return resolveFull;
    };

    // 1) Normal same-scope resolve refreshes both an existing pin and the open side panel.
    act(() => {
      setToken(tokenA, "tok_a_3001");
      pinMessage({ mid: "m", sid: "s", id: "a30#0", role: "assistant" }, "Pinned preview A", 300);
    });
    const resolveNormal = await startSideReadLoad("a30#0", "Pinned preview A");
    await act(async () => {
      resolveNormal("Full text A within same scope");
      await Promise.resolve();
    });
    expect(getMessagePins("m", "s")).toMatchObject([{ id: "a30#0", text: "Full text A within same scope" }]);
    expect(getPanel()).toMatchObject({ kind: "message", mid: "m", sid: "s", id: "a30#0", text: "Full text A within same scope" });

    // 2) Account switch while sideReadAction loadFull is in flight.
    const resolveSwitch = await startSideReadLoad("a31#0", "Account A side preview");
    act(() => {
      setToken(tokenB, "tok_b_3002");
      pinMessage({ mid: "m", sid: "s", id: "a31#0", role: "assistant" }, "Account B pinned text", 310);
      openPanel(
        { kind: "message", mid: "m", sid: "s", id: "a31#0", role: "assistant", text: "Account B panel text", excerpt: "Account B panel text" },
        { push: false },
      );
    });
    const keyB = messagePinsStorageKey();
    const storedB = localStorage.getItem(keyB);

    await act(async () => {
      resolveSwitch("Account A late side-panel full text");
      await Promise.resolve();
    });
    expect(getMessagePins("m", "s")).toMatchObject([{ id: "a31#0", text: "Account B pinned text" }]);
    expect(localStorage.getItem(keyB)).toBe(storedB);
    expect(getPanel()).toMatchObject({ kind: "message", mid: "m", sid: "s", id: "a31#0", text: "Account B panel text" });

    // 3) Same-token re-pair with failed epoch write while sideReadAction loadFull is in flight.
    const resolveRepair = await startSideReadLoad("a32#0", "Before re-pair side preview");
    const realSetItem = Storage.prototype.setItem;
    const setItemSpy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, k: string, v: string) {
      if (k === "persona.credentialEpoch") throw new DOMException("QuotaExceededError", "QuotaExceededError");
      return realSetItem.call(this, k, v);
    });
    try {
      act(() => setPairedToken(tokenB, "tok_b_3002"));
    } finally {
      setItemSpy.mockRestore();
    }
    act(() => {
      pinMessage({ mid: "m", sid: "s", id: "a32#0", role: "assistant" }, "Re-paired pinned text", 320);
      openPanel(
        { kind: "message", mid: "m", sid: "s", id: "a32#0", role: "assistant", text: "Re-paired panel text", excerpt: "Re-paired panel text" },
        { push: false },
      );
    });

    await act(async () => {
      resolveRepair("Pre-repair stale side-panel full text");
      await Promise.resolve();
    });
    expect(getMessagePins("m", "s")).toMatchObject([{ id: "a32#0", text: "Re-paired pinned text" }]);
    expect(getPanel()).toMatchObject({ kind: "message", mid: "m", sid: "s", id: "a32#0", text: "Re-paired panel text" });

    // 4) Logout while sideReadAction loadFull is in flight keeps panel and signed-out store untouched.
    const resolveLogout = await startSideReadLoad("a33#0", "Before logout side preview");
    act(() => {
      setToken("");
      pinMessage({ mid: "m", sid: "s", id: "a33#0", role: "assistant" }, "Signed-out pinned text", 330);
    });

    await act(async () => {
      resolveLogout("Pre-logout stale side-panel full text");
      await Promise.resolve();
    });
    expect(getMessagePins("m", "s")).toMatchObject([{ id: "a33#0", text: "Signed-out pinned text" }]);
    expect(getPanel()).toMatchObject({ kind: "message", mid: "m", sid: "s", id: "a33#0", text: "Before logout side preview" });
  });
});
