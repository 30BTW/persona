// @vitest-environment jsdom
// Copy-as-image & context-menu regression suite for persona-view visual cards (inline, side_panel,
// fullscreen CardDisplayModal), HtmlCardOverlay CardDisplayPortal, and Mermaid (MermaidBlock & MermaidViewer).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

const toBlobMock = vi.hoisted(() => vi.fn());
const getFontEmbedCSSMock = vi.hoisted(() => vi.fn());
const mermaidSvg = '<svg data-drawn="" viewBox="0 0 200 120"><rect width="200" height="120" fill="var(--surface)" /><text x="20" y="60" fill="var(--ink)">Flow</text></svg>';

vi.mock("html-to-image", () => ({
  toBlob: (...args: unknown[]) => toBlobMock(...args),
  getFontEmbedCSS: (...args: unknown[]) => getFontEmbedCSSMock(...args),
}));

vi.mock("../lib/mermaid", () => ({
  cachedMermaid: () => mermaidSvg,
  renderMermaid: () => Promise.resolve(mermaidSvg),
  mermaidProblem: () => ({ summary: "", detail: "" }),
  notifyMermaidPriorityChanged: () => {},
}));

vi.hoisted(() => {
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

import { t } from "../i18n";
import { loadPages } from "../lib/lazy-page";
import { resetCards } from "../lib/assistant-views";
import { getState } from "../lib/store";
import { CardConversation, CardExportMode, CardItem, VIEWS_FEATURE } from "./AssistantCard";
import { CardBody } from "./AssistantCardBody";
import { CardDisplayModal } from "./CardDisplayModal";
import { CardDisplayPortal } from "./HtmlCardOverlay";
import { MermaidBlock, MermaidViewer } from "./Mermaid";
import { dropToastsSaying, Toasts } from "./atoms";
import { MessageActions } from "../views/shell/chat/MessageActions";
import { keep } from "../views/shell/chat/ExportImage";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const DIAGRAM_CARD: Record<string, unknown> = {
  title: "Architecture Diagram",
  fallback: "Plain fallback text",
  sections: [
    {
      items: [
        {
          type: "diagram",
          title: "Pipeline",
          alt: "Pipeline diagram",
          view_box: [0, 0, 200, 100],
          nodes: [
            { kind: "rect", x: 10, y: 10, w: 80, h: 40, fill_color: "blue" },
            { kind: "text", x: 20, y: 35, text: "Node A", fill_color: "gray" },
          ],
        },
      ],
    },
  ],
};

class FakeClipboardItem {
  readonly items: Record<string, Blob | Promise<Blob>>;
  constructor(items: Record<string, Blob | Promise<Blob>>) {
    this.items = items;
  }
}

let host: HTMLDivElement;
let root: Root;
let clipboardWrite: ReturnType<typeof vi.fn>;
let origIsSecureContext: PropertyDescriptor | undefined;
let origClipboard: PropertyDescriptor | undefined;
let origClipboardItem: PropertyDescriptor | undefined;

beforeAll(async () => {
  await loadPages();
  await MermaidViewer.preload();
}, 60_000);

function stubClipboard({ secure = true, supported = true, rejectWrite = false } = {}) {
  Object.defineProperty(window, "isSecureContext", { configurable: true, value: secure });
  clipboardWrite = vi.fn(async (items: FakeClipboardItem[]) => {
    for (const item of items) {
      const val = item.items["image/png"];
      if (val instanceof Promise) await val;
    }
    if (rejectWrite) throw new Error("clipboard write failed");
  });
  Object.defineProperty(navigator, "clipboard", {
    configurable: true,
    value: supported ? { write: clipboardWrite } : {},
  });
  Object.defineProperty(globalThis, "ClipboardItem", {
    configurable: true,
    value: supported ? FakeClipboardItem : undefined,
  });
}

async function flush() {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await new Promise((r) => setTimeout(r, 10));
    });
  }
}

beforeEach(() => {
  resetCards("hub-a");
  Object.assign(getState(), { features: [VIEWS_FEATURE], assistant: { intelligent_ui_v1: true } });
  origIsSecureContext = Object.getOwnPropertyDescriptor(window, "isSecureContext");
  origClipboard = Object.getOwnPropertyDescriptor(navigator, "clipboard");
  origClipboardItem = Object.getOwnPropertyDescriptor(globalThis, "ClipboardItem");
  stubClipboard();
  toBlobMock.mockReset().mockResolvedValue(new Blob([new Uint8Array([137, 80, 78, 71])], { type: "image/png" }));
  getFontEmbedCSSMock.mockReset().mockResolvedValue("");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  window.getSelection()?.removeAllRanges();
  dropToastsSaying("");
  if (origIsSecureContext) Object.defineProperty(window, "isSecureContext", origIsSecureContext);
  if (origClipboard) Object.defineProperty(navigator, "clipboard", origClipboard);
  if (origClipboardItem) Object.defineProperty(globalThis, "ClipboardItem", origClipboardItem);
  else delete (globalThis as { ClipboardItem?: unknown }).ClipboardItem;
  vi.restoreAllMocks();
});

function fireContextMenu(target: Element, init: MouseEventInit = {}) {
  const event = new MouseEvent("contextmenu", {
    bubbles: true,
    cancelable: true,
    clientX: 120,
    clientY: 160,
    ...init,
  });
  act(() => {
    target.dispatchEvent(event);
  });
  return event;
}

describe("Visual diagram & card copy-as-image + context menu", () => {
  it("blocks right-click bubbling from CardDisplayModal to MessageActions and offers Copy image / Download PNG", async () => {
    act(() => {
      root.render(
        <>
          <Toasts />
          <MessageActions text="raw message json" bar>
            <CardConversation.Provider value="c1">
              <CardItem.Provider value={{ id: "m1", text: "raw message json" }}>
                <CardBody
                  raw={DIAGRAM_CARD}
                  conversation="c1"
                  cardKey="m1/0"
                  version={1}
                  source="live"
                  intelligentUIOverride
                />
              </CardItem.Provider>
            </CardConversation.Provider>
          </MessageActions>
        </>,
      );
    });

    // Open fullscreen CardDisplayModal
    const fullscreenBtn = [...host.querySelectorAll("button")].find(
      (b) => b.textContent?.trim() === t("ui-htmlcard.mode_fullscreen"),
    )!;
    act(() => fullscreenBtn.click());

    const modal = document.querySelector<HTMLElement>('[data-card-display-modal="fullscreen"]')!;
    expect(modal).not.toBeNull();
    const svg = modal.querySelector('[data-v14-component="diagram"] svg')!;
    expect(svg).not.toBeNull();

    // Right-click on the SVG inside CardDisplayModal
    const ev = fireContextMenu(svg);
    expect(ev.defaultPrevented).toBe(true);
    await flush();

    // MessageActions overlay must NOT be opened
    expect(host.querySelector("[data-message-overlay]")).toBeNull();
    // Image context menu IS opened with Copy image and Download PNG
    const menuItems = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].map((el) => el.textContent?.trim());
    expect(menuItems).toContain(t("chat-exportimage.copy_image"));
    expect(menuItems).toContain(t("chat-exportimage.download"));

    // Clicking "Copy image" writes a PNG blob to clipboard and shows success toast
    const copyMenuItem = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].find(
      (el) => el.textContent?.trim() === t("chat-exportimage.copy_image"),
    )!;
    act(() => copyMenuItem.click());
    await flush();

    expect(toBlobMock).toHaveBeenCalledTimes(1);
    expect(clipboardWrite).toHaveBeenCalledTimes(1);
    expect(document.body.textContent).toContain(t("chat-exportimage.copied"));

    // Clicking the modal header "Copy image" button also copies PNG
    const headerCopyBtn = modal.querySelector<HTMLButtonElement>("[data-card-copy-image]")!;
    expect(headerCopyBtn).not.toBeNull();
    act(() => headerCopyBtn.click());
    await flush();
    expect(toBlobMock).toHaveBeenCalledTimes(2);
    expect(clipboardWrite).toHaveBeenCalledTimes(2);
  });

  it("blocks right-click bubbling from HtmlCardOverlay CardDisplayPortal to MessageActions", async () => {
    const outerContextMenu = vi.fn();
    act(() => {
      root.render(
        <div onContextMenu={outerContextMenu}>
          <CardDisplayPortal mode="fullscreen" title="HTML visual" onModeChange={() => {}}>
            <div data-testid="portal-body">Canvas</div>
          </CardDisplayPortal>
        </div>,
      );
    });
    const portalBody = document.querySelector('[data-testid="portal-body"]')!;
    fireContextMenu(portalBody);
    expect(outerContextMenu).not.toHaveBeenCalled();
  });

  it("copies PNG from inline AssistantCardBody button, hides it in exportMode, and strips it in ExportImage keep()", async () => {
    act(() => {
      root.render(
        <>
          <Toasts />
          <CardBody
            raw={DIAGRAM_CARD}
            conversation="c1"
            cardKey="m1/0"
            version={1}
            source="live"
            intelligentUIOverride
          />
        </>,
      );
    });

    const copyBtn = host.querySelector<HTMLButtonElement>("[data-card-copy-image]")!;
    expect(copyBtn).not.toBeNull();
    // ExportImage keep() excludes the inline export action group
    const actionGroup = host.querySelector<HTMLElement>("[data-card-export-actions]")!;
    expect(keep(actionGroup)).toBe(false);
    expect(keep(copyBtn)).toBe(false);

    act(() => copyBtn.click());
    await flush();
    expect(toBlobMock).toHaveBeenCalledTimes(1);
    expect(clipboardWrite).toHaveBeenCalledTimes(1);
    expect(document.body.textContent).toContain(t("chat-exportimage.copied"));

    // Invariant: exportMode renders no copy button
    act(() => {
      root.render(
        <CardExportMode.Provider value>
          <CardBody
            raw={DIAGRAM_CARD}
            conversation="c1"
            cardKey="m1/0"
            version={1}
            source="live"
            intelligentUIOverride
          />
        </CardExportMode.Provider>,
      );
    });
    expect(host.querySelector("[data-card-copy-image]")).toBeNull();
  });

  it("shows clear error toasts for insecure context, unsupported browser, and capture failure", async () => {
    const renderInline = () => {
      act(() => {
        root.render(
          <>
            <Toasts />
            <CardBody raw={DIAGRAM_CARD} conversation="c1" cardKey="m1/0" version={1} source="live" />
          </>,
        );
      });
    };

    // 1. Insecure context
    stubClipboard({ secure: false, supported: true });
    renderInline();
    act(() => host.querySelector<HTMLButtonElement>("[data-card-copy-image]")!.click());
    await flush();
    expect(document.body.textContent).toContain(t("chat-exportimage.copy_requires_secure_context"));
    expect(toBlobMock).not.toHaveBeenCalled();

    // 2. Unsupported browser
    dropToastsSaying("");
    stubClipboard({ secure: true, supported: false });
    act(() => host.querySelector<HTMLButtonElement>("[data-card-copy-image]")!.click());
    await flush();
    expect(document.body.textContent).toContain(t("chat-exportimage.copy_unsupported"));

    // 3. Clipboard / render failure
    dropToastsSaying("");
    stubClipboard({ secure: true, supported: true, rejectWrite: true });
    act(() => host.querySelector<HTMLButtonElement>("[data-card-copy-image]")!.click());
    await flush();
    expect(document.body.textContent).toContain(t("chat-exportimage.copy_failed"));
  });

  it("supports Copy image button and right-click menu on MermaidBlock and MermaidViewer without triggering MessageActions", async () => {
    act(() => {
      root.render(
        <>
          <Toasts />
          <MessageActions text="```mermaid\ngraph TD; A-->B\n```" bar>
            <MermaidBlock code="graph TD; A-->B" />
          </MessageActions>
        </>,
      );
    });

    // Inline MermaidBlock copy-image button (distinct from Copy code)
    const copyImgBtn = host.querySelector<HTMLButtonElement>("[data-mermaid-copy-image]")!;
    expect(copyImgBtn).not.toBeNull();
    expect(copyImgBtn.getAttribute("aria-label")).toBe(t("chat-exportimage.copy_image"));
    const copyCodeBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("ui-mermaid.copy_code")}"]`)!;
    expect(copyCodeBtn).not.toBeNull();
    expect(copyCodeBtn).not.toBe(copyImgBtn);

    act(() => copyImgBtn.click());
    await flush();
    expect(toBlobMock).toHaveBeenCalledTimes(1);
    expect(clipboardWrite).toHaveBeenCalledTimes(1);

    // Right-click on inline Mermaid SVG opens image menu, not MessageActions
    const inlineSvg = host.querySelector("[data-mermaid-diagram] svg")!;
    const ev1 = fireContextMenu(inlineSvg);
    expect(ev1.defaultPrevented).toBe(true);
    await flush();
    expect(host.querySelector("[data-message-overlay]")).toBeNull();
    expect([...document.querySelectorAll('[role="menuitem"]')].map((e) => e.textContent?.trim())).toEqual([
      t("chat-exportimage.copy_image"),
      t("chat-exportimage.download"),
    ]);

    // Close menu and open MermaidViewer
    act(() => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    const zoomBtn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("ui-mermaid.zoom")}"]`)!;
    act(() => zoomBtn.click());
    await flush();

    const viewer = document.querySelector<HTMLElement>(`[role="dialog"][aria-label="${t("ui-mermaid.diagram")}"]`)!;
    expect(viewer).not.toBeNull();
    const viewerCopyBtn = viewer.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-exportimage.copy_image")}"]`)!;
    expect(viewerCopyBtn).not.toBeNull();

    // Clicking viewer Copy image copies PNG
    act(() => viewerCopyBtn.click());
    await flush();
    expect(toBlobMock).toHaveBeenCalledTimes(2);
    expect(clipboardWrite).toHaveBeenCalledTimes(2);

    // Right-click on viewer stage opens image menu and does not bubble to MessageActions
    const stage = viewer.querySelector<HTMLElement>("[data-mermaid-stage]")!;
    const ev2 = fireContextMenu(stage);
    expect(ev2.defaultPrevented).toBe(true);
    await flush();
    expect(host.querySelector("[data-message-overlay]")).toBeNull();
    expect([...document.querySelectorAll('[role="menuitem"]')].map((e) => e.textContent?.trim())).toEqual([
      t("chat-exportimage.copy_image"),
      t("chat-exportimage.download"),
    ]);
  });

  it("defers to the browser native menu on Shift+right-click or when text is selected, without opening MessageActions in modal", async () => {
    const outerContextMenu = vi.fn();
    act(() => {
      root.render(
        <div onContextMenu={outerContextMenu}>
          <CardDisplayModal mode="fullscreen" title="Diagram" onModeChange={() => {}} copyable>
            <div className="p-v14-card">
              <p data-testid="selectable-label">Selectable diagram caption</p>
            </div>
          </CardDisplayModal>
        </div>,
      );
    });

    const label = document.querySelector<HTMLElement>('[data-testid="selectable-label"]')!;
    // 1. Shift+right-click preserves browser native menu (not prevented) and never bubbles outside portal
    const shiftEvent = fireContextMenu(label, { shiftKey: true });
    expect(shiftEvent.defaultPrevented).toBe(false);
    expect(outerContextMenu).not.toHaveBeenCalled();
    expect(document.querySelector('[role="menuitem"]')).toBeNull();

    // 2. Non-collapsed text selection inside the modal preserves browser native menu and never bubbles outside portal
    const range = document.createRange();
    range.selectNodeContents(label);
    const sel = window.getSelection()!;
    sel.removeAllRanges();
    sel.addRange(range);

    const selEvent = fireContextMenu(label);
    expect(selEvent.defaultPrevented).toBe(false);
    expect(outerContextMenu).not.toHaveBeenCalled();
    expect(document.querySelector('[role="menuitem"]')).toBeNull();
  });

  it("defers to the browser native menu on Shift+right-click and text selection on inline Mermaid diagram", () => {
    act(() => {
      root.render(<MermaidBlock code="graph TD; A-->B" />);
    });
    const textEl = host.querySelector("[data-mermaid-diagram] text")!;

    const shiftEv = fireContextMenu(textEl, { shiftKey: true });
    expect(shiftEv.defaultPrevented).toBe(false);
    expect(document.querySelector('[role="menuitem"]')).toBeNull();

    window.getSelection()!.selectAllChildren(textEl);
    const selEv = fireContextMenu(textEl);
    expect(selEv.defaultPrevented).toBe(false);
    expect(document.querySelector('[role="menuitem"]')).toBeNull();
  });
});
