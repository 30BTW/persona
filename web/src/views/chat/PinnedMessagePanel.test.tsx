// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { getQuotes, setQuotes } from "../../lib/drafts";
import {
  getMessagePins,
  pinMessage,
  registerPinJumper,
  resetMessagePinsForTests,
  type PinJumpTarget,
} from "../../lib/message-pins";
import { closePanel, getPanel, getPanelHistory, openPanel, SidePanelHeaderContext } from "../../lib/panel";
import { SidePanel } from "../SidePanel";
import PinnedMessagePanel, { type MessagePanel } from "./PinnedMessagePanel";
import type { openShareSelection } from "./share-image";

const toastSpy = vi.hoisted(() => vi.fn());
const openShareSelectionMock = vi.hoisted(() => vi.fn<typeof openShareSelection>(async () => {}));
vi.mock("../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../ui/atoms")>()), toast: toastSpy }));
vi.mock("./share-image", async (orig) => ({ ...(await orig<typeof import("./share-image")>()), openShareSelection: openShareSelectionMock }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flushSelection = async () => {
  await act(async () => {
    await new Promise((r) => setTimeout(r, 25));
  });
};

beforeEach(async () => {
  await initI18n("en");
  resetMessagePinsForTests();
  closePanel();
  setQuotes("m/s", []);
  toastSpy.mockClear();
  openShareSelectionMock.mockClear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.getSelection()?.removeAllRanges();
  closePanel();
  resetMessagePinsForTests();
  setQuotes("m/s", []);
  vi.restoreAllMocks();
});

describe("PinnedMessagePanel", () => {
  it("renders full Markdown (headings, table, code, list) from live pin store and switches among multiple pins", () => {
    const md1 = [
      "## Architecture Plan",
      "",
      "| Stage | Goal |",
      "| --- | --- |",
      "| Phase 1 | Core store |",
      "",
      "- Keep first screen light",
      "- Reuse semantic tokens",
      "",
      "```ts",
      "const ready = true;",
      "```",
    ].join("\n");

    pinMessage({ mid: "m", sid: "s", id: "a1#0", lineId: "seg:u1#0", role: "assistant", ts: "2026-12-07T10:15:00Z" }, md1, 10);
    pinMessage({ mid: "m", sid: "s", id: "a2#0", lineId: "seg:u2#0", role: "assistant", ts: "2026-12-07T10:20:00Z" }, "Second pinned explanation with details.", 20);

    const p1: MessagePanel = { kind: "message", mid: "m", sid: "s", id: "a1#0", speaker: "Persona" };
    openPanel({ kind: "link", url: "https://example.com" });
    openPanel(p1, { push: true });

    const onClose = vi.fn();
    const onBack = vi.fn();
    act(() => {
      root.render(
        <SidePanelHeaderContext.Provider value={{ back: onBack }}>
          <PinnedMessagePanel panel={p1} onClose={onClose} />
        </SidePanelHeaderContext.Provider>,
      );
    });

    // Full Markdown elements render cleanly.
    expect(host.querySelector("h2")?.textContent).toBe("Architecture Plan");
    expect(host.querySelector("table")).not.toBeNull();
    expect(host.querySelector("pre")).not.toBeNull();
    expect(host.querySelectorAll("li")).toHaveLength(2);
    // Back from the side panel is wired through PanelHeader.
    const backBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("sidepanel.back")}"]`);
    expect(backBtn).not.toBeNull();
    act(() => backBtn!.click());
    expect(onBack).toHaveBeenCalledTimes(1);

    // Multi-pin switcher shows 1/2 and switches in place without pushing history.
    const switcher = host.querySelector<HTMLButtonElement>("[data-pinned-panel-switcher]")!;
    expect(switcher.textContent).toContain("1/2");
    act(() => switcher.click());

    const items = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')];
    expect(items).toHaveLength(2);
    act(() => items[1]!.click());

    const next = getPanel();
    expect(next).toMatchObject({ kind: "message", mid: "m", sid: "s", id: "a2#0" });
    expect(getPanelHistory()).toEqual([{ kind: "link", url: "https://example.com" }]);
  });

  it("locates original message in chat and toggles pin/unpin cleanly (preserving reading content on unpin)", () => {
    const jumped: PinJumpTarget[] = [];
    const unregister = registerPinJumper("m", "s", (target) => {
      jumped.push(target);
    });

    try {
      pinMessage({ mid: "m", sid: "s", id: "a1#0", lineId: "seg:u1#0", role: "assistant" }, "Keep reading even after unpinning.");
      const panel: MessagePanel = { kind: "message", mid: "m", sid: "s", id: "a1#0" };
      const onClose = vi.fn();

      act(() => {
        root.render(<PinnedMessagePanel panel={panel} onClose={onClose} />);
      });

      const locateBtn = host.querySelector<HTMLButtonElement>("[data-pinned-panel-locate]")!;
      expect(locateBtn).not.toBeNull();
      act(() => locateBtn.click());
      expect(jumped).toEqual([{ id: "a1#0", lineId: "seg:u1#0" }]);

      // Unpinning removes from store while keeping the current message readable in place.
      const pinBtn = host.querySelector<HTMLButtonElement>("[data-pinned-panel-pin]")!;
      expect(pinBtn.getAttribute("aria-pressed")).toBe("true");
      act(() => pinBtn.click());
      expect(getMessagePins("m", "s")).toHaveLength(0);
      expect(pinBtn.getAttribute("aria-pressed")).toBe("false");
      expect(host.querySelector("[data-pinned-message-body]")?.textContent).toContain("Keep reading even after unpinning.");

      // Re-pinning restores it to the store.
      act(() => pinBtn.click());
      expect(getMessagePins("m", "s").map((p) => p.id)).toEqual(["a1#0"]);
      expect(pinBtn.getAttribute("aria-pressed")).toBe("true");
    } finally {
      unregister();
    }
  });

  it("renders unpinned message snapshot directly from panel payload and informs when at 3-pin cap", () => {
    pinMessage({ mid: "m", sid: "s", id: "p1", role: "assistant" }, "Pin 1");
    pinMessage({ mid: "m", sid: "s", id: "p2", role: "assistant" }, "Pin 2");
    pinMessage({ mid: "m", sid: "s", id: "p3", role: "assistant" }, "Pin 3");

    const panel: MessagePanel = {
      kind: "message",
      mid: "m",
      sid: "s",
      id: "u4",
      role: "user",
      text: "Snapshot message opened without pinning first.",
      excerpt: "Snapshot message opened without pinning first.",
    };

    act(() => {
      root.render(<PinnedMessagePanel panel={panel} onClose={() => {}} />);
    });

    expect(host.querySelector("[data-pinned-message-body]")?.textContent).toContain("Snapshot message opened without pinning first.");
    const pinBtn = host.querySelector<HTMLButtonElement>("[data-pinned-panel-pin]")!;
    expect(pinBtn.getAttribute("aria-pressed")).toBe("false");
    act(() => pinBtn.click());
    expect(toastSpy).toHaveBeenCalledWith(t("chat-messagepins.limit_reached", { max: 3 }), "info");
  });

  it("shows floating Quote-to-ask bar on text selection, writes to left draft via addQuote, focuses composer, and cleans up", async () => {
    // Mount a mock left-hand chat dock composer textarea so focusComposer() can target it.
    const dock = document.createElement("div");
    dock.dataset.chatDock = "";
    const composer = document.createElement("textarea");
    composer.dataset.composerInput = "";
    composer.value = "Can you explain this part? ";
    composer.getClientRects = () =>
      [{ left: 0, top: 0, width: 300, height: 40, right: 300, bottom: 40, x: 0, y: 0, toJSON: () => ({}) }] as unknown as DOMRectList;
    dock.append(composer);
    document.body.append(dock);

    try {
      const panel: MessagePanel = {
        kind: "message",
        mid: "m",
        sid: "s",
        id: "a1#0",
        role: "assistant",
        speaker: "Persona",
        text: "Deterministic state transitions keep UI feedback immediate.",
      };

      act(() => {
        root.render(<PinnedMessagePanel panel={panel} onClose={() => {}} />);
      });

      const paragraph = host.querySelector("[data-pinned-message-body] p")!;
      const textNode = paragraph.firstChild!;
      const range = document.createRange();
      range.setStart(textNode, 0);
      range.setEnd(textNode, "Deterministic state transitions".length);
      const sel = document.getSelection()!;
      sel.removeAllRanges();
      sel.addRange(range);

      act(() => {
        document.dispatchEvent(new Event("selectionchange"));
      });
      await flushSelection();

      const quoteBtn = document.querySelector<HTMLButtonElement>("[data-pinned-quote-ask]");
      expect(quoteBtn).not.toBeNull();
      expect(quoteBtn?.textContent).toContain(t("chat-messagepins.quote_to_ask"));

      act(() => {
        quoteBtn!.click();
      });

      const quotes = getQuotes("m/s").list;
      expect(quotes).toHaveLength(1);
      expect(quotes[0]).toMatchObject({
        text: "Deterministic state transitions",
        from: "Persona",
      });
      expect(document.activeElement).toBe(composer);
      expect(document.querySelector("[data-pinned-selection-bar]")).toBeNull();

      // Re-select and collapse selection -> floating bar hides automatically.
      const range2 = document.createRange();
      range2.setStart(textNode, 0);
      range2.setEnd(textNode, 13);
      sel.removeAllRanges();
      sel.addRange(range2);
      act(() => {
        document.dispatchEvent(new Event("selectionchange"));
      });
      await flushSelection();
      expect(document.querySelector("[data-pinned-selection-bar]")).not.toBeNull();

      sel.removeAllRanges();
      act(() => {
        document.dispatchEvent(new Event("selectionchange"));
      });
      await flushSelection();
      expect(document.querySelector("[data-pinned-selection-bar]")).toBeNull();
    } finally {
      dock.remove();
    }
  });

  it("shares a normalized selection snapshot as an image from the side reading selection bar (#26108)", async () => {
    const panel: MessagePanel = {
      kind: "message",
      mid: "m",
      sid: "s",
      id: "a1#0",
      role: "assistant",
      speaker: "Persona",
      ts: "2026-12-08T10:15:00Z",
      text: "1. First step\n2. Second step\n3. Third step starts with backoff.\n4. Fourth step caps delay cleanly.",
    };

    act(() => {
      root.render(<PinnedMessagePanel panel={panel} onClose={() => {}} />);
    });

    const lis = host.querySelectorAll("[data-pinned-message-body] ol > li");
    expect(lis.length).toBe(4);
    const startText = lis[2]!.firstChild as Text;
    const endText = lis[3]!.firstChild as Text;
    const range = document.createRange();
    range.setStart(startText, startText.data.indexOf("starts with"));
    range.setEnd(endText, endText.data.indexOf(" cleanly."));
    const sel = document.getSelection()!;
    sel.removeAllRanges();
    sel.addRange(range);

    act(() => {
      document.dispatchEvent(new Event("selectionchange"));
    });
    await flushSelection();

    const shareBtn = document.querySelector<HTMLButtonElement>("[data-pinned-selection-share-image]");
    expect(shareBtn).not.toBeNull();
    expect(shareBtn?.getAttribute("aria-label")).toBe(t("chat-messagepins.share_image"));

    await act(async () => {
      shareBtn!.click();
      await vi.dynamicImportSettled();
    });

    await vi.waitFor(() => expect(openShareSelectionMock).toHaveBeenCalledTimes(1));
    expect(document.querySelector("[data-pinned-selection-bar]")).toBeNull();
    const [chatArg, inputArg] = openShareSelectionMock.mock.calls[0]!;
    expect(chatArg).toMatchObject({ mid: "m", sid: "s" });
    expect(inputArg).toMatchObject({
      role: "assistant",
      itemId: "a1#0",
      speaker: "Persona",
      ts: "2026-12-08T10:15:00Z",
    });
    expect(inputArg.snapshot.hasPartialEdges).toBe(true);
    expect(inputArg.snapshot.html).toContain('start="3"');
    expect(inputArg.snapshot.html).toContain("share-ellipsis");
    expect(inputArg.snapshot.expandedHtml).toContain('start="3"');
    expect(inputArg.snapshot.expandedHtml).not.toContain("share-ellipsis");
  });

  it("shares code blocks and Markdown tables directly from the side reading panel (#27075)", async () => {
    const panel: MessagePanel = {
      kind: "message",
      mid: "m",
      sid: "s",
      id: "a2#0",
      role: "assistant",
      speaker: "Persona",
      ts: "2026-12-09T11:00:00Z",
      text: "```ts\nconst ok = true;\n```\n\n| Metric | Value |\n| --- | --- |\n| Latency | 12ms |",
    };

    act(() => {
      root.render(<PinnedMessagePanel panel={panel} onClose={() => {}} />);
    });

    const codeShare = host.querySelector<HTMLButtonElement>("[data-code-share]");
    const tableShare = host.querySelector<HTMLButtonElement>("[data-table-share]");
    expect(codeShare).not.toBeNull();
    expect(tableShare).not.toBeNull();

    await act(async () => {
      codeShare!.click();
      await vi.dynamicImportSettled();
    });
    await vi.waitFor(() => expect(openShareSelectionMock).toHaveBeenCalledTimes(1));

    await act(async () => {
      tableShare!.click();
      await vi.dynamicImportSettled();
    });
    await vi.waitFor(() => expect(openShareSelectionMock).toHaveBeenCalledTimes(2));

    const [, codeInput] = openShareSelectionMock.mock.calls[0]!;
    expect(codeInput).toMatchObject({ role: "assistant", itemId: "a2#0", speaker: "Persona", ts: "2026-12-09T11:00:00Z" });
    expect(codeInput.snapshot.hasPartialEdges).toBe(false);
    expect(codeInput.snapshot.html).toContain("data-code-block");
    expect(codeInput.snapshot.html).toContain("ts");
    expect(codeInput.snapshot.html).not.toContain("<button");

    const [, tableInput] = openShareSelectionMock.mock.calls[1]!;
    expect(tableInput.snapshot.hasPartialEdges).toBe(false);
    expect(tableInput.snapshot.html).toContain("<thead>");
    expect(tableInput.snapshot.html).not.toContain("data-table-copy");
    expect(tableInput.snapshot.html).not.toContain("<button");
  });

  it("lazy-loads PinnedMessagePanel inside SidePanel when kind: message is opened", async () => {
    act(() => {
      openPanel({
        kind: "message",
        mid: "m",
        sid: "s",
        id: "a1#0",
        role: "assistant",
        text: "Lazy loaded side-by-side message body.",
      });
      root.render(<SidePanel />);
    });

    for (let i = 0; i < 40 && !host.querySelector('[data-pinned-message-panel="a1#0"]'); i++) {
      await act(async () => {
        await vi.dynamicImportSettled();
        await new Promise((r) => setTimeout(r, 15));
      });
    }

    expect(host.querySelector("aside")?.getAttribute("aria-label")).toBe(t("chat-messagepins.panel_title"));
    expect(host.querySelector('[data-pinned-message-panel="a1#0"]')?.textContent).toContain("Lazy loaded side-by-side message body.");
  });
});
