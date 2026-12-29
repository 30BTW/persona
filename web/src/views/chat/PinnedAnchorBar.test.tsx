// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { getMessagePins, pinMessage, resetMessagePinsForTests } from "../../lib/message-pins";
import { closePanel, getPanel } from "../../lib/panel";
import PinnedAnchorBar, { PinnedSidePanelAction, type ReturnPosition } from "./PinnedAnchorBar";
import { PinnedAnchorSlot } from "./PinnedAnchorSlot";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

function makeScroller(scrollTop: number, clientHeight = 400, scrollHeight = 2000) {
  const scroller = document.createElement("div");
  Object.defineProperty(scroller, "clientHeight", { value: clientHeight, configurable: true });
  Object.defineProperty(scroller, "scrollHeight", { value: scrollHeight, configurable: true });
  scroller.scrollTop = scrollTop;
  scroller.getBoundingClientRect = () =>
    ({ top: 0, bottom: clientHeight, left: 0, right: 600, width: 600, height: clientHeight, x: 0, y: 0, toJSON: () => ({}) }) as DOMRect;
  const content = document.createElement("div");
  content.dataset.chatContent = "";
  scroller.append(content);
  return { scroller, content };
}

function appendMessage(content: HTMLElement, lineId: string, itemId: string, top: number, bottom: number) {
  const line = document.createElement("div");
  line.dataset.line = lineId;
  const msg = document.createElement("div");
  msg.dataset.answer = "true";
  msg.dataset.items = itemId;
  msg.getBoundingClientRect = () =>
    ({ top, bottom, left: 0, right: 500, width: 500, height: bottom - top, x: 0, y: top, toJSON: () => ({}) }) as DOMRect;
  line.append(msg);
  content.append(line);
  return msg;
}

beforeEach(async () => {
  await initI18n("en");
  resetMessagePinsForTests();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  closePanel();
  resetMessagePinsForTests();
  vi.restoreAllMocks();
});

describe("PinnedAnchorBar", () => {
  it("stays hidden while the active pinned message is in view and appears once scrolled away", () => {
    const { scroller, content } = makeScroller(0);
    const msg = appendMessage(content, "seg:u1#0", "a1#0", 40, 200);
    pinMessage({ mid: "m", sid: "s", id: "a1#0", lineId: "seg:u1#0", role: "assistant" }, "Structured learning roadmap");

    act(() => {
      root.render(
        <PinnedAnchorBar
          mid="m"
          sid="s"
          pins={getMessagePins("m", "s")}
          scroller={scroller}
          onJumpToPin={() => {}}
          onReturnToEnd={() => {}}
          onReturnToPosition={() => {}}
        />,
      );
    });
    expect(host.querySelector("[data-pinned-anchor-bar]")).toBeNull();

    // Scroll message above viewport.
    msg.getBoundingClientRect = () =>
      ({ top: -400, bottom: -200, left: 0, right: 500, width: 500, height: 200, x: 0, y: -400, toJSON: () => ({}) }) as DOMRect;
    scroller.scrollTop = 1200;
    act(() => {
      scroller.dispatchEvent(new Event("scroll"));
    });

    const bar = host.querySelector("[data-pinned-anchor-bar]");
    expect(bar).not.toBeNull();
    expect(host.querySelector("[data-pinned-anchor-excerpt]")?.textContent).toBe("Structured learning roadmap");
    expect(host.querySelector("[data-pinned-anchor-jump]")).not.toBeNull();
    expect(host.querySelector("[data-pinned-anchor-return]")).toBeNull();
  });

  it("records prior reading position on jump and offers one-click round-trip return", () => {
    const { scroller, content } = makeScroller(1600, 400, 2000); // at bottom (gap = 0)
    const msg = appendMessage(content, "seg:u1#0", "a1#0", -600, -400);
    appendMessage(content, "seg:u5#0", "a5#0", 80, 260);
    pinMessage({ mid: "m", sid: "s", id: "a1#0", lineId: "seg:u1#0", role: "assistant" }, "Key architecture spec");

    const onJumpToPin = vi.fn(() => {
      // Simulate landing on pinned message (now in view at top of scroller).
      scroller.scrollTop = 100;
      msg.getBoundingClientRect = () =>
        ({ top: 16, bottom: 216, left: 0, right: 500, width: 500, height: 200, x: 0, y: 16, toJSON: () => ({}) }) as DOMRect;
      scroller.dispatchEvent(new Event("scroll"));
    });
    const onReturnToEnd = vi.fn();
    const onReturnToPosition = vi.fn();

    act(() => {
      root.render(
        <PinnedAnchorBar
          mid="m"
          sid="s"
          pins={getMessagePins("m", "s")}
          scroller={scroller}
          onJumpToPin={onJumpToPin}
          onReturnToEnd={onReturnToEnd}
          onReturnToPosition={onReturnToPosition}
        />,
      );
    });

    act(() => {
      host.querySelector<HTMLButtonElement>("[data-pinned-anchor-jump]")!.click();
    });
    expect(onJumpToPin).toHaveBeenCalledTimes(1);
    // Bar stays visible with Return button even though the pinned message is now in view.
    expect(host.querySelector("[data-pinned-anchor-bar]")).not.toBeNull();
    expect(host.querySelector("[data-pinned-anchor-return]")).not.toBeNull();

    act(() => {
      host.querySelector<HTMLButtonElement>("[data-pinned-anchor-return]")!.click();
    });
    expect(onReturnToEnd).toHaveBeenCalledTimes(1);
    expect(onReturnToPosition).not.toHaveBeenCalled();
    expect(host.querySelector("[data-pinned-anchor-return]")).toBeNull();
  });

  it("restores mid-chat scroll offset on return and clears return point after sending a follow-up", () => {
    const { scroller, content } = makeScroller(900, 400, 2000); // mid-chat (gap = 700 > 120)
    appendMessage(content, "seg:u1#0", "a1#0", -600, -400);
    appendMessage(content, "seg:u3#0", "a3#0", 24, 240);
    pinMessage({ mid: "m", sid: "s", id: "a1#0", lineId: "seg:u1#0", role: "assistant" }, "Middle return test");

    const returned: ReturnPosition[] = [];
    const renderBar = (sendEpoch = 0) =>
      act(() => {
        root.render(
          <PinnedAnchorBar
            mid="m"
            sid="s"
            pins={getMessagePins("m", "s")}
            scroller={scroller}
            onJumpToPin={() => {}}
            onReturnToEnd={() => {}}
            onReturnToPosition={(pt) => returned.push(pt)}
            sendEpoch={sendEpoch}
          />,
        );
      });

    renderBar(0);
    act(() => {
      host.querySelector<HTMLButtonElement>("[data-pinned-anchor-jump]")!.click();
    });
    expect(host.querySelector("[data-pinned-anchor-return]")).not.toBeNull();

    // Sending a follow-up clears the temporary return point automatically.
    renderBar(1);
    expect(host.querySelector("[data-pinned-anchor-return]")).toBeNull();

    // Jump again and click Return: restores saved mid-chat position.
    act(() => {
      host.querySelector<HTMLButtonElement>("[data-pinned-anchor-jump]")!.click();
    });
    act(() => {
      host.querySelector<HTMLButtonElement>("[data-pinned-anchor-return]")!.click();
    });
    expect(returned).toHaveLength(1);
    expect(returned[0]).toMatchObject({ atEnd: false, scrollTop: 900, line: "seg:u3#0" });
  });

  it("switches among multiple pins, supports extraActions slot, and unpins cleanly", () => {
    const { scroller, content } = makeScroller(1500);
    appendMessage(content, "seg:u1#0", "a1#0", -900, -700);
    appendMessage(content, "seg:u2#0", "a2#0", -500, -300);
    pinMessage({ mid: "m", sid: "s", id: "a1#0", lineId: "seg:u1#0", role: "assistant" }, "First pinned item", 10);
    pinMessage({ mid: "m", sid: "s", id: "a2#0", lineId: "seg:u2#0", role: "assistant" }, "Second pinned item", 20);

    const jumped: string[] = [];
    const renderSlot = () =>
      act(() => {
        root.render(
          <PinnedAnchorBar
            mid="m"
            sid="s"
            pins={getMessagePins("m", "s")}
            scroller={scroller}
            onJumpToPin={(pin) => { jumped.push(pin.id); }}
            onReturnToEnd={() => {}}
            onReturnToPosition={() => {}}
            extraActions={(pin) => <button type="button" data-side-reader={pin.id}>Side</button>}
          />,
        );
      });
    renderSlot();

    // Newest pin (2/2) is active by default.
    expect(host.querySelector("[data-pinned-anchor-excerpt]")?.textContent).toBe("Second pinned item");
    expect(host.querySelector("[data-pinned-anchor-switcher]")?.textContent).toContain("2/2");
    expect(host.querySelector('[data-side-reader="a2#0"]')).not.toBeNull();

    // Open switcher menu and pick the first pin.
    act(() => {
      host.querySelector<HTMLButtonElement>("[data-pinned-anchor-switcher]")!.click();
    });
    const menuItems = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')];
    expect(menuItems).toHaveLength(2);
    act(() => {
      menuItems[0]!.click();
    });
    expect(host.querySelector("[data-pinned-anchor-excerpt]")?.textContent).toBe("First pinned item");
    expect(jumped).toEqual(["a1#0"]);

    // Unpin active item removes it from store.
    act(() => {
      host.querySelector<HTMLButtonElement>("[data-pinned-anchor-unpin]")!.click();
    });
    expect(getMessagePins("m", "s").map((p) => p.id)).toEqual(["a2#0"]);
  });

  it("keeps PinnedAnchorBar unmounted inside PinnedAnchorSlot when there are zero pins", () => {
    const { scroller } = makeScroller(500);
    act(() => {
      root.render(
        <PinnedAnchorSlot
          mid="m"
          sid="s"
          scroller={scroller}
          onJumpToPin={() => {}}
          onReturnToEnd={() => {}}
          onReturnToPosition={() => {}}
        />,
      );
    });
    expect(host.innerHTML).toBe("");
  });

  it("toggles kind: message side panel and reflects active state through extraActions", () => {
    const { scroller, content } = makeScroller(1500);
    appendMessage(content, "seg:u1#0", "a1#0", -900, -700);
    pinMessage({ mid: "m", sid: "s", id: "a1#0", lineId: "seg:u1#0", role: "assistant" }, "Side panel pin");

    act(() => {
      root.render(
        <PinnedAnchorBar
          mid="m"
          sid="s"
          pins={getMessagePins("m", "s")}
          scroller={scroller}
          onJumpToPin={() => {}}
          onReturnToEnd={() => {}}
          onReturnToPosition={() => {}}
          extraActions={(pin) => <PinnedSidePanelAction mid="m" sid="s" pin={pin} speaker="Persona" />}
        />,
      );
    });

    const btn = host.querySelector<HTMLButtonElement>("[data-pinned-anchor-side-panel]")!;
    expect(btn.getAttribute("aria-pressed")).toBe("false");
    expect(btn.className).toContain("max-sm:hidden");

    act(() => btn.click());
    expect(getPanel()).toMatchObject({ kind: "message", mid: "m", sid: "s", id: "a1#0", speaker: "Persona" });
    expect(btn.getAttribute("aria-pressed")).toBe("true");

    act(() => btn.click());
    expect(getPanel()).toBeNull();
    expect(btn.getAttribute("aria-pressed")).toBe("false");
  });

  it("keeps the return button after a long programmatic jump (>700ms) lands near the bottom", () => {
    let now = 1000;
    vi.spyOn(performance, "now").mockImplementation(() => now);

    const { scroller, content } = makeScroller(0, 400, 5000);
    appendMessage(content, "seg:u1#0", "a1#0", 20, 220);
    // Pinned message lives near the bottom of a long chat, initially far below the viewport.
    const bottomPin = appendMessage(content, "seg:u99#0", "a99#0", 4600, 4800);
    pinMessage({ mid: "m", sid: "s", id: "a99#0", lineId: "seg:u99#0", role: "assistant" }, "Bottom summary pin");

    const returned: ReturnPosition[] = [];
    act(() => {
      root.render(
        <PinnedAnchorBar
          mid="m"
          sid="s"
          pins={getMessagePins("m", "s")}
          scroller={scroller}
          onJumpToPin={() => {}}
          onReturnToEnd={() => {}}
          onReturnToPosition={(pt) => returned.push(pt)}
        />,
      );
    });

    // User clicks the pinned anchor bar to jump from top toward the bottom pin.
    act(() => {
      host.querySelector<HTMLButtonElement>("[data-pinned-anchor-target]")!.click();
    });
    expect(host.querySelector("[data-pinned-anchor-return]")).not.toBeNull();

    // Smooth glide frames still arrive at +1200ms and +2000ms (>700ms) and land near bottom (gap = 40 <= 120)
    // with the pinned message now in view.
    for (const elapsed of [1200, 2000]) {
      now = 1000 + elapsed;
      scroller.scrollTop = 4560;
      bottomPin.getBoundingClientRect = () =>
        ({ top: 40, bottom: 240, left: 0, right: 500, width: 500, height: 200, x: 0, y: 40, toJSON: () => ({}) }) as DOMRect;
      act(() => {
        scroller.dispatchEvent(new Event("scroll"));
      });
      expect(host.querySelector("[data-pinned-anchor-bar]")).not.toBeNull();
      expect(host.querySelector("[data-pinned-anchor-return]")).not.toBeNull();
    }

    // Clicking Return still restores the original top reading position.
    act(() => {
      host.querySelector<HTMLButtonElement>("[data-pinned-anchor-return]")!.click();
    });
    expect(returned).toHaveLength(1);
    expect(returned[0]).toMatchObject({ atEnd: false, scrollTop: 0, line: "seg:u1#0" });
    expect(host.querySelector("[data-pinned-anchor-bar]")).toBeNull();
  });

  it("clears the return button after an explicit reader scroll gesture lands near the bottom, and resets on re-jump", () => {
    const gestures: Array<{ label: string; trigger: (scroller: HTMLDivElement) => void }> = [
      { label: "wheel", trigger: (sc) => sc.dispatchEvent(new Event("wheel")) },
      { label: "touchstart", trigger: (sc) => sc.dispatchEvent(new Event("touchstart")) },
      { label: "pointerdown", trigger: (sc) => sc.dispatchEvent(new Event("pointerdown")) },
      { label: "keydown PageDown", trigger: () => window.dispatchEvent(new KeyboardEvent("keydown", { key: "PageDown" })) },
      { label: "keydown Space", trigger: () => window.dispatchEvent(new KeyboardEvent("keydown", { key: " " })) },
      { label: "keydown End", trigger: () => window.dispatchEvent(new KeyboardEvent("keydown", { key: "End" })) },
    ];

    for (const gesture of gestures) {
      resetMessagePinsForTests();
      const { scroller, content } = makeScroller(0, 400, 5000);
      appendMessage(content, "seg:u1#0", "a1#0", 20, 220);
      const bottomPin = appendMessage(content, "seg:u99#0", "a99#0", 4600, 4800);
      pinMessage({ mid: "m", sid: "s", id: "a99#0", lineId: "seg:u99#0", role: "assistant" }, `Pin for ${gesture.label}`);

      act(() => {
        root.render(
          <PinnedAnchorBar
            mid="m"
            sid="s"
            pins={getMessagePins("m", "s")}
            scroller={scroller}
            onJumpToPin={() => {}}
            onReturnToEnd={() => {}}
            onReturnToPosition={() => {}}
          />,
        );
      });

      // Pre-existing user scroll before clicking jump must be reset by jumpTo.
      act(() => {
        gesture.trigger(scroller);
      });
      act(() => {
        host.querySelector<HTMLButtonElement>("[data-pinned-anchor-jump]")!.click();
      });

      // Programmatic glide lands near bottom: return button must remain because jumpTo reset readerScrolled.
      scroller.scrollTop = 4560;
      bottomPin.getBoundingClientRect = () =>
        ({ top: 40, bottom: 240, left: 0, right: 500, width: 500, height: 200, x: 0, y: 40, toJSON: () => ({}) }) as DOMRect;
      act(() => {
        scroller.dispatchEvent(new Event("scroll"));
      });
      expect(host.querySelector("[data-pinned-anchor-return]"), `${gesture.label} should not leak across jumpTo`).not.toBeNull();

      // Reader gesture followed by mid-chat scroll (far from bottom) keeps the return button.
      scroller.scrollTop = 2000;
      act(() => {
        gesture.trigger(scroller);
        scroller.dispatchEvent(new Event("scroll"));
      });
      expect(host.querySelector("[data-pinned-anchor-return]"), `${gesture.label} away from bottom keeps return`).not.toBeNull();

      // Reader scrolls back near the bottom: return button clears and bar hides since pin is in view.
      scroller.scrollTop = 4580;
      act(() => {
        scroller.dispatchEvent(new Event("scroll"));
      });
      expect(host.querySelector("[data-pinned-anchor-return]"), `${gesture.label} near bottom clears return`).toBeNull();
      expect(host.querySelector("[data-pinned-anchor-bar]"), `${gesture.label} near bottom hides bar when pin in view`).toBeNull();
    }
  });

  it("ignores non-scroll keys and typing inside input controls before programmatic scroll lands near bottom", () => {
    const { scroller, content } = makeScroller(0, 400, 5000);
    appendMessage(content, "seg:u1#0", "a1#0", 20, 220);
    const bottomPin = appendMessage(content, "seg:u99#0", "a99#0", 4600, 4800);
    pinMessage({ mid: "m", sid: "s", id: "a99#0", lineId: "seg:u99#0", role: "assistant" }, "Input guard pin");

    const input = document.createElement("input");
    const textarea = document.createElement("textarea");
    const editable = document.createElement("div");
    editable.setAttribute("contenteditable", "true");
    editable.tabIndex = 0;
    document.body.append(input, textarea, editable);

    try {
      act(() => {
        root.render(
          <PinnedAnchorBar
            mid="m"
            sid="s"
            pins={getMessagePins("m", "s")}
            scroller={scroller}
            onJumpToPin={() => {}}
            onReturnToEnd={() => {}}
            onReturnToPosition={() => {}}
          />,
        );
      });

      act(() => {
        host.querySelector<HTMLButtonElement>("[data-pinned-anchor-jump]")!.click();
      });

      // Non-scroll keys outside inputs and scroll keys inside input / textarea / contenteditable must not mark readerScrolled.
      act(() => {
        window.dispatchEvent(new KeyboardEvent("keydown", { key: "a" }));
        window.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter" }));
        input.focus();
        input.dispatchEvent(new KeyboardEvent("keydown", { key: " ", bubbles: true }));
        input.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true }));
        textarea.focus();
        textarea.dispatchEvent(new KeyboardEvent("keydown", { key: "PageDown", bubbles: true }));
        editable.focus();
        editable.dispatchEvent(new KeyboardEvent("keydown", { key: " ", bubbles: true }));
        window.dispatchEvent(new KeyboardEvent("keydown", { key: "End" }));
      });

      // Programmatic scroll lands near bottom with pin in view -> return button must remain intact.
      scroller.scrollTop = 4560;
      bottomPin.getBoundingClientRect = () =>
        ({ top: 40, bottom: 240, left: 0, right: 500, width: 500, height: 200, x: 0, y: 40, toJSON: () => ({}) }) as DOMRect;
      act(() => {
        scroller.dispatchEvent(new Event("scroll"));
      });

      expect(host.querySelector("[data-pinned-anchor-bar]")).not.toBeNull();
      expect(host.querySelector("[data-pinned-anchor-return]")).not.toBeNull();
    } finally {
      input.remove();
      textarea.remove();
      editable.remove();
    }
  });

  it("ignores scroll keys targeting another SplitStage pane or dialog, while honoring keys targeting this pane", () => {
    const stage = document.createElement("div");
    const paneA = document.createElement("div");
    paneA.dataset.splitPane = "pane-a";
    const paneB = document.createElement("div");
    paneB.dataset.splitPane = "pane-b";
    paneB.dataset.focused = "true";

    const { scroller, content } = makeScroller(0, 400, 5000);
    appendMessage(content, "seg:u1#0", "a1#0", 20, 220);
    const bottomPin = appendMessage(content, "seg:u99#0", "a99#0", 4600, 4800);
    const ownBtn = document.createElement("button");
    ownBtn.type = "button";
    paneA.append(ownBtn, scroller);

    const otherBtn = document.createElement("button");
    otherBtn.type = "button";
    paneB.append(otherBtn);

    const dialog = document.createElement("div");
    dialog.setAttribute("role", "dialog");
    const dialogBtn = document.createElement("button");
    dialogBtn.type = "button";
    dialog.append(dialogBtn);

    stage.append(paneA, paneB, dialog);
    document.body.append(stage);

    try {
      pinMessage({ mid: "m", sid: "s", id: "a99#0", lineId: "seg:u99#0", role: "assistant" }, "Split pane pin");
      act(() => {
        root.render(
          <PinnedAnchorBar
            mid="m"
            sid="s"
            pins={getMessagePins("m", "s")}
            scroller={scroller}
            onJumpToPin={() => {}}
            onReturnToEnd={() => {}}
            onReturnToPosition={() => {}}
          />,
        );
      });

      const landNearBottom = () => {
        scroller.scrollTop = 4560;
        bottomPin.getBoundingClientRect = () =>
          ({ top: 40, bottom: 240, left: 0, right: 500, width: 500, height: 200, x: 0, y: 40, toJSON: () => ({}) }) as DOMRect;
        act(() => {
          scroller.dispatchEvent(new Event("scroll"));
        });
      };

      const resetTopAndJump = () => {
        scroller.scrollTop = 0;
        bottomPin.getBoundingClientRect = () =>
          ({ top: 4600, bottom: 4800, left: 0, right: 500, width: 500, height: 200, x: 0, y: 4600, toJSON: () => ({}) }) as DOMRect;
        act(() => {
          scroller.dispatchEvent(new Event("scroll"));
        });
        act(() => {
          host.querySelector<HTMLButtonElement>("[data-pinned-anchor-jump]")!.click();
        });
      };

      act(() => {
        host.querySelector<HTMLButtonElement>("[data-pinned-anchor-jump]")!.click();
      });

      // Scroll keys targeting the sibling pane (focused element or body fallback while sibling is focused)
      // or an external dialog must NOT mark this pane as readerScrolled.
      act(() => {
        otherBtn.focus();
        otherBtn.dispatchEvent(new KeyboardEvent("keydown", { key: "PageDown", bubbles: true }));
        window.dispatchEvent(new KeyboardEvent("keydown", { key: "End" }));
        otherBtn.blur();
        window.dispatchEvent(new KeyboardEvent("keydown", { key: "PageDown" }));
        dialogBtn.focus();
        dialogBtn.dispatchEvent(new KeyboardEvent("keydown", { key: "End", bubbles: true }));
      });

      landNearBottom();
      expect(host.querySelector("[data-pinned-anchor-return]")).not.toBeNull();

      // Focusing a control inside this pane and pressing End clears the return point when scrolling to bottom.
      act(() => {
        ownBtn.focus();
        ownBtn.dispatchEvent(new KeyboardEvent("keydown", { key: "End", bubbles: true }));
      });
      landNearBottom();
      expect(host.querySelector("[data-pinned-anchor-return]")).toBeNull();

      // Body-focused scroll key clears return point once this pane is the focused SplitStage pane.
      resetTopAndJump();
      expect(host.querySelector("[data-pinned-anchor-return]")).not.toBeNull();
      paneB.dataset.focused = "false";
      paneA.dataset.focused = "true";
      act(() => {
        ownBtn.blur();
        window.dispatchEvent(new KeyboardEvent("keydown", { key: "End" }));
      });
      landNearBottom();
      expect(host.querySelector("[data-pinned-anchor-return]")).toBeNull();
    } finally {
      stage.remove();
    }
  });

  it("ignores pointerdown on chat message content or empty scroller margin, while clearing after scrollbar track press", () => {
    const { scroller, content } = makeScroller(0, 400, 5000);
    Object.defineProperty(scroller, "clientWidth", { value: 584, configurable: true });
    Object.defineProperty(scroller, "offsetWidth", { value: 600, configurable: true });

    const topMsg = appendMessage(content, "seg:u1#0", "a1#0", 20, 220);
    const msgButton = document.createElement("button");
    msgButton.type = "button";
    topMsg.append(msgButton);
    const bottomPin = appendMessage(content, "seg:u99#0", "a99#0", 4600, 4800);
    pinMessage({ mid: "m", sid: "s", id: "a99#0", lineId: "seg:u99#0", role: "assistant" }, "Pointer scrollbar pin");

    act(() => {
      root.render(
        <PinnedAnchorBar
          mid="m"
          sid="s"
          pins={getMessagePins("m", "s")}
          scroller={scroller}
          onJumpToPin={() => {}}
          onReturnToEnd={() => {}}
          onReturnToPosition={() => {}}
        />,
      );
    });

    const firePointerDown = (target: Element, clientX: number) => {
      target.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true, clientX, clientY: 120 }));
    };

    const landNearBottom = () => {
      scroller.scrollTop = 4560;
      bottomPin.getBoundingClientRect = () =>
        ({ top: 40, bottom: 240, left: 0, right: 500, width: 500, height: 200, x: 0, y: 40, toJSON: () => ({}) }) as DOMRect;
      act(() => {
        scroller.dispatchEvent(new Event("scroll"));
      });
    };

    act(() => {
      host.querySelector<HTMLButtonElement>("[data-pinned-anchor-jump]")!.click();
    });

    // Clicking message body, a button inside a message, or empty centering margin of the scroller
    // must NOT mark readerScrolled.
    act(() => {
      firePointerDown(topMsg, 300);
      firePointerDown(topMsg, 592);
      firePointerDown(msgButton, 240);
      firePointerDown(scroller, 120);
    });
    landNearBottom();
    expect(host.querySelector("[data-pinned-anchor-return]")).not.toBeNull();

    // Pressing directly on the scroller's scrollbar gutter (clientX >= clientWidth) marks readerScrolled.
    act(() => {
      firePointerDown(scroller, 592);
    });
    landNearBottom();
    expect(host.querySelector("[data-pinned-anchor-return]")).toBeNull();

    // Overlay scrollbar (offsetWidth === clientWidth): center margin keeps return, right edge clears it.
    Object.defineProperty(scroller, "clientWidth", { value: 600, configurable: true });
    Object.defineProperty(scroller, "offsetWidth", { value: 600, configurable: true });
    scroller.scrollTop = 0;
    bottomPin.getBoundingClientRect = () =>
      ({ top: 4600, bottom: 4800, left: 0, right: 500, width: 500, height: 200, x: 0, y: 4600, toJSON: () => ({}) }) as DOMRect;
    act(() => {
      scroller.dispatchEvent(new Event("scroll"));
    });
    act(() => {
      host.querySelector<HTMLButtonElement>("[data-pinned-anchor-jump]")!.click();
    });
    act(() => {
      firePointerDown(scroller, 200);
    });
    landNearBottom();
    expect(host.querySelector("[data-pinned-anchor-return]")).not.toBeNull();

    act(() => {
      firePointerDown(scroller, 590);
    });
    landNearBottom();
    expect(host.querySelector("[data-pinned-anchor-return]")).toBeNull();
  });

  it("ignores wheel and touch scrolling consumed by a data-fold-scroll block, while clearing after main-chat wheel or touch", () => {
    const { scroller, content } = makeScroller(0, 400, 5000);
    const topMsg = appendMessage(content, "seg:u1#0", "a1#0", 20, 220);
    const fold = document.createElement("div");
    fold.setAttribute("data-fold-scroll", "");
    Object.defineProperty(fold, "clientHeight", { value: 120, configurable: true });
    Object.defineProperty(fold, "scrollHeight", { value: 400, configurable: true });
    fold.scrollTop = 0;
    const foldInner = document.createElement("p");
    foldInner.textContent = "Folded output";
    fold.append(foldInner);
    topMsg.append(fold);

    const bottomPin = appendMessage(content, "seg:u99#0", "a99#0", 4600, 4800);
    pinMessage({ mid: "m", sid: "s", id: "a99#0", lineId: "seg:u99#0", role: "assistant" }, "Fold scroll pin");

    act(() => {
      root.render(
        <PinnedAnchorBar
          mid="m"
          sid="s"
          pins={getMessagePins("m", "s")}
          scroller={scroller}
          onJumpToPin={() => {}}
          onReturnToEnd={() => {}}
          onReturnToPosition={() => {}}
        />,
      );
    });

    const landNearBottom = () => {
      scroller.scrollTop = 4560;
      bottomPin.getBoundingClientRect = () =>
        ({ top: 40, bottom: 240, left: 0, right: 500, width: 500, height: 200, x: 0, y: 40, toJSON: () => ({}) }) as DOMRect;
      act(() => {
        scroller.dispatchEvent(new Event("scroll"));
      });
    };

    const resetTopAndJump = () => {
      scroller.scrollTop = 0;
      bottomPin.getBoundingClientRect = () =>
        ({ top: 4600, bottom: 4800, left: 0, right: 500, width: 500, height: 200, x: 0, y: 4600, toJSON: () => ({}) }) as DOMRect;
      act(() => {
        scroller.dispatchEvent(new Event("scroll"));
      });
      act(() => {
        host.querySelector<HTMLButtonElement>("[data-pinned-anchor-jump]")!.click();
      });
    };

    const swipe = (type: string, clientY: number) =>
      new TouchEvent(type, { touches: [{ clientY } as Touch], bubbles: true });

    act(() => {
      host.querySelector<HTMLButtonElement>("[data-pinned-anchor-jump]")!.click();
    });

    // Wheel down/up and touch scroll inside a scrollable [data-fold-scroll], plus horizontal-only wheel,
    // must NOT mark the outer chat as readerScrolled.
    act(() => {
      foldInner.dispatchEvent(new WheelEvent("wheel", { deltaY: 120, bubbles: true }));
      fold.scrollTop = 80;
      foldInner.dispatchEvent(new WheelEvent("wheel", { deltaY: -120, bubbles: true }));
      foldInner.dispatchEvent(swipe("touchstart", 300));
      foldInner.dispatchEvent(swipe("touchmove", 250));
      foldInner.dispatchEvent(new TouchEvent("touchend", { bubbles: true }));
      topMsg.dispatchEvent(new WheelEvent("wheel", { deltaX: 80, deltaY: 0, bubbles: true }));
    });
    landNearBottom();
    expect(host.querySelector("[data-pinned-anchor-return]")).not.toBeNull();

    // Main-chat vertical wheel clears return point when scrolling near bottom.
    act(() => {
      topMsg.dispatchEvent(new WheelEvent("wheel", { deltaY: 120, bubbles: true }));
    });
    landNearBottom();
    expect(host.querySelector("[data-pinned-anchor-return]")).toBeNull();

    // Main-chat touchstart clears return point when scrolling near bottom.
    resetTopAndJump();
    act(() => {
      topMsg.dispatchEvent(swipe("touchstart", 300));
    });
    landNearBottom();
    expect(host.querySelector("[data-pinned-anchor-return]")).toBeNull();

    // Fold already scrolled to its bottom: downward wheel chains to outer chat and clears return point.
    resetTopAndJump();
    fold.scrollTop = 280;
    act(() => {
      foldInner.dispatchEvent(new WheelEvent("wheel", { deltaY: 120, bubbles: true }));
    });
    landNearBottom();
    expect(host.querySelector("[data-pinned-anchor-return]")).toBeNull();

    // Fold already scrolled to its bottom: upward finger drag (scrolling down) chains to outer chat.
    resetTopAndJump();
    fold.scrollTop = 280;
    act(() => {
      foldInner.dispatchEvent(swipe("touchstart", 300));
      foldInner.dispatchEvent(swipe("touchmove", 220));
      foldInner.dispatchEvent(new TouchEvent("touchend", { bubbles: true }));
    });
    landNearBottom();
    expect(host.querySelector("[data-pinned-anchor-return]")).toBeNull();
  });
});
