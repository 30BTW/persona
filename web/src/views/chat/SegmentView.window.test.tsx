// @vitest-environment jsdom
// Long chats mount completed rich bodies near the viewport, without moving their section anchors or withholding search hits.
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import * as api from "../../lib/api";
import { emptyTaskIndex } from "../../lib/tasks";
import { chatLines, type Segment } from "../../lib/turns";
import type { Item } from "../../lib/types";
import { ChatContext } from "./chat-context";
import { openToCall } from "./jump";
import { clearReveal, revealItem } from "./search-reveal";
import { SegmentView } from "./SegmentView";

vi.mock("../../ui/MarkdownOnDemand", () => ({ MarkdownOnDemand: ({ text }: { text: string }) => <div data-markdown>{text}</div> }));
vi.mock("./MessageActions", () => ({ MessageActions: ({ children }: { children?: ReactNode }) => <>{children}</> }));
vi.mock("./LazyFileCards", () => ({ LazyFileCards: () => null, LazyReplyFiles: () => null }));
vi.mock("./LazyTurnExtras", () => ({ LazyTurnImages: () => null, LazyReplyPorts: () => null, LazyTurnChanges: () => null }));
vi.mock("../../lib/message-send", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/message-send")>(), useMessageFeedback: () => "" }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

class FakeIntersectionObserver {
  static all: FakeIntersectionObserver[] = [];
  readonly observed = new Set<Element>();
  disconnected = false;
  constructor(private callback: IntersectionObserverCallback, readonly options?: IntersectionObserverInit) {
    FakeIntersectionObserver.all.push(this);
  }
  observe(el: Element) { this.observed.add(el); }
  unobserve(el: Element) { this.observed.delete(el); }
  disconnect() { this.disconnected = true; this.observed.clear(); }
  fire(isIntersecting: boolean) {
    this.callback([{ isIntersecting } as IntersectionObserverEntry], this as unknown as IntersectionObserver);
  }
}

function segment(work: Item[] = []): Segment {
  const items: Item[] = [
    { id: "u1#0", seq: 1, role: "user", kind: "text", text: "Find the synthetic question" },
    ...work,
    { id: "a2#0", seq: 2 + work.length, role: "assistant", kind: "text", text: "The **synthetic answer** is ready." },
  ];
  const line = chatLines(items).find((l) => l.kind === "segment");
  if (!line || line.kind !== "segment") throw new Error("fixture has no exchange");
  return line.seg;
}

describe("deferred long-chat exchanges", () => {
  let scroller: HTMLDivElement;
  let host: HTMLDivElement;
  let root: Root;
  const offscreen = vi.fn(() => vi.fn());
  const windowDrawn = vi.fn();

  beforeEach(() => {
    FakeIntersectionObserver.all = [];
    vi.stubGlobal("IntersectionObserver", FakeIntersectionObserver);
    scroller = document.createElement("div");
    scroller.setAttribute("data-chat-scroll", "");
    host = document.createElement("div");
    scroller.append(host);
    document.body.append(scroller);
    root = createRoot(host);
  });

  afterEach(async () => {
    await act(async () => root.unmount());
    scroller.remove();
    clearReveal();
    vi.unstubAllGlobals();
    offscreen.mockClear();
    windowDrawn.mockClear();
  });

  function draw(seg: Segment, watch?: typeof offscreen, live = false, collaborationRoles?: boolean) {
    root.render(
      <ChatContext.Provider value={{ tasks: emptyTaskIndex(), subagents: [], scope: "m/s:", windowHistory: true, windowDrawn, collaborationRoles }}>
        <SegmentView seg={seg} live={live} mid="m" sid="s" streaming={live ? "Live synthetic words" : undefined} expandFold={async () => {}} offscreen={watch} />
      </ChatContext.Provider>,
    );
  }

  it("makes collaboration a directly reachable sibling of folded tools only when enabled", async () => {
    const seg = segment([
      { id: "read#0", seq: 2, role: "assistant", kind: "tool_use", tool_name: "Read", tool_use_id: "read" },
      { id: "role#0", seq: 3, role: "assistant", kind: "tool_use", tool_name: "mcp__persona__task_spawn", tool_use_id: "review", tool_input: { tier: "review", title: "Check the outline" } },
      { id: "result#0", seq: 4, role: "user", kind: "tool_result", tool_use_id: "review", text: '{"session_id":"review-session","launch":{"preset":"review"}}' },
    ]);
    const role = () => host.querySelector('[data-collaboration-role="review"]');
    await act(async () => draw(seg, undefined, false, true));
    await act(async () => vi.dynamicImportSettled());
    expect(role()?.parentElement).toBe(host.querySelector("[data-segment]"));
    expect(role()?.getAttribute("data-tool-use")).toBe("review");
    expect(role()?.querySelector("button")?.getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector('[data-tool-use="read"]')).toBeNull();
    await act(async () => expect(openToCall("m/s:", "review")).toBe(true));
    expect(host.querySelector('[data-tool-use="read"]')).toBeNull();

    await act(async () => draw(seg, undefined, false, false));
    expect(role()).toBeNull();
    expect(host.querySelector('[data-tool-use="review"]')).toBeNull();
    await act(async () => expect(openToCall("m/s:", "review")).toBe(true));
    expect(host.querySelector('[data-work-group] [data-action-row][data-tool-use="review"]')).not.toBeNull();
    expect(role()).toBeNull();
  });

  it("keeps the section and estimate, mounts near the viewport, and stays mounted", async () => {
    const seg = segment();
    await act(async () => draw(seg, offscreen));
    const section = host.querySelector("section[data-segment]");
    expect(section?.getAttribute("style")).toContain("--seg-est");
    expect(host.querySelector("[data-segment-placeholder]")?.textContent).toContain("Find the synthetic question");
    expect(host.querySelector("[data-segment-placeholder]")?.getAttribute("style")).toContain("block-size: var(--seg-est)");
    expect(host.querySelector("[data-markdown]")).toBeNull();
    const observer = FakeIntersectionObserver.all[0]!;
    expect(observer.options).toMatchObject({ root: scroller, rootMargin: "100% 0px" });
    expect(observer.observed.has(section!)).toBe(true);

    await act(async () => observer.fire(true));
    expect(host.querySelector("[data-segment-placeholder]")).toBeNull();
    expect(host.querySelector("[data-markdown]")?.textContent).toBe("The **synthetic answer** is ready.");
    expect(windowDrawn).toHaveBeenCalledWith(section, 0);
    expect(observer.disconnected).toBe(true);
    await act(async () => draw(seg, offscreen));
    expect(host.querySelector("[data-markdown]")).not.toBeNull();
  });

  it("keeps a promoted relay's original out of its deferred placeholder", async () => {
    const original = "Synthetic relay transport details\n".repeat(8).trim();
    const seg = segment();
    seg.user = { ...seg.user!, text: original, source: { kind: "conversation", title: "Synthetic source" }, promotedRelay: true };
    await act(async () => draw(seg, offscreen));
    expect(host.querySelector("[data-segment-placeholder]")?.textContent).not.toContain(original);

    await act(async () => FakeIntersectionObserver.all[0]!.fire(true));
    await act(async () => vi.dynamicImportSettled());
    const source = host.querySelector('[data-message-source="conversation"]');
    expect(source?.textContent).not.toContain(original);
    const disclosure = source?.querySelector<HTMLButtonElement>("button[aria-expanded]");
    expect(disclosure?.getAttribute("aria-expanded")).toBe("false");
    expect(source?.querySelector("[data-markdown]")).toBeNull();
    await act(async () => disclosure!.click());
    expect(source?.querySelector("[data-markdown]")?.textContent).toContain("Synthetic relay transport details");
  });

  it("uses a localized promoted Inbox source header and discloses its original on request", async () => {
    await initI18n("zh-Hans");
    const seg = segment();
    const original = 'Inbox auto-forward fallback for task "Review" (todo-demo)\nCanonical URL: https://example.com/review';
    seg.user = { ...seg.user!, id: "legacy-inbox-notice", text: original, source: { kind: "notice", title: "Task Review" }, promotedRelay: true };
    await act(async () => draw(seg));
    await act(async () => vi.dynamicImportSettled());
    const source = host.querySelector('[data-message-source="notice"]');
    const disclosure = source?.querySelector<HTMLButtonElement>("button[aria-expanded]");
    expect(source?.textContent).toContain("已转交督办");
    expect(source?.textContent).toContain("Review");
    expect(source?.textContent).not.toContain("Task Review");
    expect(source?.textContent).not.toContain("Canonical URL");
    await act(async () => disclosure!.click());
    expect(source?.querySelector("[data-markdown]")?.textContent).toContain("Canonical URL");
    await act(async () => disclosure!.click());
    expect(source?.textContent).not.toContain("Canonical URL");
  });

  it("discloses a promoted scheduled prompt and a promoted extension's original event", async () => {
    const detail = "Fictional original source details.";
    for (const [kind, injectedKind] of [["patrol", "followup"], ["extension", "extension_event"]]) {
      const seg = segment();
      seg.user = {
        ...seg.user!, id: kind, source: { kind, title: "Release desk" }, promotedRelay: true,
        injected: { kind: injectedKind, line: "Source summary", detail }, promptHidden: kind === "patrol",
      };
      await act(async () => draw(seg));
      await act(async () => vi.dynamicImportSettled());
      const source = host.querySelector(`[data-message-source="${kind}"]`);
      expect(source?.textContent).not.toContain(detail);
      await act(async () => source?.querySelector<HTMLButtonElement>("button[aria-expanded]")?.click());
      expect(source?.querySelector("[data-markdown]")?.textContent).toContain(detail);
    }
  });

  it("loads a shortened promoted source when the reader opens it", async () => {
    const seg = segment();
    const preview: Item = { id: "historical-notice", seq: 1, role: "user", kind: "text", text: "Source preview", full_size: 20_000 };
    const load = vi.spyOn(api, "fullItem").mockResolvedValue({ ...preview, text: "The full historical source" });
    try {
      seg.user = { ...seg.user!, id: preview.id, text: preview.text!, source: { kind: "notice" }, rawInput: [preview], promotedRelay: true };
      await act(async () => draw(seg));
      await act(async () => vi.dynamicImportSettled());
      const source = host.querySelector('[data-message-source="notice"]');
      expect(load).not.toHaveBeenCalled();
      await act(async () => source?.querySelector<HTMLButtonElement>("button[aria-expanded]")?.click());
      expect(load).toHaveBeenCalledWith("m", "s", preview.id);
      expect(source?.querySelector("[data-markdown]")?.textContent).toBe("The full historical source");
    } finally {
      load.mockRestore();
    }
  });

  it("mounts the exact search target immediately and keeps it after reveal clears", async () => {
    await act(async () => draw(segment(), offscreen));
    expect(host.querySelector('[data-items="a2#0"]')).toBeNull();
    await act(async () => revealItem("m/s:", "a2#0"));
    expect(host.querySelector("[data-segment-placeholder]")).toBeNull();
    expect(host.querySelector('[data-items="a2#0"]')).not.toBeNull();
    await act(async () => clearReveal());
    expect(host.querySelector('[data-items="a2#0"]')).not.toBeNull();
  });

  it.each([false, true])("does not defer an immediately drawn exchange (live=%s), including when it later becomes off-screen", async (live) => {
    const seg = segment();
    await act(async () => draw(seg, undefined, live));
    expect(host.querySelector("[data-segment-placeholder]")).toBeNull();
    expect(host.textContent).toContain(live ? "Live synthetic words" : "The **synthetic answer** is ready.");
    expect(FakeIntersectionObserver.all).toHaveLength(0);

    await act(async () => draw(seg, offscreen, live));
    expect(host.querySelector("[data-segment-placeholder]")).toBeNull();
    expect(FakeIntersectionObserver.all).toHaveLength(0);
  });
});
