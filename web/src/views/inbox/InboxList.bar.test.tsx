// @vitest-environment jsdom
// The Inbox's section bar (docs/assistant/inbox.md "Section bar", #9053): it opens on 需要你, each choice shows its
// section alone with its title as a heading, the counts are in their tones and spoken with the names, the arrow keys
// move along it, a search shows 全部 and clearing it goes back, a choice with nothing in it says so in its own words,
// and the grouping is its trailing menu. The rules themselves are replayed from spec/fixtures/inbox (lib/inbox-bar.test.ts).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});

const hub = vi.hoisted(() => ({ items: [] as unknown[], waiting: true }));
vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: (path: string) => {
    if (path === "/mail/accounts") return Promise.resolve({ accounts: [{ id: "a1", email: "me@example.com" }] });
    if (path.startsWith("/inbox?")) return Promise.resolve({ items: hub.items });
    return Promise.resolve({});
  },
}));
// an agent waiting on you, counted in 需要你
vi.mock("../../lib/store", async (orig) => {
  const m = await orig<typeof import("../../lib/store")>();
  const interactions = [{ id: "ix1", machine_id: "m", session_id: "s1", session_title: "改登录页", kind: "question" }];
  return { ...m, useStore: <T,>(sel: (s: ReturnType<typeof m.getState>) => T) => m.useStore((s) => sel({ ...s, loaded: true, interactions: (hub.waiting ? interactions : []) as never })) };
});

import { InboxList } from "./InboxList";
import { barFade } from "./InboxBar";
import { t } from "../../i18n";
import { reloadInbox, resetInboxForTests, type InboxChannelKind, type InboxItem } from "../../lib/inbox";
import { resetMailForTests } from "../../lib/mail";
import { edgeMask } from "../chat/edge-fade";
import { renderToStaticMarkup } from "react-dom/server";
import { Icon } from "../../ui/icons";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const item = (id: string, patch: Partial<InboxItem> = {}): InboxItem => ({
  id, source: "lark", kind: "group", account: "feishu", account_name: "Lark", title: `chat ${id}`, preview: "text", count: 1,
  updated_at: "2026-11-09T04:00:00Z", tier: "action", version: `v-${id}`, lark: { feed_id: id, is_group: true }, ...patch,
});
// 需要你: two items (and the agent); 进行中: one; 知悉即可: two; 已折叠: one; 已处理: one
const everySection = () => [
  item("a1", { summary: "合同条款确认" }), item("a2"), item("w1", { status: "working" }), item("f1", { tier: "fyi" }),
  item("f2", { tier: "fyi", summary: "合同的附件" }), item("n1", { tier: "noise" }), item("d1", { done_at: "2026-11-09T05:00:00Z", done_by: "user" }),
];

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); });
};
const choices = () => [...host.querySelectorAll<HTMLButtonElement>("[data-bar-choice]")];
const choice = (id: string) => host.querySelector<HTMLButtonElement>(`[data-bar-choice="${id}"]`)!;
const chosen = () => choices().find((b) => b.getAttribute("aria-checked") === "true")?.dataset.barChoice;
const sections = () => [...host.querySelectorAll<HTMLElement>("[data-section]")].map((s) => s.dataset.section);
const pick = (id: string) => act(() => choice(id).click());
const key = (el: HTMLElement, k: string) => act(() => { el.dispatchEvent(new KeyboardEvent("keydown", { key: k, bubbles: true })); });
const typeSearch = async (text: string) => {
  const input = host.querySelector<HTMLInputElement>('input[aria-label="搜索收件箱"]')!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, text);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await flush();
};
const show = async () => {
  act(() => root.render(<InboxList />));
  await flush();
};

beforeEach(() => {
  hub.items = everySection();
  hub.waiting = true;
  localStorage.clear();
  resetInboxForTests();
  resetMailForTests();
  vi.stubGlobal("CSS", { escape: (v: string) => v });
  Element.prototype.scrollIntoView = vi.fn();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  localStorage.clear();
});

describe("the Inbox's section bar (#9053)", () => {
  it("opens on 需要你, with each count in its tone and spoken with its choice's name", async () => {
    await show();
    const bar = host.querySelector('[role="radiogroup"]')!;
    expect(bar.getAttribute("aria-label")).toBe("分段");
    // over the list's scroller, so it stays in sight
    expect(bar.closest("[data-inbox-list-scroll]")).toBeNull();
    // 已折叠 has a choice of its own while it has a row, before 已处理
    expect(choices().map((b) => b.dataset.barChoice)).toEqual(["action", "working", "fyi", "noise", "done", "all"]);
    expect(choices().map((b) => b.textContent)).toEqual(["需要你3", "进行中1", "知悉即可2", "已折叠1", "已处理", "全部"]);
    expect(chosen()).toBe("action");
    expect(choices().map((b) => b.tabIndex)).toEqual([0, -1, -1, -1, -1, -1]);
    expect(choices().map((b) => b.getAttribute("aria-label"))).toEqual(["需要你，3", "进行中，1", "知悉即可，2", "已折叠，1", null, null]);
    // the blue of 需要你 (the agent waiting counts), the neutral tone for the rest; the number is in the name, not read twice
    const badge = (id: string) => choice(id).querySelector<HTMLElement>("[data-count-badge]");
    expect([badge("action")?.dataset.countBadge, badge("working")?.dataset.countBadge, badge("fyi")?.dataset.countBadge, badge("noise")?.dataset.countBadge]).toEqual(["needs", "neutral", "neutral", "neutral"]);
    expect(badge("action")?.getAttribute("aria-hidden")).toBe("true");
    expect(badge("done")).toBeNull();
    // only 需要你 is drawn, its title a heading that doesn't fold
    expect(sections()).toEqual(["action"]);
    expect(host.querySelector('[data-section="action"] h3')?.textContent).toContain("需要你");
    expect(host.querySelector('[data-section="action"] > div > button[aria-expanded]')).toBeNull();
  });

  it("shows 已折叠 alone and open under its own choice, and folded at the end of 全部 as before", async () => {
    await show();
    pick("noise");
    expect(chosen()).toBe("noise");
    expect(sections()).toEqual(["noise"]);
    const noise = host.querySelector('[data-section="noise"]')!;
    expect(noise.querySelector("h3")?.textContent).toContain("已折叠");
    expect(noise.querySelector(":scope > div > button[aria-expanded]")).toBeNull(); // a heading that doesn't fold
    expect([...noise.querySelectorAll("[data-item]")].map((r) => r.getAttribute("data-item"))).toEqual(["n1"]);
    pick("all");
    expect(host.querySelector('[data-section="noise"] > div > button[aria-expanded]')?.getAttribute("aria-expanded")).toBe("false");
  });

  it("shows a choice's section alone with its title's actions, and 全部 stacks them all as before", async () => {
    await show();
    pick("fyi");
    expect(chosen()).toBe("fyi");
    expect(sections()).toEqual(["fyi"]);
    const fyi = host.querySelector('[data-section="fyi"]')!;
    expect(fyi.querySelector("h3")?.textContent).toContain("知悉即可");
    expect([...fyi.querySelectorAll("button")].some((b) => b.textContent === "全部设为已看")).toBe(true);
    expect([...fyi.querySelectorAll("[data-item]")].map((r) => r.getAttribute("data-item"))).toEqual(["f1", "f2"]);

    pick("done");
    expect(sections()).toEqual(["done"]);
    expect(host.querySelector('[data-section="done"] h3')?.textContent).toContain("已处理");
    expect(host.querySelector('[data-section="done"] [data-item="d1"]')?.closest("[inert]")).toBeNull();

    pick("all");
    expect(sections()).toEqual(["action", "working", "fyi", "noise", "done"]);
    const folds = (k: string) => host.querySelector(`[data-section="${k}"] > div > button[aria-expanded]`)?.getAttribute("aria-expanded");
    expect(["action", "working", "fyi", "noise", "done"].map(folds)).toEqual(["true", undefined, "true", "false", "false"]);
  });

  it("moves along the bar with the arrow keys, Home and End, choosing as it goes", async () => {
    await show();
    act(() => choice("action").focus());
    await key(choice("action"), "ArrowRight");
    expect(chosen()).toBe("working");
    expect(document.activeElement).toBe(choice("working"));
    expect(choice("working").tabIndex).toBe(0);
    await key(choice("working"), "End");
    expect(chosen()).toBe("all");
    expect(document.activeElement).toBe(choice("all"));
    await key(choice("all"), "Home");
    expect(chosen()).toBe("action");
    await key(choice("action"), "ArrowLeft");
    expect(chosen()).toBe("all");
    expect(sections()).toEqual(["action", "working", "fyi", "noise", "done"]);
  });

  it("searches the whole Inbox: its text shows 全部 with the matches' counts, a choice narrows, clearing goes back", async () => {
    await show();
    pick("fyi");
    await typeSearch("合同");
    expect(chosen()).toBe("all");
    expect(choices().map((b) => b.textContent)).toEqual(["需要你1", "知悉即可1", "全部"]);
    expect(sections()).toEqual(["action", "fyi"]);
    pick("action");
    expect(sections()).toEqual(["action"]);
    await typeSearch("");
    expect(chosen()).toBe("fyi");
    expect(sections()).toEqual(["fyi"]);
  });

  it("says a choice with nothing in it is empty in its own words, not 都处理完了", async () => {
    hub.items = [item("f1", { tier: "fyi" })];
    hub.waiting = false;
    await show();
    expect(chosen()).toBe("action");
    const empty = host.querySelector<HTMLElement>("[data-inbox-section-empty]")!;
    expect(empty.dataset.inboxSectionEmpty).toBe("action");
    // its own words, and under them where the rest are, as the other empty states draw their line
    expect(empty.querySelector("p")?.textContent).toBe("暂无需要你处理的事项");
    expect(empty.querySelector("[data-inbox-empty-hint]")?.textContent).toBe(t("inbox-inboxlist.empty_section_hint"));
    expect(empty.querySelector("[data-inbox-empty-hint]")?.className).toContain("text-ink-3");
    expect(host.textContent).not.toContain("已全部处理完毕");
    expect(host.querySelector(".bg-green-tint")).toBeNull();
    // no count at zero, and the rows elsewhere are counted right above
    expect(choices().map((b) => b.textContent)).toEqual(["需要你", "知悉即可1", "全部"]);
  });

  it("keeps a chosen choice while it empties, and says so", async () => {
    await show();
    pick("working");
    hub.items = everySection().map((it) => (it.id === "w1" ? { ...it, done_at: "2026-11-09T06:00:00Z", done_by: "manager" } : it));
    await act(async () => { await reloadInbox(); });
    await flush();
    expect(chosen()).toBe("working");
    expect(choice("working").textContent).toBe("进行中");
    expect(host.querySelector("[data-inbox-section-empty] p")?.textContent).toBe("暂无进行中的事项");
    expect(host.querySelector("[data-inbox-section-empty] [data-inbox-empty-hint]")?.textContent).toBe(t("inbox-inboxlist.empty_section_hint"));
    // left, it goes: no row and not chosen
    pick("action");
    expect(choice("working")).toBeNull();
  });

  it("says what comes to 已处理 under its empty words, not where the rest are", async () => {
    await show();
    pick("done");
    // its one item moved back: nothing done, with the rest counted above
    hub.items = everySection().map((it) => (it.id === "d1" ? { ...it, done_at: undefined, done_by: undefined } : it));
    await act(async () => { await reloadInbox(); });
    await flush();
    expect(chosen()).toBe("done");
    const empty = host.querySelector<HTMLElement>("[data-inbox-section-empty]")!;
    expect(empty.dataset.inboxSectionEmpty).toBe("done");
    expect(empty.querySelector("p")?.textContent).toBe("暂无已处理的事项");
    expect(empty.querySelector("[data-inbox-empty-hint]")?.textContent).toBe(t("inbox-inboxlist.empty_done_hint"));
  });

  it("says 都处理完了 only when nothing is open anywhere, with 已处理 still a choice", async () => {
    hub.items = [item("d1", { done_at: "2026-11-09T05:00:00Z", done_by: "user" })];
    hub.waiting = false;
    await show();
    expect(host.textContent).toContain("已全部处理完毕");
    expect(host.querySelector("[data-inbox-section-empty]")).toBeNull();
    expect(choices().map((b) => b.dataset.barChoice)).toEqual(["action", "done", "all"]);
    // 全部: the same, with 已处理 under it
    pick("all");
    expect(host.textContent).toContain("已全部处理完毕");
    expect(sections()).toEqual(["done"]);
  });

  // hidden, not greyed (docs/assistant/inbox.md "Section bar"): neither In progress nor Done is grouped by source or time;
  // its place stays, so All doesn't move under the pointer
  it("has the grouping in its trailing menu, hidden (its place kept) where the choice is not grouped", async () => {
    await show();
    const grouping = () => host.querySelector<HTMLButtonElement>('[data-inbox-bar] button[aria-label="分组方式"]')!;
    const hidden = () => {
      const box = grouping().closest("[data-bar-grouping]")!;
      const out = box.hasAttribute("inert");
      expect(box.classList.contains("invisible")).toBe(out);
      return out;
    };
    expect(hidden()).toBe(false);
    expect(grouping().disabled).toBe(false);
    // a menu, said so; its own mark, not the filters'
    expect(grouping().getAttribute("aria-haspopup")).toBe("menu");
    expect(grouping().getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector('[role="radiogroup"][aria-label="分组方式"]')).toBeNull(); // no row of its own
    // the grouping's own mark, not the filters' (DESIGN_SYSTEM 3.4 "List controls")
    const filterMark = renderToStaticMarkup(<Icon name="filter" />).match(/ d="([^"]+)"/)?.[1];
    expect(grouping().querySelector("svg")?.innerHTML).toBe(renderToStaticMarkup(<Icon name="list-tree" />).replace(/^<svg[^>]*>|<\/svg>$/g, ""));
    expect(grouping().querySelector("path")?.getAttribute("d")).not.toBe(filterMark);
    act(() => grouping().click());
    expect(grouping().getAttribute("aria-expanded")).toBe("true");
    act(() => document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
    pick("done");
    expect(hidden()).toBe(true);
    pick("working");
    expect(hidden()).toBe(true);
    pick("fyi");
    expect(hidden()).toBe(false);
    pick("all");
    expect(hidden()).toBe(false);
  });

  // blank text in the field searches nothing (the rows don't narrow), so the bar doesn't take it as a search either
  it("takes blank search text as no search", async () => {
    hub.items = [];
    hub.waiting = false;
    await show();
    await typeSearch("   ");
    expect(chosen()).toBe("action");
    expect(host.querySelector("[data-inbox-filtered-empty]")).toBeNull();
    expect(host.textContent).toContain("已全部处理完毕");
  });

  // a pill cut at an edge reads as going on, never as a sliver beside All or at the row's start (#21821)
  it("fades the sections' row by the usual widths at each edge with anything past it, the edge's outer px clear", () => {
    expect(barFade(0, 0)).toBeUndefined();
    // a few px past the end fade as much as many: a pill cut there fades out before the edge, its last px clear (#21821)
    expect(barFade(0, 3)).toBe("linear-gradient(90deg,#000 0px,#000 calc(100% - 44px),transparent calc(100% - 10px))");
    expect(barFade(0, 300)).toBe(barFade(0, 3));
    expect(barFade(120, 0)).toBe("linear-gradient(90deg,transparent 6px,#000 28px,#000 100%)");
    // the widths every other sideways row fades by (its own copy of them)
    const both = barFade(300, 300)!;
    expect(edgeMask({ left: true, right: true })).toContain("#000 28px,#000 calc(100% - 44px)");
    expect(both).toContain("#000 28px,#000 calc(100% - 44px)");
  });

  it("keeps All beside the grouping, out of the row of sections that scrolls sideways", async () => {
    await show();
    const strip = host.querySelector<HTMLElement>("[data-bar-strip]")!;
    expect([...strip.querySelectorAll<HTMLElement>("[data-bar-choice]")].map((b) => b.dataset.barChoice)).toEqual(["action", "working", "fyi", "noise", "done"]);
    expect(strip.contains(choice("all"))).toBe(false);
    expect(choice("all").closest('[role="radiogroup"]')).toBe(strip.closest('[role="radiogroup"]'));
    expect(choice("all").textContent).toBe("全部");
    // the arrows go on from the row to All, and End reaches it
    choice("action").focus();
    key(choice("action"), "End");
    expect(chosen()).toBe("all");
    expect(document.activeElement).toBe(choice("all"));
    key(choice("all"), "ArrowRight");
    expect(chosen()).toBe("action");
  });

  it("caps a count at 99+ and still says the exact number", async () => {
    hub.items = Array.from({ length: 120 }, (_, i) => item(`a${i}`));
    await show();
    expect(choice("action").querySelector("[data-count-badge]")?.textContent).toBe("99+");
    expect(choice("action").getAttribute("aria-label")).toBe("需要你，121");
  });
});

// docs/assistant/inbox.md "Channels and scopes" (#21259): By channel is a grouping the menu offers once some item names its
// connector's channel; kept on this device as the others, and drawn as By source while no item has one.
describe("By channel in the grouping menu", () => {
  const conn = (id: string, channel?: { id: string; kind: InboxChannelKind; name?: string }) =>
    item(id, { source: "examplechat", account: "examplechat", account_name: "Example chat", lark: undefined, connector: { thread: id, ...(channel && { channel }) } });
  const grouping = () => host.querySelector<HTMLButtonElement>(`[data-inbox-bar] button[aria-label="${t("inbox-inboxlist.grouping")}"]`)!;
  const radios = () => [...document.querySelectorAll<HTMLElement>('[role="menuitemradio"]')];
  const options = () => radios().map((el) => [el.textContent, el.getAttribute("aria-checked")]);
  const groups = () => [...host.querySelectorAll<HTMLElement>('[data-section="action"] [data-group]')].map((g) => g.dataset.group!.split("|")[2]);
  const [bySource, byChannel, byTime] = [t("inbox-inboxlist.by_source"), t("inbox-inboxlist.by_channel"), t("inbox-inboxlist.by_time")];

  beforeEach(() => {
    hub.waiting = false;
  });

  it("is not offered while no item names a channel", async () => {
    hub.items = [item("l1"), conn("g1")];
    await show();
    act(() => grouping().click());
    expect(options()).toEqual([[bySource, "true"], [byTime, "false"]]);
  });

  it("is offered once one does, groups a connector's items by channel, and is kept on this device", async () => {
    hub.items = [item("l1"), conn("c1", { id: "oc_a", kind: "group", name: "Room A" }), conn("c2", { id: "oc_b", kind: "group", name: "Room B" })];
    await show();
    expect(groups()).toEqual(["lark", "c:examplechat"]);
    act(() => grouping().click());
    expect(options()).toEqual([[bySource, "true"], [byChannel, "false"], [byTime, "false"]]);
    await act(async () => radios().find((el) => el.textContent === byChannel)!.click());
    await flush();
    expect(localStorage.getItem("inbox.grouping")).toBe("channel");
    expect(groups()).toEqual(["lark", "ch:examplechat:oc_a", "ch:examplechat:oc_b"]);
    expect(host.querySelector('[data-group="|action|ch:examplechat:oc_a"]')?.textContent).toContain("Room A");
  });

  it("stays in the menu while chosen, and draws as By source with no channel", async () => {
    localStorage.setItem("inbox.grouping", "channel");
    hub.items = [item("l1"), conn("g1")];
    await show();
    expect(groups()).toEqual(["lark", "c:examplechat"]);
    act(() => grouping().click());
    expect(options()).toEqual([[bySource, "false"], [byChannel, "true"], [byTime, "false"]]);
  });
});

describe("the Inbox's consolidated Filter popover", () => {
  const filters = () => host.querySelector<HTMLElement>('[role="group"][aria-label="筛选"]')!;
  const trigger = () => host.querySelector<HTMLButtonElement>("[data-filter-popover-trigger]")!;
  const popover = () => document.querySelector<HTMLElement>('[role="menu"]');
  const menuRows = () => [...document.querySelectorAll<HTMLElement>('[role="menu"] [role="menuitemradio"], [role="menu"] [role="menuitemcheckbox"]')];
  const sourcePills = () => {
    const rows = menuRows();
    const s = rows.findIndex((el) => el.textContent?.trim() === "全部来源");
    const k = rows.findIndex((el) => el.textContent?.trim() === "全部类型");
    return s >= 0 ? rows.slice(s, k >= 0 ? k : rows.length) : [];
  };
  const kindPills = () => {
    const rows = menuRows();
    const k = rows.findIndex((el) => el.textContent?.trim() === "全部类型");
    return k >= 0 ? rows.slice(k) : [];
  };
  const open = async () => {
    if (!popover()) {
      await act(async () => trigger().click());
      await flush();
    }
  };
  const close = async () => {
    if (popover()) {
      await act(async () => trigger().click());
      await flush();
    }
  };
  const clickSource = async (label: string) => {
    await open();
    const pill = sourcePills().find((el) => el.textContent?.trim() === label);
    expect(pill, `source section offers ${label}`).toBeTruthy();
    await act(async () => pill!.click());
    await flush();
  };
  const clickKind = async (label: string) => {
    await open();
    const pill = kindPills().find((el) => el.textContent?.trim() === label);
    expect(pill, `kind section offers ${label}`).toBeTruthy();
    await act(async () => pill!.click());
    await flush();
  };
  const rowIds = () => [...host.querySelectorAll("[data-item]")].map((r) => r.getAttribute("data-item"));
  const mailItem = (id: string) => item(id, { source: "mail", kind: "mail", account: "a1", account_name: "me@example.com", lark: undefined, mail: { account_id: "a1", uids: [1] } as InboxItem["mail"] });

  it("places search and the compact Filter popover button on one aligned strip with zero inline filter pills", async () => {
    localStorage.setItem("inbox.filters.expanded", "1");
    await show();
    const toolbar = host.querySelector<HTMLElement>("[data-inbox-toolbar]")!;
    expect(toolbar.className).toContain("flex-wrap");
    expect(toolbar.className).toContain("items-center");
    const row = filters();
    expect(trigger().getAttribute("aria-haspopup")).toBe("menu");
    expect(trigger().getAttribute("aria-expanded")).toBe("false");
    expect(trigger().getAttribute("aria-label")).toBe("筛选");
    expect(trigger().hasAttribute("data-on")).toBe(false);
    expect(trigger().querySelector("[data-filter-count-badge]")).toBeNull();
    expect(trigger().className).toContain("min-h-8");
    expect(row.querySelector("button[aria-pressed]")).toBeNull();
    expect(host.querySelector("[data-clear-filters], [data-expand-filters], [data-source-kind-divider]")).toBeNull();
    expect(row.querySelector('button[aria-label="更多操作"]')).not.toBeNull();
  });

  it("folds Source choices inside the popover menu, supports multi-select with an active count badge, and resets via 全部来源", async () => {
    hub.items = [item("l1"), mailItem("m1")];
    hub.waiting = false;
    await show();
    await open();
    expect(popover()?.textContent).toContain("来源");
    expect(sourcePills().map((el) => [el.textContent?.trim(), el.getAttribute("aria-checked")]))
      .toEqual([["全部来源", "true"], ["飞书", "false"], ["me@example.com", "false"]]);

    // Single source select
    await clickSource("飞书");
    expect(localStorage.getItem("inbox.source")).toBe("feishu");
    expect(rowIds()).toEqual(["l1"]);
    expect(trigger().dataset.on).toBe("true");
    expect(trigger().querySelector("[data-filter-count-badge]")?.textContent).toBe("1");
    expect(trigger().getAttribute("aria-label")).toBe("筛选，已选 1 项");
    expect(trigger().className).toContain("bg-accent/12");
    expect(trigger().className).toContain("text-accent-ink");

    // Multi-select second source: both rows match and badge increments to 2
    await clickSource("me@example.com");
    expect(rowIds()).toEqual(["l1", "m1"]);
    expect(trigger().querySelector("[data-filter-count-badge]")?.textContent).toBe("2");

    // Toggle off Lark -> only mail remains
    await clickSource("飞书");
    expect(localStorage.getItem("inbox.source")).toBe("a1");
    expect(rowIds()).toEqual(["m1"]);
    expect(trigger().querySelector("[data-filter-count-badge]")?.textContent).toBe("1");

    // Reset via 全部来源
    await clickSource("全部来源");
    expect(localStorage.getItem("inbox.source")).toBeNull();
    expect(rowIds()).toEqual(["l1", "m1"]);
    expect(trigger().hasAttribute("data-on")).toBe(false);
    expect(trigger().querySelector("[data-filter-count-badge]")).toBeNull();
    await close();
  });

  it("folds Kind choices inside the popover menu; Agent clears sources, a source clears Agent, and Escape closes the menu", async () => {
    hub.items = [item("g1"), item("d1", { kind: "dm", lark: { feed_id: "d1", is_group: false } })];
    await show();
    await open();
    expect(kindPills().map((el) => [el.textContent?.trim(), el.getAttribute("aria-checked")]))
      .toEqual([["全部类型", "true"], ["@我", "false"], ["私聊", "false"], ["群聊", "false"], ["机器人", "false"], ["文档评论", "false"], ["邮件", "false"], ["Agent", "false"]]);

    await clickKind("私聊");
    expect(localStorage.getItem("inbox.kind")).toBe("dm");
    expect(rowIds()).toEqual(["d1"]);
    expect(trigger().querySelector("[data-filter-count-badge]")?.textContent).toBe("1");

    // Adding a source keeps the kind and updates count to 2
    await clickSource("飞书");
    expect([localStorage.getItem("inbox.source"), localStorage.getItem("inbox.kind")]).toEqual(["feishu", "dm"]);
    expect(trigger().querySelector("[data-filter-count-badge]")?.textContent).toBe("2");

    // Turning on Agent clears sources
    await clickKind("Agent");
    expect(localStorage.getItem("inbox.source")).toBeNull();
    // Turning on a source clears Agent
    await clickSource("飞书");
    expect(localStorage.getItem("inbox.source")).toBe("feishu");
    expect(localStorage.getItem("inbox.kind")).toBe("dm");

    // Reset kinds via 全部类型
    await clickKind("全部类型");
    expect(localStorage.getItem("inbox.kind")).toBeNull();
    expect(localStorage.getItem("inbox.source")).toBe("feishu");
    expect(rowIds()).toEqual(["d1", "g1"]);

    // Escape closes menu
    await act(async () => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    expect(popover()).toBeNull();
  });

  it("keeps a persisted unknown source visible inside the popover menu so it can be cleared", async () => {
    localStorage.setItem("inbox.source", "gone");
    await show();
    expect(trigger().dataset.on).toBe("true");
    expect(trigger().querySelector("[data-filter-count-badge]")?.textContent).toBe("1");
    await open();
    expect(sourcePills().some((el) => el.textContent?.trim() === "gone" && el.getAttribute("aria-checked") === "true")).toBe(true);
    await clickSource("全部来源");
    expect(localStorage.getItem("inbox.source")).toBeNull();
    expect(trigger().hasAttribute("data-on")).toBe(false);
    await close();
  });
});
