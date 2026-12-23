// @vitest-environment jsdom
// Forward to searches the hub for the Agents the page does not hold (#39431): what the page holds shows at once, the
// hub's finds come after it under "Other Agents", and no "no match" is said before the hub has answered.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
import { initI18n, t } from "../../i18n";
import type { ForwardBatch } from "../../lib/forward";
import { getState } from "../../lib/store";
import type { Session } from "../../lib/types";
import { ForwardDialog } from "./ForwardDialog";

const api = vi.hoisted(() => vi.fn());
vi.mock("../../lib/api", async (load) => ({ ...await load<typeof import("../../lib/api")>(), api: (path: string, init?: RequestInit) => api(path, init) }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const state = getState();
const before = { ...state };
const agent = (sid: string, title: string, minutesAgo: number): Session =>
  ({ machine_id: "mac", session_id: sid, title, cwd: `/code/${sid}`, status: "idle", state: "idle", updated_at: new Date(Date.now() - minutesAgo * 60_000).toISOString() }) as Session;
const src = agent("src", "Where the message is", 1);
const near = agent("near", "Release checklist", 5);
const older = agent("older", "Release notes draft", 60 * 30);
const batch: ForwardBatch = { drafts: [{ source: { mid: "mac", sid: "src", item: "i1", role: "user", author: "Me", chat: src.title }, raw: "hello" }] };
const key = (s: Session) => JSON.stringify([s.machine_id, s.session_id]);
const page = (rows: Session[]) => ({ sessions: rows, search_hits: Object.fromEntries(rows.map((s) => [key(s), { score: 85 }])), has_more: false, revision: "r1", total: rows.length });

let host: HTMLDivElement;
let root: Root;
let reply: (q: string) => Promise<unknown>;

beforeEach(async () => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date"] });
  await initI18n("en");
  api.mockReset();
  api.mockImplementation((path: string) => {
    const url = new URL(path, "http://hub.invalid");
    if (url.pathname === "/sessions" && url.searchParams.has("search")) return reply(url.searchParams.get("search")!);
    return new Promise(() => {});
  });
  Object.assign(state, {
    loaded: true,
    features: ["sessions_list", "sessions_search"],
    machines: [{ id: "mac", name: "Work Mac", online: true }],
    sessions: { mac: [src] },
    sessionSummaries: [src, near],
    assistant: { machine_id: "hub", conversations: [] },
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  Object.assign(state, before);
  vi.useRealTimers();
  await initI18n("zh-Hans");
});

const settle = async (ms = 300) => { await act(async () => { await vi.advanceTimersByTimeAsync(ms); }); };
const rows = () => [...document.querySelectorAll<HTMLElement>("[data-forward-target]")].map((el) => ({ key: el.dataset.forwardTarget, group: el.closest<HTMLElement>("[data-forward-group]")?.dataset.forwardGroup }));
const status = () => document.querySelector("[data-hub-search]")?.textContent ?? null;
async function type(q: string) {
  const field = document.querySelector<HTMLInputElement>("[data-forward-dialog] input")!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(field, q);
    field.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

describe("Forward to and the hub's search", () => {
  it("shows the page's match at once and the hub's after it, under Other Agents", async () => {
    let answer!: (v: unknown) => void;
    reply = () => new Promise((resolve) => { answer = resolve; });
    act(() => root.render(<ForwardDialog batch={batch} open onClose={() => {}} />));
    await settle(0);
    await type("release");
    expect(rows()).toEqual([{ key: "mac/near", group: expect.stringMatching(/^machine:/) }]);
    await settle();
    expect(status()).toBe(t("runtime-search.searching"));
    await act(async () => answer(page([near, older])));
    expect(rows()).toEqual([{ key: "mac/near", group: expect.stringMatching(/^machine:/) }, { key: "mac/older", group: "agents:found" }]);
    expect(document.querySelector('[data-forward-group="agents:found"]')?.getAttribute("aria-label")).toBe(t("chat-forwardto.other_agents"));
    expect(status()).toBeNull();
  });

  it("never says there is no match while the hub is asked, or while it fails and is asked again", async () => {
    reply = () => Promise.reject(new Error("offline"));
    act(() => root.render(<ForwardDialog batch={batch} open onClose={() => {}} />));
    await settle(0);
    await type("draft");
    expect(document.querySelector("[data-forward-none]")).toBeNull();
    await settle();
    expect(status()).toBe(t("runtime-search.retrying"));
    expect(document.querySelector("[data-forward-none]")).toBeNull();
    reply = () => Promise.resolve(page([]));
    await settle(5_100);
    expect(status()).toBeNull();
    expect(document.querySelector("[data-forward-none]")?.textContent).toBe(t("chat-forwardto.no_match"));
  });
});
