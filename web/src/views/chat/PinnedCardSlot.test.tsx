// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { applyView, setHub } from "../../lib/assistant-views";
import type { AssistantView, View } from "../../lib/extension-wire";
import { withoutLeadingStatus, type UIView } from "../../lib/extension-ui";
import { coverFrom, endRoom, leaveRoom, pinnedCounts, pinnedStatus, snappedHeight } from "./PinnedCard";
import { PinnedCardSlot, pinnedCard, usePinnedCardShown } from "./PinnedCardSlot";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

// The card itself is the shared renderer's (ui/AssistantCard.tsx): three blocks, each marked where the open card's
// height may end, as the renderer marks them in the pinned card (views/extensions/pinned-look.ts).
vi.mock("../../ui/AssistantCard", () => ({
  LiveCard: ({ id, pinned }: { id: string; pinned?: boolean }) => (
    <div data-testid="live-card" data-pinned={pinned ? "yes" : "no"}>
      {id}
      {[1, 2, 3].map((n) => <div key={n} data-pinned-break="" data-block={n} />)}
    </div>
  ),
}));

const view = (title: string): View => ({
  title,
  sections: [
    { key: "status", items: [{ type: "text", text: "Updated 18:38", style: "caption" }] },
    { key: "decide", title: "Waiting for your decision", icon: "bell", icon_color: "blue", items: [{ type: "row", title: "Merge the login fix now?" }] },
  ],
  // the fallback says other words on purpose: the card's count row never reads them
  fallback: `${title}\nAs of this morning\nWaiting for your decision: 1`,
  counts: [
    { label: "Your call", count: 1, color: "blue" },
    { label: "No reply", count: 1, color: "orange" },
    { label: "Done", count: 3, color: "green" },
    { label: "To sort", count: 2, color: "purple" },
  ],
});

const card = (id: string, at: string, pin?: "top", title = "While you were away"): AssistantView => ({
  id, conversation: "main", version: 1, created_at: at, updated_at: at, ...(pin ? { pin } : {}), view: view(title),
});

describe("a card pinned to the top of its conversation (#23000)", () => {
  it("is the newest card the hub pins", () => {
    const views = {
      a: card("a", "2026-12-04T10:00:00Z", "top"),
      b: card("b", "2026-12-04T11:00:00Z", "top"),
      c: card("c", "2026-12-04T12:00:00Z"),
    };
    expect(pinnedCard(views)?.id).toBe("b");
    expect(pinnedCard({ c: views.c })).toBeUndefined();
    expect(pinnedCard({ d: { ...views.c, pin: "side" as unknown as "top" } })).toBeUndefined();
  });

  it("says the text of its leading status section and the hub's counts, never its fallback's lines", () => {
    const v = view("While you were away");
    expect(pinnedStatus(v)).toBe("Updated 18:38");
    // a status section that does not lead, or none: no status
    expect(pinnedStatus({ ...v, sections: [v.sections[1], v.sections[0]] })).toBe("");
    expect(pinnedStatus({ ...v, sections: [] })).toBe("");
    expect(pinnedCounts(v).map((c) => `${c.count} ${c.label}`)).toEqual(["1 Your call", "1 No reply", "3 Done", "2 To sort"]);
    // at most four, as they come; a count the hub could not have sent is left out
    const odd = [...v.counts!, { label: "Fifth", count: 5 }];
    expect(pinnedCounts({ ...v, counts: [{ label: "Bad", count: Number.NaN }, ...odd] }).map((c) => c.label)).toEqual(["Your call", "No reply", "Done", "To sort"]);
    expect(pinnedCounts({ ...v, counts: undefined })).toEqual([]);
  });

  it("open, the card leaves out only a leading status section, which the count row says", () => {
    const status = { key: "status", items: [] };
    const working = { key: "working", title: "In progress", items: [] };
    const v: UIView = { title: "While you were away", sections: [status, working] };
    expect(withoutLeadingStatus(v).sections.map((s) => s.key)).toEqual(["working"]);
    expect(withoutLeadingStatus({ ...v, sections: [working, status] }).sections.map((s) => s.key)).toEqual(["working", "status"]);
  });

  it("open, ends its height under the lowest block that fits, so no row is cut in half", () => {
    // all of it fits: no height of its own
    expect(snappedHeight(300, 400, [100, 200, 300])).toBeUndefined();
    // taller than the limit: down to the lowest block's bottom under it
    expect(snappedHeight(900, 540, [120, 250, 380, 560, 900])).toBe(380);
    expect(snappedHeight(900, 540, [540, 900])).toBe(540);
    // a block past the limit by no more than its own padding still fits, cut to the limit
    expect(snappedHeight(900, 540, [300, 543, 900])).toBe(540);
    expect(snappedHeight(900, 540, [300, 546, 900])).toBe(300);
    // not even the first block fits: the limit cuts it
    expect(snappedHeight(900, 540, [700, 900])).toBeUndefined();
  });

  it("open, leaves the conversation room for its newest turn, but keeps at least half of its own limit", () => {
    expect(leaveRoom(540, 0)).toBe(540);
    expect(leaveRoom(540, -80)).toBe(540);
    expect(leaveRoom(540, 137)).toBe(403);
    expect(leaveRoom(540, 400)).toBe(270);
  });

  it("resting, hides what crosses the conversation's top edge down to the gap under it", () => {
    // nothing crosses the edge (488): nothing hidden
    expect(coverFrom(488, 124, [{ top: 500, bottom: 520 }, { top: 440, bottom: 480 }])).toBe(0);
    // a reminder card (465-528) and its first line cross it: hidden to the card's bottom, and a pixel
    expect(coverFrom(488, 124, [{ top: 465, bottom: 528 }, { top: 479, bottom: 495 }, { top: 505, bottom: 520 }])).toBe(41);
    // a box reaching more than half of the conversation below the edge is left to the fade; its crossing line is not
    expect(coverFrom(488, 124, [{ top: 300, bottom: 700 }, { top: 480, bottom: 500 }])).toBe(13);
  });

  it("open and scrolled to its end, rests with a whole section or row under the count row", () => {
    // all of it fits: no room
    expect(endRoom(300, 400, [0, 120])).toBe(0);
    // its plain end (360) would cut the row starting at 340: blank room up to the next start, 480
    expect(endRoom(900, 540, [0, 210, 340, 480, 860])).toBe(120);
    // the next start past the plain end would leave more than half of it blank: it rests where it falls
    expect(endRoom(900, 540, [0, 210, 340, 700])).toBe(0);
  });

  describe("the card", () => {
    let host: HTMLDivElement;
    let root: Root;
    beforeEach(async () => {
      await initI18n("en");
      setHub("hub-1");
      host = document.createElement("div");
      document.body.appendChild(host);
      root = createRoot(host);
    });
    afterEach(() => {
      act(() => root.unmount());
      host.remove();
    });

    function Probe() {
      return <span data-testid="probe">{usePinnedCardShown("main") ? "pinned" : "inline"}</span>;
    }
    const q = <T extends HTMLElement = HTMLElement>(id: string) => host.querySelector<T>(`[data-testid="${id}"]`);

    it("folds to its title, status and counts, opens in place under its count row, and folds by the row", async () => {
      await act(async () => root.render(<><PinnedCardSlot conversation="main" /><Probe /></>));
      expect(q("pinned-card")).toBeNull();
      expect(q("probe")?.textContent).toBe("inline");

      await act(async () => applyView("main", card("view_progress_run_1", "2026-12-04T10:00:00Z", "top")));
      await vi.waitFor(() => expect(q("pinned-card")).not.toBeNull());
      expect(q("probe")?.textContent).toBe("pinned");

      // folded: the title, the status section's words (not the fallback's), and the hub's four counts in their colors
      const toggle = q<HTMLButtonElement>("pinned-card-toggle")!;
      expect(toggle.textContent).toContain("While you were away");
      expect(q("pinned-card-status")?.textContent).toBe("Updated 18:38");
      expect(toggle.textContent).not.toContain("As of this morning");
      const counts = [...host.querySelectorAll<HTMLElement>('[data-testid="pinned-card-count"]')];
      expect(counts.map((c) => c.textContent)).toEqual(["1Your call", "1No reply", "3Done", "2To sort"]);
      expect((counts[0].firstElementChild as HTMLElement).style.color).toContain("--hue-blue");
      expect((counts[3].firstElementChild as HTMLElement).style.color).toContain("--hue-purple");
      // one button, named for the card with its status and counts
      expect(toggle.getAttribute("aria-expanded")).toBe("false");
      expect(toggle.getAttribute("aria-label")).toBe("Open While you were away, Updated 18:38, 1 Your call, 1 No reply, 3 Done, 2 To sort");
      expect(q("pinned-card-panel")).toBeNull();
      expect(q("live-card")).toBeNull();

      // in the page's flow: nothing of it is laid over the conversation, and it has no shadow, line or fade
      const drawn = [q("pinned-card")!, ...q("pinned-card")!.querySelectorAll<HTMLElement>("*")];
      for (const el of drawn) expect(el.getAttribute("class") ?? "").not.toMatch(/\b(absolute|fixed|sticky|shadow-[\w-]+|border-b)\b/);

      // open: the card under the count row, the row still on top; the card drawn in the pinned card's look
      await act(async () => toggle.click());
      expect(toggle.getAttribute("aria-expanded")).toBe("true");
      expect(toggle.getAttribute("aria-label")).toMatch(/^Fold While you were away, /);
      const panel = q("pinned-card-panel")!;
      expect(toggle.getAttribute("aria-controls")).toBe(panel.id);
      expect(toggle.parentElement).toBe(panel.parentElement);
      expect(toggle.compareDocumentPosition(panel) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
      expect(panel.className).toContain("max-h-[60vh]");
      expect(panel.getAttribute("style") ?? "").not.toContain("mask");
      for (const el of [panel, ...panel.querySelectorAll<HTMLElement>("*")]) expect(el.getAttribute("class") ?? "").not.toMatch(/\b(absolute|fixed|shadow-[\w-]+)\b/);
      expect(q("live-card")?.dataset.pinned).toBe("yes");

      // a press elsewhere or Escape leaves it as it is: only the count row folds it
      await act(async () => document.body.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true })));
      await act(async () => document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" })));
      expect(toggle.getAttribute("aria-expanded")).toBe("true");
      await act(async () => toggle.click());
      expect(toggle.getAttribute("aria-expanded")).toBe("false");
      expect(q("pinned-card-panel")).toBeNull();

      // A newer version without the pin (a newer run took it): the card goes and the transcript draws it again.
      await act(async () => applyView("main", { ...card("view_progress_run_1", "2026-12-04T10:00:00Z"), version: 2 }));
      expect(q("pinned-card")).toBeNull();
      expect(q("probe")?.textContent).toBe("inline");
    });

    it("keeps open across a new version of the card, and a newer card arrives folded", async () => {
      await act(async () => root.render(<PinnedCardSlot conversation="main" />));
      await act(async () => applyView("main", card("view_progress_run_2", "2026-12-04T10:00:00Z", "top")));
      await vi.waitFor(() => expect(q("pinned-card-toggle")).not.toBeNull());
      await act(async () => q<HTMLButtonElement>("pinned-card-toggle")!.click());
      await act(async () => applyView("main", { ...card("view_progress_run_2", "2026-12-04T10:00:00Z", "top"), version: 2 }));
      expect(q("pinned-card-toggle")?.getAttribute("aria-expanded")).toBe("true");

      await act(async () => applyView("main", card("view_progress_run_3", "2026-12-04T11:00:00Z", "top")));
      await vi.waitFor(() => expect(q("live-card")).toBeNull());
      expect(q("pinned-card-toggle")?.getAttribute("aria-expanded")).toBe("false");
      expect(q("pinned-card-panel")).toBeNull();
    });

    it("open, snaps its height to the bottom of the lowest block under the limit, and again as the window changes", async () => {
      await act(async () => root.render(<PinnedCardSlot conversation="main" />));
      await act(async () => applyView("main", card("view_progress_run_4", "2026-12-04T12:00:00Z", "top")));
      await vi.waitFor(() => expect(q("pinned-card-toggle")).not.toBeNull());
      await act(async () => q<HTMLButtonElement>("pinned-card-toggle")!.click());
      const panel = q("pinned-card-panel")!;
      // what the browser would lay out: 900 px of card under a 540 px limit, its blocks ending at 250, 520 and 900
      let most = 540;
      Object.defineProperties(panel, {
        clientHeight: { get: () => most, configurable: true },
        scrollHeight: { value: 900, configurable: true },
      });
      // laid out inside the panel (its offset parent), by layout: a block fading in is not where its picture is yet
      const bottoms = [250, 520, 900];
      for (const block of panel.querySelectorAll<HTMLElement>("[data-pinned-break]")) {
        const bottom = bottoms[Number(block.dataset.block) - 1];
        Object.defineProperties(block, {
          offsetParent: { value: panel },
          offsetTop: { value: bottom - 40 },
          offsetHeight: { value: 40 },
          getBoundingClientRect: { value: () => ({ top: bottom + 8, bottom: bottom + 48 }) },
        });
      }

      await act(async () => window.dispatchEvent(new Event("resize")));
      expect(panel.style.height).toBe("520px");
      // a shorter window: the limit falls under the second block, so the card ends under the first
      most = 400;
      await act(async () => window.dispatchEvent(new Event("resize")));
      expect(panel.style.height).toBe("250px");
    });

    it("open, leaves the conversation under it room for its newest turn, and rests its own scroll once scrolled", async () => {
      // the page as ChatView lays it out: the card's slot, then the conversation, its newest turn in a wrapper
      const page = document.createElement("div");
      host.appendChild(page);
      const pageRoot = createRoot(page);
      await act(async () =>
        pageRoot.render(
          <>
            <PinnedCardSlot conversation="main" />
            <div data-chat-scroll>
              <div data-chat-content style={{ paddingBottom: "40px" }}>
                <section data-turn="older" />
                <div style={{ display: "contents" }}>
                  <section data-turn="newest" />
                </div>
              </div>
            </div>
          </>,
        ),
      );
      await act(async () => applyView("main", card("view_progress_run_5", "2026-12-04T13:00:00Z", "top")));
      await vi.waitFor(() => expect(page.querySelector('[data-testid="pinned-card-toggle"]')).not.toBeNull());
      // what the browser would lay out: the conversation 83 px tall with the card open, its newest turn 156 px
      const chat = page.querySelector<HTMLElement>("[data-chat-scroll]")!;
      Object.defineProperty(chat, "clientHeight", { get: () => 83, configurable: true });
      for (const turn of page.querySelectorAll<HTMLElement>("[data-turn]"))
        Object.defineProperty(turn, "getBoundingClientRect", { value: () => ({ top: 0, bottom: 156, height: 156 }) });
      await act(async () => page.querySelector<HTMLButtonElement>('[data-testid="pinned-card-toggle"]')!.click());
      const panel = page.querySelector<HTMLElement>('[data-testid="pinned-card-panel"]')!;
      Object.defineProperties(panel, {
        clientHeight: { get: () => 540, configurable: true },
        scrollHeight: { value: 900, configurable: true },
      });
      const bottoms = [250, 520, 900];
      for (const block of panel.querySelectorAll<HTMLElement>("[data-pinned-break]")) {
        const bottom = bottoms[Number(block.dataset.block) - 1];
        Object.defineProperties(block, { offsetParent: { value: panel }, offsetTop: { value: bottom - 40 }, offsetHeight: { value: 40 } });
      }
      await act(async () => window.dispatchEvent(new Event("resize")));
      // the conversation lacks 156 + 40 + 24 - 83 = 137 px: the limit falls from 540 to 403, under the second block
      expect(panel.style.height).toBe("250px");
      // the end rests on the start that follows the plain end (360): the third block's, at 480
      expect(panel.querySelector<HTMLElement>(":scope > div")!.style.paddingBottom).toBe("120px");
      // its scroll rests on its stops only once a hand scrolls it, not while it opens
      expect(panel.hasAttribute("data-pinned-scroll")).toBe(false);
      await act(async () => panel.dispatchEvent(new WheelEvent("wheel", { bubbles: true, deltaY: 120 })));
      expect(panel.hasAttribute("data-pinned-scroll")).toBe(true);
      act(() => pageRoot.unmount());
    });

    it("hides what crosses the conversation's top edge once it rests, and only fades it while it scrolls", async () => {
      const page = document.createElement("div");
      host.appendChild(page);
      const pageRoot = createRoot(page);
      await act(async () =>
        pageRoot.render(
          <>
            <PinnedCardSlot conversation="main" />
            <div data-chat-scroll>
              <div data-chat-content>
                <div data-item="reminder" style={{ backgroundColor: "rgb(240, 240, 242)" }}>Reminder added</div>
                <section data-item="newest">Newest turn</section>
              </div>
            </div>
          </>,
        ),
      );
      // what the browser would lay out: the conversation's top edge at 488, 249 px tall, a reminder card crossing it
      const chat = page.querySelector<HTMLElement>("[data-chat-scroll]")!;
      Object.defineProperties(chat, {
        clientHeight: { get: () => 249, configurable: true },
        getBoundingClientRect: { value: () => ({ top: 488, bottom: 737, height: 249 }) },
      });
      Object.defineProperty(page.querySelector('[data-item="reminder"]')!, "getBoundingClientRect", { value: () => ({ top: 465, bottom: 528, height: 63 }) });
      Object.defineProperty(page.querySelector('[data-item="newest"]')!, "getBoundingClientRect", { value: () => ({ top: 542, bottom: 697, height: 155 }) });
      await act(async () => applyView("main", card("view_progress_run_6", "2026-12-04T14:00:00Z", "top")));
      await vi.waitFor(() => expect(chat.style.getPropertyValue("--pinned-cover")).toBe("41px"));
      expect(chat.style.getPropertyValue("--pinned-fade")).toBe("0px");
      // scrolling: the edge only fades; resting again: hidden again
      await act(async () => chat.dispatchEvent(new Event("scroll")));
      expect(chat.style.getPropertyValue("--pinned-cover")).toBe("");
      await vi.waitFor(() => expect(chat.style.getPropertyValue("--pinned-cover")).toBe("41px"));
      // no pinned card: nothing hidden
      act(() => pageRoot.unmount());
      expect(chat.style.getPropertyValue("--pinned-cover")).toBe("");
    });
  });
});
